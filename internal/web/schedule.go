package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/credential"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/schedule"
	"github.com/JaiMistry/autothrottle/internal/scheduler"
)

// windowForm is a time window as the edit panel holds it, in the form's
// hidden "windows" field. static/js/schedule.js reads and writes it.
type windowForm struct {
	Name string `json:"name"`
	Days []int  `json:"days"` // Monday is 0
	// Start and End are "23:00".
	Start    string `json:"start"`
	End      string `json:"end"`
	Upload   int64  `json:"u"`
	Download int64  `json:"d"`
	Throttle bool   `json:"throttle"`
}

const maxWindows = 100

// parseWindows reads and checks the panel's time windows. problem says
// what is wrong with them, for the panel to show.
func parseWindows(raw string) (windows []schedule.Window, problem string) {
	var forms []windowForm
	if err := json.Unmarshal([]byte(raw), &forms); err != nil || len(forms) > maxWindows {
		return nil, "The time windows couldn't be read. Reload the page and try again."
	}
	for _, f := range forms {
		w := schedule.Window{
			Name: strings.TrimSpace(f.Name), Start: minutesOf(f.Start), End: minutesOf(f.End),
			UploadKBps: f.Upload, DownloadKBps: f.Download, Throttle: f.Throttle,
		}
		for _, d := range f.Days {
			if d >= 0 && d < len(schedule.Week) {
				w.Days |= 1 << schedule.Week[d]
			}
		}
		if problem := schedule.Problem(w, windows); problem != "" {
			return nil, problem
		}
		windows = append(windows, w)
	}
	return windows, ""
}

// minutesOf reads "23:00" as minutes after midnight, -1 if it isn't a time.
func minutesOf(clock string) int {
	t, err := time.Parse("15:04", clock)
	if err != nil {
		return -1
	}
	return t.Hour()*60 + t.Minute()
}

func windowForms(windows []schedule.Window) []windowForm {
	out := make([]windowForm, 0, len(windows))
	for _, w := range windows {
		f := windowForm{
			Name: w.Name, Days: []int{}, Start: fmt.Sprintf("%02d:%02d", w.Start/60, w.Start%60), End: fmt.Sprintf("%02d:%02d", w.End/60, w.End%60),
			Upload: w.UploadKBps, Download: w.DownloadKBps, Throttle: w.Throttle,
		}
		for i, day := range schedule.Week {
			if w.Days.Has(day) {
				f.Days = append(f.Days, i)
			}
		}
		out = append(out, f)
	}
	return out
}

// schedulePanel is what the edit panel's Schedule section starts from.
type schedulePanel struct {
	Windows []windowForm `json:"windows"`
	// Connected: AutoThrottle is reaching the downloader as it is saved.
	Connected bool                             `json:"connected"`
	Conflict  bool                             `json:"conflict"`
	Clients   map[string]clients.SchedulerCopy `json:"clients"`
}

func (s *Server) schedulePanel(id int64) schedulePanel {
	p := schedulePanel{Windows: []windowForm{}, Clients: map[string]clients.SchedulerCopy{}}
	for _, t := range []string{"qbittorrent", "transmission", "deluge"} {
		p.Clients[t] = clients.SchedulerCopyFor(t)
	}
	if id == 0 {
		return p
	}
	windows, err := s.db.DownloaderWindows(id)
	if err != nil {
		slog.Error("loading time windows", "error", err)
	}
	state := s.scheduler.State(id)
	p.Windows, p.Conflict = windowForms(windows), state.Conflict
	p.Connected = state.Known && state.Failure == ""
	return p
}

