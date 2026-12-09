package db

import (
	"context"
	"database/sql"
	"fmt"

	"go.mau.fi/whatsmeow/store/sqlstore"
	_ "modernc.org/sqlite"
)

var createRemindersTable = `
	CREATE TABLE IF NOT EXISTS reminders (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	chat_id TEXT NOT NULL,
	to_id TEXT NOT NULL,
	requested_by TEXT,
	message TEXT NOT NULL,
	remind_at DATETIME NOT NULL,
	body TEXT,
	requester_name TEXT,
	recurrence_kind TEXT NOT NULL DEFAULT 'none'
		CHECK (recurrence_kind IN ('none', 'daily', 'weekdays', 'weekly')),
	recurrence_weekday INTEGER CHECK (recurrence_weekday BETWEEN 0 AND 6),
	active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
	updated_at INTEGER);
	CREATE INDEX IF NOT EXISTS idx_remind_at ON reminders(remind_at);
	`

var createBirthdaysTable = `
	CREATE TABLE IF NOT EXISTS birthdays (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	chat_id TEXT NOT NULL,
	name TEXT NOT NULL,
	birth_date DATE NOT NULL);
	CREATE INDEX IF NOT EXISTS idx_birth_date ON birthdays(birth_date);
	CREATE TABLE IF NOT EXISTS birthday_deliveries (
	birthday_id INTEGER NOT NULL,
	delivery_year INTEGER NOT NULL,
	delivered_at DATETIME NOT NULL,
	PRIMARY KEY (birthday_id, delivery_year),
	FOREIGN KEY (birthday_id) REFERENCES birthdays(id) ON DELETE CASCADE);`

var createOutboundJobsTable = `
	CREATE TABLE IF NOT EXISTS outbound_jobs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	idempotency_key TEXT NOT NULL UNIQUE,
	chat_id TEXT NOT NULL,
	message TEXT NOT NULL,
	mentions_json TEXT NOT NULL DEFAULT '[]',
	message_id TEXT NOT NULL UNIQUE,
	send_at INTEGER NOT NULL,
	next_attempt_at INTEGER NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('pending', 'sending', 'sent', 'failed')),
	attempts INTEGER NOT NULL DEFAULT 0,
	last_error TEXT,
	created_at INTEGER NOT NULL,
	sent_at INTEGER);
	CREATE INDEX IF NOT EXISTS idx_outbound_jobs_due
		ON outbound_jobs(status, next_attempt_at);
	CREATE INDEX IF NOT EXISTS idx_outbound_jobs_status
		ON outbound_jobs(status);`

var createEngagementDeliveriesTable = `
	CREATE TABLE IF NOT EXISTS engagement_deliveries (
		idempotency_key TEXT PRIMARY KEY,
		chat_id TEXT NOT NULL,
		message_id TEXT NOT NULL UNIQUE,
		delivered_at INTEGER NOT NULL
	);`

var createAccountabilityDNDTable = `
	CREATE TABLE IF NOT EXISTS accountability_dnd (
		chat_id TEXT NOT NULL,
		person_id INTEGER NOT NULL,
		until_at INTEGER NOT NULL,
		set_by TEXT NOT NULL,
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (chat_id, person_id),
		FOREIGN KEY (person_id) REFERENCES people(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_accountability_dnd_active
		ON accountability_dnd(chat_id, until_at);`

var createMeetMonitorStateTable = `
	CREATE TABLE IF NOT EXISTS meet_monitor_state (
		meeting_code TEXT PRIMARY KEY,
		session_id TEXT NOT NULL,
		sequence INTEGER NOT NULL,
		snapshot_json TEXT NOT NULL,
		joined_at_json TEXT NOT NULL DEFAULT '{}',
		snapshot_hash TEXT NOT NULL,
		extension_version TEXT NOT NULL,
		forwarding_enabled INTEGER NOT NULL CHECK (forwarding_enabled IN (0, 1)),
		last_heartbeat_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);`

var createMeetMonitorAvailabilityTable = `
	CREATE TABLE IF NOT EXISTS meet_monitor_availability (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		meeting_code TEXT NOT NULL,
		started_at INTEGER NOT NULL,
		ended_at INTEGER
	);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_meet_monitor_availability_open
		ON meet_monitor_availability(meeting_code)
		WHERE ended_at IS NULL;
	CREATE INDEX IF NOT EXISTS idx_meet_monitor_availability_range
		ON meet_monitor_availability(meeting_code, started_at, ended_at);`

