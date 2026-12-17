package accountability

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type replyTestSender struct {
	messages []*waProto.Message
}

func (s *replyTestSender) SendMessage(
	_ context.Context,
	_ types.JID,
	message *waProto.Message,
	_ ...whatsmeow.SendRequestExtra,
) (whatsmeow.SendResponse, error) {
	s.messages = append(s.messages, message)
	return whatsmeow.SendResponse{}, nil
}

func TestQuotedReplyRejectsBuddyAndLetsOwnerStart(t *testing.T) {
	store, ctx, action := testStartAction(t)
	if err := store.MarkDelivered(ctx, action, "PROMPT", action.DueAt); err != nil {
		t.Fatal(err)
	}
	sender := &replyTestSender{}
	now := action.DueAt.Add(2 * time.Minute)
	handler := NewReplyHandler(store, sender, func() time.Time { return now })

	buddyEvent := accountabilityReplyEvent(
		t, action.ChatID, "buddy@s.whatsapp.net", "", "started", "PROMPT",
	)
	handled, err := handler.HandleAccountabilityReply(ctx, buddyEvent)
	if err != nil || !handled {
		t.Fatalf("buddy response handled=%v err=%v", handled, err)
	}
	if got := sender.messages[len(sender.messages)-1].
		GetExtendedTextMessage().GetText(); !strings.Contains(got, "Only Yatin") {
		t.Fatalf("buddy rejection = %q", got)
	}

	ownerEvent := accountabilityReplyEvent(
		t,
		action.ChatID,
		"12345@lid",
		action.OwnerJID,
		"started",
		"PROMPT",
	)
	handled, err = handler.HandleAccountabilityReply(ctx, ownerEvent)
	if err != nil || !handled {
		t.Fatalf("owner response handled=%v err=%v", handled, err)
	}
	if got := sender.messages[len(sender.messages)-1].
		GetExtendedTextMessage().GetText(); !strings.Contains(got, "Started walk to office") {
		t.Fatalf("owner confirmation = %q", got)
	}
}

func TestSkipWithoutReasonDoesNotConsumeQuotedPrompt(t *testing.T) {
	store, ctx, action := testStartAction(t)
	if err := store.MarkDelivered(ctx, action, "SKIP-PROMPT", action.DueAt); err != nil {
		t.Fatal(err)
	}
	sender := &replyTestSender{}
	handler := NewReplyHandler(store, sender, func() time.Time {
		return action.DueAt.Add(time.Minute)
	})

	event := accountabilityReplyEvent(
		t, action.ChatID, action.OwnerJID, "", "skip", "SKIP-PROMPT",
	)
	handled, err := handler.HandleAccountabilityReply(ctx, event)
	if err != nil || !handled {
		t.Fatalf("blank skip handled=%v err=%v", handled, err)
	}
	if got := sender.messages[len(sender.messages)-1].
		GetExtendedTextMessage().GetText(); !strings.Contains(got, "include a reason") {
		t.Fatalf("blank skip reply = %q", got)
	}

	event.Message.GetExtendedTextMessage().Text = stringPointer("skip sore ankle")
	handled, err = handler.HandleAccountabilityReply(ctx, event)
	if err != nil || !handled {
		t.Fatalf("reasoned skip handled=%v err=%v", handled, err)
	}
	if got := sender.messages[len(sender.messages)-1].
		GetExtendedTextMessage().GetText(); !strings.Contains(got, "sore ankle") {
		t.Fatalf("reasoned skip confirmation = %q", got)
	}
}

func TestSnoozeReplyParserMovesOnlyCurrentOccurrence(t *testing.T) {
	store, ctx, action := testStartAction(t)
	if err := store.MarkDelivered(ctx, action, "SNOOZE", action.DueAt); err != nil {
		t.Fatal(err)
	}
	now := action.DueAt.Add(time.Minute)
	sender := &replyTestSender{}
	handler := NewReplyHandler(store, sender, func() time.Time { return now })
	event := accountabilityReplyEvent(
		t, action.ChatID, action.OwnerJID, "", "snooze 15m", "SNOOZE",
	)
	handled, err := handler.HandleAccountabilityReply(ctx, event)
	if err != nil || !handled {
		t.Fatalf("snooze handled=%v err=%v", handled, err)
	}
	if actions := due(t, store, ctx, now.Add(14*time.Minute)); len(actions) != 0 {
		t.Fatalf("routine due before snooze: %#v", actions)
	}
	actions := due(t, store, ctx, now.Add(15*time.Minute))
	if len(actions) != 1 || actions[0].Phase != PhaseStart {
		t.Fatalf("routine after snooze: %#v", actions)
	}
}

