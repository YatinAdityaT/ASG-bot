package profilechanges

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.mau.fi/whatsmeow/types"
)

var (
	ErrInvalid       = errors.New("invalid profile mapping")
	ErrPendingExists = errors.New("a profile change is already pending")
	ErrNoChanges     = errors.New("profile mapping has not changed")
	ErrNotFound      = errors.New("profile change request not found")
	ErrNotPending    = errors.New("profile change request is not pending")
	ErrConflict      = errors.New("requested mapping conflicts with another person")
)

var (
	usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{1,31}$`)
	phoneSeparators = regexp.MustCompile(`[\s()+.-]+`)
)

type Person struct {
	ID            int64
	Username      string
	CanonicalName string
	WhatsAppJID   string
	MeetAliases   []string
}

type Request struct {
	ID            int64
	PersonID      int64
	Current       Person
	Requested     Person
	Status        string
	SubmittedAt   time.Time
	ReviewedAt    *time.Time
	ReviewedBy    string
	RejectionNote string
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func NewStore(database *sql.DB) *Store {
	return &Store{db: database, now: time.Now}
}

func (s *Store) Person(ctx context.Context, personID int64) (Person, error) {
	return loadPerson(ctx, s.db, personID)
}

func (s *Store) Submit(
	ctx context.Context,
	personID int64,
	username, canonicalName, whatsapp, aliasesText string,
) (Request, error) {
	requested, err := validateRequested(
		username, canonicalName, whatsapp, aliasesText,
	)
	if err != nil {
		return Request{}, err
	}
	current, err := loadPerson(ctx, s.db, personID)
	if err != nil {
		return Request{}, err
	}
	requested.ID = personID
	if samePerson(current, requested) {
		return Request{}, ErrNoChanges
	}
	aliasesJSON, _ := json.Marshal(requested.MeetAliases)
	now := s.now().UTC()
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO identity_change_requests (
			person_id, requested_username, requested_canonical_name,
			requested_whatsapp_jid, requested_meet_aliases_json,
			status, submitted_at
		) VALUES (?, ?, ?, ?, ?, 'pending', ?)
	`, personID, requested.Username, requested.CanonicalName,
		requested.WhatsAppJID, string(aliasesJSON), now.UnixNano())
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return Request{}, ErrPendingExists
		}
		return Request{}, fmt.Errorf("submit profile change: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return Request{}, err
	}
	return Request{
		ID:          id,
		PersonID:    personID,
		Current:     current,
		Requested:   requested,
		Status:      "pending",
		SubmittedAt: now,
	}, nil
}

func (s *Store) PendingForPerson(
	ctx context.Context,
	personID int64,
) (*Request, error) {
	row := s.db.QueryRowContext(ctx, requestQuery+`
		WHERE request.person_id = ? AND request.status = 'pending'
	`, personID)
	request, err := scanRequest(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return request, err
}

func (s *Store) ListPending(ctx context.Context) ([]Request, error) {
	rows, err := s.db.QueryContext(ctx, requestQuery+`
		WHERE request.status = 'pending'
		ORDER BY request.submitted_at, request.id
	`)
	if err != nil {
		return nil, fmt.Errorf("list pending profile changes: %w", err)
	}
	defer rows.Close()
	var result []Request
	for rows.Next() {
		request, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *request)
	}
	return result, rows.Err()
}

