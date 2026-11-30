package messageapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strings"
	"time"

	"whatsappBot/identity"
	"whatsappBot/utils"

	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

const (
	attendanceOTPExpiry      = 10 * time.Minute
	attendanceOTPResendDelay = time.Minute
	attendanceOTPHourlyLimit = 5
	attendanceOTPMaxAttempts = 5
	attendanceChallengeBytes = 24
)

var (
	errAttendanceOTPInvalid     = errors.New("invalid attendance OTP")
	errAttendanceOTPRateLimited = errors.New("attendance OTP rate limited")
	phoneSeparators             = regexp.MustCompile(`[\s()+.-]+`)
)

type attendanceOTPAuth struct {
	db         *sql.DB
	identities *identity.Store
	lids       waStore.LIDStore
	sender     utils.MessageSender
	secret     []byte
	now        func() time.Time
	random     io.Reader
}

type attendanceChallenge struct {
	ID          string
	MaskedPhone string
	Code        string
	Person      *identity.Person
}

func newAttendanceOTPAuth(
	database *sql.DB,
	lids waStore.LIDStore,
	sender utils.MessageSender,
	secret string,
	now func() time.Time,
) *attendanceOTPAuth {
	return &attendanceOTPAuth{
		db:         database,
		identities: identity.NewStore(database),
		lids:       lids,
		sender:     sender,
		secret:     []byte(secret),
		now:        now,
		random:     rand.Reader,
	}
}

func (auth *attendanceOTPAuth) issue(
	ctx context.Context,
	rawPhone string,
) (attendanceChallenge, error) {
	phone, err := normalizeAttendancePhone(rawPhone)
	if err != nil {
		return attendanceChallenge{}, errAttendanceOTPInvalid
	}
	person, err := auth.resolvePerson(ctx, phone)
	if err != nil {
		return attendanceChallenge{}, err
	}
	now := auth.now().UTC()
	phoneHash := auth.phoneHash(phone)

	tx, err := auth.db.BeginTx(ctx, nil)
	if err != nil {
		return attendanceChallenge{}, fmt.Errorf("begin attendance OTP: %w", err)
	}
	defer tx.Rollback()

	var latest sql.NullInt64
	var recentCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT MAX(created_at), COUNT(*)
		FROM attendance_login_challenges
		WHERE phone_hash = ? AND created_at >= ?
	`, phoneHash, now.Add(-time.Hour).UnixNano()).Scan(
		&latest,
		&recentCount,
	); err != nil {
		return attendanceChallenge{}, fmt.Errorf("inspect attendance OTP rate: %w", err)
	}
	if recentCount >= attendanceOTPHourlyLimit ||
		(latest.Valid && now.Sub(time.Unix(0, latest.Int64)) < attendanceOTPResendDelay) {
		return attendanceChallenge{}, errAttendanceOTPRateLimited
	}

	challengeID, err := randomToken(auth.random, attendanceChallengeBytes)
	if err != nil {
		return attendanceChallenge{}, fmt.Errorf("generate attendance challenge: %w", err)
	}
	code, err := randomOTP(auth.random)
	if err != nil {
		return attendanceChallenge{}, fmt.Errorf("generate attendance OTP: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE attendance_login_challenges
		SET consumed_at = ?
		WHERE phone_hash = ? AND consumed_at IS NULL
	`, now.UnixNano(), phoneHash); err != nil {
		return attendanceChallenge{}, fmt.Errorf("retire attendance OTP: %w", err)
	}
	var personID any
	if person != nil {
		personID = person.ID
	}
	masked := maskPhone(phone)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO attendance_login_challenges (
			id, person_id, phone_hash, code_hash, masked_phone,
			expires_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)
	`, challengeID, personID, phoneHash, auth.codeHash(challengeID, code),
		masked, now.Add(attendanceOTPExpiry).UnixNano(), now.UnixNano()); err != nil {
		return attendanceChallenge{}, fmt.Errorf("store attendance OTP: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM attendance_login_challenges
		WHERE expires_at < ?
	`, now.Add(-24*time.Hour).UnixNano()); err != nil {
		return attendanceChallenge{}, fmt.Errorf("clean attendance OTPs: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return attendanceChallenge{}, fmt.Errorf("commit attendance OTP: %w", err)
	}
	return attendanceChallenge{
		ID:          challengeID,
		MaskedPhone: masked,
		Code:        code,
		Person:      person,
	}, nil
}

func (auth *attendanceOTPAuth) send(
	ctx context.Context,
	challenge attendanceChallenge,
) error {
	if challenge.Person == nil || auth.sender == nil {
		return nil
	}
	jid, err := types.ParseJID(challenge.Person.WhatsAppJID)
	if err != nil {
		return fmt.Errorf("parse attendance OTP destination: %w", err)
	}
	jid = jid.ToNonAD()
	text := fmt.Sprintf(
		"🔐 Your Focused attendance login code is %s.\n\n"+
			"It expires in 10 minutes. If you didn't request this, you can ignore this message.",
		challenge.Code,
	)
	_, err = auth.sender.SendMessage(
		ctx,
		jid,
		&waProto.Message{Conversation: &text},
	)
	if err != nil {
		return fmt.Errorf("send attendance OTP: %w", err)
	}
	return nil
}

