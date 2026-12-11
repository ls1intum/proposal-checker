package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/auth"
	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/export"
	"github.com/ls1intum/proposal-checker/server/internal/llm"
	"github.com/ls1intum/proposal-checker/server/internal/sessions"
)

// --- account ---

func (s *Server) deleteAccount(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	if v, _ := str(body, "confirm"); v != "DELETE" {
		jsonErr(c, 400, `Missing confirmation. Send { "confirm": "DELETE" } in request body.`)
		return
	}
	ctx := c.Request.Context()
	if sess.User.Role == "admin" {
		n, err := s.DB.GetAdminCount(ctx)
		if err != nil {
			internal(c, "Failed to count admins", err)
			return
		}
		if n <= 1 {
			jsonErr(c, 403, "Cannot delete last admin account")
			return
		}
	}
	audit(s, "00000000-0000-0000-0000-000000000000", sess, "account.erased", map[string]any{"userName": sess.User.Name})
	// Stop this user's running reviews first, so a late result cannot write
	// them back. Their in-memory streams (which replay results) go once the
	// erasure succeeded.
	var affected, stopped []*sessions.Session
	for _, rs := range s.Sessions.All() {
		if rs.UserID == sess.User.ID || rs.StudentID == sess.User.ID {
			affected = append(affected, rs)
			if s.Sessions.Cancel(rs.ID, "Account deleted") {
				stopped = append(stopped, rs)
			}
		}
	}
	res, err := s.DB.EraseAllUserData(ctx, sess.User.ID)
	if err != nil {
		// The reviews stay: store the stopped runs as failed, so they can be retried.
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer fcancel()
		for _, rs := range stopped {
			if ferr := s.DB.FailReview(fctx, rs.ID, "Stopped for an account deletion that failed. Please retry.", sessionMeta(rs), rs.RetryCount); ferr != nil && !errors.Is(ferr, db.ErrNotCurrent) {
				slog.Error("failed to store a stopped review", "review", rs.ID, "error", ferr)
			}
		}
		internal(c, "Failed to erase account", err)
		return
	}
	for _, rs := range affected {
		s.Sessions.Remove(rs.ID)
	}
	// A retry admitted while the erasure ran has a session the snapshot above
	// missed: stop and drop the sessions of every deleted review too.
	for _, id := range res.DeletedReviewIDs {
		s.Sessions.Cancel(id, "Account deleted")
		s.Sessions.Remove(id)
	}
	_ = s.Auth.EndAllSessions(ctx, sess.User.ID)
	deleted, failed := 0, 0
	for _, p := range res.DeletedPdfPaths {
		if err := s.Uploads.Delete(p); err != nil {
			slog.Error("failed to delete PDF", "error", err)
			failed++
		} else {
			deleted++
		}
	}
	slog.Info("user erased", "reviews", res.DeletedReviewCount, "pdfs", deleted)
	out := gin.H{"ok": true, "reviewsDeleted": res.DeletedReviewCount}
	if failed > 0 {
		out["warnings"] = []string{fmt.Sprintf("%d PDF file(s) could not be deleted", failed)}
	}
	writeJSON(c, 200, out)
}

