package scheduler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/schedule"
)

// fakeClient is a download client with its own scheduler and alternative
// speed.
type fakeClient struct {
	mu          sync.Mutex
	limits      clients.Limits
	alternative *clients.Limits
	sent        int
	scheduler   bool
	stuck       bool // turning it off does nothing
	asked       int
	err         error
}

// SetLimits leaves alternative speed as it is, like the real ones.
func (f *fakeClient) SetLimits(_ context.Context, _, _, _ string, down, up int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil {
		f.limits = clients.Limits{DownloadKBps: down, UploadKBps: up}
		f.sent++
	}
	return f.err
}

func (f *fakeClient) SetAlternative(_ context.Context, _, _, _ string, normal clients.Limits, alternative *clients.Limits) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.limits, f.alternative = normal, alternative
	f.sent++
	return nil
}

func (f *fakeClient) SchedulerOn(context.Context, string, string, string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	return f.scheduler, f.err
}

func (f *fakeClient) TurnOffScheduler(context.Context, string, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.stuck {
		f.scheduler = false
	}
	return f.err
}

// inForce is what the client is running at.
func (f *fakeClient) inForce() clients.Limits {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.alternative != nil {
		return *f.alternative
	}
	return f.limits
}

// week is a scheduler on a clock the test moves, with one downloader and
// one server mapped to it.
type week struct {
	*testing.T
	s        *Scheduler
	db       *db.DB
	client   *fakeClient
	at       time.Time
	ms, dl   int64
	seenLogs int
}

func rates(down, up int64) clients.Limits { return clients.Limits{DownloadKBps: down, UploadKBps: up} }

var (
	nightWindow = schedule.Window{Name: "Night window", Days: schedule.EveryDay, Start: 0, End: 7 * 60}
	workWindow  = schedule.Window{Name: "Work hours", Days: schedule.Weekdays, Start: 9 * 60, End: 17 * 60, DownloadKBps: 4000, UploadKBps: 50, Throttle: true}
	unlimited   = rates(0, 0)
	defaults    = rates(9000, 800)
	throttled   = rates(500, 100)
)

// newWeek starts at the given time; 2026-12-25 is a Friday.
func newWeek(t *testing.T, at string, windows ...schedule.Window) *week {
	t.Helper()
	s, database, _ := newTestScheduler(t)
	w := &week{T: t, s: s, db: database, client: &fakeClient{}}
	s.limiterFor = func(string) clients.RateLimiter { return w.client }
	s.speederFor = func(string) clients.AlternativeSpeeder { return w.client }
	s.switchFor = func(string) clients.SchedulerSwitch { return w.client }
	s.now = func() time.Time { return w.at }
	w.ms, w.dl = addServerAndDownloader(t, database)
	if _, err := database.CreateMapping(w.ms, w.dl); err != nil {
		t.Fatal(err)
	}
	w.save(func(dl *db.Downloader) { dl.DefaultDownloadLimit, dl.DefaultUploadLimit = 9000, 800 }, windows...)
	w.moveTo(at)
	return w
}

func (w *week) save(change func(*db.Downloader), windows ...schedule.Window) {
	w.Helper()
	dl, err := w.db.GetDownloader(w.dl)
	if err != nil {
		w.Fatal(err)
	}
	change(&dl)
	if _, err := w.db.SaveDownloader(dl, windows); err != nil {
		w.Fatal(err)
	}
}

func (w *week) resolve() { w.s.resolve(context.Background()) }

func (w *week) moveTo(at string) {
	w.Helper()
	var err error
	if w.at, err = time.ParseInLocation("2006-01-02 15:04", at, time.Local); err != nil {
		w.Fatal(err)
	}
	w.resolve()
}

func (w *week) play(on bool) {
	w.s.HandleSessionEvent(w.ms, clients.Session{Key: "a"}, on)
	w.resolve()
}

func (w *week) wantRates(want clients.Limits) {
	w.Helper()
	if got := w.client.inForce(); got != want {
		w.Errorf("%s: running at %v, want %v", w.at.Format("Mon 15:04"), got, want)
	}
}

