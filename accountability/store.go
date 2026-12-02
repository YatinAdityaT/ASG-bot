package accountability

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Phase string

const (
	PhasePreparation Phase = "preparation"
	PhaseStart       Phase = "start"
	PhaseFollowup    Phase = "followup"
	PhaseEscalation  Phase = "escalation"
	PhaseCompletion  Phase = "completion"
)

var (
	ErrNotActionable = errors.New("accountability prompt is no longer actionable")
	ErrAlreadyActed  = errors.New("accountability prompt was already used")
)

type Store struct {
	db  *sql.DB
	now func() time.Time
}

type Routine struct {
	ID                 int64
	ChatID             string
	OwnerPersonID      int64
	BuddyPersonID      sql.NullInt64
	Name               string
	Weekday            time.Weekday
	LocalStartMinutes  int
	Timezone           string
	PreparationMinutes int
	FollowupMinutes    int
	DurationMinutes    int
}

type Action struct {
	OccurrenceID   int64
	RoutineID      int64
	Phase          Phase
	DueAt          time.Time
	ScheduledStart time.Time
	ChatID         string
	RoutineName    string
	OwnerName      string
	OwnerJID       string
	BuddyName      string
	BuddyJID       string
	Duration       time.Duration
	Followup       time.Duration
}

type Delivery struct {
	MessageID      string
	OccurrenceID   int64
	Phase          Phase
	ChatID         string
	OwnerJID       string
	OwnerName      string
	RoutineName    string
	Status         string
	ScheduledStart time.Time
	Duration       time.Duration
}

type ReplyAction struct {
	Kind        string
	Reason      string
	SnoozeUntil time.Time
	ActedAt     time.Time
}

type ReplyResult struct {
	Kind        string
	RoutineName string
	NextCheckAt time.Time
	SnoozeUntil time.Time
	SkipReason  string
}

func NewStore(database *sql.DB) *Store {
	return &Store{db: database, now: time.Now}
}