func TestBareSnoozeNumberMeansMinutes(t *testing.T) {
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	action, recognized := parseReplyAction("snooze 10", now)
	if !recognized || action.Kind != "snooze" ||
		!action.SnoozeUntil.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("parseReplyAction() = %#v, %v", action, recognized)
	}
}

func TestSnoozeReplyAcceptsNaturalClockTime(t *testing.T) {
	ist := time.FixedZone("IST", int((5*time.Hour+30*time.Minute)/time.Second))
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, ist)
	action, recognized := parseReplyAction("snooze 3pm", now)
	want := time.Date(2026, 12, 17, 15, 0, 0, 0, ist)
	if !recognized || action.Kind != "snooze" ||
		!action.SnoozeUntil.Equal(want) {
		t.Fatalf("parseReplyAction() = %#v, %v; want %v", action, recognized, want)
	}
}

func TestInvalidSnoozeExplainsValidFormatsWithoutConsumingPrompt(t *testing.T) {
	store, ctx, action := testStartAction(t)
	if err := store.MarkDelivered(ctx, action, "BAD-SNOOZE", action.DueAt); err != nil {
		t.Fatal(err)
	}
	sender := &replyTestSender{}
	handler := NewReplyHandler(store, sender, func() time.Time {
		return action.DueAt
	})
	event := accountabilityReplyEvent(
		t, action.ChatID, action.OwnerJID, "", "snooze sometime", "BAD-SNOOZE",
	)
	handled, err := handler.HandleAccountabilityReply(ctx, event)
	if err != nil || !handled {
		t.Fatalf("invalid snooze handled=%v err=%v", handled, err)
	}
	got := sender.messages[len(sender.messages)-1].
		GetExtendedTextMessage().GetText()
	if !strings.Contains(got, "snooze 3pm") {
		t.Fatalf("invalid snooze reply = %q", got)
	}
	actions := due(t, store, ctx, action.ScheduledStart.Add(action.Followup))
	if len(actions) != 1 || actions[0].Phase != PhaseFollowup {
		t.Fatalf("invalid snooze consumed prompt: %#v", actions)
	}
}

func TestOwnerCanFinishUsingAlreadyHandledStartPrompt(t *testing.T) {
	store, ctx, action := testStartAction(t)
	if err := store.MarkDelivered(ctx, action, "START-AND-DONE", action.DueAt); err != nil {
		t.Fatal(err)
	}
	now := action.DueAt.Add(time.Minute)
	sender := &replyTestSender{}
	handler := NewReplyHandler(store, sender, func() time.Time { return now })
	event := accountabilityReplyEvent(
		t,
		action.ChatID,
		action.OwnerJID,
		"",
		"started",
		"START-AND-DONE",
	)
	if handled, err := handler.HandleAccountabilityReply(ctx, event); err != nil || !handled {
		t.Fatalf("started handled=%v err=%v", handled, err)
	}
	now = now.Add(20 * time.Minute)
	event.Message.GetExtendedTextMessage().Text = stringPointer("done")
	if handled, err := handler.HandleAccountabilityReply(ctx, event); err != nil || !handled {
		t.Fatalf("done handled=%v err=%v", handled, err)
	}
	if got := sender.messages[len(sender.messages)-1].
		GetExtendedTextMessage().GetText(); !strings.Contains(got, "Marked walk to office as done") {
		t.Fatalf("done confirmation = %q", got)
	}
}

func accountabilityReplyEvent(
	t *testing.T,
	chat, sender, senderAlt, text, quotedID string,
) *events.Message {
	t.Helper()
	chatJID, err := types.ParseJID(chat)
	if err != nil {
		t.Fatal(err)
	}
	senderJID, err := types.ParseJID(sender)
	if err != nil {
		t.Fatal(err)
	}
	var altJID types.JID
	if senderAlt != "" {
		altJID, err = types.ParseJID(senderAlt)
		if err != nil {
			t.Fatal(err)
		}
	}
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:      chatJID,
				Sender:    senderJID,
				SenderAlt: altJID,
				IsGroup:   true,
			},
			ID: "REPLY-ID",
		},
		Message: &waProto.Message{
			ExtendedTextMessage: &waProto.ExtendedTextMessage{
				Text: stringPointer(text),
				ContextInfo: &waProto.ContextInfo{
					StanzaID: stringPointer(quotedID),
				},
			},
		},
	}
}

func stringPointer(value string) *string {
	return &value
}
