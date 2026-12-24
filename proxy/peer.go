package proxy

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Trust only a chain of explicitly configured reverse proxies. Traverse from
// the direct peer toward the client; never trust caller-supplied leftmost IPs.
func (p *Proxy) peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	peer, err := netip.ParseAddr(host)
	if err != nil || peer.Zone() != "" {
		return ""
	}
	peer = peer.Unmap()
	trusted := func(ip netip.Addr) bool {
		for _, prefix := range p.cfg.TrustedProxies {
			if prefix.Contains(ip) {
				return true
			}
		}
		return false
	}
	if !trusted(peer) {
		return peer.String()
	}
	chain := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(chain) - 1; i >= 0; i-- {
		ip, err := netip.ParseAddr(strings.TrimSpace(chain[i]))
		if err != nil || ip.Zone() != "" {
			return peer.String()
		}
		peer = ip.Unmap()
		if !trusted(peer) {
			break
		}
	}
	return peer.String()
}
