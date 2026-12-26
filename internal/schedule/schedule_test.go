package schedule

import (
	"strings"
	"testing"
	"time"
)

const only = Days(1)

func on(days ...time.Weekday) (d Days) {
	for _, day := range days {
		d |= only << day
	}
	return d
}

func losAngeles(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip(err)
	}
	return loc
}

var (
	night = Window{Name: "Night window", Days: EveryDay, Start: 0, End: 7 * 60}
	work  = Window{Name: "Work hours", Days: Weekdays, Start: 9 * 60, End: 17 * 60, Throttle: true}
	late  = Window{Name: "Late night", Days: on(time.Friday, time.Saturday), Start: 23 * 60, End: 7 * 60, Throttle: true}
)

func TestDaysReadAsOnThePage(t *testing.T) {
	for d, want := range map[Days]string{
		EveryDay: "Every day", Weekdays: "Weekdays", Weekends: "Weekends", 0: "No days",
		on(time.Monday, time.Tuesday, time.Wednesday, time.Thursday):              "Mon–Thu",
		on(time.Monday, time.Wednesday, time.Friday):                              "Mon, Wed, Fri",
		on(time.Saturday, time.Friday):                                            "Fri, Sat",
		on(time.Sunday):                                                           "Sun",
		on(time.Friday, time.Saturday, time.Sunday, time.Monday):                  "Mon, Fri–Sun",
		on(time.Tuesday, time.Wednesday, time.Friday, time.Saturday, time.Sunday): "Tue, Wed, Fri–Sun",
	} {
		if got := d.String(); got != want {
			t.Errorf("%07b = %q, want %q", d, got, want)
		}
	}
}

func TestTimesReadAsOnThePage(t *testing.T) {
	for minutes, want := range map[int]string{0: "12:00 AM", 7 * 60: "7:00 AM", 12 * 60: "12:00 PM", 13*60 + 5: "1:05 PM", 1439: "11:59 PM", 1440: "12:00 AM"} {
		if got := Clock(minutes); got != want {
			t.Errorf("Clock(%d) = %q, want %q", minutes, got, want)
		}
	}
	if got := night.Hours(); got != "12:00 AM–7:00 AM" {
		t.Error(got)
	}
	if got := late.Hours(); got != "11:00 PM until 7:00 AM the next day" {
		t.Error(got)
	}
}

// 2026-12-25 is a Friday.
func TestActive(t *testing.T) {
	windows := []Window{work, late}
	for at, want := range map[string]struct{ name, until string }{
		"2026-12-25 08:59": {"", ""},
		"2026-12-25 09:00": {"Work hours", "2026-12-25 17:00"},
		"2026-12-25 16:59": {"Work hours", "2026-12-25 17:00"},
		"2026-12-25 17:00": {"", ""},
		"2026-12-25 23:00": {"Late night", "2026-12-26 07:00"},
		"2026-12-26 06:59": {"Late night", "2026-12-26 07:00"},
		"2026-12-26 07:00": {"", ""},
		// Saturday's runs into Sunday; Sunday has none of its own.
		"2026-12-27 03:00": {"Late night", "2026-12-27 07:00"},
		"2026-12-27 23:30": {"", ""},
	} {
		now, _ := time.ParseInLocation("2006-01-02 15:04", at, time.UTC)
		w, ok := Active(windows, now)
		until := w.Until
		if ok != (want.name != "") || w.Name != want.name || ok && until.Format("2006-01-02 15:04") != want.until {
			t.Errorf("%s: %q until %v, want %+v", at, w.Name, until, want)
		}
	}
}

func TestSundayNightRunsIntoMonday(t *testing.T) {
	sunday := Window{Name: "Sunday", Days: on(time.Sunday), Start: 22 * 60, End: 6 * 60}
	monday := time.Date(2026, 12, 28, 5, 59, 0, 0, time.UTC)
	if w, ok := Active([]Window{sunday}, monday); !ok || w.Name != "Sunday" {
		t.Error("not in force early on Monday")
	}
	if got := Problem(Window{Name: "x", Days: on(time.Monday), Start: 5 * 60, End: 8 * 60}, []Window{sunday}); !strings.Contains(got, "Overlaps Sunday on Monday, 5:00 AM–6:00 AM.") {
		t.Errorf("overlap into Monday: %q", got)
	}
}

func TestNextAndNextChange(t *testing.T) {
	windows := []Window{work, late}
	for at, want := range map[string]struct{ next, start, change string }{
		"2026-12-25 08:00": {"Work hours", "2026-12-25 09:00", "2026-12-25 09:00"},
		"2026-12-25 09:00": {"Late night", "2026-12-25 23:00", "2026-12-25 17:00"},
		"2026-12-25 23:00": {"Late night", "2026-12-26 23:00", "2026-12-26 07:00"},
		// Past the weekend, to Monday.
		"2026-12-27 07:00": {"Work hours", "2026-12-28 09:00", "2026-12-28 09:00"},
	} {
		now, _ := time.ParseInLocation("2006-01-02 15:04", at, time.UTC)
		w, ok := Next(windows, now)
		start := w.From
		if !ok || w.Name != want.next || start.Format("2006-01-02 15:04") != want.start {
			t.Errorf("%s: next %q at %v, want %+v", at, w.Name, start, want)
		}
		if change, ok := NextChange(windows, now); !ok || change.Format("2006-01-02 15:04") != want.change {
			t.Errorf("%s: next change %v, want %s", at, change, want.change)
		}
	}
	// A week round to the same window, from the moment it starts.
	weekly := []Window{{Name: "w", Days: on(time.Friday), Start: 600, End: 660}}
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	if w, ok := Next(weekly, now); !ok || w.From.Sub(now) != 7*24*time.Hour {
		t.Errorf("next week's = %+v, %v", w, ok)
	}
	if _, ok := NextChange(nil, now); ok {
		t.Error("a change with no windows")
	}
}

