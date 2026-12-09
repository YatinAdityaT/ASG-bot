package scheduler

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"

	"whatsappBot/accountability"
	"whatsappBot/identity"
	"whatsappBot/meetmonitor"
	"whatsappBot/outbound"
	"whatsappBot/utils"
)

const (
	loneCameraDelay      = 10 * time.Minute
	invitationCatchup    = 15 * time.Minute
	recentAttendanceDays = 5
)

var engagementLocation = time.FixedZone("IST", 5*60*60+30*60)

type engagementMonitor interface {
	CallRoster(context.Context) (meetmonitor.CallRoster, error)
	Attendance(
		context.Context,
		time.Time,
		time.Time,
	) ([]meetmonitor.AttendanceSpan, error)
	AttendanceMedia(
		context.Context,
		time.Time,
		time.Time,
	) ([]meetmonitor.AttendanceMediaSpan, error)
}

type EngagementProvider struct {
	database   *sql.DB
	jobs       *outbound.Store
	identities *identity.Store
	dnd        *accountability.DNDStore
	monitor    engagementMonitor
	imageGroup string
}

type EngagementOption func(*EngagementProvider)

func WithStreakImageTarget(group string) EngagementOption {
	return func(provider *EngagementProvider) {
		provider.imageGroup = strings.TrimSpace(group)
	}
}

type engagementMember struct {
	person     identity.Person
	activeDays int
	streak     int
}

type engagementSlot struct {
	minutes int
	label   string
	icon    string
}

var engagementSlots = []engagementSlot{
	{minutes: 9 * 60, label: "Morning", icon: "☀️"},
}

type engagementQueueTask struct {
	jobs    *outbound.Store
	request outbound.CreateRequest
	dueAt   time.Time
}

func NewEngagementProvider(
	database *sql.DB,
	jobs *outbound.Store,
	monitor engagementMonitor,
	options ...EngagementOption,
) TaskProvider {
	if database == nil || jobs == nil || monitor == nil {
		return nil
	}
	provider := &EngagementProvider{
		database:   database,
		jobs:       jobs,
		identities: identity.NewStore(database),
		dnd:        accountability.NewDNDStore(database),
		monitor:    monitor,
	}
	for _, option := range options {
		option(provider)
	}
	return provider
}

func (p *EngagementProvider) GetDueTasks(
	ctx context.Context,
	now time.Time,
) ([]ScheduledTask, error) {
	now = now.UTC()
	roster, err := p.monitor.CallRoster(ctx)
	if err != nil {
		return nil, fmt.Errorf("load engagement call roster: %w", err)
	}

	var tasks []ScheduledTask
	loneTask, err := p.loneSupportTask(ctx, roster, now)
	if err != nil {
		return nil, err
	}
	if loneTask != nil {
		tasks = append(tasks, loneTask)
	}
	if p.imageGroup == "" {
		inviteTask, err := p.invitationTask(ctx, roster, now)
		if err != nil {
			return nil, err
		}
		if inviteTask != nil {
			tasks = append(tasks, inviteTask)
		}
	}
	imageTask, err := p.streakImageTask(ctx, roster, now)
	if err != nil {
		return nil, err
	}
	if imageTask != nil {
		tasks = append(tasks, imageTask)
	}
	return tasks, nil
}

