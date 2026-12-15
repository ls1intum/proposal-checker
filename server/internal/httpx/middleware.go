// Package httpx contains the HTTP middleware shared by all routes: security
// headers, structured request logs, Prometheus metrics, rate limits and the
// same-origin check for state-changing requests.
package httpx

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// CSP allows only same-origin scripts (no inline scripts).
const CSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'self'"

// SecurityHeaders sets the response headers required by the AET guidelines (section 8).
func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		h.Set("Content-Security-Policy", CSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		c.Next()
	}
}

var (
	httpRequests = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "http_requests_total", Help: "HTTP requests by route, method and status.",
	}, []string{"route", "method", "status"})
	httpDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name: "http_request_duration_seconds", Help: "HTTP request latency by route and method.",
		Buckets: prometheus.DefBuckets,
	}, []string{"route", "method"})
)

// metricMethod limits the method label to known values (clients choose the
// method freely, and every new label value is a new time series).
func metricMethod(m string) string {
	switch m {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
		return m
	}
	return "other"
}

// Observe logs every request as JSON and records metrics. Query strings are not
// logged (share tokens and codes must not end up in logs).
func Observe() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		route := c.FullPath()
		if route == "" {
			if strings.HasPrefix(c.Request.URL.Path, "/api/") {
				route = "unmatched"
			} else {
				route = "spa"
			}
		}
		status := c.Writer.Status()
		d := time.Since(start)
		method := metricMethod(c.Request.Method)
		httpRequests.WithLabelValues(route, method, strconv.Itoa(status)).Inc()
		if route != "/api/review/:id/stream" {
			httpDuration.WithLabelValues(route, method).Observe(d.Seconds())
		}
		if route == "/api/health" || route == "/api/ready" || route == "spa" {
			return
		}
		lvl := slog.LevelInfo
		if status >= 500 {
			lvl = slog.LevelError
		}
		slog.Log(c.Request.Context(), lvl, "request", "method", c.Request.Method, "route", route,
			"status", status, "duration_ms", d.Milliseconds(), "request_id", c.GetString("request_id"))
	}
}

// RequestID attaches a random id used in logs.
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.GetHeader("X-Request-Id")
		if id == "" || len(id) > 64 {
			id = strconv.FormatInt(time.Now().UnixNano(), 36)
		}
		c.Set("request_id", id)
		c.Next()
	}
}

// SameOrigin rejects state-changing API requests from other sites (CSRF).
// Browsers send Origin on cross-site POST/PUT/PATCH/DELETE; requests without
// Origin and Sec-Fetch-Site (non-browser clients) still need the session cookie.
func SameOrigin(publicBase func(*http.Request) string) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		if site := c.GetHeader("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Cross-site request rejected"})
			return
		}
		if origin := c.GetHeader("Origin"); origin != "" {
			o, err1 := url.Parse(origin)
			b, err2 := url.Parse(publicBase(c.Request))
			if err1 != nil || err2 != nil || !strings.EqualFold(o.Host, b.Host) {
				c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Cross-site request rejected"})
				return
			}
		}
		c.Next()
	}
}

// IPRateLimit is a fixed-window per-client-IP limiter for public endpoints.
type IPRateLimit struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	hits   map[string]*ipWindow
}

type ipWindow struct {
	start time.Time
	n     int
}

// NewIPRateLimit allows limit requests per window and client IP.
func NewIPRateLimit(limit int, window time.Duration) *IPRateLimit {
	return &IPRateLimit{limit: limit, window: window, hits: map[string]*ipWindow{}}
}

// Allow records one request.
func (l *IPRateLimit) Allow(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	w := l.hits[ip]
	if w == nil || now.Sub(w.start) > l.window {
		if len(l.hits) > 10000 { // bound memory
			for k, v := range l.hits {
				if now.Sub(v.start) > l.window {
					delete(l.hits, k)
				}
			}
		}
		l.hits[ip] = &ipWindow{start: now, n: 1}
		return true
	}
	w.n++
	return w.n <= l.limit
}

// Middleware applies the limiter.
func (l *IPRateLimit) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !l.Allow(c.ClientIP()) {
			c.Header("Retry-After", strconv.Itoa(int(l.window.Seconds())))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "Too many requests"})
			return
		}
		c.Next()
	}
}
