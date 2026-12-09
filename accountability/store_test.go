package accountability

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	appdb "whatsappBot/db"
)

func TestDNDStoreSetsListsAndClearsQuietPeriod(t *testing.T) {
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx, filepath.Join(t.TempDir(), "dnd.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	personID := insertPerson(
		t,
		database,
		"yatin",
		"Yatin",
		"916355442207@s.whatsapp.net",
	)
	now := time.Date(2026, 12, 9, 5, 30, 0, 0, time.UTC)
	until := now.Add(3 * time.Hour)
	store := NewDNDStore(database)
	if err := store.Set(ctx, "accountability@g.us", personID, until, "admin"); err != nil {
		t.Fatal(err)
	}

	entries, err := store.ListActive(ctx, "accountability@g.us", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 ||
		entries[0].Person.Username != "yatin" ||
		!entries[0].Until.Equal(until) {
		t.Fatalf("active DND entries = %#v", entries)
	}
	if entries, err = store.ListActive(ctx, "other@g.us", now); err != nil ||
		len(entries) != 0 {
		t.Fatalf("other-group DND entries = %#v, %v", entries, err)
	}
	if entries, err = store.ListActive(ctx, "accountability@g.us", until); err != nil ||
		len(entries) != 0 {
		t.Fatalf("expired DND entries = %#v, %v", entries, err)
	}
	cleared, err := store.Clear(ctx, "accountability@g.us", personID)
	if err != nil || !cleared {
		t.Fatalf("Clear() = %v, %v", cleared, err)
	}
}

func TestRoutineTransitionsFromPreparationToActualStartCompletion(t *testing.T) {
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx, filepath.Join(t.TempDir(), "accountability.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	ownerID := insertPerson(t, database, "yatin", "Yatin", "91-owner@s.whatsapp.net")
	buddyID := insertPerson(t, database, "disha", "Disha", "91-buddy@s.whatsapp.net")

	store := NewStore(database)
	now := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC) // 8:00 AM IST
	store.now = func() time.Time { return now }
	_, err = store.UpsertRoutine(ctx, Routine{
		ChatID:             "fitness@g.us",
		OwnerPersonID:      ownerID,
		BuddyPersonID:      sql.NullInt64{Int64: buddyID, Valid: true},
		Name:               "walk to office",
		Weekday:            time.Monday,
		LocalStartMinutes:  8*60 + 30,
		Timezone:           "Asia/Kolkata",
		PreparationMinutes: 30,
		FollowupMinutes:    15,
		DurationMinutes:    60,
	})
	if err != nil {
		t.Fatal(err)
	}

	actions := due(t, store, ctx, now)
	if len(actions) != 1 || actions[0].Phase != PhasePreparation {
		t.Fatalf("preparation actions = %#v", actions)
	}
	if err := store.MarkDelivered(ctx, actions[0], "PREP", now); err != nil {
		t.Fatal(err)
	}

	startAt := now.Add(30 * time.Minute)
	actions = due(t, store, ctx, startAt)
	if len(actions) != 1 || actions[0].Phase != PhaseStart {
		t.Fatalf("start actions = %#v", actions)
	}
	if err := store.MarkDelivered(ctx, actions[0], "START", startAt); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkDelivered(ctx, actions[0], "START", startAt); !errors.Is(err, ErrNotActionable) {
		t.Fatalf("duplicate transition error = %v, want ErrNotActionable", err)
	}

	delivery, err := store.FindDelivery(ctx, "fitness@g.us", "START")
	if err != nil {
		t.Fatal(err)
	}
	actualStart := startAt.Add(5 * time.Minute)
	result, err := store.ApplyReply(ctx, delivery, ReplyAction{
		Kind:    "started",
		ActedAt: actualStart,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCompletion := actualStart.Add(time.Hour)
	if !result.NextCheckAt.Equal(wantCompletion) {
		t.Fatalf("completion = %v, want %v", result.NextCheckAt, wantCompletion)
	}

	actions = due(t, store, ctx, wantCompletion)
	if len(actions) != 1 || actions[0].Phase != PhaseCompletion {
		t.Fatalf("completion actions = %#v", actions)
	}
	if err := store.MarkDelivered(
		ctx, actions[0], "COMPLETE", wantCompletion,
	); err != nil {
		t.Fatal(err)
	}
	completion, err := store.FindDelivery(ctx, "fitness@g.us", "COMPLETE")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyReply(ctx, completion, ReplyAction{
		Kind:    "done",
		ActedAt: wantCompletion.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if actions := due(t, store, ctx, wantCompletion.Add(time.Hour)); len(actions) != 0 {
		t.Fatalf("actions after completion = %#v", actions)
	}
}

func TestSkipRequiresReasonWithoutConsumingPrompt(t *testing.T) {
	store, ctx, action := testStartAction(t)
	if err := store.MarkDelivered(ctx, action, "START-SKIP", action.DueAt); err != nil {
		t.Fatal(err)
	}
	delivery, err := store.FindDelivery(ctx, action.ChatID, "START-SKIP")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyReply(ctx, delivery, ReplyAction{
		Kind: "skip",
	}); err == nil {
		t.Fatal("blank skip reason unexpectedly succeeded")
	}
	result, err := store.ApplyReply(ctx, delivery, ReplyAction{
		Kind:   "skip",
		Reason: "recovering from a cold",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SkipReason != "recovering from a cold" {
		t.Fatalf("skip reason = %q", result.SkipReason)
	}
}

func TestRoutineDoesNotCatchUpAfterMissedStartWindow(t *testing.T) {
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx, filepath.Join(t.TempDir(), "accountability.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	ownerID := insertPerson(
		t, database, "yatin", "Yatin", "owner@s.whatsapp.net",
	)
	store := NewStore(database)
	now := time.Date(2026, 12, 2, 8, 30, 0, 0, time.UTC) // 2:00 PM IST
	store.now = func() time.Time { return now }
	if _, err := store.UpsertRoutine(ctx, Routine{
		ChatID:             "fitness@g.us",
		OwnerPersonID:      ownerID,
		Name:               "Walk to office",
		Weekday:            time.Wednesday,
		LocalStartMinutes:  8*60 + 30,
		Timezone:           "Asia/Kolkata",
		PreparationMinutes: 30,
		FollowupMinutes:    15,
		DurationMinutes:    60,
	}); err != nil {
		t.Fatal(err)
	}
	if actions := due(t, store, ctx, now); len(actions) != 0 {
		t.Fatalf("late routine actions = %#v, want none", actions)
	}
	var occurrences int
	if err := database.QueryRow(
		"SELECT COUNT(*) FROM accountability_occurrences",
	).Scan(&occurrences); err != nil {
		t.Fatal(err)
	}
	if occurrences != 0 {
		t.Fatalf("late routine occurrences = %d, want 0", occurrences)
	}
}

func testStartAction(t *testing.T) (*Store, context.Context, Action) {
	t.Helper()
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx, filepath.Join(t.TempDir(), "accountability.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	ownerID := insertPerson(t, database, "yatin", "Yatin", "owner@s.whatsapp.net")
	store := NewStore(database)
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC) // 8:30 AM IST
	store.now = func() time.Time { return now }
	if _, err := store.UpsertRoutine(ctx, Routine{
		ChatID:             "fitness@g.us",
		OwnerPersonID:      ownerID,
		Name:               "walk to office",
		Weekday:            time.Monday,
		LocalStartMinutes:  8*60 + 30,
		Timezone:           "Asia/Kolkata",
		PreparationMinutes: 30,
		FollowupMinutes:    15,
		DurationMinutes:    60,
	}); err != nil {
		t.Fatal(err)
	}
	actions := due(t, store, ctx, now)
	if len(actions) != 1 || actions[0].Phase != PhaseStart {
		t.Fatalf("start actions = %#v", actions)
	}
	return store, ctx, actions[0]
}

func insertPerson(
	t *testing.T,
	database *sql.DB,
	username, name, jid string,
) int64 {
	t.Helper()
	result, err := database.Exec(`
		INSERT INTO people (
			username, canonical_name, whatsapp_jid, created_at, updated_at
		) VALUES (?, ?, ?, 1, 1)
	`, username, name, jid)
	if err != nil {
		t.Fatal(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func due(
	t *testing.T,
	store *Store,
	ctx context.Context,
	now time.Time,
) []Action {
	t.Helper()
	actions, err := store.DueActions(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	return actions
}
