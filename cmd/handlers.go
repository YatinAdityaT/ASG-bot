package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"whatsappBot/accountability"
	"whatsappBot/identity"
	"whatsappBot/meetmonitor"
	"whatsappBot/utils"

	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

const reminderUsage = `Sorry, I couldn't understand that reminder. Try /remind @Alex "submit the form" tomorrow at 3pm or /remind me to stretch in 30 minutes.`
const identityMapUsage = `Identity mapping commands:
/map add @person username | Canonical Name | Meet Name
/map self username | Canonical Name | Meet Name
/map alias username | Another Meet Name
/map show username
/map list
/map remove username`

func (cm *CommandManager) handlePing(ctx context.Context, client utils.MessageSender, info types.MessageInfo, args []string) error {
	return utils.ReplyToMessage(ctx, client, info.Chat, "Pong!", info.ID, info.Sender)
}

func (cm *CommandManager) handleAdmins(
	db *sql.DB,
	ctx context.Context,
	client utils.MessageSender,
	commandCtx CommandContext,
	_ []string,
) error {
	info := commandCtx.Info
	numbers := make([]string, 0, len(cm.admins))
	for number := range cm.admins {
		numbers = append(numbers, number)
	}
	sort.Strings(numbers)

	lines := []string{fmt.Sprintf("Configured admins (%d):", len(numbers))}
	identities := identity.NewStore(db)
	for _, number := range numbers {
		label := "+" + number
		person, err := identities.GetByWhatsAppJID(
			ctx,
			types.NewJID(number, types.DefaultUserServer).String(),
		)
		if err == nil {
			label = fmt.Sprintf("%s (+%s)", person.CanonicalName, number)
		} else if !errors.Is(err, identity.ErrNotFound) {
			return fmt.Errorf("resolve configured admin: %w", err)
		}
		lines = append(lines, "• "+label)
	}
	return utils.ReplyToMessage(
		ctx,
		client,
		info.Chat,
		strings.Join(lines, "\n"),
		info.ID,
		info.Sender,
	)
}

func (cm *CommandManager) handleHelp(ctx context.Context, client utils.MessageSender, info types.MessageInfo, args []string) error {
	var b strings.Builder
	b.WriteString("Hello! I am a bot. Here are my commands:\n\n")

	for _, cmd := range cm.orderedList {
		// Show only non-admin commands to regular users
		if !cmd.IsAdminCommand {
			fmt.Fprintf(&b, "`%s` - %s\n", cmd.Name, cmd.Description)
		}
	}

	return utils.ReplyToMessage(ctx, client, info.Chat, b.String(), info.ID, info.Sender)
}

func (cm *CommandManager) handleAdminHelp(ctx context.Context, client utils.MessageSender, info types.MessageInfo, _ []string) error {
	var b strings.Builder
	b.WriteString("Administrator commands:\n\n")

	for _, command := range cm.orderedList {
		if command.IsAdminCommand {
			fmt.Fprintf(&b, "`%s` - %s\n", command.Name, command.Description)
		}
	}

	return utils.ReplyToMessage(ctx, client, info.Chat, b.String(), info.ID, info.Sender)
}

func (cm *CommandManager) handleToneList(ctx context.Context, client utils.MessageSender, info types.MessageInfo, _ []string) error {
	lines := cm.toneCatalog.ToneList()
	text := "Tone indicators:"
	if len(lines) > 0 {
		text += "\n" + strings.Join(lines, "\n")
	}
	return utils.ReplyToMessage(ctx, client, info.Chat, text, info.ID, info.Sender)
}

