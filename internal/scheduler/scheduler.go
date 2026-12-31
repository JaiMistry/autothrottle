// Package scheduler turns media-server sessions into downloader throttle
// state and applies it. Rates live on the downloader; a downloader is
// throttled while any enabled mapping points at a server with an active
// session.
package scheduler

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/JaiMistry/autothrottle/internal/clients"
	"github.com/JaiMistry/autothrottle/internal/credential"
	"github.com/JaiMistry/autothrottle/internal/db"
	"github.com/JaiMistry/autothrottle/internal/live"
	"github.com/JaiMistry/autothrottle/internal/schedule"
	"github.com/JaiMistry/autothrottle/internal/settings"
)

const applyTimeout = 15 * time.Second

type Scheduler struct {
	db            *db.DB
	encryptionKey []byte
	settings      *settings.Store

	mu     sync.Mutex
	active map[int64]map[string]bool // media server ID -> active session keys
	// live is each active session's latest description (title, device,
	// position) for the Dashboard; throttling needs only the keys.
	live map[int64]map[string]clients.Session
	// applied is what was last pushed to each downloader, rate pair
	// included, so editing a limit in the same state still pushes it.
	applied map[int64]appliedState
	// paused mirrors the persisted setting so resolve never reads it.
	paused bool
	// pausedUntil is when that ends by itself, zero if it doesn't. pauseMu
	// keeps one change to either from being stored over a later one.
	pausedUntil time.Time
	pauseMu     sync.Mutex
	// exiting is set by Release: from then on nothing is throttled.
	exiting bool

	// nextEpisodeBy is, per media server, until when an episode that just
	// ended near its end holds the throttle for autoplay's next one, and
	// releaseAt when each downloader so held goes back to default rates.
	nextEpisodeBy map[int64]time.Time
	releaseAt     map[int64]time.Time
	restoreDelay  time.Duration

	// throttlingSince is when the current throttle period began, zero
	// while nothing is throttled. historyMu serialises period records.
	throttlingSince time.Time
	historyMu       sync.Mutex

	notify live.Notifier

	// turn lets one resolve run at a time. Each decides only once its turn
	// comes, so an earlier decision never lands after a later one, and one
	// client's limit calls never interleave with another resolve's.
	turn chan struct{}
	// queued: a background resolve is waiting for its turn. It reads the
	// state only when it runs, so changes meanwhile need no second one.
	queued bool
	// cancelTurn stops the resolve in progress, for an exit.
	cancelTurn context.CancelFunc

	// conflict is the downloaders whose own scheduler is on, so their time
	// windows aren't applied.
	conflict map[int64]bool
	// wake tells RunClock what it waits for may have changed.
	wake chan struct{}

	// Fields so tests can substitute a fake client.
	limiterFor func(downloaderType string) clients.RateLimiter
	speederFor func(downloaderType string) clients.AlternativeSpeeder
	switchFor  func(downloaderType string) clients.SchedulerSwitch
	now        func() time.Time
}

type appliedState struct {
	throttled bool
	limits    clients.Limits // in force
	base      clients.Limits // in force once nothing is playing

	cause   string // the media server that caused it
	failure string // the last apply error, verbatim

	// alternative: throttled through the client's alternative speed. After
	// a failure, that it may still be on.
	alternative bool
	// stale: the client was changed behind this, so it is sent again.
	stale bool

	windowState

	// downloader is the row it was applied with, so a downloader deleted
	// while throttled can still be restored.
	downloader db.Downloader
}

// windowState is how a downloader's time windows stand.
type windowState struct {
	// windowed: it has some, whether or not it is in one.
	windowed bool
	// window is the one whose hours it is, when scheduled, and inWindow
	// whether its rates apply: not while the client's own scheduler is on.
	window    schedule.Occurrence
	scheduled bool
	inWindow  bool
	// suppressed is the server playing without throttling, as the window says.
	suppressed string
	// then is what follows it: "Default rates", or the window that starts
	// as it ends.
	then string
	// next is the one that starts next, when waiting.
	next    schedule.Occurrence
	waiting bool
}

// DownloaderState is one downloader's live state, for the Dashboard.
type DownloaderState struct {
	Throttled bool
	// Holding: still throttled only for autoplay's next episode, since
	// what was playing ended in its closing stretch.
	Holding      bool
	Cause        string
	DownloadKBps int64
	UploadKBps   int64
	Failure      string
	Known        bool
	// Window is the time window in force, until Until. Suppressed is the
	// server playing without throttling because the window says so.
	Window     string
	Until      time.Time
	Suppressed string
	// Then is what follows the window: "Default rates" or another window.
	Then string
	// Next is the window that starts next, at NextAt, while none is.
	Next   string
	NextAt time.Time
	// Conflict: the client's own scheduler is on, so no window is applied.
	Conflict bool
}

