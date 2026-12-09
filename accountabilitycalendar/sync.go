package accountabilitycalendar

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"whatsappBot/accountability"
)

const (
	defaultAPIBase = "https://www.googleapis.com/calendar/v3"
	calendarScope  = "https://www.googleapis.com/auth/calendar.readonly"
)

var calendarLocation = time.FixedZone("IST", 5*60*60+30*60)

type Config struct {
	CalendarID      string
	CredentialsFile string
	ChatID          string
}

type credentials struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

type calendarDateTime struct {
	DateTime string `json:"dateTime"`
	Date     string `json:"date"`
}

type calendarEvent struct {
	ID      string           `json:"id"`
	Summary string           `json:"summary"`
	Status  string           `json:"status"`
	Start   calendarDateTime `json:"start"`
	End     calendarDateTime `json:"end"`
}

type eventList struct {
	Items         []calendarEvent `json:"items"`
	NextPageToken string          `json:"nextPageToken"`
}

type Syncer struct {
	database   *sql.DB
	calendarID string
	chatID     string
	creds      credentials
	privateKey *rsa.PrivateKey
	client     *http.Client
	apiBase    string
	now        func() time.Time
	mu         sync.Mutex
	token      string
	tokenUntil time.Time
}

type Option func(*Syncer)

func WithHTTPClient(client *http.Client) Option {
	return func(syncer *Syncer) {
		if client != nil {
			syncer.client = client
		}
	}
}

func WithAPIBase(apiBase string) Option {
	return func(syncer *Syncer) {
		if strings.TrimSpace(apiBase) != "" {
			syncer.apiBase = strings.TrimRight(apiBase, "/")
		}
	}
}

func WithClock(now func() time.Time) Option {
	return func(syncer *Syncer) {
		if now != nil {
			syncer.now = now
		}
	}
}

func New(database *sql.DB, config Config, options ...Option) (*Syncer, error) {
	if database == nil {
		return nil, errors.New("calendar sync database is required")
	}
	raw, err := os.ReadFile(strings.TrimSpace(config.CredentialsFile))
	if err != nil {
		return nil, fmt.Errorf("read Calendar service account credentials: %w", err)
	}
	var creds credentials
	if err := json.Unmarshal(raw, &creds); err != nil {
		return nil, fmt.Errorf("decode Calendar service account credentials: %w", err)
	}
	if strings.TrimSpace(creds.ClientEmail) == "" ||
		strings.TrimSpace(creds.PrivateKey) == "" {
		return nil, errors.New("Calendar service account credentials are incomplete")
	}
	if strings.TrimSpace(creds.TokenURI) == "" {
		creds.TokenURI = "https://oauth2.googleapis.com/token"
	}
	block, _ := pem.Decode([]byte(creds.PrivateKey))
	if block == nil {
		return nil, errors.New("decode Calendar service account private key")
	}
	keyValue, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse Calendar service account private key: %w", err)
	}
	privateKey, ok := keyValue.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("Calendar service account key is not RSA")
	}
	syncer := &Syncer{
		database:   database,
		calendarID: strings.TrimSpace(config.CalendarID),
		chatID:     strings.TrimSpace(config.ChatID),
		creds:      creds,
		privateKey: privateKey,
		client:     &http.Client{Timeout: 30 * time.Second},
		apiBase:    defaultAPIBase,
		now:        time.Now,
	}
	if syncer.calendarID == "" || syncer.chatID == "" {
		return nil, errors.New("Calendar ID and accountability chat ID are required")
	}
	for _, option := range options {
		option(syncer)
	}
	return syncer, nil
}

func (syncer *Syncer) Sync(ctx context.Context) error {
	now := syncer.now().UTC()
	from := now.Add(-24 * time.Hour)
	to := now.AddDate(0, 0, 35)
	events, err := syncer.events(ctx, from, to)
	if err != nil {
		return err
	}
	routines, err := accountability.NewStore(syncer.database).
		ListRoutines(ctx, syncer.chatID)
	if err != nil {
		return err
	}
	stamp := now.UnixNano()
	for _, event := range events {
		if strings.EqualFold(event.Status, "cancelled") {
			continue
		}
		start, startErr := parseEventTime(event.Start)
		end, endErr := parseEventTime(event.End)
		if startErr != nil || endErr != nil || !end.After(start) {
			continue
		}
		routine, found := matchRoutine(routines, event.Summary, start)
		if !found {
			continue
		}
		if err := syncer.upsertEvent(
			ctx,
			event.ID,
			routine,
			start,
			end,
			now,
			stamp,
		); err != nil {
			return fmt.Errorf("sync Calendar event %q: %w", event.Summary, err)
		}
	}
	if err := syncer.cancelMissing(ctx, from, to, stamp); err != nil {
		return err
	}
	return nil
}

func (syncer *Syncer) Start(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	go func() {
		timer := time.NewTimer(interval)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if err := syncer.Sync(ctx); err != nil &&
					!errors.Is(err, context.Canceled) {
					fmt.Printf("Accountability Calendar sync error: %v\n", err)
				}
				timer.Reset(interval)
			}
		}
	}()
}

