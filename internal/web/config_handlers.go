package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/JaiMistry/autothrottle/internal/auth"
	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/credential"
	"github.com/JaiMistry/autothrottle/internal/crypto"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/schedule"
)

const testConnectionTimeout = 10 * time.Second

// probeWriteMargin is the time left to write a test's answer once it's done.
const probeWriteMargin = 5 * time.Second

type mediaServerView struct {
	ID                int64
	Name, Type, URL   string
	SkipLocalPlayback bool
	SkipAudioPlayback bool
	Enabled           bool
	HasCredential     bool
	Sessions          int
	Dot               statusDot
}

type downloaderView struct {
	ID              int64
	Name, Type, URL string
	// Username is round-tripped so an edit doesn't blank it; the
	// password never is.
	Username                                 string
	HasCredential                            bool
	DefaultDownloadLimit, DefaultUploadLimit int64
	BackupDownloadLimit, BackupUploadLimit   int64
	AlternativeSpeed                         bool
	Enabled                                  bool
	Dot                                      statusDot
}

// statusDot is the dot before a name in the Connections tables, and
// the two lines of the hover card it opens.
type statusDot struct {
	Tone   string // good | warn | critical | faint
	Label  string
	Detail string
	// Caution draws a caution triangle in the dot's place.
	Caution bool
}

func (s *Server) serverDot(ms db.MediaServer, sessions int) statusDot {
	lost := false
	if s.watchers != nil {
		conn, known := s.watchers.Connection(ms.ID)
		lost = known && !conn.Connected && conn.Unreachable
	}
	switch {
	case !ms.Enabled:
		return statusDot{Tone: "faint", Label: "Disabled", Detail: "Not watched for playback"}
	case s.watchers != nil && !s.watchers.Running(ms.ID):
		return statusDot{Tone: "critical", Label: "Unreachable", Detail: "Unable to connect"}
	case lost && sessions > 0:
		return statusDot{Tone: "critical", Label: "Unreachable", Detail: "Holding the throttle from the last playback seen"}
	case lost:
		return statusDot{Tone: "critical", Label: "Unreachable", Detail: "Unable to connect"}
	case sessions > 0:
		return statusDot{Tone: "good", Label: "Connected", Detail: count(sessions, "active session", "active sessions")}
	default:
		return statusDot{Tone: "good", Label: "Connected", Detail: "No activity detected"}
	}
}

// downloaderDot reads the scheduler's view of one downloader. A failed
// apply reads Unreachable, never Default rates.
func (s *Server) downloaderDot(dl db.Downloader) statusDot {
	switch state := s.scheduler.State(dl.ID); {
	case !dl.Enabled:
		return statusDot{Tone: "faint", Label: "Disabled", Detail: "Excluded from throttling"}
	case state.Failure != "":
		return statusDot{Tone: "critical", Label: "Unreachable", Detail: "Unable to connect"}
	case !state.Known:
		return statusDot{Tone: "faint", Label: "Unknown", Detail: "State not resolved yet"}
	case s.scheduler.Paused():
		return statusDot{Tone: "good", Label: "Default rates", Detail: "Throttling disabled"}
	case state.Throttled:
		return statusDot{Tone: "warn", Label: "Throttled", Detail: state.Cause + " is playing"}
	case state.Conflict:
		return statusDot{Tone: "critical", Caution: true, Label: "Schedule not applied",
			Detail: clients.SchedulerCopyFor(dl.Type).Label + "'s own scheduler is on. Select Edit to fix it."}
	case state.Window != "":
		return statusDot{Tone: "good", Label: state.Window, Detail: windowRule(state, time.Now())}
	default:
		return statusDot{Tone: "good", Label: "Default rates", Detail: "Nothing mapped is playing"}
	}
}

// authSummary states how login is configured. Read-only: there is no
// password change in the browser.
func (s *Server) authSummary() string {
	switch s.auth.Mode() {
	case auth.ModeDisabled:
		return "disabled"
	case auth.ModeEnvironment:
		return "signed in as " + s.auth.Username() + " · credentials from the environment"
	default:
		return "signed in as " + s.auth.Username()
	}
}

