package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"EZ-Encrypt-Middleware/config"
	"EZ-Encrypt-Middleware/proxy"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

var version = "dev"

var requestIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-version") {
		log.Printf("EZCipherProxy version=%s", version)
		return
	}
	log.Printf("EZCipherProxy version=%s", version)
	config.LoadConfig()
	cfg := config.AppConfig
	if !cfg.Debug {
		gin.SetMode(gin.ReleaseMode)
	}
	p := proxy.New(cfg)
	srv := &http.Server{
		Addr: ":" + cfg.Port, Handler: newRouterWithProxy(cfg, p),
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: cfg.Timeout + 60*time.Second, IdleTimeout: 90 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.MetricsListen != "" {
		listener, err := net.Listen("tcp", cfg.MetricsListen)
		if err != nil {
			log.Fatalf("监控监听失败: %v", err)
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/metrics", p.MetricsHandler)
		metrics := &http.Server{Handler: mux, ReadHeaderTimeout: 3 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 15 * time.Second}
		defer metrics.Close()
		go func() {
			if err := metrics.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("监控服务错误: %T", err)
			}
		}()
	}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	log.Printf("监听端口 %s", cfg.Port)
	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("服务启动失败: %v", err)
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			log.Printf("优雅停机超时: %v", err)
			_ = srv.Close()
		}
	}
}

func newRouter(cfg *config.Config) *gin.Engine { return newRouterWithProxy(cfg, proxy.New(cfg)) }

func newRouterWithProxy(cfg *config.Config, p *proxy.Proxy) *gin.Engine {
	r := gin.New()
	r.Use(p.Observe)
	r.Use(func(c *gin.Context) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				log.Printf("request panic type=%T", v)
				if c.Writer.Written() {
					panic(http.ErrAbortHandler)
				}
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"code": "INTERNAL_ERROR", "error": "internal server error"})
			}
		}()
		c.Next()
	})
	r.Use(func(c *gin.Context) {
		id := c.GetHeader("X-Request-ID")
		if !requestIDPattern.MatchString(id) {
			var b [16]byte
			if _, err := rand.Read(b[:]); err == nil {
				id = hex.EncodeToString(b[:])
			} else {
				id = "unavailable"
			}
		}
		c.Request.Header.Set("X-Request-ID", id)
		c.Header("X-Request-ID", id)
		start := time.Now()
		c.Next()
		if cfg.Logging {
			log.Printf("request_id=%s method=%s status=%d duration=%s", id, c.Request.Method, c.Writer.Status(), time.Since(start))
		}
	})
	r.Use(func(c *gin.Context) {
		path := c.Request.URL.Path
		if path == "/healthz" || path == "/readyz" {
			c.Next()
			return
		}
		payment := cfg.IsPaymentNotifyPath(path) || cfg.IsPaymentNotifyEndpoint(path)
		if !payment && cfg.PathPrefix != "" && strings.HasPrefix(path, cfg.PathPrefix+"/") {
			relative := strings.TrimPrefix(path, cfg.PathPrefix)
			payment = cfg.IsPaymentNotifyPath(relative) || cfg.IsPaymentNotifyEndpoint(relative)
		}
		if !p.CheckRate(c, cfg.IsSubscriptionPath(path) && !payment, payment) {
			c.Abort()
			return
		}
		c.Next()
	})
	r.Use(func(c *gin.Context) {
		if c.Request.ContentLength > cfg.MaxRequestBodyBytes {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"code": "REQUEST_TOO_LARGE", "error": "request body too large"})
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, cfg.MaxRequestBodyBytes)
		c.Next()
	})
	cc := cors.Config{
		AllowMethods:  []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"},
		AllowHeaders:  []string{"Origin", "Content-Length", "Content-Type", "Accept", "Authorization", "X-IV", "X-Requested-With", "X-Request-ID"},
		ExposeHeaders: []string{"X-Request-ID", "Retry-After"},
	}
	if cfg.CORSOrigin == "*" {
		cc.AllowAllOrigins = true
	} else {
		cc.AllowOrigins = cfg.GetAllowedOrigins()
		cc.AllowCredentials = true
	}
	r.Use(cors.New(cc))
	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/readyz", func(c *gin.Context) {
		if !p.Ready(c.Request.Context()) {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not_ready"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})
	r.NoRoute(func(c *gin.Context) {
		path := c.Request.URL.Path
		if cfg.IsPaymentNotifyPath(path) || cfg.IsPaymentNotifyEndpoint(path) {
			p.Forward(c, path, c.Request.URL.RawQuery)
			return
		}
		if cfg.IsSubscriptionPath(path) {
			p.HandleSubscription(c, path)
			return
		}
		if cfg.PathPrefix != "" && (path == cfg.PathPrefix || strings.HasPrefix(path, cfg.PathPrefix+"/")) {
			relative := strings.TrimPrefix(path, cfg.PathPrefix)
			if cfg.IsPaymentNotifyPath(relative) || cfg.IsPaymentNotifyEndpoint(relative) {
				p.Forward(c, relative, c.Request.URL.RawQuery)
				return
			}
		}
		if !p.CheckRate(c, false, false) {
			return
		}
		if cfg.PathPrefix != "" {
			if !strings.HasPrefix(path, cfg.PathPrefix+"/") {
				c.JSON(http.StatusNotFound, gin.H{"code": "PATH_NOT_FOUND", "error": "path not found"})
				return
			}
			path = strings.TrimPrefix(path, cfg.PathPrefix)
			c.Request.URL.Path = path
			c.Request.URL.RawPath = ""
		}
		p.Handle(c)
	})
	return r
}