func (syncer *Syncer) events(
	ctx context.Context,
	from, to time.Time,
) ([]calendarEvent, error) {
	token, err := syncer.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	var (
		result    []calendarEvent
		pageToken string
	)
	for {
		query := url.Values{
			"singleEvents": {"true"},
			"orderBy":      {"startTime"},
			"timeMin":      {from.Format(time.RFC3339)},
			"timeMax":      {to.Format(time.RFC3339)},
			"timeZone":     {"Asia/Kolkata"},
		}
		if pageToken != "" {
			query.Set("pageToken", pageToken)
		}
		endpoint := syncer.apiBase + "/calendars/" +
			url.PathEscape(syncer.calendarID) + "/events?" + query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := syncer.client.Do(request)
		if err != nil {
			return nil, fmt.Errorf("list Calendar events: %w", err)
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return nil, fmt.Errorf(
				"list Calendar events returned %s: %s",
				response.Status,
				strings.TrimSpace(string(body)),
			)
		}
		var page eventList
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("decode Calendar events: %w", err)
		}
		result = append(result, page.Items...)
		if page.NextPageToken == "" {
			return result, nil
		}
		pageToken = page.NextPageToken
	}
}

func (syncer *Syncer) accessToken(ctx context.Context) (string, error) {
	syncer.mu.Lock()
	defer syncer.mu.Unlock()
	now := syncer.now().UTC()
	if syncer.token != "" && now.Before(syncer.tokenUntil.Add(-time.Minute)) {
		return syncer.token, nil
	}
	assertion, err := syncer.signedAssertion(now)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		syncer.creds.TokenURI,
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := syncer.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("request Calendar access token: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", fmt.Errorf(
			"Calendar token endpoint returned %s: %s",
			response.Status,
			strings.TrimSpace(string(body)),
		)
	}
	var token tokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		return "", fmt.Errorf("decode Calendar access token: %w", err)
	}
	if token.AccessToken == "" {
		return "", errors.New("Calendar token endpoint returned no access token")
	}
	if token.ExpiresIn <= 0 {
		token.ExpiresIn = 3600
	}
	syncer.token = token.AccessToken
	syncer.tokenUntil = now.Add(time.Duration(token.ExpiresIn) * time.Second)
	return syncer.token, nil
}

