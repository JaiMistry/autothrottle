package clients

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// What Jellyfin 10.11.0 and Emby 4.9.1 answered for each list, asked
// whether the address was in their network.
func TestEmbyNetworksReadTheListAsTheServerDoes(t *testing.T) {
	const here, tailscale = "10.88.7.1", "100.64.0.9"
	for _, c := range []struct {
		list           []string
		address        string
		jellyfin, emby bool
	}{
		{nil, here, true, true},
		{nil, tailscale, false, false},
		{[]string{"10.88.7.0/24"}, here, true, true},
		{[]string{"10.88.7.1"}, here, true, true},
		{[]string{"192.168.0.0/16"}, here, false, false},
		{[]string{"!10.88.7.0/24"}, here, false, false},
		{[]string{"10.0.0.0/8", "!10.88.7.1"}, here, false, true},
		{[]string{"not-an-ip"}, here, true, false},
		{[]string{"100.64.0.0/10"}, here, false, false},
		{[]string{"100.64.0.0/10"}, tailscale, true, true},
		{[]string{"10.88.7.0/255.255.255.0"}, here, true, true},
		// Not asked of them: this machine is always local, blanks are
		// nothing, and IPv4 can come written as IPv6.
		{[]string{"192.168.0.0/16"}, "127.0.0.1", true, true},
		{[]string{" ", ""}, here, true, true},
		{[]string{"10.88.7.0/24"}, "::ffff:10.88.7.1", true, true},
		{[]string{"fd00::/8"}, "[fd00::1]:8096", true, true},
	} {
		cfg := embyNetworkConfig{LocalNetworkSubnets: c.list}
		if got := newEmbyNetworks(cfg, flavorJellyfin.networkExclusions).isLocal(c.address); got != c.jellyfin {
			t.Errorf("Jellyfin with %q: %s local = %v, want %v", c.list, c.address, got, c.jellyfin)
		}
		if got := newEmbyNetworks(cfg, flavorEmby.networkExclusions).isLocal(c.address); got != c.emby {
			t.Errorf("Emby with %q: %s local = %v, want %v", c.list, c.address, got, c.emby)
		}
	}
}

// networkServer answers /Sessions and the network settings, which are nil
// while they can't be read.
type networkServer struct {
	mu       sync.Mutex
	settings map[string]any
	sessions []map[string]any
	asked    int
}

func (n *networkServer) set(fn func(*networkServer)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	fn(n)
}

func newNetworkServer(t *testing.T, path string) (*networkServer, *httptest.Server) {
	n := &networkServer{}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		switch r.URL.Path {
		case "/Sessions":
			_ = json.NewEncoder(rw).Encode(n.sessions)
		case path:
			n.asked++
			if n.settings == nil {
				http.Error(rw, "starting", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(rw).Encode(n.settings)
		default:
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(srv.Close)
	return n, srv
}

func playingAt(id, address string) map[string]any {
	return map[string]any{"Id": id, "DeviceId": "device-" + id, "RemoteEndPoint": address,
		"NowPlayingItem": map[string]any{"Id": "1", "Name": "Film", "Type": "Movie"}}
}

func snapshotKeys(t *testing.T, w *EmbyWatcher) map[string]bool {
	t.Helper()
	sessions, err := w.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, s := range sessions {
		out[s.Key] = s.Local
	}
	return out
}

// The exemption goes by the server's own list, follows a change to it, and
// keeps to the last one known while it can't be read.
func TestTheExemptionFollowsTheServersOwnNetworks(t *testing.T) {
	defer func(d time.Duration) { embyNetworksEvery = d }(embyNetworksEvery)
	embyNetworksEvery = 0
	for _, f := range []embyFlavor{flavorEmby, flavorJellyfin} {
		t.Run(f.name, func(t *testing.T) {
			server, srv := newNetworkServer(t, f.networkPath)
			server.sessions = []map[string]any{playingAt("lan", "192.168.1.20"), playingAt("vpn", "10.8.0.2")}
			w := newEmbyWatcher(f, srv.URL, "key", true)

			// Not readable yet: private addresses are local, as before.
			if got := snapshotKeys(t, w); len(got) != 0 {
				t.Fatalf("before the settings are known: %v", got)
			}
			server.set(func(n *networkServer) {
				n.settings = map[string]any{"LocalNetworkSubnets": []string{"192.168.1.0/24"}}
			})
			if got := snapshotKeys(t, w); len(got) != 1 || got["vpn"] {
				t.Errorf("with a list: %v, want only the VPN viewer, as remote", got)
			}
			server.set(func(n *networkServer) { n.settings = nil })
			if got := snapshotKeys(t, w); len(got) != 1 {
				t.Errorf("while it can't be read: %v, want the last list kept", got)
			}
			server.set(func(n *networkServer) { n.settings = map[string]any{"LocalNetworkSubnets": []string{}} })
			if got := snapshotKeys(t, w); len(got) != 0 {
				t.Errorf("with the list emptied: %v", got)
			}
		})
	}
}

func TestNetworksAreNotReadEverySnapshot(t *testing.T) {
	server, srv := newNetworkServer(t, flavorJellyfin.networkPath)
	server.settings = map[string]any{}
	w := NewJellyfinWatcher(srv.URL, "key", true)
	for range 5 {
		snapshotKeys(t, w)
	}
	if server.asked != 1 {
		t.Errorf("read %d times in 5 snapshots, want 1", server.asked)
	}
}

// Several devices at one address, on a Jellyfin that knows no proxy, are
// reported once. Nothing else is.
func TestAnUnknownProxyIsReportedOnce(t *testing.T) {
	behindProxy := []map[string]any{playingAt("a", "172.18.0.5"), playingAt("b", "172.18.0.5"), playingAt("c", "172.18.0.5:4100")}
	for name, c := range map[string]struct {
		flavor   embyFlavor
		exempt   bool
		settings map[string]any
		sessions []map[string]any
		want     int
	}{
		"behind an unknown proxy": {flavorJellyfin, true, map[string]any{"KnownProxies": []string{}}, behindProxy, 1},
		"the proxy is known":      {flavorJellyfin, true, map[string]any{"KnownProxies": []string{"172.18.0.5"}}, behindProxy, 0},
		"the exemption is off":    {flavorJellyfin, false, map[string]any{"KnownProxies": []string{}}, behindProxy, 0},
		"Emby reads the viewer's": {flavorEmby, true, map[string]any{}, behindProxy, 0},
		"settings unreadable":     {flavorJellyfin, true, nil, behindProxy, 0},
		"two browsers on one PC":  {flavorJellyfin, true, map[string]any{"KnownProxies": []string{}}, behindProxy[:2], 0},
		"a household abroad": {flavorJellyfin, true, map[string]any{"KnownProxies": []string{}},
			[]map[string]any{playingAt("a", "203.0.113.5"), playingAt("b", "203.0.113.5"), playingAt("c", "203.0.113.5")}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			server, srv := newNetworkServer(t, c.flavor.networkPath)
			server.settings, server.sessions = c.settings, c.sessions
			w := newEmbyWatcher(c.flavor, srv.URL, "key", c.exempt)
			var told []string
			w.OnSharedAddress = func(address string) { told = append(told, address) }
			snapshotKeys(t, w)
			snapshotKeys(t, w)
			if len(told) != c.want || c.want == 1 && told[0] != "172.18.0.5" {
				t.Errorf("told %v, want %d", told, c.want)
			}
		})
	}
}