func (cm *CommandManager) handleStatus(ctx context.Context, client utils.MessageSender, info types.MessageInfo, args []string) error {
	status, err := cm.statusProvider.Status(ctx)
	if err != nil {
		return fmt.Errorf("get monitor status: %w", err)
	}

	lines := []string{
		"Bot: " + boolString(status.BotOnline, "online", "offline"),
		"Started: " + cm.startedAt.Format("2 Jan 2006, 3:04 PM MST"),
		"Uptime: " + uptimeString(cm.now().Sub(cm.startedAt)),
		"WhatsApp: " + boolString(status.WhatsAppConnected, "connected", "disconnected"),
		"Monitor: " + monitorStateString(status.MonitorState),
		"Last heartbeat: " + heartbeatAgeString(cm.now(), status.MonitorState, status.LastHeartbeatAt),
		"Meeting: " + status.Meeting,
		fmt.Sprintf("Participants: %d", status.Participants),
		"Forwarding: " + boolString(status.ForwardingEnabled, "ON", "OFF"),
		"Extension: " + extensionVersionString(status.ExtensionVersion),
	}
	return utils.ReplyToMessage(ctx, client, info.Chat, strings.Join(lines, "\n"), info.ID, info.Sender)
}

func (cm *CommandManager) handleSelfTest(
	db *sql.DB,
	ctx context.Context,
	client utils.MessageSender,
	commandCtx CommandContext,
	_ []string,
) error {
	status, statusErr := cm.statusProvider.Status(ctx)
	now := cm.now()
	databaseOK := db != nil && db.PingContext(ctx) == nil
	heartbeatFresh := status.LastHeartbeatAt != nil &&
		now.Sub(*status.LastHeartbeatAt) >= 0 &&
		now.Sub(*status.LastHeartbeatAt) <= time.Minute

	type check struct {
		name   string
		passed bool
		detail string
	}
	checks := []check{
		{name: "Group routing", passed: true},
		{name: "Admin access", passed: true},
		{name: "Database", passed: databaseOK},
		{name: "Bot runtime", passed: statusErr == nil && status.BotOnline},
		{name: "WhatsApp", passed: statusErr == nil && status.WhatsAppConnected},
		{
			name:   "Meet monitor",
			passed: statusErr == nil && status.MonitorState == "online" && heartbeatFresh,
			detail: heartbeatAgeString(now, status.MonitorState, status.LastHeartbeatAt),
		},
		{
			name:   "Roster",
			passed: statusErr == nil && status.MonitorState == "online" && status.Participants > 0,
			detail: fmt.Sprintf("%d entries", status.Participants),
		},
		{
			name:   "Forwarding",
			passed: statusErr == nil && status.ForwardingEnabled,
		},
		{
			name:   "Extension",
			passed: statusErr == nil && strings.TrimSpace(status.ExtensionVersion) != "",
			detail: extensionVersionString(status.ExtensionVersion),
		},
	}

	allPassed := true
	lines := make([]string, 1, len(checks)+1)
	for _, item := range checks {
		if !item.passed {
			allPassed = false
		}
		result := boolString(item.passed, "PASS", "FAIL")
		if item.detail != "" {
			result += " — " + item.detail
		}
		lines = append(lines, fmt.Sprintf("• %s: %s", item.name, result))
	}
	lines[0] = "Self-test: " + boolString(allPassed, "PASS", "FAIL")
	info := commandCtx.Info
	return utils.ReplyToMessage(
		ctx,
		client,
		info.Chat,
		strings.Join(lines, "\n"),
		info.ID,
		info.Sender,
	)
}

func (cm *CommandManager) handleMeetMessage(
	db *sql.DB,
	ctx context.Context,
	client utils.MessageSender,
	commandCtx CommandContext,
	args []string,
) error {
	info := commandCtx.Info
	name := strings.TrimSpace(info.PushName)
	if name == "" {
		name = commandCtx.SenderIdentity.User
	}
	if db != nil {
		person, err := identity.NewStore(db).GetByWhatsAppJID(
			ctx,
			commandCtx.SenderIdentity.String(),
		)
		if err == nil {
			name = person.CanonicalName
		} else if !errors.Is(err, identity.ErrNotFound) {
			return fmt.Errorf("resolve Meet message sender: %w", err)
		}
	}
	message := fmt.Sprintf("%q said %q", name, args[0])
	if _, err := cm.meetMessenger.QueueMessage(ctx, message); err != nil {
		return fmt.Errorf("queue Meet message: %w", err)
	}
	return utils.ReplyToMessage(ctx, client, info.Chat, "Queued for Google Meet.", info.ID, info.Sender)
}