func (syncer *Syncer) signedAssertion(now time.Time) (string, error) {
	header, _ := json.Marshal(map[string]string{
		"alg": "RS256",
		"typ": "JWT",
	})
	claims, _ := json.Marshal(map[string]any{
		"iss":   syncer.creds.ClientEmail,
		"scope": calendarScope,
		"aud":   syncer.creds.TokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	encoded := base64.RawURLEncoding.EncodeToString(header) + "." +
		base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(encoded))
	signature, err := rsa.SignPKCS1v15(
		rand.Reader,
		syncer.privateKey,
		crypto.SHA256,
		sum[:],
	)
	if err != nil {
		return "", fmt.Errorf("sign Calendar service account assertion: %w", err)
	}
	return encoded + "." +
		base64.RawURLEncoding.EncodeToString(signature), nil
}

func (syncer *Syncer) upsertEvent(
	ctx context.Context,
	eventID string,
	routine accountability.RoutineSchedule,
	start, end, now time.Time,
	stamp int64,
) error {
	if strings.TrimSpace(eventID) == "" {
		return errors.New("Calendar event ID is empty")
	}
	tx, err := syncer.database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var oldOccurrenceID int64
	var oldStart int64
	mappingErr := tx.QueryRowContext(ctx, `
		SELECT occurrence_id, event_start_at
		FROM accountability_calendar_instances
		WHERE calendar_id = ? AND event_id = ?
	`, syncer.calendarID, eventID).Scan(&oldOccurrenceID, &oldStart)
	if mappingErr != nil && !errors.Is(mappingErr, sql.ErrNoRows) {
		return mappingErr
	}
	if mappingErr == nil && oldStart != start.UTC().UnixNano() {
		if _, err := tx.ExecContext(ctx, `
			UPDATE accountability_occurrences
			SET status = CASE WHEN status = 'pending' THEN 'skipped' ELSE status END,
				next_action = CASE WHEN status = 'pending' THEN 'none' ELSE next_action END,
				next_action_at = CASE WHEN status = 'pending' THEN NULL ELSE next_action_at END,
				skipped_at = CASE WHEN status = 'pending' THEN ? ELSE skipped_at END,
				skip_reason = CASE WHEN status = 'pending' THEN 'calendar moved' ELSE skip_reason END,
				updated_at = ?
			WHERE id = ?
		`, stamp, stamp, oldOccurrenceID); err != nil {
			return err
		}
	}

	localStart := start.In(calendarLocation)
	dateKey := localStart.Format("2006-01-02")
	preparationAt := start.Add(
		-time.Duration(routine.PreparationMinutes) * time.Minute,
	)
	phase := accountability.PhasePreparation
	dueAt := preparationAt
	if routine.PreparationMinutes == 0 || !now.Before(start) {
		phase = accountability.PhaseStart
		dueAt = start
	} else if now.After(preparationAt) {
		dueAt = now
	}
	durationMinutes := int(end.Sub(start).Round(time.Minute) / time.Minute)
	if durationMinutes < 1 {
		durationMinutes = 1
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO accountability_occurrences (
			routine_id, occurrence_date, scheduled_start_at,
			status, next_action, next_action_at, duration_override_minutes,
			created_at, updated_at
		) VALUES (?, ?, ?, 'pending', ?, ?, ?, ?, ?)
		ON CONFLICT (routine_id, occurrence_date) DO UPDATE SET
			scheduled_start_at = CASE
				WHEN accountability_occurrences.status = 'pending'
					OR accountability_occurrences.skip_reason LIKE 'calendar %'
				THEN excluded.scheduled_start_at
				ELSE accountability_occurrences.scheduled_start_at
			END,
			status = CASE
				WHEN accountability_occurrences.status = 'skipped'
					AND accountability_occurrences.skip_reason LIKE 'calendar %'
				THEN 'pending'
				ELSE accountability_occurrences.status
			END,
			next_action = CASE
				WHEN accountability_occurrences.status = 'pending'
					OR accountability_occurrences.skip_reason LIKE 'calendar %'
				THEN excluded.next_action
				ELSE accountability_occurrences.next_action
			END,
			next_action_at = CASE
				WHEN accountability_occurrences.status = 'pending'
					OR accountability_occurrences.skip_reason LIKE 'calendar %'
				THEN excluded.next_action_at
				ELSE accountability_occurrences.next_action_at
			END,
			duration_override_minutes = excluded.duration_override_minutes,
			skipped_at = CASE
				WHEN accountability_occurrences.skip_reason LIKE 'calendar %'
				THEN NULL ELSE accountability_occurrences.skipped_at
			END,
			skip_reason = CASE
				WHEN accountability_occurrences.skip_reason LIKE 'calendar %'
				THEN NULL ELSE accountability_occurrences.skip_reason
			END,
			updated_at = excluded.updated_at
	`, routine.ID, dateKey, start.UTC().UnixNano(), string(phase),
		dueAt.UTC().UnixNano(), durationMinutes, stamp, stamp)
	if err != nil {
		return err
	}
	var occurrenceID int64
	if err := tx.QueryRowContext(ctx, `
		SELECT id
		FROM accountability_occurrences
		WHERE routine_id = ? AND occurrence_date = ?
	`, routine.ID, dateKey).Scan(&occurrenceID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO accountability_calendar_instances (
			calendar_id, event_id, occurrence_id, event_start_at, last_seen_at
		) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (calendar_id, event_id) DO UPDATE SET
			occurrence_id = excluded.occurrence_id,
			event_start_at = excluded.event_start_at,
			last_seen_at = excluded.last_seen_at
	`, syncer.calendarID, eventID, occurrenceID,
		start.UTC().UnixNano(), stamp); err != nil {
		return err
	}
	return tx.Commit()
}

func (syncer *Syncer) cancelMissing(
	ctx context.Context,
	from, to time.Time,
	stamp int64,
) error {
	_, err := syncer.database.ExecContext(ctx, `
		UPDATE accountability_occurrences
		SET status = 'skipped',
			next_action = 'none',
			next_action_at = NULL,
			skipped_at = ?,
			skip_reason = 'calendar cancelled',
			updated_at = ?
		WHERE status = 'pending' AND id IN (
			SELECT occurrence_id
			FROM accountability_calendar_instances
			WHERE calendar_id = ?
				AND event_start_at >= ?
				AND event_start_at < ?
				AND last_seen_at != ?
		)
	`, stamp, stamp, syncer.calendarID,
		from.UTC().UnixNano(), to.UTC().UnixNano(), stamp)
	if err != nil {
		return fmt.Errorf("cancel removed Calendar occurrences: %w", err)
	}
	return nil
}

func parseEventTime(value calendarDateTime) (time.Time, error) {
	if value.DateTime == "" {
		return time.Time{}, errors.New("all-day Calendar events are not routines")
	}
	result, err := time.Parse(time.RFC3339, value.DateTime)
	if err != nil {
		return time.Time{}, err
	}
	return result, nil
}

func matchRoutine(
	routines []accountability.RoutineSchedule,
	summary string,
	start time.Time,
) (accountability.RoutineSchedule, bool) {
	summary = strings.TrimSpace(summary)
	var fallback *accountability.RoutineSchedule
	for index := range routines {
		routine := &routines[index]
		if !routine.Active || !strings.EqualFold(routine.Name, summary) {
			continue
		}
		if routine.PausedUntil != nil && start.Before(*routine.PausedUntil) {
			continue
		}
		if fallback == nil {
			fallback = routine
		}
		if routine.Weekday == start.In(calendarLocation).Weekday() {
			return *routine, true
		}
	}
	if fallback != nil {
		return *fallback, true
	}
	return accountability.RoutineSchedule{}, false
}