func (p *EngagementProvider) loneSupportTask(
	ctx context.Context,
	roster meetmonitor.CallRoster,
	now time.Time,
) (ScheduledTask, error) {
	if roster.MonitorState != "online" {
		return nil, nil
	}
	participants := humanParticipants(roster.Participants)
	if len(participants) != 1 || !participants[0].Cam {
		return nil, nil
	}
	participant := participants[0]
	candidateStart, ok := roster.JoinedAt[participant.ID]
	if !ok || candidateStart.IsZero() {
		return nil, nil
	}
	candidateStart = candidateStart.UTC()

	media, err := p.monitor.AttendanceMedia(
		ctx,
		candidateStart,
		now.Add(time.Nanosecond),
	)
	if err != nil {
		return nil, fmt.Errorf("load lone-camera media: %w", err)
	}
	cameraOn := false
	for _, span := range media {
		if span.ParticipantID == participant.ID &&
			span.Kind == "camera" &&
			span.State == "on" &&
			span.EndedAt == nil {
			cameraOn = true
			if span.StartedAt.After(candidateStart) {
				candidateStart = span.StartedAt.UTC()
			}
		}
	}
	if !cameraOn {
		return nil, nil
	}

	spans, err := p.monitor.Attendance(
		ctx,
		candidateStart,
		now.Add(time.Nanosecond),
	)
	if err != nil {
		return nil, fmt.Errorf("load lone-call attendance: %w", err)
	}
	for _, span := range spans {
		if span.ParticipantID != participant.ID &&
			span.LeftAt != nil &&
			span.LeftAt.After(candidateStart) &&
			!span.LeftAt.After(now) {
			candidateStart = span.LeftAt.UTC()
		}
	}
	if now.Sub(candidateStart) < loneCameraDelay {
		return nil, nil
	}

	localDate := now.In(engagementLocation).Format("2006-01-02")
	sum := sha256.Sum256([]byte(participant.ID))
	key := "engagement-lone-" + localDate + "-" + hex.EncodeToString(sum[:8])
	exists, err := p.jobs.Exists(ctx, key)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, nil
	}

	lonePerson, mapped := p.personForMeetName(ctx, participant.Name)
	excluded, err := p.dndUsernames(ctx, now)
	if err != nil {
		return nil, err
	}
	displayName := participant.Name
	if mapped {
		excluded[lonePerson.Username] = struct{}{}
		displayName = lonePerson.CanonicalName
	}
	members, err := p.activeMembers(ctx, now, excluded)
	if err != nil {
		return nil, err
	}
	mentions := memberJIDs(members)
	callout := memberMentionList(members, false)
	if callout != "" {
		callout += " "
	}
	text := fmt.Sprintf(
		"💛 %s has been in the call alone with their camera on for 10 min. "+
			"%sIf you can, please join and support them.",
		displayName,
		callout,
	)
	return &engagementQueueTask{
		jobs: p.jobs,
		request: outbound.CreateRequest{
			IdempotencyKey: key,
			Text:           text,
			MentionedJIDs:  mentions,
		},
		dueAt: now,
	}, nil
}

func (p *EngagementProvider) invitationTask(
	ctx context.Context,
	roster meetmonitor.CallRoster,
	now time.Time,
) (ScheduledTask, error) {
	localNow := now.In(engagementLocation)
	if !isEngagementInvitationDay(localNow) {
		return nil, nil
	}
	var dueSlot *engagementSlot
	var scheduled time.Time
	for index := range engagementSlots {
		slot := &engagementSlots[index]
		slotTime := time.Date(
			localNow.Year(),
			localNow.Month(),
			localNow.Day(),
			slot.minutes/60,
			slot.minutes%60,
			0,
			0,
			engagementLocation,
		)
		if !localNow.Before(slotTime) &&
			localNow.Before(slotTime.Add(invitationCatchup)) {
			dueSlot = slot
			scheduled = slotTime
			break
		}
	}
	if dueSlot == nil {
		return nil, nil
	}

	key := fmt.Sprintf(
		"engagement-invite-%s-%04d",
		localNow.Format("2006-01-02"),
		dueSlot.minutes,
	)
	exists, err := p.jobs.Exists(ctx, key)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, nil
	}

	excluded := p.currentUsernames(ctx, roster)
	if err := p.addDNDUsernames(ctx, now, excluded); err != nil {
		return nil, err
	}
	members, err := p.activeMembers(ctx, now, excluded)
	if err != nil {
		return nil, err
	}
	if len(members) == 0 {
		return nil, nil
	}
	text := fmt.Sprintf(
		"📅 MON/WED/FRI NOTIFICATION\n%s %s check-in: %s. "+
			"Join the call and keep your momentum going!",
		dueSlot.icon,
		dueSlot.label,
		memberMentionList(members, true),
	)
	return &engagementQueueTask{
		jobs: p.jobs,
		request: outbound.CreateRequest{
			IdempotencyKey: key,
			Text:           text,
			MentionedJIDs:  memberJIDs(members),
			SendAt:         scheduled.UTC(),
		},
		dueAt: scheduled.UTC(),
	}, nil
}

