package web

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/JaiMistry/autothrottle/internal/auth"
	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/version"
)

// heroState is the Dashboard's one-sentence answer plus the line under it.
type heroState struct {
	Statement string
	Reason    string
	Tone      string    // warn | good | dim | plain — colours the statement
	Missing   string    // what setup still needs, e.g. "a media server"
	Since     time.Time // start of the current throttle period, for the timer
}

type serverRowView struct {
	Name     string
	Type     string
	State    string
	Sessions int
	Detail   string // for a server not playing; playing ones use Playing
	Playing  []sessionLineView
}

// sessionLineView is one playing session. Percent is -1 when the server
// reported no position, so no progress bar is drawn.
type sessionLineView struct {
	Title  string
	Device string
	Local  bool
	At     string
	Of     string
	// The page counts on between updates from these, rather than moving
	// in whatever steps the server reports.
	PositionMS int64
	DurationMS int64
	Paused     bool
	Percent    int
}

type downloaderRowView struct {
	Name  string
	Type  string
	State string
	Cause string
	Down  int64
	Up    int64
	// Tag is the time window in force. EditID set makes it a row whose
	// schedule isn't applied, and is what its Configure button opens.
	Tag    string
	EditID int64
}

type logRowView struct {
	Time       string
	Level      string
	Message    string
	Downloader string
	Server     string
	Window     string // the time window it is about, in the server's place
}

type dashboardData struct {
	// Fragment marks a live refresh, which also swaps the header pill and
	// pause control out of band.
	Fragment bool
	pageData
	Hero            heroState
	HeroBorder      string // warn | good | "" — the hero card's outline
	Overall         overallFlag
	ActiveSessions  int
	SessionTone     string
	SessionFootnote string
	ThrottledTone   string
	ThrottledCount  int
	Paused          bool
	// Empty: nothing configured. Ready: at least one media server and one
	// downloader, the minimum to act.
	Empty       bool
	Ready       bool
	Unreachable []unreachableView
	Servers     []serverRowView
	Downloaders []downloaderRowView
	History     historyView
}

// unreachableView is one row of the backends-unreachable alert.
type unreachableView struct {
	Name string
	Kind string // "Media server" | "Downloader"
}

// overallFlag is the StatusFlag beside the page title.
type overallFlag struct {
	Tone  string
	Label string
	Icon  string
}

