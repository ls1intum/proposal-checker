// Package api holds the HTTP handlers (port of src/app/api/**/route.ts).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/auth"
	"github.com/ls1intum/proposal-checker/server/internal/config"
	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/limits"
	"github.com/ls1intum/proposal-checker/server/internal/llm"
	"github.com/ls1intum/proposal-checker/server/internal/sessions"
	"github.com/ls1intum/proposal-checker/server/internal/uploads"
)

// Server bundles the dependencies of all handlers.
type Server struct {
	Cfg         *config.Config
	DB          *db.DB
	Auth        *auth.Service
	Sessions    *sessions.Store
	Uploads     *uploads.Store
	ReviewLimit *limits.Sliding
	ShareLimit  *limits.Sliding
	Access      *ProviderAccess
	HTTPClient  *http.Client
	Env         llm.Env
	// BG is the context of background work (pipelines); it ends at shutdown.
	BG context.Context
	wg sync.WaitGroup
	// retryLocks serializes retry admission per review (one replica).
	retryLocks sync.Map // review id -> *sync.Mutex
}

// lockRetry holds the retry lock of a review until the returned func runs.
func (s *Server) lockRetry(id string) func() {
	v, _ := s.retryLocks.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// Wait blocks until background pipelines have finished.
func (s *Server) Wait() { s.wg.Wait() }

var uuidRe = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func isUUID(s string) bool { return uuidRe.MatchString(s) }

func jsonErr(c *gin.Context, status int, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"error": msg})
}

// writeJSON writes v without HTML escaping (like Response.json).
func writeJSON(c *gin.Context, status int, v any) {
	c.Status(status)
	c.Header("Content-Type", "application/json")
	enc := json.NewEncoder(c.Writer)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func internal(c *gin.Context, msg string, err error) {
	slog.Error(msg, "error", err, "path", c.FullPath())
	jsonErr(c, http.StatusInternalServerError, msg)
}

// requireAuth mirrors src/lib/auth/helpers.ts requireAuth.
func (s *Server) requireAuth(c *gin.Context) (*auth.Session, bool) {
	sess, err := s.Auth.Lookup(c)
	if errors.Is(err, auth.ErrSessionExpired) {
		jsonErr(c, http.StatusUnauthorized, "Session expired — please re-authenticate")
		return nil, false
	}
	if err != nil {
		slog.Error("failed to validate session", "error", err)
		jsonErr(c, http.StatusServiceUnavailable, "Authentication service unavailable")
		return nil, false
	}
	if sess == nil {
		jsonErr(c, http.StatusUnauthorized, "Unauthorized")
		return nil, false
	}
	if sess.User.ID == "" {
		jsonErr(c, http.StatusForbidden, "Forbidden: missing user identity")
		return nil, false
	}
	if sess.User.Role == "" {
		jsonErr(c, http.StatusForbidden, "Forbidden: no recognized role assigned")
		return nil, false
	}
	if !db.IsErased(sess.User.ID) {
		u := sess.User
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := s.DB.UpsertUser(ctx, u.ID, u.Email, u.Name, u.Role); err != nil {
				slog.Error("user upsert failed", "error", err)
			}
		}()
	}
	return sess, true
}

// requireRole mirrors requireRole: the role or a higher one.
func (s *Server) requireRole(c *gin.Context, role string) (*auth.Session, bool) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return nil, false
	}
	if auth.RoleLevel[sess.User.Role] < auth.RoleLevel[role] {
		jsonErr(c, http.StatusForbidden, "Forbidden: insufficient role")
		return nil, false
	}
	return sess, true
}

// canAccess mirrors canAccessReview.
func canAccess(sess *auth.Session, userID string, studentID, supervisorID *string) bool {
	if sess.User.Role == "admin" {
		return true
	}
	uid := sess.User.ID
	return uid == userID || (studentID != nil && uid == *studentID) || (supervisorID != nil && uid == *supervisorID)
}

func canAccessReview(sess *auth.Session, r *db.ReviewRow) bool {
	return canAccess(sess, r.UserID, r.StudentID, r.SupervisorID)
}

// bindJSON decodes the body into map form; it writes 400 {error: msg} on failure.
func bindJSON(c *gin.Context, msg string) (map[string]any, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		jsonErr(c, http.StatusBadRequest, msg)
		return nil, false
	}
	m, ok := x.(map[string]any)
	if !ok {
		m = nil
	}
	return m, true
}

// bindAny decodes any JSON body.
func bindAny(c *gin.Context, msg string) (any, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		jsonErr(c, http.StatusBadRequest, msg)
		return nil, false
	}
	return x, true
}

func audit(s *Server, reviewID string, sess *auth.Session, action string, details map[string]any) {
	uid, email, name := sess.User.ID, sess.User.Email, sess.User.Name
	var emailPtr *string
	if email != "" {
		emailPtr = &email
	}
	s.DB.LogAuditEvent(context.Background(), reviewID, &uid, emailPtr, action, details, &name)
}

func str(m map[string]any, k string) (string, bool) {
	v, ok := m[k].(string)
	return v, ok
}

func trimLower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// sortedKeys orders keys like Object.keys: canonical array indices ascending, then the rest.
func sortedKeys(m map[string]any) []string {
	var nums, rest []string
	for k := range m {
		if indexRe.MatchString(k) && (k == "0" || k[0] != '0') && len(k) < 10 {
			nums = append(nums, k)
		} else {
			rest = append(rest, k)
		}
	}
	sort.Slice(nums, func(i, j int) bool {
		if len(nums[i]) != len(nums[j]) {
			return len(nums[i]) < len(nums[j])
		}
		return nums[i] < nums[j]
	})
	sort.Strings(rest)
	return append(nums, rest...)
}

type sessionT = auth.Session