func (s *Store) UpsertRoutine(ctx context.Context, routine Routine) (int64, error) {
	if strings.TrimSpace(routine.ChatID) == "" ||
		strings.TrimSpace(routine.Name) == "" ||
		routine.OwnerPersonID <= 0 ||
		routine.LocalStartMinutes < 0 || routine.LocalStartMinutes > 1439 ||
		routine.DurationMinutes <= 0 ||
		routine.PreparationMinutes < 0 || routine.FollowupMinutes < 0 {
		return 0, errors.New("invalid accountability routine")
	}
	if routine.Timezone == "" {
		routine.Timezone = "Asia/Kolkata"
	}
	now := s.now().UTC().UnixNano()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO accountability_routines (
			chat_id, owner_person_id, buddy_person_id, name, weekday,
			local_start_minutes, timezone, preparation_minutes,
			followup_minutes, duration_minutes, active, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT (
			chat_id, owner_person_id, name, weekday, local_start_minutes
		) DO UPDATE SET
			buddy_person_id = excluded.buddy_person_id,
			timezone = excluded.timezone,
			preparation_minutes = excluded.preparation_minutes,
			followup_minutes = excluded.followup_minutes,
			duration_minutes = excluded.duration_minutes,
			active = 1,
			updated_at = excluded.updated_at
	`, routine.ChatID, routine.OwnerPersonID, nullablePerson(routine.BuddyPersonID),
		strings.TrimSpace(routine.Name), int(routine.Weekday),
		routine.LocalStartMinutes, routine.Timezone,
		routine.PreparationMinutes, routine.FollowupMinutes,
		routine.DurationMinutes, now, now)
	if err != nil {
		return 0, fmt.Errorf("upsert accountability routine: %w", err)
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `
		SELECT id
		FROM accountability_routines
		WHERE chat_id = ? AND owner_person_id = ? AND name = ?
			AND weekday = ? AND local_start_minutes = ?
	`, routine.ChatID, routine.OwnerPersonID, strings.TrimSpace(routine.Name),
		int(routine.Weekday), routine.LocalStartMinutes).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("read accountability routine: %w", err)
	}
	return id, nil
}

func (s *Store) DueActions(ctx context.Context, now time.Time) ([]Action, error) {
	if err := s.ensureOccurrences(ctx, now); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			o.id, r.id, o.next_action, o.next_action_at,
			o.scheduled_start_at, r.chat_id, r.name,
			owner.canonical_name, owner.whatsapp_jid,
			COALESCE(buddy.canonical_name, ''),
			COALESCE(buddy.whatsapp_jid, ''), r.duration_minutes,
			r.followup_minutes
		FROM accountability_occurrences o
		JOIN accountability_routines r ON r.id = o.routine_id
		JOIN people owner ON owner.id = r.owner_person_id
		LEFT JOIN people buddy ON buddy.id = r.buddy_person_id
		WHERE r.active = 1
			AND o.next_action != 'none'
			AND o.next_action_at <= ?
		ORDER BY o.next_action_at, o.id
	`, now.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("query due accountability actions: %w", err)
	}
	defer rows.Close()

	var actions []Action
	for rows.Next() {
		var action Action
		var phase string
		var dueAt, scheduledStart int64
		var durationMinutes, followupMinutes int
		if err := rows.Scan(
			&action.OccurrenceID, &action.RoutineID, &phase, &dueAt,
			&scheduledStart, &action.ChatID, &action.RoutineName,
			&action.OwnerName, &action.OwnerJID, &action.BuddyName,
			&action.BuddyJID, &durationMinutes, &followupMinutes,
		); err != nil {
			return nil, fmt.Errorf("scan accountability action: %w", err)
		}
		action.Phase = Phase(phase)
		action.DueAt = time.Unix(0, dueAt).UTC()
		action.ScheduledStart = time.Unix(0, scheduledStart).UTC()
		action.Duration = time.Duration(durationMinutes) * time.Minute
		action.Followup = time.Duration(followupMinutes) * time.Minute
		actions = append(actions, action)
	}
	return actions, rows.Err()
}

func (s *Store) ensureOccurrences(ctx context.Context, now time.Time) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, timezone, weekday, local_start_minutes,
			preparation_minutes, followup_minutes
		FROM accountability_routines
		WHERE active = 1
	`)
	if err != nil {
		return fmt.Errorf("query active accountability routines: %w", err)
	}
	type schedule struct {
		id, weekday, startMinutes, prepMinutes, followupMinutes int
		timezone                                                string
	}
	var schedules []schedule
	for rows.Next() {
		var item schedule
		if err := rows.Scan(
			&item.id, &item.timezone, &item.weekday,
			&item.startMinutes, &item.prepMinutes,
			&item.followupMinutes,
		); err != nil {
			rows.Close()
			return fmt.Errorf("scan accountability routine schedule: %w", err)
		}
		schedules = append(schedules, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for _, item := range schedules {
		location := routineLocation(item.timezone)
		localNow := now.In(location)
		if int(localNow.Weekday()) != item.weekday {
			continue
		}
		start := time.Date(
			localNow.Year(), localNow.Month(), localNow.Day(),
			item.startMinutes/60, item.startMinutes%60, 0, 0, location,
		)
		preparationAt := start.Add(-time.Duration(item.prepMinutes) * time.Minute)
		if now.Before(preparationAt) {
			continue
		}
		latestMissedStartPrompt := start.Add(
			2 * time.Duration(item.followupMinutes) * time.Minute,
		)
		if now.After(latestMissedStartPrompt) {
			continue
		}
		phase := PhasePreparation
		dueAt := preparationAt
		if !now.Before(start) {
			phase = PhaseStart
			dueAt = start
		}
		stamp := now.UTC().UnixNano()
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO accountability_occurrences (
				routine_id, occurrence_date, scheduled_start_at,
				status, next_action, next_action_at, created_at, updated_at
			) VALUES (?, ?, ?, 'pending', ?, ?, ?, ?)
			ON CONFLICT (routine_id, occurrence_date) DO NOTHING
		`, item.id, localNow.Format("2006-01-02"), start.UTC().UnixNano(),
			string(phase), dueAt.UTC().UnixNano(), stamp, stamp); err != nil {
			return fmt.Errorf("materialize accountability occurrence: %w", err)
		}
	}
	return nil
}

