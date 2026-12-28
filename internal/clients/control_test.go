package clients

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// fakeQBittorrent holds qBittorrent's speed settings the way the WebUI
// API reports them: limits in bytes/s, the mode as 0 or 1.
type fakeQBittorrent struct {
	mu      sync.Mutex
	prefs   map[string]any
	alt     bool
	oldAPI  bool // before 4.5: no setSpeedLimitsMode
	toggles int
}

func newFakeQBittorrent(t *testing.T) (*fakeQBittorrent, *httptest.Server) {
	t.Helper()
	f := &fakeQBittorrent{prefs: map[string]any{
		"dl_limit": float64(0), "up_limit": float64(0),
		"alt_dl_limit": float64(10240), "alt_up_limit": float64(5120),
		"scheduler_enabled": false,
	}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/api/v2/app/preferences":
			_ = json.NewEncoder(w).Encode(f.prefs)
		case "/api/v2/app/setPreferences":
			var set map[string]any
			if err := json.Unmarshal([]byte(r.FormValue("json")), &set); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			for k, v := range set {
				f.prefs[k] = v
			}
		case "/api/v2/transfer/speedLimitsMode":
			if f.alt {
				_, _ = w.Write([]byte("1"))
			} else {
				_, _ = w.Write([]byte("0"))
			}
		case "/api/v2/transfer/setSpeedLimitsMode":
			if f.oldAPI {
				http.NotFound(w, r)
				return
			}
			f.alt = r.FormValue("mode") != "0"
		case "/api/v2/transfer/toggleSpeedLimitsMode":
			f.alt = !f.alt
			f.toggles++
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeQBittorrent) pref(key string) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prefs[key]
}

func TestQBittorrentSchedulerSwitch(t *testing.T) {
	f, srv := newFakeQBittorrent(t)
	ctx := context.Background()
	if on, err := (QBittorrent{}).SchedulerOn(ctx, srv.URL, "", ""); err != nil || on {
		t.Fatalf("off reads as %v, %v", on, err)
	}
	f.prefs["scheduler_enabled"] = true
	f.prefs["schedule_from_hour"] = float64(8)
	f.alt = true
	if on, err := (QBittorrent{}).SchedulerOn(ctx, srv.URL, "", ""); err != nil || !on {
		t.Fatalf("on reads as %v, %v", on, err)
	}
	// Caught mid-schedule: it leaves alternative speed too, and keeps the times.
	if err := (QBittorrent{}).TurnOffScheduler(ctx, srv.URL, "", ""); err != nil {
		t.Fatal(err)
	}
	if f.pref("scheduler_enabled") != false || f.alt || f.pref("schedule_from_hour") != float64(8) {
		t.Errorf("scheduler %v, alternative on %v, from %v", f.pref("scheduler_enabled"), f.alt, f.pref("schedule_from_hour"))
	}
	delete(f.prefs, "scheduler_enabled")
	if _, err := (QBittorrent{}).SchedulerOn(ctx, srv.URL, "", ""); err == nil {
		t.Error("a reply that doesn't say counts as an answer")
	}
}

// Both sets are written by name: the transfer API's setters would change
// whichever is in force.
func TestQBittorrentAlternative(t *testing.T) {
	for _, oldAPI := range []bool{false, true} {
		t.Run("old API "+strconv.FormatBool(oldAPI), func(t *testing.T) {
			f, srv := newFakeQBittorrent(t)
			f.oldAPI = oldAPI
			set := func(alternative *Limits) {
				t.Helper()
				if err := (QBittorrent{}).SetAlternative(context.Background(), srv.URL, "", "", Limits{DownloadKBps: 9000}, alternative); err != nil {
					t.Fatal(err)
				}
			}
			// Twice: an old qBittorrent that is already on isn't toggled off.
			set(&Limits{DownloadKBps: 1000, UploadKBps: 0})
			set(&Limits{DownloadKBps: 1000, UploadKBps: 0})
			if !f.alt || f.pref("alt_dl_limit") != float64(1000*1024) || f.pref("alt_up_limit") != float64(0) || f.pref("dl_limit") != float64(9000*1024) {
				t.Errorf("throttled: on %v, %v", f.alt, f.prefs)
			}
			set(nil)
			set(nil)
			if f.alt || f.pref("dl_limit") != float64(9000*1024) || f.pref("up_limit") != float64(0) {
				t.Errorf("released: on %v, %v", f.alt, f.prefs)
			}
			if oldAPI && f.toggles != 2 {
				t.Errorf("toggled %d times, want 2", f.toggles)
			}
			// More than a 32-bit count of bytes would wrap to unlimited.
			set(&Limits{DownloadKBps: 5_000_000})
			if got := f.pref("alt_dl_limit").(float64); got <= 0 || got > 1<<31-1 {
				t.Errorf("a huge limit = %v", got)
			}
		})
	}
}

// Looking for the scheduler shares the applies' session and their
// patience: a rejected password isn't sent again by it either.
func TestQBittorrentSchedulerCheckDoesNotResendARejectedPassword(t *testing.T) {
	stub, srv := newQbitStub(t, "right")
	for range 10 {
		if _, err := (QBittorrent{}).SchedulerOn(context.Background(), srv.URL, "u", "wrong"); !errors.Is(err, errQBittorrentLoginRejected) {
			t.Fatal(err)
		}
	}
	if logins, _ := stub.counts(); logins != 1 {
		t.Errorf("signed in %d times, want 1", logins)
	}
}

