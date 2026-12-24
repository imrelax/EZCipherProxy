package proxy

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"EZ-Encrypt-Middleware/config"
	"github.com/gin-gonic/gin"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Parse(func(k string) (string, bool) {
		switch k {
		case "BACKEND_API_URL":
			return "https://example.com/base", true
		case "AES_KEY":
			return "0123456789abcdef", true
		case "REQUEST_TIMEOUT":
			return "50", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	config.AppConfig = cfg
	return cfg
}
func encrypt(t *testing.T, plain, iv string) string {
	t.Helper()
	block, err := aes.NewCipher([]byte(config.AppConfig.AESKey))
	if err != nil {
		t.Fatal(err)
	}
	b := []byte(plain)
	n := aes.BlockSize - len(b)%aes.BlockSize
	for i := 0; i < n; i++ {
		b = append(b, byte(n))
	}
	cipher.NewCBCEncrypter(block, []byte(iv)).CryptBlocks(b, b)
	return base64.URLEncoding.EncodeToString([]byte(base64.StdEncoding.EncodeToString(b)))
}
func TestResolvePath(t *testing.T) {
	cfg := testConfig(t)
	cfg.SubscriptionAllowedPaths = "/x"
	for _, tc := range []struct {
		in, path, query string
		valid           bool
	}{
		{"/user/info", "/api/v1/user/info", "", true}, {"/x/0123456789abcdef?a=1", "/x/0123456789abcdef", "a=1", true},
		{"", "", "", false}, {"../x", "", "", false}, {"/cl/../admin", "", "", false},
		{"/%2e%2e/admin", "", "", false}, {"/a//b", "", "", false}, {"/%252e%252e/a", "", "", false},
	} {
		p, q, err := ResolvePath(cfg, tc.in)
		if (err == nil) != tc.valid || p != tc.path || q != tc.query {
			t.Errorf("%q got %q %q %v", tc.in, p, q, err)
		}
	}
}
func TestForward(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := testConfig(t)
	p := New(cfg)
	p.reverse.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/base/api/v1/user/info" || r.URL.RawQuery != "page=2" || r.Header.Get("X-IV") != "" {
			t.Errorf("unexpected upstream %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	router := gin.New()
	router.NoRoute(p.Handle)
	iv := "abcdef0123456789"
	for _, tc := range []struct {
		path, iv string
		status   int
	}{
		{"/" + encrypt(t, "/user/info", iv) + "?page=2", iv, 200},
		{"/" + encrypt(t, "/user/info", iv), "bad", 400},
		{"/" + encrypt(t, "/../admin", iv), iv, 400},
		{"/not-base64!", iv, 400},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", tc.path, nil)
		r.Header.Set("X-IV", tc.iv)
		router.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("status %d want %d: %s", w.Code, tc.status, w.Body)
		}
	}
}
func TestTimeoutAndCallback(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := testConfig(t)
	cfg.AllowedPaymentNotifyPaths = "/notify"
	p := New(cfg)
	p.reverse.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/base/notify" || r.URL.RawQuery != "trade=123" {
			t.Errorf("unexpected URL %s", r.URL)
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	p.paymentReverse.Transport = p.reverse.Transport
	router := gin.New()
	router.NoRoute(func(c *gin.Context) { p.Forward(c, "/notify", c.Request.URL.RawQuery) })
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/notify?trade=123", nil))
	if w.Code != 504 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := testConfig(t)
	cfg.RateLimitEnabled = true
	cfg.RateLimitPerSecond = 1
	cfg.RateLimitBurst = 1
	p := New(cfg)
	p.reverse.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	r := gin.New()
	r.NoRoute(p.Handle)
	iv := "abcdef0123456789"
	path := "/" + encrypt(t, "/user/info", iv)
	for _, tc := range []struct {
		peer   string
		status int
	}{
		{"192.0.2.1:1000", 200}, {"192.0.2.1:2000", 429}, {"192.0.2.2:1000", 200},
	} {
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = tc.peer
		req.Header.Set("X-IV", iv)
		req.Header.Set("X-Forwarded-For", "198.51.100.1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("peer %s got %d", tc.peer, w.Code)
		}
		if tc.status == 429 && w.Header().Get("Retry-After") == "" {
			t.Error("missing Retry-After")
		}
	}
}

func TestTokenRefill(t *testing.T) {
	l := &ipLimiter{perSecond: 1, burst: 1, clients: make(map[string]*clientBucket)}
	now := time.Now()
	if l.allow("a", now) != 0 || l.allow("a", now.Add(500*time.Millisecond)) <= 0 || l.allow("a", now.Add(time.Second)) != 0 {
		t.Fatal("incorrect token refill")
	}
	l = &ipLimiter{perSecond: 10, burst: 2, clients: make(map[string]*clientBucket)}
	if l.allow("a", now) != 0 || l.allow("a", now) != 0 || l.allow("a", now) <= 0 || l.allow("a", now.Add(100*time.Millisecond)) != 0 {
		t.Fatal("incorrect burst behavior")
	}
}

func TestConcurrencyLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := testConfig(t)
	cfg.ConcurrencyLimitEnabled = true
	cfg.MaxConcurrentRequests = 1
	p := New(cfg)
	if !p.slots.TryAcquire(1) {
		t.Fatal("failed to reserve slot")
	}
	r := gin.New()
	r.NoRoute(p.Handle)
	iv := "abcdef0123456789"
	req := httptest.NewRequest("GET", "/"+encrypt(t, "/user/info", iv), nil)
	req.Header.Set("X-IV", iv)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d", w.Code)
	}
	p.slots.Release(1)
	p.reverse.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("got %d after release", w.Code)
	}
	if !p.slots.TryAcquire(1) {
		t.Fatal("slot was not released")
	}
	p.slots.Release(1)
}

