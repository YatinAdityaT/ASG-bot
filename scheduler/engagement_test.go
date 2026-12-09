package scheduler

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"

	"whatsappBot/accountability"
	appdb "whatsappBot/db"
	"whatsappBot/identity"
	"whatsappBot/meetmonitor"
	"whatsappBot/outbound"
)

type engagementMonitorFixture struct {
	roster meetmonitor.CallRoster
	spans  []meetmonitor.AttendanceSpan
	media  []meetmonitor.AttendanceMediaSpan
}

func (fixture *engagementMonitorFixture) CallRoster(
	context.Context,
) (meetmonitor.CallRoster, error) {
	return fixture.roster, nil
}

func (fixture *engagementMonitorFixture) Attendance(
	context.Context,
	time.Time,
	time.Time,
) ([]meetmonitor.AttendanceSpan, error) {
	return append([]meetmonitor.AttendanceSpan(nil), fixture.spans...), nil
}

func (fixture *engagementMonitorFixture) AttendanceMedia(
	context.Context,
	time.Time,
	time.Time,
) ([]meetmonitor.AttendanceMediaSpan, error) {
	return append([]meetmonitor.AttendanceMediaSpan(nil), fixture.media...), nil
}

func TestEngagementProviderQueuesLoneCameraSupportAfterTenMinutes(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.FixedZone("IST", 19800))
	database, jobs := engagementFixture(t, now)
	addEngagementPerson(t, database, "yatin", "Yatin", "916355442207@s.whatsapp.net", "Yatin T")
	addEngagementPerson(t, database, "disha", "Disha", "919353147701@s.whatsapp.net", "Disha")
	joinedAt := now.Add(-20 * time.Minute).UTC()
	fixture := &engagementMonitorFixture{
		roster: meetmonitor.CallRoster{
			MonitorState: "online",
			Participants: []meetmonitor.Participant{{
				ID: "yatin-id", Name: "Yatin T", Cam: true, Mic: "muted",
			}},
			JoinedAt: map[string]time.Time{"yatin-id": joinedAt},
		},
		spans: []meetmonitor.AttendanceSpan{
			{
				ParticipantID: "yatin-id",
				MeetName:      "Yatin T",
				Name:          "Yatin",
				Username:      "yatin",
				JoinedAt:      joinedAt,
			},
			{
				ParticipantID: "disha-old",
				MeetName:      "Disha",
				Name:          "Disha",
				Username:      "disha",
				JoinedAt:      now.AddDate(0, 0, -1).Add(-time.Hour).UTC(),
				LeftAt:        timePointer(now.AddDate(0, 0, -1).UTC()),
			},
		},
		media: []meetmonitor.AttendanceMediaSpan{{
			ParticipantID: "yatin-id",
			MeetName:      "Yatin T",
			Username:      "yatin",
			Kind:          "camera",
			State:         "on",
			StartedAt:     now.Add(-12 * time.Minute).UTC(),
		}},
	}
	provider := NewEngagementProvider(database, jobs, fixture)

	tasks, err := provider.GetDueTasks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want one lone-support task", len(tasks))
	}
	if err := tasks[0].Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	queued, err := jobs.Due(context.Background(), now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 1 {
		t.Fatalf("queued jobs = %#v", queued)
	}
	if !strings.Contains(queued[0].Message, "Yatin") ||
		!strings.Contains(queued[0].Message, "alone") ||
		!strings.Contains(queued[0].Message, "10 min") {
		t.Fatalf("message = %q", queued[0].Message)
	}
	if len(queued[0].MentionedJIDs) != 1 ||
		queued[0].MentionedJIDs[0] != "919353147701@s.whatsapp.net" {
		t.Fatalf("mentions = %v, want Disha only", queued[0].MentionedJIDs)
	}

	tasks, err = provider.GetDueTasks(context.Background(), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("duplicate tasks = %d, want zero", len(tasks))
	}
}

