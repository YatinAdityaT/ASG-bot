package messageapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"whatsappBot/meetmonitor"
)

const (
	attendanceCookieName   = "asg_attendance"
	attendanceSessionTTL   = 12 * time.Hour
	attendanceRememberTTL  = 30 * 24 * time.Hour
	attendanceMaxFormBytes = 4 * 1024
)

//go:embed attendance/*
var attendanceAssets embed.FS

type attendanceSession struct {
	PersonID  int64  `json:"sub"`
	Username  string `json:"username"`
	Name      string `json:"name"`
	ExpiresAt int64  `json:"expiresAt"`
}

type attendanceSpanResponse struct {
	Name      string  `json:"name"`
	Username  string  `json:"username,omitempty"`
	MeetName  string  `json:"meetName"`
	JoinedAt  string  `json:"joinedAt"`
	LeftAt    *string `json:"leftAt"`
	EndReason string  `json:"endReason,omitempty"`
	Open      bool    `json:"open"`
}

type attendanceMediaSpanResponse struct {
	Name      string  `json:"name"`
	Username  string  `json:"username,omitempty"`
	MeetName  string  `json:"meetName"`
	Kind      string  `json:"kind"`
	State     string  `json:"state"`
	StartedAt string  `json:"startedAt"`
	EndedAt   *string `json:"endedAt"`
	EndReason string  `json:"endReason,omitempty"`
	Open      bool    `json:"open"`
}

type attendanceMonitorGapResponse struct {
	StartedAt string `json:"startedAt"`
	EndedAt   string `json:"endedAt"`
}

type attendanceResponse struct {
	From               string                         `json:"from"`
	To                 string                         `json:"to"`
	GeneratedAt        string                         `json:"generatedAt"`
	BotHeartbeatAt     *string                        `json:"botHeartbeatAt"`
	MonitorHeartbeatAt *string                        `json:"monitorHeartbeatAt"`
	MonitorGaps        []attendanceMonitorGapResponse `json:"monitorGaps"`
	Spans              []attendanceSpanResponse       `json:"spans"`
	Media              []attendanceMediaSpanResponse  `json:"media"`
}

func (server *Server) serveAttendance(writer http.ResponseWriter, request *http.Request) {
	setAttendanceSecurityHeaders(writer)
	if !server.config.AttendanceEnabled || server.meet == nil ||
		server.attendanceOTP == nil {
		writeError(writer, http.StatusNotFound, "not_found", "not found")
		return
	}
	if !server.limiter.allow(request) {
		writer.Header().Set("Retry-After", "60")
		writeError(writer, http.StatusTooManyRequests, "rate_limited", "rate limit exceeded")
		return
	}

	switch request.URL.Path {
	case "/attendance":
		http.Redirect(writer, request, "/attendance/", http.StatusSeeOther)
	case "/attendance/login":
		switch request.Method {
		case http.MethodGet:
			server.attendanceLoginPage(writer, request)
		case http.MethodPost:
			server.attendanceLogin(writer, request)
		default:
			methodNotAllowed(writer, http.MethodGet, http.MethodPost)
		}
	case "/attendance/verify":
		switch request.Method {
		case http.MethodGet:
			server.attendanceVerifyPage(writer, request)
		case http.MethodPost:
			server.attendanceVerify(writer, request)
		default:
			methodNotAllowed(writer, http.MethodGet, http.MethodPost)
		}
	case "/attendance/logout":
		if request.Method != http.MethodPost {
			methodNotAllowed(writer, http.MethodPost)
			return
		}
		clearAttendanceCookie(writer)
		http.Redirect(writer, request, "/attendance/login", http.StatusSeeOther)
	case "/attendance/profile":
		if !server.requireAttendanceSession(writer, request, false) {
			return
		}
		switch request.Method {
		case http.MethodGet:
			server.attendanceProfilePage(writer, request)
		case http.MethodPost:
			server.attendanceProfileSubmit(writer, request)
		default:
			methodNotAllowed(writer, http.MethodGet, http.MethodPost)
		}
	case "/attendance/api/spans":
		if !server.requireAttendanceSession(writer, request, true) {
			return
		}
		if request.Method != http.MethodGet {
			methodNotAllowed(writer, http.MethodGet)
			return
		}
		server.getAttendanceSpans(writer, request)
	case "/attendance/assets/app.js",
		"/attendance/assets/theme.js",
		"/attendance/assets/styles.css":
		if request.Method != http.MethodGet {
			methodNotAllowed(writer, http.MethodGet)
			return
		}
		server.attendanceAsset(writer, request.URL.Path)
	case "/attendance/":
		if !server.requireAttendanceSession(writer, request, false) {
			return
		}
		if request.Method != http.MethodGet {
			methodNotAllowed(writer, http.MethodGet)
			return
		}
		server.attendanceAsset(writer, request.URL.Path)
	default:
		writeError(writer, http.StatusNotFound, "not_found", "not found")
	}
}

