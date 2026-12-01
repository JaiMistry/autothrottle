package clients

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// detailTimeout bounds the lookup of what a new session is playing.
// Short: the reconciliation poll supplies the same detail anyway.
const detailTimeout = 5 * time.Second

// PlexWatcher implements SessionWatcher against Plex's notification
// socket (undocumented but stable; no Plex Pass needed).
type PlexWatcher struct {
	BaseURL           string
	Token             string
	SkipLocalPlayback bool
	// SkipAudioPlayback leaves out music, audiobooks and podcasts.
	SkipAudioPlayback bool

	events chan SessionEvent
	conn   connectionTracker
	paused *pausedTracker

	mu    sync.Mutex
	kinds map[string]plexKind // sessionKey -> what notifications don't say, cached while listed
	// lastPos is each announced session's last position; a session not
	// in it has not been announced yet.
	lastPos map[string]time.Duration

	finales finaleCache
}

func NewPlexWatcher(baseURL, token string, skipLocalPlayback bool) *PlexWatcher {
	w := &PlexWatcher{
		BaseURL:           strings.TrimRight(baseURL, "/"),
		Token:             token,
		SkipLocalPlayback: skipLocalPlayback,
		events:            make(chan SessionEvent, 16),
		kinds:             make(map[string]plexKind),
		lastPos:           make(map[string]time.Duration),
	}
	w.paused = newPausedTracker(pausedSessionTimeout)
	return w
}

// SetPauseStore makes the abandoned-pause clocks survive a restart.
// Call before Run; nil keeps them in memory.
func (w *PlexWatcher) SetPauseStore(store PauseStore) { w.paused.store = store }

func (w *PlexWatcher) Events() <-chan SessionEvent { return w.events }

// Run connects, and reconnects with backoff, until ctx is cancelled.
func (w *PlexWatcher) Run(ctx context.Context) {
	runWithBackoff(ctx, "plex", w.BaseURL, &w.conn, w.connectAndListen)
}

func (w *PlexWatcher) connectAndListen(ctx context.Context) error {
	wsURL := plexWebSocketURL(w.BaseURL, w.Token)

	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: newHTTPClient(0)})
	if err != nil {
		// The token is in the URL, and so in the error.
		return fmt.Errorf("dialing %s: %w", w.BaseURL, Redact(err))
	}
	defer func() { _ = c.CloseNow() }()
	w.conn.connected()

	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return fmt.Errorf("reading: %w", err)
		}
		w.handleMessage(ctx, data)
	}
}

type plexNotificationEnvelope struct {
	NotificationContainer struct {
		Type                         string `json:"type"`
		PlaySessionStateNotification []struct {
			SessionKey string `json:"sessionKey"`
			RatingKey  string `json:"ratingKey"`
			State      string `json:"state"`
			ViewOffset int64  `json:"viewOffset"` // ms
		} `json:"PlaySessionStateNotification"`
	} `json:"NotificationContainer"`
}

func (w *PlexWatcher) handleMessage(ctx context.Context, data []byte) {
	var env plexNotificationEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return // Plex sends several message types on this socket
	}
	if env.NotificationContainer.Type != "playing" {
		return
	}

	for _, n := range env.NotificationContainer.PlaySessionStateNotification {
		if n.SessionKey == "" {
			continue
		}
		if !plexStateCounts(n.State) {
			w.mu.Lock()
			delete(w.kinds, n.SessionKey)
			delete(w.lastPos, n.SessionKey)
			w.mu.Unlock()
			w.paused.forget(n.SessionKey)
			emit(ctx, w.events, Session{Key: n.SessionKey}, false)
			continue
		}
		// A player left paused across a Plex restart keeps reporting a
		// session Plex no longer lists, so only a listed one starts.
		w.mu.Lock()
		_, announced := w.lastPos[n.SessionKey]
		w.mu.Unlock()
		if !announced && !w.listed(ctx, n.SessionKey) {
			continue
		}
		// A pause counts, but not forever (pausedTracker), which reads a
		// moving position as still playing.
		if !w.paused.counts(n.SessionKey, n.State == "paused", time.Duration(n.ViewOffset)*time.Millisecond, time.Now()) {
			w.mu.Lock()
			delete(w.lastPos, n.SessionKey)
			w.mu.Unlock()
			emit(ctx, w.events, Session{Key: n.SessionKey}, false)
			continue
		}

		if w.SkipLocalPlayback || w.SkipAudioPlayback {
			kind, ok := w.cachedKind(n.SessionKey)
			if !ok {
				var err error
				kind, err = w.sessionKind(ctx, n.SessionKey)
				if err != nil {
					// Unknown counts as neither local nor audio: a failed
					// lookup must not silently stop throttling.
					slog.Warn("checking a session", "session", n.SessionKey, "error", err)
					kind = plexKind{}
				}
				w.mu.Lock()
				w.kinds[n.SessionKey] = kind
				w.mu.Unlock()
			}
			if w.exempt(kind) {
				continue
			}
		}

		// Only a session's first notification is a full event, which
		// re-resolves throttling; later ones carry position only, as
		// detail, so a moving timecode costs no downloader API calls.
		update := Session{
			Key:        n.SessionKey,
			ItemID:     n.RatingKey,
			Position:   time.Duration(n.ViewOffset) * time.Millisecond,
			PositionAt: time.Now(),
			Paused:     n.State == "paused",
		}
		w.mu.Lock()
		_, announced = w.lastPos[n.SessionKey]
		w.lastPos[n.SessionKey] = update.Position
		w.mu.Unlock()

		if announced {
			emitDetail(ctx, w.events, update)
			continue
		}
		emit(ctx, w.events, update, true)

		// The notification has no title or device; fetch them now rather
		// than wait up to a minute for the reconciliation poll.
		go w.fillDetail(ctx, n.SessionKey)
	}
}

