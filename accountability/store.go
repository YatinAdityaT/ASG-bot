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

type RoutineSchedule struct {
	Routine
	OwnerName   string
	BuddyName   string
	Active      bool
	PausedUntil *time.Time
}

type Action struct {
	OccurrenceID    int64
	RoutineID       int64
	Phase           Phase
	DueAt           time.Time
	ScheduledStart  time.Time
	ChatID          string
	RoutineName     string
	OwnerName       string
	OwnerJID        string
	BuddyName       string
	BuddyJID        string
	Duration        time.Duration
	Followup        time.Duration
	PreparationSent bool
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

func (s *Store) ListRoutines(
	ctx context.Context,
	chatID string,
) ([]RoutineSchedule, error) {
	return s.listRoutines(ctx, chatID, 0)
}

func (s *Store) ListRoutinesForOwner(
	ctx context.Context,
	chatID string,
	ownerPersonID int64,
) ([]RoutineSchedule, error) {
	return s.listRoutines(ctx, chatID, ownerPersonID)
}

func (s *Store) listRoutines(
	ctx context.Context,
	chatID string,
	ownerPersonID int64,
) ([]RoutineSchedule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.chat_id, r.owner_person_id, r.buddy_person_id,
			r.name, r.weekday, r.local_start_minutes, r.timezone,
			r.preparation_minutes, r.followup_minutes, r.duration_minutes,
			r.active, r.paused_until, owner.canonical_name,
			COALESCE(buddy.canonical_name, '')
		FROM accountability_routines AS r
		JOIN people AS owner ON owner.id = r.owner_person_id
		LEFT JOIN people AS buddy ON buddy.id = r.buddy_person_id
		WHERE r.chat_id = ?
			AND (? = 0 OR r.owner_person_id = ?)
		ORDER BY r.name COLLATE NOCASE, r.weekday, r.local_start_minutes
	`, strings.TrimSpace(chatID), ownerPersonID, ownerPersonID)
	if err != nil {
		return nil, fmt.Errorf("list accountability routines: %w", err)
	}
	defer rows.Close()

	routines := make([]RoutineSchedule, 0)
	for rows.Next() {
		var (
			routine     RoutineSchedule
			pausedUntil sql.NullInt64
		)
		if err := rows.Scan(
			&routine.ID,
			&routine.ChatID,
			&routine.OwnerPersonID,
			&routine.BuddyPersonID,
			&routine.Name,
			&routine.Weekday,
			&routine.LocalStartMinutes,
			&routine.Timezone,
			&routine.PreparationMinutes,
			&routine.FollowupMinutes,
			&routine.DurationMinutes,
			&routine.Active,
			&pausedUntil,
			&routine.OwnerName,
			&routine.BuddyName,
		); err != nil {
			return nil, fmt.Errorf("scan accountability routine: %w", err)
		}
		if pausedUntil.Valid {
			value := time.Unix(0, pausedUntil.Int64).UTC()
			routine.PausedUntil = &value
		}
		routines = append(routines, routine)
	}
	return routines, rows.Err()
}

func (s *Store) RoutineChatsForOwner(
	ctx context.Context,
	ownerPersonID int64,
) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT chat_id
		FROM accountability_routines
		WHERE owner_person_id = ? AND active = 1
		ORDER BY chat_id
	`, ownerPersonID)
	if err != nil {
		return nil, fmt.Errorf("list owner's routine chats: %w", err)
	}
	defer rows.Close()
	result := make([]string, 0)
	for rows.Next() {
		var chatID string
		if err := rows.Scan(&chatID); err != nil {
			return nil, err
		}
		result = append(result, chatID)
	}
	return result, rows.Err()
}

func (s *Store) SetRoutineSchedule(
	ctx context.Context,
	chatID, name string,
	weekdays []time.Weekday,
	localStartMinutes int,
) error {
	return s.setRoutineSchedule(
		ctx,
		chatID,
		name,
		weekdays,
		localStartMinutes,
		0,
	)
}

func (s *Store) SetRoutineScheduleForOwner(
	ctx context.Context,
	chatID, name string,
	weekdays []time.Weekday,
	localStartMinutes int,
	ownerPersonID int64,
) error {
	return s.setRoutineSchedule(
		ctx,
		chatID,
		name,
		weekdays,
		localStartMinutes,
		ownerPersonID,
	)
}