func (cm *CommandManager) handleIdentityMap(
	db *sql.DB,
	ctx context.Context,
	client utils.MessageSender,
	commandCtx CommandContext,
	args []string,
) error {
	info := commandCtx.Info
	raw := ""
	if len(args) > 0 {
		raw = strings.TrimSpace(args[0])
	}
	store := identity.NewStore(db)
	reply := func(text string) error {
		return utils.ReplyToMessage(ctx, client, info.Chat, text, info.ID, info.Sender)
	}

	switch {
	case raw == "":
		return reply(identityMapUsage)
	case strings.EqualFold(raw, "list"):
		people, err := store.List(ctx)
		if err != nil {
			return fmt.Errorf("list identity mappings: %w", err)
		}
		if len(people) == 0 {
			return reply("No identity mappings yet.")
		}
		lines := []string{fmt.Sprintf("Identity mappings (%d):", len(people))}
		for _, person := range people {
			lines = append(lines, formatIdentityMapping(person))
		}
		return reply(strings.Join(lines, "\n\n"))
	case strings.HasPrefix(strings.ToLower(raw), "add "):
		if commandCtx.MentionError != nil || len(commandCtx.Mentions) != 1 {
			return reply("Mention exactly one WhatsApp member.\n" + identityMapUsage)
		}
		parts := splitMapFields(raw[len("add "):], 3)
		if parts == nil {
			return reply(identityMapUsage)
		}
		firstFields := strings.Fields(parts[0])
		if len(firstFields) == 0 {
			return reply(identityMapUsage)
		}
		username := firstFields[len(firstFields)-1]
		person, err := store.Add(
			ctx,
			username,
			parts[1],
			commandCtx.Mentions[0].ToNonAD().String(),
			parts[2],
		)
		if err != nil {
			return reply(identityMapError(err))
		}
		return reply(fmt.Sprintf(
			"Mapped @%s to %s with Meet name %q.",
			person.Username,
			person.CanonicalName,
			person.MeetAliases[0],
		))
	case strings.HasPrefix(strings.ToLower(raw), "self "):
		parts := splitMapFields(raw[len("self "):], 3)
		if parts == nil {
			return reply(identityMapUsage)
		}
		person, err := store.Add(
			ctx,
			parts[0],
			parts[1],
			commandCtx.SenderIdentity.String(),
			parts[2],
		)
		if err != nil {
			return reply(identityMapError(err))
		}
		return reply(fmt.Sprintf(
			"Mapped yourself as @%s to %s with Meet name %q.",
			person.Username,
			person.CanonicalName,
			person.MeetAliases[0],
		))
	case strings.HasPrefix(strings.ToLower(raw), "alias "):
		parts := splitMapFields(raw[len("alias "):], 2)
		if parts == nil {
			return reply(identityMapUsage)
		}
		if err := store.AddAlias(ctx, parts[0], parts[1]); err != nil {
			return reply(identityMapError(err))
		}
		return reply(fmt.Sprintf("Added Meet name %q to @%s.", parts[1], parts[0]))
	case strings.HasPrefix(strings.ToLower(raw), "show "):
		username := strings.TrimSpace(raw[len("show "):])
		person, err := store.Get(ctx, username)
		if err != nil {
			return reply(identityMapError(err))
		}
		return reply(formatIdentityMapping(person))
	case strings.HasPrefix(strings.ToLower(raw), "remove "):
		username := strings.TrimSpace(raw[len("remove "):])
		if err := store.Delete(ctx, username); err != nil {
			return reply(identityMapError(err))
		}
		return reply("Removed @" + username + ".")
	default:
		return reply(identityMapUsage)
	}
}

