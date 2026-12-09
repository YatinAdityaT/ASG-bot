package scheduler

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whatsappBot/accountability"
	appdb "whatsappBot/db"
)

func TestAccountabilitySchedulerCapsMissedStartPromptsAtThree(t *testing.T) {
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx, filepath.Join(t.TempDir(), "scheduler.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })

	ownerID := insertAccountabilityPerson(
		t, database, "yatin", "Yatin", "owner@s.whatsapp.net",
	)
	buddyID := insertAccountabilityPerson(
		t, database, "disha", "Disha", "buddy@s.whatsapp.net",
	)
	store := accountability.NewStore(database)
	if _, err := store.UpsertRoutine(ctx, accountability.Routine{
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
	}); err != nil {
		t.Fatal(err)
	}

	sender := &fakeSender{}
	registry := &Registry{Providers: []TaskProvider{
		NewAccountabilityProvider(store),
	}}
	sched := NewScheduler(registry, sender, time.Second)
	preparation := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC)
	for index, at := range []time.Time{
		preparation,
		preparation.Add(30 * time.Minute),
		preparation.Add(45 * time.Minute),
		preparation.Add(60 * time.Minute),
	} {
		if err := sched.RunOnce(ctx, at); err != nil {
			t.Fatalf("phase %d: %v", index, err)
		}
		want := index + 1
		if want > 3 {
			want = 3
		}
		if got := sender.count(); got != want {
			t.Fatalf("after phase %d sent %d messages, want %d", index, got, want)
		}
	}
	if err := sched.RunOnce(ctx, preparation.Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := sender.count(); got != 3 {
		t.Fatalf("duplicate phase sent; message count = %d, want 3", got)
	}
}

func TestDailyCorrectivesStartPromptIncludesExercisesAndEveningSnooze(t *testing.T) {
	message, mentions := accountabilityPrompt(accountability.Action{
		Phase:       accountability.PhaseStart,
		RoutineName: "Daily correctives",
		OwnerJID:    "916355442207@s.whatsapp.net",
	})
	for _, expected := range []string{
		"Tall plank to child pose",
		"Thread the needle",
		"Sitting hip rotations",
		"Heel push bridge",
		"Bear plank hold",
		"Wall sit hold",
		"Heel raises",
		"snooze 12h",
	} {
		if !strings.Contains(message, expected) {
			t.Fatalf("correctives prompt missing %q: %s", expected, message)
		}
	}
	if len(mentions) != 1 ||
		mentions[0] != "916355442207@s.whatsapp.net" {
		t.Fatalf("correctives mentions = %v", mentions)
	}
}

func insertAccountabilityPerson(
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