// formDownloader is the downloader the edit panel describes right now,
// saved or not, for asking it about its own scheduler.
func (s *Server) formDownloader(r *http.Request) (db.Downloader, error) {
	dl := db.Downloader{Type: r.FormValue("type"), URL: strings.TrimSpace(r.FormValue("url"))}
	if dl.URL == "" || !clients.SupportedDownloaderType(dl.Type) {
		return dl, errors.New("a URL and a supported type are required")
	}
	dl.ID, _ = strconv.ParseInt(r.FormValue("id"), 10, 64)
	username, password := strings.TrimSpace(r.FormValue("username")), r.FormValue("password")
	if !clients.DownloaderUsesUsername(dl.Type) {
		username = ""
	}
	if password == "" {
		if _, ok := s.storedDownloaderCredential(r, dl.URL, username); ok {
			stored, err := s.db.GetDownloader(dl.ID)
			dl.CredentialEncrypted = stored.CredentialEncrypted
			return dl, err
		}
	}
	if username != "" || password != "" {
		encrypted, err := credential.Encrypt(s.encryptionKey, username, password)
		if err != nil {
			return dl, err
		}
		dl.CredentialEncrypted = sql.NullString{String: encrypted, Valid: true}
	}
	return dl, nil
}

// schedulerAnswer is what the panel is told about a client's own scheduler.
type schedulerAnswer struct {
	State  string `json:"state"` // on | off | unreachable | failed
	Detail string `json:"detail,omitempty"`
}

// checkScheduler answers whether the client's own scheduler is on.
func (s *Server) checkScheduler(w http.ResponseWriter, r *http.Request) {
	s.askScheduler(w, r, func(ctx context.Context, dl db.Downloader) schedulerAnswer {
		on, err := s.scheduler.CheckScheduler(ctx, dl)
		switch {
		case err != nil:
			return schedulerAnswer{State: "unreachable", Detail: clients.Redact(err).Error()}
		case on:
			return schedulerAnswer{State: "on"}
		}
		return schedulerAnswer{State: "off"}
	})
}

// turnOffScheduler is "Turn it off for me".
func (s *Server) turnOffScheduler(w http.ResponseWriter, r *http.Request) {
	s.askScheduler(w, r, func(ctx context.Context, dl db.Downloader) schedulerAnswer {
		if err := s.scheduler.TurnOffScheduler(ctx, dl); err != nil {
			slog.Warn("turning off a client's own scheduler", "type", dl.Type, "error", clients.Redact(err))
			return schedulerAnswer{State: "failed", Detail: clients.Redact(err).Error()}
		}
		return schedulerAnswer{State: "off"}
	})
}

func (s *Server) askScheduler(w http.ResponseWriter, r *http.Request, ask func(context.Context, db.Downloader) schedulerAnswer) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	dl, err := s.formDownloader(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Longer than the server's write timeout, as for a connection test.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(testConnectionTimeout + probeWriteMargin))
	ctx, cancel := context.WithTimeout(r.Context(), testConnectionTimeout)
	defer cancel()
	started := time.Now()
	answer := ask(ctx, dl)
	// Held back like a test, so a check reads as having run.
	if elapsed := time.Since(started); elapsed < minTestDuration {
		time.Sleep(minTestDuration - elapsed)
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		slog.Debug("writing a scheduler answer", "error", err)
	}
}

// --- how the Dashboard and the Connections table tell it ---

// clockTime is a moment as the page shows it: "7:00 AM".
func clockTime(t time.Time) string { return t.In(time.Local).Format("3:04 PM") }

// windowRule is a downloader's reason line for its time windows, "" when
// it has nothing to say.
func windowRule(state scheduler.DownloaderState, now time.Time) string {
	switch {
	case state.Window != "" && state.Suppressed != "":
		return fmt.Sprintf("Not throttling while %s plays, until %s", state.Suppressed, clockTime(state.Until))
	case state.Window != "":
		return fmt.Sprintf("Until %s, then %s", clockTime(state.Until), state.Then)
	case state.Next != "":
		// A clock time alone means the coming one.
		if state.NextAt.Sub(now) >= 24*time.Hour {
			return fmt.Sprintf("%s starts %s at %s", state.Next, state.NextAt.In(time.Local).Format("Monday"), clockTime(state.NextAt))
		}
		return fmt.Sprintf("%s starts at %s", state.Next, clockTime(state.NextAt))
	}
	return ""
}
