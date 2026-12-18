// Package automation runs Grom's opt-in background maintenance: scheduled
// repository retention followed by Distribution garbage collection inside a
// daily maintenance window. It is a plain ticker loop inside the Grom process;
// database claims make every job run at most once per window, across
// restarts and processes that share the database.
package automation

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Window is a daily period in which background maintenance may start. Work
// that is still running when the window closes is allowed to finish.
type Window struct {
	Hour     int
	Minute   int
	Duration time.Duration
	Location *time.Location
}

// ParseWindow validates the deployment configuration of the window.
func ParseWindow(start string, duration time.Duration, timezone string) (Window, error) {
	hour, minute, err := parseClock(start)
	if err != nil {
		return Window{}, err
	}
	if duration < time.Minute || duration > 23*time.Hour {
		return Window{}, fmt.Errorf("maintenance window duration must be between 1m and 23h")
	}
	location, err := time.LoadLocation(strings.TrimSpace(timezone))
	if err != nil {
		return Window{}, fmt.Errorf("maintenance window time zone %q is not valid", timezone)
	}
	return Window{Hour: hour, Minute: minute, Duration: duration, Location: location}, nil
}

func parseClock(value string) (int, int, error) {
	value = strings.TrimSpace(value)
	parts := strings.Split(value, ":")
	if len(parts) != 2 || len(parts[0]) != 2 || len(parts[1]) != 2 {
		return 0, 0, fmt.Errorf("maintenance window start %q must use HH:MM", value)
	}
	hour, hourErr := strconv.Atoi(parts[0])
	minute, minuteErr := strconv.Atoi(parts[1])
	if hourErr != nil || minuteErr != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("maintenance window start %q must use HH:MM", value)
	}
	return hour, minute, nil
}

// Start returns the configured clock time as HH:MM.
func (w Window) Start() string {
	return fmt.Sprintf("%02d:%02d", w.Hour, w.Minute)
}

func (w Window) startOn(day time.Time) time.Time {
	local := day.In(w.Location)
	return time.Date(local.Year(), local.Month(), local.Day(), w.Hour, w.Minute, 0, 0, w.Location).UTC()
}

// Active returns the start of the window that contains now, if any. A window
// may cross midnight, so the previous day's window is also considered.
func (w Window) Active(now time.Time) (time.Time, bool) {
	for _, offset := range []int{0, -1} {
		start := w.startOn(now.In(w.Location).AddDate(0, 0, offset))
		if !now.Before(start) && now.Before(start.Add(w.Duration)) {
			return start, true
		}
	}
	return time.Time{}, false
}

// NextStart returns the first window start strictly after now.
func (w Window) NextStart(now time.Time) time.Time {
	for offset := 0; ; offset++ {
		start := w.startOn(now.In(w.Location).AddDate(0, 0, offset))
		if start.After(now) {
			return start
		}
	}
}
