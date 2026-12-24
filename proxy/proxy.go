package proxy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"EZ-Encrypt-Middleware/config"
	"EZ-Encrypt-Middleware/utils"
	"github.com/gin-gonic/gin"
	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"
)

type Proxy struct {
	paymentReverse *httputil.ReverseProxy
	stats          proxyStats
	cfg            *config.Config
	reverse        *httputil.ReverseProxy
	limiter        *ipLimiter
	slots          *semaphore.Weighted
	paymentLimiter *ipLimiter
	paymentSlots   *semaphore.Weighted
}

type targetKey struct{}
type subscriptionKey struct{}

// New creates one connection pool and reverse proxy for all requests.
func New(cfg *config.Config) *Proxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = cfg.MaxIdleConns
	transport.MaxIdleConnsPerHost = cfg.MaxIdleConns
	transport.IdleConnTimeout = cfg.IdleConnTimeout
	transport.ResponseHeaderTimeout = cfg.Timeout
	transport.MaxConnsPerHost = cfg.MaxUpstreamConnections
	p := &Proxy{cfg: cfg}
	p.paymentLimiter = &ipLimiter{perSecond: rate.Limit(cfg.PaymentRate), burst: cfg.PaymentBurst, clients: make(map[string]*clientBucket)}
	p.paymentSlots = semaphore.NewWeighted(int64(cfg.PaymentConcurrency))
	if cfg.ConcurrencyLimitEnabled {
		p.slots = semaphore.NewWeighted(int64(cfg.MaxConcurrentRequests))
	}
	if cfg.RateLimitEnabled {
		p.limiter = &ipLimiter{perSecond: rate.Limit(cfg.RateLimitPerSecond), burst: cfg.RateLimitBurst, clients: make(map[string]*clientBucket)}
	}
	p.reverse = &httputil.ReverseProxy{
		Transport:     transport,
		FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) {
			target := r.In.Context().Value(targetKey{}).(*url.URL)
			r.Out.URL = target
			r.Out.Host = target.Host
			r.Out.Header.Del("X-IV")
			r.SetXForwarded()
			if ip := p.peerIP(r.In); ip != "" {
				r.Out.Header.Set("X-Forwarded-For", ip)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request != nil && isSubscriptionResponse(resp) && (resp.StatusCode >= 400 || (resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.StatusCode != http.StatusNotModified) || strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "text/html")) {
				if resp.StatusCode < 400 {
					resp.StatusCode = http.StatusBadGateway
					resp.Status = "502 Bad Gateway"
				}
				// Never relay the backend's error body or headers to subscription clients.
				resp.Body.Close()
				code, message := subscriptionError(resp.StatusCode)
				body, _ := json.Marshal(map[string]string{"code": code, "message": message})
				resp.Body = io.NopCloser(strings.NewReader(string(body)))
				resp.Header = make(http.Header)
				resp.Header.Set("Content-Type", "application/json; charset=utf-8")
				resp.Header.Set("Cache-Control", "no-store")
				resp.ContentLength = int64(len(body))
				resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
				resp.TransferEncoding = nil
				resp.Trailer = nil
			}
			for _, h := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Access-Control-Allow-Headers", "Access-Control-Allow-Methods", "Access-Control-Max-Age"} {
				resp.Header.Del(h)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			p.stats.upstreamErrors.Add(1)
			status := http.StatusBadGateway
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				status = http.StatusRequestEntityTooLarge
			}
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(r.Context().Err(), context.DeadlineExceeded) {
				status = http.StatusGatewayTimeout
			}
			log.Printf("upstream error request_id=%s status=%d type=%T", r.Header.Get("X-Request-ID"), status, err)
			if subscription, _ := r.Context().Value(subscriptionKey{}).(bool); subscription {
				code, message := subscriptionError(status)
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": message})
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "UPSTREAM_ERROR", "message": http.StatusText(status), "request_id": r.Header.Get("X-Request-ID")})
		},
	}
	paymentTransport := transport.Clone()
	paymentTransport.MaxConnsPerHost = cfg.PaymentConcurrency
	paymentProxy := *p.reverse
	paymentProxy.Transport = paymentTransport
	p.paymentReverse = &paymentProxy
	return p
}

func isSubscriptionResponse(resp *http.Response) bool {
	subscription, _ := resp.Request.Context().Value(subscriptionKey{}).(bool)
	return subscription
}

// subscriptionError translates upstream HTTP failures into public proxy errors.
func subscriptionError(status int) (string, string) {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return "SUBSCRIPTION_INVALID", "订阅令牌无效或已失效"
	case http.StatusTooManyRequests:
		return "SUBSCRIPTION_RATE_LIMITED", "订阅请求过于频繁"
	default:
		if status >= 500 {
			return "SUBSCRIPTION_UNAVAILABLE", "订阅服务暂时不可用"
		}
		return "SUBSCRIPTION_REQUEST_INVALID", "订阅请求无效"
	}
}