func (auth *attendanceOTPAuth) challengeInfo(
	ctx context.Context,
	challengeID string,
) (string, error) {
	var masked string
	var expiresAt int64
	var consumedAt sql.NullInt64
	var attempts int
	err := auth.db.QueryRowContext(ctx, `
		SELECT masked_phone, expires_at, consumed_at, attempts
		FROM attendance_login_challenges
		WHERE id = ?
	`, challengeID).Scan(&masked, &expiresAt, &consumedAt, &attempts)
	if err != nil {
		return "", errAttendanceOTPInvalid
	}
	if consumedAt.Valid || attempts >= attendanceOTPMaxAttempts ||
		!auth.now().UTC().Before(time.Unix(0, expiresAt)) {
		return "", errAttendanceOTPInvalid
	}
	return masked, nil
}

func (auth *attendanceOTPAuth) verify(
	ctx context.Context,
	challengeID, code string,
) (identity.Person, error) {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return identity.Person{}, errAttendanceOTPInvalid
	}
	tx, err := auth.db.BeginTx(ctx, nil)
	if err != nil {
		return identity.Person{}, fmt.Errorf("begin attendance OTP verification: %w", err)
	}
	defer tx.Rollback()

	var (
		personID  sql.NullInt64
		codeHash  string
		expiresAt int64
		consumed  sql.NullInt64
		attempts  int
		person    identity.Person
	)
	err = tx.QueryRowContext(ctx, `
		SELECT challenge.person_id, challenge.code_hash,
			challenge.expires_at, challenge.consumed_at, challenge.attempts,
			COALESCE(person.username, ''),
			COALESCE(person.canonical_name, ''),
			COALESCE(person.whatsapp_jid, '')
		FROM attendance_login_challenges AS challenge
		LEFT JOIN people AS person ON person.id = challenge.person_id
		WHERE challenge.id = ?
	`, challengeID).Scan(
		&personID,
		&codeHash,
		&expiresAt,
		&consumed,
		&attempts,
		&person.Username,
		&person.CanonicalName,
		&person.WhatsAppJID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return identity.Person{}, errAttendanceOTPInvalid
	}
	if err != nil {
		return identity.Person{}, fmt.Errorf("load attendance OTP: %w", err)
	}
	now := auth.now().UTC()
	if consumed.Valid || attempts >= attendanceOTPMaxAttempts ||
		!now.Before(time.Unix(0, expiresAt)) {
		return identity.Person{}, errAttendanceOTPInvalid
	}
	attempts++
	valid := personID.Valid && hmac.Equal(
		[]byte(codeHash),
		[]byte(auth.codeHash(challengeID, code)),
	)
	var consumedAt any
	if valid {
		consumedAt = now.UnixNano()
		person.ID = personID.Int64
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE attendance_login_challenges
		SET attempts = ?, consumed_at = COALESCE(?, consumed_at)
		WHERE id = ? AND consumed_at IS NULL
	`, attempts, consumedAt, challengeID); err != nil {
		return identity.Person{}, fmt.Errorf("update attendance OTP: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return identity.Person{}, fmt.Errorf("commit attendance OTP verification: %w", err)
	}
	if !valid {
		return identity.Person{}, errAttendanceOTPInvalid
	}
	return person, nil
}

func (auth *attendanceOTPAuth) resolvePerson(
	ctx context.Context,
	phone string,
) (*identity.Person, error) {
	pn := types.NewJID(phone, types.DefaultUserServer).ToNonAD()
	person, err := auth.identities.GetByWhatsAppJID(ctx, pn.String())
	if err == nil {
		return &person, nil
	}
	if !errors.Is(err, identity.ErrNotFound) {
		return nil, fmt.Errorf("resolve attendance identity: %w", err)
	}
	if auth.lids == nil {
		return nil, nil
	}
	lid, err := auth.lids.GetLIDForPN(ctx, pn)
	if err != nil || lid.User == "" {
		return nil, nil
	}
	person, err = auth.identities.GetByWhatsAppJID(ctx, lid.ToNonAD().String())
	if errors.Is(err, identity.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve attendance LID identity: %w", err)
	}
	return &person, nil
}

func (auth *attendanceOTPAuth) phoneHash(phone string) string {
	mac := hmac.New(sha256.New, auth.secret)
	_, _ = mac.Write([]byte("phone\x00" + phone))
	return hex.EncodeToString(mac.Sum(nil))
}

func (auth *attendanceOTPAuth) codeHash(challengeID, code string) string {
	mac := hmac.New(sha256.New, auth.secret)
	_, _ = mac.Write([]byte("code\x00" + challengeID + "\x00" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

func normalizeAttendancePhone(raw string) (string, error) {
	value := phoneSeparators.ReplaceAllString(strings.TrimSpace(raw), "")
	if strings.HasPrefix(value, "00") {
		value = value[2:]
	}
	if len(value) == 10 {
		value = "91" + value
	}
	if len(value) < 8 || len(value) > 15 {
		return "", errAttendanceOTPInvalid
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return "", errAttendanceOTPInvalid
		}
	}
	return value, nil
}

func maskPhone(phone string) string {
	if len(phone) <= 4 {
		return "••••"
	}
	return "+" + phone[:2] + " •••••• " + phone[len(phone)-4:]
}

func randomToken(reader io.Reader, length int) (string, error) {
	buffer := make([]byte, length)
	if _, err := io.ReadFull(reader, buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

func randomOTP(reader io.Reader) (string, error) {
	number, err := rand.Int(reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", number.Int64()), nil
}
