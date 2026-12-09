package accountabilitycalendar

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"whatsappBot/accountability"
	appdb "whatsappBot/db"
	"whatsappBot/identity"
)

func TestSyncImportsAndCancelsCalendarOccurrence(t *testing.T) {
	ctx := context.Background()
	_, database, err := appdb.SetupDB(
		ctx,
		filepath.Join(t.TempDir(), "calendar.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	person, err := identity.NewStore(database).Add(
		ctx,
		"yatin",
		"Yatin",
		"916355442207@s.whatsapp.net",
		"Yatin T",
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accountability.NewStore(database).UpsertRoutine(
		ctx,
		accountability.Routine{
			ChatID:             "fitness@g.us",
			OwnerPersonID:      person.ID,
			Name:               "Gym",
			Weekday:            time.Wednesday,
			LocalStartMinutes:  16 * 60,
			Timezone:           "Asia/Kolkata",
			PreparationMinutes: 30,
			FollowupMinutes:    15,
			DurationMinutes:    60,
		},
	); err != nil {
		t.Fatal(err)
	}

	eventCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(
		writer http.ResponseWriter,
		request *http.Request,
	) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/token" {
			_, _ = writer.Write([]byte(
				`{"access_token":"calendar-token","expires_in":3600}`,
			))
			return
		}
		if !strings.Contains(request.URL.Path, "/events") ||
			request.Header.Get("Authorization") != "Bearer calendar-token" {
			http.Error(writer, "unexpected Calendar request", http.StatusBadRequest)
			return
		}
		eventCalls++
		if eventCalls > 1 {
			_, _ = writer.Write([]byte(`{"items":[]}`))
			return
		}
		_, _ = writer.Write([]byte(`{"items":[{
			"id":"gym-event-1",
			"summary":"Gym",
			"status":"confirmed",
			"start":{"dateTime":"2026-12-09T18:00:00+05:30"},
			"end":{"dateTime":"2026-12-09T20:00:00+05:30"}
		}]}`))
	}))
	defer server.Close()

	credentialsPath := writeTestCredentials(t, server.URL+"/token")
	now := time.Date(2026, 12, 9, 4, 30, 0, 0, time.UTC)
	syncer, err := New(
		database,
		Config{
			CalendarID:      "exercise@example.com",
			CredentialsFile: credentialsPath,
			ChatID:          "fitness@g.us",
		},
		WithHTTPClient(server.Client()),
		WithAPIBase(server.URL+"/calendar/v3"),
		WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncer.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	var (
		status          string
		scheduledAt     int64
		durationMinutes int
	)
	if err := database.QueryRow(`
		SELECT status, scheduled_start_at, duration_override_minutes
		FROM accountability_occurrences
	`).Scan(&status, &scheduledAt, &durationMinutes); err != nil {
		t.Fatal(err)
	}
	wantStart, _ := time.Parse(time.RFC3339, "2026-12-09T18:00:00+05:30")
	if status != "pending" ||
		!time.Unix(0, scheduledAt).Equal(wantStart) ||
		durationMinutes != 120 {
		t.Fatalf(
			"calendar occurrence = %q, %v, %dm",
			status,
			time.Unix(0, scheduledAt),
			durationMinutes,
		)
	}

	now = now.Add(time.Minute)
	if err := syncer.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	var reason string
	if err := database.QueryRow(`
		SELECT status, skip_reason
		FROM accountability_occurrences
	`).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	if status != "skipped" || reason != "calendar cancelled" {
		t.Fatalf("cancelled occurrence = %q, %q", status, reason)
	}
}

func writeTestCredentials(t *testing.T, tokenURI string) string {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(credentials{
		ClientEmail: "service-account@example.com",
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{
			Type:  "PRIVATE KEY",
			Bytes: encoded,
		})),
		TokenURI: tokenURI,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "service-account.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
