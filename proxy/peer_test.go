package proxy

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestTrustedProxyChain(t *testing.T) {
	cfg := testConfig(t)
	cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	p := New(cfg)
	r := httptest.NewRequest("GET", "/test", nil)
	r.RemoteAddr = "198.51.100.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	if got := p.peerIP(r); got != "198.51.100.1" {
		t.Fatal(got)
	}
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Set("X-Forwarded-For", "203.0.113.8, 198.51.100.2, 192.0.2.2")
	if got := p.peerIP(r); got != "198.51.100.2" {
		t.Fatal(got)
	}
}
