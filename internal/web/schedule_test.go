package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/schedule"
	"github.com/JaiMistry/autothrottle/internal/scheduler"
)

// fakeQbit is a qBittorrent whose own scheduler can be on, and stay on.
type fakeQbit struct {
	*httptest.Server
	mu        sync.Mutex
	scheduler bool
	stuck     bool
	down      bool
	logins    int
}

func newFakeQbit(t *testing.T) *fakeQbit {
	t.Helper()
	f := &fakeQbit{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		switch r.URL.Path {
		case "/api/v2/auth/login":
			f.logins++
			if r.FormValue("password") != "right" {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "x"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/preferences":
			_ = json.NewEncoder(w).Encode(map[string]any{"scheduler_enabled": f.scheduler})
		case "/api/v2/app/setPreferences":
			if strings.Contains(r.FormValue("json"), "scheduler_enabled") && !f.stuck {
				f.scheduler = false
			}
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeQbit) set(fn func(*fakeQbit)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

const twoWindows = `[{"name":"Night window","days":[0,1,2,3,4,5,6],"start":"00:00","end":"07:00","u":0,"d":0,"throttle":false},` +
	`{"name":" Late ","days":[4,5],"start":"22:00","end":"00:00","u":100,"d":4000,"throttle":true}]`

func qbitForm(rawURL string, more ...string) url.Values {
	form := url.Values{"name": {"qBittorrent"}, "type": {"qbittorrent"}, "url": {rawURL}, "enabled": {"on"},
		"backup_download_limit": {"500"}, "backup_upload_limit": {"100"}}
	for i := 0; i < len(more); i += 2 {
		form.Set(more[i], more[i+1])
	}
	return form
}

func TestSavingTimeWindows(t *testing.T) {
	app := newApp(t)
	expectRedirect(t, app.post("/configuration/downloaders", qbitForm(app.qbit.URL, "windows", twoWindows, "use_alt_speed", "on")), "/configuration?tab=connections")
	dls, _ := app.db.ListDownloaders()
	got, _ := app.db.DownloaderWindows(dls[0].ID)
	if len(got) != 2 || got[0].Days != schedule.EveryDay || got[0].Throttle || got[0].End != 7*60 ||
		got[1].Name != "Late" || got[1].Days != 1<<time.Friday|1<<time.Saturday || got[1].Start != 22*60 || got[1].End != 0 || got[1].DownloadKBps != 4000 || got[1].UploadKBps != 100 || !got[1].Throttle {
		t.Fatalf("windows = %+v", got)
	}
	if !dls[0].AlternativeSpeed {
		t.Error("alternative speed wasn't saved")
	}

	// The panel gets back what it sent.
	id := fmt.Sprint(dls[0].ID)
	body := app.get("/configuration/downloaders/" + id + "/edit").Body.String()
	for _, want := range []string{`"name":"Night window","days":[0,1,2,3,4,5,6],"start":"00:00","end":"07:00"`, `"days":[4,5],"start":"22:00","end":"00:00","u":100,"d":4000,"throttle":true`, `"Label":"Deluge"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the panel lacks %s", want)
		}
	}

	// Without the field, as with no script, they are kept; empty clears them.
	expectRedirect(t, app.post("/configuration/downloaders", qbitForm(app.qbit.URL, "id", id)), "/configuration?tab=connections")
	if got, _ := app.db.DownloaderWindows(dls[0].ID); len(got) != 2 {
		t.Errorf("a save without the field left %d windows", len(got))
	}
	expectRedirect(t, app.post("/configuration/downloaders", qbitForm(app.qbit.URL, "id", id, "windows", "[]")), "/configuration?tab=connections")
	if got, _ := app.db.DownloaderWindows(dls[0].ID); len(got) != 0 {
		t.Errorf("clearing left %d windows", len(got))
	}
}

// The server keeps the panel's rules: nothing is stored that breaks them.
func TestBadTimeWindowsAreRefused(t *testing.T) {
	app := newApp(t)
	app.htmx = true
	window := func(name, days, start, end string) string {
		return fmt.Sprintf(`{"name":%q,"days":[%s],"start":%q,"end":%q,"u":0,"d":0,"throttle":true}`, name, days, start, end)
	}
	for want, raw := range map[string]string{
		"couldn&#39;t be read":               `{"not":"a list"}`,
		"Give the time window a name":        "[" + window("  ", "0", "01:00", "02:00") + "]",
		"Choose at least one day":            "[" + window("a", "9", "01:00", "02:00") + "]",
		"Pick a start and an end time":       "[" + window("a", "0", "", "02:00") + "]",
		"start and end are the same time":    "[" + window("a", "0", "02:00", "02:00") + "]",
		"Overlaps a on Monday, 1:30 AM–2:00": "[" + window("a", "0", "01:00", "02:00") + "," + window("b", "0", "01:30", "03:00") + "]",
	} {
		rec := app.post("/configuration/downloaders", qbitForm(app.qbit.URL, "windows", raw))
		if body := rec.Body.String(); !strings.Contains(body, want) || rec.Header().Get("HX-Retarget") != "#sheet-error" {
			t.Errorf("%s: got %q", want, body)
		}
	}
	if dls, _ := app.db.ListDownloaders(); len(dls) != 0 {
		t.Errorf("stored %+v", dls)
	}
}

// A downloader's save stores first, then tests: a pass closes the panel, a
// failure leaves it open on what is now stored.
func TestADownloaderIsStoredThenTested(t *testing.T) {
	app := newApp(t)
	app.htmx = true
	qbit := newFakeQbit(t)
	rec := app.post("/configuration/downloaders", qbitForm(qbit.URL, "username", "admin", "password", "wrong", "windows", twoWindows))
	body := rec.Body.String()
	if rec.Header().Get("HX-Retarget") != "#sheet-body" || rec.Header().Get("HX-Trigger") != "" ||
		!strings.Contains(body, `data-state="failed"`) || !strings.Contains(body, `name="id" value="1"`) ||
		!strings.Contains(body, `"connected":false`) || !strings.Contains(body, "Night window") || !strings.Contains(body, `hx-swap-oob="true"`) {
		t.Errorf("after a failed test: %v\n%s", rec.Header(), body)
	}
	dls, _ := app.db.ListDownloaders()
	if len(dls) != 1 {
		t.Fatalf("stored %d downloaders", len(dls))
	}
	// The test and the apply after it send a wrong password once between them.
	time.Sleep(200 * time.Millisecond)
	qbit.set(func(f *fakeQbit) {
		if f.logins != 1 {
			t.Errorf("a wrong password was sent %d times, want 1", f.logins)
		}
	})

	rec = app.post("/configuration/downloaders", qbitForm(qbit.URL, "id", "1", "username", "admin", "password", "right", "windows", twoWindows))
	if rec.Header().Get("HX-Trigger") != "at-sheet-close" {
		t.Errorf("after a passing test: %v", rec.Header())
	}
	if dls, _ := app.db.ListDownloaders(); len(dls) != 1 {
		t.Errorf("the second save made %d downloaders", len(dls))
	}
}

func TestAlternativeSpeedOnlyWhereThereIsOne(t *testing.T) {
	app := newApp(t)
	form := delugeForm(fakeDelugeWebUI(t).URL, "deluge-pass")
	form.Set("use_alt_speed", "on")
	app.post("/configuration/downloaders", form)
	if dls, _ := app.db.ListDownloaders(); len(dls) != 1 || dls[0].AlternativeSpeed {
		t.Errorf("Deluge saved as %+v", dls)
	}
}

func TestTheSchedulerCheck(t *testing.T) {
	app := newApp(t)
	qbit := newFakeQbit(t)
	ask := func(what string, form url.Values) (answer schedulerAnswer) {
		t.Helper()
		rec := app.post("/configuration/downloaders/scheduler/"+what, form)
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %d %q", what, rec.Code, rec.Body)
		}
		return answer
	}
	// A downloader not saved yet, from the form's values.
	form := qbitForm(qbit.URL, "username", "admin", "password", "right")
	if a := ask("check", form); a.State != "off" {
		t.Errorf("off: %+v", a)
	}
	qbit.set(func(f *fakeQbit) { f.scheduler, f.stuck = true, true })
	if a := ask("check", form); a.State != "on" {
		t.Errorf("on: %+v", a)
	}
	if a := ask("off", form); a.State != "failed" {
		t.Errorf("one that stays on: %+v", a)
	}
	qbit.set(func(f *fakeQbit) { f.stuck = false })
	if a := ask("off", form); a.State != "off" {
		t.Errorf("turning it off: %+v", a)
	}
	events, _ := app.db.ListEvents(5)
	if len(events) != 1 || events[0].Message != "turned off qBittorrent's alternative speed schedule from AutoThrottle" {
		t.Errorf("logged %+v", events)
	}
	qbit.set(func(f *fakeQbit) { f.down = true })
	if a := ask("check", form); a.State != "unreachable" || a.Detail == "" || strings.Contains(a.Detail, "right") {
		t.Errorf("unreachable: %+v", a)
	}
	qbit.set(func(f *fakeQbit) { f.down = false })

	// A saved one: a blank password means the saved one, for its own address
	// only, and what is found counts for the Dashboard.
	app.post("/configuration/downloaders", qbitForm(qbit.URL, "username", "admin", "password", "right", "windows", twoWindows))
	qbit.set(func(f *fakeQbit) { f.scheduler = true })
	if a := ask("check", qbitForm(qbit.URL, "id", "1", "username", "admin")); a.State != "on" || !app.sched.State(1).Conflict {
		t.Errorf("saved: %+v, conflict %v", a, app.sched.State(1).Conflict)
	}
	elsewhere := newFakeQbit(t)
	ask("check", qbitForm(elsewhere.URL, "id", "1", "username", "admin"))
	elsewhere.set(func(f *fakeQbit) {
		if f.logins > 1 {
			t.Error("signed in elsewhere more than once")
		}
	})
	if rec := app.post("/configuration/downloaders/scheduler/check", url.Values{"type": {"qbittorrent"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("without a URL: %d", rec.Code)
	}
}

func TestWindowsOnTheDashboardAndConnections(t *testing.T) {
	app := newApp(t)
	qbit := newFakeQbit(t)
	now := time.Now()
	w := schedule.Window{Name: "Now & then", Days: schedule.EveryDay, DownloadKBps: 4000}
	from, to := now.Add(-time.Hour), now.Add(time.Hour)
	w.Start, w.End = from.Hour()*60+from.Minute(), to.Hour()*60+to.Minute()
	if _, err := app.db.CreateMediaServer(db.MediaServer{Name: "Plex", Type: "plex", URL: "http://plex", CredentialEncrypted: "x", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	id, err := app.db.SaveDownloader(db.Downloader{Name: "qBittorrent", Type: "qbittorrent", URL: qbit.URL, Enabled: true}, []schedule.Window{w})
	if err != nil {
		t.Fatal(err)
	}
	until := schedule.Clock(w.End)
	resolved := func(want func(scheduler.DownloaderState) bool) {
		t.Helper()
		app.sched.ResolveAsync()
		for start := time.Now(); !want(app.sched.State(id)); time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > 3*time.Second {
				t.Fatalf("state = %+v", app.sched.State(id))
			}
		}
	}
	has := func(path string, wants ...string) {
		t.Helper()
		body := app.get(path).Body.String()
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", path, want)
			}
		}
	}

	resolved(func(s scheduler.DownloaderState) bool { return s.Window != "" })
	has("/", `data-border="schedule"`, `data-tone="schedule"`, "qBittorrent is on its Now &amp; then until "+until+".",
		`at-badge--schedule">Now &amp; then<`, "Until "+until+", then Default rates")
	has("/configuration/connections/status", `data-label="Now &amp; then"`, `data-caution="false"`)
	has("/logs", `at-logrow-tag--window">Now &amp; then<`)

	qbit.set(func(f *fakeQbit) { f.scheduler = true })
	dl, _ := app.db.GetDownloader(id)
	if on, err := app.sched.CheckScheduler(t.Context(), dl); err != nil || !on {
		t.Fatal(on, err)
	}
	resolved(func(s scheduler.DownloaderState) bool { return s.Conflict && s.Window == "" })
	has("/", `data-border="good"`, "qBittorrent&#39;s schedule isn&#39;t being applied.", `data-state="conflict"`, "Schedule not applied",
		fmt.Sprintf(`href="/configuration?tab=downloaders&amp;edit=%d"`, id))
	has("/configuration/connections/status", `data-caution="true"`, "own scheduler is on. Select Edit to fix it.")
	has(fmt.Sprintf("/configuration/downloaders/%d/edit", id), `"conflict":true`)
}

func TestWindowRules(t *testing.T) {
	now := time.Date(2026, 12, 25, 20, 0, 0, 0, time.Local) // a Friday
	at := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, time.Local) }
	for want, state := range map[string]scheduler.DownloaderState{
		"":                                  {},
		"Night starts at 12:00 AM":          {Next: "Night", NextAt: at(26, 0)},
		"Work starts Monday at 9:00 AM":     {Next: "Work", NextAt: at(28, 9)},
		"Until 7:00 AM, then Default rates": {Window: "Night", Until: at(26, 7), Then: "Default rates"},
		"Until 7:00 AM, then Morning":       {Window: "Night", Until: at(26, 7), Then: "Morning"},
		"Not throttling while Plex plays, until 7:00 AM": {Window: "Night", Until: at(26, 7), Suppressed: "Plex"},
	} {
		if got := windowRule(state, now); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if clients.SchedulerCopyFor("nope").Label != "" {
		t.Error("an unknown type has wording")
	}
}

// Every type of download client can be stored, and the form offers it.
func TestEveryDownloaderTypeIsOffered(t *testing.T) {
	app := newApp(t)
	form := app.get("/configuration/downloaders/new")
	for _, d := range clients.Downloaders() {
		if _, err := app.db.SaveDownloader(db.Downloader{Name: d.Label, Type: d.Type, URL: "http://127.0.0.1:1"}, nil); err != nil {
			t.Errorf("%s can't be stored: %v", d.Type, err)
		}
		expectBody(t, form, fmt.Sprintf(`<option value="%s"`, d.Type))
	}
}