// NormalizePath rejects ambiguous paths before they reach the backend.
func NormalizePath(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "//") || strings.Contains(path, "\\") {
		return false
	}
	for _, r := range path {
		if unicode.IsControl(r) {
			return false
		}
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// ResolvePath maps a decrypted client path to the backend path.
func ResolvePath(cfg *config.Config, plain string) (string, string, error) {
	u, err := url.ParseRequestURI(plain)
	if err != nil || u.IsAbs() || u.Host != "" || strings.Contains(plain, "#") || !NormalizePath(u.Path) || strings.Contains(u.Path, "%") {
		return "", "", fmt.Errorf("invalid decrypted path")
	}
	path := u.Path
	if cfg.IsSubscriptionPath(path) {
		if !cfg.SubscriptionPathAllowed(path) {
			return "", "", fmt.Errorf("subscription path not allowed")
		}
	} else {
		path = cfg.ApiPrefix + path
	}
	return path, u.RawQuery, nil
}

func (p *Proxy) Handle(c *gin.Context) {
	if !p.CheckRate(c, false, false) {
		return
	}
	iv := c.GetHeader("X-IV")
	encoded := strings.TrimPrefix(c.Request.URL.Path, "/")
	if len(encoded) > 16384 {
		c.JSON(http.StatusBadRequest, gin.H{"code": "INVALID_PATH", "error": "invalid path"})
		return
	}
	data, err := base64.URLEncoding.DecodeString(encoded)
	if err != nil {
		p.stats.decryptFailures.Add(1)
		c.JSON(http.StatusBadRequest, gin.H{"code": "INVALID_ENCRYPTED_PATH", "error": "invalid encrypted path"})
		return
	}
	plain, err := utils.Decrypt(string(data), p.cfg.AESKey, iv)
	if err != nil {
		p.stats.decryptFailures.Add(1)
		c.JSON(http.StatusBadRequest, gin.H{"code": "INVALID_ENCRYPTED_PATH", "error": "invalid encrypted path"})
		return
	}
	path, query, err := ResolvePath(p.cfg, plain)
	if err != nil {
		if u, parseErr := url.ParseRequestURI(plain); parseErr == nil && p.cfg.IsSubscriptionPath(u.Path) {
			subscriptionErrorResponse(c, http.StatusNotFound, "SUBSCRIPTION_INVALID", "订阅地址无效或已失效")
			return
		}
		c.JSON(http.StatusBadRequest, gin.H{"code": "INVALID_PATH", "error": "invalid path"})
		return
	}
	p.Forward(c, path, joinQuery(query, c.Request.URL.RawQuery))
}

// HandleSubscription also covers invalid token attempts before forwarding.
func (p *Proxy) HandleSubscription(c *gin.Context, path string) {
	if !p.CheckRate(c, true, false) {
		return
	}
	if strings.Contains(c.Request.URL.EscapedPath(), "%") {
		subscriptionErrorResponse(c, http.StatusNotFound, "SUBSCRIPTION_INVALID", "订阅地址无效或已失效")
		return
	}
	p.Forward(c, path, c.Request.URL.RawQuery)
}

// CheckRate is idempotent within each traffic class, so invalid paths and
// valid requests consume the same entrance quota without double charging.
func (p *Proxy) CheckRate(c *gin.Context, subscription, payment bool) bool {
	key := "api-rate-checked"
	limiter := p.limiter
	if payment {
		key = "payment-rate-checked"
		limiter = p.paymentLimiter
	}
	if _, ok := c.Get(key); ok {
		return true
	}
	if limiter == nil {
		return true
	}
	ip := p.peerIP(c.Request)
	if ip == "" {
		c.JSON(http.StatusBadRequest, gin.H{"code": "INVALID_REQUEST", "error": "invalid remote address"})
		return false
	}
	if retry := limiter.allow(ip, time.Now()); retry > 0 {
		c.Header("Retry-After", strconv.FormatInt(int64((retry+time.Second-1)/time.Second), 10))
		if subscription {
			subscriptionErrorResponse(c, http.StatusTooManyRequests, "SUBSCRIPTION_RATE_LIMITED", "订阅请求过于频繁")
		} else {
			c.JSON(http.StatusTooManyRequests, gin.H{"code": "RATE_LIMIT_EXCEEDED", "error": "请求过于频繁，请稍后重试"})
		}
		return false
	}
	c.Set(key, true)
	return true
}

func (p *Proxy) acquire(c *gin.Context, subscription, payment bool) (func(), bool) {
	if !p.CheckRate(c, subscription, payment) {
		return nil, false
	}
	slots := p.slots
	if payment {
		slots = p.paymentSlots
	}
	if slots != nil {
		if !slots.TryAcquire(1) {
			c.Header("Retry-After", "1")
			if subscription {
				subscriptionErrorResponse(c, http.StatusServiceUnavailable, "SUBSCRIPTION_UNAVAILABLE", "订阅服务暂时不可用")
			} else {
				c.JSON(http.StatusServiceUnavailable, gin.H{"code": "CONCURRENCY_LIMIT_EXCEEDED", "error": "服务繁忙，请稍后重试"})
			}
			return nil, false
		}
		return func() { slots.Release(1) }, true
	}
	return func() {}, true
}

func subscriptionErrorResponse(c *gin.Context, status int, code, message string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, gin.H{"code": code, "message": message})
}

