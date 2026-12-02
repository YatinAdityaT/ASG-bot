package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"whatsappBot/profilechanges"
	"whatsappBot/utils"
)

const profileChangeUsage = `Profile approval commands:
/profile requests
/profile approve <id>
/profile reject <id> <reason>`

func (cm *CommandManager) handleProfileChange(
	database *sql.DB,
	ctx context.Context,
	client utils.MessageSender,
	commandCtx CommandContext,
	args []string,
) error {
	info := commandCtx.Info
	input := ""
	if len(args) > 0 {
		input = strings.TrimSpace(args[0])
	}
	store := profilechanges.NewStore(database)
	parts := strings.Fields(input)
	if len(parts) == 0 || strings.EqualFold(parts[0], "requests") {
		requests, err := store.ListPending(ctx)
		if err != nil {
			return err
		}
		text := "No profile changes are waiting for approval."
		if len(requests) > 0 {
			lines := []string{fmt.Sprintf(
				"Pending profile changes (%d):", len(requests),
			)}
			for _, request := range requests {
				lines = append(lines, fmt.Sprintf(
					"• #%d @%s → @%s — %s",
					request.ID,
					request.Current.Username,
					request.Requested.Username,
					request.Requested.CanonicalName,
				))
			}
			lines = append(lines, "", profileChangeUsage)
			text = strings.Join(lines, "\n")
		}
		return utils.ReplyToMessage(
			ctx, client, info.Chat, text, info.ID, info.Sender,
		)
	}
	if len(parts) < 2 {
		return utils.ReplyToMessage(
			ctx, client, info.Chat,
			profileChangeUsage, info.ID, info.Sender,
		)
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return utils.ReplyToMessage(
			ctx, client, info.Chat,
			profileChangeUsage, info.ID, info.Sender,
		)
	}
	reviewer := commandCtx.SenderIdentity.String()
	var response string
	switch strings.ToLower(parts[0]) {
	case "approve":
		request, err := store.Approve(ctx, id, reviewer)
		switch {
		case errors.Is(err, profilechanges.ErrNotFound):
			response = fmt.Sprintf("Profile change #%d does not exist.", id)
		case errors.Is(err, profilechanges.ErrNotPending):
			response = fmt.Sprintf("Profile change #%d was already reviewed.", id)
		case errors.Is(err, profilechanges.ErrConflict):
			response = "That change conflicts with another username, WhatsApp number, or Meet name."
		case err != nil:
			return err
		default:
			response = fmt.Sprintf(
				"✅ Approved profile change #%d. @%s is now %s.",
				id,
				request.Requested.Username,
				request.Requested.CanonicalName,
			)
		}
	case "reject":
		if len(parts) < 3 {
			response = "Include a rejection reason.\n" + profileChangeUsage
			break
		}
		reason := strings.TrimSpace(strings.Join(parts[2:], " "))
		request, err := store.Reject(ctx, id, reviewer, reason)
		switch {
		case errors.Is(err, profilechanges.ErrNotFound):
			response = fmt.Sprintf("Profile change #%d does not exist.", id)
		case errors.Is(err, profilechanges.ErrNotPending):
			response = fmt.Sprintf("Profile change #%d was already reviewed.", id)
		case err != nil:
			return err
		default:
			response = fmt.Sprintf(
				"❌ Rejected profile change #%d for @%s. Reason: %s",
				id,
				request.Current.Username,
				reason,
			)
		}
	default:
		response = profileChangeUsage
	}
	return utils.ReplyToMessage(
		ctx, client, info.Chat, response, info.ID, info.Sender,
	)
}