func setAttendanceSecurityHeaders(writer http.ResponseWriter) {
	writer.Header().Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self'; "+
			"img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; "+
			"base-uri 'none'; form-action 'self'")
	writer.Header().Set("Referrer-Policy", "no-referrer")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	writer.Header().Set("X-Frame-Options", "DENY")
	writer.Header().Set("Cache-Control", "no-store")
}

func (server *Server) attendanceLoginPage(writer http.ResponseWriter, request *http.Request) {
	if server.validAttendanceSession(request) {
		http.Redirect(writer, request, "/attendance/", http.StatusSeeOther)
		return
	}
	errorMessage := ""
	switch request.URL.Query().Get("error") {
	case "invalid":
		errorMessage = `<p class="error" role="alert">Enter a valid phone number, including the country code.</p>`
	case "rate":
		errorMessage = `<p class="error" role="alert">Too many code requests. Please wait before trying again.</p>`
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(writer, `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="theme-color" content="#f4f7fb">
<title>ADHD Support Group Accountability call attendance</title>
<link rel="stylesheet" href="/attendance/assets/styles.css">
<script src="/attendance/assets/theme.js"></script></head>
<body class="login-page">
<button class="theme-toggle login-theme-toggle" type="button"
data-theme-toggle title="Theme" aria-label="Theme: System">
<span aria-hidden="true">🖥️</span>
</button>
<main class="login-card">
<div class="login-mark" aria-hidden="true">🧠</div>
<p class="eyebrow">ADHD Support Group</p>
<h1>Accountability call attendance</h1>
<p class="muted">Sign in with the WhatsApp number mapped to your group profile. We’ll send the code privately.</p>
%s
<form method="post" action="/attendance/login">
<label>WhatsApp number
<input name="phone" type="tel" inputmode="tel" autocomplete="tel"
placeholder="+91 98765 43210" maxlength="24" required autofocus></label>
<label class="remember-device">
<input name="remember" type="checkbox" value="1">
<span>Remember this device for 30 days</span>
</label>
<button type="submit">Send login code</button>
</form>
<p class="privacy-note"><span aria-hidden="true">●</span> Your number is only used to find your private WhatsApp chat.</p>
</main></body></html>`, errorMessage)
}

func (server *Server) attendanceLogin(writer http.ResponseWriter, request *http.Request) {
	if !attendanceSameOrigin(request) {
		writeError(writer, http.StatusForbidden, "origin_forbidden", "origin not allowed")
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, attendanceMaxFormBytes)
	if err := request.ParseForm(); err != nil {
		http.Redirect(writer, request, "/attendance/login?error=invalid", http.StatusSeeOther)
		return
	}
	challenge, err := server.attendanceOTP.issue(
		request.Context(),
		request.FormValue("phone"),
	)
	if errors.Is(err, errAttendanceOTPInvalid) {
		http.Redirect(writer, request, "/attendance/login?error=invalid", http.StatusSeeOther)
		return
	}
	if errors.Is(err, errAttendanceOTPRateLimited) {
		http.Redirect(writer, request, "/attendance/login?error=rate", http.StatusSeeOther)
		return
	}
	if err != nil {
		log.Printf("request attendance login code: %v", err)
		http.Redirect(writer, request, "/attendance/login?error=invalid", http.StatusSeeOther)
		return
	}
	if err := server.attendanceOTP.send(request.Context(), challenge); err != nil {
		log.Printf("deliver attendance login code: %v", err)
	}
	verifyURL := "/attendance/verify?challenge=" + url.QueryEscape(challenge.ID)
	if attendanceRememberRequested(request.FormValue("remember")) {
		verifyURL += "&remember=1"
	}
	http.Redirect(writer, request, verifyURL, http.StatusSeeOther)
}

func (server *Server) attendanceVerifyPage(writer http.ResponseWriter, request *http.Request) {
	if server.validAttendanceSession(request) {
		http.Redirect(writer, request, "/attendance/", http.StatusSeeOther)
		return
	}
	challengeID := strings.TrimSpace(request.URL.Query().Get("challenge"))
	maskedPhone, err := server.attendanceOTP.challengeInfo(
		request.Context(),
		challengeID,
	)
	if err != nil {
		http.Redirect(writer, request, "/attendance/login?error=invalid", http.StatusSeeOther)
		return
	}
	errorMessage := ""
	if request.URL.Query().Get("error") == "invalid" {
		errorMessage = `<p class="error" role="alert">That code is incorrect or has expired.</p>`
	}
	rememberField := ""
	if attendanceRememberRequested(request.URL.Query().Get("remember")) {
		rememberField = `<input type="hidden" name="remember" value="1">`
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(writer, `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="theme-color" content="#f4f7fb">
<title>ADHD Support Group Accountability call attendance</title>
<link rel="stylesheet" href="/attendance/assets/styles.css">
<script src="/attendance/assets/theme.js"></script></head>
<body class="login-page">
<button class="theme-toggle login-theme-toggle" type="button"
data-theme-toggle title="Theme" aria-label="Theme: System">
<span aria-hidden="true">🖥️</span>
</button>
<main class="login-card">
<a class="back-link" href="/attendance/login">← Use another number</a>
<div class="login-mark" aria-hidden="true">🧠</div>
<p class="eyebrow">Check WhatsApp</p>
<h1>Enter your code</h1>
<p class="muted">If <strong>%s</strong> belongs to a mapped member, a private six-digit code is on its way.</p>
%s
<form method="post" action="/attendance/verify">
<input type="hidden" name="challenge" value="%s">
%s
<label>Six-digit code
<input class="otp-input" name="code" type="text" inputmode="numeric"
autocomplete="one-time-code" pattern="[0-9]{6}" maxlength="6"
placeholder="000000" required autofocus></label>
<button type="submit">Open attendance</button>
</form>
<p class="privacy-note">The code expires in 10 minutes.</p>
</main></body></html>`,
		template.HTMLEscapeString(maskedPhone),
		errorMessage,
		template.HTMLEscapeString(challengeID),
		rememberField,
	)
}

func (server *Server) attendanceVerify(writer http.ResponseWriter, request *http.Request) {
	if !attendanceSameOrigin(request) {
		writeError(writer, http.StatusForbidden, "origin_forbidden", "origin not allowed")
		return
	}
	request.Body = http.MaxBytesReader(writer, request.Body, attendanceMaxFormBytes)
	if err := request.ParseForm(); err != nil {
		http.Redirect(writer, request, "/attendance/login", http.StatusSeeOther)
		return
	}
	challengeID := strings.TrimSpace(request.FormValue("challenge"))
	person, err := server.attendanceOTP.verify(
		request.Context(),
		challengeID,
		request.FormValue("code"),
	)
	if err != nil {
		verifyURL := "/attendance/verify?challenge=" +
			url.QueryEscape(challengeID) + "&error=invalid"
		if attendanceRememberRequested(request.FormValue("remember")) {
			verifyURL += "&remember=1"
		}
		http.Redirect(
			writer,
			request,
			verifyURL,
			http.StatusSeeOther,
		)
		return
	}
	remember := attendanceRememberRequested(request.FormValue("remember"))
	sessionTTL := attendanceSessionTTL
	if remember {
		sessionTTL = attendanceRememberTTL
	}
	expiresAt := server.now().UTC().Add(sessionTTL)
	value, err := server.signAttendanceSession(attendanceSession{
		PersonID:  person.ID,
		Username:  person.Username,
		Name:      person.CanonicalName,
		ExpiresAt: expiresAt.Unix(),
	})
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	cookie := &http.Cookie{
		Name:     attendanceCookieName,
		Value:    value,
		Path:     "/attendance",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
	if remember {
		cookie.Expires = expiresAt
		cookie.MaxAge = int(sessionTTL.Seconds())
	}
	http.SetCookie(writer, cookie)
	http.Redirect(writer, request, "/attendance/", http.StatusSeeOther)
}

func attendanceRememberRequested(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "on":
		return true
	default:
		return false
	}
}

func clearAttendanceCookie(writer http.ResponseWriter) {
	http.SetCookie(writer, &http.Cookie{
		Name:     attendanceCookieName,
		Value:    "",
		Path:     "/attendance",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (server *Server) signAttendanceSession(session attendanceSession) (string, error) {
	payload, err := json.Marshal(session)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(server.config.AttendanceSessionSecret))
	_, _ = mac.Write([]byte(encoded))
	return encoded + "." + hex.EncodeToString(mac.Sum(nil)), nil
}

func (server *Server) validAttendanceSession(request *http.Request) bool {
	_, valid := server.attendanceSessionFromRequest(request)
	return valid
}

func (server *Server) attendanceSessionFromRequest(
	request *http.Request,
) (attendanceSession, bool) {
	cookie, err := request.Cookie(attendanceCookieName)
	if err != nil {
		return attendanceSession{}, false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return attendanceSession{}, false
	}
	provided, err := hex.DecodeString(parts[1])
	if err != nil {
		return attendanceSession{}, false
	}
	mac := hmac.New(sha256.New, []byte(server.config.AttendanceSessionSecret))
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return attendanceSession{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return attendanceSession{}, false
	}
	var session attendanceSession
	if json.Unmarshal(payload, &session) != nil ||
		session.ExpiresAt <= server.now().UTC().Unix() ||
		session.PersonID <= 0 ||
		strings.TrimSpace(session.Username) == "" {
		return attendanceSession{}, false
	}
	return session, true
}

func attendanceSameOrigin(request *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(request.Header.Get("Sec-Fetch-Site"))) {
	case "cross-site":
		return false
	case "same-origin":
		return true
	}
	origin := strings.TrimSpace(request.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.User != nil ||
		(parsed.Scheme != "https" && parsed.Scheme != "http") {
		return false
	}
	requestHost := request.Host
	if host, _, splitErr := net.SplitHostPort(requestHost); splitErr == nil {
		requestHost = host
	}
	return strings.EqualFold(parsed.Hostname(), strings.Trim(requestHost, "[]"))
}

func (server *Server) requireAttendanceSession(
	writer http.ResponseWriter,
	request *http.Request,
	api bool,
) bool {
	if server.validAttendanceSession(request) {
		return true
	}
	if api {
		writeError(writer, http.StatusUnauthorized, "unauthorized", "sign in required")
	} else {
		http.Redirect(writer, request, "/attendance/login", http.StatusSeeOther)
	}
	return false
}

func (server *Server) attendanceAsset(writer http.ResponseWriter, path string) {
	file := "attendance/index.html"
	contentType := "text/html; charset=utf-8"
	switch path {
	case "/attendance/assets/app.js":
		file = "attendance/app.js"
		contentType = "text/javascript; charset=utf-8"
	case "/attendance/assets/theme.js":
		file = "attendance/theme.js"
		contentType = "text/javascript; charset=utf-8"
	case "/attendance/assets/styles.css":
		file = "attendance/styles.css"
		contentType = "text/css; charset=utf-8"
	}
	content, err := attendanceAssets.ReadFile(file)
	if err != nil {
		writeError(writer, http.StatusNotFound, "not_found", "not found")
		return
	}
	writer.Header().Set("Content-Type", contentType)
	_, _ = writer.Write(content)
}

func (server *Server) getAttendanceSpans(writer http.ResponseWriter, request *http.Request) {
	from, fromErr := time.Parse(time.RFC3339, request.URL.Query().Get("from"))
	to, toErr := time.Parse(time.RFC3339, request.URL.Query().Get("to"))
	if fromErr != nil || toErr != nil {
		writeError(writer, http.StatusBadRequest, "invalid_range", "from and to must be RFC3339 timestamps")
		return
	}
	spans, err := server.meet.Attendance(request.Context(), from, to)
	if errors.Is(err, meetmonitor.ErrInvalidAttendanceRange) {
		writeError(writer, http.StatusBadRequest, "invalid_range", "attendance range must be between one instant and 400 days")
		return
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	media, err := server.meet.AttendanceMedia(request.Context(), from, to)
	if errors.Is(err, meetmonitor.ErrInvalidAttendanceRange) {
		writeError(writer, http.StatusBadRequest, "invalid_range", "attendance range must be between one instant and 400 days")
		return
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	monitorGaps, err := server.meet.MonitorDowntime(request.Context(), from, to)
	if errors.Is(err, meetmonitor.ErrInvalidAttendanceRange) {
		writeError(writer, http.StatusBadRequest, "invalid_range", "attendance range must be between one instant and 400 days")
		return
	}
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	monitorStatus, err := server.meet.Status(request.Context())
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	var monitorHeartbeatAt *string
	if monitorStatus.LastHeartbeatAt != nil {
		value := monitorStatus.LastHeartbeatAt.UTC().Format(time.RFC3339)
		monitorHeartbeatAt = &value
	}
	var botHeartbeatAt *string
	if server.botHealth != nil {
		runtimeState, err := server.botHealth.Current(request.Context())
		if err != nil {
			writeError(writer, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		if runtimeState != nil {
			value := runtimeState.LastHeartbeatAt.UTC().Format(time.RFC3339)
			botHeartbeatAt = &value
		}
	}
	response := attendanceResponse{
		From:               from.UTC().Format(time.RFC3339),
		To:                 to.UTC().Format(time.RFC3339),
		GeneratedAt:        server.now().UTC().Format(time.RFC3339),
		BotHeartbeatAt:     botHeartbeatAt,
		MonitorHeartbeatAt: monitorHeartbeatAt,
		MonitorGaps:        make([]attendanceMonitorGapResponse, 0, len(monitorGaps)),
		Spans:              make([]attendanceSpanResponse, 0, len(spans)),
		Media:              make([]attendanceMediaSpanResponse, 0, len(media)),
	}
	for _, gap := range monitorGaps {
		if gap.EndedAt == nil {
			continue
		}
		response.MonitorGaps = append(response.MonitorGaps, attendanceMonitorGapResponse{
			StartedAt: gap.StartedAt.Format(time.RFC3339),
			EndedAt:   gap.EndedAt.Format(time.RFC3339),
		})
	}
	for _, span := range spans {
		item := attendanceSpanResponse{
			Name:      span.Name,
			Username:  span.Username,
			MeetName:  span.MeetName,
			JoinedAt:  span.JoinedAt.Format(time.RFC3339),
			EndReason: span.EndReason,
			Open:      span.LeftAt == nil,
		}
		if span.LeftAt != nil {
			value := span.LeftAt.Format(time.RFC3339)
			item.LeftAt = &value
		}
		response.Spans = append(response.Spans, item)
	}
	for _, span := range media {
		item := attendanceMediaSpanResponse{
			Name:      span.Name,
			Username:  span.Username,
			MeetName:  span.MeetName,
			Kind:      span.Kind,
			State:     span.State,
			StartedAt: span.StartedAt.Format(time.RFC3339),
			EndReason: span.EndReason,
			Open:      span.EndedAt == nil,
		}
		if span.EndedAt != nil {
			value := span.EndedAt.Format(time.RFC3339)
			item.EndedAt = &value
		}
		response.Media = append(response.Media, item)
	}
	writeJSON(writer, http.StatusOK, response)
}