// fakeTransmission answers session-get with session and merges
// session-set into it.
func newFakeTransmission(t *testing.T, session map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method    string         `json:"method"`
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "session-set" {
			maps.Copy(session, req.Arguments)
			_, _ = w.Write([]byte(`{"result":"success","arguments":{}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": "success", "arguments": session})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTransmissionSchedulerSwitch(t *testing.T) {
	ctx := context.Background()
	session := map[string]any{"alt-speed-time-enabled": true, "alt-speed-enabled": true, "alt-speed-time-begin": float64(540)}
	srv := newFakeTransmission(t, session)
	if on, err := (Transmission{}).SchedulerOn(ctx, srv.URL, "", ""); err != nil || !on {
		t.Fatalf("on reads as %v, %v", on, err)
	}
	if err := (Transmission{}).TurnOffScheduler(ctx, srv.URL, "", ""); err != nil {
		t.Fatal(err)
	}
	if session["alt-speed-time-enabled"] != false || session["alt-speed-enabled"] != false || session["alt-speed-time-begin"] != float64(540) {
		t.Errorf("turned off: %v", session)
	}
	if on, err := (Transmission{}).SchedulerOn(ctx, srv.URL, "", ""); err != nil || on {
		t.Errorf("off reads as %v, %v", on, err)
	}
	if _, err := (Transmission{}).SchedulerOn(ctx, newFakeTransmission(t, map[string]any{}).URL, "", ""); err == nil {
		t.Error("a reply that doesn't say counts as an answer")
	}
}

// No limit is a very high one: 0 in alternative speed stops all traffic,
// seen on 4.1.0.
func TestTransmissionAlternative(t *testing.T) {
	session := map[string]any{}
	srv := newFakeTransmission(t, session)
	set := func(alternative *Limits) {
		t.Helper()
		if err := (Transmission{}).SetAlternative(context.Background(), srv.URL, "", "", Limits{DownloadKBps: 900}, alternative); err != nil {
			t.Fatal(err)
		}
	}
	set(&Limits{DownloadKBps: 100, UploadKBps: 0})
	if session["alt-speed-enabled"] != true || session["alt-speed-down"] != float64(102) || session["alt-speed-up"] != float64(transmissionUnlimited) ||
		session["speed-limit-down"] != float64(922) || session["speed-limit-up-enabled"] != false {
		t.Errorf("throttled: %v", session)
	}
	set(nil)
	if session["alt-speed-enabled"] != false || session["alt-speed-down"] != float64(102) || session["speed-limit-down-enabled"] != true {
		t.Errorf("released: %v", session)
	}
}

func TestDelugeSchedulerSwitch(t *testing.T) {
	ctx := context.Background()
	f, srv := newFakeDeluge(t)
	if on, err := (Deluge{}).SchedulerOn(ctx, srv.URL, "", f.password); err != nil || on {
		t.Fatalf("without the plugin: %v, %v", on, err)
	}
	f.plugins, f.paused = []string{"Label", "Scheduler"}, true
	if on, err := (Deluge{}).SchedulerOn(ctx, srv.URL, "", f.password); err != nil || !on {
		t.Fatalf("with it: %v, %v", on, err)
	}
	if err := (Deluge{}).TurnOffScheduler(ctx, srv.URL, "", f.password); err != nil {
		t.Fatal(err)
	}
	if f.paused || !slices.Equal(f.plugins, []string{"Label"}) {
		t.Errorf("paused %v, plugins %v", f.paused, f.plugins)
	}
	// Already off: nothing to do, and nothing is resumed.
	f.paused = true
	if err := (Deluge{}).TurnOffScheduler(ctx, srv.URL, "", f.password); err != nil || !f.paused {
		t.Errorf("turning off nothing: %v, paused %v", err, f.paused)
	}
}

// Every type AutoThrottle supports is described in full, and has a switch
// and words for it.
func TestEveryClientHasASchedulerSwitch(t *testing.T) {
	for _, d := range Downloaders() {
		dlType, c := d.Type, SchedulerCopyFor(d.Type)
		if d.Label == "" || d.Port == "" || d.Limiter == nil || d.Test == nil {
			t.Errorf("%s is missing something: %+v", dlType, d)
		}
		if SchedulerSwitchFor(dlType) == nil || c.Label == "" || c.Feature == "" || c.Short == "" || len(c.Steps) == 0 || c.Confirm == "" || c.ConfirmLabel == "" || c.Log == "" {
			t.Errorf("%s: %+v", dlType, c)
		}
		if HasAlternativeSpeed(dlType) != (dlType != "deluge") {
			t.Errorf("%s: alternative speed %v", dlType, HasAlternativeSpeed(dlType))
		}
	}
	if SchedulerSwitchFor("rtorrent") != nil || AlternativeSpeederFor("rtorrent") != nil {
		t.Error("an unknown type has one")
	}
}
