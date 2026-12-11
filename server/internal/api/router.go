package api

import (
	"crypto/subtle"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/ls1intum/proposal-checker/server/internal/httpx"
	"github.com/ls1intum/proposal-checker/server/internal/llm"
)

func (s *Server) publicBase(r *http.Request) string {
	if s.Cfg.AuthURL != "" {
		return s.Cfg.AuthURL
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	host := r.Host
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" {
		host = fh
	}
	return scheme + "://" + host
}

// Router builds the HTTP handler.
func (s *Server) Router() http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	_ = r.SetTrustedProxies([]string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.1/32", "::1/128"})
	r.Use(gin.Recovery(), httpx.RequestID(), httpx.Observe(), httpx.SecurityHeaders())

	public := httpx.NewIPRateLimit(120, time.Minute)
	r.GET("/api/health", func(c *gin.Context) { writeJSON(c, 200, gin.H{"status": "ok"}) })
	r.GET("/api/ready", func(c *gin.Context) {
		if err := s.DB.Ping(c.Request.Context()); err != nil {
			writeJSON(c, 503, gin.H{"status": "unavailable"})
			return
		}
		writeJSON(c, 200, gin.H{"status": "ok"})
	})

	authG := r.Group("/api/auth", public.Middleware())
	authG.GET("/signin", s.Auth.SignIn)
	authG.GET("/callback/keycloak", s.Auth.Callback)
	authG.GET("/session", s.Auth.SessionJSON)
	authG.GET("/providers", s.Auth.Providers)
	authG.GET("/dev-login", s.Auth.DevLogin)
	authG.GET("/federated-signout", s.Auth.FederatedSignOut)

	a := r.Group("/api", httpx.SameOrigin(s.publicBase))
	a.DELETE("/account", s.deleteAccount)
	a.GET("/account/export", s.exportAccount)

	a.GET("/admin/overview", s.adminOverview)
	a.GET("/admin/analytics", s.adminAnalytics)
	a.GET("/admin/analytics/export", s.adminAnalyticsExport)
	a.GET("/admin/check-group-order", s.getCheckGroupOrder)
	a.PUT("/admin/check-group-order", s.putCheckGroupOrder)
	a.GET("/admin/check-metrics", s.adminCheckMetrics)
	a.GET("/admin/failed-reviews", s.adminFailedReviews)
	a.GET("/admin/review-templates", func(c *gin.Context) { s.listTemplates(c, "admin") })
	a.POST("/admin/review-templates", s.createTemplate)
	a.PUT("/admin/review-templates/:id", s.updateTemplate)
	a.DELETE("/admin/review-templates/:id", s.deleteTemplate)
	a.PATCH("/admin/role-config", s.patchRoleConfig)
	a.GET("/admin/severity-config", s.getSeverityConfig)
	a.PUT("/admin/severity-config", s.putSeverityConfig)
	a.GET("/supervisor/overview", s.supervisorOverview)

	a.GET("/config", s.config)
	a.POST("/preflight", s.preflight)
	a.GET("/review-templates", func(c *gin.Context) { s.listTemplates(c, "student") })
	a.GET("/severity-weights", s.severityWeights)
	a.GET("/users", s.users)
	a.GET("/guidelines/:file", s.guideline)

	a.POST("/review", s.postReview)
	a.GET("/review/:id", s.getReview)
	a.DELETE("/review/:id", s.deleteReview)
	a.POST("/review/:id/annotations", s.postAnnotations)
	a.GET("/review/:id/audit", s.getAudit)
	a.POST("/review/:id/cancel", s.cancelReview)
	a.POST("/review/:id/comments", s.postComment)
	a.PATCH("/review/:id/comments", s.patchComment)
	a.DELETE("/review/:id/comments", s.deleteCommentHandler)
	a.GET("/review/:id/conflicts", s.getConflicts)
	a.POST("/review/:id/findings", s.postFinding)
	a.GET("/review/:id/improvement", s.getImprovement)
	a.POST("/review/:id/retry", s.retryReview)
	a.GET("/review/:id/revision-summary", s.getRevisionSummary)
	a.POST("/review/:id/revision-summary", s.postRevisionSummary)
	a.POST("/review/:id/share", s.postShare)
	a.DELETE("/review/:id/share", s.deleteShare)
	a.GET("/review/:id/stream", s.stream)
	a.POST("/review/:id/version", s.postVersion)
	a.GET("/review/:id/versions", s.getVersions)
	a.POST("/review/:id/versions", s.postVersions)
	a.DELETE("/review/:id/versions", s.deleteVersions)
	a.GET("/reviews", s.listReviews)
	a.GET("/reviews/compare", s.compareReviewsHandler)
	a.GET("/shared/:token", s.getShared)
	a.POST("/shared/:token/verify", s.verifyShared)

	r.NoRoute(s.spa)
	return r
}

// guideline serves an embedded guideline file to signed-in users (replaces the
// former server-rendered guidelines page).
func (s *Server) guideline(c *gin.Context) {
	if _, ok := s.requireAuth(c); !ok {
		return
	}
	name := c.Param("file")
	switch name {
	case "proposal.md", "scientific-writing.md", "ai-transparency.md":
	default:
		jsonErr(c, 404, "Not found")
		return
	}
	text, _ := llm.Guideline(name)
	c.Data(200, "text/markdown; charset=utf-8", []byte(text))
}

// spa serves the built web client; unknown non-API paths get index.html.
func (s *Server) spa(c *gin.Context) {
	p := c.Request.URL.Path
	if strings.HasPrefix(p, "/api/") || (c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead) {
		jsonErr(c, 404, "Not found")
		return
	}
	root, err := filepath.Abs(s.Cfg.WebDir)
	if err != nil {
		jsonErr(c, 500, "Web client not available")
		return
	}
	clean := filepath.Join(root, filepath.FromSlash(filepath.Clean("/"+p)))
	if strings.HasPrefix(clean, root) {
		if st, err := os.Stat(clean); err == nil && !st.IsDir() {
			if strings.HasPrefix(p, "/assets/") {
				c.Header("Cache-Control", "public, max-age=31536000, immutable")
			}
			c.File(clean)
			return
		}
	}
	c.Header("Cache-Control", "no-cache")
	c.File(filepath.Join(root, "index.html"))
}

// MetricsHandler serves Prometheus metrics behind a bearer token.
func MetricsHandler(token string) http.Handler {
	h := promhttp.Handler()
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}
