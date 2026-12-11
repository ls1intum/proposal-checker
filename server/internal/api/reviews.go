package api

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/db"
)

type versionItem struct {
	ReviewID          string     `json:"reviewId"`
	VersionNumber     int        `json:"versionNumber"`
	CreatedAt         db.ISOTime `json:"createdAt"`
	FileName          *string    `json:"fileName"`
	Status            string     `json:"status"`
	FindingCount      int        `json:"findingCount"`
	OverallAssessment *string    `json:"overallAssessment"`
}

func assessment(fb json.RawMessage) *string {
	var f struct {
		OverallAssessment *string `json:"overallAssessment"`
	}
	_ = json.Unmarshal(fb, &f)
	return f.OverallAssessment
}

// enrichVersions adds file name, status and finding counts to each version.
// Versions the caller may not read are left out; deleted ones keep only their
// number and show status "unknown" (as before).
func (s *Server) enrichVersions(ctx context.Context, sess *sessionT, g *db.VersionGroup) ([]versionItem, error) {
	out := []versionItem{}
	if g == nil {
		return out, nil
	}
	for _, v := range g.Versions {
		r, err := s.DB.GetReviewByID(ctx, v.ReviewID)
		if err != nil {
			return nil, err
		}
		access := r
		if r == nil { // soft-deleted: check who it belonged to
			if access, err = s.DB.GetReviewPeople(ctx, v.ReviewID); err != nil {
				return nil, err
			}
		}
		if access != nil && !canAccessReview(sess, access) {
			continue // another person's review (linked by an admin): not even its ID
		}
		it := versionItem{ReviewID: v.ReviewID, VersionNumber: v.VersionNumber, CreatedAt: v.CreatedAt, Status: "unknown"}
		if r != nil {
			it.CreatedAt, it.FileName, it.Status = r.CreatedAt, r.FileName, r.Status
			if hasFeedback(r) {
				it.FindingCount = findingsCount(r.Feedback)
				it.OverallAssessment = assessment(r.Feedback)
			}
		}
		out = append(out, it)
	}
	return out, nil
}

func (s *Server) accessibleReview(c *gin.Context, sess *sessionT) (*db.ReviewRow, bool) {
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return nil, false
	}
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return nil, false
	}
	return r, true
}

func (s *Server) getVersions(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	r, ok := s.accessibleReview(c, sess)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	g, err := s.DB.GetVersionGroup(ctx, r.ID)
	if err != nil {
		internal(c, "Failed to load versions", err)
		return
	}
	if g == nil {
		writeJSON(c, 200, gin.H{"groupId": nil, "versions": []any{}})
		return
	}
	items, err := s.enrichVersions(ctx, sess, g)
	if err != nil {
		internal(c, "Failed to load versions", err)
		return
	}
	writeJSON(c, 200, gin.H{"groupId": g.GroupID, "versions": items})
}

func (s *Server) postVersions(c *gin.Context) {
	sess, ok := s.requireRole(c, "admin")
	if !ok {
		return
	}
	r, ok := s.accessibleReview(c, sess)
	if !ok {
		return
	}
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	linked := ""
	if v, ok := body["linkedReviewId"].(string); ok {
		linked = strings.TrimSpace(v)
	}
	if linked == "" || !isUUID(linked) {
		jsonErr(c, 400, "Valid linkedReviewId is required")
		return
	}
	if linked == r.ID {
		jsonErr(c, 400, "Cannot link a review to itself")
		return
	}
	ctx := c.Request.Context()
	lr, err := s.DB.GetReviewByID(ctx, linked)
	if err != nil {
		internal(c, "Failed to load review", err)
		return
	}
	if lr == nil || !canAccessReview(sess, lr) {
		jsonErr(c, 404, "Linked review not found")
		return
	}
	// Versions of one document belong to one person: comparisons copy the
	// findings of one version into the next.
	if !sameDocument(r, lr) && !sameDocument(lr, r) {
		jsonErr(c, 409, "Reviews of different students cannot be linked as versions")
		return
	}
	lg, err1 := s.DB.GetVersionGroup(ctx, linked)
	cg, err2 := s.DB.GetVersionGroup(ctx, r.ID)
	if err1 != nil || err2 != nil {
		internal(c, "Failed to load versions", err1)
		return
	}
	if lg != nil && cg != nil && lg.GroupID != cg.GroupID {
		jsonErr(c, 409, "The linked review is already part of a different version group")
		return
	}
	var groupID string
	if cg != nil {
		groupID = cg.GroupID
	} else {
		v1, err := s.DB.LinkReviewVersion(ctx, r.ID, "")
		if err != nil {
			internal(c, "Failed to link versions", err)
			return
		}
		groupID = v1.GroupID
	}
	if lg == nil || lg.GroupID != groupID {
		if _, err := s.DB.LinkReviewVersion(ctx, linked, groupID); err != nil {
			internal(c, "Failed to link versions", err)
			return
		}
	}
	ug, err := s.DB.GetVersionGroup(ctx, r.ID)
	if err != nil {
		internal(c, "Failed to load versions", err)
		return
	}
	items, err := s.enrichVersions(ctx, sess, ug)
	if err != nil {
		internal(c, "Failed to load versions", err)
		return
	}
	writeJSON(c, 200, gin.H{"groupId": groupID, "versions": items})
}