func formatIdentityMapping(person identity.Person) string {
	return fmt.Sprintf(
		"@%s\nName: %s\nWhatsApp: %s\nMeet: %s",
		person.Username,
		person.CanonicalName,
		person.WhatsAppJID,
		strings.Join(person.MeetAliases, ", "),
	)
}

func splitMapFields(value string, count int) []string {
	raw := strings.Split(value, "|")
	if len(raw) != count {
		return nil
	}
	result := make([]string, count)
	for index := range raw {
		result[index] = strings.TrimSpace(raw[index])
		if result[index] == "" {
			return nil
		}
	}
	return result
}

func identityMapError(err error) string {
	switch {
	case errors.Is(err, identity.ErrInvalidUsername):
		return "Username must be 2–32 lowercase letters, numbers, or underscores."
	case errors.Is(err, identity.ErrInvalidName):
		return "Canonical name is invalid."
	case errors.Is(err, identity.ErrInvalidJID):
		return "WhatsApp identity is invalid."
	case errors.Is(err, identity.ErrInvalidAlias):
		return "Meet name is invalid."
	case errors.Is(err, identity.ErrUsernameTaken):
		return "That username is already assigned."
	case errors.Is(err, identity.ErrWhatsAppTaken):
		return "That WhatsApp member already has a mapping."
	case errors.Is(err, identity.ErrAliasTaken):
		return "That Meet name is already assigned."
	case errors.Is(err, identity.ErrNotFound):
		return "No mapping exists for that username."
	default:
		return "The identity mapping could not be updated."
	}
}

func (cm *CommandManager) handleCall(ctx context.Context, client utils.MessageSender, info types.MessageInfo, args []string) error {
	roster, err := cm.callProvider.CallRoster(ctx)
	if err != nil {
		return fmt.Errorf("get Meet call roster: %w", err)
	}
	if roster.MonitorState != "online" {
		return utils.ReplyToMessage(
			ctx,
			client,
			info.Chat,
			"Meet monitor is offline, so I can't verify who is in the call.",
			info.ID,
			info.Sender,
		)
	}

	type mediaState struct {
		cam      bool
		unmuted  bool
		joinedAt time.Time
	}
	unique := make(map[string]mediaState, len(roster.Participants))
	for _, participant := range roster.Participants {
		if isMonitorParticipant(participant) {
			continue
		}
		name := strings.TrimSpace(participant.Name)
		if name != "" {
			current := unique[name]
			current.cam = current.cam || participant.Cam
			current.unmuted = current.unmuted || participant.Mic == "unmuted"
			joinedAt := roster.JoinedAt[participant.ID]
			if !joinedAt.IsZero() &&
				(current.joinedAt.IsZero() || joinedAt.Before(current.joinedAt)) {
				current.joinedAt = joinedAt
			}
			unique[name] = current
		}
	}
	names := make([]string, 0, len(unique))
	for name := range unique {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return utils.ReplyToMessage(ctx, client, info.Chat, "The call is currently empty.", info.ID, info.Sender)
	}

	var reply strings.Builder
	fmt.Fprintf(&reply, "In the call (%d) (cam on, mic off):", len(names))
	for _, name := range names {
		media := unique[name]
		fmt.Fprintf(&reply, "\n• %s", name)
		details := make([]string, 0, 3)
		if media.joinedAt.IsZero() {
			details = append(details, "time unknown")
		} else {
			details = append(
				details,
				formatCallDuration(cm.now().UTC().Sub(media.joinedAt))+" in call",
			)
		}
		if !media.cam {
			details = append(details, "cam off")
		}
		if media.unmuted {
			details = append(details, "mic on")
		}
		fmt.Fprintf(&reply, " — %s", strings.Join(details, " · "))
	}
	return utils.ReplyToMessage(ctx, client, info.Chat, reply.String(), info.ID, info.Sender)
}