func TestEngagementProviderWaitsForTenContinuousCameraMinutes(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.FixedZone("IST", 19800))
	database, jobs := engagementFixture(t, now)
	addEngagementPerson(t, database, "yatin", "Yatin", "916355442207@s.whatsapp.net", "Yatin T")
	fixture := &engagementMonitorFixture{
		roster: meetmonitor.CallRoster{
			MonitorState: "online",
			Participants: []meetmonitor.Participant{{
				ID: "yatin-id", Name: "Yatin T", Cam: true, Mic: "muted",
			}},
			JoinedAt: map[string]time.Time{
				"yatin-id": now.Add(-30 * time.Minute).UTC(),
			},
		},
		media: []meetmonitor.AttendanceMediaSpan{{
			ParticipantID: "yatin-id",
			MeetName:      "Yatin T",
			Username:      "yatin",
			Kind:          "camera",
			State:         "on",
			StartedAt:     now.Add(-9 * time.Minute).UTC(),
		}},
	}

	tasks, err := NewEngagementProvider(database, jobs, fixture).
		GetDueTasks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("tasks = %d, want zero before ten minutes", len(tasks))
	}
}

func TestEngagementProviderResetsLoneTimerWhenSomeoneLeaves(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.FixedZone("IST", 19800))
	database, jobs := engagementFixture(t, now)
	addEngagementPerson(t, database, "yatin", "Yatin", "916355442207@s.whatsapp.net", "Yatin T")
	leftAt := now.Add(-5 * time.Minute).UTC()
	fixture := &engagementMonitorFixture{
		roster: meetmonitor.CallRoster{
			MonitorState: "online",
			Participants: []meetmonitor.Participant{{
				ID: "yatin-id", Name: "Yatin T", Cam: true, Mic: "muted",
			}},
			JoinedAt: map[string]time.Time{
				"yatin-id": now.Add(-30 * time.Minute).UTC(),
			},
		},
		spans: []meetmonitor.AttendanceSpan{{
			ParticipantID: "recent-departure",
			MeetName:      "Disha",
			Username:      "disha",
			JoinedAt:      now.Add(-20 * time.Minute).UTC(),
			LeftAt:        &leftAt,
		}},
		media: []meetmonitor.AttendanceMediaSpan{{
			ParticipantID: "yatin-id",
			MeetName:      "Yatin T",
			Username:      "yatin",
			Kind:          "camera",
			State:         "on",
			StartedAt:     now.Add(-20 * time.Minute).UTC(),
		}},
	}

	tasks, err := NewEngagementProvider(database, jobs, fixture).
		GetDueTasks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("tasks = %d, want zero five minutes after becoming alone", len(tasks))
	}
}

func TestEngagementProviderQueuesActiveMemberInviteWithStreakData(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 5, 0, 0, time.FixedZone("IST", 19800))
	database, jobs := engagementFixture(t, now)
	addEngagementPerson(t, database, "yatin", "Yatin", "916355442207@s.whatsapp.net", "Yatin T")
	addEngagementPerson(t, database, "disha", "Disha", "919353147701@s.whatsapp.net", "Disha")
	fixture := &engagementMonitorFixture{
		roster: meetmonitor.CallRoster{MonitorState: "online"},
		spans: []meetmonitor.AttendanceSpan{
			engagementDaySpan(now, 0, "yatin", "Yatin T"),
			engagementDaySpan(now, -1, "yatin", "Yatin T"),
			engagementDaySpan(now, -2, "yatin", "Yatin T"),
			engagementDaySpan(now, -1, "disha", "Disha"),
			engagementDaySpan(now, -3, "disha", "Disha"),
		},
	}
	provider := NewEngagementProvider(database, jobs, fixture)

	tasks, err := provider.GetDueTasks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %d, want one afternoon invitation", len(tasks))
	}
	if err := tasks[0].Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	queued, err := jobs.Due(context.Background(), now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(queued) != 1 {
		t.Fatalf("queued jobs = %#v", queued)
	}
	message := queued[0].Message
	for _, text := range []string{
		"MON/WED/FRI NOTIFICATION", "Morning",
		"@916355442207", "3/5d", "3-day streak",
		"@919353147701", "2/5d",
	} {
		if !strings.Contains(message, text) {
			t.Fatalf("message %q does not contain %q", message, text)
		}
	}
	if len(queued[0].MentionedJIDs) != 2 {
		t.Fatalf("mentions = %v, want two active members", queued[0].MentionedJIDs)
	}
}

