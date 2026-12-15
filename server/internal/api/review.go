package api

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/ls1intum/proposal-checker/server/internal/auth"
	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/llm"
)

var indexRe = regexp.MustCompile(`^\d+$`)

func jsLen(s string) int { return len(utf16.Encode([]rune(s))) }

// loadReview validates the id and loads the review; it writes the error response.
func (s *Server) loadReview(c *gin.Context, id string) (*db.ReviewRow, bool) {
	if !isUUID(id) {
		jsonErr(c, 400, "Invalid review ID")
		return nil, false
	}
	r, err := s.DB.GetReviewByID(c.Request.Context(), id)
	if err != nil {
		internal(c, "Failed to load review", err)
		return nil, false
	}
	return r, true
}

func findingsCount(fb json.RawMessage) int {
	var f struct {
		Findings []json.RawMessage `json:"findings"`
	}
	_ = json.Unmarshal(fb, &f)
	return len(f.Findings)
}

func hasFeedback(r *db.ReviewRow) bool {
	return len(r.Feedback) > 0 && string(r.Feedback) != "null"
}

type reviewDetail struct {
	ID               string          `json:"id"`
	Status           string          `json:"status"`
	Provider         string          `json:"provider"`
	ReviewMode       string          `json:"reviewMode"`
	FileName         *string         `json:"fileName"`
	CreatedAt        db.ISOTime      `json:"createdAt"`
	UpdatedAt        db.ISOTime      `json:"updatedAt"`
	CompletedAt      *db.ISOTime     `json:"completedAt"`
	Feedback         json.RawMessage `json:"feedback"`
	ErrorMessage     *string         `json:"errorMessage"`
	ShareToken       *string         `json:"shareToken"`
	ShareExpiresAt   *db.ISOTime     `json:"shareExpiresAt"`
	ShareHasPassword bool            `json:"shareHasPassword"`
	Annotations      map[string]any  `json:"annotations"`
	RetryCount       int             `json:"retryCount"`
	CanRetry         bool            `json:"canRetry"`
	// Interrupted: the row says running but no worker runs it (for example after
	// a restart); retry is allowed at once.
	Interrupted    bool    `json:"interrupted"`
	IsOwner        bool    `json:"isOwner"`
	WorkflowStatus string  `json:"workflowStatus"`
	SupervisorID   *string `json:"supervisorId"`
	StudentID      *string `json:"studentId"`
	SupervisorName *string `json:"supervisorName"`
	StudentName    *string `json:"studentName"`
}

func (s *Server) getReview(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return
	}
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	body := reviewDetail{
		ID: r.ID, Status: r.Status, Provider: r.Provider, ReviewMode: r.ReviewMode, FileName: r.FileName,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, CompletedAt: r.CompletedAt, Feedback: r.Feedback,
		ErrorMessage: r.ErrorMessage, ShareToken: r.ShareToken, ShareExpiresAt: r.ShareExpiresAt,
		ShareHasPassword: r.SharePasswordHash != nil && *r.SharePasswordHash != "",
		Annotations:      db.SanitizeAnnotations(db.ParseAnnotations(r.Annotations)),
		RetryCount:       r.RetryCount, IsOwner: r.UserID == sess.User.ID,
		// Same rule as POST /retry: the uploader or an admin, with the PDF kept,
		// and a provider that still exists.
		CanRetry:       r.PdfPath != nil && *r.PdfPath != "" && (r.UserID == sess.User.ID || sess.User.Role == "admin") && llm.IsProvider(r.Provider),
		Interrupted:    r.Status == "running" && !s.Sessions.Active(r.ID),
		WorkflowStatus: r.WorkflowStatus, SupervisorID: r.SupervisorID, StudentID: r.StudentID,
		SupervisorName: r.SupervisorName, StudentName: r.StudentName,
	}
	js := llm.JSCompact(body)
	sum := md5.Sum([]byte(js))
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	c.Header("ETag", etag)
	c.Header("X-Cache", "MISS")
	if c.GetHeader("If-None-Match") == etag {
		c.Status(304)
		return
	}
	c.Data(200, "application/json", []byte(js))
}

