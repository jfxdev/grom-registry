package automation

import (
	"testing"
	"time"
)

func TestWindowActiveAndNextStartAcrossMidnightAndTimeZones(t *testing.T) {
	window, err := ParseWindow("23:30", 2*time.Hour, "America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	// 23:30 in São Paulo (UTC-3) is 02:30 UTC the next day.
	start := time.Date(2026, 12, 19, 2, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		now    time.Time
		inside bool
	}{
		{start.Add(-time.Minute), false},
		{start, true},
		{start.Add(90 * time.Minute), true}, // 01:00 local, after midnight
		{start.Add(2 * time.Hour), false},
	} {
		got, inside := window.Active(tc.now)
		if inside != tc.inside || (inside && !got.Equal(start)) {
			t.Fatalf("Active(%s) = %s, %v; want %s, %v", tc.now, got, inside, start, tc.inside)
		}
	}
	if next := window.NextStart(start); !next.Equal(start.Add(24 * time.Hour)) {
		t.Fatalf("NextStart(start) = %s", next)
	}
	if next := window.NextStart(start.Add(-time.Hour)); !next.Equal(start) {
		t.Fatalf("NextStart(before) = %s", next)
	}
	if window.Start() != "23:30" {
		t.Fatalf("Start() = %q", window.Start())
	}
}

func TestParseWindowRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct {
		start    string
		duration time.Duration
		timezone string
	}{
		{"3:00", time.Hour, "UTC"},
		{"24:00", time.Hour, "UTC"},
		{"03:60", time.Hour, "UTC"},
		{"03:00", 30 * time.Second, "UTC"},
		{"03:00", 24 * time.Hour, "UTC"},
		{"03:00", time.Hour, "Mars/Olympus"},
	} {
		if _, err := ParseWindow(tc.start, tc.duration, tc.timezone); err == nil {
			t.Fatalf("ParseWindow(%q, %s, %q) was accepted", tc.start, tc.duration, tc.timezone)
		}
	}
}

func TestFormatBytesUsesSizeUnits(t *testing.T) {
	for value, want := range map[int64]string{0: "0 B", 999: "999 B", 980_300_000: "980.3 MB", 2_000_000_000: "2.0 GB"} {
		if got := FormatBytes(value); got != want {
			t.Fatalf("FormatBytes(%d) = %q, want %q", value, got, want)
		}
	}
}