func New(database *db.DB, encryptionKey []byte, store *settings.Store) *Scheduler {
	return &Scheduler{
		db:            database,
		encryptionKey: encryptionKey,
		settings:      store,
		active:        make(map[int64]map[string]bool),
		live:          make(map[int64]map[string]clients.Session),
		applied:       make(map[int64]appliedState),
		nextEpisodeBy: make(map[int64]time.Time),
		releaseAt:     make(map[int64]time.Time),
		restoreDelay:  settings.RestoreDelay,
		turn:          make(chan struct{}, 1),
		conflict:      make(map[int64]bool),
		wake:          make(chan struct{}, 1),
		limiterFor:    clients.RateLimiterFor,
		speederFor:    clients.AlternativeSpeederFor,
		switchFor:     clients.SchedulerSwitchFor,
		now:           time.Now,
		// Persisted, so a restart does not silently re-enable throttling.
		paused:      store.Paused(),
		pausedUntil: store.PausedUntil(),
	}
}

// SetNotifier makes the scheduler announce changes to open pages. Set
// once, before anything runs.
func (s *Scheduler) SetNotifier(n live.Notifier) { s.notify = n }

// SetRestoreDelay changes how long a throttle outlasts the playback that
// caused it; 0 restores at once. Set once, before anything runs: tests
// use it to see a release without waiting.
func (s *Scheduler) SetRestoreDelay(d time.Duration) { s.restoreDelay = d }

// ReleasePending reports whether a downloader is still throttled only
// because an episode ended moments ago, for autoplay's next one.
func (s *Scheduler) ReleasePending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.releaseAt) > 0
}

// SetPaused toggles the override that holds every downloader at its
// default rate. Sessions are still tracked, so resuming re-resolves
// against whatever is playing.
func (s *Scheduler) SetPaused(ctx context.Context, paused bool) {
	message := "throttling disabled"
	if !paused {
		message = "throttling turned back on"
	}
	s.setPaused(paused, message, func() bool { return true })
	s.resolve(ctx)
}

// setPaused changes the switch if wanted still says so, and logs message
// if that changed anything.
func (s *Scheduler) setPaused(paused bool, message string, wanted func() bool) bool {
	s.pauseMu.Lock()
	defer s.pauseMu.Unlock()
	s.mu.Lock()
	if !wanted() {
		s.mu.Unlock()
		return false
	}
	changed := s.paused != paused
	s.paused = paused
	if changed {
		s.pausedUntil = time.Time{}
	}
	s.mu.Unlock()
	if err := s.settings.SetPaused(paused); err != nil {
		slog.Error("scheduler: persisting pause state", "error", err)
	}
	if changed {
		s.event(db.Event{Level: "info", Message: message})
	}
	return changed
}

// SetPausedUntil sets when throttling turns itself back on, the zero time
// being never. It does nothing while throttling isn't disabled.
func (s *Scheduler) SetPausedUntil(until time.Time) {
	s.pauseMu.Lock()
	defer s.pauseMu.Unlock()
	s.mu.Lock()
	changed := s.paused && !s.pausedUntil.Equal(until)
	if changed {
		s.pausedUntil = until
	}
	s.mu.Unlock()
	if !changed {
		return
	}
	if err := s.settings.SetPausedUntil(until); err != nil {
		slog.Error("scheduler: persisting when throttling turns back on", "error", err)
	}
	message := "throttling stays disabled until you resume it"
	if !until.IsZero() {
		message = "throttling turns back on at " + until.In(time.Local).Format("3:04 PM")
	}
	s.event(db.Event{Level: "info", Message: message})
	live.Notify(s.notify, live.Dashboard)
	s.wakeClock()
}

// PausedUntil is when throttling turns itself back on, the zero time if it
// doesn't.
func (s *Scheduler) PausedUntil() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pausedUntil
}

// Release puts every downloader back to its default rates and keeps it
// there, for an exit: a client left throttled stays so until AutoThrottle
// next runs. Nothing is persisted, so the next start throttles afresh.
func (s *Scheduler) Release(ctx context.Context) {
	s.mu.Lock()
	s.exiting = true
	// An apply in progress is not waited for: it may be the throttle this
	// undoes, and its client may not be answering.
	if s.cancelTurn != nil {
		s.cancelTurn()
	}
	s.mu.Unlock()
	s.resolve(ctx)
}

// PausedSince is when throttling was disabled; ok is false while it is
// not, or if the time was never recorded.
func (s *Scheduler) PausedSince() (time.Time, bool) { return s.settings.PausedSince() }

func (s *Scheduler) Paused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

// ActiveSessionCount is how many sessions count as active on a server.
func (s *Scheduler) ActiveSessionCount(mediaServerID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.active[mediaServerID])
}

