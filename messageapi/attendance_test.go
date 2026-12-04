package messageapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"whatsappBot/bothealth"
	"whatsappBot/config"
	appdb "whatsappBot/db"
	"whatsappBot/meetmonitor"
	"whatsappBot/messageapi"
	"whatsappBot/outbound"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

var otpPattern = regexp.MustCompile(`\b([0-9]{6})\b`)

type attendanceSender struct {
	mu       sync.Mutex
	messages []string
	to       []types.JID
}

func (sender *attendanceSender) SendMessage(
	_ context.Context,
	to types.JID,
	message *waProto.Message,
	_ ...whatsmeow.SendRequestExtra,
) (whatsmeow.SendResponse, error) {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	sender.to = append(sender.to, to)
	sender.messages = append(sender.messages, message.GetConversation())
	return whatsmeow.SendResponse{}, nil
}

func (sender *attendanceSender) code(t *testing.T) string {
	t.Helper()
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.messages) == 0 {
		t.Fatal("no OTP was sent")
	}
	match := otpPattern.FindStringSubmatch(sender.messages[len(sender.messages)-1])
	if len(match) != 2 {
		t.Fatalf("OTP message = %q", sender.messages[len(sender.messages)-1])
	}
	return match[1]
}

func (sender *attendanceSender) count() int {
	sender.mu.Lock()
	defer sender.mu.Unlock()
	return len(sender.messages)
}

func (sender *attendanceSender) lastDestination(t *testing.T) types.JID {
	t.Helper()
	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.to) == 0 {
		t.Fatal("no OTP destination was recorded")
	}
	return sender.to[len(sender.to)-1]
}

func TestAttendanceIsDisabledAndPrivateByDefault(t *testing.T) {
	server, _ := newFixture(t, func() time.Time { return fixedNow })
	response := request(t, server.Handler(), http.MethodGet, "/attendance/", nil, nil)
	assertError(t, response, http.StatusNotFound, "not_found")

	server, _, _, _ = newAttendanceFixture(t)
	response = request(t, server.Handler(), http.MethodGet, "/attendance/", nil, nil)
	if response.Code != http.StatusSeeOther ||
		response.Header().Get("Location") != "/attendance/login" {
		t.Fatalf("private page response = %d %#v", response.Code, response.Header())
	}
	response = request(t, server.Handler(), http.MethodGet, "/attendance/api/spans", nil, nil)
	assertError(t, response, http.StatusUnauthorized, "unauthorized")

	response = request(t, server.Handler(), http.MethodGet, "/attendance/assets/styles.css", nil, nil)
	if response.Code != http.StatusOK ||
		response.Header().Get("Content-Type") != "text/css; charset=utf-8" {
		t.Fatalf("login stylesheet response = %d %#v", response.Code, response.Header())
	}
	response = request(t, server.Handler(), http.MethodGet, "/attendance/assets/theme.js", nil, nil)
	if response.Code != http.StatusOK ||
		response.Header().Get("Content-Type") != "text/javascript; charset=utf-8" ||
		!strings.Contains(response.Body.String(), "prefers-color-scheme") ||
		!strings.Contains(response.Body.String(), "🧠") ||
		!strings.Contains(response.Body.String(), "🖥️") ||
		!strings.Contains(response.Body.String(), "☀️") ||
		!strings.Contains(response.Body.String(), "🌙") ||
		!strings.Contains(response.Body.String(), "data-theme-favicon") ||
		strings.Contains(response.Body.String(), "<rect") {
		t.Fatalf("theme script response = %d %#v", response.Code, response.Header())
	}
	response = request(t, server.Handler(), http.MethodGet, "/attendance/login", nil, nil)
	if response.Code != http.StatusOK ||
		!strings.Contains(
			response.Body.String(),
			"<title>ADHD Support Group Accountability call attendance</title>",
		) ||
		!strings.Contains(response.Body.String(), "<p class=\"eyebrow\">ADHD Support Group</p>") ||
		!strings.Contains(response.Body.String(), "<h1>Accountability call attendance</h1>") ||
		!strings.Contains(response.Body.String(), "Remember this device for 30 days") ||
		strings.Contains(response.Body.String(), "See how we show up") ||
		!strings.Contains(response.Body.String(), `class="login-mark" aria-hidden="true">🧠</div>`) {
		t.Fatalf("attendance login title response = %d", response.Code)
	}
	response = request(t, server.Handler(), http.MethodGet, "/attendance/assets/app.js", nil, nil)
	if response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), "hour12: true") ||
		!strings.Contains(response.Body.String(), "hourLabel(hour)") ||
		!strings.Contains(response.Body.String(), "second: '2-digit'") ||
		!strings.Contains(response.Body.String(), "45_000") ||
		!strings.Contains(response.Body.String(), "timeline-tooltip") ||
		!strings.Contains(response.Body.String(), "showSegmentTooltip") ||
		!strings.Contains(response.Body.String(), "setInterval(load, 5_000)") {
		t.Fatalf("12-hour attendance script response = %d", response.Code)
	}
}

