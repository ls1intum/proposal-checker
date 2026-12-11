package api

import (
	"log/slog"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/auth"
)

// adminOverview: GET /api/admin/overview. Replaces the data loading of the
// former server-rendered admin page (dropped panels are not included).
func (s *Server) adminOverview(c *gin.Context) {
	if _, ok := s.requireRole(c, "admin"); !ok {
		return
	}
	ctx := c.Request.Context()
	config := map[string][]string{}
	unavailable := false
	for _, role := range auth.AppRoles {
		p, st := s.Access.Allowed(ctx, role)
		if st == "unavailable" {
			unavailable = true
		}
		if p == nil {
			p = []string{}
		}
		config[role] = p
	}
	out := gin.H{"config": config, "configUnavailable": unavailable}
	if a, err := s.DB.GetAnalytics(ctx); err != nil {
		slog.Error("failed to load analytics", "error", err)
		out["analytics"] = nil
	} else {
		out["analytics"] = a
	}
	if f, err := s.DB.GetFailedReviews(ctx); err != nil {
		slog.Error("failed to load failed reviews", "error", err)
		out["failedReviews"] = nil
	} else {
		out["failedReviews"] = f
	}
	if m, err := s.DB.GetCheckGroupMetrics(ctx); err != nil {
		slog.Error("failed to load check metrics", "error", err)
		out["checkMetrics"] = nil
	} else {
		out["checkMetrics"] = nonNilSlice(m)
	}
	if t, err := s.DB.GetReviewTemplates(ctx); err != nil {
		slog.Error("failed to load review templates", "error", err)
		out["templates"] = []any{}
	} else {
		out["templates"] = nonNilSlice(t)
	}
	if w, err := s.DB.GetSeverityWeights(ctx); err != nil {
		slog.Error("failed to load severity weights", "error", err)
		out["severityWeights"] = []any{}
	} else {
		out["severityWeights"] = nonNilSlice(w)
	}
	if o, err := s.DB.GetCheckGroupOrder(ctx); err != nil {
		slog.Error("failed to load check group order", "error", err)
		out["checkGroupOrder"] = []any{}
	} else {
		out["checkGroupOrder"] = nonNilSlice(o)
	}
	if m, err := s.DB.GetFindingImpactMatrix(ctx); err != nil {
		slog.Error("failed to load impact matrix", "error", err)
		out["impactMatrix"] = nil
	} else {
		out["impactMatrix"] = m
	}
	writeJSON(c, 200, out)
}

// supervisorOverview: GET /api/supervisor/overview. PhD users see their
// students; admins see everything (same as the former page).
func (s *Server) supervisorOverview(c *gin.Context) {
	sess, ok := s.requireRole(c, "phd")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	supervisorID := sess.User.ID
	if sess.User.Role == "admin" {
		supervisorID = ""
	}
	out := gin.H{}
	if o, err := s.DB.GetSupervisorOverview(ctx, supervisorID); err != nil {
		slog.Error("failed to load supervisor overview", "error", err)
		out["overview"] = nil
	} else {
		out["overview"] = o
	}
	if g, err := s.DB.GetReviewsByUser(ctx, supervisorID); err != nil {
		slog.Error("failed to load student groups", "error", err)
		out["studentGroups"] = []any{}
	} else {
		out["studentGroups"] = nonNilSlice(g)
	}
	writeJSON(c, 200, out)
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