func (s *Server) deleteVersions(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	r, ok := s.accessibleReview(c, sess)
	if !ok {
		return
	}
	if _, err := s.DB.UnlinkReviewVersion(c.Request.Context(), r.ID); err != nil {
		internal(c, "Failed to unlink version", err)
		return
	}
	writeJSON(c, 200, gin.H{"ok": true})
}

// jsParseInt mirrors parseInt(x, 10) || def.
func jsParseIntOr(s string, def int) int {
	s = strings.TrimLeft(s, " \t\n\r")
	neg := false
	if s != "" && (s[0] == '-' || s[0] == '+') {
		neg, s = s[0] == '-', s[1:]
	}
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return def
	}
	n, err := strconv.Atoi(s[:end])
	if err != nil {
		return def
	}
	if neg {
		n = -n
	}
	if n == 0 {
		return def
	}
	return n
}

var allowedSort = map[string]bool{"created_at": true, "file_name": true, "provider": true, "status": true, "user_name": true, "workflow_status": true}

func jsSlice(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

type listItem struct {
	*db.ReviewRow
	ShareToken        *string         `json:"shareToken,omitempty"`
	SharePasswordHash *string         `json:"sharePasswordHash,omitempty"`
	Annotations       json.RawMessage `json:"annotations,omitempty"`
	IsPinned          bool            `json:"isPinned"`
	Tags              []string        `json:"tags"`
}

func (s *Server) listReviews(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	page := jsParseIntOr(c.DefaultQuery("page", "1"), 1)
	if page < 1 {
		page = 1
	}
	limit := jsParseIntOr(c.DefaultQuery("limit", "20"), 20)
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	if page > 1000 {
		jsonErr(c, 400, "Page number too large (max: 1000)")
		return
	}
	sortBy := c.DefaultQuery("sort", "created_at")
	if !allowedSort[sortBy] {
		sortBy = "created_at"
	}
	dir := "desc"
	if c.Query("dir") == "asc" {
		dir = "asc"
	}
	search := jsSlice(strings.TrimSpace(c.Query("search")), 200)
	userID := sess.User.ID
	if sess.User.Role == "admin" && c.Query("mine") != "true" {
		userID = ""
	}
	ctx := c.Request.Context()
	if c.Query("grouped") == "true" {
		items, total, truncated, err := s.DB.QueryReviewsGrouped(ctx, userID, search)
		if err != nil {
			internal(c, "Failed to load reviews", err)
			return
		}
		if items == nil {
			items = []db.GroupedReviewItem{}
		}
		writeJSON(c, 200, gin.H{"reviews": items, "total": total, "truncated": truncated, "grouped": true})
		return
	}
	rows, err := s.DB.QueryReviews(ctx, db.ReviewQuery{UserID: userID, Limit: limit, Offset: (page - 1) * limit, SortBy: sortBy, SortDir: dir, Search: search})
	if err != nil {
		internal(c, "Failed to load reviews", err)
		return
	}
	total, err := s.DB.GetReviewCount(ctx, userID, search)
	if err != nil {
		internal(c, "Failed to load reviews", err)
		return
	}
	pinned, err := s.DB.GetPinnedReviewIDs(ctx, sess.User.ID)
	if err != nil {
		internal(c, "Failed to load reviews", err)
		return
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	tags, err := s.DB.GetTagsForReviews(ctx, ids)
	if err != nil {
		internal(c, "Failed to load reviews", err)
		return
	}
	out := make([]listItem, len(rows))
	for i, r := range rows {
		t := tags[r.ID]
		if t == nil {
			t = []string{}
		}
		out[i] = listItem{ReviewRow: r, IsPinned: pinned[r.ID], Tags: t}
	}
	writeJSON(c, 200, gin.H{"reviews": out, "total": total, "page": page, "limit": limit})
}

func (s *Server) compareReviewsHandler(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	a, b := c.Query("a"), c.Query("b")
	if !isUUID(a) || !isUUID(b) {
		jsonErr(c, 400, "Invalid review ID")
		return
	}
	if a == b {
		jsonErr(c, 400, "Cannot compare a review with itself")
		return
	}
	ctx := c.Request.Context()
	ra, err1 := s.DB.GetReviewByID(ctx, a)
	rb, err2 := s.DB.GetReviewByID(ctx, b)
	if err1 != nil || err2 != nil {
		internal(c, "Failed to load reviews", err1)
		return
	}
	admin := sess.User.Role == "admin"
	if ra == nil || rb == nil || (!admin && ra.UserID != sess.User.ID) || (!admin && rb.UserID != sess.User.ID) {
		jsonErr(c, 404, "Reviews not found")
		return
	}
	if ra.Status != "done" || rb.Status != "done" {
		jsonErr(c, 400, "Both reviews must be completed before comparing")
		return
	}
	hasArr := func(fb json.RawMessage) bool {
		var f struct {
			Findings json.RawMessage `json:"findings"`
		}
		return json.Unmarshal(fb, &f) == nil && len(f.Findings) > 0 && f.Findings[0] == '['
	}
	if !hasArr(ra.Feedback) || !hasArr(rb.Feedback) {
		jsonErr(c, 400, "Review feedback is incomplete")
		return
	}
	side := func(r *db.ReviewRow) gin.H {
		return gin.H{"id": r.ID, "fileName": r.FileName, "createdAt": r.CreatedAt, "feedback": r.Feedback}
	}
	writeJSON(c, 200, gin.H{"a": side(ra), "b": side(rb)})
}
