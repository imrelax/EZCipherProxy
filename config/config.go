package config

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/joho/godotenv"
)

type Config struct {
	Port, BackendAPIURL, AESKey, CORSOrigin, AllowedOrigins             string
	RequestTimeout, EnableLogging, DebugMode, AllowedPaymentNotifyPaths string
	PathPrefix, ApiPrefix                                               string
	Backend                                                             *url.URL
	MaxRequestBodyBytes                                                 int64
	SubscriptionAllowedPaths                                            string
	Timeout                                                             time.Duration
	Logging, Debug                                                      bool
	MaxIdleConns                                                        int
	IdleConnTimeout                                                     time.Duration
	RateLimitEnabled, ConcurrencyLimitEnabled                           bool
	RateLimitPerSecond, RateLimitBurst, MaxConcurrentRequests           int
}

var AppConfig *Config

func LoadConfig() {
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		log.Fatalf("读取 .env 失败: %v", err)
	}
	c, err := Parse(os.LookupEnv)
	if err != nil {
		log.Fatal(err)
	}
	AppConfig = c
	log.Printf("配置加载成功，监听端口 %s，请求超时 %s", c.Port, c.Timeout)
}

// Parse validates configuration before the server starts.
func Parse(lookup func(string) (string, bool)) (*Config, error) {
	get := func(k, fallback string) string {
		if v, ok := lookup(k); ok {
			return v
		}
		return fallback
	}
	c := &Config{
		Port: get("PORT", "3000"), BackendAPIURL: get("BACKEND_API_URL", ""),
		AESKey: get("AES_KEY", ""), CORSOrigin: get("CORS_ORIGIN", "*"),
		AllowedOrigins: get("ALLOWED_ORIGINS", "*"), RequestTimeout: get("REQUEST_TIMEOUT", "30000"),
		EnableLogging: get("ENABLE_LOGGING", "false"), DebugMode: get("DEBUG_MODE", "false"),
		AllowedPaymentNotifyPaths: get("ALLOWED_PAYMENT_NOTIFY_PATHS", ""),
		PathPrefix:                get("PATH_PREFIX", ""), ApiPrefix: get("API_PREFIX", "/api/v1"),
	}
	c.SubscriptionAllowedPaths = get("SUBSCRIPTION_ALLOWED_PATHS", "")
	body, bodyErr := strconv.ParseInt(get("MAX_REQUEST_BODY_BYTES", "8388608"), 10, 64)
	if bodyErr != nil || body <= 0 {
		return nil, fmt.Errorf("MAX_REQUEST_BODY_BYTES 必须为正整数")
	}
	c.MaxRequestBodyBytes = body
	for _, p := range split(c.SubscriptionAllowedPaths) {
		if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.Contains(p, "//") || strings.ContainsAny(p, "?#%\\") {
			return nil, fmt.Errorf("SUBSCRIPTION_ALLOWED_PATHS 必须为有效的后端绝对路径")
		}
	}

	port, err := strconv.Atoi(c.Port)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("PORT 必须为 1–65535 的整数")
	}
	if len(c.AESKey) != 16 || !utf8.ValidString(c.AESKey) {
		return nil, fmt.Errorf("AES_KEY 必须为 16 字节 UTF-8 字符串")
	}
	u, err := url.Parse(c.BackendAPIURL)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("BACKEND_API_URL 必须为不含凭据、查询和片段的 HTTP(S) 地址")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	c.Backend = u
	c.BackendAPIURL = u.String()
	for name, ptr := range map[string]*string{"PATH_PREFIX": &c.PathPrefix, "API_PREFIX": &c.ApiPrefix} {
		if *ptr != "" && !strings.HasPrefix(*ptr, "/") {
			return nil, fmt.Errorf("%s 必须以 / 开头", name)
		}
		*ptr = strings.TrimRight(*ptr, "/")
		if strings.Contains(*ptr, "..") || strings.Contains(*ptr, "//") || strings.ContainsAny(*ptr, "?#%") {
			return nil, fmt.Errorf("%s 路径无效", name)
		}
	}
	ms, err := strconv.ParseInt(c.RequestTimeout, 10, 32)
	if err != nil || ms <= 0 {
		return nil, fmt.Errorf("REQUEST_TIMEOUT 必须为正整数毫秒")
	}
	c.Timeout = time.Duration(ms) * time.Millisecond
	c.RateLimitEnabled, err = strconv.ParseBool(get("ENABLE_RATE_LIMIT", "false"))
	if err != nil {
		return nil, fmt.Errorf("ENABLE_RATE_LIMIT 必须为布尔值")
	}
	c.RateLimitPerSecond, err = strconv.Atoi(get("RATE_LIMIT_PER_SECOND", "10"))
	if err != nil || c.RateLimitPerSecond < 1 || c.RateLimitPerSecond > 1000000 {
		return nil, fmt.Errorf("RATE_LIMIT_PER_SECOND 必须为 1–1000000 的整数")
	}
	c.RateLimitBurst, err = strconv.Atoi(get("RATE_LIMIT_BURST", "20"))
	if err != nil || c.RateLimitBurst < 1 || c.RateLimitBurst > 1000000 {
		return nil, fmt.Errorf("RATE_LIMIT_BURST 必须为 1–1000000 的整数")
	}

	c.ConcurrencyLimitEnabled, err = strconv.ParseBool(get("ENABLE_CONCURRENCY_LIMIT", "false"))
	if err != nil {
		return nil, fmt.Errorf("ENABLE_CONCURRENCY_LIMIT 必须为布尔值")
	}
	c.MaxConcurrentRequests, err = strconv.Atoi(get("MAX_CONCURRENT_REQUESTS", "100"))
	if err != nil || c.MaxConcurrentRequests < 1 || c.MaxConcurrentRequests > 1000000 {
		return nil, fmt.Errorf("MAX_CONCURRENT_REQUESTS 必须为 1–1000000 的整数")
	}

	for name, ptr := range map[string]*bool{"ENABLE_LOGGING": &c.Logging, "DEBUG_MODE": &c.Debug} {
		val := c.EnableLogging
		if name == "DEBUG_MODE" {
			val = c.DebugMode
		}
		b, err := strconv.ParseBool(val)
		if err != nil {
			return nil, fmt.Errorf("%s 必须为布尔值", name)
		}
		*ptr = b
	}
	c.MaxIdleConns, err = strconv.Atoi(get("MAX_IDLE_CONNS", "100"))
	if err != nil || c.MaxIdleConns < 1 {
		return nil, fmt.Errorf("MAX_IDLE_CONNS 必须为正整数")
	}
	c.IdleConnTimeout, err = time.ParseDuration(get("IDLE_CONN_TIMEOUT", "90s"))
	if err != nil || c.IdleConnTimeout <= 0 {
		return nil, fmt.Errorf("IDLE_CONN_TIMEOUT 必须为正时间，例如 90s")
	}
	if c.CORSOrigin != "*" {
		if len(c.GetAllowedOrigins()) == 0 {
			return nil, fmt.Errorf("ALLOWED_ORIGINS 白名单不能为空")
		}
		for _, origin := range c.GetAllowedOrigins() {
			o, err := url.Parse(origin)
			if err != nil || o == nil || (o.Scheme != "http" && o.Scheme != "https") || o.Hostname() == "" || o.User != nil || o.Path != "" || o.RawQuery != "" || o.Fragment != "" {
				return nil, fmt.Errorf("ALLOWED_ORIGINS 必须为明确的 HTTP(S) 来源")
			}
		}
	}
	for _, p := range c.GetAllowedPaymentNotifyPaths() {
		if !strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.ContainsAny(p, "?#%") || strings.Contains(p, "//") {
			return nil, fmt.Errorf("ALLOWED_PAYMENT_NOTIFY_PATHS 必须填写不含 query 的绝对路径")
		}
	}
	return c, nil
}