func formatCallDuration(duration time.Duration) string {
	if duration < 0 {
		duration = 0
	}
	totalMinutes := int(duration / time.Minute)
	if totalMinutes < 1 {
		return fmt.Sprintf("%ds", int(duration/time.Second))
	}
	if totalMinutes < 60 {
		return fmt.Sprintf("%dm", totalMinutes)
	}
	totalHours := totalMinutes / 60
	minutes := totalMinutes % 60
	if totalHours < 24 {
		if minutes == 0 {
			return fmt.Sprintf("%dh", totalHours)
		}
		return fmt.Sprintf("%dh %dm", totalHours, minutes)
	}
	days := totalHours / 24
	hours := totalHours % 24
	if hours == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd %dh", days, hours)
}

type groupInfoProvider interface {
	GetGroupInfo(context.Context, types.JID) (*types.GroupInfo, error)
}

func (cm *CommandManager) handlePingCall(
	db *sql.DB,
	ctx context.Context,
	client utils.MessageSender,
	commandCtx CommandContext,
	_ []string,
) error {
	info := commandCtx.Info
	roster, err := cm.callProvider.CallRoster(ctx)
	if err != nil {
		return fmt.Errorf("get Meet call roster: %w", err)
	}
	if roster.MonitorState != "online" {
		return utils.ReplyToMessage(
			ctx, client, info.Chat,
			"Meet monitor is offline, so I can't verify who is in the call.",
			info.ID, info.Sender,
		)
	}

	nameSet := make(map[string]struct{}, len(roster.Participants))
	for _, participant := range roster.Participants {
		if isMonitorParticipant(participant) {
			continue
		}
		if name := strings.TrimSpace(participant.Name); name != "" {
			nameSet[name] = struct{}{}
		}
	}
	names := make([]string, 0, len(nameSet))
	for name := range nameSet {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return utils.ReplyToMessage(
			ctx, client, info.Chat, "The call is currently empty.", info.ID, info.Sender,
		)
	}

	groups, ok := client.(groupInfoProvider)
	if !ok {
		return utils.ReplyToMessage(
			ctx, client, info.Chat, "Group mentions are unavailable.", info.ID, info.Sender,
		)
	}
	group, err := groups.GetGroupInfo(ctx, info.Chat)
	if err != nil {
		return fmt.Errorf("get WhatsApp group info: %w", err)
	}

	quietUsers := make(map[string]struct{})
	if db != nil && cm.dndGroup != "" &&
		info.Chat.ToNonAD().String() == cm.dndGroup {
		entries, listErr := accountability.NewDNDStore(db).
			ListActive(ctx, cm.dndGroup, cm.now())
		if listErr != nil {
			return listErr
		}
		for _, entry := range entries {
			jid, parseErr := types.ParseJID(entry.Person.WhatsAppJID)
			if parseErr == nil {
				quietUsers[jid.User] = struct{}{}
			}
		}
	}

	mentioned := make([]string, 0, len(group.Participants))
	labels := make([]string, 0, len(group.Participants))
	seen := make(map[string]struct{}, len(group.Participants))
	for _, participant := range group.Participants {
		if _, quiet := quietUsers[participant.JID.User]; quiet {
			continue
		}
		if _, quiet := quietUsers[participant.PhoneNumber.User]; quiet {
			continue
		}
		mentionJID := participant.JID
		if mentionJID.User == "" {
			mentionJID = participant.PhoneNumber
		}
		mentionJID = mentionJID.ToNonAD()
		if mentionJID.User == "" {
			continue
		}
		key := mentionJID.String()
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		mentioned = append(mentioned, key)
		labelJID := participant.PhoneNumber
		if labelJID.User == "" {
			labelJID = mentionJID
		}
		labels = append(labels, "@"+labelJID.User)
	}
	if len(mentioned) == 0 {
		return utils.ReplyToMessage(
			ctx, client, info.Chat, "No group members were available to mention.", info.ID, info.Sender,
		)
	}

	text := fmt.Sprintf(
		"📣 %s\nThese people are in the call (%d): %s",
		strings.Join(labels, " "),
		len(names),
		strings.Join(names, ", "),
	)
	_, err = client.SendMessage(ctx, info.Chat, &waProto.Message{
		ExtendedTextMessage: &waProto.ExtendedTextMessage{
			Text: &text,
			ContextInfo: &waProto.ContextInfo{
				MentionedJID: mentioned,
			},
		},
	})
	return err
}