// UpdateSessionDetail refreshes a running session's description without
// touching the active set or re-resolving: sockets send these every
// second or so, and the throttle outcome cannot have changed.
func (s *Scheduler) UpdateSessionDetail(mediaServerID int64, session clients.Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, active := s.active[mediaServerID][session.Key]; !active {
		return
	}
	if s.live[mediaServerID] == nil {
		s.live[mediaServerID] = map[string]clients.Session{}
	}
	// Merge, not replace: Plex's socket notification has a position and
	// state but no title, device or duration.
	prev, known := s.live[mediaServerID][session.Key]
	if known {
		// What the item is carries over only while it is the same item: a
		// session can move on to autoplay's next episode, or a film.
		if session.ItemID == "" || session.ItemID == prev.ItemID {
			session.ItemID = prev.ItemID
			if session.Title == "" {
				session.Title = prev.Title
			}
			if session.Duration == 0 {
				session.Duration = prev.Duration
			}
			// Plex's notifications don't say what kind of item it is.
			if !session.Episode {
				session.Episode = prev.Episode
			}
			if !session.Finale {
				session.Finale = prev.Finale
			}
		}
		if session.Device == "" {
			session.Device = prev.Device
		}
		if session.PositionAt.IsZero() {
			session.PositionAt = prev.PositionAt
		}
		if !session.Local {
			session.Local = prev.Local
		}
	}
	s.live[mediaServerID][session.Key] = session
	if !known || detailChanged(prev, session) {
		live.Notify(s.notify, live.Dashboard)
	}
}

// positionDrift is how far a report may stray from the page's own
// running timecode before the page is told.
const positionDrift = 2500 * time.Millisecond

// detailChanged reports a change the Dashboard shows. Position counts
// only when it is off from steady playback: a seek or a stall.
func detailChanged(prev, next clients.Session) bool {
	if prev.Title != next.Title || prev.Device != next.Device || prev.Duration != next.Duration ||
		prev.Paused != next.Paused || prev.Local != next.Local {
		return true
	}
	expected := prev.Position
	if !prev.Paused && !prev.PositionAt.IsZero() && !next.PositionAt.IsZero() {
		expected += next.PositionAt.Sub(prev.PositionAt)
	}
	drift := next.Position - expected
	return drift > positionDrift || drift < -positionDrift
}

// ActiveSessions is what is playing on a server, in a stable order.
// Sessions no snapshot has described yet carry only their key.
func (s *Scheduler) ActiveSessions(mediaServerID int64) []clients.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := s.active[mediaServerID]
	out := make([]clients.Session, 0, len(keys))
	for key := range keys {
		if session, ok := s.live[mediaServerID][key]; ok {
			out = append(out, session)
			continue
		}
		out = append(out, clients.Session{Key: key})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// State returns everything the Dashboard needs about one downloader.
func (s *Scheduler) State(downloaderID int64) DownloaderState {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, known := s.applied[downloaderID]
	_, holding := s.releaseAt[downloaderID]
	out := DownloaderState{
		Throttled:    state.throttled,
		Holding:      holding,
		Cause:        state.cause,
		DownloadKBps: state.limits.DownloadKBps,
		UploadKBps:   state.limits.UploadKBps,
		Failure:      state.failure,
		Known:        known,
		Conflict:     s.conflict[downloaderID],
	}
	if state.inWindow {
		out.Window, out.Until, out.Then, out.Suppressed = state.window.Name, state.window.Until, state.then, state.suppressed
	}
	if state.waiting {
		out.Next, out.NextAt = state.next.Name, state.next.From
	}
	return out
}

// ClearSessions drops a server's sessions and re-resolves, for when its
// watcher stops: unwatched sessions must not keep anything throttled.
func (s *Scheduler) ClearSessions(mediaServerID int64) {
	s.mu.Lock()
	delete(s.active, mediaServerID)
	delete(s.live, mediaServerID)
	s.mu.Unlock()
	live.Notify(s.notify, live.Dashboard)

	// Nothing will see them end, so close them now.
	if err := s.db.CloseSessionsForServer(mediaServerID); err != nil {
		slog.Error("scheduler: closing session history", "media_server_id", mediaServerID, "error", err)
	}
	s.ResolveAsync()
}

// ReplaceSessions overwrites a server's active set with an authoritative
// snapshot, correcting event-stream drift. It runs on a timer, so it
// re-resolves only when the set actually changed.
func (s *Scheduler) ReplaceSessions(mediaServerID int64, sessions []clients.Session) {
	next := make(map[string]bool, len(sessions))
	detail := make(map[string]clients.Session, len(sessions))
	for _, session := range sessions {
		next[session.Key] = true
		detail[session.Key] = session
	}

	// Detail is written even when the set is unchanged: position moves,
	// and event-started sessions get their title from snapshots.
	s.mu.Lock()
	unchanged := sameSessionSet(s.active[mediaServerID], next)
	// What the ended ones were playing, for noteEnded below.
	previous := s.live[mediaServerID]
	shown := !unchanged || len(s.live[mediaServerID]) != len(detail)
	for key, session := range detail {
		if prev, ok := s.live[mediaServerID][key]; !ok || detailChanged(prev, session) {
			shown = true
		}
	}
	if len(detail) == 0 {
		delete(s.live, mediaServerID)
	} else {
		s.live[mediaServerID] = detail
	}
	s.mu.Unlock()
	if shown {
		live.Notify(s.notify, live.Dashboard)
	}

	for _, session := range sessions {
		if session.Title != "" || session.Device != "" {
			s.recordSession(mediaServerID, session, true)
		}
	}

	if unchanged {
		return
	}

	s.mu.Lock()
	current := s.active[mediaServerID]
	started, ended := changedSessionKeys(current, next)
	now := time.Now()
	if len(started) > 0 {
		s.nextEpisodeArrived(mediaServerID)
	}
	for _, key := range ended {
		s.noteEnded(mediaServerID, previous[key], now)
	}
	if len(next) == 0 {
		delete(s.active, mediaServerID)
	} else {
		s.active[mediaServerID] = next
	}
	s.mu.Unlock()

	// What the snapshot reveals is history the event stream missed.
	for _, key := range started {
		s.recordSession(mediaServerID, detail[key], true)
	}
	for _, key := range ended {
		s.recordSession(mediaServerID, clients.Session{Key: key}, false)
	}
	slog.Info("scheduler: corrected session state from snapshot",
		"media_server_id", mediaServerID, "added", len(started), "removed", len(ended), "now_active", len(next))
	s.ResolveAsync()
}

// changedSessionKeys names the sessions that started and ended between
// two sets.
func changedSessionKeys(current, next map[string]bool) (started, ended []string) {
	for key := range next {
		if !current[key] {
			started = append(started, key)
		}
	}
	for key := range current {
		if !next[key] {
			ended = append(ended, key)
		}
	}
	return started, ended
}

func sameSessionSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

// ResolveAsync resolves in the background, for callers that must not
// block on downloader API calls. While one is already waiting for its
// turn, it covers this call too.
func (s *Scheduler) ResolveAsync() {
	s.mu.Lock()
	if s.queued {
		s.mu.Unlock()
		return
	}
	s.queued = true
	s.mu.Unlock()
	go func() {
		s.turn <- struct{}{}
		s.mu.Lock()
		s.queued = false
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), applyTimeout)
		defer cancel()
		s.runTurn(ctx)
	}()
}