// Windows that touch hand over at once: the change is one moment.
func TestTouchingWindows(t *testing.T) {
	morning := Window{Name: "Morning", Days: EveryDay, Start: 7 * 60, End: 9 * 60}
	if got := Problem(morning, []Window{night, work}); got != "" {
		t.Errorf("touching: %s", got)
	}
	seven := time.Date(2026, 12, 25, 7, 0, 0, 0, time.UTC)
	if w, _ := Active([]Window{night, morning, work}, seven); w.Name != "Morning" {
		t.Errorf("at 7:00 = %q", w.Name)
	}
}

// Clocks go forward 2026-03-08 02:00 to 03:00 and back 2026-11-01 02:00 to
// 01:00 in Los Angeles. A window starts and ends by the clock on the wall.
func TestDaylightSaving(t *testing.T) {
	loc := losAngeles(t)
	when := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04 MST -0700", s)
		if err != nil {
			t.Fatal(err)
		}
		return v.In(loc)
	}
	for name, c := range map[string]struct {
		start, end int
		day        time.Time
		from, to   string
		hours      float64
	}{
		"across the change forward": {0, 7 * 60, time.Date(2026, 3, 8, 0, 0, 0, 0, loc), "2026-03-08 00:00 PST -0800", "2026-03-08 07:00 PDT -0700", 6},
		"across the change back":    {0, 7 * 60, time.Date(2026, 11, 1, 0, 0, 0, 0, loc), "2026-11-01 00:00 PDT -0700", "2026-11-01 07:00 PST -0800", 8},
		"starts at a skipped time":  {2*60 + 30, 5 * 60, time.Date(2026, 3, 8, 0, 0, 0, 0, loc), "2026-03-08 03:00 PDT -0700", "2026-03-08 05:00 PDT -0700", 2},
		"ends at a skipped time":    {60, 2*60 + 30, time.Date(2026, 3, 8, 0, 0, 0, 0, loc), "2026-03-08 01:00 PST -0800", "2026-03-08 03:00 PDT -0700", 1},
		"ends at a repeated time":   {0, 90, time.Date(2026, 11, 1, 0, 0, 0, 0, loc), "2026-11-01 00:00 PDT -0700", "2026-11-01 01:30 PDT -0700", 1.5},
		"overnight into it":         {23 * 60, 7 * 60, time.Date(2026, 3, 7, 0, 0, 0, 0, loc), "2026-03-07 23:00 PST -0800", "2026-03-08 07:00 PDT -0700", 7},
	} {
		w := Window{Name: name, Days: on(c.day.Weekday()), Start: c.start, End: c.end}
		from, to := when(c.from), when(c.to)
		if to.Sub(from).Hours() != c.hours {
			t.Fatalf("%s: the case itself is wrong: %v", name, to.Sub(from))
		}
		if _, ok := Active([]Window{w}, from.Add(-time.Minute)); ok {
			t.Errorf("%s: in force before it starts", name)
		}
		if o, ok := Active([]Window{w}, from); !ok || !o.From.Equal(from) || !o.Until.Equal(to) {
			t.Errorf("%s: from %v until %v, want %v to %v", name, o.From, o.Until, from, to)
		}
		// Never again, even while the clock repeats the hour.
		for m := time.Duration(0); m < 3*time.Hour; m += 10 * time.Minute {
			if _, ok := Active([]Window{w}, to.Add(m)); ok {
				t.Errorf("%s: in force again at %v", name, to.Add(m))
			}
		}
		if next, ok := NextChange([]Window{w}, from); !ok || !next.Equal(to) {
			t.Errorf("%s: next change %v, want %v", name, next, to)
		}
	}
}

func TestProblem(t *testing.T) {
	ok := Window{Name: "Evening", Days: EveryDay, Start: 18 * 60, End: 22 * 60}
	with := func(f func(*Window)) Window { w := ok; f(&w); return w }
	for want, w := range map[string]Window{
		"":                              ok,
		"Give the time window a name.":  with(func(w *Window) { w.Name = "  " }),
		"Choose at least one day.":      with(func(w *Window) { w.Days = 0 }),
		"Pick a start and an end time.": with(func(w *Window) { w.End = 1440 }),
		"The start and end are the same time. Pick a different end time.":                                                 with(func(w *Window) { w.End = w.Start }),
		"Rates are whole numbers of KB/s, 0 or more. 0 means unlimited.":                                                  with(func(w *Window) { w.UploadKBps = -1 }),
		"Overlaps Night window on Saturday, 12:00 AM–7:00 AM. Change the days or times so the two don't share any hours.": late,
		"Overlaps Work hours on Monday, 4:00 PM–5:00 PM. Change the days or times so the two don't share any hours.":      with(func(w *Window) { w.Start = 16 * 60 }),
	} {
		if got := Problem(w, []Window{night, work}); got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}
