package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/schedule"
	"github.com/JaiMistry/autothrottle/internal/settings"
)

// Disabled with an end time, throttling comes back by itself, and not
// before.
func TestThrottlingTurnsItselfBackOn(t *testing.T) {
	w := newWeek(t, "2026-12-25 14:00")
	w.play(true)
	throttled := w.client.inForce()
	w.s.SetPaused(context.Background(), true)
	w.wantRates(defaults)
	until := w.at.Add(150 * time.Minute)
	w.s.SetPausedUntil(until)
	w.s.SetPausedUntil(until) // the same again is no news

	if next, ok := w.s.nextChange(w.at); !ok || !next.Equal(until) {
		t.Errorf("the clock waits for %v, %v", next, ok)
	}
	if w.s.resumeIfDue(until.Add(-time.Second)) || !w.s.Paused() {
		t.Fatal("it came back early")
	}
	if !w.s.resumeIfDue(until) || w.s.Paused() || !w.s.PausedUntil().IsZero() {
		t.Fatal("it did not come back at the time set")
	}
	if w.s.resumeIfDue(until.Add(time.Hour)) {
		t.Error("it came back twice")
	}
	w.resolve()
	w.wantRates(throttled)
	w.wantLogs("restored default rate for qbit (nothing mapped is playing)",
		"throttled qbit because Plex is playing",
		"throttling disabled",
		"restored default rate for qbit (throttling is disabled)",
		"throttling turns back on at 4:30 PM",
		"throttling turned back on, at the time set for it",
		"throttled qbit because Plex is playing")
}

// The end belongs to the pause it was set for: resuming drops it, and the
// next pause starts without one.
func TestAnEndTimeLastsOnePause(t *testing.T) {
	w := newWeek(t, "2026-12-25 14:00")
	ctx := context.Background()
	w.s.SetPausedUntil(w.at.Add(time.Hour))
	if !w.s.PausedUntil().IsZero() {
		t.Error("an end time while throttling is on")
	}
	w.s.SetPaused(ctx, true)
	w.s.SetPausedUntil(w.at.Add(time.Hour))
	w.s.SetPaused(ctx, true) // the tray, saying so again
	if w.s.PausedUntil().IsZero() {
		t.Error("disabling again dropped the end time")
	}
	w.s.SetPaused(ctx, false)
	w.s.SetPaused(ctx, true)
	if !w.s.PausedUntil().IsZero() || w.s.resumeIfDue(w.at.Add(2*time.Hour)) {
		t.Error("the next pause took over the last one's end time")
	}
	w.s.SetPausedUntil(w.at.Add(time.Hour))
	w.s.SetPausedUntil(time.Time{})
	if w.s.resumeIfDue(w.at.Add(2 * time.Hour)) {
		t.Error("it came back after its end time was removed")
	}
}

// An end time that passes while AutoThrottle is stopped counts as soon as
// it runs again.
func TestAnEndTimeSurvivesARestart(t *testing.T) {
	first, database, _ := newTestScheduler(t)
	first.SetPaused(context.Background(), true)
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	first.SetPausedUntil(until)

	second := New(database, first.encryptionKey, settings.New(database))
	if !second.Paused() || !second.PausedUntil().Equal(until) {
		t.Fatalf("after a restart: paused %v until %v", second.Paused(), second.PausedUntil())
	}
	second.now = func() time.Time { return until.Add(time.Minute) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { second.RunClock(ctx); close(done) }()
	for start := time.Now(); second.Paused(); time.Sleep(5 * time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("the clock never turned it back on")
		}
	}
	cancel()
	<-done
	if settings.New(database).Paused() {
		t.Error("it is still stored as disabled")
	}
}

// tick is one look of the clock at the given time, as RunClock does it.
func (w *week) tick(at string) {
	w.Helper()
	var err error
	if w.at, err = time.ParseInLocation("2006-01-02 15:04", at, time.Local); err != nil {
		w.Fatal(err)
	}
	if w.s.resumeIfDue(w.at) || w.s.windowsMoved(w.at) {
		w.resolve()
	}
}

