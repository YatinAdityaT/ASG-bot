package cmd

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"whatsappBot/utils"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

var (
	botCommandPrefix    = regexp.MustCompile(`(?i)^bot(?:\s*[,:\-]\s*|\s+)(.+)$`)
	botCommandOnly      = regexp.MustCompile(`(?i)^bot\s*[,:\-]?\s*$`)
	dndCommand          = regexp.MustCompile(`(?i)^dnd(?:\s+.+)?$`)
	safeBotAliasCommand = regexp.MustCompile(
		`(?i)^/(?:ping|help|status|incall|tonelist|rlist)$|^/(?:remind|dnd)\s+.+$`,
	)
)

func (cm *CommandManager) RouteMessage(db *sql.DB, ctx context.Context, evt *events.Message) error {
	_, err := cm.RouteMessageHandled(db, ctx, evt)
	return err
}

func (cm *CommandManager) RouteMessageHandled(
	db *sql.DB,
	ctx context.Context,
	evt *events.Message,
) (bool, error) {
	rawText := strings.TrimSpace(utils.ExtractText(evt))
	messageText, commandShaped := normalizeCommandText(rawText)

	if !commandShaped {
		return false, nil
	}

	isBotAlias := botCommandPrefix.MatchString(rawText)
	if isBotAlias && !safeBotAliasCommand.MatchString(messageText) {
		return false, nil
	}
	handled, err := cm.routeCommandText(db, ctx, evt, messageText)
	if handled || err != nil {
		return handled, err
	}
	if isBotAlias {
		return false, nil
	}
	return true, nil
}

func (cm *CommandManager) RouteGeneratedCommand(
	db *sql.DB,
	ctx context.Context,
	evt *events.Message,
	command string,
) (bool, error) {
	command = strings.TrimSpace(command)
	if !strings.HasPrefix(command, "/") {
		return false, nil
	}
	return cm.routeCommandText(db, ctx, evt, command)
}

func (cm *CommandManager) routeCommandText(
	db *sql.DB,
	ctx context.Context,
	evt *events.Message,
	messageText string,
) (bool, error) {
	info := evt.Info
	for _, cmd := range cm.commands {
		matches := cmd.Regex.FindStringSubmatch(messageText)
		if len(matches) > 0 {
			senderIdentity := canonicalSenderIdentity(info.MessageSource)
			if cmd.IsAdminCommand && !cm.isAdminSource(info.MessageSource) {
				return true, utils.ReplyToMessage(ctx, cm.client, info.Chat, "You do not have permission to use this command.", info.ID, info.Sender)
			}

			mentions, mentionErr := extractMentions(evt)
			commandCtx := CommandContext{
				Info:            info,
				SenderIdentity:  senderIdentity,
				Mentions:        mentions,
				MentionError:    mentionErr,
				QuotedMessageID: quotedMessageID(evt),
			}
			return true, cmd.Callback(db, ctx, cm.client, commandCtx, matches[1:])
		}
	}
	return false, nil
}

func normalizeCommandText(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "/") {
		return text, true
	}
	if dndCommand.MatchString(text) {
		return "/" + text, true
	}
	match := botCommandPrefix.FindStringSubmatch(text)
	if len(match) != 2 {
		if botCommandOnly.MatchString(text) {
			return "", true
		}
		return "", false
	}
	command := strings.TrimSpace(match[1])
	if command == "" {
		return "", true
	}
	if strings.HasPrefix(command, "/") {
		return command, true
	}
	return "/" + command, true
}

func quotedMessageID(evt *events.Message) string {
	if evt == nil || evt.Message == nil {
		return ""
	}
	extended := evt.Message.GetExtendedTextMessage()
	if extended == nil || extended.GetContextInfo() == nil {
		return ""
	}
	return strings.TrimSpace(extended.GetContextInfo().GetStanzaID())
}

func canonicalSenderIdentity(source types.MessageSource) types.JID {
	sender := source.Sender.ToNonAD()
	if (sender.Server == types.HiddenUserServer || sender.Server == types.HostedLIDServer) &&
		!source.SenderAlt.IsEmpty() {
		return source.SenderAlt.ToNonAD()
	}
	return sender
}

func extractMentions(evt *events.Message) ([]types.JID, error) {
	if evt == nil || evt.Message == nil || evt.Message.GetExtendedTextMessage() == nil {
		return nil, nil
	}
	contextInfo := evt.Message.GetExtendedTextMessage().GetContextInfo()
	if contextInfo == nil {
		return nil, nil
	}

	mentions := make([]types.JID, 0, len(contextInfo.GetMentionedJID()))
	var mentionErr error
	for _, rawJID := range contextInfo.GetMentionedJID() {
		jid, err := types.ParseJID(rawJID)
		if err == nil && jid.User != "" {
			mentions = append(mentions, jid.ToNonAD())
		} else {
			mentionErr = fmt.Errorf("invalid mentioned JID metadata")
		}
	}
	return mentions, mentionErr
}

func (cm *CommandManager) isAdmin(jid types.JID) bool {
	_, ok := cm.admins[jid.User]
	return ok
}

func (cm *CommandManager) IsAdminSource(source types.MessageSource) bool {
	return cm.isAdminSource(source)
}

func (cm *CommandManager) isAdminSource(source types.MessageSource) bool {
	candidates := []types.JID{
		canonicalSenderIdentity(source),
		source.Sender.ToNonAD(),
		source.SenderAlt.ToNonAD(),
	}
	for _, candidate := range candidates {
		if candidate.User != "" && cm.isAdmin(candidate) {
			return true
		}
	}
	return false
}