func isMonitorParticipant(participant meetmonitor.Participant) bool {
	return participant.Self ||
		strings.EqualFold(strings.TrimSpace(participant.Name), "ADHD SUPPORT GROUP")
}

func boolString(value bool, whenTrue, whenFalse string) string {
	if value {
		return whenTrue
	}
	return whenFalse
}

func monitorStateString(state string) string {
	if state == "never_seen" {
		return "never seen"
	}
	return state
}

func heartbeatAgeString(now time.Time, state string, lastHeartbeatAt *time.Time) string {
	if state == "never_seen" {
		return "never"
	}
	if lastHeartbeatAt == nil {
		return "unknown"
	}

	age := now.Sub(lastHeartbeatAt.UTC())
	if age < 0 {
		age = 0
	}
	if age < time.Minute {
		return fmt.Sprintf("%ds ago", int(age/time.Second))
	}
	if age < time.Hour {
		return fmt.Sprintf("%dm ago", int(age/time.Minute))
	}
	return fmt.Sprintf("%dh ago", int(age/time.Hour))
}

func extensionVersionString(version string) string {
	if strings.TrimSpace(version) == "" {
		return "unknown"
	}
	return version
}

func uptimeString(uptime time.Duration) string {
	if uptime < 0 {
		uptime = 0
	}
	days := int(uptime / (24 * time.Hour))
	hours := int(uptime/time.Hour) % 24
	minutes := int(uptime/time.Minute) % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	if minutes > 0 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%ds", int(uptime/time.Second))
}

func (cm *CommandManager) handleDie(ctx context.Context, client utils.MessageSender, info types.MessageInfo, args []string) error {
	response := "Goodbye cruel world!"
	if err := utils.ReplyToMessage(ctx, client, info.Chat, response, info.ID, info.Sender); err != nil {
		return err
	}
	if cm.shutdown != nil {
		cm.shutdown()
	}
	return nil
}

func (cm *CommandManager) handleReminder(db *sql.DB, ctx context.Context, client utils.MessageSender, commandCtx CommandContext, args []string) error {
	info := commandCtx.Info
	if commandCtx.MentionError != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, reminderUsage, info.ID, info.Sender)
	}

	rawReminder := strings.TrimSpace(args[0])
	mentions := commandCtx.Mentions
	requesterName := info.PushName
	var identityStore *identity.Store
	if db != nil {
		identityStore = identity.NewStore(db)
		requester, err := identityStore.GetByWhatsAppJID(
			ctx, commandCtx.SenderIdentity.String(),
		)
		if err == nil {
			requesterName = requester.CanonicalName
		} else if !errors.Is(err, identity.ErrNotFound) {
			return fmt.Errorf("resolve reminder requester: %w", err)
		}
	}

	fields := strings.Fields(rawReminder)
	if len(mentions) == 0 && len(fields) >= 3 &&
		!strings.EqualFold(fields[0], "me") &&
		(strings.EqualFold(fields[1], "to") || strings.EqualFold(fields[1], "about")) {
		if identityStore == nil {
			return utils.ReplyToMessage(
				ctx, client, info.Chat, reminderUsage, info.ID, info.Sender,
			)
		}
		person, err := identityStore.Get(ctx, strings.ToLower(fields[0]))
		if errors.Is(err, identity.ErrNotFound) {
			return utils.ReplyToMessage(
				ctx, client, info.Chat,
				"No mapping exists for @"+strings.ToLower(fields[0])+".",
				info.ID, info.Sender,
			)
		}
		if err != nil {
			return fmt.Errorf("resolve reminder username: %w", err)
		}
		target, err := types.ParseJID(person.WhatsAppJID)
		if err != nil {
			return fmt.Errorf("parse mapped reminder target: %w", err)
		}
		mentions = []types.JID{target.ToNonAD()}
		rawReminder = "@" + person.Username + rawReminder[len(fields[0]):]
	}

	request, err := utils.ParseReminder(
		"/remind "+rawReminder,
		mentions,
		commandCtx.SenderIdentity,
		requesterName,
		cm.now(),
	)
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, reminderUsage, info.ID, info.Sender)
	}

	recurrenceKind := utils.RecurrenceNone
	var recurrenceWeekday any
	if request.Recurrence.IsRecurring() {
		recurrenceKind = request.Recurrence.Kind
		if recurrenceKind == utils.RecurrenceWeekly {
			recurrenceWeekday = int(request.Recurrence.Weekday)
		}
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO reminders (
			chat_id, to_id, requested_by, message, remind_at, body,
			requester_name, recurrence_kind, recurrence_weekday, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		info.Chat.String(),
		request.Target.String(),
		request.Requester.String(),
		reminderDeliveryMessage(request),
		request.RemindAt,
		request.Body,
		request.RequesterName,
		recurrenceKind,
		recurrenceWeekday,
		cm.now().UTC().UnixNano(),
	)
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to save reminder: "+err.Error(), info.ID, info.Sender)
	}

	resp := fmt.Sprintf("✅ Reminder set for %s: \"%s\"", request.RemindAt.Format("3:04PM Jan 2"), request.Body)
	if request.Recurrence.IsRecurring() {
		resp = fmt.Sprintf(
			"✅ Repeating reminder set for %s (%s): %q",
			request.RemindAt.Format("3:04PM Jan 2"),
			request.Recurrence.Label(),
			request.Body,
		)
	}
	return utils.ReplyToMessage(ctx, client, info.Chat, resp, info.ID, info.Sender)
}

