package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"go.mau.fi/whatsmeow"
	waProto "go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"whatsappBot/accountability"
	"whatsappBot/utils"
)

type AccountabilityProvider struct {
	store *accountability.Store
}

type accountabilityTask struct {
	store  *accountability.Store
	action accountability.Action
}

func NewAccountabilityProvider(store *accountability.Store) TaskProvider {
	return &AccountabilityProvider{store: store}
}

func (p *AccountabilityProvider) GetDueTasks(
	ctx context.Context,
	now time.Time,
) ([]ScheduledTask, error) {
	actions, err := p.store.DueActions(ctx, now)
	if err != nil {
		return nil, err
	}
	tasks := make([]ScheduledTask, 0, len(actions))
	for _, action := range actions {
		tasks = append(tasks, &accountabilityTask{
			store:  p.store,
			action: action,
		})
	}
	return tasks, nil
}

func (t *accountabilityTask) Run(
	ctx context.Context,
	sender utils.MessageSender,
) error {
	chatID, err := types.ParseJID(t.action.ChatID)
	if err != nil {
		return fmt.Errorf("parse accountability chat: %w", err)
	}
	message, mentions := accountabilityPrompt(t.action)
	msg := &waProto.Message{ExtendedTextMessage: &waProto.ExtendedTextMessage{
		Text: proto.String(message),
		ContextInfo: &waProto.ContextInfo{
			MentionedJID: mentions,
		},
	}}
	messageID := accountabilityMessageID(t.action)
	sentAt := time.Now()
	if _, err := sender.SendMessage(
		ctx,
		chatID,
		msg,
		whatsmeow.SendRequestExtra{ID: messageID},
	); err != nil {
		return fmt.Errorf("send accountability prompt: %w", err)
	}
	if err := t.store.MarkDelivered(
		ctx, t.action, string(messageID), sentAt,
	); err != nil && !errors.Is(err, accountability.ErrNotActionable) {
		return fmt.Errorf("record accountability prompt: %w", err)
	}
	return nil
}

func (t *accountabilityTask) Time() time.Time {
	return t.action.DueAt
}

func (t *accountabilityTask) ID() string {
	return fmt.Sprintf(
		"accountability:%d:%s:%d",
		t.action.OccurrenceID,
		t.action.Phase,
		t.action.DueAt.UTC().UnixNano(),
	)
}

func accountabilityPrompt(action accountability.Action) (string, []string) {
	owner := jidMention(action.OwnerJID)
	start := formatRoutineTime(action.ScheduledStart)
	switch action.Phase {
	case accountability.PhasePreparation:
		return fmt.Sprintf(
			"🧰 @%s, %s starts at %s. Time to get ready.\n\n"+
				"Reply to this message with started, snooze 15m, or skip <reason>.",
			owner, action.RoutineName, start,
		), []string{action.OwnerJID}
	case accountability.PhaseStart:
		if details := routineDetails(action.RoutineName); details != "" {
			return fmt.Sprintf(
				"▶️ @%s, it is time for %s.\n\n%s\n\n"+
					"Reply to this message with started, snooze 12h, "+
					"or skip <reason>.",
				owner, action.RoutineName, details,
			), []string{action.OwnerJID}
		}
		return fmt.Sprintf(
			"▶️ @%s, it is time for %s.\n\n"+
				"Reply to this message with started, snooze 15m, or skip <reason>.",
			owner, action.RoutineName,
		), []string{action.OwnerJID}
	case accountability.PhaseFollowup:
		return fmt.Sprintf(
			"⏰ @%s, are you starting %s?\n\n"+
				"Reply to this message with started, snooze 15m, or skip <reason>.",
			owner, action.RoutineName,
		), []string{action.OwnerJID}
	case accountability.PhaseEscalation:
		if action.BuddyJID == "" {
			return fmt.Sprintf(
				"⚠️ @%s has not responded about %s.",
				owner, action.RoutineName,
			), []string{action.OwnerJID}
		}
		buddy := jidMention(action.BuddyJID)
		return fmt.Sprintf(
			"🤝 @%s, @%s has not responded about %s. "+
				"A gentle accountability nudge would help.",
			buddy, owner, action.RoutineName,
		), []string{action.BuddyJID, action.OwnerJID}
	case accountability.PhaseCompletion:
		return fmt.Sprintf(
			"✅ @%s, how did %s go?\n\n"+
				"Reply to this message with done or skip <reason>.",
			owner, action.RoutineName,
		), []string{action.OwnerJID}
	default:
		return fmt.Sprintf("@%s %s", owner, action.RoutineName),
			[]string{action.OwnerJID}
	}
}

func routineDetails(name string) string {
	if !strings.EqualFold(strings.TrimSpace(name), "Daily correctives") {
		return ""
	}
	return "1. Tall plank to child pose — 6 reps × 2 sets\n" +
		"2. Thread the needle — 8 reps × 2 sets\n" +
		"3. Sitting hip rotations — 8 reps × 2 sets\n" +
		"4. Heel push bridge — 30 sec × 2 reps\n" +
		"5. Bear plank hold — 30 sec × 2 reps\n" +
		"6. Wall sit hold — 30 sec × 2 reps\n" +
		"7. Heel raises — 8 reps × 2 sets"
}

func accountabilityMessageID(action accountability.Action) types.MessageID {
	sum := sha256.Sum256([]byte(
		"accountability:" +
			strconv.FormatInt(action.OccurrenceID, 10) + ":" +
			string(action.Phase) + ":" +
			strconv.FormatInt(action.DueAt.UTC().UnixNano(), 10),
	))
	return types.MessageID(strings.ToUpper(hex.EncodeToString(sum[:10])))
}

func jidMention(raw string) string {
	jid, err := types.ParseJID(raw)
	if err == nil {
		return jid.User
	}
	return strings.Split(raw, "@")[0]
}

func formatRoutineTime(value time.Time) string {
	ist := time.FixedZone("IST", 5*60*60+30*60)
	return value.In(ist).Format("3:04 PM")
}
