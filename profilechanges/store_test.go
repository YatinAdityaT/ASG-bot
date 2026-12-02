package profilechanges

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	appdb "whatsappBot/db"
)

func TestApprovedProfileChangeAppliesIdentityAndAliasesAtomically(t *testing.T) {
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx, filepath.Join(t.TempDir(), "profile.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	result, err := database.Exec(`
		INSERT INTO people (
			username, canonical_name, whatsapp_jid, created_at, updated_at
		) VALUES ('prakhar', 'Prakhar', '911111111111@s.whatsapp.net', 1, 1)
	`)
	if err != nil {
		t.Fatal(err)
	}
	personID, _ := result.LastInsertId()
	if _, err := database.Exec(`
		INSERT INTO meet_aliases (
			person_id, alias, normalized_alias, created_at
		) VALUES (?, 'Prakhar', 'prakhar', 1)
	`, personID); err != nil {
		t.Fatal(err)
	}

	store := NewStore(database)
	request, err := store.Submit(
		ctx,
		personID,
		"prakhar_s",
		"Prakhar Sinha",
		"+91 78276 34502",
		"Prakhar Sinha\nPrakhar",
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Submit(
		ctx, personID, "other", "Other", "+91 99999 99999", "Other",
	); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("second request error = %v, want ErrPendingExists", err)
	}
	approved, err := store.Approve(ctx, request.ID, "916355442207")
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != "approved" {
		t.Fatalf("status = %q", approved.Status)
	}
	person, err := store.Person(ctx, personID)
	if err != nil {
		t.Fatal(err)
	}
	if person.Username != "prakhar_s" ||
		person.CanonicalName != "Prakhar Sinha" ||
		person.WhatsAppJID != "917827634502@s.whatsapp.net" ||
		len(person.MeetAliases) != 2 {
		t.Fatalf("approved person = %#v", person)
	}
}

func TestApprovalRejectsIdentityOwnedByAnotherPerson(t *testing.T) {
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx, filepath.Join(t.TempDir(), "profile.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	for _, values := range [][]any{
		{"alice", "Alice", "911111111111@s.whatsapp.net"},
		{"bob", "Bob", "922222222222@s.whatsapp.net"},
	} {
		if _, err := database.Exec(`
			INSERT INTO people (
				username, canonical_name, whatsapp_jid, created_at, updated_at
			) VALUES (?, ?, ?, 1, 1)
		`, values...); err != nil {
			t.Fatal(err)
		}
	}
	var aliceID int64
	if err := database.QueryRow(
		"SELECT id FROM people WHERE username = 'alice'",
	).Scan(&aliceID); err != nil {
		t.Fatal(err)
	}
	store := NewStore(database)
	request, err := store.Submit(
		ctx, aliceID, "bob", "Alice", "+91 11111 11111", "Alice",
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(
		ctx, request.ID, "admin",
	); !errors.Is(err, ErrConflict) {
		t.Fatalf("approval error = %v, want ErrConflict", err)
	}
	pending, err := store.PendingForPerson(ctx, aliceID)
	if err != nil || pending == nil {
		t.Fatalf("pending after conflict = %#v, %v", pending, err)
	}
}
