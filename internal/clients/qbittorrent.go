package clients

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// TestQBittorrent checks that baseURL is a reachable qBittorrent WebUI,
// logging in when credentials are set. Without them (auth bypassed for
// local clients) it uses the one endpoint that needs no login.
func TestQBittorrent(ctx context.Context, baseURL, username, password string) error {
	baseURL = strings.TrimRight(baseURL, "/")

	if username == "" && password == "" {
		client := newHTTPClient(RequestTimeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v2/app/webapiVersion", nil)
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("connecting to %s: %w", baseURL, err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("server responded with unexpected status %d", resp.StatusCode)
		}
		return nil
	}

	// Always a fresh sign-in, and what it learns stands for applies too: a
	// pass lets a rejected password be tried again.
	client, err := qbittorrentLogin(ctx, baseURL, username, password)
	qbittorrentRemember(qbittorrentSessionKey(baseURL, username, password), client, err)
	return err
}

// qBittorrent bans an address after 5 failed sign-ins, for an hour by
// default, and keeps it banned after the password is fixed. So applies
// reuse one signed-in session per client and account, and a password it
// has rejected isn't sent again until it changes or a connection test
// passes with it.
var qbittorrentSessions = struct {
	sync.Mutex
	m map[string]*qbittorrentSession
}{m: map[string]*qbittorrentSession{}}

type qbittorrentSession struct {
	client   *http.Client // signed in, or nil
	rejected bool
}

var (
	errQBittorrentLoginRejected = errors.New("login rejected: username or password is incorrect")
	errQBittorrentSignedOut     = errors.New("not signed in")
)

// qbittorrentNotRetried is said of a rejected password on every apply, word
// for word, so the failure is logged once.
const qbittorrentNotRetried = ", so it won't be tried again until it's changed in Configuration or a connection test passes"

// qbittorrentSessionKey names a client and account, password included, so
// a changed password is a new key. It lives in memory only, beside the
// key that decrypts every stored password anyway.
func qbittorrentSessionKey(baseURL, username, password string) string {
	return baseURL + "\x00" + username + "\x00" + password
}

// qbittorrentRemember records a sign-in's outcome for its key. Anything
// other than a pass or a rejection (unreachable, banned) changes nothing.
func qbittorrentRemember(key string, client *http.Client, err error) {
	qbittorrentSessions.Lock()
	defer qbittorrentSessions.Unlock()
	switch {
	case err == nil:
		qbittorrentSessions.m[key] = &qbittorrentSession{client: client}
	case errors.Is(err, errQBittorrentLoginRejected):
		qbittorrentSessions.m[key] = &qbittorrentSession{rejected: true}
	}
}

// qbittorrentSignedIn returns a signed-in client for applies: the kept
// session, unless fresh asks for a new one.
func qbittorrentSignedIn(ctx context.Context, baseURL, username, password string, fresh bool) (*http.Client, error) {
	key := qbittorrentSessionKey(baseURL, username, password)
	qbittorrentSessions.Lock()
	kept := qbittorrentSessions.m[key]
	qbittorrentSessions.Unlock()
	if kept != nil && kept.rejected {
		return nil, fmt.Errorf("%w%s", errQBittorrentLoginRejected, qbittorrentNotRetried)
	}
	if kept != nil && kept.client != nil && !fresh {
		return kept.client, nil
	}
	client, err := qbittorrentLogin(ctx, baseURL, username, password)
	qbittorrentRemember(key, client, err)
	if errors.Is(err, errQBittorrentLoginRejected) {
		return nil, fmt.Errorf("%w%s", err, qbittorrentNotRetried)
	}
	return client, err
}

// SetQBittorrentLimits sets qBittorrent's global speed limits: global,
// not per-torrent, since the point is to free the link whatever is
// queued. Takes KB/s; the API wants bytes/s. 0 means unlimited.
func SetQBittorrentLimits(ctx context.Context, baseURL, username, password string, downloadLimitKBps, uploadLimitKBps int64) error {
	baseURL = strings.TrimRight(baseURL, "/")
	return qbittorrentDo(ctx, baseURL, username, password, func(client *http.Client) error {
		return qbittorrentSetLimits(ctx, client, baseURL, downloadLimitKBps, uploadLimitKBps)
	})
}

// qbittorrentDo runs do with a signed-in client, signing in again once if
// the kept session has ended: it expired, or qBittorrent restarted.
// Without credentials (auth bypassed for local clients), no sign-in.
func qbittorrentDo(ctx context.Context, baseURL, username, password string, do func(*http.Client) error) error {
	if username == "" && password == "" {
		return do(newHTTPClient(RequestTimeout))
	}
	client, err := qbittorrentSignedIn(ctx, baseURL, username, password, false)
	if err != nil {
		return err
	}
	if err = do(client); !errors.Is(err, errQBittorrentSignedOut) {
		return err
	}
	if client, err = qbittorrentSignedIn(ctx, baseURL, username, password, true); err != nil {
		return err
	}
	return do(client)
}

func qbittorrentSetLimits(ctx context.Context, client *http.Client, baseURL string, downloadLimitKBps, uploadLimitKBps int64) error {
	if err := qbittorrentSetLimit(ctx, client, baseURL, "/api/v2/transfer/setDownloadLimit", downloadLimitKBps); err != nil {
		return fmt.Errorf("setting download limit: %w", err)
	}
	if err := qbittorrentSetLimit(ctx, client, baseURL, "/api/v2/transfer/setUploadLimit", uploadLimitKBps); err != nil {
		return fmt.Errorf("setting upload limit: %w", err)
	}
	return nil
}

// qbittorrentLogin returns a client carrying the session cookie.
func qbittorrentLogin(ctx context.Context, baseURL, username, password string) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("creating cookie jar: %w", err)
	}
	client := newHTTPClient(RequestTimeout)
	client.Jar = jar

	form := url.Values{"username": {username}, "password": {password}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	// 4.x answers 200 "Ok." or 200 "Fails."; 5.x answers 204 with no body,
	// still setting the cookie, or 401 for a wrong password. Both shapes
	// must be accepted.
	switch {
	case resp.StatusCode == http.StatusNoContent:
		return client, nil
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errQBittorrentLoginRejected
	case resp.StatusCode == http.StatusForbidden:
		return nil, fmt.Errorf("login refused: too many failed attempts, this address is banned for a while")
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("server responded with unexpected status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}
	switch strings.TrimSpace(string(body)) {
	case "Ok.", "":
		return client, nil
	default:
		return nil, errQBittorrentLoginRejected
	}
}

func qbittorrentSetLimit(ctx context.Context, client *http.Client, baseURL, path string, limitKBps int64) error {
	limitBytesPerSec := limitKBps * 1024
	return qbittorrentStatus(qbittorrentPost(ctx, client, baseURL, path, url.Values{"limit": {strconv.FormatInt(limitBytesPerSec, 10)}}))
}

// SchedulerOn reads "Schedule the use of alternative rate limits".
func (QBittorrent) SchedulerOn(ctx context.Context, baseURL, username, password string) (on bool, err error) {
	baseURL = strings.TrimRight(baseURL, "/")
	err = qbittorrentDo(ctx, baseURL, username, password, func(client *http.Client) error {
		var prefs struct {
			SchedulerEnabled *bool `json:"scheduler_enabled"`
		}
		if err := qbittorrentGetJSON(ctx, client, baseURL, "/api/v2/app/preferences", &prefs); err != nil {
			return fmt.Errorf("reading preferences: %w", err)
		}
		if prefs.SchedulerEnabled == nil {
			return fmt.Errorf("reading preferences: qBittorrent didn't say whether its scheduler is on")
		}
		on = *prefs.SchedulerEnabled
		return nil
	})
	return on, err
}

// TurnOffScheduler also leaves alternative speed, which turning the
// schedule off doesn't: caught mid-schedule, it would stay slow.
func (QBittorrent) TurnOffScheduler(ctx context.Context, baseURL, username, password string) error {
	baseURL = strings.TrimRight(baseURL, "/")
	return qbittorrentDo(ctx, baseURL, username, password, func(client *http.Client) error {
		if err := qbittorrentSetPreferences(ctx, client, baseURL, map[string]bool{"scheduler_enabled": false}); err != nil {
			return fmt.Errorf("turning off the alternative speed schedule: %w", err)
		}
		return qbittorrentSwitchAlternative(ctx, client, baseURL, false)
	})
}

// SetAlternative writes both sets by name, since setDownloadLimit and
// setUploadLimit change whichever is in force.
func (QBittorrent) SetAlternative(ctx context.Context, baseURL, username, password string, normal Limits, alternative *Limits) error {
	baseURL = strings.TrimRight(baseURL, "/")
	prefs := map[string]int64{
		"dl_limit": qbittorrentBytes(normal.DownloadKBps),
		"up_limit": qbittorrentBytes(normal.UploadKBps),
	}
	if alternative != nil {
		prefs["alt_dl_limit"] = qbittorrentBytes(alternative.DownloadKBps)
		prefs["alt_up_limit"] = qbittorrentBytes(alternative.UploadKBps)
	}
	return qbittorrentDo(ctx, baseURL, username, password, func(client *http.Client) error {
		if err := qbittorrentSetPreferences(ctx, client, baseURL, prefs); err != nil {
			return fmt.Errorf("setting speed limits: %w", err)
		}
		return qbittorrentSwitchAlternative(ctx, client, baseURL, alternative != nil)
	})
}

// qbittorrentMaxKBps is the most a preference can hold: a 32-bit count of
// bytes, and a larger one would become unlimited.
const qbittorrentMaxKBps = (1<<31 - 1) / 1024

func qbittorrentBytes(kbps int64) int64 { return min(max(kbps, 0), qbittorrentMaxKBps) * 1024 }

// qbittorrentSwitchAlternative turns alternative speed on or off. 4.5 and
// later can be told which; before that it can only be toggled.
func qbittorrentSwitchAlternative(ctx context.Context, client *http.Client, baseURL string, on bool) error {
	mode := "0"
	if on {
		mode = "1"
	}
	status, err := qbittorrentPost(ctx, client, baseURL, "/api/v2/transfer/setSpeedLimitsMode", url.Values{"mode": {mode}})
	if err == nil && status == http.StatusNotFound {
		var current int
		if err := qbittorrentGetJSON(ctx, client, baseURL, "/api/v2/transfer/speedLimitsMode", &current); err != nil {
			return fmt.Errorf("reading alternative speed: %w", err)
		}
		if (current == 1) == on {
			return nil
		}
		status, err = qbittorrentPost(ctx, client, baseURL, "/api/v2/transfer/toggleSpeedLimitsMode", nil)
	}
	if err := qbittorrentStatus(status, err); err != nil {
		return fmt.Errorf("switching alternative speed: %w", err)
	}
	return nil
}

func qbittorrentSetPreferences(ctx context.Context, client *http.Client, baseURL string, prefs any) error {
	encoded, err := json.Marshal(prefs)
	if err != nil {
		return fmt.Errorf("encoding preferences: %w", err)
	}
	return qbittorrentStatus(qbittorrentPost(ctx, client, baseURL, "/api/v2/app/setPreferences", url.Values{"json": {string(encoded)}}))
}

// qbittorrentPost sends a form and returns the reply's status.
func qbittorrentPost(ctx context.Context, client *http.Client, baseURL, path string, form url.Values) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("connecting to %s: %w", baseURL, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

func qbittorrentGetJSON(ctx context.Context, client *http.Client, baseURL, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Referer", baseURL)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := qbittorrentStatus(resp.StatusCode, nil); err != nil {
		return err
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("decoding response: %w", err)
	}
	return nil
}

// qbittorrentStatus is the error in a reply, telling an ended session
// apart from any other.
func qbittorrentStatus(status int, err error) error {
	switch {
	case err != nil:
		return err
	case status == http.StatusOK:
		return nil
	case status == http.StatusForbidden || status == http.StatusUnauthorized:
		return fmt.Errorf("%w (status %d)", errQBittorrentSignedOut, status)
	}
	return fmt.Errorf("server responded with unexpected status %d", status)
}