func (s *Server) exportAccount(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	data, err := s.DB.ExportAllUserData(c.Request.Context(), sess.User.ID)
	if err != nil {
		internal(c, "Failed to export data", err)
		return
	}
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="proposal-checker-data-export-%s.json"`, time.Now().UTC().Format("2006-01-02")))
	c.Header("Content-Type", "application/json")
	c.String(200, llm.JSIndent(data))
}

// --- admin analytics ---

func (s *Server) adminAnalytics(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	data, err := s.DB.GetAnalytics(c.Request.Context())
	if err != nil {
		internal(c, "Failed to fetch analytics", err)
		return
	}
	c.Data(200, "application/json", data)
}

var dateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func (s *Server) adminAnalyticsExport(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	format := c.DefaultQuery("format", "json")
	start, hasStart := c.GetQuery("startDate")
	end, hasEnd := c.GetQuery("endDate")
	if format != "csv" && format != "json" {
		jsonErr(c, 400, "Invalid format — must be 'csv' or 'json'")
		return
	}
	if start != "" && !dateRe.MatchString(start) {
		jsonErr(c, 400, "Invalid startDate — expected YYYY-MM-DD")
		return
	}
	if end != "" && !dateRe.MatchString(end) {
		jsonErr(c, 400, "Invalid endDate — expected YYYY-MM-DD")
		return
	}
	rows, err := s.DB.GetAnalyticsForDateRange(c.Request.Context(), start, end)
	if err != nil {
		internal(c, "Failed to export analytics", err)
		return
	}
	stamp := time.Now().UTC().Format("2006-01-02")
	if format == "csv" {
		c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="analytics-%s.csv"`, stamp))
		c.Data(200, "text/csv; charset=utf-8", []byte(export.ToCSV(rows)))
		return
	}
	var sd, ed any
	if hasStart {
		sd = start
	}
	if hasEnd {
		ed = end
	}
	if rows == nil {
		rows = []db.ExportRow{}
	}
	body := struct {
		ExportedAt string         `json:"exportedAt"`
		Filters    map[string]any `json:"filters"`
		Totals     export.Totals  `json:"totals"`
		Reviews    []db.ExportRow `json:"reviews"`
	}{db.NowISO(), map[string]any{"startDate": sd, "endDate": ed}, export.ComputeTotals(rows), rows}
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="analytics-%s.json"`, stamp))
	c.Data(200, "application/json; charset=utf-8", []byte(llm.JSIndent(body)))
}

func (s *Server) adminCheckMetrics(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	data, err := s.DB.GetCheckGroupMetrics(c.Request.Context())
	if err != nil {
		internal(c, "Failed to fetch check metrics", err)
		return
	}
	if data == nil {
		data = []db.CheckGroupMetrics{}
	}
	writeJSON(c, 200, data)
}

func (s *Server) adminFailedReviews(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	data, err := s.DB.GetFailedReviews(c.Request.Context())
	if err != nil {
		internal(c, "Failed to fetch failed reviews", err)
		return
	}
	writeJSON(c, 200, data)
}

// --- check group order ---

func (s *Server) getCheckGroupOrder(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	order, err := s.DB.GetCheckGroupOrder(c.Request.Context())
	if err != nil {
		internal(c, "Failed to load check group order", err)
		return
	}
	writeJSON(c, 200, gin.H{"order": order})
}

var allGroupIDs = []string{"structure", "problem-motivation-objectives", "bibliography", "figures",
	"writing-style", "writing-structure", "writing-formatting", "ai-transparency",
	"schedule", "related-work", "methodology", "evaluation"}

func (s *Server) putCheckGroupOrder(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	body, ok := bindAny(c, "Invalid JSON")
	if !ok {
		return
	}
	v := &vt{}
	var items []db.OrderItem
	if obj := v.obj(body, nil); obj != nil {
		arr := v.arr(obj, "order", nil)
		if arr != nil && len(arr) < 1 {
			v.add([]any{"order"}, "too_small", "Array must contain at least 1 element(s)")
		}
		for i, e := range arr {
			p := []any{"order", i}
			if o := v.obj(e, p); o != nil {
				items = append(items, db.OrderItem{
					CheckGroup:   v.enum(o, "checkGroup", p, allGroupIDs),
					DisplayOrder: v.intRange(o, "displayOrder", p, 0, -1),
				})
			}
		}
	}
	if v.fail(c) {
		return
	}
	res, err := s.DB.UpdateCheckGroupOrder(c.Request.Context(), items)
	if err != nil {
		internal(c, "Failed to update check group order", err)
		return
	}
	writeJSON(c, 200, gin.H{"success": true, "order": res})
}

// --- review templates ---

func (s *Server) listTemplates(c *gin.Context, role string) {
	if _, ok := s.requireRole(c, role); !ok {
		return
	}
	t, err := s.DB.GetReviewTemplates(c.Request.Context())
	if err != nil {
		internal(c, "Failed to load templates", err)
		return
	}
	writeJSON(c, 200, gin.H{"templates": t})
}

func parseTemplate(c *gin.Context) (db.TemplateInput, bool) {
	var in db.TemplateInput
	body, ok := bindAny(c, "Invalid JSON")
	if !ok {
		return in, false
	}
	v := &vt{}
	if o := v.obj(body, nil); o != nil {
		in.Name = v.strLen(o, "name", nil, 1, 100, "Name is required", true, "")
		in.Description = v.strLen(o, "description", nil, 0, 500, "", false, "")
		arr := v.arr(o, "checkGroups", nil)
		if arr != nil && len(arr) < 1 {
			v.add([]any{"checkGroups"}, "too_small", "At least one check group required")
		}
		seen := map[string]bool{}
		dup := false
		for i, e := range arr {
			g := v.enumVal(e, []any{"checkGroups", i}, allGroupIDs)
			if seen[g] {
				dup = true
			}
			seen[g] = true
			in.CheckGroups = append(in.CheckGroups, g)
		}
		if dup {
			v.add([]any{"checkGroups"}, "custom", "Duplicate check groups not allowed")
		}
		in.ReviewMode = v.enum(o, "reviewMode", nil, []string{"proposal", "thesis"})
	}
	if v.fail(c) {
		return in, false
	}
	return in, true
}

func (s *Server) createTemplate(c *gin.Context) {
	sess, ok := s.requireRole(c, "admin")
	if !ok {
		return
	}
	in, ok := parseTemplate(c)
	if !ok {
		return
	}
	t, err := s.DB.CreateReviewTemplate(c.Request.Context(), in, sess.User.ID)
	if err != nil {
		internal(c, "Failed to create template", err)
		return
	}
	writeJSON(c, 201, gin.H{"template": t})
}

func (s *Server) updateTemplate(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	in, ok := parseTemplate(c)
	if !ok {
		return
	}
	t, err := s.DB.UpdateReviewTemplate(c.Request.Context(), c.Param("id"), in)
	if err != nil {
		internal(c, "Failed to update template", err)
		return
	}
	if t == nil {
		jsonErr(c, 404, "Template not found")
		return
	}
	writeJSON(c, 200, gin.H{"template": t})
}

func (s *Server) deleteTemplate(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	okDel, err := s.DB.DeleteReviewTemplate(c.Request.Context(), c.Param("id"))
	if err != nil {
		internal(c, "Failed to delete template", err)
		return
	}
	if !okDel {
		jsonErr(c, 404, "Template not found")
		return
	}
	writeJSON(c, 200, gin.H{"success": true})
}

// --- role config ---

func (s *Server) patchRoleConfig(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	body, ok := bindAny(c, "Invalid JSON")
	if !ok {
		return
	}
	v := &vt{}
	var role string
	var providers []string
	if o := v.obj(body, nil); o != nil {
		role = v.enum(o, "role", nil, auth.AppRoles)
		arr := v.arr(o, "providers", nil)
		if arr != nil && len(arr) < 1 {
			v.add([]any{"providers"}, "too_small", "At least one provider required")
		}
		seen := map[string]bool{}
		dup := false
		for i, e := range arr {
			p := v.enumVal(e, []any{"providers", i}, llm.Providers)
			if seen[p] {
				dup = true
			}
			seen[p] = true
			providers = append(providers, p)
		}
		if dup {
			v.add([]any{"providers"}, "custom", "Duplicate providers not allowed")
		}
	}
	if v.fail(c) {
		return
	}
	res, err := s.DB.UpdateRoleProviders(c.Request.Context(), role, providers)
	if err != nil {
		internal(c, "Failed to update configuration", err)
		return
	}
	s.Access.Invalidate()
	writeJSON(c, 200, gin.H{"success": true, "config": res})
}

// --- severity config ---

func (s *Server) getSeverityConfig(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	w, err := s.DB.GetSeverityWeights(c.Request.Context())
	if err != nil {
		internal(c, "Failed to load severity configuration", err)
		return
	}
	writeJSON(c, 200, gin.H{"weights": w})
}

func (s *Server) putSeverityConfig(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	body, ok := bindAny(c, "Invalid JSON")
	if !ok {
		return
	}
	v := &vt{}
	var sev string
	var weight int
	if o := v.obj(body, nil); o != nil {
		sev = v.strLen(o, "severity", nil, 1, -1, "String must contain at least 1 character(s)", true, "")
		weight = v.intRange(o, "weight", nil, 0, 100)
	}
	if v.fail(c) {
		return
	}
	res, err := s.DB.UpdateSeverityWeight(c.Request.Context(), sev, weight)
	if err != nil {
		if strings.Contains(err.Error(), "Unknown severity") {
			jsonErr(c, 400, err.Error())
			return
		}
		internal(c, "Failed to update severity weight", err)
		return
	}
	writeJSON(c, 200, gin.H{"success": true, "weight": res})
}

func (s *Server) severityWeights(c *gin.Context) {
	if _, ok := s.requireAuth(c); !ok {
		return
	}
	w, err := s.DB.GetSeverityWeights(c.Request.Context())
	if err != nil {
		internal(c, "Failed to load severity weights", err)
		return
	}
	writeJSON(c, 200, gin.H{"weights": w})
}

// --- users ---

func (s *Server) users(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	isAdmin := auth.RoleLevel[sess.User.Role] >= auth.RoleLevel["admin"]
	q := c.Query("q")
	var roles []string
	single := ""
	if rp := c.Query("role"); rp != "" {
		for _, r := range strings.Split(rp, ",") {
			if r = strings.TrimSpace(r); auth.IsRole(r) {
				roles = append(roles, r)
			}
		}
		if len(roles) == 1 {
			single, roles = roles[0], nil
		}
	}
	var users []db.UserRow
	var err error
	switch {
	case q != "":
		users, err = s.DB.SearchUsers(ctx, q, single, roles)
	case len(roles) > 0:
		for _, r := range roles {
			var u []db.UserRow
			if u, err = s.DB.GetUsersByRole(ctx, r); err != nil {
				break
			}
			users = append(users, u...)
		}
	case single != "":
		users, err = s.DB.GetUsersByRole(ctx, single)
	default:
		users, err = s.DB.GetAllUsers(ctx)
	}
	if err != nil {
		internal(c, "Failed to load users", err)
		return
	}
	if users == nil {
		users = []db.UserRow{}
	}
	if isAdmin {
		writeJSON(c, 200, gin.H{"users": users})
		return
	}
	type pub struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Role string `json:"role"`
	}
	out := make([]pub, len(users))
	for i, u := range users {
		out[i] = pub{u.ID, u.Name, u.Role}
	}
	writeJSON(c, 200, gin.H{"users": out})
}

// --- config (model picker) ---

var (
	quantSuffix = regexp.MustCompile(`(?i)-(AWQ|GPTQ|FP8|INT4|INT8)\b.*$`)
	dashUnder   = regexp.MustCompile(`[-_]`)
	gptWord     = regexp.MustCompile(`(?i)\bgpt\b`)
	ossWord     = regexp.MustCompile(`(?i)\boss\b`)
	solLuna     = regexp.MustCompile(`(?i)\b(sol|luna)\b`)
	billions    = regexp.MustCompile(`(?i)(\d+)b\b`)
)

// FormatModelLabel turns a model id into a short display label.
func FormatModelLabel(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	s := quantSuffix.ReplaceAllString(id, "")
	s = dashUnder.ReplaceAllString(s, " ")
	s = gptWord.ReplaceAllString(s, "GPT")
	s = ossWord.ReplaceAllString(s, "OSS")
	s = solLuna.ReplaceAllStringFunc(s, func(w string) string { return strings.ToUpper(w[:1]) + strings.ToLower(w[1:]) })
	s = billions.ReplaceAllString(s, "${1}B")
	return strings.TrimSpace(s)
}

var providerLabels = map[string]string{"cloud": "Cloud (OpenAI)", "logos-local": "Logos (TUM)", "morpheus": "Morpheus (TUM)"}

type modelConfig struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Label    string `json:"label"`
	Model    string `json:"model"`
}

func (s *Server) config(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	allowed, status := s.Access.Allowed(c.Request.Context(), sess.User.Role)
	if status == "unavailable" {
		writeJSON(c, 503, gin.H{"models": []any{}, "configStatus": "unavailable"})
		return
	}
	models := []modelConfig{}
	for _, p := range allowed {
		if p == "cloud" {
			for _, m := range llm.CloudModelsForRole(sess.User.Role, s.Env) {
				cfg, err := llm.GetProviderConfig(p, s.Env, sess.User.Role, m)
				if err != nil {
					slog.Error("provider unavailable", "provider", p, "error", err.Error())
					break
				}
				models = append(models, modelConfig{"cloud:" + cfg.Model, p, providerLabels[p] + " · " + FormatModelLabel(cfg.Model), cfg.Model})
			}
			continue
		}
		cfg, err := llm.GetProviderConfig(p, s.Env, "", "")
		if err != nil {
			slog.Error("provider unavailable", "provider", p, "error", err.Error())
			continue
		}
		models = append(models, modelConfig{p + ":" + cfg.Model, p, providerLabels[p] + " · " + FormatModelLabel(cfg.Model), cfg.Model})
	}
	if len(models) == 0 {
		writeJSON(c, 503, gin.H{"models": models, "configStatus": "unavailable"})
		return
	}
	writeJSON(c, 200, gin.H{"models": models})
}

// --- small validator for request bodies (Zod-like issues) ---

type vissue struct {
	Code    string `json:"code"`
	Path    []any  `json:"path"`
	Message string `json:"message"`
}

type vt struct{ issues []vissue }

func (v *vt) add(path []any, code, msg string) {
	v.issues = append(v.issues, vissue{code, append([]any{}, path...), msg})
}

func (v *vt) fail(c *gin.Context) bool {
	if len(v.issues) == 0 {
		return false
	}
	writeJSON(c, http.StatusBadRequest, gin.H{"error": "Validation failed", "issues": v.issues})
	c.Abort()
	return true
}

func (v *vt) obj(x any, path []any) map[string]any {
	m, ok := x.(map[string]any)
	if !ok {
		v.add(path, "invalid_type", "Expected object")
	}
	return m
}

func (v *vt) arr(o map[string]any, k string, path []any) []any {
	p := append(append([]any{}, path...), k)
	x, ok := o[k]
	if !ok {
		v.add(p, "invalid_type", "Required")
		return nil
	}
	a, ok := x.([]any)
	if !ok {
		v.add(p, "invalid_type", "Expected array")
		return nil
	}
	if a == nil {
		a = []any{}
	}
	return a
}

func (v *vt) enumVal(x any, p []any, values []string) string {
	s, _ := x.(string)
	for _, e := range values {
		if s == e {
			return s
		}
	}
	v.add(p, "invalid_enum_value", "Invalid enum value")
	return ""
}

func (v *vt) enum(o map[string]any, k string, path []any, values []string) string {
	p := append(append([]any{}, path...), k)
	x, ok := o[k]
	if !ok {
		v.add(p, "invalid_type", "Required")
		return ""
	}
	return v.enumVal(x, p, values)
}

// strLen validates a string with min/max length (max < 0 = no max). def is used when optional and missing.
func (v *vt) strLen(o map[string]any, k string, path []any, min, max int, minMsg string, required bool, def string) string {
	p := append(append([]any{}, path...), k)
	x, ok := o[k]
	if !ok {
		if required {
			v.add(p, "invalid_type", "Required")
		}
		return def
	}
	s, ok := x.(string)
	if !ok {
		v.add(p, "invalid_type", "Expected string")
		return ""
	}
	n := len([]rune(s))
	if n < min {
		v.add(p, "too_small", minMsg)
	}
	if max >= 0 && n > max {
		v.add(p, "too_big", fmt.Sprintf("String must contain at most %d character(s)", max))
	}
	return s
}

// intRange validates an integer in [min, max] (max < 0 = no max).
func (v *vt) intRange(o map[string]any, k string, path []any, min, max int) int {
	p := append(append([]any{}, path...), k)
	x, ok := o[k]
	if !ok {
		v.add(p, "invalid_type", "Required")
		return 0
	}
	n, ok := x.(json.Number)
	if !ok {
		v.add(p, "invalid_type", "Expected number")
		return 0
	}
	f, err := n.Float64()
	if err != nil || f != float64(int64(f)) {
		v.add(p, "invalid_type", "Expected integer, received float")
		return 0
	}
	if int(f) < min {
		v.add(p, "too_small", fmt.Sprintf("Number must be greater than or equal to %d", min))
	}
	if max >= 0 && int(f) > max {
		v.add(p, "too_big", fmt.Sprintf("Number must be less than or equal to %d", max))
	}
	return int(f)
}

// scoreTrends: GET /api/admin/score-trends[?userId=] (port of the former route).
func (s *Server) scoreTrends(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	ctx := c.Request.Context()
	if uid := c.Query("userId"); uid != "" {
		students, err := s.DB.GetStudentScoreTrends(ctx, uid)
		if err != nil {
			internal(c, "Failed to fetch score trend data", err)
			return
		}
		if len(students) == 0 {
			jsonErr(c, 404, "No completed reviews found for this user")
			return
		}
		writeJSON(c, 200, students[0])
		return
	}
	students, err := s.DB.GetStudentScoreTrends(ctx, "")
	if err != nil {
		internal(c, "Failed to fetch score trend data", err)
		return
	}
	writeJSON(c, 200, gin.H{"students": students, "summary": db.ScoreTrendsSummaryOf(students)})
}

// impactMatrix: GET /api/admin/impact-matrix.
func (s *Server) impactMatrix(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	data, err := s.DB.GetFindingImpactMatrix(c.Request.Context())
	if err != nil {
		internal(c, "Failed to load impact matrix", err)
		return
	}
	writeJSON(c, 200, gin.H{"data": data})
}
