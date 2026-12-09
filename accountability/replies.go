package accountability

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"whatsappBot/utils"
)

var snoozeReplyPattern = regexp.MustCompile(
	`(?i)^snooze\s+(\d+)(?:\s*(m|min|mins|minute|minutes|h|hr|hrs|hour|hours))?$`,
)

type ReplyHandler struct {
	store  *Store
	sender utils.MessageSender
	now    func() time.Time
}

func NewReplyHandler(
	store *Store,
	sender utils.MessageSender,
	now func() time.Time,
) *ReplyHandler {
	if now == nil {
		now = time.Now
	}
	return &ReplyHandler{store: store, sender: sender, now: now}
}

func (h *ReplyHandler) HandleAccountabilityReply(
	ctx context.Context,
	evt *events.Message,
) (bool, error) {
	text := strings.TrimSpace(utils.ExtractText(evt))
	action, recognized := parseReplyAction(text, h.now())
	if !recognized || evt == nil || evt.Message == nil {
		return false, nil
	}
	quotedID := quotedMessageID(evt)
	if quotedID == "" {
		return false, nil
	}
	delivery, err := h.store.FindDelivery(
		ctx, evt.Info.Chat.String(), quotedID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if !senderMatches(evt.Info.MessageSource, delivery.OwnerJID) {
		return true, utils.ReplyToMessage(
			ctx, h.sender, evt.Info.Chat,
			fmt.Sprintf(
				"Only %s can update this routine.",
				delivery.OwnerName,
			),
			evt.Info.ID, evt.Info.Sender,
		)
	}
	if action.Kind == "skip" && strings.TrimSpace(action.Reason) == "" {
		return true, utils.ReplyToMessage(
			ctx, h.sender, evt.Info.Chat,
			"Please include a reason, for example: skip feeling unwell",
			evt.Info.ID, evt.Info.Sender,
		)
	}

	result, err := h.store.ApplyReply(ctx, delivery, action)
	if errors.Is(err, ErrAlreadyActed) || errors.Is(err, ErrNotActionable) {
		return true, utils.ReplyToMessage(
			ctx, h.sender, evt.Info.Chat,
			"That routine prompt has already been handled.",
			evt.Info.ID, evt.Info.Sender,
		)
	}
	if err != nil {
		return true, err
	}
	return true, utils.ReplyToMessage(
		ctx, h.sender, evt.Info.Chat,
		replyConfirmation(result),
		evt.Info.ID, evt.Info.Sender,
	)
}

func parseReplyAction(text string, now time.Time) (ReplyAction, bool) {
	clean := strings.TrimSpace(text)
	switch strings.ToLower(clean) {
	case "started":
		return ReplyAction{Kind: "started", ActedAt: now}, true
	case "done":
		return ReplyAction{Kind: "done", ActedAt: now}, true
	case "skip":
		return ReplyAction{Kind: "skip", ActedAt: now}, true
	}
	lower := strings.ToLower(clean)
	if strings.HasPrefix(lower, "skip ") {
		return ReplyAction{
			Kind:    "skip",
			Reason:  strings.TrimSpace(clean[len("skip "):]),
			ActedAt: now,
		}, true
	}
	match := snoozeReplyPattern.FindStringSubmatch(clean)
	if len(match) == 3 {
		value, err := strconv.Atoi(match[1])
		if err != nil || value <= 0 {
			return ReplyAction{}, false
		}
		unit := strings.ToLower(match[2])
		duration := time.Duration(value) * time.Minute
		if strings.HasPrefix(unit, "h") {
			duration = time.Duration(value) * time.Hour
		}
		if duration > 24*time.Hour {
			return ReplyAction{}, false
		}
		return ReplyAction{
			Kind:        "snooze",
			SnoozeUntil: now.Add(duration),
			ActedAt:     now,
		}, true
	}
	return ReplyAction{}, false
}

func replyConfirmation(result ReplyResult) string {
	switch result.Kind {
	case "started":
		return fmt.Sprintf(
			"✅ Started %s. I’ll check in at %s.",
			result.RoutineName, formatReplyTime(result.NextCheckAt),
		)
	case "done":
		return fmt.Sprintf("✅ Marked %s as done.", result.RoutineName)
	case "snooze":
		return fmt.Sprintf(
			"⏰ Snoozed %s until %s.",
			result.RoutineName, formatReplyTime(result.SnoozeUntil),
		)
	case "skip":
		return fmt.Sprintf(
			"⏭️ Skipped %s. Reason recorded: %s",
			result.RoutineName, result.SkipReason,
		)
	default:
		return "✅ Updated."
	}
}

func formatReplyTime(value time.Time) string {
	ist := time.FixedZone("IST", 5*60*60+30*60)
	return value.In(ist).Format("3:04 PM")
}

func quotedMessageID(evt *events.Message) string {
	extended := evt.Message.GetExtendedTextMessage()
	if extended == nil || extended.GetContextInfo() == nil {
		return ""
	}
	return strings.TrimSpace(extended.GetContextInfo().GetStanzaID())
}

func senderMatches(source types.MessageSource, rawTarget string) bool {
	target, err := types.ParseJID(rawTarget)
	if err != nil {
		return false
	}
	target = target.ToNonAD()
	for _, candidate := range []types.JID{
		source.Sender.ToNonAD(),
		source.SenderAlt.ToNonAD(),
	} {
		if candidate.User != "" && candidate == target {
			return true
		}
	}
	return false
}