var createAttendanceSpansTable = `
	CREATE TABLE IF NOT EXISTS attendance_spans (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		meeting_code TEXT NOT NULL,
		participant_id TEXT NOT NULL,
		meet_name TEXT NOT NULL,
		normalized_name TEXT NOT NULL,
		joined_at INTEGER NOT NULL,
		left_at INTEGER,
		end_reason TEXT CHECK (end_reason IN ('left', 'monitor_gap')),
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		UNIQUE (meeting_code, participant_id, joined_at)
	);
	CREATE INDEX IF NOT EXISTS idx_attendance_spans_range
		ON attendance_spans(meeting_code, joined_at, left_at);
	CREATE INDEX IF NOT EXISTS idx_attendance_spans_participant
		ON attendance_spans(meeting_code, normalized_name, joined_at);`

var createAttendanceMediaSpansTable = `
	CREATE TABLE IF NOT EXISTS attendance_media_spans (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		attendance_span_id INTEGER NOT NULL,
		meeting_code TEXT NOT NULL,
		participant_id TEXT NOT NULL,
		meet_name TEXT NOT NULL,
		normalized_name TEXT NOT NULL,
		kind TEXT NOT NULL CHECK (kind IN ('camera', 'microphone')),
		state TEXT NOT NULL CHECK (
			state IN ('on', 'off', 'unmuted', 'muted')
		),
		started_at INTEGER NOT NULL,
		ended_at INTEGER,
		end_reason TEXT CHECK (
			end_reason IN ('changed', 'left', 'monitor_gap')
		),
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		FOREIGN KEY (attendance_span_id)
			REFERENCES attendance_spans(id) ON DELETE CASCADE,
		UNIQUE (attendance_span_id, kind, started_at)
	);
	CREATE INDEX IF NOT EXISTS idx_attendance_media_range
		ON attendance_media_spans(meeting_code, started_at, ended_at);
	CREATE INDEX IF NOT EXISTS idx_attendance_media_participant
		ON attendance_media_spans(
			meeting_code, normalized_name, kind, started_at
		);`

var createAttendanceLoginChallengesTable = `
	CREATE TABLE IF NOT EXISTS attendance_login_challenges (
		id TEXT PRIMARY KEY,
		person_id INTEGER,
		phone_hash TEXT NOT NULL,
		code_hash TEXT NOT NULL,
		masked_phone TEXT NOT NULL,
		attempts INTEGER NOT NULL DEFAULT 0,
		expires_at INTEGER NOT NULL,
		consumed_at INTEGER,
		created_at INTEGER NOT NULL,
		FOREIGN KEY (person_id) REFERENCES people(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_attendance_login_phone_created
		ON attendance_login_challenges(phone_hash, created_at);
	CREATE INDEX IF NOT EXISTS idx_attendance_login_expiry
		ON attendance_login_challenges(expires_at);`

var createIdentityTables = `
	CREATE TABLE IF NOT EXISTS people (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		username TEXT NOT NULL COLLATE NOCASE UNIQUE,
		canonical_name TEXT NOT NULL,
		whatsapp_jid TEXT NOT NULL UNIQUE,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE IF NOT EXISTS meet_aliases (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		person_id INTEGER NOT NULL,
		alias TEXT NOT NULL,
		normalized_alias TEXT NOT NULL UNIQUE,
		created_at INTEGER NOT NULL,
		FOREIGN KEY (person_id) REFERENCES people(id) ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_meet_aliases_person
		ON meet_aliases(person_id);
	CREATE TABLE IF NOT EXISTS identity_change_requests (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		person_id INTEGER NOT NULL,
		requested_username TEXT NOT NULL,
		requested_canonical_name TEXT NOT NULL,
		requested_whatsapp_jid TEXT NOT NULL,
		requested_meet_aliases_json TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending'
			CHECK (status IN ('pending', 'approved', 'rejected')),
		submitted_at INTEGER NOT NULL,
		reviewed_at INTEGER,
		reviewed_by TEXT,
		rejection_reason TEXT,
		FOREIGN KEY (person_id) REFERENCES people(id) ON DELETE CASCADE
	);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_identity_change_pending_person
		ON identity_change_requests(person_id) WHERE status = 'pending';
	CREATE INDEX IF NOT EXISTS idx_identity_change_status
		ON identity_change_requests(status, submitted_at);`