// HandleSessionEvent updates a server's active set and re-resolves in
// the background, so a slow downloader never blocks the socket reader.
func (s *Scheduler) HandleSessionEvent(mediaServerID int64, session clients.Session, active bool) {
	s.mu.Lock()
	set, ok := s.active[mediaServerID]
	if !ok {
		set = make(map[string]bool)
		s.active[mediaServerID] = set
	}
	if active {
		if !set[session.Key] {
			s.nextEpisodeArrived(mediaServerID)
		}
		set[session.Key] = true
		// A sparse event must not erase detail a snapshot supplied.
		if session.Title != "" || session.Device != "" || session.Duration > 0 {
			if s.live[mediaServerID] == nil {
				s.live[mediaServerID] = map[string]clients.Session{}
			}
			s.live[mediaServerID][session.Key] = session
		}
	} else {
		if set[session.Key] {
			s.noteEnded(mediaServerID, s.live[mediaServerID][session.Key], time.Now())
		}
		delete(set, session.Key)
		delete(s.live[mediaServerID], session.Key)
	}
	s.mu.Unlock()
	// Shown before the downloaders answer; the throttle follows.
	live.Notify(s.notify, live.Dashboard)

	s.recordSession(mediaServerID, session, active)
	s.ResolveAsync()
}

// recordSession persists a session's start or end. A failure is only
// logged: losing a history row must never stop throttling.
func (s *Scheduler) recordSession(mediaServerID int64, session clients.Session, active bool) {
	var err error
	if active {
		err = s.db.OpenSession(mediaServerID, session.Key, session.Title, session.Device)
	} else {
		err = s.db.CloseSession(mediaServerID, session.Key)
	}
	if err != nil {
		slog.Error("scheduler: recording session history",
			"media_server_id", mediaServerID, "session", session.Key, "active", active, "error", err)
	}
}

// noteEnded gives an episode that ended in its closing stretch a hold on
// its server's downloaders, for autoplay's next episode. Anything else
// restores at once. Called with s.mu held.
func (s *Scheduler) noteEnded(mediaServerID int64, session clients.Session, now time.Time) {
	if s.restoreDelay <= 0 || !nextEpisodeLikely(session, now) {
		return
	}
	if until := now.Add(s.restoreDelay); until.After(s.nextEpisodeBy[mediaServerID]) {
		s.nextEpisodeBy[mediaServerID] = until
	}
}

// nextEpisodeArrived spends a server's hold on a session starting there:
// what the hold waited for has come, and whatever it is now decides when
// the throttle lifts. Called with s.mu held.
func (s *Scheduler) nextEpisodeArrived(mediaServerID int64) {
	delete(s.nextEpisodeBy, mediaServerID)
}

// nextEpisodeLikely: a TV episode with another after it (a finale has
// nothing for autoplay to start), playing (not paused, which an abandoned
// pause ends as) until it stopped within its closing stretch, where the
// credits and autoplay's countdown are. Its last reported position is
// carried forward to now.
func nextEpisodeLikely(session clients.Session, now time.Time) bool {
	if !session.Episode || session.Finale || session.Paused || session.Duration <= 0 {
		return false
	}
	position := session.Position
	if !session.PositionAt.IsZero() {
		position += now.Sub(session.PositionAt)
	}
	return session.Duration-position <= max(settings.EpisodeEnd, session.Duration/10)
}

