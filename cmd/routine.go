package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"whatsappBot/accountability"
	"whatsappBot/utils"
)

const routineUsage = "Routine commands:\n" +
	"/routine list\n" +
	"/routine move <name> today|tomorrow <time>\n" +
	"/routine set <name> <days> <time>\n" +
	"/routine pause <name> until <date or time>\n" +
	"/routine skip <name> today|tomorrow"

var routineClockPattern = regexp.MustCompile(
	`(?i)(\d{1,2}(?::\d{2})?\s*(?:am|pm))$`,
)

func (cm *CommandManager) handleRoutine(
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
	if db == nil {
		return reply("Routine storage is unavailable.")
	}
	argument := ""
	if len(args) > 0 {
		argument = strings.TrimSpace(args[0])
	}
	store := accountability.NewStore(db)
	routines, err := store.ListRoutines(ctx, commandCtx.Info.Chat.String())
	if err != nil {
		return err
	}
	if strings.EqualFold(argument, "list") {
		return reply(formatRoutineList(routines, cm.now()))
	}
	fields := strings.Fields(argument)
	if len(fields) < 2 {
		return reply(routineUsage)
	}
	operation := strings.ToLower(fields[0])
	remainder := strings.TrimSpace(argument[len(fields[0]):])
	name, tail, found := matchRoutineName(routines, remainder)
	if !found {
		return reply("I couldn't match that routine name.\n" + routineUsage)
	}

	switch operation {
	case "move":
		start, parseErr := parseRoutineDateTime(tail, cm.now())
		if parseErr != nil {
			return reply("I couldn't understand the new date and time.\n" + routineUsage)
		}
		if err := store.MoveOccurrence(
			ctx,
			commandCtx.Info.Chat.String(),
			name,
			start.In(routineLocation),
			start,
		); err != nil {
			return err
		}
		return reply(fmt.Sprintf(
			"Moved %s to %s IST.",
			name,
			start.In(routineLocation).Format("Mon, 2 Jan at 3:04 PM"),
		))
	case "set":
		match := routineClockPattern.FindStringSubmatchIndex(tail)
		if match == nil {
			return reply("I couldn't understand the weekly schedule.\n" + routineUsage)
		}
		daysText := strings.TrimSpace(tail[:match[0]])
		timeText := strings.TrimSpace(tail[match[0]:match[1]])
		weekdays, parseErr := parseRoutineWeekdays(daysText)
		if parseErr != nil {
			return reply("I couldn't understand the weekdays.\n" + routineUsage)
		}
		clock, parseErr := utils.ParseFutureTime(timeText, cm.now().In(routineLocation))
		if parseErr != nil {
			return reply("I couldn't understand the time.\n" + routineUsage)
		}
		minutes := clock.In(routineLocation).Hour()*60 +
			clock.In(routineLocation).Minute()
		if err := store.SetRoutineSchedule(
			ctx,
			commandCtx.Info.Chat.String(),
			name,
			weekdays,
			minutes,
		); err != nil {
			return err
		}
		return reply(fmt.Sprintf(
			"Updated %s to %s at %s IST.",
			name,
			formatWeekdays(weekdays),
			clock.In(routineLocation).Format("3:04 PM"),
		))
	case "pause":
		tail = strings.TrimSpace(tail)
		if len(tail) >= len("until ") &&
			strings.EqualFold(tail[:len("until ")], "until ") {
			tail = strings.TrimSpace(tail[len("until "):])
		}
		until, parseErr := parseDNDExpiry(tail, cm.now())
		if parseErr != nil {
			return reply("I couldn't understand when the pause should end.\n" + routineUsage)
		}
		changed, pauseErr := store.PauseRoutine(
			ctx,
			commandCtx.Info.Chat.String(),
			name,
			until,
		)
		if pauseErr != nil {
			return pauseErr
		}
		if changed == 0 {
			return reply("No active schedule was found for " + name + ".")
		}
		return reply(fmt.Sprintf(
			"Paused %s until %s IST.",
			name,
			until.In(routineLocation).Format("3:04 PM, 2 Jan 2006"),
		))
	case "skip":
		date, parseErr := parseRoutineDate(tail, cm.now())
		if parseErr != nil {
			return reply("Use today or tomorrow for a one-off skip.\n" + routineUsage)
		}
		if err := store.SkipOccurrence(
			ctx,
			commandCtx.Info.Chat.String(),
			name,
			date,
		); err != nil {
			return err
		}
		return reply(fmt.Sprintf(
			"Skipped %s for %s.",
			name,
			date.In(routineLocation).Format("Mon, 2 Jan"),
		))
	default:
		return reply(routineUsage)
	}
}

