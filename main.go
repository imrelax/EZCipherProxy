package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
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
	srv := &http.Server{
		Addr: ":" + cfg.Port, Handler: newRouter(cfg),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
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

func newRouter(cfg *config.Config) *gin.Engine {
	r := gin.New()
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
				c.AbortWithStatus(http.StatusInternalServerError)
			}
		}()
		c.Next()
	})
	r.Use(func(c *gin.Context) {
		if c.Request.ContentLength > cfg.MaxRequestBodyBytes {
			c.AbortWithStatus(http.StatusRequestEntityTooLarge)
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, cfg.MaxRequestBodyBytes)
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
	r.GET("/readyz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ready"}) })
	p := proxy.New(cfg)
	r.NoRoute(func(c *gin.Context) {
		path := c.Request.URL.Path
		// Subscription clients cannot attach the encrypted-path IV header. Allow
		// only explicitly configured subscription paths to bypass PATH_PREFIX.
		if cfg.IsSubscriptionPath(path) {
			p.HandleSubscription(c, path)
			return
		}
		if cfg.PathPrefix != "" {
			if path != cfg.PathPrefix && !strings.HasPrefix(path, cfg.PathPrefix+"/") {
				c.JSON(http.StatusNotFound, gin.H{"error": "path not found"})
				return
			}
			path = strings.TrimPrefix(path, cfg.PathPrefix)
			if path == "" {
				c.JSON(http.StatusNotFound, gin.H{"error": "path not found"})
				return
			}
			c.Request.URL.Path = path
			c.Request.URL.RawPath = ""
		}
		if cfg.IsPaymentNotifyPath(path) {
			p.Forward(c, path, c.Request.URL.RawQuery)
			return
		}
		p.Handle(c)
	})
	return r
}