type resolution struct {
	downloader      db.Downloader
	throttled       bool
	causeServerName string
	causeServerID   int64 // for the log's cause tags

	windowState
	conflict bool
	paused   bool
	at       time.Time // when it was decided
}

// settle has the time window whose hours it is take effect, unless the
// client's own scheduler is on: then playback alone decides.
func (r *resolution) settle(conflict bool) {
	r.conflict = conflict
	r.inWindow = r.scheduled && !conflict
	if r.throttled && r.inWindow && !r.window.Throttle {
		r.throttled, r.suppressed = false, r.causeServerName
	}
}

// limits are the rates in force, and base those once nothing is playing.
// Throttling inside a window never raises its rates.
func (r *resolution) limits() (limits, base clients.Limits) {
	dl := r.downloader
	base = clients.Limits{DownloadKBps: dl.DefaultDownloadLimit, UploadKBps: dl.DefaultUploadLimit}
	throttled := clients.Limits{DownloadKBps: dl.BackupDownloadLimit, UploadKBps: dl.BackupUploadLimit}
	if r.inWindow {
		base = clients.Limits{DownloadKBps: r.window.DownloadKBps, UploadKBps: r.window.UploadKBps}
		throttled = throttled.Lower(base)
	}
	if r.throttled {
		return throttled, base
	}
	return base, base
}

// resolve decides every downloader's state and applies it, once any
// resolve already running is done. It gives up if ctx ends first.
func (s *Scheduler) resolve(ctx context.Context) {
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		slog.Warn("scheduler: gave up waiting for the resolve in progress", "error", ctx.Err())
		return
	}
	s.runTurn(ctx)
}

// runTurn resolves on a turn its caller has taken, and hands it back.
func (s *Scheduler) runTurn(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancelTurn = cancel
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.cancelTurn = nil
		s.mu.Unlock()
		cancel()
		<-s.turn
	}()
	s.decideAndApply(ctx)
}

func (s *Scheduler) decideAndApply(ctx context.Context) {
	mediaServers, err := s.db.ListMediaServers()
	if err != nil {
		slog.Error("scheduler: listing media servers", "error", err)
		return
	}
	downloaders, err := s.db.ListDownloaders()
	if err != nil {
		slog.Error("scheduler: listing downloaders", "error", err)
		return
	}
	mappings, err := s.db.ListMappings()
	if err != nil {
		slog.Error("scheduler: listing mappings", "error", err)
		return
	}

	windows, err := s.db.ListWindows()
	if err != nil {
		slog.Error("scheduler: listing time windows", "error", err)
		return
	}

	// A disabled server's sessions never count, even if some survive.
	msNameByID := make(map[int64]string, len(mediaServers))
	for _, ms := range mediaServers {
		if !ms.Enabled {
			continue
		}
		msNameByID[ms.ID] = ms.Name
	}

	byDownloader := make(map[int64][]db.Mapping)
	for _, m := range mappings {
		if !m.Enabled {
			continue
		}
		byDownloader[m.DownloaderID] = append(byDownloader[m.DownloaderID], m)
	}

	s.mu.Lock()
	paused := s.paused || s.exiting
	now := s.now()
	var toApply []resolution
	for _, dl := range downloaders {
		if !dl.Enabled {
			continue
		}
		throttled := false
		causeServerName := ""
		causeServerID := int64(0)
		var hold time.Time
		if !paused {
			for _, m := range byDownloader[dl.ID] {
				if _, enabled := msNameByID[m.MediaServerID]; !enabled {
					continue
				}
				if until := s.nextEpisodeBy[m.MediaServerID]; until.After(hold) {
					hold = until
				}
				if len(s.active[m.MediaServerID]) > 0 {
					throttled = true
					causeServerName = msNameByID[m.MediaServerID]
					causeServerID = m.MediaServerID
					break
				}
			}
		}
		switch prev := s.applied[dl.ID]; {
		case throttled, !hold.After(now), !prev.throttled, prev.failure != "":
			// Playing, nothing to wait for, or turned off by the user:
			// paused, or its mapping or server disabled, leave no hold.
			delete(s.releaseAt, dl.ID)
		default:
			// An episode ended near its end, and autoplay's next one may
			// be seconds away: the throttle holds until then.
			if !s.releaseAt[dl.ID].Equal(hold) {
				s.releaseAt[dl.ID] = hold
				time.AfterFunc(hold.Sub(now), s.ResolveAsync)
			}
			throttled, causeServerName = true, prev.cause
		}
		r := resolution{
			downloader:      dl,
			throttled:       throttled,
			causeServerName: causeServerName,
			causeServerID:   causeServerID,
			paused:          paused,
			at:              now,
		}
		r.windowed = len(windows[dl.ID]) > 0
		if !r.windowed {
			delete(s.conflict, dl.ID)
		} else if !paused {
			r.window, r.scheduled = schedule.Active(windows[dl.ID], now)
			if !r.scheduled {
				r.next, r.waiting = schedule.Next(windows[dl.ID], now)
			} else if after, ok := schedule.Active(windows[dl.ID], r.window.Until); ok {
				r.then = after.Name
			} else {
				r.then = "Default rates"
			}
		}
		r.settle(s.conflict[dl.ID])
		if !r.throttled {
			delete(s.releaseAt, dl.ID)
		}
		toApply = append(toApply, r)
	}

	// Forget downloaders that are gone or off, so re-enabling one
	// re-applies its rates from scratch. One left throttled or at a time
	// window's rates, or in a state a failure left unknown, gets its
	// default rates back first.
	kept := make(map[int64]bool, len(toApply))
	for _, r := range toApply {
		kept[r.downloader.ID] = true
	}
	stored := make(map[int64]db.Downloader, len(downloaders))
	for _, dl := range downloaders {
		stored[dl.ID] = dl
	}
	var toRestore []removal
	for id, prev := range s.applied {
		if kept[id] {
			continue
		}
		if prev.throttled || prev.inWindow || prev.failure != "" {
			dl, exists := stored[id]
			if !exists {
				dl = prev.downloader
			}
			if dl.URL != "" {
				toRestore = append(toRestore, removal{downloader: dl, deleted: !exists, alternative: prev.alternative})
			}
		}
		delete(s.applied, id)
	}
	for id := range s.conflict {
		if !kept[id] {
			delete(s.conflict, id)
		}
	}
	for id := range s.releaseAt {
		if !kept[id] {
			delete(s.releaseAt, id)
		}
	}
	for id, until := range s.nextEpisodeBy {
		if !until.After(now) {
			delete(s.nextEpisodeBy, id)
		}
	}
	s.mu.Unlock()

	for _, r := range toRestore {
		s.restoreRemoved(ctx, r)
	}
	for _, r := range toApply {
		s.applyState(ctx, r)
	}
	s.recordThrottlePeriod()
	live.Notify(s.notify, live.Dashboard)
	s.wakeClock()
}