// Whatever happened while throttling was disabled, at the end time the
// client runs as if it never had been: in a window, out of one, throttled,
// or both. Until then it stays at Default.
func TestAnEndTimeAmongWindowsAndPlayback(t *testing.T) {
	both := []schedule.Window{nightWindow, workWindow}
	for _, c := range []struct {
		name          string
		windows       []schedule.Window
		from, until   string
		during        []string // looks of the clock in between
		before, after bool     // something plays when it's disabled, and at the end
		want          clients.Limits
	}{
		{"no windows, nothing playing", nil, "2026-12-25 14:00", "2026-12-25 16:00", nil, false, false, defaults},
		{"no windows, still playing", nil, "2026-12-25 14:00", "2026-12-25 16:00", nil, true, true, throttled},
		{"no windows, playback stopped meanwhile", nil, "2026-12-25 14:00", "2026-12-25 16:00", nil, true, false, defaults},
		{"no windows, playback started meanwhile", nil, "2026-12-25 14:00", "2026-12-25 16:00", nil, false, true, throttled},
		{"inside one window throughout", both, "2026-12-25 10:00", "2026-12-25 12:00", nil, false, false, rates(4000, 50)},
		{"inside a window that throttles, playing", both, "2026-12-25 10:00", "2026-12-25 12:00", nil, false, true, rates(500, 50)},
		{"inside a window that doesn't throttle, playing", both, "2026-12-25 01:00", "2026-12-25 03:00", nil, true, true, unlimited},
		{"a window started meanwhile", both, "2026-12-25 08:00", "2026-12-25 10:00", []string{"2026-12-25 09:00"}, false, false, rates(4000, 50)},
		{"a window ended meanwhile", both, "2026-12-25 06:00", "2026-12-25 08:00", []string{"2026-12-25 07:00"}, false, false, defaults},
		{"a window ended meanwhile, playing", both, "2026-12-25 06:00", "2026-12-25 08:00", []string{"2026-12-25 07:00"}, true, true, throttled},
		{"from one window into the next", both, "2026-12-25 06:00", "2026-12-25 10:00", []string{"2026-12-25 07:00", "2026-12-25 09:00"}, false, true, rates(500, 50)},
		{"as a window starts", both, "2026-12-25 08:00", "2026-12-25 09:00", nil, false, false, rates(4000, 50)},
		{"as a window ends", both, "2026-12-25 06:00", "2026-12-25 07:00", nil, false, false, defaults},
		{"past midnight into a window", both, "2026-12-25 22:00", "2026-12-26 02:00", []string{"2026-12-26 00:00"}, true, true, unlimited},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWeek(t, c.from, c.windows...)
			w.play(c.before)
			w.s.SetPaused(context.Background(), true)
			until, err := time.ParseInLocation("2006-01-02 15:04", c.until, time.Local)
			if err != nil {
				t.Fatal(err)
			}
			w.s.SetPausedUntil(until)
			sent := w.client.sent
			for _, at := range c.during {
				w.tick(at)
			}
			if c.before != c.after {
				w.play(c.after)
			}
			w.wantRates(defaults)
			if w.client.sent != sent {
				t.Error("something was sent while throttling was disabled")
			}
			w.tick(c.until)
			w.wantRates(c.want)

			// The same day without disabling it.
			twin := newWeek(t, c.from, c.windows...)
			twin.play(c.before)
			for _, at := range c.during {
				twin.tick(at)
			}
			twin.play(c.after)
			twin.moveTo(c.until)
			if got, want := w.client.inForce(), twin.client.inForce(); got != want {
				t.Errorf("at %v, but %v had it never been disabled", got, want)
			}
			a, b := w.s.State(w.dl), twin.s.State(twin.dl)
			if a.Throttled != b.Throttled || a.Window != b.Window || a.Suppressed != b.Suppressed || a.Next != b.Next {
				t.Errorf("the Dashboard reads %+v, but %+v had it never been disabled", a, b)
			}
		})
	}
}

