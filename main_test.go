package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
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