func mappingKey(mediaServerID, downloaderID int64) string {
	return strconv.FormatInt(mediaServerID, 10) + ":" + strconv.FormatInt(downloaderID, 10)
}

type configPageData struct {
	pageData
	Tab               string
	MediaServers      []mediaServerView
	Downloaders       []downloaderView
	AuthSummary       string
	AuthTone          string // critical while sign-in is off
	AuthNote          string
	Update            updateView
	MappingOn         map[string]bool
	About             aboutView
	Uptime            string
	EditMediaServerID int64 // 0 means "add" mode
	EditMediaServer   mediaServerView
	EditDownloaderID  int64
	EditDownloader    downloaderView
	FormError         string
	Sheet             string // drawer contents: "server", "downloader", or "" when shut
	OOB               bool   // render the Connections tables for an out-of-band swap
	Toast             string // what just changed, said at the bottom of the page
	Schedule          schedulePanel
	SaveTest          *testResultView // a save's connection test, when it failed
}

func toMediaServerView(ms db.MediaServer) mediaServerView {
	return mediaServerView{
		ID:                ms.ID,
		Name:              ms.Name,
		Type:              ms.Type,
		URL:               ms.URL,
		SkipLocalPlayback: ms.SkipLocalPlayback,
		SkipAudioPlayback: ms.SkipAudioPlayback,
		Enabled:           ms.Enabled,
		HasCredential:     ms.CredentialEncrypted != "",
	}
}

func (s *Server) toDownloaderView(dl db.Downloader) downloaderView {
	username, _, err := credential.Decrypt(s.encryptionKey, dl.CredentialEncrypted.String)
	if err != nil {
		slog.Warn("reading downloader username for the form", "downloader", dl.Name, "error", err)
	}
	return downloaderView{
		Username:             username,
		ID:                   dl.ID,
		Name:                 dl.Name,
		Type:                 dl.Type,
		URL:                  dl.URL,
		HasCredential:        dl.CredentialEncrypted.Valid && dl.CredentialEncrypted.String != "",
		DefaultDownloadLimit: dl.DefaultDownloadLimit,
		DefaultUploadLimit:   dl.DefaultUploadLimit,
		BackupDownloadLimit:  dl.BackupDownloadLimit,
		BackupUploadLimit:    dl.BackupUploadLimit,
		AlternativeSpeed:     dl.AlternativeSpeed,
		Enabled:              dl.Enabled,
	}
}

func (s *Server) buildConfigPageData(r *http.Request, tab string) (configPageData, error) {
	mediaServers, err := s.db.ListMediaServers()
	if err != nil {
		return configPageData{}, err
	}
	downloaders, err := s.db.ListDownloaders()
	if err != nil {
		return configPageData{}, err
	}
	mappings, err := s.db.ListMappings()
	if err != nil {
		return configPageData{}, err
	}

	msViews := make([]mediaServerView, 0, len(mediaServers))
	for _, ms := range mediaServers {
		view := toMediaServerView(ms)
		view.Sessions = s.scheduler.ActiveSessionCount(ms.ID)
		view.Dot = s.serverDot(ms, view.Sessions)
		msViews = append(msViews, view)
	}

	dlViews := make([]downloaderView, 0, len(downloaders))
	for _, dl := range downloaders {
		view := s.toDownloaderView(dl)
		view.Dot = s.downloaderDot(dl)
		dlViews = append(dlViews, view)
	}

	enabled := make(map[string]bool, len(mappings))
	for _, m := range mappings {
		enabled[mappingKey(m.MediaServerID, m.DownloaderID)] = m.Enabled
	}

	return configPageData{
		pageData:     s.page(r, "Configuration", "configuration"),
		Tab:          tab,
		MediaServers: msViews,
		Downloaders:  dlViews,
		MappingOn:    enabled,
		About:        s.aboutView(),
		Uptime:       uptimeSince(s.startedAt),
		AuthSummary:  s.authSummary(),
		AuthTone:     tone(s.auth.Mode() == auth.ModeDisabled, "critical", ""),
		AuthNote:     authNote(runtime.GOOS),
		Update:       idleUpdate(),
	}, nil
}

