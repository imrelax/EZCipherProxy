package config

import (
	"fmt"
	"log"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/joho/godotenv"
)

type Config struct {
	PaymentNotifyPathPrefixes                                           string
	UpstreamHealthPath, MetricsListen                                   string
	MaxUpstreamConnections                                              int
	SubscriptionTokenMin, SubscriptionTokenMax                          int
	TrustedProxies                                                      []netip.Prefix
	Port, BackendAPIURL, AESKey, CORSOrigin, AllowedOrigins             string
	RequestTimeout, EnableLogging, DebugMode, AllowedPaymentNotifyPaths string
	PathPrefix, ApiPrefix                                               string
	AllowedAPIPaths                                                     string
	PaymentRate, PaymentBurst, PaymentConcurrency                       int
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
	c.PaymentNotifyPathPrefixes = get("PAYMENT_NOTIFY_PATH_PREFIXES", "")
	for _, prefix := range split(c.PaymentNotifyPathPrefixes) {
		if !validRoute(prefix) || strings.TrimRight(prefix, "/") == "" {
			return nil, fmt.Errorf("PAYMENT_NOTIFY_PATH_PREFIXES 必须为非根绝对路径")
		}
	}
	for name, dest := range map[string]*int{"SUBSCRIPTION_TOKEN_MIN_LENGTH": &c.SubscriptionTokenMin, "SUBSCRIPTION_TOKEN_MAX_LENGTH": &c.SubscriptionTokenMax} {
		fallback := "16"
		if name == "SUBSCRIPTION_TOKEN_MAX_LENGTH" {
			fallback = "128"
		}
		v, err := strconv.Atoi(get(name, fallback))
		if err != nil || v < 8 || v > 512 {
			return nil, fmt.Errorf("%s 必须为 8–512 的整数", name)
		}
		*dest = v
	}
	if c.SubscriptionTokenMin > c.SubscriptionTokenMax {
		return nil, fmt.Errorf("订阅令牌长度范围无效")
	}
	for name, dest := range map[string]*int{"PAYMENT_RATE_LIMIT_PER_SECOND": &c.PaymentRate, "PAYMENT_RATE_LIMIT_BURST": &c.PaymentBurst, "PAYMENT_MAX_CONCURRENT_REQUESTS": &c.PaymentConcurrency} {
		fallback := "30"
		if name == "PAYMENT_RATE_LIMIT_BURST" {
			fallback = "60"
		}
		v, err := strconv.Atoi(get(name, fallback))
		if err != nil || v < 1 || v > 100000 {
			return nil, fmt.Errorf("%s 必须为 1–100000 的整数", name)
		}
		*dest = v
	}
	c.UpstreamHealthPath = get("UPSTREAM_HEALTH_PATH", "")
	if c.UpstreamHealthPath != "" {
		path := c.UpstreamHealthPath
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?#%\\") || strings.Contains(path, "//") {
			return nil, fmt.Errorf("UPSTREAM_HEALTH_PATH 必须为绝对路径，不含查询参数")
		}
		for _, segment := range strings.Split(path, "/") {
			if segment == "." || segment == ".." {
				return nil, fmt.Errorf("UPSTREAM_HEALTH_PATH 无效")
			}
		}
	}
	c.MetricsListen = get("METRICS_LISTEN", "")
	if c.MetricsListen != "" {
		host, port, err := net.SplitHostPort(c.MetricsListen)
		ip, ipErr := netip.ParseAddr(host)
		portNum, portErr := strconv.Atoi(port)
		if err != nil || ipErr != nil || !ip.IsLoopback() || portErr != nil || portNum < 1 || portNum > 65535 {
			return nil, fmt.Errorf("METRICS_LISTEN 必须为本机回环地址和端口")
		}
	}
	var connErr error
	c.MaxUpstreamConnections, connErr = strconv.Atoi(get("MAX_UPSTREAM_CONNECTIONS", "200"))
	if connErr != nil || c.MaxUpstreamConnections < 1 || c.MaxUpstreamConnections > 100000 {
		return nil, fmt.Errorf("MAX_UPSTREAM_CONNECTIONS 必须为 1–100000 的整数")
	}
	for _, item := range split(get("TRUSTED_PROXIES", "")) {
		if ip, err := netip.ParseAddr(item); err == nil && ip.Zone() == "" {
			c.TrustedProxies = append(c.TrustedProxies, netip.PrefixFrom(ip, ip.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(item)
		if err != nil || prefix.Bits() == 0 {
			return nil, fmt.Errorf("TRUSTED_PROXIES 必须为明确的 IP 或 CIDR")
		}
		c.TrustedProxies = append(c.TrustedProxies, prefix.Masked())
	}
	body, bodyErr := strconv.ParseInt(get("MAX_REQUEST_BODY_BYTES", "8388608"), 10, 64)
	if bodyErr != nil || body <= 0 {
		return nil, fmt.Errorf("MAX_REQUEST_BODY_BYTES 必须为正整数")
	}
	c.MaxRequestBodyBytes = body
	for _, p := range split(c.SubscriptionAllowedPaths) {
		if !validRoute(p) || strings.TrimRight(p, "/") == "" {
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
	if c.ApiPrefix == "" || !validRoute(c.ApiPrefix) {
		return nil, fmt.Errorf("API_PREFIX 必须为非根绝对路径")
	}
	// Defaults follow the existing Xboard user-facing namespaces. Other
	// backends may override the complete final path list in their deployment.
	c.AllowedAPIPaths = get("ALLOWED_API_PATHS", strings.Join([]string{c.ApiPrefix + "/user", c.ApiPrefix + "/guest", c.ApiPrefix + "/passport", c.ApiPrefix + "/client"}, ","))
	for _, path := range split(c.AllowedAPIPaths) {
		if !validRoute(path) || !strings.HasPrefix(path, c.ApiPrefix+"/") {
			return nil, fmt.Errorf("ALLOWED_API_PATHS 必须为 API_PREFIX 下的完整路径")
		}
	}
	ms, err := strconv.ParseInt(c.RequestTimeout, 10, 32)
	if err != nil || ms <= 0 {
		return nil, fmt.Errorf("REQUEST_TIMEOUT 必须为正整数毫秒")
	}
	c.Timeout = time.Duration(ms) * time.Millisecond
	c.RateLimitEnabled, err = strconv.ParseBool(get("ENABLE_RATE_LIMIT", "true"))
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

	c.ConcurrencyLimitEnabled, err = strconv.ParseBool(get("ENABLE_CONCURRENCY_LIMIT", "true"))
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
	if c.CORSOrigin != "*" && c.CORSOrigin != "restricted" {
		return nil, fmt.Errorf("CORS_ORIGIN 必须为 * 或 restricted")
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
		if !validRoute(p) || p == "/" || strings.HasSuffix(p, "/") {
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
	if path == base || strings.HasPrefix(path, base+"/") {
		return true
	}
	for _, prefix := range split(c.PaymentNotifyPathPrefixes) {
		prefix = strings.TrimRight(prefix, "/")
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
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
		if len(token) < c.SubscriptionTokenMin || len(token) > c.SubscriptionTokenMax {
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

// validRoute validates static configured paths before runtime routing.
func validRoute(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "//") || strings.ContainsAny(path, "?#%\\") {
		return false
	}
	for _, r := range path {
		if r <= 32 || r == 127 {
			return false
		}
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// IsAPIPathAllowed matches final backend API paths by segment boundary.
// An empty list denies ordinary API forwarding.
func (c *Config) IsAPIPathAllowed(path string) bool {
	if !strings.HasPrefix(path, c.ApiPrefix+"/") {
		return false
	}
	prefixes := split(c.AllowedAPIPaths)
	if len(prefixes) == 0 {
		return false
	}
	for _, prefix := range prefixes {
		prefix = strings.TrimRight(prefix, "/")
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}