// wantLogs checks the lines since the last call, oldest first. A line
// about a window is written "[window] line".
func (w *week) wantLogs(want ...string) {
	w.Helper()
	events, err := w.db.ListEvents(200)
	if err != nil {
		w.Fatal(err)
	}
	var got []string
	for _, e := range events[:len(events)-w.seenLogs] {
		line := e.Message
		if e.WindowName.Valid {
			line = "[" + e.WindowName.String + "] " + line
		}
		got = append(got, line)
	}
	slices.Reverse(got)
	w.seenLogs = len(events)
	if !slices.Equal(got, want) {
		w.Errorf("%s: logged\n  %s\nwant\n  %s", w.at.Format("Mon 15:04"), strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestAWeekdayOfWindows(t *testing.T) {
	w := newWeek(t, "2026-12-24 23:59", nightWindow, workWindow)
	w.wantRates(defaults)
	w.wantLogs("restored default rate for qbit (nothing mapped is playing)")
	if st := w.s.State(w.dl); st.Window != "" || st.Next != "Night window" || st.NextAt.Format("Mon 15:04") != "Fri 00:00" {
		t.Errorf("waiting: %+v", st)
	}

	w.moveTo("2026-12-25 00:00")
	w.wantRates(unlimited)
	w.wantLogs("[Night window] Night window started for qbit: Unlimited until 7:00 AM")
	if st := w.s.State(w.dl); st.Window != "Night window" || st.Until.Format("Mon 15:04") != "Fri 07:00" || st.Next != "" || st.Throttled {
		t.Errorf("in it: %+v", st)
	}
	// Nothing changed, nothing sent.
	sent := w.client.sent
	w.moveTo("2026-12-25 03:00")
	if w.client.sent != sent {
		t.Error("sent again inside the same window")
	}

	w.moveTo("2026-12-25 07:00")
	w.wantRates(defaults)
	w.wantLogs("[Night window] Night window ended for qbit: back to Default")
	w.moveTo("2026-12-25 09:00")
	w.wantRates(rates(4000, 50))
	w.wantLogs("[Work hours] Work hours started for qbit: ↑ 50 / ↓ 4,000 KB/s until 5:00 PM")
	// Saturday has no work hours.
	w.moveTo("2026-12-26 09:00")
	w.wantRates(defaults)
	if _, throttling := w.s.ThrottlingSince(); throttling {
		t.Error("a window counts as throttling")
	}
}

// Don't throttle: the window's rates hold while something plays, and the
// throttle takes over when it ends.
func TestAWindowThatDoesNotThrottle(t *testing.T) {
	w := newWeek(t, "2026-12-25 01:00", nightWindow)
	w.wantLogs("[Night window] applied Night window to qbit: Unlimited until 7:00 AM")
	sent := w.client.sent
	w.play(true)
	w.resolve()
	w.wantRates(unlimited)
	w.wantLogs("[Night window] qbit not throttled: Night window says don't throttle")
	if st := w.s.State(w.dl); st.Throttled || st.Suppressed != "Plex" || w.client.sent != sent {
		t.Errorf("while playing: %+v, sent %d", st, w.client.sent-sent)
	}
	w.moveTo("2026-12-25 07:00")
	w.wantRates(throttled)
	w.wantLogs("[Night window] Night window ended for qbit: throttled because Plex is playing")
	w.play(false)
	w.wantRates(defaults)

	// Starting while throttled lets go.
	w.play(true)
	w.wantLogs("restored default rate for qbit (nothing mapped is playing)", "throttled qbit because Plex is playing")
	w.moveTo("2026-12-26 00:00")
	w.wantRates(unlimited)
	w.wantLogs("[Night window] Night window started for qbit: Unlimited until 7:00 AM", "[Night window] qbit not throttled: Night window says don't throttle")
}

// Throttle: the lower of the two in each direction, so a window slower
// than the throttle is never sped up by it.
func TestThrottlingInsideAWindowNeverRaisesIt(t *testing.T) {
	w := newWeek(t, "2026-12-25 09:00", workWindow)
	w.wantLogs("[Work hours] Work hours started for qbit: ↑ 50 / ↓ 4,000 KB/s until 5:00 PM")
	w.play(true)
	w.wantRates(rates(500, 50))
	w.play(false)
	w.wantRates(rates(4000, 50))
	w.wantLogs("throttled qbit because Plex is playing", "[Work hours] restored qbit's Work hours rate (nothing mapped is playing)")
	// Through its start and end while playing.
	w.moveTo("2026-12-25 08:00")
	w.play(true)
	w.wantRates(throttled)
	w.moveTo("2026-12-25 09:00")
	w.wantRates(rates(500, 50))
	w.moveTo("2026-12-25 17:00")
	w.wantRates(throttled)
	w.wantLogs(
		"[Work hours] Work hours ended for qbit: back to Default",
		"throttled qbit because Plex is playing",
		"[Work hours] Work hours started for qbit: throttled because Plex is playing",
		"[Work hours] Work hours ended for qbit: throttled because Plex is playing")
}

// A window with the same rates as Default still says it started and ended.
func TestAWindowAtTheDefaultRatesIsStillLogged(t *testing.T) {
	same := nightWindow
	same.DownloadKBps, same.UploadKBps = 9000, 800
	w := newWeek(t, "2026-12-24 23:00", same)
	w.moveTo("2026-12-25 00:00")
	w.moveTo("2026-12-25 07:00")
	w.wantLogs("restored default rate for qbit (nothing mapped is playing)",
		"[Night window] Night window started for qbit: ↑ 800 / ↓ 9,000 KB/s until 7:00 AM",
		"[Night window] Night window ended for qbit: back to Default")
}

func TestDisablingThrottlingSuspendsWindows(t *testing.T) {
	w := newWeek(t, "2026-12-25 01:00", nightWindow)
	w.s.SetPaused(context.Background(), true)
	w.wantRates(defaults)
	if st := w.s.State(w.dl); st.Window != "" || st.Next != "" {
		t.Errorf("paused: %+v", st)
	}
	w.wantLogs("[Night window] applied Night window to qbit: Unlimited until 7:00 AM", "throttling disabled", "restored default rate for qbit (throttling is disabled)")
	if w.s.windowsMoved(w.at) {
		t.Error("the clock would resolve every minute")
	}
	w.s.SetPaused(context.Background(), false)
	w.wantRates(unlimited)
	w.s.Release(context.Background())
	w.wantRates(defaults)
}

// The client's own scheduler: windows stop, playback still throttles, and
// it is logged once.
func TestAClientsOwnSchedulerStopsItsWindows(t *testing.T) {
	const warning = "qbit's own scheduler is on (“Schedule the use of alternative rate limits”), so its schedule here isn't being applied"
	w := newWeek(t, "2026-12-25 01:00", nightWindow)
	w.wantLogs("[Night window] applied Night window to qbit: Unlimited until 7:00 AM")
	w.client.scheduler = true
	w.s.checkSchedulers(context.Background())
	w.s.checkSchedulers(context.Background())
	w.resolve()
	w.wantRates(defaults)
	w.wantLogs(warning)
	if st := w.s.State(w.dl); !st.Conflict || st.Window != "" {
		t.Errorf("in conflict: %+v", st)
	}
	w.play(true)
	w.wantRates(throttled)
	w.play(false)
	w.wantRates(defaults)
	w.wantLogs("throttled qbit because Plex is playing", "restored default rate for qbit (nothing mapped is playing)")

	// Off again: found by the next look, however it was done.
	w.client.scheduler = false
	w.s.checkSchedulers(context.Background())
	w.resolve()
	w.wantRates(unlimited)
	w.wantLogs("[Night window] applied Night window to qbit: Unlimited until 7:00 AM")

	// On just before one starts: looked for then, not up to a minute later.
	w.moveTo("2026-12-25 08:00")
	w.client.scheduler = true
	w.moveTo("2026-12-26 00:00")
	w.wantRates(defaults)
	w.wantLogs("[Night window] Night window ended for qbit: back to Default", warning)

	// Without windows there is nothing to be in conflict with.
	w.save(func(*db.Downloader) {})
	w.resolve()
	if st := w.s.State(w.dl); st.Conflict {
		t.Error("still in conflict without windows")
	}
	asked := w.client.asked
	w.s.checkSchedulers(context.Background())
	if w.client.asked != asked {
		t.Error("asked a downloader with no windows")
	}
}

func TestTurningOffAClientsScheduler(t *testing.T) {
	w := newWeek(t, "2026-12-25 01:00", nightWindow)
	w.client.scheduler = true
	w.s.checkSchedulers(context.Background())
	w.resolve()
	w.wantLogs("[Night window] applied Night window to qbit: Unlimited until 7:00 AM",
		"qbit's own scheduler is on (“Schedule the use of alternative rate limits”), so its schedule here isn't being applied")
	dl, _ := w.db.GetDownloader(w.dl)

	w.client.stuck = true
	if err := w.s.TurnOffScheduler(context.Background(), dl); err == nil {
		t.Error("said it worked while it was still on")
	}
	w.client.stuck = false
	if err := w.s.TurnOffScheduler(context.Background(), dl); err != nil {
		t.Fatal(err)
	}
	w.resolve()
	w.wantRates(unlimited)
	if w.s.State(w.dl).Conflict {
		t.Error("still in conflict")
	}
	w.wantLogs("turned off qBittorrent's alternative speed schedule from AutoThrottle", "[Night window] applied Night window to qbit: Unlimited until 7:00 AM")

	// Outside a window the rates go out again too, quietly: the schedule
	// may have left its own.
	w.moveTo("2026-12-25 08:00")
	sent := w.client.sent
	if err := w.s.TurnOffScheduler(context.Background(), dl); err != nil {
		t.Fatal(err)
	}
	w.resolve()
	if w.client.sent <= sent {
		t.Error("the default rates weren't sent again")
	}
	w.wantLogs("[Night window] Night window ended for qbit: back to Default", "turned off qBittorrent's alternative speed schedule from AutoThrottle")

	// Other details than the saved ones are someone trying them out.
	other := dl
	other.URL = "http://elsewhere"
	w.client.scheduler = true
	if on, err := w.s.CheckScheduler(context.Background(), other); err != nil || !on || w.s.State(w.dl).Conflict {
		t.Errorf("checking another address: %v, %v, conflict %v", on, err, w.s.State(w.dl).Conflict)
	}
	if on, err := w.s.CheckScheduler(context.Background(), dl); err != nil || !on || !w.s.State(w.dl).Conflict {
		t.Errorf("checking the saved one: %v, %v, conflict %v", on, err, w.s.State(w.dl).Conflict)
	}
}

// If the client can't be asked, its window isn't applied on a guess: it
// reads as failing and is tried again.
func TestAWindowWaitsForAnUnreachableClient(t *testing.T) {
	w := newWeek(t, "2026-12-24 23:00", nightWindow)
	w.client.err = errors.New("connection refused")
	w.moveTo("2026-12-25 00:00")
	if st := w.s.State(w.dl); st.Failure == "" {
		t.Errorf("unreachable: %+v", st)
	}
	w.client.err = nil
	w.resolve()
	w.wantRates(unlimited)
	w.wantLogs("restored default rate for qbit (nothing mapped is playing)",
		"couldn't check qbit's own scheduler: connection refused",
		"[Night window] Night window started for qbit: Unlimited until 7:00 AM")
}

func TestAlternativeSpeedCarriesTheThrottle(t *testing.T) {
	w := newWeek(t, "2026-12-25 08:00", nightWindow, workWindow)
	w.save(func(dl *db.Downloader) { dl.AlternativeSpeed = true }, nightWindow, workWindow)
	w.play(true)
	if w.client.alternative == nil || *w.client.alternative != throttled || w.client.limits != defaults {
		t.Fatalf("throttled: %v under %v", w.client.alternative, w.client.limits)
	}
	// A window starting under it changes both.
	w.moveTo("2026-12-25 09:00")
	if w.client.alternative == nil || *w.client.alternative != rates(500, 50) || w.client.limits != rates(4000, 50) {
		t.Errorf("in a window: %v under %v", w.client.alternative, w.client.limits)
	}
	w.play(false)
	if w.client.alternative != nil {
		t.Error("still on alternative speed after the throttle")
	}
	w.wantRates(rates(4000, 50))

	// Turning the option off while throttled leaves it too.
	w.play(true)
	w.save(func(dl *db.Downloader) { dl.AlternativeSpeed = false }, nightWindow, workWindow)
	w.resolve()
	if w.client.alternative != nil {
		t.Error("still on alternative speed with the option off")
	}
	w.wantRates(rates(500, 50))

	// Even when the first try fails.
	w.save(func(dl *db.Downloader) { dl.AlternativeSpeed = true }, nightWindow, workWindow)
	w.resolve()
	w.client.err = errors.New("busy")
	w.save(func(dl *db.Downloader) { dl.AlternativeSpeed = false }, nightWindow, workWindow)
	w.resolve()
	w.client.err = nil
	w.resolve()
	if w.client.alternative != nil {
		t.Error("a failure in between left it on")
	}
}

// A client left on alternative speed by a schedule of its own, turned off
// by hand, is taken off it, or its window would never show. Without
// windows it is the user's own and stays.
func TestAWindowLeavesTheClientsAlternativeSpeed(t *testing.T) {
	slow := rates(10, 10)
	w := newWeek(t, "2026-12-24 23:00", nightWindow)
	w.client.alternative = &slow
	w.moveTo("2026-12-25 00:00")
	w.wantRates(unlimited)

	w = newWeek(t, "2026-12-24 23:00")
	w.client.alternative = &slow
	w.play(true)
	if w.client.alternative == nil || w.client.limits != throttled {
		t.Errorf("without windows: alternative %v, limits %v", w.client.alternative, w.client.limits)
	}
}

// Editing Default while throttled has nothing to send until the release,
// except under alternative speed, where it is already set beneath.
func TestEditingDefaultWhileThrottled(t *testing.T) {
	for alternative, want := range map[bool]int{false: 0, true: 1} {
		w := newWeek(t, "2026-12-25 08:00")
		w.save(func(dl *db.Downloader) { dl.AlternativeSpeed = alternative })
		w.play(true)
		sent := w.client.sent
		w.save(func(dl *db.Downloader) { dl.DefaultDownloadLimit = 1234 })
		w.resolve()
		if got := w.client.sent - sent; got != want {
			t.Errorf("alternative speed %v: sent %d times, want %d", alternative, got, want)
		}
		w.play(false)
		w.wantRates(rates(1234, 800))
	}
}

// Turned off or deleted, a downloader gets Default back: no one would end
// its window, or its alternative speed, for it.
func TestARemovedDownloaderLeavesItsWindow(t *testing.T) {
	for name, playing := range map[string]bool{"in a window": false, "on alternative speed": true} {
		for how, remove := range map[string]func(*week){
			"turned off": func(w *week) {
				w.save(func(dl *db.Downloader) { dl.Enabled = false }, workWindow)
			},
			"deleted": func(w *week) { _ = w.db.DeleteDownloader(w.dl) },
		} {
			t.Run(name+" "+how, func(t *testing.T) {
				w := newWeek(t, "2026-12-25 08:00", workWindow)
				w.save(func(dl *db.Downloader) { dl.AlternativeSpeed = true }, workWindow)
				w.play(playing)
				w.moveTo("2026-12-25 09:00")
				remove(w)
				w.resolve()
				if w.client.alternative != nil || w.client.limits != defaults {
					t.Errorf("left at %v, alternative %v", w.client.limits, w.client.alternative)
				}
			})
		}
	}
}

// Editing a window while it's in force sends its new rates at once.
func TestEditingAWindowInForce(t *testing.T) {
	w := newWeek(t, "2026-12-25 01:00", nightWindow)
	edited := nightWindow
	edited.DownloadKBps = 2000
	w.save(func(*db.Downloader) {}, edited)
	w.resolve()
	w.wantRates(rates(2000, 0))
	w.wantLogs("[Night window] applied Night window to qbit: Unlimited until 7:00 AM", "updated rate limits for qbit")
}

// The clock resolves by itself when a window starts and ends.
func TestTheClockFollowsTheWindows(t *testing.T) {
	s, database, _ := newTestScheduler(t)
	client := &fakeClient{}
	s.limiterFor = func(string) clients.RateLimiter { return client }
	s.switchFor = func(string) clients.SchedulerSwitch { return client }
	s.speederFor = func(string) clients.AlternativeSpeeder { return nil }
	_, dlID := addServerAndDownloader(t, database)
	dl, _ := database.GetDownloader(dlID)
	if _, err := database.SaveDownloader(dl, []schedule.Window{{Name: "Night window", Days: schedule.EveryDay, Start: 0, End: 1, DownloadKBps: 777}}); err != nil {
		t.Fatal(err)
	}
	// The clock on the wall runs from 200 ms before midnight, and skips to
	// 200 ms before the window's end once it has been seen to start.
	var mu sync.Mutex
	base, from := time.Date(2026, 12, 24, 23, 59, 59, 800_000_000, time.Local), time.Now()
	s.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return base.Add(time.Since(from))
	}
	s.resolve(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.RunClock(ctx); close(done) }()
	waitFor := func(what string, want int64) {
		t.Helper()
		for start := time.Now(); client.inForce().DownloadKBps != want; time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 5*time.Second {
				t.Fatalf("%s: at %v", what, client.inForce())
			}
		}
	}
	waitFor("the start", 777)
	mu.Lock()
	base, from = time.Date(2026, 12, 25, 0, 0, 59, 800_000_000, time.Local), time.Now()
	mu.Unlock()
	s.ResolveAsync() // which has it look at the clock again
	waitFor("the end", 0)
	cancel()
	<-done
}
