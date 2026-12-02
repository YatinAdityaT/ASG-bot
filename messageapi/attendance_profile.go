package messageapi

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"

	"go.mau.fi/whatsmeow/types"
	"whatsappBot/outbound"
	"whatsappBot/profilechanges"
)

func (server *Server) attendanceProfilePage(
	writer http.ResponseWriter,
	request *http.Request,
) {
	session, valid := server.attendanceSessionFromRequest(request)
	if !valid {
		http.Redirect(writer, request, "/attendance/login", http.StatusSeeOther)
		return
	}
	store := profilechanges.NewStore(server.attendanceOTP.db)
	person, err := store.Person(request.Context(), session.PersonID)
	if err != nil {
		writeError(
			writer, http.StatusInternalServerError,
			"internal_error", "internal server error",
		)
		return
	}
	pending, err := store.PendingForPerson(
		request.Context(), session.PersonID,
	)
	if err != nil {
		writeError(
			writer, http.StatusInternalServerError,
			"internal_error", "internal server error",
		)
		return
	}

	statusMessage := ""
	switch request.URL.Query().Get("status") {
	case "submitted":
		statusMessage = `<p class="success" role="status">Your changes were sent to the admins for approval.</p>`
	case "pending":
		statusMessage = `<p class="error" role="alert">You already have a change waiting for admin approval.</p>`
	case "same":
		statusMessage = `<p class="error" role="alert">Nothing changed.</p>`
	case "invalid":
		statusMessage = `<p class="error" role="alert">Check the username, WhatsApp number, name, and Meet names.</p>`
	}
	pendingMessage := ""
	if pending != nil {
		pendingMessage = fmt.Sprintf(
			`<aside class="pending-review"><strong>Pending approval #%d</strong><span>Admins have been notified in the testing group.</span></aside>`,
			pending.ID,
		)
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(writer, `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="theme-color" content="#f4f7fb">
<title>Profile · ADHD Support Group Accountability call attendance</title>
<link rel="stylesheet" href="/attendance/assets/styles.css">
<script src="/attendance/assets/theme.js"></script></head>
<body>
<header class="topbar">
<div class="brand-lockup"><div class="brand-mark" aria-hidden="true">🧠</div>
<div><p class="eyebrow">ADHD Support Group</p><h1>Your profile</h1></div></div>
<div class="topbar-actions">
<a class="button-link quiet" href="/attendance/">Attendance</a>
<button class="theme-toggle" type="button" data-theme-toggle title="Theme"
aria-label="Theme: System"><span aria-hidden="true">🖥️</span></button>
</div></header>
<main class="profile-page">
<section class="page-intro"><div>
<p class="section-kicker">Identity mapping</p>
<p class="page-description">Changes are applied only after an admin approves them.</p>
</div></section>
%s%s
<form class="profile-form" method="post" action="/attendance/profile">
<label>Username
<span class="field-help">Used in commands such as /remind @username.</span>
<input name="username" value="%s" maxlength="32" pattern="[a-z0-9][a-z0-9_]{1,31}" required>
</label>
<label>Display name
<input name="name" value="%s" maxlength="200" required>
</label>
<label>WhatsApp number
<span class="field-help">Include the country code.</span>
<input name="phone" type="tel" inputmode="tel" value="%s" maxlength="24" required>
</label>
<label>Google Meet names
<span class="field-help">One per line. Add every name you use in the call.</span>
<textarea name="meetNames" rows="5" maxlength="2000" required>%s</textarea>
</label>
<button type="submit" %s>Submit changes for approval</button>
</form>
</main></body></html>`,
		statusMessage,
		pendingMessage,
		template.HTMLEscapeString(person.Username),
		template.HTMLEscapeString(person.CanonicalName),
		template.HTMLEscapeString(displayWhatsApp(person.WhatsAppJID)),
		template.HTMLEscapeString(strings.Join(person.MeetAliases, "\n")),
		disabledAttribute(pending != nil),
	)
}

func (server *Server) attendanceProfileSubmit(
	writer http.ResponseWriter,
	request *http.Request,
) {
	if !attendanceSameOrigin(request) {
		writeError(
			writer, http.StatusForbidden,
			"origin_forbidden", "origin not allowed",
		)
		return
	}
	session, valid := server.attendanceSessionFromRequest(request)
	if !valid {
		http.Redirect(writer, request, "/attendance/login", http.StatusSeeOther)
		return
	}
	request.Body = http.MaxBytesReader(
		writer, request.Body, attendanceMaxFormBytes,
	)
	if err := request.ParseForm(); err != nil {
		http.Redirect(
			writer, request,
			"/attendance/profile?status=invalid",
			http.StatusSeeOther,
		)
		return
	}
	store := profilechanges.NewStore(server.attendanceOTP.db)
	change, err := store.Submit(
		request.Context(),
		session.PersonID,
		request.FormValue("username"),
		request.FormValue("name"),
		request.FormValue("phone"),
		request.FormValue("meetNames"),
	)
	if err != nil {
		status := "invalid"
		switch {
		case errors.Is(err, profilechanges.ErrPendingExists):
			status = "pending"
		case errors.Is(err, profilechanges.ErrNoChanges):
			status = "same"
		case !errors.Is(err, profilechanges.ErrInvalid):
			log.Printf("submit profile mapping change: %v", err)
		}
		http.Redirect(
			writer, request,
			"/attendance/profile?status="+status,
			http.StatusSeeOther,
		)
		return
	}
	if server.store != nil {
		_, err = server.store.Create(
			request.Context(),
			outbound.CreateRequest{
				IdempotencyKey: fmt.Sprintf(
					"profile-mapping-change-%d", change.ID,
				),
				Text: profileApprovalMessage(change),
			},
		)
		if err != nil {
			log.Printf(
				"queue profile mapping approval #%d: %v",
				change.ID, err,
			)
		}
	}
	http.Redirect(
		writer, request,
		"/attendance/profile?status=submitted",
		http.StatusSeeOther,
	)
}

func profileApprovalMessage(change profilechanges.Request) string {
	return fmt.Sprintf(
		"👤 Profile mapping change #%d needs approval\n\n"+
			"Member: @%s — %s\n"+
			"Username: @%s → @%s\n"+
			"Name: %s → %s\n"+
			"WhatsApp: %s → %s\n"+
			"Meet: %s → %s\n\n"+
			"Approve: /profile approve %d\n"+
			"Reject: /profile reject %d <reason>",
		change.ID,
		change.Current.Username,
		change.Current.CanonicalName,
		change.Current.Username,
		change.Requested.Username,
		change.Current.CanonicalName,
		change.Requested.CanonicalName,
		displayWhatsApp(change.Current.WhatsAppJID),
		displayWhatsApp(change.Requested.WhatsAppJID),
		strings.Join(change.Current.MeetAliases, ", "),
		strings.Join(change.Requested.MeetAliases, ", "),
		change.ID,
		change.ID,
	)
}

func displayWhatsApp(raw string) string {
	jid, err := types.ParseJID(raw)
	if err == nil && jid.User != "" {
		return "+" + jid.User
	}
	return raw
}

func disabledAttribute(disabled bool) string {
	if disabled {
		return `disabled aria-disabled="true"`
	}
	return ""
}
