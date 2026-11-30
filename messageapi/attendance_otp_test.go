package messageapi

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appdb "whatsappBot/db"

	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

type fakeAttendanceLIDs struct {
	byPN map[types.JID]types.JID
}

func (store *fakeAttendanceLIDs) PutManyLIDMappings(
	context.Context,
	[]waStore.LIDMapping,
) error {
	return nil
}

func (store *fakeAttendanceLIDs) PutLIDMapping(
	context.Context,
	types.JID,
	types.JID,
) error {
	return nil
}

func (store *fakeAttendanceLIDs) GetPNForLID(
	context.Context,
	types.JID,
) (types.JID, error) {
	return types.JID{}, sql.ErrNoRows
}

func (store *fakeAttendanceLIDs) GetLIDForPN(
	_ context.Context,
	pn types.JID,
) (types.JID, error) {
	lid, ok := store.byPN[pn]
	if !ok {
		return types.JID{}, sql.ErrNoRows
	}
	return lid, nil
}

func (store *fakeAttendanceLIDs) GetManyLIDsForPNs(
	context.Context,
	[]types.JID,
) (map[types.JID]types.JID, error) {
	return nil, nil
}

func TestAttendanceOTPIsHashedConsumedAndRateLimited(t *testing.T) {
	auth, database, current := newOTPFixture(t)
	ctx := context.Background()

	challenge, err := auth.issue(ctx, "+91 99999 99999")
	if err != nil {
		t.Fatal(err)
	}
	if challenge.Person == nil || challenge.Person.Username != "alice" {
		t.Fatalf("resolved person = %#v", challenge.Person)
	}

	var phoneHash, codeHash string
	if err := database.QueryRowContext(ctx, `
		SELECT phone_hash, code_hash
		FROM attendance_login_challenges
		WHERE id = ?
	`, challenge.ID).Scan(&phoneHash, &codeHash); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(phoneHash, "999999999999") ||
		strings.Contains(codeHash, challenge.Code) {
		t.Fatalf("challenge retained plaintext: phone=%q code=%q", phoneHash, codeHash)
	}

	if _, err := auth.issue(ctx, "9999999999"); !errors.Is(err, errAttendanceOTPRateLimited) {
		t.Fatalf("immediate resend error = %v", err)
	}
	*current = current.Add(attendanceOTPResendDelay)
	second, err := auth.issue(ctx, "9999999999")
	if err != nil {
		t.Fatal(err)
	}
	person, err := auth.verify(ctx, second.ID, second.Code)
	if err != nil || person.Username != "alice" {
		t.Fatalf("verify = %#v, %v", person, err)
	}
	if _, err := auth.verify(ctx, second.ID, second.Code); !errors.Is(err, errAttendanceOTPInvalid) {
		t.Fatalf("replay error = %v", err)
	}
}

func TestAttendanceOTPExpiryAndAttemptLimit(t *testing.T) {
	auth, _, current := newOTPFixture(t)
	ctx := context.Background()

	expiring, err := auth.issue(ctx, "9999999999")
	if err != nil {
		t.Fatal(err)
	}
	*current = current.Add(attendanceOTPExpiry)
	if _, err := auth.verify(ctx, expiring.ID, expiring.Code); !errors.Is(err, errAttendanceOTPInvalid) {
		t.Fatalf("expired code error = %v", err)
	}

	*current = current.Add(attendanceOTPResendDelay)
	limited, err := auth.issue(ctx, "9999999999")
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < attendanceOTPMaxAttempts; attempt++ {
		if _, err := auth.verify(ctx, limited.ID, "000000"); !errors.Is(err, errAttendanceOTPInvalid) {
			t.Fatalf("wrong code attempt %d error = %v", attempt+1, err)
		}
	}
	if _, err := auth.verify(ctx, limited.ID, limited.Code); !errors.Is(err, errAttendanceOTPInvalid) {
		t.Fatalf("code after attempt limit error = %v", err)
	}
}

func TestAttendanceOTPHourlyRequestLimit(t *testing.T) {
	auth, _, current := newOTPFixture(t)
	ctx := context.Background()
	for requestNumber := 0; requestNumber < attendanceOTPHourlyLimit; requestNumber++ {
		if requestNumber > 0 {
			*current = current.Add(attendanceOTPResendDelay)
		}
		if _, err := auth.issue(ctx, "9999999999"); err != nil {
			t.Fatalf("request %d error = %v", requestNumber+1, err)
		}
	}
	*current = current.Add(attendanceOTPResendDelay)
	if _, err := auth.issue(ctx, "9999999999"); !errors.Is(err, errAttendanceOTPRateLimited) {
		t.Fatalf("request after hourly limit error = %v", err)
	}
}

func TestAttendanceOTPUnknownNumberHasGenericChallenge(t *testing.T) {
	auth, _, _ := newOTPFixture(t)
	challenge, err := auth.issue(context.Background(), "+91 88888 88888")
	if err != nil {
		t.Fatal(err)
	}
	if challenge.ID == "" || challenge.Code == "" || challenge.MaskedPhone == "" {
		t.Fatalf("unknown challenge = %#v", challenge)
	}
	if challenge.Person != nil {
		t.Fatalf("unknown number resolved to %#v", challenge.Person)
	}
	if _, err := auth.verify(
		context.Background(),
		challenge.ID,
		challenge.Code,
	); !errors.Is(err, errAttendanceOTPInvalid) {
		t.Fatalf("unknown verification error = %v", err)
	}
}

func TestAttendanceOTPResolvesLIDMappingFromPhone(t *testing.T) {
	auth, database, _ := newOTPFixture(t)
	ctx := context.Background()
	lid := types.NewJID("123456789012345", types.HiddenUserServer)
	pn := types.NewJID("918888888888", types.DefaultUserServer)
	now := auth.now().UnixNano()
	if _, err := database.ExecContext(ctx, `
		INSERT INTO people (
			username, canonical_name, whatsapp_jid, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?)
	`, "bob", "Bob", lid.String(), now, now); err != nil {
		t.Fatal(err)
	}
	auth.lids = &fakeAttendanceLIDs{
		byPN: map[types.JID]types.JID{pn: lid},
	}

	challenge, err := auth.issue(ctx, "+91 88888 88888")
	if err != nil {
		t.Fatal(err)
	}
	if challenge.Person == nil || challenge.Person.Username != "bob" {
		t.Fatalf("LID-resolved person = %#v", challenge.Person)
	}
}

func newOTPFixture(
	t *testing.T,
) (*attendanceOTPAuth, *sql.DB, *time.Time) {
	t.Helper()
	_, database, err := appdb.SetupDB(
		context.Background(),
		filepath.Join(t.TempDir(), "otp.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})
	now := time.Date(2026, time.November, 30, 10, 0, 0, 0, time.UTC)
	timestamp := now.UnixNano()
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO people (
			username, canonical_name, whatsapp_jid, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?)
	`, "alice", "Alice", "919999999999@s.whatsapp.net",
		timestamp, timestamp); err != nil {
		t.Fatal(err)
	}
	auth := newAttendanceOTPAuth(
		database,
		nil,
		nil,
		"01234567890123456789012345678901",
		func() time.Time { return now },
	)
	return auth, database, &now
}