func (s *Store) MarkDelivered(
	ctx context.Context,
	action Action,
	messageID string,
	deliveredAt time.Time,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var nextAction string
	var nextAt any
	var sentColumn string
	switch action.Phase {
	case PhasePreparation:
		nextAction, nextAt = string(PhaseStart), action.ScheduledStart.UTC().UnixNano()
		sentColumn = "preparation_sent_at"
	case PhaseStart:
		nextAction = string(PhaseFollowup)
		nextAt = action.ScheduledStart.Add(action.Followup).UTC().UnixNano()
		sentColumn = "start_sent_at"
	case PhaseFollowup:
		nextAction = string(PhaseEscalation)
		nextAt = action.ScheduledStart.Add(2 * action.Followup).UTC().UnixNano()
		sentColumn = "followup_sent_at"
	case PhaseEscalation:
		nextAction, nextAt = "none", nil
		sentColumn = "escalated_at"
	case PhaseCompletion:
		nextAction, nextAt = "none", nil
		sentColumn = "completion_sent_at"
	default:
		return fmt.Errorf("unknown accountability phase %q", action.Phase)
	}
	nowStamp := deliveredAt.UTC().UnixNano()
	query := fmt.Sprintf(`
		UPDATE accountability_occurrences
		SET %s = ?, next_action = ?, next_action_at = ?, updated_at = ?
		WHERE id = ? AND next_action = ?
	`, sentColumn)
	result, err := tx.ExecContext(
		ctx, query, nowStamp, nextAction, nextAt, nowStamp,
		action.OccurrenceID, string(action.Phase),
	)
	if err != nil {
		return fmt.Errorf("advance accountability occurrence: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return ErrNotActionable
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO accountability_prompt_deliveries (
			message_id, occurrence_id, phase, chat_id, owner_jid,
			buddy_jid, scheduled_for, delivered_at, created_at
		) VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?)
		ON CONFLICT (message_id) DO NOTHING
	`, messageID, action.OccurrenceID, string(action.Phase), action.ChatID,
		action.OwnerJID, action.BuddyJID, action.DueAt.UTC().UnixNano(),
		nowStamp, nowStamp); err != nil {
		return fmt.Errorf("record accountability delivery: %w", err)
	}
	return tx.Commit()
}

func (s *Store) FindDelivery(
	ctx context.Context,
	chatID, messageID string,
) (Delivery, error) {
	var delivery Delivery
	var phase string
	var scheduledStart int64
	var durationMinutes int
	err := s.db.QueryRowContext(ctx, `
		SELECT d.message_id, d.occurrence_id, d.phase, d.chat_id,
			d.owner_jid, owner.canonical_name, r.name, o.status,
			o.scheduled_start_at, r.duration_minutes
		FROM accountability_prompt_deliveries d
		JOIN accountability_occurrences o ON o.id = d.occurrence_id
		JOIN accountability_routines r ON r.id = o.routine_id
		JOIN people owner ON owner.id = r.owner_person_id
		WHERE d.chat_id = ? AND d.message_id = ?
	`, chatID, messageID).Scan(
		&delivery.MessageID, &delivery.OccurrenceID, &phase,
		&delivery.ChatID, &delivery.OwnerJID, &delivery.OwnerName,
		&delivery.RoutineName, &delivery.Status, &scheduledStart,
		&durationMinutes,
	)
	if err != nil {
		return Delivery{}, err
	}
	delivery.Phase = Phase(phase)
	delivery.ScheduledStart = time.Unix(0, scheduledStart).UTC()
	delivery.Duration = time.Duration(durationMinutes) * time.Minute
	return delivery, nil
}

func (s *Store) ApplyReply(
	ctx context.Context,
	delivery Delivery,
	action ReplyAction,
) (ReplyResult, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ReplyResult{}, err
	}
	defer tx.Rollback()
	actedAt := action.ActedAt
	if actedAt.IsZero() {
		actedAt = s.now()
	}
	stamp := actedAt.UTC().UnixNano()

	claim, err := tx.ExecContext(ctx, `
		UPDATE accountability_prompt_deliveries
		SET acted_at = ?, action = ?
		WHERE message_id = ? AND acted_at IS NULL
	`, stamp, action.Kind, delivery.MessageID)
	if err != nil {
		return ReplyResult{}, err
	}
	claimed, err := claim.RowsAffected()
	if err != nil {
		return ReplyResult{}, err
	}
	if claimed == 0 {
		return ReplyResult{}, ErrAlreadyActed
	}

	result := ReplyResult{Kind: action.Kind, RoutineName: delivery.RoutineName}
	var update sql.Result
	switch action.Kind {
	case "started":
		checkAt := actedAt.Add(delivery.Duration)
		update, err = tx.ExecContext(ctx, `
			UPDATE accountability_occurrences
			SET status = 'started', started_at = ?,
				next_action = 'completion', next_action_at = ?, updated_at = ?
			WHERE id = ? AND status = 'pending'
		`, stamp, checkAt.UTC().UnixNano(), stamp, delivery.OccurrenceID)
		result.NextCheckAt = checkAt
	case "done":
		update, err = tx.ExecContext(ctx, `
			UPDATE accountability_occurrences
			SET status = 'completed', completed_at = ?,
				next_action = 'none', next_action_at = NULL, updated_at = ?
			WHERE id = ? AND status = 'started'
		`, stamp, stamp, delivery.OccurrenceID)
	case "snooze":
		update, err = tx.ExecContext(ctx, `
			UPDATE accountability_occurrences
			SET scheduled_start_at = ?, next_action = 'start',
				next_action_at = ?, updated_at = ?
			WHERE id = ? AND status = 'pending'
		`, action.SnoozeUntil.UTC().UnixNano(),
			action.SnoozeUntil.UTC().UnixNano(), stamp, delivery.OccurrenceID)
		result.SnoozeUntil = action.SnoozeUntil
	case "skip":
		reason := strings.TrimSpace(action.Reason)
		if reason == "" {
			return ReplyResult{}, errors.New("skip reason is required")
		}
		update, err = tx.ExecContext(ctx, `
			UPDATE accountability_occurrences
			SET status = 'skipped', skipped_at = ?, skip_reason = ?,
				next_action = 'none', next_action_at = NULL, updated_at = ?
			WHERE id = ? AND status IN ('pending', 'started')
		`, stamp, reason, stamp, delivery.OccurrenceID)
		result.SkipReason = reason
	default:
		return ReplyResult{}, fmt.Errorf("unknown accountability reply %q", action.Kind)
	}
	if err != nil {
		return ReplyResult{}, err
	}
	changed, err := update.RowsAffected()
	if err != nil {
		return ReplyResult{}, err
	}
	if changed == 0 {
		return ReplyResult{}, ErrNotActionable
	}
	if err := tx.Commit(); err != nil {
		return ReplyResult{}, err
	}
	return result, nil
}

func routineLocation(name string) *time.Location {
	location, err := time.LoadLocation(name)
	if err == nil {
		return location
	}
	if name == "Asia/Kolkata" {
		return time.FixedZone("IST", 5*60*60+30*60)
	}
	return time.UTC
}

func nullablePerson(value sql.NullInt64) any {
	if value.Valid {
		return value.Int64
	}
	return nil
}
