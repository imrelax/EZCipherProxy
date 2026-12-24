package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"EZ-Encrypt-Middleware/config"
	"github.com/gin-gonic/gin"
)

func TestRouterPrefixesAndHealth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg, err := config.Parse(func(k string) (string, bool) {
		switch k {
		case "BACKEND_API_URL":
			return "https://example.com", true
		case "AES_KEY":
			return "0123456789abcdef", true
		case "PATH_PREFIX":
			return "/ez/", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	r := newRouter(cfg)
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/healthz", 200}, {"/readyz", 200}, {"/ez/not-base64!", 400}, {"/ezother/path", 404}, {"/other", 404},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.status {
			t.Errorf("%s got %d want %d", tc.path, w.Code, tc.status)
		}
		if w.Header().Get("X-Request-ID") == "" {
			t.Errorf("%s missing request ID", tc.path)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	cfg, err := config.Parse(func(k string) (string, bool) {
		switch k {
		case "BACKEND_API_URL":
			return "https://example.com", true
		case "AES_KEY":
			return "0123456789abcdef", true
		case "MAX_REQUEST_BODY_BYTES":
			return "4", true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	newRouter(cfg).ServeHTTP(w, httptest.NewRequest("POST", "/anything", strings.NewReader("12345")))
	if w.Code != 413 {
		t.Fatalf("got %d", w.Code)
	}
}

func TestPaymentNotifyWhitelistBypassesPrefixAndRejectsUnknownPaths(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var backendCalls atomic.Int32
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		if os.IsPermission(err) || errors.Is(err, syscall.EPERM) {
			t.Skipf("local listener unavailable: %v", err)
		}
		t.Fatal(err)
	}
	backend := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(r.URL.RequestURI()))
	})}}
	backend.Start()
	defer backend.Close()

	allowedPath := "/api/v1/guest/payment/notify/Ezpay/ABC123"
	cfg, err := config.Parse(func(k string) (string, bool) {
		switch k {
		case "BACKEND_API_URL":
			return backend.URL, true
		case "AES_KEY":
			return "0123456789abcdef", true
		case "PATH_PREFIX":
			return "/frontend-prefix", true
		case "ALLOWED_PAYMENT_NOTIFY_PATHS":
			return allowedPath, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	r := newRouter(cfg)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, allowedPath+"?money=8", nil))
	if w.Code != http.StatusOK || w.Body.String() != allowedPath+"?money=8" {
		t.Fatalf("allowed callback got status=%d body=%q", w.Code, w.Body.String())
	}
	if backendCalls.Load() != 1 {
		t.Fatalf("backend calls after allowed callback = %d, want 1", backendCalls.Load())
	}

	for _, path := range []string{
		"/api/v1/guest/payment/notify/Ezpay/NOT-CONFIGURED",
		"/frontend-prefix/api/v1/guest/payment/notify/Ezpay/NOT-CONFIGURED",
	} {
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "PAYMENT_NOTIFY_INVALID") {
			t.Errorf("%s got status=%d body=%q", path, w.Code, w.Body.String())
		}
		if backendCalls.Load() != 1 {
			t.Errorf("unlisted callback %s reached backend", path)
		}
	}
}