var createMeetRemindersTable = `
	CREATE TABLE IF NOT EXISTS meet_reminders (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		source_key TEXT NOT NULL UNIQUE,
		meeting_code TEXT NOT NULL,
		requester_person_id INTEGER NOT NULL,
		target_person_id INTEGER NOT NULL,
		whatsapp_chat_id TEXT NOT NULL,
		body TEXT NOT NULL,
		remind_at INTEGER NOT NULL,
		whatsapp_delivered_at INTEGER,
		meet_status TEXT NOT NULL DEFAULT 'pending'
			CHECK (meet_status IN ('pending', 'queued', 'skipped_absent', 'skipped_offline')),
		completed_at INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		recurrence_kind TEXT NOT NULL DEFAULT 'none'
			CHECK (recurrence_kind IN ('none', 'daily', 'weekdays', 'weekly')),
		recurrence_weekday INTEGER CHECK (recurrence_weekday BETWEEN 0 AND 6),
		FOREIGN KEY (requester_person_id) REFERENCES people(id) ON DELETE RESTRICT,
		FOREIGN KEY (target_person_id) REFERENCES people(id) ON DELETE RESTRICT
	);
	CREATE INDEX IF NOT EXISTS idx_meet_reminders_due
		ON meet_reminders(completed_at, remind_at);`

var createReminderDeliveriesTable = `
	CREATE TABLE IF NOT EXISTS reminder_deliveries (
		message_id TEXT PRIMARY KEY,
		source_type TEXT NOT NULL CHECK (source_type IN ('whatsapp', 'meet')),
		reminder_id INTEGER NOT NULL,
		chat_id TEXT NOT NULL,
		requester_jid TEXT NOT NULL,
		target_jid TEXT NOT NULL,
		scheduled_for INTEGER NOT NULL,
		delivered_at INTEGER NOT NULL,
		created_at INTEGER NOT NULL,
		acted_at INTEGER
	);
	CREATE INDEX IF NOT EXISTS idx_reminder_deliveries_source
		ON reminder_deliveries(source_type, reminder_id, delivered_at);`