func (s *Server) deleteReview(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return
	}
	if r == nil || (r.UserID != sess.User.ID && sess.User.Role != "admin") {
		jsonErr(c, 404, "Review not found")
		return
	}
	// Under the retry lock: a retry either sees the deleted row (its claim
	// fails) or has registered its session, which is stopped here.
	unlock := s.lockRetry(r.ID)
	if _, err := s.DB.SoftDeleteReview(c.Request.Context(), r.ID); err != nil {
		unlock()
		internal(c, "Failed to delete review", err)
		return
	}
	// Stop a running pipeline and drop the in-memory stream, which would
	// otherwise replay the result to the people named on the review.
	s.Sessions.Cancel(r.ID, "Review deleted")
	s.Sessions.Remove(r.ID)
	unlock()
	audit(s, r.ID, sess, "review.deleted", map[string]any{"fileName": r.FileName})
	writeJSON(c, 200, gin.H{"ok": true})
}

func (s *Server) postAnnotations(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return
	}
	if r == nil || r.UserID != sess.User.ID {
		jsonErr(c, 404, "Review not found")
		return
	}
	if r.Status != "done" || !hasFeedback(r) {
		jsonErr(c, 409, "Review is not complete")
		return
	}
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	raw, isObj := body["annotations"].(map[string]any)
	if !isObj {
		jsonErr(c, 400, "annotations must be an object")
		return
	}
	if len(raw) > 50 {
		jsonErr(c, 400, "Too many annotation entries")
		return
	}
	count := findingsCount(r.Feedback)
	now := db.NowISO()
	updates := map[string]db.StatusUpdate{}
	for _, key := range sortedKeys(raw) {
		value := raw[key]
		if !indexRe.MatchString(key) {
			jsonErr(c, 400, "Invalid annotation key: "+key)
			return
		}
		if idx, err := strconv.Atoi(key); err != nil || idx >= count {
			jsonErr(c, 400, "Finding index out of bounds: "+key)
			return
		}
		obj, isObj := value.(map[string]any)
		if !isObj {
			if _, isArr := value.([]any); !isArr {
				jsonErr(c, 400, "Invalid annotation value for key "+key)
				return
			}
			continue
		}
		st, present := obj["status"]
		if !present || st == nil || st == "" || st == false {
			continue
		}
		ss, _ := st.(string)
		if ss != "dismissed" && ss != "fixed" {
			jsonErr(c, 400, fmt.Sprintf("Invalid annotation status for key %s: %v", key, st))
			return
		}
		updates[key] = db.StatusUpdate{Status: ss, UpdatedAt: now}
	}
	ctx := c.Request.Context()
	if err := s.DB.SaveAnnotations(ctx, r.ID, updates); err != nil {
		internal(c, "Failed to save annotations", err)
		return
	}
	audit(s, r.ID, sess, "annotation.updated", map[string]any{"count": len(raw)})
	name := sess.User.Name
	for k, u := range updates {
		idx, _ := strconv.Atoi(k)
		s.DB.LogAnnotationChange(ctx, r.ID, idx, sess.User.ID, &name, u.Status)
	}
	writeJSON(c, 200, gin.H{"ok": true})
}

func (s *Server) getAudit(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	id := c.Param("id")
	if !isUUID(id) {
		jsonErr(c, 400, "Invalid review ID")
		return
	}
	ev, err := s.DB.GetAuditLog(c.Request.Context(), id)
	if err != nil {
		internal(c, "Failed to load audit log", err)
		return
	}
	if ev == nil {
		ev = []db.AuditLogRow{}
	}
	writeJSON(c, 200, gin.H{"events": ev})
}

func isSupervisorRole(sess *auth.Session) bool {
	return sess.User.Role == "admin" || sess.User.Role == "phd"
}

func (s *Server) getConflicts(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	if !isSupervisorRole(sess) {
		jsonErr(c, 403, "Forbidden: insufficient role")
		return
	}
	id := c.Param("id")
	if !isUUID(id) {
		jsonErr(c, 400, "Invalid review ID")
		return
	}
	// The former route returned conflicts of any review to every PhD user.
	r, ok := s.loadReview(c, id)
	if !ok {
		return
	}
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	conf, err := s.DB.GetAnnotationConflicts(c.Request.Context(), id)
	if err != nil {
		internal(c, "Failed to load conflicts", err)
		return
	}
	if conf == nil {
		conf = []db.AnnotationConflict{}
	}
	writeJSON(c, 200, gin.H{"conflicts": conf})
}