func (c *Config) GetAllowedOrigins() []string { return split(c.AllowedOrigins) }
func (c *Config) IsOriginAllowed(origin string) bool {
	for _, o := range c.GetAllowedOrigins() {
		if o == "*" || o == origin {
			return true
		}
	}
	return false
}
func (c *Config) GetAllowedPaymentNotifyPaths() []string { return split(c.AllowedPaymentNotifyPaths) }
func (c *Config) IsPaymentNotifyPath(path string) bool {
	for _, p := range c.GetAllowedPaymentNotifyPaths() {
		if p == path {
			return true
		}
	}
	return false
}

// IsPaymentNotifyEndpoint identifies the public Xboard payment callback route
// family so unknown callback paths can be rejected without requiring PATH_PREFIX.
func (c *Config) IsPaymentNotifyEndpoint(path string) bool {
	base := strings.TrimRight(c.ApiPrefix, "/") + "/guest/payment/notify"
	return path == base || strings.HasPrefix(path, base+"/")
}

func split(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// IsSubscriptionPath identifies configured subscription paths, including incomplete ones.
func (c *Config) IsSubscriptionPath(path string) bool {
	for _, prefix := range split(c.SubscriptionAllowedPaths) {
		prefix = strings.TrimRight(prefix, "/")
		if prefix != "" && (path == prefix || strings.HasPrefix(path, prefix+"/")) {
			return true
		}
	}
	return false
}

// SubscriptionPathAllowed accepts one nonempty token segment after a configured
// backend subscription path. The backend remains authoritative for token validity.
func (c *Config) SubscriptionPathAllowed(path string) bool {
	for _, prefix := range split(c.SubscriptionAllowedPaths) {
		prefix = strings.TrimRight(prefix, "/")
		if prefix == "" || !strings.HasPrefix(path, prefix+"/") {
			continue
		}
		token := strings.TrimPrefix(path, prefix+"/")
		if len(token) < 16 || len(token) > 128 {
			continue
		}
		validToken := true
		for _, b := range []byte(token) {
			if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '_' && b != '-' {
				validToken = false
				break
			}
		}
		if validToken {
			return true
		}
	}
	return false
}