func reminderDeliveryMessage(request utils.ReminderRequest) string {
	return utils.FormatReminderDelivery(
		request.Target,
		request.Requester,
		request.RequesterName,
		request.Body,
		request.RemindAt,
	)
}

func (cm *CommandManager) handleRemindList(db *sql.DB, ctx context.Context, client utils.MessageSender, commandCtx CommandContext, args []string) error {
	info := commandCtx.Info
	rows, err := db.QueryContext(ctx,
		`SELECT id, message, remind_at, recurrence_kind, recurrence_weekday
		 FROM reminders
		 WHERE chat_id = ? AND requested_by = ? AND active = 1
		 ORDER BY remind_at ASC`,
		info.Chat.String(), commandCtx.SenderIdentity.String(),
	)
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to retrieve reminders", info.ID, info.Sender)
	}
	defer rows.Close()

	var response strings.Builder
	for rows.Next() {
		var id int
		var msg string
		var remindAt time.Time
		var recurrenceKind string
		var recurrenceWeekday sql.NullInt64
		if err := rows.Scan(
			&id, &msg, &remindAt, &recurrenceKind, &recurrenceWeekday,
		); err != nil {
			return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to retrieve reminders", info.ID, info.Sender)
		}
		recurrence := recurrenceFromColumns(recurrenceKind, recurrenceWeekday)
		label := ""
		if recurrence.IsRecurring() {
			label = " (" + recurrence.Label() + ")"
		}
		response.WriteString(fmt.Sprintf(
			"[ID: %d]: %s%s – %s\n",
			id,
			remindAt.Format("3:04PM Jan 2"),
			label,
			msg,
		))
	}
	if err := rows.Err(); err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to retrieve reminders", info.ID, info.Sender)
	}

	if response.Len() == 0 {
		response.WriteString("📭 No reminders found.")
	}

	return utils.ReplyToMessage(ctx, client, info.Chat, response.String(), info.ID, info.Sender)
}

