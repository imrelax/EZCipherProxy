package proxy

import (
	"context"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadinessAndMetrics(t *testing.T) {
	cfg := testConfig(t)
	p := New(cfg)
	if !p.Ready(context.Background()) {
		t.Fatal("process not ready")
	}
	cfg.UpstreamHealthPath = "/health"
	for _, status := range []int{200, 302, 503} {
		p = New(cfg)
		p.reverse.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/base/health" || req.Header.Get("Authorization") != "" {
				t.Fatal("unexpected health probe")
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		if got := p.Ready(context.Background()); got != (status == 200) {
			t.Fatalf("status %d got %v", status, got)
		}
	}
	router := gin.New()
	router.Use(p.Observe)
	router.NoRoute(func(c *gin.Context) { c.Status(429) })
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/test", nil))
	w := httptest.NewRecorder()
	p.MetricsHandler(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range []string{"ezcipherproxy_requests_total 1", "ezcipherproxy_requests_active 0", "ezcipherproxy_rate_limited_total 1"} {
		if !strings.Contains(w.Body.String(), line) {
			t.Fatal(w.Body.String())
		}
	}
}
