package api

import (
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/sharepw"
)

var expirations = map[string]time.Duration{"1h": time.Hour, "1d": 24 * time.Hour, "1w": 7 * 24 * time.Hour, "never": 0}

var tokenRe = regexp.MustCompile(`^[a-f0-9]{16}$`)

func (s *Server) ownedReview(c *gin.Context) (*sessionT, *db.ReviewRow, bool) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return nil, nil, false
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return nil, nil, false
	}
	if r == nil || (r.UserID != sess.User.ID && sess.User.Role != "admin") {
		jsonErr(c, 404, "Review not found")
		return nil, nil, false
	}
	return sess, r, true
}

func (s *Server) postShare(c *gin.Context) {
	sess, r, ok := s.ownedReview(c)
	if !ok {
		return
	}
	if r.Status != "done" {
		jsonErr(c, 409, "Only completed reviews can be shared")
		return
	}
	var expiration, password string
	var hasExpiration bool
	if strings.Contains(c.GetHeader("Content-Type"), "application/json") {
		var body map[string]any
		if json.NewDecoder(c.Request.Body).Decode(&body) == nil {
			expiration, hasExpiration = body["expiration"].(string)
			password, _ = body["password"].(string)
		}
	}
	var expiresAt *time.Time
	if d, known := expirations[expiration]; known && d > 0 {
		t := time.Now().Add(d)
		expiresAt = &t
	}
	var hash *string
	if password != "" {
		h, err := sharepw.Hash(password)
		if err != nil {
			internal(c, "Failed to hash password", err)
			return
		}
		hash = &h
	}
	token, exp, storedHash, existed, err := s.DB.ShareReview(c.Request.Context(), r.ID, expiresAt, hash)
	if err != nil {
		internal(c, "Failed to share review", err)
		return
	}
	hasPw := storedHash != nil
	// An existing link (created meanwhile, e.g. in another tab) is returned
	// only when it accepts the requested password and expires no later.
	wrongPassword := password != "" && (storedHash == nil || !sharepw.Verify(password, *storedHash))
	if existed && (wrongPassword || (expiresAt != nil && (exp == nil || time.Time(*exp).After(expiresAt.Add(time.Minute))))) {
		jsonErr(c, 409, "A share link with other settings already exists. Revoke it first.")
		return
	}
	expLabel := "never"
	if hasExpiration && expiration != "" {
		expLabel = expiration
	}
	audit(s, r.ID, sess, "share.created", map[string]any{"expiration": expLabel, "hasPassword": hasPw})
	writeJSON(c, 200, gin.H{"shareToken": token, "shareUrl": "/shared/" + token, "expiresAt": exp, "hasPassword": hasPw})
}

func (s *Server) deleteShare(c *gin.Context) {
	sess, r, ok := s.ownedReview(c)
	if !ok {
		return
	}
	if err := s.DB.UnshareReview(c.Request.Context(), r.ID); err != nil {
		internal(c, "Failed to revoke share", err)
		return
	}
	audit(s, r.ID, sess, "share.revoked", nil)
	c.Status(204)
}

type sharedView struct {
	ID          string          `json:"id"`
	Status      string          `json:"status"`
	Provider    string          `json:"provider"`
	ReviewMode  string          `json:"reviewMode"`
	FileName    *string         `json:"fileName"`
	CreatedAt   db.ISOTime      `json:"createdAt"`
	Feedback    json.RawMessage `json:"feedback"`
	UserName    string          `json:"userName"`
	Annotations map[string]any  `json:"annotations"`
	CanComment  bool            `json:"canComment"`
}

func (s *Server) getShared(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	token := c.Param("token")
	if !tokenRe.MatchString(token) {
		jsonErr(c, 400, "Invalid share token")
		return
	}
	ctx := c.Request.Context()
	meta, err := s.DB.GetSharedReviewMeta(ctx, token)
	if errors.Is(err, db.ErrNotFound) {
		jsonErr(c, 404, "Shared review not found")
		return
	}
	if err != nil {
		internal(c, "Failed to load shared review", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	if meta.Expired {
		jsonErr(c, 410, "This share link has expired")
		return
	}
	if meta.HasPassword {
		writeJSON(c, 401, gin.H{"passwordRequired": true})
		return
	}
	c.Writer.Header().Del("Cache-Control")
	r, err := s.DB.GetSharedReviewFull(ctx, token)
	if errors.Is(err, db.ErrNotFound) {
		jsonErr(c, 404, "Shared review not found")
		return
	}
	if err != nil {
		internal(c, "Failed to load shared review", err)
		return
	}
	// The former route returned the raw annotations (with internal user ids);
	// the port returns them sanitized, like the password route does.
	writeJSON(c, 200, sharedView{r.ID, r.Status, r.Provider, r.ReviewMode, r.FileName, r.CreatedAt, r.Feedback, r.UserName,
		db.SanitizeAnnotations(db.ParseAnnotations(r.Annotations)), isSupervisorRole(sess)})
}

func (s *Server) verifyShared(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	token := c.Param("token")
	if !tokenRe.MatchString(token) {
		jsonErr(c, 400, "Invalid share token")
		return
	}
	body, ok := bindJSON(c, "Invalid request body")
	if !ok {
		return
	}
	if body == nil {
		jsonErr(c, 400, "Invalid request body")
		return
	}
	password, _ := body["password"].(string)
	if password == "" {
		jsonErr(c, 400, "Password is required")
		return
	}
	c.Header("Cache-Control", "no-store")
	if allowed, retry := s.ShareLimit.Allow(token + ":" + sess.User.ID); !allowed {
		ra := retry
		if ra <= 0 {
			ra = int(math.Ceil(s.ShareLimit.Window().Seconds()))
		}
		c.Header("Retry-After", strconv.Itoa(ra))
		writeJSON(c, 429, gin.H{"error": "Too many password attempts. Try again later.", "passwordRequired": true, "retryAfter": retry})
		return
	}
	ctx := c.Request.Context()
	r, err := s.DB.GetReviewByShareToken(ctx, token)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		internal(c, "Failed to load shared review", err)
		return
	}
	if r == nil {
		jsonErr(c, 404, "Shared review not found")
		return
	}
	if r.ShareExpiresAt != nil && time.Time(*r.ShareExpiresAt).Before(time.Now()) {
		jsonErr(c, 410, "This share link has expired")
		return
	}
	if r.SharePasswordHash == nil || *r.SharePasswordHash == "" {
		jsonErr(c, 400, "This share link is not password protected")
		return
	}
	if !sharepw.Verify(password, *r.SharePasswordHash) {
		writeJSON(c, 401, gin.H{"error": "Incorrect password", "passwordRequired": true})
		return
	}
	writeJSON(c, 200, sharedView{r.ID, r.Status, r.Provider, r.ReviewMode, r.FileName, r.CreatedAt, r.Feedback, r.UserName,
		db.SanitizeAnnotations(db.ParseAnnotations(r.Annotations)), isSupervisorRole(sess)})
}