func (cm *CommandManager) handleRemindDelete(db *sql.DB, ctx context.Context, client utils.MessageSender, commandCtx CommandContext, args []string) error {
	info := commandCtx.Info
	if len(args) < 1 {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Please specify the ID to delete.", info.ID, info.Sender)
	}

	id, err := strconv.Atoi(args[0])
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Invalid ID format.", info.ID, info.Sender)
	}

	res, err := db.ExecContext(ctx,
		`UPDATE reminders SET active = 0, updated_at = ?
		 WHERE id = ? AND chat_id = ? AND requested_by = ? AND active = 1`,
		cm.now().UTC().UnixNano(), id, info.Chat.String(),
		commandCtx.SenderIdentity.String(),
	)
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to delete reminder.", info.ID, info.Sender)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to delete reminder.", info.ID, info.Sender)
	}
	if n == 0 {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Reminder not found or doesn't belong to this chat.", info.ID, info.Sender)
	}
	return utils.ReplyToMessage(ctx, client, info.Chat, "✅ Reminder deleted.", info.ID, info.Sender)
}

func (cm *CommandManager) handleRemindUpdate(db *sql.DB, ctx context.Context, client utils.MessageSender, commandCtx CommandContext, args []string) error {
	info := commandCtx.Info
	if commandCtx.MentionError != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, reminderUsage, info.ID, info.Sender)
	}
	if len(args) < 2 {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Usage: /remind update <id> <new time> <message>", info.ID, info.Sender)
	}

	id, err := strconv.Atoi(args[0])
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Invalid ID format.", info.ID, info.Sender)
	}

	request, err := utils.ParseReminder(
		"/remind "+args[1],
		nil,
		commandCtx.SenderIdentity,
		info.PushName,
		cm.now(),
	)
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to parse time or message.", info.ID, info.Sender)
	}

	var targetRaw string
	err = db.QueryRowContext(ctx,
		"SELECT to_id FROM reminders WHERE id = ? AND chat_id = ? AND requested_by = ?",
		id, info.Chat.String(), commandCtx.SenderIdentity.String(),
	).Scan(&targetRaw)
	if err == sql.ErrNoRows {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Reminder not found or doesn't belong to this chat.", info.ID, info.Sender)
	}
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to update reminder.", info.ID, info.Sender)
	}
	target, err := types.ParseJID(targetRaw)
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to update reminder.", info.ID, info.Sender)
	}
	request.Target = target.ToNonAD()

	recurrenceKind := utils.RecurrenceNone
	var recurrenceWeekday any
	if request.Recurrence.IsRecurring() {
		recurrenceKind = request.Recurrence.Kind
		if recurrenceKind == utils.RecurrenceWeekly {
			recurrenceWeekday = int(request.Recurrence.Weekday)
		}
	}
	res, err := db.ExecContext(ctx,
		`UPDATE reminders
		 SET message = ?, remind_at = ?, body = ?, requester_name = ?,
		     recurrence_kind = ?, recurrence_weekday = ?, active = 1,
		     updated_at = ?
		 WHERE id = ? AND chat_id = ? AND requested_by = ?`,
		reminderDeliveryMessage(request), request.RemindAt, request.Body,
		request.RequesterName, recurrenceKind, recurrenceWeekday,
		cm.now().UTC().UnixNano(), id, info.Chat.String(),
		commandCtx.SenderIdentity.String(),
	)
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to update reminder.", info.ID, info.Sender)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Failed to update reminder.", info.ID, info.Sender)
	}
	if n == 0 {
		return utils.ReplyToMessage(ctx, client, info.Chat, "Reminder not found or doesn't belong to this chat.", info.ID, info.Sender)
	}
	return utils.ReplyToMessage(ctx, client, info.Chat, "✅ Reminder updated.", info.ID, info.Sender)
}

// func (cm *CommandManager) handleToneList(ctx context.Context, client *whatsmeow.Client, info types.MessageInfo, args []string) {

// }

// func (cm *CommandManager) handleMute(ctx context.Context, client *whatsmeow.Client, info types.MessageInfo, args []string) {

// }

// func (cm *CommandManager) handleUnmute(ctx context.Context, client *whatsmeow.Client, info types.MessageInfo, args []string) {

// }
