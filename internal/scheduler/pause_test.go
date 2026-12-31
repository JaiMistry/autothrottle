package scheduler

import (
	"context"
	"testing"
	"time"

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