func (s *Server) renderConfigError(w http.ResponseWriter, r *http.Request, message string) {
	// From the drawer, the error lands above the form and leaves it as it was.
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Retarget", "#sheet-error")
		w.Header().Set("HX-Reswap", "innerHTML")
		s.renderFragment(w, "configuration", "sheeterror", message)
		return
	}
	data, err := s.buildConfigPageData(r, "connections")
	if err != nil {
		slog.Error("building configuration page after form error", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data.FormError = message
	w.WriteHeader(http.StatusUnprocessableEntity)
	s.render(w, "configuration", data)
}

func (s *Server) configurationPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tab := q.Get("tab")
	// The old media-servers and downloaders tabs, edit links included,
	// land on Connections.
	var sheet string
	switch tab {
	case "media-servers":
		sheet = "server"
	case "downloaders":
		sheet = "downloader"
	}
	if tab == "" || sheet != "" {
		tab = "connections"
	}

	data, err := s.buildConfigPageData(r, tab)
	if err != nil {
		slog.Error("building configuration page", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if id, err := strconv.ParseInt(q.Get("edit"), 10, 64); err == nil && sheet != "" {
		if !s.fillSheet(&data, sheet, id) {
			data.Sheet = ""
		}
	}
	s.render(w, "configuration", data)
}

// fillSheet loads the drawer's form: blank for an id of 0, otherwise the
// entry being edited. It reports false when there is no such entry.
func (s *Server) fillSheet(data *configPageData, sheet string, id int64) bool {
	data.Sheet = sheet
	// New entries start enabled, and named after their default type.
	data.EditMediaServer = mediaServerView{Name: "Plex", Enabled: true}
	first := clients.Downloaders()[0]
	data.EditDownloader = downloaderView{Name: first.Label, Type: first.Type, Enabled: true}
	if sheet == "downloader" {
		data.Schedule = s.schedulePanel(id)
	}
	if id == 0 {
		return true
	}
	switch sheet {
	case "server":
		ms, err := s.db.GetMediaServer(id)
		if err != nil {
			return false
		}
		data.EditMediaServerID, data.EditMediaServer = ms.ID, toMediaServerView(ms)
	case "downloader":
		dl, err := s.db.GetDownloader(id)
		if err != nil {
			return false
		}
		data.EditDownloaderID, data.EditDownloader = dl.ID, s.toDownloaderView(dl)
	}
	return true
}

// sheetForm serves the drawer's add or edit form on its own.
func (s *Server) sheetForm(sheet string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var id int64
		if raw := r.PathValue("id"); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				http.Error(w, "bad id", http.StatusBadRequest)
				return
			}
			id = parsed
		}
		data := configPageData{pageData: s.page(r, "Configuration", "configuration")}
		if !s.fillSheet(&data, sheet, id) {
			http.NotFound(w, r)
			return
		}
		s.renderFragment(w, "configuration", "sheetbody", data)
	}
}