func formatRoutineList(
	routines []accountability.RoutineSchedule,
	now time.Time,
) string {
	active := make(map[string][]accountability.RoutineSchedule)
	for _, routine := range routines {
		if routine.Active {
			active[routine.Name] = append(active[routine.Name], routine)
		}
	}
	if len(active) == 0 {
		return "No active routines are configured in this group."
	}
	names := make([]string, 0, len(active))
	for name := range active {
		names = append(names, name)
	}
	sort.Strings(names)
	lines := []string{"Active routines:"}
	for _, name := range names {
		items := active[name]
		days := make([]time.Weekday, 0, len(items))
		for _, item := range items {
			days = append(days, item.Weekday)
		}
		line := fmt.Sprintf(
			"• %s — %s at %s",
			name,
			formatWeekdays(days),
			formatMinutes(items[0].LocalStartMinutes),
		)
		if items[0].PausedUntil != nil && items[0].PausedUntil.After(now) {
			line += " · paused until " +
				items[0].PausedUntil.In(routineLocation).Format("2 Jan")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func matchRoutineName(
	routines []accountability.RoutineSchedule,
	input string,
) (string, string, bool) {
	names := make(map[string]string)
	for _, routine := range routines {
		names[strings.ToLower(routine.Name)] = routine.Name
	}
	var matched string
	for _, name := range names {
		if len(name) <= len(matched) ||
			len(input) < len(name) ||
			!strings.EqualFold(input[:len(name)], name) {
			continue
		}
		if len(input) > len(name) && input[len(name)] != ' ' {
			continue
		}
		matched = name
	}
	if matched == "" {
		return "", "", false
	}
	return matched, strings.TrimSpace(input[len(matched):]), true
}

func parseRoutineWeekdays(input string) ([]time.Weekday, error) {
	replacer := strings.NewReplacer(",", " ", "/", " ", "-", " ")
	fields := strings.Fields(replacer.Replace(strings.ToLower(input)))
	days := make(map[time.Weekday]struct{})
	for _, field := range fields {
		var day time.Weekday
		switch strings.TrimSuffix(field, "s") {
		case "sun", "sunday":
			day = time.Sunday
		case "mon", "monday":
			day = time.Monday
		case "tue", "tues", "tuesday":
			day = time.Tuesday
		case "wed", "wednesday":
			day = time.Wednesday
		case "thu", "thur", "thurs", "thursday":
			day = time.Thursday
		case "fri", "friday":
			day = time.Friday
		case "sat", "saturday":
			day = time.Saturday
		default:
			return nil, errors.New("invalid weekday")
		}
		days[day] = struct{}{}
	}
	if len(days) == 0 {
		return nil, errors.New("weekdays are missing")
	}
	result := make([]time.Weekday, 0, len(days))
	for day := time.Sunday; day <= time.Saturday; day++ {
		if _, ok := days[day]; ok {
			result = append(result, day)
		}
	}
	return result, nil
}

func parseRoutineDateTime(input string, now time.Time) (time.Time, error) {
	value, err := utils.ParseFutureTime(input, now.In(routineLocation))
	if err != nil {
		return time.Time{}, err
	}
	return value, nil
}

func parseRoutineDate(input string, now time.Time) (time.Time, error) {
	local := now.In(routineLocation)
	switch strings.ToLower(strings.TrimSpace(input)) {
	case "today":
		return time.Date(
			local.Year(), local.Month(), local.Day(),
			0, 0, 0, 0, routineLocation,
		), nil
	case "tomorrow":
		return time.Date(
			local.Year(), local.Month(), local.Day()+1,
			0, 0, 0, 0, routineLocation,
		), nil
	default:
		return time.Time{}, errors.New("unsupported date")
	}
}

func formatWeekdays(days []time.Weekday) string {
	seen := make(map[time.Weekday]struct{})
	for _, day := range days {
		seen[day] = struct{}{}
	}
	parts := make([]string, 0, len(seen))
	for day := time.Monday; day <= time.Saturday; day++ {
		if _, ok := seen[day]; ok {
			parts = append(parts, day.String()[:3])
		}
	}
	if _, ok := seen[time.Sunday]; ok {
		parts = append(parts, "Sun")
	}
	return strings.Join(parts, "/")
}

func formatMinutes(minutes int) string {
	value := time.Date(
		2000, 1, 1,
		minutes/60, minutes%60, 0, 0,
		routineLocation,
	)
	return value.Format("3:04 PM")
}

var routineLocation = time.FixedZone("IST", 5*60*60+30*60)
