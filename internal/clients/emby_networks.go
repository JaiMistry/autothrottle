package clients

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// embyNetworks is what a server counts as its local network, and so what
// the local playback exemption goes by. The zero value is a server set up
// as it comes: private addresses.
type embyNetworks struct {
	// set: someone listed networks, which then replace private addresses.
	set           bool
	local, remote []netip.Prefix
	// proxyUnknown: the server is Jellyfin with no known proxies, so behind
	// one it takes the proxy's address for every viewer's. Emby reads the
	// viewer's own unless told not to.
	proxyUnknown bool
}

// embyNetworkConfig is the part of either server's settings this reads.
// Only Jellyfin's has KnownProxies.
type embyNetworkConfig struct {
	LocalNetworkSubnets []string  `json:"LocalNetworkSubnets"`
	KnownProxies        *[]string `json:"KnownProxies"`
}

// newEmbyNetworks reads the list the way the server does. Jellyfin takes
// "!" as an exclusion, and falls back to private addresses when nothing
// else in the list is a network. Emby does neither.
func newEmbyNetworks(cfg embyNetworkConfig, exclusions bool) embyNetworks {
	n := embyNetworks{proxyUnknown: cfg.KnownProxies != nil && len(*cfg.KnownProxies) == 0}
	for _, entry := range cfg.LocalNetworkSubnets {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		network, excluded := strings.CutPrefix(entry, "!")
		prefix, ok := parseNetwork(network)
		switch {
		case excluded && exclusions && ok:
			n.remote = append(n.remote, prefix)
		case excluded:
		case ok:
			n.local = append(n.local, prefix)
		}
		n.set = n.set || !exclusions || len(n.local) > 0
	}
	return n
}

// parseNetwork reads an address, a range (10.0.0.0/8) or one with a mask
// (10.0.0.0/255.0.0.0), all of which both servers accept.
func parseNetwork(s string) (netip.Prefix, bool) {
	s = strings.TrimSpace(s)
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	address, mask, masked := strings.Cut(s, "/")
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return netip.Prefix{}, false
	}
	bits := addr.BitLen()
	if masked {
		m, err := netip.ParseAddr(mask)
		if err != nil || !addr.Is4() || !m.Is4() {
			return netip.Prefix{}, false
		}
		b := m.As4()
		ones, size := net.IPv4Mask(b[0], b[1], b[2], b[3]).Size()
		if size == 0 {
			return netip.Prefix{}, false
		}
		bits = ones
	}
	return netip.PrefixFrom(addr, bits).Masked(), true
}

// isLocal reports whether a session's address is on the server's local
// network. By default that is loopback, private (10/8, 172.16/12,
// 192.168/16, fc00::/7) or link-local. A VPN can mislead it either way: a
// remote viewer given a private address, as WireGuard usually does, counts
// as local though the stream crosses the internet, while Tailscale's
// 100.64/10 addresses aren't private, so its viewers count as remote.
// Listing the local networks on the server settles both. An unparseable
// address is non-local: throttling when unsure only costs some speed.
func (n embyNetworks) isLocal(remoteEndPoint string) bool {
	addr, ok := embySessionAddr(remoteEndPoint)
	if !ok {
		return false
	}
	if addr.IsLoopback() {
		return true
	}
	local := addr.IsPrivate() || addr.IsLinkLocalUnicast()
	if n.set {
		local = containsAddr(n.local, addr)
	}
	return local && !containsAddr(n.remote, addr)
}

func containsAddr(networks []netip.Prefix, addr netip.Addr) bool {
	for _, p := range networks {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// embySessionAddr parses "IP", "IP:port" or a bracketed IPv6 address.
func embySessionAddr(remoteEndPoint string) (netip.Addr, bool) {
	host := strings.TrimSpace(remoteEndPoint)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return addr.Unmap().WithZone(""), err == nil
}

// embyNetworksEvery is how often the server's local networks are read
// again, for a change made there. A variable so tests can shorten it.
var embyNetworksEvery = 5 * time.Minute

// localNetworks is what the server last said its local networks are.
func (w *EmbyWatcher) localNetworks() embyNetworks {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.networks
}

// refreshNetworks reads the server's local networks when they're due. If
// they can't be read, the last known ones stand.
func (w *EmbyWatcher) refreshNetworks(ctx context.Context) {
	w.mu.Lock()
	due := time.Since(w.networksAt) >= embyNetworksEvery
	if due {
		w.networksAt = time.Now()
	}
	w.mu.Unlock()
	if !due {
		return
	}
	var cfg embyNetworkConfig
	err := getJSON(ctx, w.BaseURL+w.flavor.networkPath, func(r *http.Request) { w.flavor.setAuth(r, w.APIKey) }, &cfg)
	if err != nil {
		if ctx.Err() == nil {
			slog.Debug("reading the server's local networks", "type", w.flavor.name, "url", w.BaseURL, "error", Redact(err))
		}
		// Starting up, perhaps: ask again at the next snapshot.
		w.mu.Lock()
		w.networksAt = time.Time{}
		w.mu.Unlock()
		return
	}
	networks := newEmbyNetworks(cfg, w.flavor.networkExclusions)
	w.mu.Lock()
	w.networks = networks
	w.mu.Unlock()
}

// sharedAddressDevices is how many devices at one address look like a
// proxy rather than one machine with a few browsers on it.
const sharedAddressDevices = 3

// reportSharedAddress says so, once, when viewers seem to arrive through a
// proxy the server doesn't know: they all look local, so with the local
// playback exemption on, remote ones never count.
func (w *EmbyWatcher) reportSharedAddress(sessions []embySession) {
	networks := w.localNetworks()
	if w.OnSharedAddress == nil || !w.SkipLocalPlayback || !networks.proxyUnknown {
		return
	}
	devices := make(map[netip.Addr]map[string]bool)
	for _, s := range sessions {
		addr, ok := embySessionAddr(s.RemoteEndPoint)
		if !ok || s.DeviceID == "" || !networks.isLocal(s.RemoteEndPoint) {
			continue
		}
		if devices[addr] == nil {
			devices[addr] = make(map[string]bool)
		}
		devices[addr][s.DeviceID] = true
		if len(devices[addr]) >= sharedAddressDevices {
			w.sharedAddressOnce.Do(func() { w.OnSharedAddress(addr.String()) })
			return
		}
	}
}