var createAccountabilityTables = `
	CREATE TABLE IF NOT EXISTS accountability_routines (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		chat_id TEXT NOT NULL,
		owner_person_id INTEGER NOT NULL,
		buddy_person_id INTEGER,
		name TEXT NOT NULL,
		weekday INTEGER NOT NULL CHECK (weekday BETWEEN 0 AND 6),
		local_start_minutes INTEGER NOT NULL CHECK (
			local_start_minutes BETWEEN 0 AND 1439
		),
		timezone TEXT NOT NULL,
		preparation_minutes INTEGER NOT NULL CHECK (preparation_minutes >= 0),
		followup_minutes INTEGER NOT NULL CHECK (followup_minutes >= 0),
		duration_minutes INTEGER NOT NULL CHECK (duration_minutes > 0),
		active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
		paused_until INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		FOREIGN KEY (owner_person_id) REFERENCES people(id) ON DELETE CASCADE,
		FOREIGN KEY (buddy_person_id) REFERENCES people(id) ON DELETE SET NULL,
		UNIQUE (
			chat_id, owner_person_id, name, weekday, local_start_minutes
		)
	);
	CREATE INDEX IF NOT EXISTS idx_accountability_routines_active
		ON accountability_routines(active, weekday);

	CREATE TABLE IF NOT EXISTS accountability_occurrences (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		routine_id INTEGER NOT NULL,
		occurrence_date TEXT NOT NULL,
		scheduled_start_at INTEGER NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending'
			CHECK (status IN ('pending', 'started', 'completed', 'skipped')),
		next_action TEXT NOT NULL
			CHECK (next_action IN (
				'preparation', 'start', 'followup', 'escalation',
				'completion', 'none'
			)),
		next_action_at INTEGER,
		started_at INTEGER,
		completed_at INTEGER,
		skipped_at INTEGER,
		skip_reason TEXT,
		duration_override_minutes INTEGER CHECK (
			duration_override_minutes IS NULL OR duration_override_minutes > 0
		),
		preparation_sent_at INTEGER,
		start_sent_at INTEGER,
		followup_sent_at INTEGER,
		escalated_at INTEGER,
		completion_sent_at INTEGER,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		FOREIGN KEY (routine_id) REFERENCES accountability_routines(id)
			ON DELETE CASCADE,
		UNIQUE (routine_id, occurrence_date),
		CHECK (status != 'skipped' OR (
			skip_reason IS NOT NULL AND length(trim(skip_reason)) > 0
		))
	);
	CREATE INDEX IF NOT EXISTS idx_accountability_occurrences_due
		ON accountability_occurrences(next_action, next_action_at);

	CREATE TABLE IF NOT EXISTS accountability_prompt_deliveries (
		message_id TEXT PRIMARY KEY,
		occurrence_id INTEGER NOT NULL,
		phase TEXT NOT NULL CHECK (phase IN (
			'preparation', 'start', 'followup', 'escalation', 'completion'
		)),
		chat_id TEXT NOT NULL,
		owner_jid TEXT NOT NULL,
		buddy_jid TEXT,
		scheduled_for INTEGER NOT NULL,
		delivered_at INTEGER NOT NULL,
		acted_at INTEGER,
		action TEXT,
		created_at INTEGER NOT NULL,
		FOREIGN KEY (occurrence_id) REFERENCES accountability_occurrences(id)
			ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_accountability_deliveries_occurrence
		ON accountability_prompt_deliveries(occurrence_id, delivered_at);

	CREATE TABLE IF NOT EXISTS accountability_calendar_instances (
		calendar_id TEXT NOT NULL,
		event_id TEXT NOT NULL,
		occurrence_id INTEGER NOT NULL,
		event_start_at INTEGER NOT NULL,
		last_seen_at INTEGER NOT NULL,
		PRIMARY KEY (calendar_id, event_id),
		FOREIGN KEY (occurrence_id) REFERENCES accountability_occurrences(id)
			ON DELETE CASCADE
	);
	CREATE INDEX IF NOT EXISTS idx_accountability_calendar_window
		ON accountability_calendar_instances(
			calendar_id, event_start_at, last_seen_at
		);`

func SetupDB(ctx context.Context, path string) (*sqlstore.Container, *sql.DB, error) {
	database, err := sql.Open("sqlite", "file:"+path+"?_foreign_keys=on")
	if err != nil {
		return nil, nil, fmt.Errorf("open database: %w", err)
	}
	database.SetMaxOpenConns(1)
	database.SetMaxIdleConns(1)

	container := sqlstore.NewWithDB(database, "sqlite3", nil)

	if err := container.Upgrade(ctx); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("upgrade whatsmeow store: %w", err)
	}

	_, err = database.ExecContext(ctx, createRemindersTable)
	if err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create reminders schema: %w", err)
	}
	if err := migrateReminderRequester(ctx, database); err != nil {
		database.Close()
		return nil, nil, err
	}

	_, err = database.ExecContext(ctx, createBirthdaysTable)
	if err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create birthdays schema: %w", err)
	}

	_, err = database.ExecContext(ctx, createOutboundJobsTable)
	if err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create outbound jobs schema: %w", err)
	}
	if err := addColumnIfMissing(
		ctx,
		database,
		"outbound_jobs",
		"mentions_json",
		"TEXT NOT NULL DEFAULT '[]'",
	); err != nil {
		database.Close()
		return nil, nil, err
	}
	if _, err = database.ExecContext(ctx, createEngagementDeliveriesTable); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create engagement deliveries schema: %w", err)
	}

	_, err = database.ExecContext(ctx, createMeetMonitorStateTable)
	if err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create meet monitor state schema: %w", err)
	}
	if err := addColumnIfMissing(
		ctx,
		database,
		"meet_monitor_state",
		"joined_at_json",
		"TEXT NOT NULL DEFAULT '{}'",
	); err != nil {
		database.Close()
		return nil, nil, err
	}
	if _, err = database.ExecContext(ctx, createMeetMonitorAvailabilityTable); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create meet monitor availability schema: %w", err)
	}
	if _, err = database.ExecContext(ctx, createAttendanceSpansTable); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create attendance spans schema: %w", err)
	}
	if _, err = database.ExecContext(ctx, createAttendanceMediaSpansTable); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create attendance media spans schema: %w", err)
	}

	_, err = database.ExecContext(ctx, createIdentityTables)
	if err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create identity schema: %w", err)
	}
	if _, err = database.ExecContext(ctx, createAccountabilityDNDTable); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create accountability DND schema: %w", err)
	}
	if _, err = database.ExecContext(ctx, createAttendanceLoginChallengesTable); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create attendance login schema: %w", err)
	}

	_, err = database.ExecContext(ctx, createMeetRemindersTable)
	if err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create Meet reminders schema: %w", err)
	}
	if err := migrateMeetReminderRecurrence(ctx, database); err != nil {
		database.Close()
		return nil, nil, err
	}

	if _, err = database.ExecContext(ctx, createReminderDeliveriesTable); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create reminder deliveries schema: %w", err)
	}
	if err := addColumnIfMissing(
		ctx, database, "reminder_deliveries", "acted_at", "INTEGER",
	); err != nil {
		database.Close()
		return nil, nil, err
	}
	if _, err = database.ExecContext(ctx, createAccountabilityTables); err != nil {
		database.Close()
		return nil, nil, fmt.Errorf("create accountability schema: %w", err)
	}
	if err := addColumnIfMissing(
		ctx,
		database,
		"accountability_routines",
		"paused_until",
		"INTEGER",
	); err != nil {
		database.Close()
		return nil, nil, err
	}
	if err := addColumnIfMissing(
		ctx,
		database,
		"accountability_occurrences",
		"duration_override_minutes",
		"INTEGER",
	); err != nil {
		database.Close()
		return nil, nil, err
	}

	return container, database, nil
}

