package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"whatsappBot/accountability"
	"whatsappBot/identity"
	"whatsappBot/utils"
)

const dndUsage = "DND commands:\n" +
	"/dnd <name> <date or time>\n" +
	"/dnd <name> off\n" +
	"/dnd list\n" +
	"Examples: /dnd yatin 6pm · /dnd Aditi tomorrow · /dnd yatin off"

var (
	dndExplicitTime = regexp.MustCompile(
		`(?i)(\b(?:at\s+)?\d{1,2}(?::\d{2})?\s*(?:am|pm)\b|\bnoon\b|\bmidnight\b)`,
	)
	dndRelativeTime = regexp.MustCompile(
		`(?i)\b(?:in|after)\s+(?:an?|one|\d+)\s+(?:seconds?|minutes?|hours?|days?|weeks?)\b`,
	)
)

var dndLocation = time.FixedZone("IST", 5*60*60+30*60)

func (cm *CommandManager) handleDND(
	db *sql.DB,
	ctx context.Context,
	client utils.MessageSender,
	commandCtx CommandContext,
	args []string,
) error {
	reply := func(text string) error {
		return utils.ReplyToMessage(
			ctx,
			client,
			commandCtx.Info.Chat,
			text,
			commandCtx.Info.ID,
			commandCtx.Info.Sender,
		)
	}
	if db == nil || cm.dndGroup == "" ||
		commandCtx.Info.Chat.ToNonAD().String() != cm.dndGroup {
		return reply("DND can only be managed in the accountability group.")
	}

	argument := ""
	if len(args) > 0 {
		argument = strings.TrimSpace(args[0])
	}
	store := accountability.NewDNDStore(db)
	if strings.EqualFold(argument, "list") {
		entries, err := store.ListActive(ctx, cm.dndGroup, cm.now())
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return reply("No one currently has accountability DND enabled.")
		}
		lines := []string{"Accountability DND:"}
		for _, entry := range entries {
			lines = append(
				lines,
				fmt.Sprintf(
					"• %s — until %s IST",
					entry.Person.CanonicalName,
					entry.Until.In(dndLocation).Format("3:04 PM, 2 Jan 2006"),
				),
			)
		}
		return reply(strings.Join(lines, "\n"))
	}
	if argument == "" {
		return reply(dndUsage)
	}

	person, remaining, err := resolveDNDPerson(
		ctx,
		identity.NewStore(db),
		argument,
	)
	if errors.Is(err, identity.ErrNotFound) {
		return reply("I couldn't match that name to an identity mapping.\n" + dndUsage)
	}
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(remaining)) {
	case "off", "clear", "remove":
		cleared, clearErr := store.Clear(ctx, cm.dndGroup, person.ID)
		if clearErr != nil {
			return clearErr
		}
		if !cleared {
			return reply(person.CanonicalName + " did not have DND enabled.")
		}
		return reply("DND disabled for " + person.CanonicalName + ".")
	}

	until, err := parseDNDExpiry(remaining, cm.now())
	if err != nil {
		return reply("I couldn't understand when DND should end.\n" + dndUsage)
	}
	if err := store.Set(
		ctx,
		cm.dndGroup,
		person.ID,
		until,
		commandCtx.SenderIdentity.String(),
	); err != nil {
		return err
	}
	return reply(fmt.Sprintf(
		"DND enabled for %s until %s IST. Accountability pings will skip them.",
		person.CanonicalName,
		until.In(dndLocation).Format("3:04 PM, 2 Jan 2006"),
	))
}

func resolveDNDPerson(
	ctx context.Context,
	store *identity.Store,
	input string,
) (identity.Person, string, error) {
	people, err := store.List(ctx)
	if err != nil {
		return identity.Person{}, "", err
	}
	input = strings.TrimSpace(input)
	var (
		match       identity.Person
		matchedText string
	)
	for _, person := range people {
		names := append(
			[]string{"@" + person.Username, person.Username, person.CanonicalName},
			person.MeetAliases...,
		)
		for _, name := range names {
			name = strings.TrimSpace(name)
			if len(name) <= len(matchedText) ||
				len(input) < len(name) ||
				!strings.EqualFold(input[:len(name)], name) {
				continue
			}
			if len(input) > len(name) && input[len(name)] != ' ' {
				continue
			}
			match = person
			matchedText = name
		}
	}
	if matchedText == "" {
		return identity.Person{}, "", identity.ErrNotFound
	}
	remaining := strings.TrimSpace(input[len(matchedText):])
	if len(remaining) >= len("until ") &&
		strings.EqualFold(remaining[:len("until ")], "until ") {
		remaining = strings.TrimSpace(remaining[len("until "):])
	}
	if remaining == "" {
		return identity.Person{}, "", fmt.Errorf("DND end time is missing")
	}
	return match, remaining, nil
}

func parseDNDExpiry(input string, now time.Time) (time.Time, error) {
	input = strings.TrimSpace(input)
	if strings.HasPrefix(strings.ToLower(input), "for ") {
		input = "in " + strings.TrimSpace(input[4:])
	}
	localNow := now.In(dndLocation)
	if strings.EqualFold(input, "today") {
		return endOfDNDDate(localNow), nil
	}
	until, err := utils.ParseFutureTime(input, localNow)
	if err != nil {
		return time.Time{}, err
	}
	if !dndExplicitTime.MatchString(input) &&
		!dndRelativeTime.MatchString(input) {
		until = endOfDNDDate(until.In(dndLocation))
	}
	if !until.After(localNow) {
		return time.Time{}, fmt.Errorf("DND end must be in the future")
	}
	return until, nil
}

func endOfDNDDate(value time.Time) time.Time {
	return time.Date(
		value.Year(),
		value.Month(),
		value.Day()+1,
		0,
		0,
		0,
		0,
		dndLocation,
	).Add(-time.Nanosecond)
}
