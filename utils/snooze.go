package utils

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var snoozeDurationPattern = regexp.MustCompile(
	`(?i)^(\d+)(?:\s*(m|min|mins|minute|minutes|h|hr|hrs|hour|hours))?$`,
)

// ParseSnoozeTime accepts both compact durations and the same natural-language
// future times used by reminders.
func ParseSnoozeTime(input string, now time.Time) (time.Time, error) {
	text := strings.TrimSpace(input)
	if text == "" {
		return time.Time{}, fmt.Errorf("snooze time is missing")
	}

	if match := snoozeDurationPattern.FindStringSubmatch(text); len(match) == 3 {
		value, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil || value <= 0 {
			return time.Time{}, fmt.Errorf("invalid snooze duration")
		}
		unit := time.Minute
		if strings.HasPrefix(strings.ToLower(match[2]), "h") {
			unit = time.Hour
		}
		if value > math.MaxInt64/int64(unit) {
			return time.Time{}, fmt.Errorf("snooze duration is too large")
		}
		return now.Add(time.Duration(value) * unit), nil
	}

	next, err := ParseFutureTime(text, now)
	if err == nil {
		return next, nil
	}
	next, relativeErr := ParseFutureTime("in "+text, now)
	if relativeErr == nil {
		return next, nil
	}
	return time.Time{}, err
}