// wakeClock has RunClock look again at what it waits for.
func (s *Scheduler) wakeClock() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// recordThrottlePeriod opens or closes the throttle period when
// throttling as a whole starts or stops, and reports whether it did.
func (s *Scheduler) recordThrottlePeriod() bool {
	s.historyMu.Lock()
	defer s.historyMu.Unlock()

	s.mu.Lock()
	throttling := false
	for _, state := range s.applied {
		if state.throttled && state.failure == "" {
			throttling = true
			break
		}
	}
	was := !s.throttlingSince.IsZero()
	now := time.Now()
	switch {
	case throttling && !was:
		s.throttlingSince = now
	case !throttling && was:
		s.throttlingSince = time.Time{}
	}
	s.mu.Unlock()

	var err error
	switch {
	case throttling && !was:
		err = s.db.OpenThrottlePeriod(now)
	case !throttling && was:
		err = s.db.CloseThrottlePeriod(now)
	}
	if err != nil {
		slog.Error("scheduler: recording throttle history", "error", err)
	}
	if throttling != was {
		live.Notify(s.notify, live.History)
	}
	return throttling != was
}

// ThrottlingSince is when the current throttle period began; ok is
// false while nothing is throttled.
func (s *Scheduler) ThrottlingSince() (since time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.throttlingSince, !s.throttlingSince.IsZero()
}

func (s *Scheduler) applyState(ctx context.Context, r resolution) {
	dl := r.downloader
	s.mu.Lock()
	prev, known := s.applied[dl.ID]
	exiting := s.exiting
	s.mu.Unlock()

	// A window's rates are about to go out: look whether the client's own
	// scheduler was turned back on since the last look.
	already := known && prev.failure == "" && prev.inWindow && prev.window.Window == r.window.Window
	if r.inWindow && !r.throttled && !already {
		on, err := s.SchedulerOn(ctx, dl)
		if err != nil {
			s.recordFailure(dl, prev, nil, fmt.Sprintf("couldn't check %s's own scheduler: %v", dl.Name, clients.Redact(err)))
			return
		}
		if on {
			s.setConflict(dl, true)
			if r.suppressed != "" {
				r.throttled, r.suppressed = true, ""
			}
			r.settle(true)
		}
	}

	limits, base := r.limits()
	want := appliedState{
		throttled:   r.throttled,
		limits:      limits,
		base:        base,
		alternative: r.throttled && dl.AlternativeSpeed && s.speederFor(dl.Type) != nil,
		windowState: r.windowState,
		downloader:  dl,
	}
	if r.throttled {
		want.cause = r.causeServerName
	}

	s.mu.Lock()
	// A recorded failure is never "the same state": it must retry. Nor is
	// a client reached another way: it may not be the one that has them.
	moved := known && !sameConnection(prev.downloader, dl)
	same := known && prev.failure == "" && !moved && !prev.stale &&
		prev.throttled == want.throttled && prev.limits == want.limits &&
		prev.alternative == want.alternative && (!want.alternative || prev.base == want.base) && prev.cause == want.cause &&
		prev.inWindow == want.inWindow && (!want.inWindow || prev.window.Window == want.window.Window)
	// Recorded before the call, so the Dashboard shows where it's going;
	// a failure below replaces it.
	s.applied[dl.ID] = want
	s.mu.Unlock()

	if !same {
		// With time windows its alternative speed is left even if it wasn't
		// AutoThrottle's doing: a schedule of its own, turned off by hand in
		// the middle of slowing it, leaves it on.
		if err := s.send(ctx, dl, base, limits, want.alternative, prev.alternative || want.windowed); err != nil {
			s.recordFailure(dl, prev, &want, err.Error())
			return
		}
		if message, window := r.message(prev, known, moved, exiting, limits); message != "" {
			s.event(db.Event{
				Level:         "info",
				Message:       message,
				DownloaderID:  sql.NullInt64{Int64: dl.ID, Valid: true},
				MediaServerID: sql.NullInt64{Int64: r.causeServerID, Valid: r.causeServerID != 0 && window == ""},
				WindowName:    sql.NullString{String: window, Valid: window != ""},
			})
		}
	}
	if r.suppressed != "" && prev.suppressed == "" {
		s.event(db.Event{
			Level:        "info",
			Message:      fmt.Sprintf("%s not throttled: %s says don't throttle", dl.Name, r.window.Name),
			DownloaderID: sql.NullInt64{Int64: dl.ID, Valid: true},
			WindowName:   sql.NullString{String: r.window.Name, Valid: true},
		})
	}
	// The period, and the Dashboard's timer, start with the first client
	// throttled, not once the slowest has answered. The end of the resolve
	// tells the Dashboard about everything else.
	if !same && r.throttled && s.recordThrottlePeriod() {
		live.Notify(s.notify, live.Dashboard)
	}
}