func joinQuery(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "&" + b
}

// Forward targets only the configured backend, preserving its base path.
func (p *Proxy) Forward(c *gin.Context, path, query string) {
	if c.GetHeader("Upgrade") != "" {
		c.JSON(http.StatusBadRequest, gin.H{"code": "INVALID_REQUEST", "error": "invalid upgrade"})
		return
	}
	subscription := p.cfg.IsSubscriptionPath(path)
	payment := p.cfg.IsPaymentNotifyPath(path) || p.cfg.IsPaymentNotifyEndpoint(path)
	if payment {
		if !p.CheckRate(c, false, true) {
			return
		}
		if !p.cfg.IsPaymentNotifyPath(path) || strings.Contains(c.Request.URL.EscapedPath(), "%") {
			c.JSON(http.StatusNotFound, gin.H{"code": "PAYMENT_NOTIFY_INVALID", "message": "支付回调地址无效"})
			return
		}
	} else if subscription {
		if !p.CheckRate(c, true, false) {
			return
		}
		if !p.cfg.SubscriptionPathAllowed(path) || !NormalizePath(path) {
			subscriptionErrorResponse(c, http.StatusNotFound, "SUBSCRIPTION_INVALID", "订阅地址无效或已失效")
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			subscriptionErrorResponse(c, http.StatusMethodNotAllowed, "SUBSCRIPTION_REQUEST_INVALID", "订阅请求无效")
			return
		}
	} else if !p.cfg.IsAPIPathAllowed(path) {
		c.JSON(http.StatusNotFound, gin.H{"code": "API_PATH_NOT_ALLOWED", "error": "path not found"})
		return
	}
	release, ok := p.acquire(c, subscription && !payment, payment)
	if !ok {
		return
	}
	defer release()
	if !NormalizePath(path) {
		c.JSON(http.StatusBadRequest, gin.H{"code": "INVALID_PATH", "error": "invalid path"})
		return
	}
	target := *p.cfg.Backend
	target.Path = strings.TrimRight(target.Path, "/") + path
	target.RawPath = ""
	target.RawQuery = query
	ctx, cancel := context.WithTimeout(c.Request.Context(), p.cfg.Timeout)
	// ServeHTTP 同步完成整个转发，所以此处的 defer cancel 只在响应返回后才执行；
	// 不要把它挪进 Rewrite（那里会在 ServeHTTP 返回前触发取消，导致上游请求被中断）。
	defer cancel()
	ctx = context.WithValue(ctx, targetKey{}, &target)
	ctx = context.WithValue(ctx, subscriptionKey{}, subscription && !payment)
	if payment {
		p.paymentReverse.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
		return
	}
	p.reverse.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
}

// Each peer has an independent bucket managed by the official rate package.
type clientBucket struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type ipLimiter struct {
	mu        sync.Mutex
	perSecond rate.Limit
	burst     int
	clients   map[string]*clientBucket
	sweepAt   time.Time
}

func (l *ipLimiter) allow(ip string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	const maxClients = 100000
	// Keep idle buckets until they would have fully refilled.
	idle := time.Duration(float64(time.Second)*float64(l.burst)/float64(l.perSecond)) + time.Second
	if idle < time.Minute {
		idle = time.Minute
	}
	if !now.Before(l.sweepAt) {
		for key, client := range l.clients {
			if now.Sub(client.lastSeen) >= idle {
				delete(l.clients, key)
			}
		}
		l.sweepAt = now.Add(time.Minute)
	}
	client, ok := l.clients[ip]
	if !ok {
		if len(l.clients) >= maxClients {
			return time.Minute
		}
		client = &clientBucket{limiter: rate.NewLimiter(l.perSecond, l.burst)}
		l.clients[ip] = client
	}
	client.lastSeen = now
	if client.limiter.AllowN(now, 1) {
		return 0
	}
	seconds := (1 - client.limiter.TokensAt(now)) / float64(l.perSecond)
	delay := time.Duration(seconds * float64(time.Second))
	if delay < time.Nanosecond {
		return time.Nanosecond
	}
	return delay
}
