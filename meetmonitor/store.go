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
	if err := syncAttendanceSpans(ctx, tx, state, previousHeartbeat); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit Meet monitor state: %w", err)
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