func (p *EngagementProvider) activeMembers(
	ctx context.Context,
	now time.Time,
	excluded map[string]struct{},
) ([]engagementMember, error) {
	localNow := now.In(engagementLocation)
	today := startOfLocalDay(localNow)
	from := today.AddDate(0, 0, -(recentAttendanceDays - 1))
	spans, err := p.monitor.Attendance(ctx, from.UTC(), now.Add(time.Nanosecond))
	if err != nil {
		return nil, fmt.Errorf("load recent attendance: %w", err)
	}

	active := make(map[string]map[string]struct{})
	for _, span := range spans {
		username := strings.ToLower(strings.TrimSpace(span.Username))
		if username == "" || username == "asg_bot" ||
			strings.EqualFold(strings.TrimSpace(span.MeetName), "ADHD SUPPORT GROUP") {
			continue
		}
		if _, skip := excluded[username]; skip {
			continue
		}
		end := now
		if span.LeftAt != nil && span.LeftAt.Before(end) {
			end = span.LeftAt.UTC()
		}
		if !end.After(span.JoinedAt) {
			continue
		}
		for day := from; !day.After(today); day = day.AddDate(0, 0, 1) {
			dayEnd := day.AddDate(0, 0, 1)
			if span.JoinedAt.Before(dayEnd.UTC()) && end.After(day.UTC()) {
				if active[username] == nil {
					active[username] = make(map[string]struct{})
				}
				active[username][day.Format("2006-01-02")] = struct{}{}
			}
		}
	}

	members := make([]engagementMember, 0, len(active))
	for username, days := range active {
		person, err := p.identities.Get(ctx, username)
		if errors.Is(err, identity.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("resolve active member %s: %w", username, err)
		}
		if _, err := types.ParseJID(person.WhatsAppJID); err != nil {
			continue
		}
		streakDay := today
		if _, attendedToday := days[today.Format("2006-01-02")]; !attendedToday {
			streakDay = today.AddDate(0, 0, -1)
		}
		streak := 0
		for {
			if _, attended := days[streakDay.Format("2006-01-02")]; !attended {
				break
			}
			streak++
			streakDay = streakDay.AddDate(0, 0, -1)
		}
		members = append(members, engagementMember{
			person:     person,
			activeDays: len(days),
			streak:     streak,
		})
	}
	sort.Slice(members, func(i, j int) bool {
		if members[i].streak != members[j].streak {
			return members[i].streak > members[j].streak
		}
		if members[i].activeDays != members[j].activeDays {
			return members[i].activeDays > members[j].activeDays
		}
		return strings.ToLower(members[i].person.CanonicalName) <
			strings.ToLower(members[j].person.CanonicalName)
	})
	return members, nil
}

func (p *EngagementProvider) currentUsernames(
	ctx context.Context,
	roster meetmonitor.CallRoster,
) map[string]struct{} {
	result := make(map[string]struct{})
	if roster.MonitorState != "online" {
		return result
	}
	for _, participant := range humanParticipants(roster.Participants) {
		if person, ok := p.personForMeetName(ctx, participant.Name); ok {
			result[person.Username] = struct{}{}
		}
	}
	return result
}

func (p *EngagementProvider) dndUsernames(
	ctx context.Context,
	now time.Time,
) (map[string]struct{}, error) {
	result := make(map[string]struct{})
	if err := p.addDNDUsernames(ctx, now, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (p *EngagementProvider) addDNDUsernames(
	ctx context.Context,
	now time.Time,
	result map[string]struct{},
) error {
	if p.imageGroup == "" {
		return nil
	}
	entries, err := p.dnd.ListActive(ctx, p.imageGroup, now)
	if err != nil {
		return fmt.Errorf("load accountability DND: %w", err)
	}
	for _, entry := range entries {
		result[strings.ToLower(entry.Person.Username)] = struct{}{}
	}
	return nil
}

func (p *EngagementProvider) personForMeetName(
	ctx context.Context,
	name string,
) (identity.Person, bool) {
	person, err := p.identities.GetByMeetAlias(ctx, name)
	return person, err == nil
}

func (task *engagementQueueTask) Run(
	ctx context.Context,
	_ utils.MessageSender,
) error {
	_, err := task.jobs.Create(ctx, task.request)
	if err != nil {
		return fmt.Errorf("queue engagement message: %w", err)
	}
	return nil
}

func (task *engagementQueueTask) Time() time.Time {
	return task.dueAt
}

func (task *engagementQueueTask) ID() string {
	return task.request.IdempotencyKey
}

func humanParticipants(participants []meetmonitor.Participant) []meetmonitor.Participant {
	result := make([]meetmonitor.Participant, 0, len(participants))
	for _, participant := range participants {
		if participant.Self ||
			strings.EqualFold(strings.TrimSpace(participant.Name), "ADHD SUPPORT GROUP") {
			continue
		}
		result = append(result, participant)
	}
	return result
}

func memberJIDs(members []engagementMember) []string {
	result := make([]string, 0, len(members))
	for _, member := range members {
		result = append(result, member.person.WhatsAppJID)
	}
	return result
}

func memberMentionList(members []engagementMember, includeStats bool) string {
	parts := make([]string, 0, len(members))
	for _, member := range members {
		jid, err := types.ParseJID(member.person.WhatsAppJID)
		if err != nil {
			continue
		}
		label := "@" + jid.User
		if includeStats {
			label += fmt.Sprintf(" %d/5d", member.activeDays)
			if member.streak >= 2 {
				label += fmt.Sprintf(" · %d-day streak", member.streak)
			}
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

func startOfLocalDay(value time.Time) time.Time {
	return time.Date(
		value.Year(),
		value.Month(),
		value.Day(),
		0,
		0,
		0,
		0,
		engagementLocation,
	)
}

func isEngagementInvitationDay(localNow time.Time) bool {
	switch localNow.Weekday() {
	case time.Monday, time.Wednesday, time.Friday:
		return true
	default:
		return false
	}
}