// The window is announced when the end time puts it in force, and not
// before.
func TestAnEndTimeInsideAWindowIsLogged(t *testing.T) {
	w := newWeek(t, "2026-12-25 08:00", workWindow)
	w.s.SetPaused(context.Background(), true)
	w.s.SetPausedUntil(w.at.Add(2 * time.Hour))
	w.tick("2026-12-25 09:00")
	w.tick("2026-12-25 10:00")
	w.wantLogs("restored default rate for qbit (nothing mapped is playing)",
		"throttling disabled",
		"throttling turns back on at 10:00 AM",
		"throttling turned back on, at the time set for it",
		"[Work hours] applied Work hours to qbit: ↑ 50 / ↓ 4,000 KB/s until 5:00 PM")
}

// The clock wakes for whichever comes first.
func TestTheClockWaitsForTheEndTimeOrAWindow(t *testing.T) {
	w := newWeek(t, "2026-12-25 08:00", workWindow)
	w.s.SetPaused(context.Background(), true)
	for _, c := range []struct {
		in   time.Duration
		want string
	}{{30 * time.Minute, "08:30"}, {3 * time.Hour, "09:00"}} {
		w.s.SetPausedUntil(w.at.Add(c.in))
		if next, ok := w.s.nextChange(w.at); !ok || next.Format("15:04") != c.want {
			t.Errorf("ending in %v, it wakes at %v (%v), want %s", c.in, next, ok, c.want)
		}
	}
}

// A client whose own scheduler was turned on while throttling was disabled
// keeps its windows waiting when it ends. Playback still throttles.
func TestAnEndTimeWithTheClientsOwnSchedulerOn(t *testing.T) {
	w := newWeek(t, "2026-12-25 10:00", workWindow)
	w.s.SetPaused(context.Background(), true)
	w.s.SetPausedUntil(w.at.Add(time.Hour))
	w.client.scheduler = true
	w.tick("2026-12-25 11:00")
	w.wantRates(defaults)
	if st := w.s.State(w.dl); !st.Conflict || st.Window != "" {
		t.Errorf("after the end time: %+v", st)
	}
	w.play(true)
	w.wantRates(throttled)
}

// Alternative speed is left while disabled, and carries the throttle again
// at the end time.
func TestAnEndTimeWithAlternativeSpeed(t *testing.T) {
	w := newWeek(t, "2026-12-25 10:00")
	w.save(func(dl *db.Downloader) { dl.AlternativeSpeed = true }, workWindow)
	w.play(true)
	w.s.SetPaused(context.Background(), true)
	w.wantRates(defaults)
	if w.client.alternative != nil {
		t.Error("alternative speed stayed on while disabled")
	}
	w.s.SetPausedUntil(w.at.Add(time.Hour))
	w.tick("2026-12-25 11:00")
	w.wantRates(rates(500, 50))
	if w.client.alternative == nil {
		t.Error("alternative speed isn't on after the end time")
	}
}

// A client that can't be reached at the end time gets its rates once it
// can.
func TestAnEndTimeWhileTheClientIsUnreachable(t *testing.T) {
	w := newWeek(t, "2026-12-25 10:00", workWindow)
	w.play(true)
	w.s.SetPaused(context.Background(), true)
	w.s.SetPausedUntil(w.at.Add(time.Hour))
	w.client.err = errors.New("connection refused")
	w.tick("2026-12-25 11:00")
	if w.s.Paused() || w.s.State(w.dl).Failure == "" {
		t.Errorf("paused %v, %+v", w.s.Paused(), w.s.State(w.dl))
	}
	w.client.err = nil
	w.resolve()
	w.wantRates(rates(500, 50))
}