func TestEngagementProviderUsesOneMorningSlotOnMondayWednesdayFriday(t *testing.T) {
	tests := []struct {
		name      string
		day       int
		hour      int
		wantTasks int
	}{
		{name: "monday morning", day: 7, hour: 9, wantTasks: 1},
		{name: "monday afternoon", day: 7, hour: 14, wantTasks: 0},
		{name: "tuesday morning", day: 8, hour: 9, wantTasks: 0},
		{name: "wednesday morning", day: 9, hour: 9, wantTasks: 1},
		{name: "friday morning", day: 11, hour: 9, wantTasks: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			now := time.Date(
				2026, 12, test.day, test.hour, 5, 0, 0,
				time.FixedZone("IST", 19800),
			)
			database, jobs := engagementFixture(t, now)
			addEngagementPerson(
				t, database, "yatin", "Yatin",
				"916355442207@s.whatsapp.net", "Yatin T",
			)
			fixture := &engagementMonitorFixture{
				roster: meetmonitor.CallRoster{MonitorState: "online"},
				spans: []meetmonitor.AttendanceSpan{
					engagementDaySpan(now, 0, "yatin", "Yatin T"),
				},
			}
			tasks, err := NewEngagementProvider(database, jobs, fixture).
				GetDueTasks(context.Background(), now)
			if err != nil {
				t.Fatal(err)
			}
			if len(tasks) != test.wantTasks {
				t.Fatalf("tasks = %d, want %d", len(tasks), test.wantTasks)
			}
			if test.wantTasks == 0 {
				return
			}
			if err := tasks[0].Run(context.Background(), nil); err != nil {
				t.Fatal(err)
			}
			queued, err := jobs.Due(context.Background(), now, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(queued) != 1 ||
				!strings.Contains(queued[0].Message, "Morning") {
				t.Fatalf("%s queued jobs = %#v", test.name, queued)
			}
		})
	}
}

func TestEngagementProviderDoesNotCatchUpExpiredMorningSlot(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 16, 0, 0, time.FixedZone("IST", 19800))
	database, jobs := engagementFixture(t, now)
	addEngagementPerson(t, database, "yatin", "Yatin", "916355442207@s.whatsapp.net", "Yatin T")
	fixture := &engagementMonitorFixture{
		roster: meetmonitor.CallRoster{MonitorState: "online"},
		spans:  []meetmonitor.AttendanceSpan{engagementDaySpan(now, 0, "yatin", "Yatin T")},
	}

	tasks, err := NewEngagementProvider(database, jobs, fixture).
		GetDueTasks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("tasks = %d, want no stale invitation", len(tasks))
	}
}

func TestEngagementProviderSendsMWFStreakImageWithMentions(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 5, 0, 0, time.FixedZone("IST", 19800))
	database, jobs := engagementFixture(t, now)
	addEngagementPerson(
		t, database, "yatin", "Yatin",
		"916355442207@s.whatsapp.net", "Yatin T",
	)
	fixture := &engagementMonitorFixture{
		roster: meetmonitor.CallRoster{MonitorState: "online"},
		spans: []meetmonitor.AttendanceSpan{
			engagementDaySpan(now, 0, "yatin", "Yatin T"),
			engagementDaySpan(now, -1, "yatin", "Yatin T"),
			engagementDaySpan(now, -2, "yatin", "Yatin T"),
		},
	}
	provider := NewEngagementProvider(
		database,
		jobs,
		fixture,
		WithStreakImageTarget("123456789@g.us"),
	)
	tasks, err := provider.GetDueTasks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 ||
		tasks[0].ID() != "engagement-streak-image-2026-12-07-0540" {
		t.Fatalf("MWF image tasks = %#v", tasks)
	}
	sender := &fakeStreakImageSender{}
	if err := tasks[0].Run(context.Background(), sender); err != nil {
		t.Fatal(err)
	}
	if sender.to.String() != "123456789@g.us" ||
		len(sender.messages) != 1 ||
		sender.messages[0].GetImageMessage() == nil ||
		!strings.Contains(
			sender.messages[0].GetImageMessage().GetCaption(),
			"MON/WED/FRI STREAK CHECK-IN",
		) ||
		!strings.Contains(
			sender.messages[0].GetImageMessage().GetCaption(),
			"@916355442207",
		) ||
		len(sender.messages[0].GetImageMessage().
			GetContextInfo().GetMentionedJID()) != 1 {
		t.Fatalf("sent image = %#v to %s", sender.messages, sender.to)
	}
	if !bytes.HasPrefix(sender.uploaded, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("uploaded data is not PNG: %x", sender.uploaded)
	}
	tasks, err = provider.GetDueTasks(context.Background(), now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("duplicate MWF image tasks = %#v", tasks)
	}
}

