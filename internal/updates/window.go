package updates

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/different-ai/differently/internal/chart"
)

// Days are the names a window's days are written with, Sunday first as
// cron and time.Weekday count them.
var Days = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// The window when none is written: every day, 02:00 for three hours, UTC.
const (
	DefaultStart = "02:00"
	DefaultHours = 3
)

// Window is a stack's update window with its defaults filled in.
type Window struct {
	Days     []time.Weekday
	Hour     int
	Minute   int
	Hours    int
	Location *time.Location
}

// ParseWindow reads a setup file's window. A nil window is the default one.
func ParseWindow(w *chart.UpdateWindow) (Window, error) {
	out := Window{Hours: DefaultHours, Location: time.UTC}
	start := DefaultStart
	if w != nil {
		if w.Start != "" {
			start = w.Start
		}
		if w.Hours != 0 {
			if w.Hours < 1 || w.Hours > 24 {
				return out, fmt.Errorf("window.hours: from 1 to 24, not %d", w.Hours)
			}
			out.Hours = w.Hours
		}
		if w.TimeZone != "" {
			loc, err := time.LoadLocation(w.TimeZone)
			if err != nil {
				return out, fmt.Errorf("window.timeZone: %q is not a time zone name such as Europe/Paris", w.TimeZone)
			}
			out.Location = loc
		}
		for _, d := range w.Days {
			i := slices.Index(Days, strings.ToLower(strings.TrimSpace(d)))
			if i < 0 {
				return out, fmt.Errorf("window.days: %q is not one of %s", d, strings.Join(Days, ", "))
			}
			if !slices.Contains(out.Days, time.Weekday(i)) {
				out.Days = append(out.Days, time.Weekday(i))
			}
		}
	}
	if len(out.Days) == 0 {
		for i := range Days {
			out.Days = append(out.Days, time.Weekday(i))
		}
	}
	slices.Sort(out.Days)
	h, m, ok := strings.Cut(start, ":")
	hour, err1 := strconv.Atoi(h)
	minute, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 || len(m) != 2 {
		return out, fmt.Errorf("window.start: write the hour as HH:MM, not %q", start)
	}
	out.Hour, out.Minute = hour, minute
	return out, nil
}

// Open says whether an update may start at now, and when this window
// closes.
func (w Window) Open(now time.Time) (bool, time.Time) {
	t := now.In(w.Location)
	// A window that starts late in the evening runs past midnight, so the
	// one that started yesterday may still be open.
	for _, back := range []int{0, -1} {
		day := t.AddDate(0, 0, back)
		if !slices.Contains(w.Days, day.Weekday()) {
			continue
		}
		start := time.Date(day.Year(), day.Month(), day.Day(), w.Hour, w.Minute, 0, 0, w.Location)
		end := start.Add(time.Duration(w.Hours) * time.Hour)
		if !t.Before(start) && t.Before(end) {
			return true, end
		}
	}
	return false, time.Time{}
}

// Next is when the window next opens after now.
func (w Window) Next(now time.Time) time.Time {
	t := now.In(w.Location)
	for back := 0; back <= 7; back++ {
		day := t.AddDate(0, 0, back)
		start := time.Date(day.Year(), day.Month(), day.Day(), w.Hour, w.Minute, 0, 0, w.Location)
		if slices.Contains(w.Days, day.Weekday()) && start.After(t) {
			return start
		}
	}
	return time.Time{}
}

// Cron is the window's start as a CronJob schedule, with its time zone.
func (w Window) Cron() (schedule, timeZone string) {
	days := "*"
	if len(w.Days) < 7 {
		var ds []string
		for _, d := range w.Days {
			ds = append(ds, strconv.Itoa(int(d)))
		}
		days = strings.Join(ds, ",")
	}
	return fmt.Sprintf("%d %d * * %s", w.Minute, w.Hour, days), w.Location.String()
}

// String says the window in words: "Sat and Sun, 02:00 for 3 hours, Europe/Paris".
func (w Window) String() string {
	days := "every day"
	if len(w.Days) < 7 {
		var ds []string
		for _, d := range w.Days {
			ds = append(ds, strings.ToUpper(Days[d][:1])+Days[d][1:])
		}
		if len(ds) > 1 {
			days = strings.Join(ds[:len(ds)-1], ", ") + " and " + ds[len(ds)-1]
		} else {
			days = ds[0]
		}
	}
	hours := "hours"
	if w.Hours == 1 {
		hours = "hour"
	}
	return fmt.Sprintf("%s, %02d:%02d for %d %s, %s", days, w.Hour, w.Minute, w.Hours, hours, w.Location)
}