// dashboardLive serves the part of the Dashboard that changes on its own.
func (s *Server) dashboardLive(w http.ResponseWriter, r *http.Request) {
	data, err := s.buildDashboardData(r)
	if err != nil {
		slog.Error("building dashboard fragment", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	data.Fragment = true
	s.renderFragment(w, "dashboard", "dashlive", data)
}

// buildDashboardData is shared by the full page and the live fragment, so
// the two can never disagree.
func (s *Server) buildDashboardData(r *http.Request) (dashboardData, error) {
	mediaServers, err := s.db.ListMediaServers()
	if err != nil {
		return dashboardData{}, err
	}
	downloaders, err := s.db.ListDownloaders()
	if err != nil {
		return dashboardData{}, err
	}
	paused := s.scheduler.Paused()
	data := dashboardData{
		pageData: s.page(r, "AutoThrottle", "dashboard"),
		Paused:   paused,
		Empty:    len(mediaServers) == 0 && len(downloaders) == 0,
		Ready:    len(mediaServers) > 0 && len(downloaders) > 0,
	}

	var unreachable []unreachableView
	totalSessions := 0
	countsLocal := false
	for _, ms := range mediaServers {
		sessions := s.scheduler.ActiveSessionCount(ms.ID)
		totalSessions += sessions
		row := serverRowView{Name: ms.Name, Type: ms.Type, Sessions: sessions}
		switch {
		case !ms.Enabled:
			row.State = "disabled"
			row.Detail = "Not being watched."
		case !s.watchers.Running(ms.ID):
			row.State = "unreachable"
			row.Detail = "Unable to connect"
			unreachable = append(unreachable, unreachableView{ms.Name, "Media server"})
		default:
			conn, known := s.watchers.Connection(ms.ID)
			switch {
			case sessions > 0 && known && !conn.Connected && conn.Unreachable:
				// Neither the feed nor the re-reads get through: the
				// throttle holds on what was last seen playing.
				row.State = "unreachable"
				row.Detail = "Unreachable. Holding the throttle from the last playback seen."
				unreachable = append(unreachable, unreachableView{ms.Name, "Media server"})
			case sessions > 0:
				// Playback wins over a dropped socket: the reconciliation
				// poll still finds sessions over REST.
				row.State = "playing"
				row.Playing = sessionLines(s.scheduler.ActiveSessions(ms.ID))
				if len(row.Playing) == 0 {
					// Counted, but no snapshot has described it yet.
					row.Detail = s.playingDetail(ms.ID, sessions)
				}
			case known && !conn.Connected && conn.Unreachable:
				row.State = "unreachable"
				row.Detail = "Unable to connect"
				unreachable = append(unreachable, unreachableView{ms.Name, "Media server"})
			case known && !conn.Connected:
				row.State = "connecting"
				row.Detail = "No activity detected"
			default:
				row.State = "idle"
				row.Detail = "No activity detected."
			}
		}
		for _, line := range row.Playing {
			if line.Local {
				countsLocal = true
			}
		}
		data.Servers = append(data.Servers, row)
	}

	sortServers(data.Servers)

	throttledNames := []string{}
	unresolvedCount := 0
	allNormal := len(downloaders) > 0
	now := time.Now()
	var inWindow, notApplied []string // sentences for the headline
	for _, dl := range downloaders {
		state := s.scheduler.State(dl.ID)
		row := downloaderRowView{Name: dl.Name, Type: dl.Type}
		switch {
		case !dl.Enabled:
			row.State = "disabled"
			row.Cause = "excluded from throttling"
			row.Down, row.Up = dl.DefaultDownloadLimit, dl.DefaultUploadLimit
		case state.Failure != "":
			// A failed apply must never read Normal.
			row.State = "unreachable"
			row.Cause = state.Failure
			unreachable = append(unreachable, unreachableView{dl.Name, "Downloader"})
			unresolvedCount++
			row.Down, row.Up = dl.DefaultDownloadLimit, dl.DefaultUploadLimit
		case !state.Known:
			row.State = "unknown"
			row.Cause = "nothing mapped is playing"
			unresolvedCount++
			row.Down, row.Up = dl.DefaultDownloadLimit, dl.DefaultUploadLimit
		case paused:
			row.State = "paused"
			row.Cause = "throttling disabled"
			row.Down, row.Up = state.DownloadKBps, state.UploadKBps
		case state.Throttled:
			row.State = "throttled"
			row.Cause = fmt.Sprintf("because %s is playing", state.Cause)
			if state.Holding {
				row.Cause = fmt.Sprintf("waiting on %s's next episode", state.Cause)
			}
			row.Down, row.Up = state.DownloadKBps, state.UploadKBps
			throttledNames = append(throttledNames, dl.Name)
		case state.Conflict:
			row.State = "conflict"
			row.Cause = "Schedule not applied"
			row.EditID = dl.ID
			notApplied = append(notApplied, dl.Name+"'s schedule isn't being applied.")
		default:
			row.State = "normal"
			row.Cause = "nothing mapped is playing"
			if rule := windowRule(state, now); rule != "" {
				row.Cause = rule
			}
			row.Tag = state.Window
			row.Down, row.Up = state.DownloadKBps, state.UploadKBps
			if state.Window != "" {
				inWindow = append(inWindow, fmt.Sprintf("%s is on its %s until %s.", dl.Name, state.Window, clockTime(state.Until)))
			}
		}
		if row.State != "normal" && row.State != "conflict" {
			allNormal = false
		}
		data.Downloaders = append(data.Downloaders, row)
	}

	unresolved := len(downloaders) > 0 && unresolvedCount == len(downloaders)

	data.ActiveSessions = totalSessions
	data.SessionTone = tone(totalSessions > 0, "accent", "dim")
	data.ThrottledTone = tone(len(throttledNames) > 0, "warn", "dim")
	data.ThrottledCount = len(throttledNames)
	data.Hero = buildHero(heroInput{
		paused: paused, sessions: totalSessions, throttled: throttledNames,
		servers: len(mediaServers), downloaders: len(downloaders), unresolved: unresolved,
		releasing: s.scheduler.ReleasePending(), inWindow: inWindow, notApplied: notApplied,
	})
	if since, ok := s.scheduler.ThrottlingSince(); ok && data.Hero.Tone == "warn" {
		data.Hero.Since = since
	}
	data.Overall = overallStatus(paused, len(throttledNames), data.Empty, data.Ready, unresolved)
	data.SessionFootnote = sessionFootnote(paused, totalSessions, countsLocal)
	data.Unreachable = unreachable
	switch {
	case !data.Ready || paused:
	case len(throttledNames) > 0:
		data.HeroBorder = "warn"
	case len(inWindow) > 0:
		data.HeroBorder = "schedule"
	case allNormal:
		data.HeroBorder = "good"
	}
	return data, nil
}

func (s *Server) dashboardPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.buildDashboardData(r)
	if err == nil {
		data.History, err = s.loadHistory(historyRange(r))
	}
	if err != nil {
		slog.Error("building dashboard", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, "dashboard", data)
}

// SinceISO is the throttle period's start, for the timer's datetime.
func (h heroState) SinceISO() string { return h.Since.UTC().Format(time.RFC3339) }

// Elapsed is the timer's first reading: zero-padded hours, minutes and
// seconds, each with its unit.
func (h heroState) Elapsed() [][2]string {
	t := int(max(0, time.Since(h.Since).Seconds()))
	return [][2]string{
		{fmt.Sprintf("%02d", t/3600), "hr"},
		{fmt.Sprintf("%02d", t%3600/60), "m"},
		{fmt.Sprintf("%02d", t%60), "s"},
	}
}

// heroInput is what the headline is decided from.
type heroInput struct {
	paused      bool
	sessions    int
	throttled   []string
	servers     int
	downloaders int
	unresolved  bool
	// releasing: a throttle outlasting its playback for a moment.
	releasing bool
	// inWindow and notApplied name the downloaders in a time window, and
	// those whose schedule can't be applied, a sentence each.
	inWindow, notApplied []string
}

// buildHero writes the sentence at the top of the page.
func buildHero(in heroInput) heroState {
	var missing []string
	if in.servers == 0 {
		missing = append(missing, "a media server")
	}
	if in.downloaders == 0 {
		missing = append(missing, "a downloader")
	}
	switch {
	case len(missing) > 0:
		return heroState{
			Statement: "Not ready to throttle",
			Tone:      "dim",
			Missing:   strings.Join(missing, " and "),
		}
	case in.paused:
		h := heroState{Statement: "Default downloader speeds enforced", Tone: "plain"}
		if in.sessions == 0 {
			h.Reason = "Nothing mapped is playing, so nothing would be throttled right now in any case."
		}
		return h
	case len(in.throttled) > 0:
		// Up to two are named; beyond that the rest are counted.
		names := strings.Join(in.throttled, " and ")
		if rest := len(in.throttled) - 2; rest > 0 {
			names = fmt.Sprintf("%s, %s and %s", in.throttled[0], in.throttled[1], count(rest, "other", "others"))
		}
		h := heroState{Statement: names + " throttled", Tone: "warn"}
		if in.releasing && in.sessions == 0 {
			h.Reason = "An episode just ended. Default rates return in a moment, unless the next one starts."
		}
		return h
	case in.unresolved:
		return heroState{Statement: "State not resolved yet", Reason: "Nothing mapped is playing.", Tone: "dim"}
	case len(in.inWindow)+len(in.notApplied) > 0:
		h := heroState{Statement: "Nothing is throttled", Tone: "good"}
		if len(in.inWindow) > 0 {
			h.Tone = "schedule"
		}
		h.Reason = strings.Join(append(in.inWindow, in.notApplied...), " ")
		return h
	default:
		return heroState{Statement: "Nothing is throttled", Reason: "All downloaders at default rates.", Tone: "good"}
	}
}

// livePosition carries a reported position forward to now, or the page's
// ticking clock would jump back on each refresh (Plex reports every ten
// seconds or so). Paused or untimestamped readings are not advanced.
func livePosition(session clients.Session, now time.Time) time.Duration {
	if session.Paused || session.PositionAt.IsZero() {
		return session.Position
	}
	elapsed := now.Sub(session.PositionAt)
	if elapsed < 0 {
		return session.Position
	}
	position := session.Position + elapsed
	if session.Duration > 0 && position > session.Duration {
		return session.Duration
	}
	return position
}

// overallStatus is the flag beside the page title.
func overallStatus(paused bool, throttled int, empty, ready, unresolved bool) overallFlag {
	switch {
	case paused:
		return overallFlag{Tone: "warn", Label: "Throttling disabled", Icon: "paused"}
	case throttled > 0:
		return overallFlag{Tone: "warn", Label: "Throttling", Icon: "throttled"}
	case empty:
		return overallFlag{Tone: "neutral", Label: "Not configured", Icon: "empty"}
	case !ready:
		return overallFlag{Tone: "neutral", Label: "Setup incomplete", Icon: "empty"}
	case unresolved:
		return overallFlag{Tone: "neutral", Label: "Unknown", Icon: "unknown"}
	default:
		return overallFlag{Tone: "good", Label: "Idle", Icon: "normal"}
	}
}

func tone(test bool, whenTrue, whenFalse string) string {
	if test {
		return whenTrue
	}
	return whenFalse
}

// sessionFootnote qualifies the active-session count, which can include
// local playback when a server does not exempt it.
func sessionFootnote(paused bool, sessions int, countsLocal bool) string {
	if countsLocal && (!paused || sessions == 0) {
		return "includes local playback"
	}
	return ""
}

// timecode renders h:mm:ss past an hour, m:ss below it.
func timecode(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Seconds())
	h, m, sec := total/3600, (total%3600)/60, total%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%d:%02d", m, sec)
}

// sessionLines turns the scheduler's live sessions into rows.
func sessionLines(sessions []clients.Session) []sessionLineView {
	out := make([]sessionLineView, 0, len(sessions))
	for _, session := range sessions {
		line := sessionLineView{
			Title:   session.Title,
			Device:  session.Device,
			Local:   session.Local,
			Paused:  session.Paused,
			Percent: -1,
		}
		if session.Duration > 0 {
			position := livePosition(session, time.Now())
			line.At = timecode(position)
			line.Of = timecode(session.Duration)
			line.PositionMS = position.Milliseconds()
			line.DurationMS = session.Duration.Milliseconds()
			pct := int(position * 100 / session.Duration)
			line.Percent = min(100, max(0, pct))
		}
		if line.Title == "" && line.Device == "" && line.Percent < 0 {
			continue
		}
		out = append(out, line)
	}
	return out
}

// playingDetail names what is playing and where — "Andor S1E4 on Living
// Room TV · Study iPad" — with sessions sharing a title on one line.
func (s *Server) playingDetail(mediaServerID int64, sessions int) string {
	records, err := s.db.OpenSessions(mediaServerID)
	if err != nil {
		return count(sessions, "session counting toward throttling", "sessions counting toward throttling")
	}

	byTitle := map[string][]string{}
	var order []string
	for _, rec := range records {
		if _, seen := byTitle[rec.Title]; !seen {
			order = append(order, rec.Title)
		}
		if rec.Device != "" {
			byTitle[rec.Title] = append(byTitle[rec.Title], rec.Device)
		}
	}

	parts := make([]string, 0, len(order))
	for _, title := range order {
		devices := byTitle[title]
		switch {
		case title != "" && len(devices) > 0:
			parts = append(parts, title+" on "+strings.Join(devices, " · "))
		case title != "":
			parts = append(parts, title)
		case len(devices) > 0:
			parts = append(parts, strings.Join(devices, " · "))
		}
	}
	if len(parts) == 0 {
		return count(sessions, "session counting toward throttling", "sessions counting toward throttling")
	}
	return strings.Join(parts, " · ")
}

func logRows(events []db.Event, servers []db.MediaServer, downloaders []db.Downloader) []logRowView {
	serverName := make(map[int64]string, len(servers))
	for _, ms := range servers {
		serverName[ms.ID] = ms.Name
	}
	downloaderName := make(map[int64]string, len(downloaders))
	for _, dl := range downloaders {
		downloaderName[dl.ID] = dl.Name
	}

	out := make([]logRowView, 0, len(events))
	for _, e := range events {
		row := logRowView{Level: e.Level, Message: e.Message, Window: e.WindowName.String}
		if t, err := time.Parse(db.TimeFormat, e.OccurredAt); err == nil {
			row.Time = t.Local().Format("15:04:05")
		} else {
			row.Time = e.OccurredAt
		}
		if e.DownloaderID.Valid {
			row.Downloader = downloaderName[e.DownloaderID.Int64]
		}
		if e.MediaServerID.Valid {
			row.Server = serverName[e.MediaServerID.Int64]
		}
		out = append(out, row)
	}
	return out
}

func count(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// togglePause sets the switch as the button said, or flips it when none is
// given: throttling may have turned itself back on since the page was drawn.
func (s *Server) togglePause(w http.ResponseWriter, r *http.Request) {
	paused, err := strconv.ParseBool(r.PostFormValue("paused"))
	if err != nil {
		paused = !s.scheduler.Paused()
	}
	s.scheduler.SetPaused(r.Context(), paused)
	goBack(w, r)
}

// pauseUntil sets when throttling turns itself back on: the next time the
// clock reads until, or never.
func (s *Server) pauseUntil(w http.ResponseWriter, r *http.Request) {
	if r.PostFormValue("never") != "" {
		s.scheduler.SetPausedUntil(time.Time{})
		goBack(w, r)
		return
	}
	at, err := time.Parse("15:04", r.PostFormValue("until"))
	if err != nil {
		http.Error(w, "until must be a time, such as 16:30", http.StatusBadRequest)
		return
	}
	s.scheduler.SetPausedUntil(nextAt(at.Hour(), at.Minute(), time.Now()))
	goBack(w, r)
}

// nextAt is the first time after now that the server's clock reads hour
// and minute.
func nextAt(hour, minute int, now time.Time) time.Time {
	now = now.In(time.Local)
	t := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, time.Local)
	if !t.After(now) {
		t = time.Date(now.Year(), now.Month(), now.Day()+1, hour, minute, 0, 0, time.Local)
	}
	return t
}

// goBack returns to the page a banner's button was pressed on: it is on
// every page, not only the Dashboard's.
func goBack(w http.ResponseWriter, r *http.Request) {
	back := "/"
	if ref, err := url.Parse(r.Referer()); err == nil && ref.Host == r.Host {
		back = auth.SafeNext(ref.RequestURI())
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// page fills the fields every template needs.
func (s *Server) page(r *http.Request, title, active string) pageData {
	now := time.Now().In(time.Local)
	_, offset := now.Zone()
	data := pageData{
		Asset:         s.assets.URL,
		Title:         title,
		Active:        active,
		Authenticated: true,
		CSRFToken:     s.csrf.TokenFor(auth.SessionTokenFromContext(r.Context())),
		Version:       version.Label(),
		Paused:        s.scheduler.Paused(),
		PausedSince:   s.pausedSince(),
		UTCOffset:     offset / 60,
	}
	if until := s.scheduler.PausedUntil(); !until.IsZero() {
		until = until.In(time.Local)
		data.PausedUntil, data.PausedUntilAt = clockTime(until), until.Format("15:04")
		if until.YearDay() != now.YearDay() {
			data.PausedUntil += " tomorrow"
		}
	}
	return data
}

// pausedSince is when throttling was disabled, as the banner shows it.
func (s *Server) pausedSince() string {
	since, ok := s.scheduler.PausedSince()
	if !ok {
		return ""
	}
	return sinceText(since, time.Now())
}

// sinceText is a moment in the past, with its day unless that is today:
// "2:06 PM", "yesterday at 2:06 PM", "Monday at 2:06 PM" within the week,
// "December 21 at 2:06 PM" before that, and with its year once a year ago.
func sinceText(t, now time.Time) string {
	t, now = t.In(time.Local), now.In(time.Local)
	daysAgo := func(n int) bool {
		y, m, d := now.AddDate(0, 0, -n).Date()
		return !t.Before(time.Date(y, m, d, 0, 0, 0, 0, time.Local))
	}
	switch {
	case daysAgo(0):
		return clockTime(t)
	case daysAgo(1):
		return "yesterday at " + clockTime(t)
	case daysAgo(6):
		return t.Format("Monday") + " at " + clockTime(t)
	case !t.After(now.AddDate(-1, 0, 0)):
		return t.Format("January 2, 2006") + " at " + clockTime(t)
	}
	return t.Format("January 2") + " at " + clockTime(t)
}

// pausedBanner serves the banner on its own, so every page follows the
// pause switch live.
func (s *Server) pausedBanner(w http.ResponseWriter, r *http.Request) {
	s.renderFragment(w, "dashboard", "pausedbanner", s.page(r, "", ""))
}

func (s *Server) render(w http.ResponseWriter, page string, data any) {
	s.renderFragment(w, page, "layout", data)
}

// renderFragment executes one named template from a page's set.
func (s *Server) renderFragment(w http.ResponseWriter, page, name string, data any) {
	if err := s.templates[page].ExecuteTemplate(w, name, data); err != nil {
		slog.Error("rendering", "page", page, "template", name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

// sortServers puts playing servers first, so they show in a list capped at
// two rows. Stable and keyed only on playing, so rows move only when
// playback starts or stops.
func sortServers(rows []serverRowView) {
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].State == "playing" && rows[j].State != "playing"
	})
}