func TestEngagementProviderKeepsDNDMemberInImageWithoutMentioningThem(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 5, 0, 0, time.FixedZone("IST", 19800))
	database, jobs := engagementFixture(t, now)
	addEngagementPerson(
		t,
		database,
		"yatin",
		"Yatin",
		"916355442207@s.whatsapp.net",
		"Yatin T",
	)
	person, err := identity.NewStore(database).Get(context.Background(), "yatin")
	if err != nil {
		t.Fatal(err)
	}
	const group = "123456789@g.us"
	if err := accountability.NewDNDStore(database).Set(
		context.Background(),
		group,
		person.ID,
		now.Add(24*time.Hour),
		"admin",
	); err != nil {
		t.Fatal(err)
	}
	fixture := &engagementMonitorFixture{
		roster: meetmonitor.CallRoster{MonitorState: "online"},
		spans: []meetmonitor.AttendanceSpan{
			engagementDaySpan(now, 0, "yatin", "Yatin T"),
			engagementDaySpan(now, -1, "yatin", "Yatin T"),
		},
	}
	provider := NewEngagementProvider(
		database,
		jobs,
		fixture,
		WithStreakImageTarget(group),
	)
	tasks, err := provider.GetDueTasks(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %#v, want streak image", tasks)
	}
	imageTask, ok := tasks[0].(*streakImageTask)
	if !ok {
		t.Fatalf("task type = %T, want *streakImageTask", tasks[0])
	}
	if len(imageTask.members) != 1 {
		t.Fatalf("image members = %#v, want DND member retained", imageTask.members)
	}
	if len(imageTask.mentions) != 0 ||
		strings.Contains(imageTask.caption, "@916355442207") {
		t.Fatalf(
			"DND member was pinged: mentions=%v caption=%q",
			imageTask.mentions,
			imageTask.caption,
		)
	}
}

type fakeStreakImageSender struct {
	uploaded []byte
	to       types.JID
	messages []*waProto.Message
}

func (sender *fakeStreakImageSender) Upload(
	_ context.Context,
	plaintext []byte,
	_ whatsmeow.MediaType,
) (whatsmeow.UploadResponse, error) {
	sender.uploaded = append([]byte(nil), plaintext...)
	return whatsmeow.UploadResponse{
		URL:        "https://example.test/image",
		DirectPath: "/image",
		FileLength: uint64(len(plaintext)),
	}, nil
}

func (sender *fakeStreakImageSender) SendMessage(
	_ context.Context,
	to types.JID,
	message *waProto.Message,
	_ ...whatsmeow.SendRequestExtra,
) (whatsmeow.SendResponse, error) {
	sender.to = to
	sender.messages = append(sender.messages, message)
	return whatsmeow.SendResponse{}, nil
}

func engagementFixture(
	t *testing.T,
	now time.Time,
) (*sql.DB, *outbound.Store) {
	t.Helper()
	_, database, err := appdb.SetupDB(
		context.Background(),
		filepath.Join(t.TempDir(), "engagement.db"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	jobs := outbound.NewStore(
		database,
		outboundTargetGroup,
		outbound.WithClock(func() time.Time { return now }),
	)
	return database, jobs
}

func addEngagementPerson(
	t *testing.T,
	database *sql.DB,
	username, name, jid, meetName string,
) {
	t.Helper()
	if _, err := identity.NewStore(database).Add(
		context.Background(), username, name, jid, meetName,
	); err != nil {
		t.Fatal(err)
	}
}

func engagementDaySpan(
	now time.Time,
	dayOffset int,
	username, meetName string,
) meetmonitor.AttendanceSpan {
	start := time.Date(
		now.Year(), now.Month(), now.Day()+dayOffset,
		8, 0, 0, 0, now.Location(),
	)
	end := start.Add(time.Hour)
	return meetmonitor.AttendanceSpan{
		ParticipantID: username + start.Format("20060102"),
		MeetName:      meetName,
		Name:          strings.Title(username),
		Username:      username,
		JoinedAt:      start.UTC(),
		LeftAt:        &end,
	}
}

func timePointer(value time.Time) *time.Time {
	value = value.UTC()
	return &value
}
