package clients

import (
	"context"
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

	// Without credentials (auth bypassed for local clients), no sign-in.
	if username == "" && password == "" {
		return qbittorrentSetLimits(ctx, newHTTPClient(RequestTimeout), baseURL, downloadLimitKBps, uploadLimitKBps)
	}
	client, err := qbittorrentSignedIn(ctx, baseURL, username, password, false)
	if err != nil {
		return err
	}
	err = qbittorrentSetLimits(ctx, client, baseURL, downloadLimitKBps, uploadLimitKBps)
	if errors.Is(err, errQBittorrentSignedOut) {
		// The session expired, or qBittorrent restarted: sign in again, once.
		if client, err = qbittorrentSignedIn(ctx, baseURL, username, password, true); err != nil {
			return err
		}
		err = qbittorrentSetLimits(ctx, client, baseURL, downloadLimitKBps, uploadLimitKBps)
	}
	return err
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
	form := url.Values{"limit": {strconv.FormatInt(limitBytesPerSec, 10)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusForbidden, http.StatusUnauthorized:
		return fmt.Errorf("%w (status %d)", errQBittorrentSignedOut, resp.StatusCode)
	default:
		return fmt.Errorf("server responded with unexpected status %d", resp.StatusCode)
	}
}