func migrateReminderRequester(ctx context.Context, database *sql.DB) error {
	columns := []struct {
		name       string
		definition string
	}{
		{"requested_by", "TEXT"},
		{"body", "TEXT"},
		{"requester_name", "TEXT"},
		{"recurrence_kind", "TEXT NOT NULL DEFAULT 'none' CHECK (recurrence_kind IN ('none', 'daily', 'weekdays', 'weekly'))"},
		{"recurrence_weekday", "INTEGER CHECK (recurrence_weekday BETWEEN 0 AND 6)"},
		{"active", "INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1))"},
		{"updated_at", "INTEGER"},
	}
	for _, column := range columns {
		if err := addColumnIfMissing(ctx, database, "reminders", column.name, column.definition); err != nil {
			return err
		}
	}
	if _, err := database.ExecContext(ctx, `
		UPDATE reminders
		SET requested_by = to_id
		WHERE requested_by IS NULL
	`); err != nil {
		return fmt.Errorf("backfill reminders requested_by: %w", err)
	}
	if _, err := database.ExecContext(ctx, `
		CREATE INDEX IF NOT EXISTS idx_reminders_requester_chat
		ON reminders(requested_by, chat_id)
	`); err != nil {
		return fmt.Errorf("index reminders requester and chat: %w", err)
	}
	return nil
}

func migrateMeetReminderRecurrence(ctx context.Context, database *sql.DB) error {
	for _, column := range []struct {
		name       string
		definition string
	}{
		{"recurrence_kind", "TEXT NOT NULL DEFAULT 'none' CHECK (recurrence_kind IN ('none', 'daily', 'weekdays', 'weekly'))"},
		{"recurrence_weekday", "INTEGER CHECK (recurrence_weekday BETWEEN 0 AND 6)"},
	} {
		if err := addColumnIfMissing(ctx, database, "meet_reminders", column.name, column.definition); err != nil {
			return err
		}
	}
	return nil
}

func addColumnIfMissing(
	ctx context.Context,
	database *sql.DB,
	table, column, definition string,
) error {
	var count int
	if err := database.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM pragma_table_info(?)
		WHERE name = ?
	`, table, column).Scan(&count); err != nil {
		return fmt.Errorf("inspect %s schema: %w", table, err)
	}
	if count != 0 {
		return nil
	}
	if _, err := database.ExecContext(
		ctx,
		fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, definition),
	); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, column, err)
	}
	return nil
}
