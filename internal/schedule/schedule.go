// Package schedule decides which of a downloader's time windows is in
// force at a given moment. Times are wall-clock, in the location of the
// time passed in (the process's TZ), so a window keeps its hours across a
// daylight-saving change.
package schedule

import (
	"fmt"
	"strings"
	"time"
)

// Days is a set of weekdays, bit n being time.Weekday(n): Sunday is bit 0.
type Days uint8

const (
	EveryDay Days = 1<<7 - 1
	Weekends Days = 1<<time.Sunday | 1<<time.Saturday
	Weekdays Days = EveryDay &^ Weekends
)

// Has reports whether the set includes day.
func (d Days) Has(day time.Weekday) bool { return d&(1<<day) != 0 }

// Week is the days in the order the page shows them.
var Week = [7]time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday}

// String names the set the way the page does: "Weekdays", "Mon–Thu",
// "Mon, Wed, Fri".
func (d Days) String() string {
	switch d & EveryDay {
	case EveryDay:
		return "Every day"
	case Weekdays:
		return "Weekdays"
	case Weekends:
		return "Weekends"
	case 0:
		return "No days"
	}
	var parts []string
	for i := 0; i < len(Week); i++ {
		if !d.Has(Week[i]) {
			continue
		}
		last := i
		for last+1 < len(Week) && d.Has(Week[last+1]) {
			last++
		}
		first, end := Week[i].String()[:3], Week[last].String()[:3]
		switch last - i {
		case 0:
			parts = append(parts, first)
		case 1:
			parts = append(parts, first, end)
		default:
			parts = append(parts, first+"–"+end)
		}
		i = last
	}
	return strings.Join(parts, ", ")
}

const (
	minutesPerDay  = 24 * 60
	minutesPerWeek = 7 * minutesPerDay
)

// Window is a span of time on some days with its own rates, which
// replace the downloader's Default rates while it lasts.
type Window struct {
	Name string
	Days Days
	// Start and End are minutes after midnight. An End before Start is the
	// next day's; the window belongs to the day it starts on.
	Start, End int
	// DownloadKBps and UploadKBps are the window's rates; 0 is unlimited.
	DownloadKBps, UploadKBps int64
	// Throttle is whether playback still throttles during the window.
	Throttle bool
}

// Overnight reports a window that runs past midnight.
func (w Window) Overnight() bool { return w.End < w.Start }

// end is End counted from the midnight the window starts after.
func (w Window) end() int {
	if w.Overnight() {
		return w.End + minutesPerDay
	}
	return w.End
}

// Clock is a time of day as the page shows it: "7:00 AM".
func Clock(minutes int) string {
	minutes %= minutesPerDay
	half := "AM"
	if minutes >= 12*60 {
		half = "PM"
	}
	return fmt.Sprintf("%d:%02d %s", (minutes/60+11)%12+1, minutes%60, half)
}

// Hours is the window's times: "12:00 AM–7:00 AM", or "11:00 PM until
// 7:00 AM the next day".
func (w Window) Hours() string {
	if w.Overnight() {
		return Clock(w.Start) + " until " + Clock(w.End) + " the next day"
	}
	return Clock(w.Start) + "–" + Clock(w.End)
}

// at is the moment the clock reads minutes after day's midnight; past 24
// hours, on the days after. A time a daylight-saving change skips is the
// moment it skips to, and one it repeats is the first of the two.
func at(day time.Time, minutes int) time.Time {
	for ; ; minutes++ {
		t := time.Date(day.Year(), day.Month(), day.Day(), 0, minutes, 0, 0, day.Location())
		if t.Hour()*60+t.Minute() != minutes%minutesPerDay {
			continue // skipped
		}
		if earlier := t.Add(-time.Hour); earlier.Hour() == t.Hour() {
			return earlier
		}
		return t
	}
}

// span is the occurrence of w that starts on day.
func (w Window) span(day time.Time) (start, end time.Time) {
	return at(day, w.Start), at(day, w.end())
}

func midnight(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// Occurrence is one time a window is in force.
type Occurrence struct {
	Window
	From, Until time.Time
}

// Active returns the window in force at t. Saved windows never overlap, so
// there is at most one.
func Active(windows []Window, t time.Time) (Occurrence, bool) {
	today := midnight(t)
	// Yesterday's may run past midnight.
	for _, day := range []time.Time{today, today.AddDate(0, 0, -1)} {
		for _, w := range windows {
			if !w.Days.Has(day.Weekday()) {
				continue
			}
			if start, end := w.span(day); !t.Before(start) && t.Before(end) {
				return Occurrence{Window: w, From: start, Until: end}, true
			}
		}
	}
	return Occurrence{}, false
}

// Next returns the window that starts next after t.
func Next(windows []Window, t time.Time) (next Occurrence, ok bool) {
	today := midnight(t)
	for offset := 0; offset <= 7; offset++ {
		day := today.AddDate(0, 0, offset)
		for _, w := range windows {
			if !w.Days.Has(day.Weekday()) {
				continue
			}
			if start, end := w.span(day); start.After(t) && (!ok || start.Before(next.From)) {
				next, ok = Occurrence{Window: w, From: start, Until: end}, true
			}
		}
		if ok {
			return next, true
		}
	}
	return Occurrence{}, false
}

// NextChange is the first moment after t at which any window starts or
// ends; ok is false with no windows.
func NextChange(windows []Window, t time.Time) (time.Time, bool) {
	now, active := Active(windows, t)
	next, upcoming := Next(windows, t)
	if active && (!upcoming || now.Until.Before(next.From)) {
		return now.Until, true
	}
	return next.From, upcoming
}

// spans is the window's minutes across a week from Monday 00:00. One that
// runs past Sunday night carries on at the start.
func (w Window) spans() [][2]int {
	var out [][2]int
	for i, day := range Week {
		if !w.Days.Has(day) {
			continue
		}
		from, to := i*minutesPerDay+w.Start, i*minutesPerDay+w.end()
		if to <= minutesPerWeek {
			out = append(out, [2]int{from, to})
			continue
		}
		out = append(out, [2]int{from, minutesPerWeek}, [2]int{0, to - minutesPerWeek})
	}
	return out
}

// overlap describes the first hours two windows share, or "".
func overlap(a, b Window) string {
	for _, x := range a.spans() {
		for _, y := range b.spans() {
			if from, to := max(x[0], y[0]), min(x[1], y[1]); from < to {
				return fmt.Sprintf("%s, %s–%s", Week[from/minutesPerDay], Clock(from), Clock(to))
			}
		}
	}
	return ""
}

// Problem says why a window can't be saved beside others: something
// missing, or hours it shares with one of them; "" when it can.
// static/js/schedule.js says the same while it's being filled in.
func Problem(w Window, others []Window) string {
	switch {
	case strings.TrimSpace(w.Name) == "":
		return "Give the time window a name."
	case w.Days&EveryDay == 0:
		return "Choose at least one day."
	case w.Start < 0 || w.Start >= minutesPerDay || w.End < 0 || w.End >= minutesPerDay:
		return "Pick a start and an end time."
	case w.Start == w.End:
		return "The start and end are the same time. Pick a different end time."
	case w.DownloadKBps < 0 || w.UploadKBps < 0:
		return "Rates are whole numbers of KB/s, 0 or more. 0 means unlimited."
	}
	for _, o := range others {
		if hours := overlap(w, o); hours != "" {
			return fmt.Sprintf("Overlaps %s on %s. Change the days or times so the two don't share any hours.", o.Name, hours)
		}
	}
	return ""
}
