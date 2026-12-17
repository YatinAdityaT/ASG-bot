package utils

import (
	"testing"
	"time"
)

func TestParseSnoozeTimeSupportsDurationsAndNaturalTimes(t *testing.T) {
	ist := time.FixedZone("IST", int((5*time.Hour+30*time.Minute)/time.Second))
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, ist)
	tests := []struct {
		input string
		want  time.Time
	}{
		{input: "15m", want: now.Add(15 * time.Minute)},
		{input: "10", want: now.Add(10 * time.Minute)},
		{input: "in 2 hours", want: now.Add(2 * time.Hour)},
		{input: "3pm", want: time.Date(2026, 12, 17, 15, 0, 0, 0, ist)},
		{input: "tomorrow at 3pm", want: time.Date(2026, 12, 18, 15, 0, 0, 0, ist)},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			got, err := ParseSnoozeTime(test.input, now)
			if err != nil || !got.Equal(test.want) {
				t.Fatalf("ParseSnoozeTime(%q) = %v, %v; want %v", test.input, got, err, test.want)
			}
		})
	}
}

func TestParseSnoozeTimeRejectsInvalidInput(t *testing.T) {
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	for _, input := range []string{"", "0m", "later maybe"} {
		if _, err := ParseSnoozeTime(input, now); err == nil {
			t.Fatalf("ParseSnoozeTime(%q) error = nil", input)
		}
	}
}
