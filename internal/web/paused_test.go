package web

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// While disabled, every page carries the banner; the Dashboard drops its
// own pause alert and button.
func TestPausedBanner(t *testing.T) {
	app := newApp(t)
	app.mediaServer("JF", "jellyfin", "http://jf.lan")
	app.downloader("qBit")

	for _, path := range []string{"/", "/configuration", "/logs"} {
		if strings.Contains(app.get(path).Body.String(), `class="at-paused"`) {
			t.Errorf("%s shows the banner while throttling", path)
		}
	}
	expectBody(t, app.get("/"), ">Disable throttling<")

	expectStatus(t, app.post("/pause-toggle", nil), http.StatusSeeOther)
	since := regexp.MustCompile(`<b>Throttling disabled</b> since \d{1,2}:\d{2} [AP]M\. Download clients restored to default speeds\.`)
	for _, path := range []string{"/", "/configuration", "/logs", "/paused-banner"} {
		body := app.get(path).Body.String()
		if !since.MatchString(body) || !strings.Contains(body, `role="status"`) || !strings.Contains(body, ">Resume throttling<") {
			t.Errorf("%s has no banner while disabled", path)
		}
	}
	dash := app.get("/").Body.String()
	if strings.Contains(dash, "Throttling is off") || strings.Contains(dash, ">Disable throttling<") {
		t.Error("the Dashboard kept its own pause alert or button")
	}
	if strings.Count(dash, ">Resume throttling<") != 1 {
		t.Error("Resume appears other than once, on the banner")
	}
	if !strings.Contains(dash, `data-tone="warn"`) || !strings.Contains(dash, "Throttling disabled") {
		t.Error("the status pill does not read Throttling disabled in warn")
	}
	if !strings.Contains(dash, `<rect x="6.5" y="6.5" width="11" height="11" rx="2" fill="currentColor"/>`) {
		t.Error("the paused pill does not carry the filled-square glyph")
	}

	rec := app.postFrom("http://example.com/logs?level=warn", "/pause-toggle")
	expectRedirect(t, rec, "/logs?level=warn")
	if app.sched.Paused() {
		t.Fatal("Resume did not resume")
	}
	if strings.Contains(app.get("/logs").Body.String(), `class="at-paused"`) {
		t.Error("the banner outlived the pause")
	}
	app.post("/pause-toggle", nil)
	expectRedirect(t, app.postFrom("https://evil.example/x", "/pause-toggle"), "/")
}

// The banner takes an end time, shows it, and can drop it.
func TestPauseUntil(t *testing.T) {
	app := newApp(t)
	app.mediaServer("JF", "jellyfin", "http://jf.lan")
	app.downloader("qBit")
	app.post("/pause-toggle", url.Values{"paused": {"true"}})
	expectBody(t, app.get("/logs"), ">Set end time<")

	soon := time.Now().Add(2 * time.Minute)
	expectStatus(t, app.post("/pause-until", url.Values{"until": {soon.Format("15:04")}}), http.StatusSeeOther)
	want := soon.Format("3:04 PM")
	if soon.YearDay() != time.Now().YearDay() {
		want += " tomorrow"
	}
	for _, part := range []string{"<b>Throttling disabled</b> until " + want + ".", ">Change end time<", `value="` + soon.Format("15:04") + `"`} {
		expectBody(t, app.get("/configuration"), part)
	}

	past := time.Now().Add(-2 * time.Minute)
	app.post("/pause-until", url.Values{"until": {past.Format("15:04")}})
	if left := time.Until(app.sched.PausedUntil()); left < 22*time.Hour || left > 25*time.Hour {
		t.Errorf("a time that has passed today comes in %v, not tomorrow", left)
	}
	for _, bad := range []string{"", "soon", "25:00"} {
		expectStatus(t, app.post("/pause-until", url.Values{"until": {bad}}), http.StatusBadRequest)
	}
	app.post("/pause-until", url.Values{"until": {"16:30"}, "never": {"1"}})
	if !app.sched.Paused() || !app.sched.PausedUntil().IsZero() {
		t.Error("No end time did not leave it disabled for good")
	}

	// Resume, pressed just after it came back by itself, leaves it on.
	app.post("/pause-toggle", url.Values{"paused": {"false"}})
	app.post("/pause-toggle", url.Values{"paused": {"false"}})
	if app.sched.Paused() {
		t.Error("a second Resume disabled throttling")
	}
}

func TestNextAt(t *testing.T) {
	was := time.Local
	t.Cleanup(func() { time.Local = was })
	var err error
	if time.Local, err = time.LoadLocation("America/New_York"); err != nil {
		t.Skip(err)
	}
	for _, c := range []struct{ now, want string }{
		{"2026-12-25 14:06", "2026-12-25 16:30"},
		{"2026-12-25 16:30", "2026-12-26 16:30"}, // this very minute
		{"2026-12-31 23:00", "2027-01-01 16:30"},
		{"2027-03-13 20:00", "2027-03-14 16:30"}, // the clocks go forward
	} {
		now, _ := time.ParseInLocation("2006-01-02 15:04", c.now, time.Local)
		if got := nextAt(16, 30, now.UTC()).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("from %s: %s, want %s", c.now, got, c.want)
		}
	}
}

func TestSinceText(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	since := at("2026-12-28 22:31") // a Monday
	for now, want := range map[string]string{
		"2026-12-28 23:59": "10:31 PM",
		"2026-12-29 00:00": "yesterday at 10:31 PM",
		"2026-12-29 23:00": "yesterday at 10:31 PM",
		"2026-12-31 09:00": "Monday at 10:31 PM",
		"2027-01-03 09:00": "Monday at 10:31 PM",
		"2027-01-04 09:00": "December 28 at 10:31 PM", // a Monday again
		"2027-12-28 22:00": "December 28 at 10:31 PM",
		"2027-12-28 23:00": "December 28, 2026 at 10:31 PM",
	} {
		if got := sinceText(since, at(now)); got != want {
			t.Errorf("on %s: %q, want %q", now, got, want)
		}
	}
}