func (s *Store) Approve(
	ctx context.Context,
	id int64,
	reviewer string,
) (Request, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Request{}, err
	}
	defer tx.Rollback()
	request, err := loadRequestByID(ctx, tx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	if err != nil {
		return Request{}, err
	}
	if request.Status != "pending" {
		return Request{}, ErrNotPending
	}
	if err := ensureAvailable(ctx, tx, request); err != nil {
		return Request{}, err
	}
	now := s.now().UTC()
	if _, err := tx.ExecContext(ctx, `
		UPDATE people
		SET username = ?, canonical_name = ?, whatsapp_jid = ?, updated_at = ?
		WHERE id = ?
	`, request.Requested.Username, request.Requested.CanonicalName,
		request.Requested.WhatsAppJID, now.UnixNano(),
		request.PersonID); err != nil {
		return Request{}, fmt.Errorf("apply profile identity: %w", err)
	}
	if _, err := tx.ExecContext(
		ctx, "DELETE FROM meet_aliases WHERE person_id = ?", request.PersonID,
	); err != nil {
		return Request{}, fmt.Errorf("replace profile aliases: %w", err)
	}
	for _, alias := range request.Requested.MeetAliases {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO meet_aliases (
				person_id, alias, normalized_alias, created_at
			) VALUES (?, ?, ?, ?)
		`, request.PersonID, alias, normalize(alias),
			now.UnixNano()); err != nil {
			return Request{}, fmt.Errorf("apply profile alias: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE identity_change_requests
		SET status = 'approved', reviewed_at = ?, reviewed_by = ?
		WHERE id = ? AND status = 'pending'
	`, now.UnixNano(), strings.TrimSpace(reviewer), id); err != nil {
		return Request{}, fmt.Errorf("approve profile change: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Request{}, err
	}
	request.Status = "approved"
	request.ReviewedAt = &now
	request.ReviewedBy = strings.TrimSpace(reviewer)
	return request, nil
}

func (s *Store) Reject(
	ctx context.Context,
	id int64,
	reviewer, reason string,
) (Request, error) {
	reason = clean(reason)
	if reason == "" {
		reason = "No reason provided"
	}
	now := s.now().UTC()
	result, err := s.db.ExecContext(ctx, `
		UPDATE identity_change_requests
		SET status = 'rejected', reviewed_at = ?, reviewed_by = ?,
			rejection_reason = ?
		WHERE id = ? AND status = 'pending'
	`, now.UnixNano(), strings.TrimSpace(reviewer), reason, id)
	if err != nil {
		return Request{}, fmt.Errorf("reject profile change: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Request{}, err
	}
	if changed == 0 {
		var status string
		err := s.db.QueryRowContext(
			ctx,
			"SELECT status FROM identity_change_requests WHERE id = ?",
			id,
		).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return Request{}, ErrNotFound
		}
		return Request{}, ErrNotPending
	}
	request, err := loadRequestByID(ctx, s.db, id)
	if err != nil {
		return Request{}, err
	}
	return request, nil
}

func validateRequested(
	username, canonicalName, whatsapp, aliasesText string,
) (Person, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	canonicalName = clean(canonicalName)
	whatsappJID, err := normalizeWhatsApp(whatsapp)
	aliases := parseAliases(aliasesText)
	if !usernamePattern.MatchString(username) ||
		canonicalName == "" || utf8.RuneCountInString(canonicalName) > 200 ||
		err != nil || len(aliases) == 0 || len(aliases) > 20 {
		return Person{}, ErrInvalid
	}
	for _, alias := range aliases {
		if utf8.RuneCountInString(alias) > 200 {
			return Person{}, ErrInvalid
		}
	}
	return Person{
		Username:      username,
		CanonicalName: canonicalName,
		WhatsAppJID:   whatsappJID,
		MeetAliases:   aliases,
	}, nil
}

func normalizeWhatsApp(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.Contains(value, "@") {
		jid, err := types.ParseJID(value)
		if err == nil && jid.ToNonAD().Server == types.DefaultUserServer &&
			jid.ToNonAD().User != "" {
			return jid.ToNonAD().String(), nil
		}
		return "", ErrInvalid
	}
	digits := phoneSeparators.ReplaceAllString(value, "")
	if len(digits) < 8 || len(digits) > 15 {
		return "", ErrInvalid
	}
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return "", ErrInvalid
		}
	}
	return types.NewJID(digits, types.DefaultUserServer).String(), nil
}

func parseAliases(value string) []string {
	parts := strings.FieldsFunc(value, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ','
	})
	seen := make(map[string]struct{})
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		alias := clean(part)
		key := normalize(alias)
		if alias == "" {
			continue
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, alias)
	}
	sort.Slice(result, func(i, j int) bool {
		return normalize(result[i]) < normalize(result[j])
	})
	return result
}

func loadPerson(
	ctx context.Context,
	queryer interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	},
	personID int64,
) (Person, error) {
	var person Person
	err := queryer.QueryRowContext(ctx, `
		SELECT id, username, canonical_name, whatsapp_jid
		FROM people WHERE id = ?
	`, personID).Scan(
		&person.ID, &person.Username, &person.CanonicalName,
		&person.WhatsAppJID,
	)
	if err != nil {
		return Person{}, err
	}
	rows, err := queryer.QueryContext(ctx, `
		SELECT alias FROM meet_aliases
		WHERE person_id = ? ORDER BY normalized_alias
	`, personID)
	if err != nil {
		return Person{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			return Person{}, err
		}
		person.MeetAliases = append(person.MeetAliases, alias)
	}
	return person, rows.Err()
}

