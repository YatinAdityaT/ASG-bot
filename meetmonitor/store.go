package meetmonitor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Store struct {
	db *sql.DB
}

func NewStore(database *sql.DB) *Store {
	return &Store{db: database}
}

func (s *Store) Load(ctx context.Context, meeting string) (PersistedState, error) {
	var (
		state                      PersistedState
		snapshotJSON, joinedAtJSON string
		forwarding                 bool
		lastHeartbeatAt, updatedAt int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT meeting_code, session_id, sequence, snapshot_json, joined_at_json,
			snapshot_hash, extension_version, forwarding_enabled,
			last_heartbeat_at, updated_at
		FROM meet_monitor_state
		WHERE meeting_code = ?
	`, meeting).Scan(
		&state.Meeting,
		&state.SessionID,
		&state.Sequence,
		&snapshotJSON,
		&joinedAtJSON,
		&state.SnapshotHash,
		&state.ExtensionVersion,
		&forwarding,
		&lastHeartbeatAt,
		&updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return PersistedState{}, ErrNotSeen
	}
	if err != nil {
		return PersistedState{}, fmt.Errorf("load Meet monitor state: %w", err)
	}
	if err := json.Unmarshal([]byte(snapshotJSON), &state.Participants); err != nil {
		return PersistedState{}, fmt.Errorf("decode Meet monitor snapshot: %w", err)
	}
	if err := json.Unmarshal([]byte(joinedAtJSON), &state.JoinedAt); err != nil {
		return PersistedState{}, fmt.Errorf("decode Meet participant join times: %w", err)
	}
	state.ForwardingEnabled = forwarding
	state.LastHeartbeatAt = time.Unix(0, lastHeartbeatAt).UTC()
	state.UpdatedAt = time.Unix(0, updatedAt).UTC()
	return state, nil
}

func (s *Store) Save(ctx context.Context, state PersistedState) error {
	snapshotJSON, err := json.Marshal(state.Participants)
	if err != nil {
		return fmt.Errorf("encode Meet monitor snapshot: %w", err)
	}
	joinedAtJSON, err := json.Marshal(state.JoinedAt)
	if err != nil {
		return fmt.Errorf("encode Meet participant join times: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin Meet monitor state save: %w", err)
	}
	defer tx.Rollback()

	var previousHeartbeat sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT last_heartbeat_at
		FROM meet_monitor_state
		WHERE meeting_code = ?
	`, state.Meeting).Scan(&previousHeartbeat)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("load previous Meet heartbeat: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO meet_monitor_state (
			meeting_code, session_id, sequence, snapshot_json, joined_at_json,
			snapshot_hash, extension_version, forwarding_enabled,
			last_heartbeat_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(meeting_code) DO UPDATE SET
			session_id = excluded.session_id,
			sequence = excluded.sequence,
			snapshot_json = excluded.snapshot_json,
			joined_at_json = excluded.joined_at_json,
			snapshot_hash = excluded.snapshot_hash,
			extension_version = excluded.extension_version,
			forwarding_enabled = excluded.forwarding_enabled,
			last_heartbeat_at = excluded.last_heartbeat_at,
			updated_at = excluded.updated_at
	`, state.Meeting, state.SessionID, state.Sequence, string(snapshotJSON),
		string(joinedAtJSON), state.SnapshotHash, state.ExtensionVersion,
		state.ForwardingEnabled, state.LastHeartbeatAt.UTC().UnixNano(),
		state.UpdatedAt.UTC().UnixNano())
	if err != nil {
		return fmt.Errorf("save Meet monitor state: %w", err)
	}
	if err := syncMonitorAvailability(ctx, tx, state, previousHeartbeat); err != nil {
		return err
	}
	if err := syncAttendanceSpans(ctx, tx, state, previousHeartbeat); err != nil {
		return err
	}
	if err := syncAttendanceMediaSpans(ctx, tx, state, previousHeartbeat); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Meet monitor state: %w", err)
	}
	return nil
}

func syncMonitorAvailability(
	ctx context.Context,
	tx *sql.Tx,
	state PersistedState,
	previousHeartbeat sql.NullInt64,
) error {
	heartbeat := state.LastHeartbeatAt.UTC()
	previous := time.Time{}
	if previousHeartbeat.Valid {
		previous = time.Unix(0, previousHeartbeat.Int64).UTC()
	}
	gap := !previous.IsZero() &&
		state.UpdatedAt.UTC().After(previous.Add(monitorOfflineAfter))

	if gap {
		if _, err := tx.ExecContext(ctx, `
			UPDATE meet_monitor_availability
			SET ended_at = ?
			WHERE meeting_code = ? AND ended_at IS NULL
		`, previous.UnixNano(), state.Meeting); err != nil {
			return fmt.Errorf("close Meet monitor availability span: %w", err)
		}
	}

	var openCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM meet_monitor_availability
		WHERE meeting_code = ? AND ended_at IS NULL
	`, state.Meeting).Scan(&openCount); err != nil {
		return fmt.Errorf("check Meet monitor availability span: %w", err)
	}
	if openCount != 0 {
		return nil
	}

	startedAt := heartbeat
	if !gap && !previous.IsZero() {
		startedAt = previous
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO meet_monitor_availability (meeting_code, started_at)
		VALUES (?, ?)
	`, state.Meeting, startedAt.UnixNano()); err != nil {
		return fmt.Errorf("open Meet monitor availability span: %w", err)
	}
	return nil
}

func syncAttendanceSpans(
	ctx context.Context,
	tx *sql.Tx,
	state PersistedState,
	previousHeartbeat sql.NullInt64,
) error {
	current := make(map[string]Participant, len(state.Participants))
	for _, participant := range state.Participants {
		if !suppressParticipantEvents(participant) {
			current[participant.ID] = participant
		}
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT id, participant_id, joined_at
		FROM attendance_spans
		WHERE meeting_code = ? AND left_at IS NULL
	`, state.Meeting)
	if err != nil {
		return fmt.Errorf("list open attendance spans: %w", err)
	}
	type openSpan struct {
		id       int64
		joinedAt time.Time
	}
	open := make(map[string]openSpan)
	for rows.Next() {
		var id, joinedAt int64
		var participantID string
		if err := rows.Scan(&id, &participantID, &joinedAt); err != nil {
			rows.Close()
			return fmt.Errorf("scan open attendance span: %w", err)
		}
		open[participantID] = openSpan{
			id:       id,
			joinedAt: time.Unix(0, joinedAt).UTC(),
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close attendance span rows: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate attendance spans: %w", err)
	}

	updatedAt := state.UpdatedAt.UTC()
	offlineGap := previousHeartbeat.Valid &&
		updatedAt.After(time.Unix(0, previousHeartbeat.Int64).UTC().Add(monitorOfflineAfter))
	for participantID, span := range open {
		participant, present := current[participantID]
		joinedAt := state.JoinedAt[participantID].UTC()
		switch {
		case !present:
			closeAt := updatedAt
			reason := "left"
			if offlineGap {
				closeAt = time.Unix(0, previousHeartbeat.Int64).UTC()
				reason = "monitor_gap"
			}
			if closeAt.Before(span.joinedAt) {
				closeAt = span.joinedAt
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE attendance_spans
				SET left_at = ?, end_reason = ?, updated_at = ?
				WHERE id = ?
			`, closeAt.UnixNano(), reason, updatedAt.UnixNano(), span.id); err != nil {
				return fmt.Errorf("close attendance span: %w", err)
			}
			delete(open, participantID)
		case joinedAt.IsZero() || joinedAt.Equal(span.joinedAt):
			if _, err := tx.ExecContext(ctx, `
				UPDATE attendance_spans
				SET meet_name = ?, normalized_name = ?, updated_at = ?
				WHERE id = ?
			`, participant.Name, normalizedMeetName(participant.Name),
				updatedAt.UnixNano(), span.id); err != nil {
				return fmt.Errorf("update attendance participant name: %w", err)
			}
		default:
			closeAt := joinedAt
			if previousHeartbeat.Valid {
				heartbeat := time.Unix(0, previousHeartbeat.Int64).UTC()
				if heartbeat.Before(closeAt) {
					closeAt = heartbeat
				}
			}
			if closeAt.Before(span.joinedAt) {
				closeAt = span.joinedAt
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE attendance_spans
				SET left_at = ?, end_reason = 'monitor_gap', updated_at = ?
				WHERE id = ?
			`, closeAt.UnixNano(), updatedAt.UnixNano(), span.id); err != nil {
				return fmt.Errorf("close attendance span at monitor gap: %w", err)
			}
			delete(open, participantID)
		}
	}

	for participantID, participant := range current {
		if _, exists := open[participantID]; exists {
			continue
		}
		joinedAt := state.JoinedAt[participantID].UTC()
		if joinedAt.IsZero() || joinedAt.After(updatedAt) {
			joinedAt = updatedAt
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO attendance_spans (
				meeting_code, participant_id, meet_name, normalized_name,
				joined_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)
		`, state.Meeting, participantID, participant.Name,
			normalizedMeetName(participant.Name), joinedAt.UnixNano(),
			updatedAt.UnixNano(), updatedAt.UnixNano()); err != nil {
			return fmt.Errorf("open attendance span: %w", err)
		}
	}
	return nil
}

func normalizedMeetName(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

func syncAttendanceMediaSpans(
	ctx context.Context,
	tx *sql.Tx,
	state PersistedState,
	previousHeartbeat sql.NullInt64,
) error {
	current := make(map[string]Participant, len(state.Participants))
	for _, participant := range state.Participants {
		if !suppressParticipantEvents(participant) {
			current[participant.ID] = participant
		}
	}

	type currentAttendanceSpan struct {
		id        int64
		joinedAt  time.Time
		createdAt time.Time
	}
	attendanceRows, err := tx.QueryContext(ctx, `
		SELECT id, participant_id, joined_at, created_at
		FROM attendance_spans
		WHERE meeting_code = ? AND left_at IS NULL
	`, state.Meeting)
	if err != nil {
		return fmt.Errorf("list attendance spans for media: %w", err)
	}
	attendance := make(map[string]currentAttendanceSpan)
	for attendanceRows.Next() {
		var id, joinedAt, createdAt int64
		var participantID string
		if err := attendanceRows.Scan(
			&id,
			&participantID,
			&joinedAt,
			&createdAt,
		); err != nil {
			attendanceRows.Close()
			return fmt.Errorf("scan attendance span for media: %w", err)
		}
		attendance[participantID] = currentAttendanceSpan{
			id:        id,
			joinedAt:  time.Unix(0, joinedAt).UTC(),
			createdAt: time.Unix(0, createdAt).UTC(),
		}
	}
	if err := attendanceRows.Close(); err != nil {
		return fmt.Errorf("close attendance media source rows: %w", err)
	}
	if err := attendanceRows.Err(); err != nil {
		return fmt.Errorf("iterate attendance media source rows: %w", err)
	}

	type openMediaSpan struct {
		id               int64
		attendanceSpanID int64
		participantID    string
		kind             string
		state            string
		startedAt        time.Time
	}
	mediaRows, err := tx.QueryContext(ctx, `
		SELECT id, attendance_span_id, participant_id, kind, state, started_at
		FROM attendance_media_spans
		WHERE meeting_code = ? AND ended_at IS NULL
	`, state.Meeting)
	if err != nil {
		return fmt.Errorf("list open attendance media spans: %w", err)
	}
	open := make(map[string]openMediaSpan)
	for mediaRows.Next() {
		var span openMediaSpan
		var startedAt int64
		if err := mediaRows.Scan(
			&span.id,
			&span.attendanceSpanID,
			&span.participantID,
			&span.kind,
			&span.state,
			&startedAt,
		); err != nil {
			mediaRows.Close()
			return fmt.Errorf("scan open attendance media span: %w", err)
		}
		span.startedAt = time.Unix(0, startedAt).UTC()
		open[span.participantID+"\x00"+span.kind] = span
	}
	if err := mediaRows.Close(); err != nil {
		return fmt.Errorf("close attendance media rows: %w", err)
	}
	if err := mediaRows.Err(); err != nil {
		return fmt.Errorf("iterate attendance media rows: %w", err)
	}

	updatedAt := state.UpdatedAt.UTC()
	offlineGap := previousHeartbeat.Valid &&
		updatedAt.After(time.Unix(0, previousHeartbeat.Int64).UTC().Add(monitorOfflineAfter))
	for key, span := range open {
		participant, present := current[span.participantID]
		currentAttendance, attending := attendance[span.participantID]
		desiredState := participantMediaState(participant, span.kind)
		switch {
		case !present || !attending ||
			currentAttendance.id != span.attendanceSpanID:
			closeAt := updatedAt
			reason := "left"
			if offlineGap || (attending &&
				currentAttendance.id != span.attendanceSpanID) {
				reason = "monitor_gap"
				if previousHeartbeat.Valid {
					closeAt = time.Unix(0, previousHeartbeat.Int64).UTC()
				}
			}
			if closeAt.Before(span.startedAt) {
				closeAt = span.startedAt
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE attendance_media_spans
				SET ended_at = ?, end_reason = ?, updated_at = ?
				WHERE id = ?
			`, closeAt.UnixNano(), reason, updatedAt.UnixNano(),
				span.id); err != nil {
				return fmt.Errorf("close attendance media span: %w", err)
			}
			delete(open, key)
		case desiredState != span.state:
			if _, err := tx.ExecContext(ctx, `
				UPDATE attendance_media_spans
				SET ended_at = ?, end_reason = 'changed', updated_at = ?
				WHERE id = ?
			`, updatedAt.UnixNano(), updatedAt.UnixNano(), span.id); err != nil {
				return fmt.Errorf("change attendance media span: %w", err)
			}
			delete(open, key)
		default:
			if _, err := tx.ExecContext(ctx, `
				UPDATE attendance_media_spans
				SET meet_name = ?, normalized_name = ?, updated_at = ?
				WHERE id = ?
			`, participant.Name, normalizedMeetName(participant.Name),
				updatedAt.UnixNano(), span.id); err != nil {
				return fmt.Errorf("update attendance media participant: %w", err)
			}
		}
	}

	for participantID, participant := range current {
		attendanceSpan, attending := attendance[participantID]
		if !attending {
			continue
		}
		for _, kind := range []string{"camera", "microphone"} {
			key := participantID + "\x00" + kind
			if _, exists := open[key]; exists {
				continue
			}
			startedAt := updatedAt
			if attendanceSpan.createdAt.Equal(updatedAt) {
				startedAt = attendanceSpan.joinedAt
			}
			if startedAt.After(updatedAt) {
				startedAt = updatedAt
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO attendance_media_spans (
					attendance_span_id, meeting_code, participant_id,
					meet_name, normalized_name, kind, state, started_at,
					created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, attendanceSpan.id, state.Meeting, participantID,
				participant.Name, normalizedMeetName(participant.Name),
				kind, participantMediaState(participant, kind),
				startedAt.UnixNano(), updatedAt.UnixNano(),
				updatedAt.UnixNano()); err != nil {
				return fmt.Errorf("open attendance media span: %w", err)
			}
		}
	}
	return nil
}

func participantMediaState(participant Participant, kind string) string {
	if kind == "camera" {
		if participant.Cam {
			return "on"
		}
		return "off"
	}
	if participant.Mic == "unmuted" {
		return "unmuted"
	}
	return "muted"
}

func (s *Store) ListAttendance(
	ctx context.Context,
	meeting string,
	from time.Time,
	to time.Time,
) ([]AttendanceSpan, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT spans.id, spans.participant_id, spans.meet_name,
			COALESCE(people.canonical_name, spans.meet_name),
			COALESCE(people.username, ''),
			spans.joined_at, spans.left_at, COALESCE(spans.end_reason, '')
		FROM attendance_spans AS spans
		LEFT JOIN meet_aliases AS aliases
			ON aliases.normalized_alias = spans.normalized_name
		LEFT JOIN people
			ON people.id = aliases.person_id
		WHERE spans.meeting_code = ?
			AND spans.joined_at < ?
			AND (spans.left_at IS NULL OR spans.left_at > ?)
		ORDER BY spans.joined_at, spans.normalized_name
	`, meeting, to.UTC().UnixNano(), from.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list attendance spans: %w", err)
	}
	defer rows.Close()

	spans := make([]AttendanceSpan, 0)
	for rows.Next() {
		var span AttendanceSpan
		var joinedAt int64
		var leftAt sql.NullInt64
		if err := rows.Scan(
			&span.ID,
			&span.ParticipantID,
			&span.MeetName,
			&span.Name,
			&span.Username,
			&joinedAt,
			&leftAt,
			&span.EndReason,
		); err != nil {
			return nil, fmt.Errorf("scan attendance span: %w", err)
		}
		span.JoinedAt = time.Unix(0, joinedAt).UTC()
		if leftAt.Valid {
			value := time.Unix(0, leftAt.Int64).UTC()
			span.LeftAt = &value
		}
		spans = append(spans, span)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate attendance spans: %w", err)
	}
	return spans, nil
}

func (s *Store) ListAttendanceMedia(
	ctx context.Context,
	meeting string,
	from time.Time,
	to time.Time,
) ([]AttendanceMediaSpan, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT media.id, media.participant_id, media.meet_name,
			COALESCE(people.canonical_name, media.meet_name),
			COALESCE(people.username, ''),
			media.kind, media.state, media.started_at, media.ended_at,
			COALESCE(media.end_reason, '')
		FROM attendance_media_spans AS media
		LEFT JOIN meet_aliases AS aliases
			ON aliases.normalized_alias = media.normalized_name
		LEFT JOIN people
			ON people.id = aliases.person_id
		WHERE media.meeting_code = ?
			AND media.started_at < ?
			AND (media.ended_at IS NULL OR media.ended_at > ?)
		ORDER BY media.started_at, media.normalized_name, media.kind
	`, meeting, to.UTC().UnixNano(), from.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list attendance media spans: %w", err)
	}
	defer rows.Close()

	spans := make([]AttendanceMediaSpan, 0)
	for rows.Next() {
		var span AttendanceMediaSpan
		var startedAt int64
		var endedAt sql.NullInt64
		if err := rows.Scan(
			&span.ID,
			&span.ParticipantID,
			&span.MeetName,
			&span.Name,
			&span.Username,
			&span.Kind,
			&span.State,
			&startedAt,
			&endedAt,
			&span.EndReason,
		); err != nil {
			return nil, fmt.Errorf("scan attendance media span: %w", err)
		}
		span.StartedAt = time.Unix(0, startedAt).UTC()
		if endedAt.Valid {
			value := time.Unix(0, endedAt.Int64).UTC()
			span.EndedAt = &value
		}
		spans = append(spans, span)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate attendance media spans: %w", err)
	}
	return spans, nil
}

