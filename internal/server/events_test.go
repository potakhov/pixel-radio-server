package server

import (
	"testing"
	"time"
)

// A phone back online sends what it played offline with the time it happened; times from the future or older
// than a week fall back to now.
func TestEventTime(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	cases := map[string]string{
		"":                          "",
		"garbage":                   "",
		"2026-11-07T11:00:00Z":      "2026-11-07T11:00:00Z",
		"2026-11-07T07:00:00-04:00": "2026-11-07T11:00:00Z",
		"2026-11-07T12:05:00Z":      "",
		"2026-10-01T12:00:00Z":      "",
	}
	for in, want := range cases {
		if got := eventTime(in, now); got != want {
			t.Errorf("eventTime(%q) = %q, want %q", in, got, want)
		}
	}
}