// fillDetail reports what one session is playing, as a detail update.
// A failure is ignored: the reconciliation poll fills it in shortly.
func (w *PlexWatcher) fillDetail(ctx context.Context, sessionKey string) {
	ctx, cancel := context.WithTimeout(ctx, detailTimeout)
	defer cancel()

	sessions, err := w.fetchSessions(ctx)
	if err != nil {
		slog.Debug("plex: fetching session detail", "session", sessionKey, "error", err)
		return
	}
	for _, s := range sessions {
		if s.SessionKey != sessionKey {
			continue
		}
		emitDetail(ctx, w.events, Session{
			Key:        s.SessionKey,
			ItemID:     s.RatingKey,
			Title:      s.label(),
			Device:     s.device(),
			Position:   time.Duration(s.ViewOffset) * time.Millisecond,
			PositionAt: time.Now(),
			Duration:   time.Duration(s.Duration) * time.Millisecond,
			Paused:     s.Player.State == "paused",
			Local:      s.Player.Local,
			Episode:    s.Type == "episode",
			Finale:     w.finale(ctx, s),
		})
		return
	}
}

// listed reports whether Plex lists a session, recording the kind of
// each one it lists. A cached kind means it was listed at the last look:
// the snapshot forgets those Plex stops listing. A failed lookup
// counts as listed: being unsure must not stop throttling.
func (w *PlexWatcher) listed(ctx context.Context, sessionKey string) bool {
	if _, ok := w.cachedKind(sessionKey); ok {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, detailTimeout)
	defer cancel()
	sessions, err := w.fetchSessions(ctx)
	if err != nil {
		slog.Warn("checking a new session", "session", sessionKey, "error", err)
		return true
	}
	found := false
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range sessions {
		if s.SessionKey == "" {
			continue
		}
		w.kinds[s.SessionKey] = kindOf(s)
		found = found || s.SessionKey == sessionKey
	}
	return found
}

func (w *PlexWatcher) cachedKind(sessionKey string) (plexKind, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v, ok := w.kinds[sessionKey]
	return v, ok
}

// plexKind is what the filters need to know about a session that its
// notifications don't say.
type plexKind struct{ local, audio bool }

// kindOf reads it from the session list. Plex reports music, and
// audiobooks and podcasts kept in a music library, as tracks.
func kindOf(s plexSession) plexKind {
	return plexKind{local: s.Player.Local, audio: s.Type == "track"}
}

// exempt reports whether this server's settings leave a session out.
func (w *PlexWatcher) exempt(k plexKind) bool {
	return w.SkipLocalPlayback && k.local || w.SkipAudioPlayback && k.audio
}

// Snapshot lists the sessions Plex reports as playing, filtered as the
// event stream is.
func (w *PlexWatcher) Snapshot(ctx context.Context) ([]Session, error) {
	sessions, err := w.fetchSessions(ctx)
	if err != nil {
		return nil, err
	}

	present := make(map[string]bool, len(sessions))
	active := make([]Session, 0, len(sessions))
	now := time.Now()
	for _, s := range sessions {
		if s.SessionKey == "" {
			continue
		}
		present[s.SessionKey] = true
		if !plexStateCounts(s.Player.State) {
			continue
		}
		if w.exempt(kindOf(s)) {
			continue
		}
		// Only this poll notices an abandoned pause: the stream sends one
		// "paused" notification and then nothing.
		if !w.paused.counts(s.SessionKey, s.Player.State == "paused", time.Duration(s.ViewOffset)*time.Millisecond, now) {
			continue
		}
		active = append(active, Session{
			Key: s.SessionKey, ItemID: s.RatingKey, Title: s.label(), Device: s.device(),
			Position:   time.Duration(s.ViewOffset) * time.Millisecond,
			PositionAt: time.Now(),
			Duration:   time.Duration(s.Duration) * time.Millisecond,
			Paused:     s.Player.State == "paused",
			Local:      s.Player.Local,
			Episode:    s.Type == "episode",
			Finale:     w.finale(ctx, s),
		})
	}
	w.paused.retain(present)

	// Drop entries for sessions that have ended, so they don't pile up.
	w.mu.Lock()
	for key := range w.lastPos {
		if !present[key] {
			delete(w.lastPos, key)
		}
	}
	for key := range w.kinds {
		if !present[key] {
			delete(w.kinds, key)
		}
	}
	for _, s := range sessions {
		if s.SessionKey != "" {
			w.kinds[s.SessionKey] = kindOf(s)
		}
	}
	w.mu.Unlock()

	return active, nil
}