type manualLocation struct {
	Page    any    `json:"page"`
	Section any    `json:"section"`
	Quote   string `json:"quote"`
}

type manualFinding struct {
	Severity    string           `json:"severity"`
	Category    string           `json:"category"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Locations   []manualLocation `json:"locations"`
	Manual      bool             `json:"manual"`
	AddedBy     string           `json:"addedBy"`
}

func (s *Server) postFinding(c *gin.Context) {
	sess, ok := s.requireRole(c, "phd")
	if !ok {
		return
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return
	}
	if r == nil || r.Status != "done" || !hasFeedback(r) {
		jsonErr(c, 404, "Review not found or not complete")
		return
	}
	if !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	sev, _ := str(body, "severity")
	if sev != "critical" && sev != "major" && sev != "minor" && sev != "suggestion" {
		jsonErr(c, 400, "Invalid severity")
		return
	}
	cat, _ := str(body, "category")
	if cat == "" {
		jsonErr(c, 400, "Category is required")
		return
	}
	title, _ := str(body, "title")
	if title == "" || jsLen(title) > 500 {
		jsonErr(c, 400, "Title is required (max 500 chars)")
		return
	}
	desc, _ := str(body, "description")
	if desc == "" || jsLen(desc) > 5000 {
		jsonErr(c, 400, "Description is required (max 5000 chars)")
		return
	}
	locs := []manualLocation{}
	if arr, ok := body["locations"].([]any); ok {
		for _, l := range arr {
			o, ok := l.(map[string]any)
			if !ok {
				if _, isArr := l.([]any); !isArr {
					continue
				}
				o = map[string]any{}
			}
			loc := manualLocation{}
			if n, ok := o["page"].(json.Number); ok {
				loc.Page = n
			}
			if sct, ok := o["section"].(string); ok {
				loc.Section = sct
			}
			loc.Quote, _ = o["quote"].(string)
			locs = append(locs, loc)
		}
	}
	addedBy := sess.User.Name
	if addedBy == "" {
		addedBy = sess.User.Email
	}
	if addedBy == "" {
		addedBy = "Supervisor"
	}
	f := manualFinding{sev, cat, title, desc, locs, true, addedBy}
	idx, err := s.DB.AddManualFinding(c.Request.Context(), r.ID, f)
	if err != nil {
		slog.Error("failed to add finding", "error", err)
		jsonErr(c, 500, "Failed to add finding")
		return
	}
	audit(s, r.ID, sess, "finding.added", map[string]any{"findingIndex": idx, "severity": sev, "title": title})
	writeJSON(c, 200, gin.H{"ok": true, "findingIndex": idx, "finding": f})
}

// jsString mirrors String(x ?? "") for the JSON value types used as indices.
func jsString(x any) string {
	switch v := x.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	return "[object Object]"
}

func findComment(r *db.ReviewRow, findingIndex, id string) *db.Comment {
	a := db.ParseAnnotations(r.Annotations)
	for _, cm := range a[findingIndex].Comments {
		if cm.ID == id {
			c := cm
			return &c
		}
	}
	return nil
}

// commentsPrelude runs the shared checks of the comment endpoints.
func (s *Server) commentsPrelude(c *gin.Context) (*auth.Session, *db.ReviewRow, map[string]any, string, bool) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return nil, nil, nil, "", false
	}
	if !isSupervisorRole(sess) {
		jsonErr(c, 403, "Forbidden: insufficient role")
		return nil, nil, nil, "", false
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return nil, nil, nil, "", false
	}
	return sess, r, nil, "", true
}

func (s *Server) postComment(c *gin.Context) {
	sess, r, _, _, ok := s.commentsPrelude(c)
	if !ok {
		return
	}
	if r == nil || r.Status != "done" || !hasFeedback(r) {
		jsonErr(c, 404, "Review not found or not complete")
		return
	}
	if !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	fi := jsString(body["findingIndex"])
	if !indexRe.MatchString(fi) {
		jsonErr(c, 400, "Invalid findingIndex")
		return
	}
	idx, err := strconv.Atoi(fi)
	if err != nil || idx >= findingsCount(r.Feedback) {
		jsonErr(c, 400, "Finding index out of bounds")
		return
	}
	text := ""
	if t, ok := body["text"].(string); ok {
		text = strings.TrimSpace(t)
	}
	if text == "" || jsLen(text) > 2000 {
		jsonErr(c, 400, "Comment text must be 1-2000 characters")
		return
	}
	parentID, _ := body["parentId"].(string)
	if parentID != "" {
		p := findComment(r, fi, parentID)
		if p == nil {
			jsonErr(c, 400, "Parent comment not found")
			return
		}
		if p.ParentID != "" {
			jsonErr(c, 400, "Cannot reply to a reply — only top-level comments can be replied to")
			return
		}
	}
	name := sess.User.Name
	if name == "" {
		name = "Unknown"
	}
	cm := db.Comment{ID: uuid.NewString(), Text: text, AuthorName: name, AuthorID: sess.User.ID, CreatedAt: db.NowISO()}
	if parentID != "" {
		cm.ParentID = parentID
	} else {
		cm.ThreadStatus = "open"
	}
	updated, err := s.DB.AddComment(c.Request.Context(), r.ID, fi, cm)
	if err != nil {
		internal(c, "Failed to add comment", err)
		return
	}
	details := map[string]any{"findingIndex": idx, "commentId": cm.ID}
	if parentID != "" {
		details["parentId"] = parentID
	}
	audit(s, r.ID, sess, "comment.added", details)
	writeJSON(c, 200, gin.H{"ok": true, "annotations": db.SanitizeAnnotations(updated)})
}

func (s *Server) patchComment(c *gin.Context) {
	sess, r, _, _, ok := s.commentsPrelude(c)
	if !ok {
		return
	}
	// The former route did not check access here; the port adds the same check as POST.
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	fi := jsString(body["findingIndex"])
	if !indexRe.MatchString(fi) {
		jsonErr(c, 400, "Invalid findingIndex")
		return
	}
	commentID, _ := body["commentId"].(string)
	if commentID == "" {
		jsonErr(c, 400, "Missing commentId")
		return
	}
	ts, _ := body["threadStatus"].(string)
	if ts != "resolved" && ts != "open" {
		jsonErr(c, 400, "threadStatus must be 'resolved' or 'open'")
		return
	}
	cm := findComment(r, fi, commentID)
	if cm == nil {
		jsonErr(c, 404, "Comment not found")
		return
	}
	if cm.ParentID != "" {
		jsonErr(c, 400, "Only top-level comments can have their thread resolved")
		return
	}
	name := sess.User.Name
	if name == "" {
		name = "Unknown"
	}
	updated, err := s.DB.ResolveThread(c.Request.Context(), r.ID, fi, commentID, sess.User.ID, name, ts)
	if err != nil {
		internal(c, "Failed to update thread", err)
		return
	}
	idx, _ := strconv.Atoi(fi)
	audit(s, r.ID, sess, "thread."+ts, map[string]any{"findingIndex": idx, "commentId": commentID})
	writeJSON(c, 200, gin.H{"ok": true, "annotations": db.SanitizeAnnotations(updated)})
}

func (s *Server) deleteCommentHandler(c *gin.Context) {
	sess, r, _, _, ok := s.commentsPrelude(c)
	if !ok {
		return
	}
	// The former route did not check access here; the port adds the same check as POST.
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	fi := jsString(body["findingIndex"])
	if !indexRe.MatchString(fi) {
		jsonErr(c, 400, "Invalid findingIndex")
		return
	}
	commentID, _ := body["commentId"].(string)
	if commentID == "" {
		jsonErr(c, 400, "Missing commentId")
		return
	}
	if sess.User.Role == "phd" {
		cm := findComment(r, fi, commentID)
		if cm == nil || cm.AuthorID != sess.User.ID {
			jsonErr(c, 403, "Forbidden: can only delete own comments")
			return
		}
	}
	updated, err := s.DB.DeleteComment(c.Request.Context(), r.ID, fi, commentID)
	if err != nil {
		internal(c, "Failed to delete comment", err)
		return
	}
	idx, _ := strconv.Atoi(fi)
	audit(s, r.ID, sess, "comment.deleted", map[string]any{"findingIndex": idx, "commentId": commentID})
	writeJSON(c, 200, gin.H{"ok": true, "annotations": db.SanitizeAnnotations(updated)})
}