// justStarted is how soon after its start a window's line says "started";
// later, it was only then able to apply.
const justStarted = 2 * time.Minute

// message is the log line for a change that was just sent, and the time
// window it is about, if it is about one. It is empty when another line
// has said it.
func (r *resolution) message(prev appliedState, known, moved, exiting bool, limits clients.Limits) (message, window string) {
	name, now := r.downloader.Name, r.window
	// After a failure the client's state is unknown, so name it in full.
	fresh := !known || prev.failure != ""
	sameWindow := prev.inWindow == r.inWindow && (!r.inWindow || prev.window.Name == now.Name || prev.window.From.Equal(now.From))
	ended := !fresh && prev.inWindow && !r.inWindow && !r.conflict && !r.paused
	throttled := fmt.Sprintf("throttled %s because %s is playing", name, r.causeServerName)
	switch {
	case !fresh && prev.throttled == r.throttled && sameWindow:
		switch {
		case moved:
			return fmt.Sprintf("reapplied rate limits to %s (its connection settings changed)", name), ""
		case prev.stale:
			return "", ""
		}
		return "updated rate limits for " + name, ""
	case exiting:
		return fmt.Sprintf("restored default rate for %s (AutoThrottle is exiting)", name), ""
	case r.throttled && ended:
		return fmt.Sprintf("%s ended for %s: throttled because %s is playing", prev.window.Name, name, r.causeServerName), prev.window.Name
	case r.throttled && !fresh && prev.throttled && r.inWindow:
		return fmt.Sprintf("%s started for %s: throttled because %s is playing", now.Name, name, r.causeServerName), now.Name
	case r.throttled && !fresh && prev.throttled:
		return "updated rate limits for " + name, ""
	case r.throttled:
		return throttled, ""
	case r.inWindow && !fresh && sameWindow:
		return fmt.Sprintf("restored %s's %s rate (nothing mapped is playing)", name, now.Name), now.Name
	case r.inWindow:
		verb := "applied %s to %s: %s until %s"
		if r.at.Sub(now.From) < justStarted {
			verb = "%s started for %s: %s until %s"
		}
		return fmt.Sprintf(verb, now.Name, name, limits, schedule.Clock(now.End)), now.Name
	case ended:
		return fmt.Sprintf("%s ended for %s: back to Default", prev.window.Name, name), prev.window.Name
	case !fresh && prev.inWindow && r.conflict:
		return "", ""
	case r.paused:
		return fmt.Sprintf("restored default rate for %s (throttling is disabled)", name), ""
	}
	return fmt.Sprintf("restored default rate for %s (nothing mapped is playing)", name), ""
}

// event records an event. A failure is only logged: losing a line must
// never stop throttling.
func (s *Scheduler) event(e db.Event) {
	if err := s.db.InsertEvent(e); err != nil {
		slog.Error("scheduler: recording event", "error", err)
	}
}

// sameConnection reports whether two versions of a downloader reach its
// client the same way. A password left blank on save keeps the stored one,
// so only a new login changes it.
func sameConnection(a, b db.Downloader) bool {
	return a.Type == b.Type && a.URL == b.URL && a.CredentialEncrypted == b.CredentialEncrypted
}

