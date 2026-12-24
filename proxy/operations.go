package proxy

import (
	"context"
	"fmt"
	"github.com/gin-gonic/gin"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type proxyStats struct {
	readyMu                                                                                           sync.Mutex
	readyUntil                                                                                        time.Time
	readyOK                                                                                           bool
	requests, clientErrors, serverErrors, rateLimited, decryptFailures, upstreamErrors, durationNanos atomic.Uint64
	active                                                                                            atomic.Int64
}

// Observe counts requests without storing paths, origins, keys, tokens or body data.
func (p *Proxy) Observe(c *gin.Context) {
	start := time.Now()
	p.stats.requests.Add(1)
	p.stats.active.Add(1)
	defer func() {
		p.stats.active.Add(-1)
		p.stats.durationNanos.Add(uint64(time.Since(start)))
		status := c.Writer.Status()
		if status >= 400 && status < 500 {
			p.stats.clientErrors.Add(1)
		}
		if status >= 500 {
			p.stats.serverErrors.Add(1)
		}
		if status == http.StatusTooManyRequests {
			p.stats.rateLimited.Add(1)
		}
	}()
	c.Next()
}

// MetricsHandler is registered only on the optional separate loopback listener.
func (p *Proxy) MetricsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, "ezcipherproxy_requests_total %d\nezcipherproxy_requests_active %d\nezcipherproxy_client_errors_total %d\nezcipherproxy_server_errors_total %d\nezcipherproxy_rate_limited_total %d\nezcipherproxy_decrypt_failures_total %d\nezcipherproxy_upstream_errors_total %d\nezcipherproxy_request_duration_seconds_sum %.9f\n",
		p.stats.requests.Load(), p.stats.active.Load(), p.stats.clientErrors.Load(), p.stats.serverErrors.Load(), p.stats.rateLimited.Load(), p.stats.decryptFailures.Load(), p.stats.upstreamErrors.Load(), float64(p.stats.durationNanos.Load())/float64(time.Second))
}

// Ready reports process readiness by default. When configured, probe only the
// known backend path, without client headers, credentials or redirects.
func (p *Proxy) Ready(ctx context.Context) bool {
	if p.cfg.UpstreamHealthPath == "" {
		return true
	}
	p.stats.readyMu.Lock()
	defer p.stats.readyMu.Unlock()
	if time.Now().Before(p.stats.readyUntil) {
		return p.stats.readyOK
	}
	result := p.probeReady(ctx)
	p.stats.readyOK = result
	p.stats.readyUntil = time.Now().Add(3 * time.Second)
	return result
}

func (p *Proxy) probeReady(ctx context.Context) bool {
	timeout := min(p.cfg.Timeout, 3*time.Second)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	target := *p.cfg.Backend
	target.Path = strings.TrimRight(target.Path, "/") + p.cfg.UpstreamHealthPath
	target.RawPath = ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return false
	}
	resp, err := p.reverse.Transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