func TestAttendanceLoginSessionAndPrivateAPI(t *testing.T) {
	server, current, participantID, sender := newAttendanceFixture(t)
	handler := server.Handler()

	invalid := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader(url.Values{
			"phone": {"not-a-phone"},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	if invalid.Code != http.StatusSeeOther ||
		invalid.Header().Get("Location") != "/attendance/login?error=invalid" {
		t.Fatalf("invalid login response = %d %#v", invalid.Code, invalid.Header())
	}

	codeRequest := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader(url.Values{
			"phone": {"+91 99999 99999"},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	verifyLocation := codeRequest.Header().Get("Location")
	if codeRequest.Code != http.StatusSeeOther ||
		!strings.HasPrefix(verifyLocation, "/attendance/verify?challenge=") {
		t.Fatalf("code response = %d %#v", codeRequest.Code, codeRequest.Header())
	}
	if destination := sender.lastDestination(t); destination.String() !=
		"919999999999@s.whatsapp.net" {
		t.Fatalf("OTP destination = %s", destination)
	}
	challengeID := requestChallenge(t, verifyLocation)
	login := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/verify",
		strings.NewReader(url.Values{
			"challenge": {challengeID},
			"code":      {sender.code(t)},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	if login.Code != http.StatusSeeOther ||
		login.Header().Get("Location") != "/attendance/" {
		t.Fatalf("verification response = %d %#v", login.Code, login.Header())
	}
	cookies := login.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login cookies = %#v", cookies)
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || !cookie.Secure ||
		cookie.SameSite != http.SameSiteLaxMode ||
		cookie.Path != "/attendance" ||
		cookie.MaxAge != 0 || !cookie.Expires.IsZero() {
		t.Fatalf("session cookie = %#v", cookie)
	}

	page := request(
		t,
		handler,
		http.MethodGet,
		"/attendance/",
		nil,
		map[string]string{"Cookie": cookie.Name + "=" + cookie.Value},
	)
	if page.Code != http.StatusOK ||
		!strings.Contains(page.Body.String(), "data-theme-toggle") ||
		!strings.Contains(page.Body.String(), `title="Theme"`) ||
		!strings.Contains(page.Body.String(), "/attendance/assets/theme.js") ||
		!strings.Contains(
			page.Body.String(),
			"<title>ADHD Support Group Accountability call attendance</title>",
		) ||
		!strings.Contains(page.Body.String(), `class="brand-mark" aria-hidden="true">🧠</div>`) ||
		!strings.Contains(page.Body.String(), "Camera on · muted") ||
		!strings.Contains(page.Body.String(), `id="bot-heartbeat"`) ||
		!strings.Contains(page.Body.String(), `id="monitor-heartbeat"`) ||
		strings.Contains(page.Body.String(), "Dashed end: monitor stopped") {
		t.Fatalf("themed attendance page = %d %q", page.Code, page.Body.String())
	}

	query := url.Values{
		"from": {fixedNow.Add(-time.Minute).Format(time.RFC3339)},
		"to":   {fixedNow.Add(time.Hour).Format(time.RFC3339)},
	}
	api := request(
		t,
		handler,
		http.MethodGet,
		"/attendance/api/spans?"+query.Encode(),
		nil,
		map[string]string{"Cookie": cookie.Name + "=" + cookie.Value},
	)
	if api.Code != http.StatusOK {
		t.Fatalf("attendance API response = %d %q", api.Code, api.Body.String())
	}
	var body struct {
		BotHeartbeatAt     *string `json:"botHeartbeatAt"`
		MonitorHeartbeatAt *string `json:"monitorHeartbeatAt"`
		Spans              []struct {
			Name     string `json:"name"`
			Username string `json:"username"`
			MeetName string `json:"meetName"`
			Open     bool   `json:"open"`
		} `json:"spans"`
		Media []struct {
			Name  string `json:"name"`
			Kind  string `json:"kind"`
			State string `json:"state"`
			Open  bool   `json:"open"`
		} `json:"media"`
	}
	decodeResponse(t, api, &body)
	if body.BotHeartbeatAt == nil ||
		*body.BotHeartbeatAt != fixedNow.Format(time.RFC3339) ||
		body.MonitorHeartbeatAt == nil ||
		*body.MonitorHeartbeatAt != fixedNow.Format(time.RFC3339) {
		t.Fatalf("attendance heartbeats = %#v", body)
	}
	if len(body.Spans) != 1 ||
		body.Spans[0].Name != "Alice Canonical" ||
		body.Spans[0].Username != "alice" ||
		body.Spans[0].MeetName != "Alice Meet" ||
		!body.Spans[0].Open {
		t.Fatalf("attendance API body = %#v", body)
	}
	if len(body.Media) != 2 ||
		body.Media[0].Name != "Alice Canonical" ||
		body.Media[0].Kind != "camera" ||
		body.Media[0].State != "off" ||
		!body.Media[0].Open ||
		body.Media[1].Kind != "microphone" ||
		body.Media[1].State != "muted" ||
		!body.Media[1].Open {
		t.Fatalf("attendance media API body = %#v", body.Media)
	}
	if strings.Contains(api.Body.String(), participantID) ||
		strings.Contains(api.Body.String(), "919999999999@s.whatsapp.net") {
		t.Fatalf("attendance API exposed a private identifier: %s", api.Body.String())
	}
	if api.Header().Get("Content-Security-Policy") == "" ||
		api.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("security headers = %#v", api.Header())
	}

	tooWide := url.Values{
		"from": {fixedNow.AddDate(-2, 0, 0).Format(time.RFC3339)},
		"to":   {fixedNow.Format(time.RFC3339)},
	}
	response := request(
		t,
		handler,
		http.MethodGet,
		"/attendance/api/spans?"+tooWide.Encode(),
		nil,
		map[string]string{"Cookie": cookie.Name + "=" + cookie.Value},
	)
	assertError(t, response, http.StatusBadRequest, "invalid_range")

	replacement := "0"
	if strings.HasSuffix(cookie.Value, replacement) {
		replacement = "1"
	}
	tampered := cookie.Value[:len(cookie.Value)-1] + replacement
	response = request(
		t,
		handler,
		http.MethodGet,
		"/attendance/api/spans?"+query.Encode(),
		nil,
		map[string]string{"Cookie": cookie.Name + "=" + tampered},
	)
	assertError(t, response, http.StatusUnauthorized, "unauthorized")

	*current = fixedNow.Add(13 * time.Hour)
	response = request(
		t,
		handler,
		http.MethodGet,
		"/attendance/api/spans?"+query.Encode(),
		nil,
		map[string]string{"Cookie": cookie.Name + "=" + cookie.Value},
	)
	assertError(t, response, http.StatusUnauthorized, "unauthorized")
}

func TestAttendanceRememberDevicePersistsSessionForThirtyDays(t *testing.T) {
	server, _, _, sender := newAttendanceFixture(t)
	handler := server.Handler()
	codeRequest := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader(url.Values{
			"phone":    {"+91 99999 99999"},
			"remember": {"1"},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	verifyLocation := codeRequest.Header().Get("Location")
	if codeRequest.Code != http.StatusSeeOther ||
		!strings.Contains(verifyLocation, "&remember=1") {
		t.Fatalf("remember redirect = %d %q", codeRequest.Code, verifyLocation)
	}
	verifyPage := request(
		t, handler, http.MethodGet, verifyLocation, nil, nil,
	)
	if verifyPage.Code != http.StatusOK ||
		!strings.Contains(
			verifyPage.Body.String(),
			`<input type="hidden" name="remember" value="1">`,
		) {
		t.Fatalf("remember verify page = %d %q", verifyPage.Code, verifyPage.Body.String())
	}
	challengeID := requestChallenge(t, verifyLocation)
	login := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/verify",
		strings.NewReader(url.Values{
			"challenge": {challengeID},
			"code":      {sender.code(t)},
			"remember":  {"1"},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	cookies := login.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("remember cookies = %#v", cookies)
	}
	cookie := cookies[0]
	const thirtyDays = 30 * 24 * 60 * 60
	if cookie.MaxAge != thirtyDays ||
		!cookie.Expires.Equal(fixedNow.Add(30*24*time.Hour)) {
		t.Fatalf("remember cookie = %#v", cookie)
	}
}

func TestAttendanceProfileSubmitsMappingChangesForApproval(t *testing.T) {
	server, _, _, sender := newAttendanceFixture(t)
	handler := server.Handler()
	cookie := attendanceLogin(t, handler, sender)
	headers := map[string]string{
		"Cookie": cookie.Name + "=" + cookie.Value,
	}
	dashboard := request(
		t, handler, http.MethodGet, "/attendance/", nil, headers,
	)
	if dashboard.Code != http.StatusOK ||
		!strings.Contains(
			dashboard.Body.String(),
			`href="/attendance/profile">Profile</a>`,
		) {
		t.Fatalf("dashboard profile link = %d %q", dashboard.Code, dashboard.Body.String())
	}
	profile := request(
		t, handler, http.MethodGet, "/attendance/profile", nil, headers,
	)
	if profile.Code != http.StatusOK ||
		!strings.Contains(profile.Body.String(), `value="alice"`) ||
		!strings.Contains(profile.Body.String(), `value="Alice Canonical"`) ||
		!strings.Contains(profile.Body.String(), `value="+919999999999"`) ||
		!strings.Contains(profile.Body.String(), "Alice Meet") {
		t.Fatalf("profile page = %d %q", profile.Code, profile.Body.String())
	}
	submitHeaders := map[string]string{
		"Cookie":       cookie.Name + "=" + cookie.Value,
		"Content-Type": "application/x-www-form-urlencoded",
	}
	submitted := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/profile",
		strings.NewReader(url.Values{
			"username":  {"alice_focus"},
			"name":      {"Alice Focus"},
			"phone":     {"+91 99999 99999"},
			"meetNames": {"Alice Meet\nAlice F"},
		}.Encode()),
		submitHeaders,
	)
	if submitted.Code != http.StatusSeeOther ||
		submitted.Header().Get("Location") !=
			"/attendance/profile?status=submitted" {
		t.Fatalf(
			"profile submit = %d %#v",
			submitted.Code, submitted.Header(),
		)
	}
	pending := request(
		t,
		handler,
		http.MethodGet,
		"/attendance/profile?status=submitted",
		nil,
		headers,
	)
	if pending.Code != http.StatusOK ||
		!strings.Contains(pending.Body.String(), "Pending approval #1") ||
		!strings.Contains(pending.Body.String(), "sent to the admins") ||
		!strings.Contains(pending.Body.String(), "disabled aria-disabled") {
		t.Fatalf("pending profile = %d %q", pending.Code, pending.Body.String())
	}
}

func TestAttendanceLoginDoesNotEnumerateMembersAndRejectsCrossSiteForms(t *testing.T) {
	server, current, _, sender := newAttendanceFixture(t)
	handler := server.Handler()

	mapped := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader("phone=%2B919999999999"),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	if mapped.Code != http.StatusSeeOther ||
		!strings.HasPrefix(mapped.Header().Get("Location"), "/attendance/verify?challenge=") {
		t.Fatalf("mapped response = %d %#v", mapped.Code, mapped.Header())
	}
	if sender.count() != 1 {
		t.Fatalf("mapped OTP messages = %d", sender.count())
	}

	*current = current.Add(time.Minute)
	unknown := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader("phone=%2B918888888888"),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	if unknown.Code != mapped.Code ||
		!strings.HasPrefix(unknown.Header().Get("Location"), "/attendance/verify?challenge=") {
		t.Fatalf("unknown response = %d %#v", unknown.Code, unknown.Header())
	}
	if sender.count() != 1 {
		t.Fatalf("unknown number caused a message; count = %d", sender.count())
	}

	crossSite := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader("phone=%2B919999999999"),
		map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"Origin":       "https://attacker.example",
		},
	)
	assertError(t, crossSite, http.StatusForbidden, "origin_forbidden")

	browserSameOrigin := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader("phone=invalid"),
		map[string]string{
			"Content-Type":   "application/x-www-form-urlencoded",
			"Origin":         "https://proxy-facing.example",
			"Sec-Fetch-Site": "same-origin",
		},
	)
	if browserSameOrigin.Code != http.StatusSeeOther ||
		browserSameOrigin.Header().Get("Location") !=
			"/attendance/login?error=invalid" {
		t.Fatalf(
			"browser same-origin response = %d %#v",
			browserSameOrigin.Code,
			browserSameOrigin.Header(),
		)
	}

	browserCrossSite := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader("phone=invalid"),
		map[string]string{
			"Content-Type":   "application/x-www-form-urlencoded",
			"Origin":         "https://example.com",
			"Sec-Fetch-Site": "cross-site",
		},
	)
	assertError(t, browserCrossSite, http.StatusForbidden, "origin_forbidden")
}

func newAttendanceFixture(
	t *testing.T,
) (*messageapi.Server, *time.Time, string, *attendanceSender) {
	t.Helper()
	_, database, err := appdb.SetupDB(
		context.Background(),
		filepath.Join(t.TempDir(), "attendance.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.Close(); err != nil {
			t.Errorf("close database: %v", err)
		}
	})

	cfg := config.Config{
		APIAddr:                 "127.0.0.1:0",
		APIToken:                apiToken,
		APITargetGroup:          targetGroup,
		AttendanceEnabled:       true,
		AttendanceSessionSecret: "01234567890123456789012345678901",
	}
	current := fixedNow
	now := func() time.Time { return current }
	var messageID int
	jobs := outbound.NewStore(
		database,
		targetGroup,
		outbound.WithClock(now),
		outbound.WithMessageIDGenerator(func() (string, error) {
			messageID++
			return fmt.Sprintf("%020X", messageID), nil
		}),
	)
	meet := meetmonitor.NewService(
		meetmonitor.NewStore(database),
		jobs,
		"jpy-ymgz-tdo",
		nil,
		now,
	)
	participantID := "private-google-participant-id"
	snapshot := meetmonitor.Snapshot{
		ProtocolVersion:   1,
		Meeting:           "jpy-ymgz-tdo",
		SessionID:         "01234567-89ab-cdef-0123-456789abcdef",
		Sequence:          1,
		CapturedAt:        current,
		ExtensionVersion:  "1.0.0",
		ForwardingEnabled: true,
		Participants: []meetmonitor.Participant{{
			ID:   participantID,
			Name: "Alice Meet",
			Mic:  "muted",
		}},
	}
	timestamp := current.UnixNano()
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO people (
			username, canonical_name, whatsapp_jid, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?)
	`, "alice", "Alice Canonical", "919999999999@s.whatsapp.net",
		timestamp, timestamp); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(context.Background(), `
		INSERT INTO meet_aliases (
			person_id, alias, normalized_alias, created_at
		) VALUES (1, ?, ?, ?)
	`, "Alice Meet", "alice meet", timestamp); err != nil {
		t.Fatal(err)
	}
	if _, err := meet.Process(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	runtimeStore := bothealth.NewStore(database)
	if _, err := runtimeStore.Begin(context.Background(), current); err != nil {
		t.Fatal(err)
	}
	sender := &attendanceSender{}
	return messageapi.New(
		cfg,
		jobs,
		now,
		messageapi.WithMeetService(meet),
		messageapi.WithAttendanceOTP(database, sender, nil),
		messageapi.WithBotHealth(runtimeStore),
	), &current, participantID, sender
}

func attendanceLogin(
	t *testing.T,
	handler http.Handler,
	sender *attendanceSender,
) *http.Cookie {
	t.Helper()
	codeRequest := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/login",
		strings.NewReader("phone=%2B919999999999"),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	challengeID := requestChallenge(t, codeRequest.Header().Get("Location"))
	verify := request(
		t,
		handler,
		http.MethodPost,
		"/attendance/verify",
		strings.NewReader(url.Values{
			"challenge": {challengeID},
			"code":      {sender.code(t)},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
	)
	cookies := verify.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("login cookies = %#v", cookies)
	}
	return cookies[0]
}

func requestChallenge(t *testing.T, location string) string {
	t.Helper()
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	challengeID := parsed.Query().Get("challenge")
	if challengeID == "" {
		t.Fatalf("verification location = %q", location)
	}
	return challengeID
}

func TestAttendanceJSONDoesNotGainUnexpectedPrivateFields(t *testing.T) {
	server, _, _, sender := newAttendanceFixture(t)
	cookie := attendanceLogin(t, server.Handler(), sender)
	query := url.Values{
		"from": {fixedNow.Add(-time.Minute).Format(time.RFC3339)},
		"to":   {fixedNow.Add(time.Hour).Format(time.RFC3339)},
	}
	response := request(
		t,
		server.Handler(),
		http.MethodGet,
		"/attendance/api/spans?"+query.Encode(),
		nil,
		map[string]string{"Cookie": cookie.Name + "=" + cookie.Value},
	)
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, collection := range []string{"spans", "media"} {
		items := body[collection].([]any)
		for _, rawItem := range items {
			item := rawItem.(map[string]any)
			for _, forbidden := range []string{
				"participantId",
				"whatsappJid",
				"phone",
				"id",
			} {
				if _, exists := item[forbidden]; exists {
					t.Fatalf(
						"attendance %s contains private field %q: %#v",
						collection,
						forbidden,
						item,
					)
				}
			}
		}
	}
}