// connectionStatus serves the Connections tables' dots and session
// counts, for the page to merge in place.
func (s *Server) connectionStatus(w http.ResponseWriter, r *http.Request) {
	data, err := s.buildConfigPageData(r, "connections")
	if err != nil {
		slog.Error("building connection status", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.renderFragment(w, "configuration", "connectionstatus", data)
}

// connectionChanged answers a save or delete that worked. From the drawer,
// the tables are swapped out of band, the drawer told to close and toast
// shown; a plain post is redirected.
func (s *Server) connectionChanged(w http.ResponseWriter, r *http.Request, toast string) {
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/configuration?tab=connections", http.StatusSeeOther)
		return
	}
	data, err := s.buildConfigPageData(r, "connections")
	if err != nil {
		slog.Error("rebuilding connections after a change", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data.OOB, data.Toast = true, toast
	w.Header().Set("HX-Trigger", "at-sheet-close")
	w.Header().Set("HX-Reswap", "none")
	s.renderFragment(w, "configuration", "connections", data)
}

func savedToast(name string, added bool) string {
	if added {
		return name + " added"
	}
	return name + " saved"
}

// deletedToast is empty for an entry that was already gone.
func deletedToast(name string) string {
	if name == "" {
		return ""
	}
	return name + " deleted"
}

// parseRate reads a rate field in KB/s. Blank is 0, unlimited; anything
// but a whole number from 0 up is refused, not saved as unlimited.
func parseRate(r *http.Request, name string) (int64, bool) {
	v := strings.TrimSpace(r.FormValue(name))
	if v == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// --- media servers ---

// mediaServerCredential picks the credential the user actually filled in.
// Each credential style has its own field, and hidden panes stay in the
// DOM, so a shared name would let a blank field beat the filled one.
func mediaServerCredential(r *http.Request, msType string) string {
	if msType != "plex" {
		return r.FormValue("api_token")
	}
	if pasted := r.FormValue("token"); pasted != "" {
		return pasted
	}
	return r.FormValue("plex_token")
}

func (s *Server) saveMediaServer(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	msType := r.FormValue("type")
	rawURL := strings.TrimSpace(r.FormValue("url"))
	token := mediaServerCredential(r, msType)
	skipLocal := r.FormValue("skip_local_playback") == "on"
	skipAudio := r.FormValue("skip_audio_playback") == "on"
	enabled := r.FormValue("enabled") == "on"

	if name == "" || rawURL == "" || !clients.SupportedMediaServerType(msType) {
		s.renderConfigError(w, r, "Name, URL, and a supported type are required.")
		return
	}

	var id int64
	if idStr := r.FormValue("id"); idStr != "" {
		parsed, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		id = parsed
	}

	if clash := s.duplicateMediaServer(r.Context(), id, msType, name, rawURL); clash != "" {
		s.renderConfigError(w, r, clash)
		return
	}

	credentialEncrypted := ""
	if id != 0 {
		existing, err := s.db.GetMediaServer(id)
		if err != nil {
			slog.Error("loading media server for update", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		credentialEncrypted = existing.CredentialEncrypted
		if token == "" && credentialEncrypted != "" && !sameOrigin(existing.URL, rawURL) {
			s.renderConfigError(w, r, "Enter the token again for the new address. A saved token is only ever sent to the address it was saved for.")
			return
		}
	}
	if token != "" {
		encrypted, err := crypto.Encrypt(s.encryptionKey, token)
		if err != nil {
			slog.Error("encrypting media server token", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		credentialEncrypted = encrypted
	}
	if credentialEncrypted == "" {
		s.renderConfigError(w, r, "A token is required.")
		return
	}

	ms := db.MediaServer{
		ID:                  id,
		Name:                name,
		Type:                msType,
		URL:                 rawURL,
		CredentialEncrypted: credentialEncrypted,
		SkipLocalPlayback:   skipLocal,
		SkipAudioPlayback:   skipAudio,
		Enabled:             enabled,
	}

	var err error
	if id == 0 {
		var newID int64
		newID, err = s.db.CreateMediaServer(ms)
		if err == nil {
			// Not fatal: the server was created.
			if seedErr := s.db.EnableMappingsForMediaServer(newID); seedErr != nil {
				slog.Error("seeding mappings for new media server", "error", seedErr)
			}
		}
	} else {
		err = s.db.UpdateMediaServer(ms)
	}
	if err != nil {
		slog.Error("saving media server", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.applyConfigChange(true)
	s.connectionChanged(w, r, savedToast(name, id == 0))
}

func (s *Server) deleteMediaServer(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	ms, _ := s.db.GetMediaServer(id) // for its name
	if err := s.db.DeleteMediaServer(id); err != nil {
		slog.Error("deleting media server", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.applyConfigChange(true)
	s.connectionChanged(w, r, deletedToast(ms.Name))
}

// storedMediaServerCredential returns the saved credential of the server
// being edited, only while the form keeps the address it was saved for:
// otherwise anyone signed in could read it out by pointing the address at
// their own machine and pressing Test.
func (s *Server) storedMediaServerCredential(r *http.Request, rawURL string) (string, bool) {
	idStr := r.FormValue("id")
	if idStr == "" {
		return "", false
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return "", false
	}
	ms, err := s.db.GetMediaServer(id)
	if err != nil || ms.CredentialEncrypted == "" || !sameOrigin(ms.URL, rawURL) {
		return "", false
	}
	token, err := crypto.Decrypt(s.encryptionKey, ms.CredentialEncrypted)
	if err != nil {
		return "", false
	}
	return token, true
}

// downloaderLogin is the login in a downloader's form, without a username
// for a type that has none.
func downloaderLogin(r *http.Request, dlType string) (username, password string) {
	if clients.DownloaderUsesUsername(dlType) {
		username = strings.TrimSpace(r.FormValue("username"))
	}
	return username, r.FormValue("password")
}

// storedDownloaderCredential is the same for a downloader: its saved
// password, when the form keeps the saved username and address.
func (s *Server) storedDownloaderCredential(r *http.Request, rawURL, username string) (string, bool) {
	id, err := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if err != nil {
		return "", false
	}
	dl, err := s.db.GetDownloader(id)
	if err != nil || !dl.CredentialEncrypted.Valid || !sameOrigin(dl.URL, rawURL) {
		return "", false
	}
	storedUser, password, err := credential.Decrypt(s.encryptionKey, dl.CredentialEncrypted.String)
	if err != nil || storedUser != username || password == "" {
		return "", false
	}
	return password, true
}

// sameOrigin reports whether two URLs share scheme, host and port, so a
// credential saved for one may be sent to the other. The path may differ.
func sameOrigin(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) &&
		strings.EqualFold(ua.Hostname(), ub.Hostname()) &&
		port(ua) == port(ub)
}

// probe runs one connection test and writes its result.
func (s *Server) probe(w http.ResponseWriter, r *http.Request, kind probeKind, target, okMessage string, test func(context.Context) error) {
	s.writeTestResult(w, s.runProbe(w, r, kind, target, okMessage, test))
}

func (s *Server) runProbe(w http.ResponseWriter, r *http.Request, kind probeKind, target, okMessage string, test func(context.Context) error) testResult {
	// The server's write timeout runs from the request's start and is no
	// longer than a test may take, so a slow test's answer would be cut off.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(testConnectionTimeout + probeWriteMargin))
	ctx, cancel := context.WithTimeout(r.Context(), testConnectionTimeout)
	defer cancel()
	started := time.Now()
	err := test(ctx)
	if caveat := (*clients.Caveat)(nil); errors.As(err, &caveat) {
		return testResult{OK: true, Target: target, Message: okMessage, Hint: caveat.Note, Elapsed: time.Since(started)}
	}
	if err != nil {
		elapsed := time.Since(started)
		field, hint := classifyProbeError(kind, err, elapsed)
		return testResult{Target: target, Message: clients.Redact(err).Error(), Fields: field, Hint: hint, Elapsed: elapsed}
	}
	return testResult{OK: true, Target: target, Message: okMessage, Elapsed: time.Since(started)}
}

func (s *Server) testMediaServerForm(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.writeTestResult(w, testResult{Message: "bad form data"})
		return
	}
	msType := r.FormValue("type")
	name := strings.TrimSpace(r.FormValue("name"))
	rawURL := strings.TrimSpace(r.FormValue("url"))
	token := mediaServerCredential(r, msType)
	// Editing: a blank credential means the stored one.
	if token == "" {
		if stored, ok := s.storedMediaServerCredential(r, rawURL); ok {
			token = stored
		}
	}
	if fields, hint := missingRequired(name, rawURL, token, true); fields != nil {
		s.writeTestResult(w, testResult{Message: "Nothing to test", Fields: fields, Hint: hint})
		return
	}
	if !clients.SupportedMediaServerType(msType) {
		s.writeTestResult(w, testResult{Message: "choose a supported media server type first"})
		return
	}
	s.probe(w, r, probeServer, rawURL, "Successfully connected.", func(ctx context.Context) error {
		return clients.TestMediaServer(ctx, msType, rawURL, token)
	})
}

func (s *Server) testMediaServerByID(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.writeTestResult(w, testResult{Message: "bad id"})
		return
	}
	ms, err := s.db.GetMediaServer(id)
	if err != nil {
		s.writeTestResult(w, testResult{Message: "media server not found"})
		return
	}
	token, err := crypto.Decrypt(s.encryptionKey, ms.CredentialEncrypted)
	if err != nil {
		s.writeTestResult(w, testResult{Message: "stored credential could not be decrypted", Fields: []string{fieldCredential}, Hint: "Re-enter the token and save the server again."})
		return
	}
	s.probe(w, r, probeServer, ms.URL, "Successfully connected.", func(ctx context.Context) error {
		return clients.TestMediaServer(ctx, ms.Type, ms.URL, token)
	})
}

// --- downloaders ---

func (s *Server) saveDownloader(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	dlType := r.FormValue("type")
	rawURL := strings.TrimSpace(r.FormValue("url"))
	username, password := downloaderLogin(r, dlType)
	enabled := r.FormValue("enabled") == "on"

	if name == "" || rawURL == "" || !clients.SupportedDownloaderType(dlType) {
		s.renderConfigError(w, r, "Name, URL, and a supported type are required.")
		return
	}

	var id int64
	if idStr := r.FormValue("id"); idStr != "" {
		parsed, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		id = parsed
	}

	if clash := s.duplicateDownloader(id, name, rawURL); clash != "" {
		s.renderConfigError(w, r, clash)
		return
	}

	credentialEncrypted := sql.NullString{}
	var windows []schedule.Window
	if id != 0 {
		existing, err := s.db.GetDownloader(id)
		if err != nil {
			slog.Error("loading downloader for update", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		credentialEncrypted = existing.CredentialEncrypted
		if windows, err = s.db.DownloaderWindows(id); err != nil {
			slog.Error("loading time windows for update", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	switch {
	case r.FormValue("clear_credentials") == "on":
		credentialEncrypted = sql.NullString{}
	case password != "":
		if username == "" && clients.DownloaderUsesUsername(dlType) {
			s.renderConfigError(w, r, "Enter the username that goes with the password.")
			return
		}
		encrypted, err := credential.Encrypt(s.encryptionKey, username, password)
		if err != nil {
			slog.Error("encrypting downloader credential", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		credentialEncrypted = sql.NullString{String: encrypted, Valid: true}
	case credentialEncrypted.Valid:
		// A blank password keeps the saved one, for the saved username
		// and address only.
		if _, ok := s.storedDownloaderCredential(r, rawURL, username); !ok {
			s.renderConfigError(w, r, "Enter the password again. A saved password is only ever used with the username and address it was saved for.")
			return
		}
	case username != "":
		s.renderConfigError(w, r, "Enter the password that goes with the username.")
		return
	}

	var rates [4]int64
	for i, field := range []string{"default_download_limit", "default_upload_limit", "backup_download_limit", "backup_upload_limit"} {
		n, ok := parseRate(r, field)
		if !ok {
			s.renderConfigError(w, r, "Rates are whole numbers of KB/s, 0 or more. 0 means unlimited.")
			return
		}
		rates[i] = n
	}

	// Without the field (no script to fill it in), what is saved stands.
	if raw := r.FormValue("windows"); raw != "" {
		var problem string
		if windows, problem = parseWindows(raw); problem != "" {
			s.renderConfigError(w, r, problem)
			return
		}
	}

	dl := db.Downloader{
		ID:                   id,
		Name:                 name,
		Type:                 dlType,
		URL:                  rawURL,
		CredentialEncrypted:  credentialEncrypted,
		DefaultDownloadLimit: rates[0],
		DefaultUploadLimit:   rates[1],
		BackupDownloadLimit:  rates[2],
		BackupUploadLimit:    rates[3],
		AlternativeSpeed:     r.FormValue("use_alt_speed") == "on" && clients.AlternativeSpeederFor(dlType) != nil,
		Enabled:              enabled,
	}

	savedID, err := s.db.SaveDownloader(dl, windows)
	if err != nil {
		slog.Error("saving downloader", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if id == 0 {
		if err := s.db.EnableMappingsForDownloader(savedID); err != nil {
			slog.Error("seeding mappings for new downloader", "error", err)
		}
	}
	if r.Header.Get("HX-Request") != "true" {
		s.applyConfigChange(false)
		s.connectionChanged(w, r, savedToast(name, id == 0))
		return
	}

	// It is stored either way, and tested before anything is applied, so a
	// wrong password reaches the client once, not once for each.
	result := s.runProbe(w, r, downloaderProbe(dlType), rawURL, "Successfully connected.", func(ctx context.Context) error {
		username, password, err := credential.Decrypt(s.encryptionKey, credentialEncrypted.String)
		if err != nil {
			return err
		}
		return clients.TestDownloader(ctx, dlType, rawURL, username, password)
	})
	s.applyConfigChange(false)
	if result.OK {
		s.connectionChanged(w, r, savedToast(name, id == 0))
		return
	}
	s.savedUnreachable(w, r, savedID, result)
}

// savedUnreachable answers a save whose connection test failed: the panel
// stays open on what is now stored, with the result under its buttons.
func (s *Server) savedUnreachable(w http.ResponseWriter, r *http.Request, id int64, result testResult) {
	data, err := s.buildConfigPageData(r, "connections")
	if err != nil || !s.fillSheet(&data, "downloader", id) {
		slog.Error("rebuilding the panel after save", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	view := result.view()
	data.SaveTest, data.OOB = &view, true
	// The state it had was with its old details.
	data.Schedule.Connected = false
	w.Header().Set("HX-Retarget", "#sheet-body")
	w.Header().Set("HX-Reswap", "innerHTML")
	s.renderFragment(w, "configuration", "savedunreachable", data)
}

func (s *Server) deleteDownloader(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	dl, _ := s.db.GetDownloader(id) // for its name
	if err := s.db.DeleteDownloader(id); err != nil {
		slog.Error("deleting downloader", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.applyConfigChange(false)
	s.connectionChanged(w, r, deletedToast(dl.Name))
}

func (s *Server) testDownloaderForm(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.writeTestResult(w, testResult{Message: "bad form data"})
		return
	}
	dlType := r.FormValue("type")
	name := strings.TrimSpace(r.FormValue("name"))
	rawURL := strings.TrimSpace(r.FormValue("url"))
	// Credentials are optional: a WebUI may have authentication off.
	if fields, hint := missingRequired(name, rawURL, "", false); fields != nil {
		s.writeTestResult(w, testResult{Message: "Nothing to test", Fields: fields, Hint: hint})
		return
	}
	if !clients.SupportedDownloaderType(dlType) {
		s.writeTestResult(w, testResult{Message: "choose a supported downloader type first"})
		return
	}
	username, password := downloaderLogin(r, dlType)
	// Editing: a blank password means the saved one, for the saved
	// username and address only.
	if password == "" {
		if stored, ok := s.storedDownloaderCredential(r, rawURL, username); ok {
			password = stored
		}
	}

	s.probe(w, r, downloaderProbe(dlType), rawURL, "Successfully connected.", func(ctx context.Context) error {
		if err := clients.TestDownloader(ctx, dlType, rawURL, username, password); err != nil {
			return err
		}
		// A failing saved downloader is reachable again: re-apply now.
		if id, err := strconv.ParseInt(r.FormValue("id"), 10, 64); err == nil {
			s.scheduler.RetryIfFailing(id)
		}
		return nil
	})
}

func (s *Server) testDownloaderByID(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.writeTestResult(w, testResult{Message: "bad id"})
		return
	}
	dl, err := s.db.GetDownloader(id)
	if err != nil {
		s.writeTestResult(w, testResult{Message: "downloader not found"})
		return
	}

	username, password, err := credential.Decrypt(s.encryptionKey, dl.CredentialEncrypted.String)
	if err != nil {
		s.writeTestResult(w, testResult{Message: "stored credential could not be read", Fields: []string{fieldCredential}, Hint: "Re-enter the password and save the client again."})
		return
	}

	s.probe(w, r, downloaderProbe(dl.Type), dl.URL, "Successfully connected.", func(ctx context.Context) error {
		if err := clients.TestDownloader(ctx, dl.Type, dl.URL, username, password); err != nil {
			return err
		}
		s.scheduler.RetryIfFailing(dl.ID)
		return nil
	})
}

// --- mappings ---

// setMapping turns one cell of the mappings matrix on or off, addressed
// by pair since a cell has no id until first ticked.
func (s *Server) setMapping(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	serverID, err1 := strconv.ParseInt(r.FormValue("media_server_id"), 10, 64)
	downloaderID, err2 := strconv.ParseInt(r.FormValue("downloader_id"), 10, 64)
	if err1 != nil || err2 != nil {
		http.Error(w, "bad ids", http.StatusBadRequest)
		return
	}
	enabled := r.FormValue("enabled") == "on" || r.FormValue("enabled") == "1"

	if err := s.db.SetMappingForPair(serverID, downloaderID, enabled); err != nil {
		slog.Error("setting mapping", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.applyConfigChange(false)

	// Re-render rather than 204: HTMX ignores an empty response, and the
	// cell would keep its old label.
	if r.Header.Get("HX-Request") == "true" {
		data, err := s.buildConfigPageData(r, "mappings")
		if err != nil {
			slog.Error("rebuilding mappings after toggle", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		s.renderFragment(w, "configuration", "mappingmatrix", data)
		return
	}
	http.Redirect(w, r, "/configuration?tab=mappings", http.StatusSeeOther)
}

// --- shared ---

// applyConfigChange makes a saved change take effect now: media-server
// changes reconcile the watchers, and every change re-resolves throttle
// state, asynchronously so a slow downloader can't stall the response.
func (s *Server) applyConfigChange(mediaServersChanged bool) {
	if mediaServersChanged && s.watchers != nil {
		s.watchers.Reconcile()
	}
	s.scheduler.ResolveAsync()
}

// testResultView is the shape the testresult template renders.
type testResultView struct {
	State       string
	Tone        string
	Icon        string
	Label       string
	Target      string
	Elapsed     string
	Detail      string
	Hint        string
	Fields      []string
	Dismissable bool
}

// minTestDuration holds a fast reply back briefly, so a LAN answer in
// milliseconds still reads as a test having run. The time shown is real.
const minTestDuration = 550 * time.Millisecond

// testSeconds is how a connection test's duration reads: 10.0s.
func testSeconds(d time.Duration) string {
	return fmt.Sprintf("%.1fs", d.Seconds())
}

// testResult is one probe's outcome, in the shape the card renders.
type testResult struct {
	OK      bool
	Target  string
	Message string
	Hint    string
	Fields  []string
	Elapsed time.Duration
}

// writeTestResult renders a connection test's result. The backend's own
// error is shown verbatim: it is usually the only thing that says what
// went wrong.
func (s *Server) writeTestResult(w http.ResponseWriter, res testResult) {
	if res.Elapsed > 0 && res.Elapsed < minTestDuration {
		time.Sleep(minTestDuration - res.Elapsed)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	s.renderFragment(w, "configuration", "testresult", res.view())
}

func (res testResult) view() testResultView {
	view := testResultView{
		State: "failed", Tone: "critical", Icon: "unreachable", Label: "Failed",
		Target: res.Target, Detail: res.Message, Hint: res.Hint, Fields: res.Fields, Dismissable: true,
	}
	if res.OK {
		view.State, view.Tone, view.Icon, view.Label = "connected", "good", "normal", "Connected"
		view.Fields = nil
	}
	if res.Elapsed > 0 {
		view.Elapsed = testSeconds(res.Elapsed)
	}
	return view
}
