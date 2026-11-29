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
	"net/http"
	"strings"
	"time"

	"whatsappBot/meetmonitor"

	"golang.org/x/crypto/bcrypt"
)

const (
	attendanceCookieName = "asg_attendance"
	attendanceSessionTTL = 12 * time.Hour
)

//go:embed attendance/*
var attendanceAssets embed.FS

type attendanceSession struct {
	Email     string `json:"email"`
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

type attendanceResponse struct {
	From        string                   `json:"from"`
	To          string                   `json:"to"`
	GeneratedAt string                   `json:"generatedAt"`
	Spans       []attendanceSpanResponse `json:"spans"`
}

func (server *Server) serveAttendance(writer http.ResponseWriter, request *http.Request) {
	setAttendanceSecurityHeaders(writer)
	if !server.config.AttendanceEnabled || server.meet == nil {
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
	case "/attendance/logout":
		if request.Method != http.MethodPost {
			methodNotAllowed(writer, http.MethodPost)
			return
		}
		clearAttendanceCookie(writer)
		http.Redirect(writer, request, "/attendance/login", http.StatusSeeOther)
	case "/attendance/api/spans":
		if !server.requireAttendanceSession(writer, request, true) {
			return
		}
		if request.Method != http.MethodGet {
			methodNotAllowed(writer, http.MethodGet)
			return
		}
		server.getAttendanceSpans(writer, request)
	case "/attendance/assets/app.js", "/attendance/assets/styles.css":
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
	if request.URL.Query().Get("error") == "1" {
		errorMessage = `<p class="error" role="alert">That email or password was not accepted.</p>`
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(writer, `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Attendance login</title>
<link rel="stylesheet" href="/attendance/assets/styles.css"></head>
<body class="login-page"><main class="login-card">
<p class="eyebrow">Focused accountability</p>
<h1>Attendance</h1><p class="muted">Sign in to view private attendance records.</p>
%s
<form method="post" action="/attendance/login">
<label>Email<input name="email" type="email" autocomplete="username" required></label>
<label>Password<input name="password" type="password" autocomplete="current-password" required></label>
<button type="submit">Sign in</button>
</form></main></body></html>`, errorMessage)
}

func (server *Server) attendanceLogin(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, 8*1024)
	if err := request.ParseForm(); err != nil {
		http.Redirect(writer, request, "/attendance/login?error=1", http.StatusSeeOther)
		return
	}
	email := strings.ToLower(strings.TrimSpace(request.FormValue("email")))
	password := request.FormValue("password")
	emailMatches := hmac.Equal([]byte(email), []byte(server.config.AttendanceEmail))
	passwordMatches := bcrypt.CompareHashAndPassword(
		[]byte(server.config.AttendancePasswordHash),
		[]byte(password),
	) == nil
	if !emailMatches || !passwordMatches {
		http.Redirect(writer, request, "/attendance/login?error=1", http.StatusSeeOther)
		return
	}

	expiresAt := server.now().UTC().Add(attendanceSessionTTL)
	value, err := server.signAttendanceSession(attendanceSession{
		Email:     email,
		ExpiresAt: expiresAt.Unix(),
	})
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	http.SetCookie(writer, &http.Cookie{
		Name:     attendanceCookieName,
		Value:    value,
		Path:     "/attendance",
		Expires:  expiresAt,
		MaxAge:   int(attendanceSessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(writer, request, "/attendance/", http.StatusSeeOther)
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
	cookie, err := request.Cookie(attendanceCookieName)
	if err != nil {
		return false
	}
	parts := strings.Split(cookie.Value, ".")
	if len(parts) != 2 {
		return false
	}
	provided, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(server.config.AttendanceSessionSecret))
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}
	var session attendanceSession
	if json.Unmarshal(payload, &session) != nil ||
		session.ExpiresAt <= server.now().UTC().Unix() ||
		!hmac.Equal(
			[]byte(strings.ToLower(session.Email)),
			[]byte(server.config.AttendanceEmail),
		) {
		return false
	}
	return true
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
	response := attendanceResponse{
		From:        from.UTC().Format(time.RFC3339),
		To:          to.UTC().Format(time.RFC3339),
		GeneratedAt: server.now().UTC().Format(time.RFC3339),
		Spans:       make([]attendanceSpanResponse, 0, len(spans)),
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
	writeJSON(writer, http.StatusOK, response)
}