func TestSubscriptionAllowlist(t *testing.T) {
	cfg := testConfig(t)
	cfg.SubscriptionAllowedPaths = "/private-subscription/"
	if p, _, err := ResolvePath(cfg, "/private-subscription/629a1fcdd4a707f35cde8423f402c8e5"); err != nil || p != "/private-subscription/629a1fcdd4a707f35cde8423f402c8e5" {
		t.Fatal(p, err)
	}
	if cfg.IsSubscriptionPath("/private-subscription-other/token") {
		t.Fatal("unrelated path matched subscription prefix")
	}
	for _, path := range []string{"/private-subscription", "/private-subscription/", "/private-subscription/token/extra"} {
		if _, _, err := ResolvePath(cfg, path); err == nil {
			t.Errorf("unexpected allowed path %s", path)
		}
	}
}

func TestSubscriptionErrorTranslation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := testConfig(t)
	cfg.SubscriptionAllowedPaths = "/private-subscription/"
	p := New(cfg)
	for _, tc := range []struct {
		status int
		code   string
	}{
		{404, "SUBSCRIPTION_INVALID"}, {403, "SUBSCRIPTION_INVALID"},
		{429, "SUBSCRIPTION_RATE_LIMITED"}, {500, "SUBSCRIPTION_UNAVAILABLE"},
		{400, "SUBSCRIPTION_REQUEST_INVALID"},
	} {
		p.reverse.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{Request: r, StatusCode: tc.status, Header: http.Header{"Location": {"/xb/private"}}, Body: io.NopCloser(strings.NewReader("XB secret /private-subscription/token"))}, nil
		})
		router := gin.New()
		router.NoRoute(p.Handle)
		iv := "abcdef0123456789"
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/"+encrypt(t, "/private-subscription/629a1fcdd4a707f35cde8423f402c8e5", iv), nil)
		r.Header.Set("X-IV", iv)
		router.ServeHTTP(w, r)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "XB secret") || w.Header().Get("Location") != "" {
			t.Errorf("status %d body %s headers %v", w.Code, w.Body, w.Header())
		}
	}
}

func TestFinalRouteProtection(t *testing.T) {
	cfg := testConfig(t)
	cfg.AllowedAPIPaths = "/api/v1/user"
	cfg.AllowedPaymentNotifyPaths = "/api/v1/guest/payment/notify/Provider/ABC123"
	cfg.SubscriptionAllowedPaths = "/private-test"
	p := New(cfg)
	calls := 0
	p.reverse.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{Request: r, StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	p.paymentReverse.Transport = p.reverse.Transport
	r := gin.New()
	r.NoRoute(p.Handle)
	iv := "abcdef0123456789"
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/user/info", 200},
		{"GET", "/user-other/info", 404},
		{"GET", "/guest/payment/notify/Provider/NOT-ALLOWED", 404},
		{"POST", "/guest/payment/notify/Provider/ABC123", 200},
		{"POST", "/private-test/0123456789abcdef", 405},
		{"GET", "/private-test/short", 404},
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, "/"+encrypt(t, tc.path, iv), nil)
		req.Header.Set("X-IV", iv)
		r.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s: got %d want %d body %s", tc.path, w.Code, tc.status, w.Body)
		}
	}
	if calls != 2 {
		t.Fatalf("unexpected upstream count: %d", calls)
	}
}

func TestInvalidPathsAndPaymentLimits(t *testing.T) {
	cfg := testConfig(t)
	cfg.RateLimitEnabled = true
	cfg.RateLimitBurst = 1
	cfg.RateLimitPerSecond = 1
	cfg.PaymentBurst = 1
	cfg.PaymentRate = 1
	cfg.AllowedPaymentNotifyPaths = "/notify/ABC123"
	p := New(cfg)
	p.reverse.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{Request: r, StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})
	p.paymentReverse.Transport = p.reverse.Transport
	r := gin.New()
	r.NoRoute(func(c *gin.Context) {
		if cfg.IsPaymentNotifyPath(c.Request.URL.Path) {
			p.Forward(c, c.Request.URL.Path, c.Request.URL.RawQuery)
			return
		}
		p.Handle(c)
	})
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/invalid!", 400}, {"/invalid!", 429}, {"/notify/ABC123", 200}, {"/notify/ABC123", 429},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.status {
			t.Fatalf("%s: got %d want %d", tc.path, w.Code, tc.status)
		}
	}
}

func TestSubscriptionUnexpectedResponse(t *testing.T) {
	cfg := testConfig(t)
	cfg.SubscriptionAllowedPaths = "/private-test"
	p := New(cfg)
	r := gin.New()
	r.NoRoute(func(c *gin.Context) { p.HandleSubscription(c, c.Request.URL.Path) })
	for _, tc := range []struct {
		status  int
		content string
		timeout bool
	}{
		{302, "text/plain", false}, {200, "text/html; charset=utf-8", false}, {0, "", true},
	} {
		p.reverse.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if tc.timeout {
				<-req.Context().Done()
				return nil, req.Context().Err()
			}
			return &http.Response{Request: req, StatusCode: tc.status, Header: http.Header{"Content-Type": {tc.content}, "Location": {"/internal"}}, Body: io.NopCloser(strings.NewReader("private backend"))}, nil
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/private-test/0123456789abcdef", nil))
		if !strings.Contains(w.Body.String(), "SUBSCRIPTION_UNAVAILABLE") || strings.Contains(w.Body.String(), "private backend") || w.Header().Get("Location") != "" {
			t.Fatalf("unexpected response %d %s", w.Code, w.Body)
		}
	}
}
