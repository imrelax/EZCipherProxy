package config

import "testing"

func TestParse(t *testing.T) {
	base := map[string]string{"BACKEND_API_URL": "https://example.com/base/", "AES_KEY": "0123456789abcdef"}
	for _, tc := range []struct {
		name, value string
		valid       bool
	}{
		{"", "", true}, {"AES_KEY", "123456789012345", false}, {"AES_KEY", "12345678901234567", false},
		{"BACKEND_API_URL", "file:///tmp", false}, {"BACKEND_API_URL", "https://example.com/?x=1", false},
		{"PATH_PREFIX", "bad", false}, {"PATH_PREFIX", "/test/", true},
		{"REQUEST_TIMEOUT", "0", false}, {"ENABLE_LOGGING", "yes", false}, {"PORT", "3000 # port", false},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			cfg, err := Parse(func(k string) (string, bool) {
				if k == tc.name {
					return tc.value, true
				}
				v, ok := base[k]
				return v, ok
			})
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
			if err == nil && cfg.Backend.Path != "/base" {
				t.Fatalf("base path %q", cfg.Backend.Path)
			}
		})
	}
}

func TestRateLimitConfig(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"ENABLE_RATE_LIMIT", "invalid"}, {"RATE_LIMIT_PER_SECOND", "0"}, {"RATE_LIMIT_BURST", "bad"},
	} {
		_, err := Parse(func(k string) (string, bool) {
			switch k {
			case "BACKEND_API_URL":
				return "https://example.com", true
			case "AES_KEY":
				return "0123456789abcdef", true
			case tc.key:
				return tc.value, true
			}
			return "", false
		})
		if err == nil {
			t.Errorf("expected error for %s", tc.key)
		}
	}
}

func TestConcurrencyConfig(t *testing.T) {
	for _, key := range []string{"ENABLE_CONCURRENCY_LIMIT", "MAX_CONCURRENT_REQUESTS"} {
		_, err := Parse(func(k string) (string, bool) {
			switch k {
			case "BACKEND_API_URL":
				return "https://example.com", true
			case "AES_KEY":
				return "0123456789abcdef", true
			case key:
				return "invalid", true
			}
			return "", false
		})
		if err == nil {
			t.Errorf("expected error for %s", key)
		}
	}
}

func TestNewValidation(t *testing.T) {
	for _, tc := range []struct{ key, val string }{
		{"CORS_ORIGIN", "restricted"}, {"ALLOWED_ORIGINS", ""}, {"MAX_REQUEST_BODY_BYTES", "0"}, {"SUBSCRIPTION_ALLOWED_PATHS", "../bad"},
	} {
		_, err := Parse(func(k string) (string, bool) {
			if k == tc.key {
				return tc.val, true
			}
			switch k {
			case "BACKEND_API_URL":
				return "https://example.com", true
			case "AES_KEY":
				return "0123456789abcdef", true
			case "CORS_ORIGIN":
				return "restricted", true
			}
			return "", false
		})
		if err == nil {
			t.Errorf("expected rejection for %s", tc.key)
		}
	}
}

func TestWhitelistDefaultsAndValidation(t *testing.T) {
	parse := func(overrides map[string]string) (*Config, error) {
		return Parse(func(k string) (string, bool) {
			if v, ok := overrides[k]; ok {
				return v, true
			}
			v, ok := map[string]string{"BACKEND_API_URL": "https://example.com", "AES_KEY": "0123456789abcdef"}[k]
			return v, ok
		})
	}
	cfg, err := parse(nil)
	if err != nil || !cfg.IsAPIPathAllowed("/api/v1/user/info") || cfg.IsAPIPathAllowed("/api/v1/admin/info") || cfg.IsAPIPathAllowed("/api/v1/user-other/info") {
		t.Fatalf("default path policy wrong: %v", err)
	}
	cfg, err = parse(map[string]string{"ALLOWED_API_PATHS": "", "PAYMENT_NOTIFY_PATH_PREFIXES": "/callback", "ALLOWED_PAYMENT_NOTIFY_PATHS": "/callback/ABC123"})
	if err != nil || cfg.IsAPIPathAllowed("/api/v1/user/info") || !cfg.IsPaymentNotifyEndpoint("/callback/other") || cfg.IsPaymentNotifyPath("/callback/other") {
		t.Fatalf("custom path policy wrong: %v", err)
	}
	for k, v := range map[string]string{"ALLOWED_API_PATHS": "/other", "PAYMENT_NOTIFY_PATH_PREFIXES": "/", "TRUSTED_PROXIES": "0.0.0.0/0", "METRICS_LISTEN": "0.0.0.0:9090", "SUBSCRIPTION_TOKEN_MIN_LENGTH": "1"} {
		if _, err := parse(map[string]string{k: v}); err == nil {
			t.Fatalf("accepted %s", k)
		}
	}
}