func (s *Store) setRoutineSchedule(
	ctx context.Context,
	chatID, name string,
	weekdays []time.Weekday,
	localStartMinutes int,
	ownerPersonID int64,
) error {
	if len(weekdays) == 0 ||
		localStartMinutes < 0 ||
		localStartMinutes > 1439 {
		return errors.New("invalid routine schedule")
	}
	chatID = strings.TrimSpace(chatID)
	name = strings.TrimSpace(name)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var template Routine
	err = tx.QueryRowContext(ctx, `
		SELECT id, chat_id, owner_person_id, buddy_person_id, name,
			weekday, local_start_minutes, timezone, preparation_minutes,
			followup_minutes, duration_minutes
		FROM accountability_routines
		WHERE chat_id = ? AND name = ? COLLATE NOCASE
			AND (? = 0 OR owner_person_id = ?)
		ORDER BY active DESC, id
		LIMIT 1
	`, chatID, name, ownerPersonID, ownerPersonID).Scan(
		&template.ID,
		&template.ChatID,
		&template.OwnerPersonID,
		&template.BuddyPersonID,
		&template.Name,
		&template.Weekday,
		&template.LocalStartMinutes,
		&template.Timezone,
		&template.PreparationMinutes,
		&template.FollowupMinutes,
		&template.DurationMinutes,
	)
	if err != nil {
		return err
	}
	stamp := s.now().UTC().UnixNano()
	if _, err := tx.ExecContext(ctx, `
		UPDATE accountability_routines
		SET active = 0, updated_at = ?
		WHERE chat_id = ? AND name = ? COLLATE NOCASE
			AND (? = 0 OR owner_person_id = ?)
	`, stamp, chatID, name, ownerPersonID, ownerPersonID); err != nil {
		return fmt.Errorf("deactivate prior routine schedule: %w", err)
	}
	for _, weekday := range weekdays {
		var id int64
		err := tx.QueryRowContext(ctx, `
			SELECT id
			FROM accountability_routines
			WHERE chat_id = ? AND name = ? COLLATE NOCASE
				AND weekday = ? AND local_start_minutes = ?
				AND (? = 0 OR owner_person_id = ?)
			ORDER BY id
			LIMIT 1
		`, chatID, name, int(weekday), localStartMinutes,
			ownerPersonID, ownerPersonID).Scan(&id)
		switch {
		case err == nil:
			_, err = tx.ExecContext(ctx, `
				UPDATE accountability_routines
				SET active = 1, paused_until = NULL, updated_at = ?
				WHERE id = ?
			`, stamp, id)
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, `
				INSERT INTO accountability_routines (
					chat_id, owner_person_id, buddy_person_id, name,
					weekday, local_start_minutes, timezone,
					preparation_minutes, followup_minutes, duration_minutes,
					active, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
			`, chatID, template.OwnerPersonID, nullablePerson(template.BuddyPersonID),
				template.Name, int(weekday), localStartMinutes,
				template.Timezone, template.PreparationMinutes,
				template.FollowupMinutes, template.DurationMinutes,
				stamp, stamp)
		}
		if err != nil {
			return fmt.Errorf("save routine schedule: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) PauseRoutine(
	ctx context.Context,
	chatID, name string,
	until time.Time,
) (int64, error) {
	return s.pauseRoutine(ctx, chatID, name, until, 0)
}

func (s *Store) PauseRoutineForOwner(
	ctx context.Context,
	chatID, name string,
	until time.Time,
	ownerPersonID int64,
) (int64, error) {
	return s.pauseRoutine(ctx, chatID, name, until, ownerPersonID)
}

func (s *Store) pauseRoutine(
	ctx context.Context,
	chatID, name string,
	until time.Time,
	ownerPersonID int64,
) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stamp := s.now().UTC().UnixNano()
	result, err := tx.ExecContext(ctx, `
		UPDATE accountability_routines
		SET paused_until = ?, updated_at = ?
		WHERE chat_id = ? AND name = ? COLLATE NOCASE AND active = 1
			AND (? = 0 OR owner_person_id = ?)
	`, until.UTC().UnixNano(), stamp,
		strings.TrimSpace(chatID), strings.TrimSpace(name),
		ownerPersonID, ownerPersonID)
	if err != nil {
		return 0, fmt.Errorf("pause accountability routine: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE accountability_occurrences
		SET status = 'skipped',
			next_action = 'none',
			next_action_at = NULL,
			skipped_at = ?,
			skip_reason = 'routine paused',
			updated_at = ?
		WHERE status = 'pending'
			AND scheduled_start_at < ?
			AND routine_id IN (
				SELECT id
				FROM accountability_routines
				WHERE chat_id = ? AND name = ? COLLATE NOCASE
					AND (? = 0 OR owner_person_id = ?)
			)
	`, stamp, stamp, until.UTC().UnixNano(),
		strings.TrimSpace(chatID), strings.TrimSpace(name),
		ownerPersonID, ownerPersonID); err != nil {
		return 0, fmt.Errorf("skip paused routine occurrences: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return changed, nil
}

func (s *Store) MoveOccurrence(
	ctx context.Context,
	chatID, name string,
	date time.Time,
	start time.Time,
) error {
	return s.overrideOccurrence(ctx, chatID, name, date, start, false, 0)
}

func (s *Store) MoveOccurrenceForOwner(
	ctx context.Context,
	chatID, name string,
	date time.Time,
	start time.Time,
	ownerPersonID int64,
) error {
	return s.overrideOccurrence(
		ctx, chatID, name, date, start, false, ownerPersonID,
	)
}

func (s *Store) SkipOccurrence(
	ctx context.Context,
	chatID, name string,
	date time.Time,
) error {
	return s.overrideOccurrence(
		ctx, chatID, name, date, time.Time{}, true, 0,
	)
}

func (s *Store) SkipOccurrenceForOwner(
	ctx context.Context,
	chatID, name string,
	date time.Time,
	ownerPersonID int64,
) error {
	return s.overrideOccurrence(
		ctx, chatID, name, date, time.Time{}, true, ownerPersonID,
	)
}

func (s *Store) overrideOccurrence(
	ctx context.Context,
	chatID, name string,
	date, start time.Time,
	skip bool,
	ownerPersonID int64,
) error {
	chatID = strings.TrimSpace(chatID)
	name = strings.TrimSpace(name)
	location := date.Location()
	dateKey := date.In(location).Format("2006-01-02")
	var (
		routineID  int64
		prepMinute int
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, preparation_minutes
		FROM accountability_routines
		WHERE chat_id = ? AND name = ? COLLATE NOCASE
			AND (? = 0 OR owner_person_id = ?)
		ORDER BY (weekday = ?) DESC, active DESC, id
		LIMIT 1
	`, chatID, name, ownerPersonID, ownerPersonID,
		int(date.In(location).Weekday())).Scan(
		&routineID,
		&prepMinute,
	)
	if err != nil {
		return err
	}
	stamp := s.now().UTC().UnixNano()
	if skip {
		if start.IsZero() {
			start = time.Date(
				date.Year(), date.Month(), date.Day(),
				0, 0, 0, 0, location,
			)
		}
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO accountability_occurrences (
				routine_id, occurrence_date, scheduled_start_at,
				status, next_action, next_action_at, skipped_at,
				skip_reason, created_at, updated_at
			) VALUES (?, ?, ?, 'skipped', 'none', NULL, ?, 'scheduled skip', ?, ?)
			ON CONFLICT (routine_id, occurrence_date) DO UPDATE SET
				status = 'skipped',
				next_action = 'none',
				next_action_at = NULL,
				skipped_at = excluded.skipped_at,
				skip_reason = excluded.skip_reason,
				updated_at = excluded.updated_at
		`, routineID, dateKey, start.UTC().UnixNano(), stamp, stamp, stamp)
		return err
	}
	preparationAt := start.Add(-time.Duration(prepMinute) * time.Minute)
	dueAt := preparationAt
	phase := PhasePreparation
	if !s.now().Before(start) || prepMinute == 0 {
		dueAt = start
		phase = PhaseStart
	} else if s.now().After(preparationAt) {
		dueAt = s.now()
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO accountability_occurrences (
			routine_id, occurrence_date, scheduled_start_at,
			status, next_action, next_action_at, created_at, updated_at
		) VALUES (?, ?, ?, 'pending', ?, ?, ?, ?)
		ON CONFLICT (routine_id, occurrence_date) DO UPDATE SET
			scheduled_start_at = excluded.scheduled_start_at,
			status = 'pending',
			next_action = excluded.next_action,
			next_action_at = excluded.next_action_at,
			started_at = NULL,
			completed_at = NULL,
			skipped_at = NULL,
			skip_reason = NULL,
			updated_at = excluded.updated_at
	`, routineID, dateKey, start.UTC().UnixNano(), string(phase),
		dueAt.UTC().UnixNano(), stamp, stamp)
	return err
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
			COALESCE(buddy.whatsapp_jid, ''),
			COALESCE(o.duration_override_minutes, r.duration_minutes),
			r.followup_minutes, o.preparation_sent_at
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
		var preparationSent sql.NullInt64
		if err := rows.Scan(
			&action.OccurrenceID, &action.RoutineID, &phase, &dueAt,
			&scheduledStart, &action.ChatID, &action.RoutineName,
			&action.OwnerName, &action.OwnerJID, &action.BuddyName,
			&action.BuddyJID, &durationMinutes, &followupMinutes,
			&preparationSent,
		); err != nil {
			return nil, fmt.Errorf("scan accountability action: %w", err)
		}
		action.Phase = Phase(phase)
		action.DueAt = time.Unix(0, dueAt).UTC()
		action.ScheduledStart = time.Unix(0, scheduledStart).UTC()
		action.Duration = time.Duration(durationMinutes) * time.Minute
		action.Followup = time.Duration(followupMinutes) * time.Minute
		action.PreparationSent = preparationSent.Valid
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
			AND (paused_until IS NULL OR paused_until <= ?)
	`, now.UTC().UnixNano())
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
		if action.PreparationSent || action.BuddyJID == "" {
			nextAction, nextAt = "none", nil
		} else {
			nextAction = string(PhaseEscalation)
			nextAt = action.ScheduledStart.Add(2 * action.Followup).UTC().UnixNano()
		}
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
	if _, err := tx.ExecContext(ctx, `
		UPDATE accountability_prompt_deliveries
		SET acted_at = COALESCE(acted_at, ?),
			action = COALESCE(action, ?)
		WHERE message_id = ?
	`, stamp, action.Kind, delivery.MessageID); err != nil {
		return ReplyResult{}, err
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