func (s *Store) ListMonitorAvailability(
	ctx context.Context,
	meeting string,
	from time.Time,
	to time.Time,
) ([]MonitorAvailabilitySpan, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT started_at, ended_at
		FROM meet_monitor_availability
		WHERE meeting_code = ?
			AND (
				(
					started_at < ?
					AND (ended_at IS NULL OR ended_at > ?)
				)
				OR started_at = (
					SELECT MAX(previous.started_at)
					FROM meet_monitor_availability AS previous
					WHERE previous.meeting_code = ?
						AND previous.started_at < ?
				)
			)
		ORDER BY started_at
	`, meeting, to.UTC().UnixNano(), from.UTC().UnixNano(),
		meeting, from.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list Meet monitor availability: %w", err)
	}
	defer rows.Close()

	spans := make([]MonitorAvailabilitySpan, 0)
	for rows.Next() {
		var startedAt int64
		var endedAt sql.NullInt64
		if err := rows.Scan(&startedAt, &endedAt); err != nil {
			return nil, fmt.Errorf("scan Meet monitor availability: %w", err)
		}
		span := MonitorAvailabilitySpan{
			StartedAt: time.Unix(0, startedAt).UTC(),
		}
		if endedAt.Valid {
			value := time.Unix(0, endedAt.Int64).UTC()
			span.EndedAt = &value
		}
		spans = append(spans, span)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Meet monitor availability: %w", err)
	}
	return spans, nil
}