// plexSession is the subset of /status/sessions this app reads.
type plexSession struct {
	SessionKey string `json:"sessionKey"`
	// Title is the episode or film; the show and its numbering make
	// "Andor S1E4".
	Title            string `json:"title"`
	GrandparentTitle string `json:"grandparentTitle"`
	// RatingKey is the item; GrandparentRatingKey its show.
	RatingKey            string `json:"ratingKey"`
	GrandparentRatingKey string `json:"grandparentRatingKey"`
	Index                int    `json:"index"`
	ParentIndex          int    `json:"parentIndex"`
	Type                 string `json:"type"`
	// Both in milliseconds.
	ViewOffset int64 `json:"viewOffset"`
	Duration   int64 `json:"duration"`
	Player     struct {
		Local  bool   `json:"local"`
		State  string `json:"state"`
		Title  string `json:"title"`
		Device string `json:"device"`
	} `json:"Player"`
}

// label renders what is playing the way Plex's own clients do: a show
// with its episode numbering, or just the title for anything else.
func (s plexSession) label() string {
	if s.Type == "episode" && s.GrandparentTitle != "" {
		if s.ParentIndex > 0 && s.Index > 0 {
			return fmt.Sprintf("%s S%dE%d", s.GrandparentTitle, s.ParentIndex, s.Index)
		}
		return s.GrandparentTitle
	}
	return s.Title
}

// device prefers the player's name ("Living Room TV") to its hardware
// type ("Chromecast").
func (s plexSession) device() string {
	if s.Player.Title != "" {
		return s.Player.Title
	}
	return s.Player.Device
}

// plexStateCounts says which states mean a session exists, for both the
// socket and snapshot paths. Paused counts; for how long is
// pausedTracker's job.
func plexStateCounts(state string) bool {
	return state == "playing" || state == "buffering" || state == "paused"
}

// fetchSessions reads /status/sessions, which has what notifications
// lack: locality and player detail.
func (w *PlexWatcher) fetchSessions(ctx context.Context) ([]plexSession, error) {
	var out struct {
		MediaContainer struct {
			Metadata []plexSession `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	err := getJSON(ctx, w.BaseURL+"/status/sessions", func(r *http.Request) {
		r.Header.Set("X-Plex-Token", w.Token)
	}, &out)
	if err != nil {
		return nil, err
	}
	return out.MediaContainer.Metadata, nil
}

// sessionKind cross-references /status/sessions for what the given
// session's notifications don't say.
func (w *PlexWatcher) sessionKind(ctx context.Context, sessionKey string) (plexKind, error) {
	sessions, err := w.fetchSessions(ctx)
	if err != nil {
		return plexKind{}, err
	}
	for _, s := range sessions {
		if s.SessionKey == sessionKey {
			return kindOf(s), nil
		}
	}
	return plexKind{}, fmt.Errorf("session %s not found in current sessions", sessionKey)
}

func plexWebSocketURL(baseURL, token string) string {
	return webSocketBase(baseURL) + "/:/websockets/notifications?X-Plex-Token=" + url.QueryEscape(token)
}

// Connection reports this watcher's live connection health.
func (w *PlexWatcher) Connection() ConnectionState { return w.conn.Connection() }

// finale reports whether an episode is its show's last in the library,
// which is all autoplay can play next.
func (w *PlexWatcher) finale(ctx context.Context, s plexSession) bool {
	if s.Type != "episode" || s.RatingKey == "" || s.GrandparentRatingKey == "" {
		return false
	}
	return w.finales.lookup(s.RatingKey, func() (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, detailTimeout)
		defer cancel()
		var out struct {
			MediaContainer struct {
				Metadata []struct {
					Index       int `json:"index"`
					ParentIndex int `json:"parentIndex"`
				} `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		err := getJSON(ctx, w.BaseURL+"/library/metadata/"+url.PathEscape(s.GrandparentRatingKey)+"/allLeaves", func(r *http.Request) {
			r.Header.Set("X-Plex-Token", w.Token)
		}, &out)
		if err != nil {
			return false, err
		}
		show := make([]episodeNumber, 0, len(out.MediaContainer.Metadata))
		for _, e := range out.MediaContainer.Metadata {
			show = append(show, episodeNumber{e.ParentIndex, e.Index})
		}
		return isFinale(episodeNumber{s.ParentIndex, s.Index}, show), nil
	})
}