func ensureAvailable(
	ctx context.Context,
	tx *sql.Tx,
	request Request,
) error {
	var conflict int
	err := tx.QueryRowContext(ctx, `
		SELECT 1 FROM people
		WHERE id != ? AND (
			username = ? COLLATE NOCASE OR whatsapp_jid = ?
		) LIMIT 1
	`, request.PersonID, request.Requested.Username,
		request.Requested.WhatsAppJID).Scan(&conflict)
	if err == nil {
		return ErrConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, alias := range request.Requested.MeetAliases {
		err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM meet_aliases
			WHERE person_id != ? AND normalized_alias = ?
			LIMIT 1
		`, request.PersonID, normalize(alias)).Scan(&conflict)
		if err == nil {
			return ErrConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

const requestQuery = `
	SELECT request.id, request.person_id,
		current.username, current.canonical_name, current.whatsapp_jid,
		request.requested_username, request.requested_canonical_name,
		request.requested_whatsapp_jid,
		request.requested_meet_aliases_json, request.status,
		request.submitted_at, request.reviewed_at,
		COALESCE(request.reviewed_by, ''),
		COALESCE(request.rejection_reason, '')
	FROM identity_change_requests request
	JOIN people current ON current.id = request.person_id
`

type scanner interface {
	Scan(...any) error
}

func scanRequest(row scanner) (*Request, error) {
	var request Request
	var aliasesJSON string
	var submittedAt int64
	var reviewedAt sql.NullInt64
	err := row.Scan(
		&request.ID, &request.PersonID,
		&request.Current.Username, &request.Current.CanonicalName,
		&request.Current.WhatsAppJID,
		&request.Requested.Username, &request.Requested.CanonicalName,
		&request.Requested.WhatsAppJID, &aliasesJSON,
		&request.Status, &submittedAt, &reviewedAt,
		&request.ReviewedBy, &request.RejectionNote,
	)
	if err != nil {
		return nil, err
	}
	request.Current.ID = request.PersonID
	request.Requested.ID = request.PersonID
	request.SubmittedAt = time.Unix(0, submittedAt).UTC()
	if reviewedAt.Valid {
		value := time.Unix(0, reviewedAt.Int64).UTC()
		request.ReviewedAt = &value
	}
	if err := json.Unmarshal(
		[]byte(aliasesJSON), &request.Requested.MeetAliases,
	); err != nil {
		return nil, err
	}
	return &request, nil
}

func loadRequestByID(
	ctx context.Context,
	queryer interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	},
	id int64,
) (Request, error) {
	request, err := scanRequest(queryer.QueryRowContext(
		ctx, requestQuery+" WHERE request.id = ?", id,
	))
	if err != nil {
		return Request{}, err
	}
	request.Current.MeetAliases, err = aliasesFor(
		ctx, queryer, request.PersonID,
	)
	if err != nil {
		return Request{}, err
	}
	return *request, nil
}

func aliasesFor(
	ctx context.Context,
	queryer interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	},
	personID int64,
) ([]string, error) {
	rows, err := queryer.QueryContext(ctx, `
		SELECT alias FROM meet_aliases
		WHERE person_id = ? ORDER BY normalized_alias
	`, personID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var aliases []string
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			return nil, err
		}
		aliases = append(aliases, alias)
	}
	return aliases, rows.Err()
}

func samePerson(left, right Person) bool {
	if !strings.EqualFold(left.Username, right.Username) ||
		left.CanonicalName != right.CanonicalName ||
		left.WhatsAppJID != right.WhatsAppJID ||
		len(left.MeetAliases) != len(right.MeetAliases) {
		return false
	}
	leftAliases := append([]string(nil), left.MeetAliases...)
	rightAliases := append([]string(nil), right.MeetAliases...)
	sort.Slice(leftAliases, func(i, j int) bool {
		return normalize(leftAliases[i]) < normalize(leftAliases[j])
	})
	sort.Slice(rightAliases, func(i, j int) bool {
		return normalize(rightAliases[i]) < normalize(rightAliases[j])
	})
	for index := range leftAliases {
		if leftAliases[index] != rightAliases[index] {
			return false
		}
	}
	return true
}

func clean(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

func normalize(value string) string {
	return strings.ToLower(clean(value))
}