// send puts a downloader's client at limits, base being its ordinary
// ones. alternative sends limits as its alternative speed instead and
// switches to it; leave switches back from it if it is on. The error is
// the message to show.
func (s *Scheduler) send(ctx context.Context, dl db.Downloader, base, limits clients.Limits, alternative, leave bool) error {
	username, password, err := credential.Decrypt(s.encryptionKey, dl.CredentialEncrypted.String)
	if err != nil {
		return fmt.Errorf("reading credential for %s: %v", dl.Name, err)
	}
	if speeder := s.speederFor(dl.Type); speeder != nil && (dl.AlternativeSpeed || leave) {
		normal, second := limits, (*clients.Limits)(nil)
		if alternative {
			normal, second = base, &limits
		}
		err = speeder.SetAlternative(ctx, dl.URL, username, password, normal, second)
	} else {
		limiter := s.limiterFor(dl.Type)
		if limiter == nil {
			return fmt.Errorf("no rate-limit support for downloader type %q (%s)", dl.Type, dl.Name)
		}
		err = limiter.SetLimits(ctx, dl.URL, username, password, limits.DownloadKBps, limits.UploadKBps)
	}
	if err != nil {
		return fmt.Errorf("failed to apply rate limits to %s: %v", dl.Name, clients.Redact(err))
	}
	return nil
}

// removal is a downloader turned off or deleted while AutoThrottle had it
// throttled or at a time window's rates, or didn't know its state.
type removal struct {
	downloader  db.Downloader
	deleted     bool
	alternative bool // its alternative speed may be on
}

// restoreRemoved puts a removed downloader's default rates back, once:
// it is no longer AutoThrottle's to retry.
func (s *Scheduler) restoreRemoved(ctx context.Context, r removal) {
	dl := r.downloader
	why := "it was turned off"
	if r.deleted {
		why = "it was removed"
	}
	// A deleted downloader's row is gone, so its events can't point at it.
	event := db.Event{
		Level:        "info",
		Message:      fmt.Sprintf("restored default rate for %s (%s)", dl.Name, why),
		DownloaderID: sql.NullInt64{Int64: dl.ID, Valid: !r.deleted},
	}
	limits := clients.Limits{DownloadKBps: dl.DefaultDownloadLimit, UploadKBps: dl.DefaultUploadLimit}
	if err := s.send(ctx, dl, limits, limits, false, r.alternative); err != nil {
		slog.Warn("scheduler: restoring a removed downloader", "downloader_id", dl.ID, "error", err)
		event.Level = "warn"
		event.Message = fmt.Sprintf("couldn't restore the default rate for %s after %s: %v", dl.Name, why, err)
	}
	s.event(event)
}

// recordFailure marks a downloader failing, so the next resolve retries
// and it reads Unreachable, never Normal. prev is its state before this
// attempt, and tried the one it was being put into, nil if nothing was sent.
func (s *Scheduler) recordFailure(dl db.Downloader, prev appliedState, tried *appliedState, message string) {
	slog.Error("scheduler: applying throttle state", "downloader_id", dl.ID, "error", message)
	s.mu.Lock()
	s.applied[dl.ID] = appliedState{
		failure:     message,
		downloader:  dl,
		alternative: prev.alternative || tried != nil && tried.alternative,
	}
	s.mu.Unlock()
	// Logged once per outage, not once per retry.
	if prev.failure == message {
		return
	}
	if err := s.db.InsertEvent(db.Event{
		Level:        "error",
		Message:      message,
		DownloaderID: sql.NullInt64{Int64: dl.ID, Valid: true},
	}); err != nil {
		slog.Error("scheduler: recording failure event", "error", err)
	}
}

// Retry backoff after a failed apply: soon, for a client that was only
// restarting, then less often. Variables so tests can shorten them.
var (
	retryFirst = 15 * time.Second
	retryMax   = 2 * time.Minute
	retryCheck = 5 * time.Second
)

// failing reports whether any downloader's last apply failed.
func (s *Scheduler) failing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, state := range s.applied {
		if state.failure != "" {
			return true
		}
	}
	return false
}

// RetryFailed re-applies throttle state while any downloader is failing,
// until ctx ends, so a client back from a restart gets its rates.
func (s *Scheduler) RetryFailed(ctx context.Context) {
	t := time.NewTicker(retryCheck)
	defer t.Stop()
	delay := retryFirst
	var next time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if !s.failing() {
				delay, next = retryFirst, time.Time{}
				continue
			}
			if next.IsZero() {
				next = now.Add(delay)
				continue
			}
			if now.Before(next) {
				continue
			}
			s.resolveNow()
			delay = min(delay*2, retryMax)
			next = now.Add(delay)
		}
	}
}

// resolveNow is resolve on its own timeout-bound context, waited for.
func (s *Scheduler) resolveNow() {
	ctx, cancel := context.WithTimeout(context.Background(), applyTimeout)
	defer cancel()
	s.resolve(ctx)
}

// RetryIfFailing re-applies at once if the downloader is failing, for a
// connection test that has just shown it reachable.
func (s *Scheduler) RetryIfFailing(downloaderID int64) {
	if s.State(downloaderID).Failure != "" {
		s.ResolveAsync()
	}
}
