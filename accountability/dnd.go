package accountability

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"whatsappBot/identity"
)

type DNDEntry struct {
	Person identity.Person
	Until  time.Time
	SetBy  string
}

type DNDStore struct {
	database *sql.DB
}

func NewDNDStore(database *sql.DB) *DNDStore {
	return &DNDStore{database: database}
}

func (store *DNDStore) Set(
	ctx context.Context,
	chatID string,
	personID int64,
	until time.Time,
	setBy string,
) error {
	if store == nil || store.database == nil {
		return fmt.Errorf("DND store is unavailable")
	}
	chatID = strings.TrimSpace(chatID)
	setBy = strings.TrimSpace(setBy)
	if chatID == "" || personID <= 0 || until.IsZero() {
		return fmt.Errorf("invalid DND setting")
	}
	_, err := store.database.ExecContext(ctx, `
		INSERT INTO accountability_dnd (
			chat_id, person_id, until_at, set_by, updated_at
		) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (chat_id, person_id) DO UPDATE SET
			until_at = excluded.until_at,
			set_by = excluded.set_by,
			updated_at = excluded.updated_at
	`, chatID, personID, until.UTC().UnixNano(), setBy, time.Now().UTC().UnixNano())
	if err != nil {
		return fmt.Errorf("save accountability DND: %w", err)
	}
	return nil
}

func (store *DNDStore) Clear(
	ctx context.Context,
	chatID string,
	personID int64,
) (bool, error) {
	result, err := store.database.ExecContext(ctx, `
		DELETE FROM accountability_dnd
		WHERE chat_id = ? AND person_id = ?
	`, strings.TrimSpace(chatID), personID)
	if err != nil {
		return false, fmt.Errorf("clear accountability DND: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read cleared accountability DND count: %w", err)
	}
	return affected > 0, nil
}

func (store *DNDStore) ListActive(
	ctx context.Context,
	chatID string,
	now time.Time,
) ([]DNDEntry, error) {
	rows, err := store.database.QueryContext(ctx, `
		SELECT people.id, people.username, people.canonical_name,
			people.whatsapp_jid, dnd.until_at, dnd.set_by
		FROM accountability_dnd AS dnd
		JOIN people ON people.id = dnd.person_id
		WHERE dnd.chat_id = ? AND dnd.until_at > ?
		ORDER BY people.canonical_name COLLATE NOCASE
	`, strings.TrimSpace(chatID), now.UTC().UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list active accountability DND: %w", err)
	}
	defer rows.Close()

	entries := make([]DNDEntry, 0)
	for rows.Next() {
		var entry DNDEntry
		var untilAt int64
		if err := rows.Scan(
			&entry.Person.ID,
			&entry.Person.Username,
			&entry.Person.CanonicalName,
			&entry.Person.WhatsAppJID,
			&untilAt,
			&entry.SetBy,
		); err != nil {
			return nil, fmt.Errorf("scan accountability DND: %w", err)
		}
		entry.Until = time.Unix(0, untilAt).UTC()
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate accountability DND: %w", err)
	}
	return entries, nil
}
