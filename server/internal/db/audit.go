package db

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditLogRow is one audit entry.
type AuditLogRow struct {
	ID        string          `json:"id"`
	ReviewID  string          `json:"reviewId"`
	UserID    *string         `json:"userId"`
	UserEmail *string         `json:"userEmail"`
	UserName  *string         `json:"userName"`
	Action    string          `json:"action"`
	Details   json.RawMessage `json:"details"`
	CreatedAt ISOTime         `json:"createdAt"`
}

// AccountAuditID is the review_id of audit events that belong to no review.
const AccountAuditID = "00000000-0000-0000-0000-000000000000"

// LogAuditEvent records an audit entry; errors are only logged. It outlives a
// cancelled request but waits at most 5 seconds, so a stalled database cannot
// hold the request (or a review slot) forever.
func (d *DB) LogAuditEvent(ctx context.Context, reviewID string, userID, userEmail *string, action string, details map[string]any, userName *string) {
	var det any
	if details != nil {
		b, _ := json.Marshal(details)
		det = string(b)
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// Review events are written only while the review row exists (see
	// InsertCheckPerformance); account events use the zero ID and no review.
	q := `INSERT INTO review_audit_log (review_id, user_id, user_email, user_name, action, details)
		SELECT r.id, $2::text, $3::text, $4::text, $5::text, $6::jsonb FROM reviews r WHERE r.id = $1 FOR KEY SHARE`
	if reviewID == AccountAuditID {
		q = `INSERT INTO review_audit_log (review_id, user_id, user_email, user_name, action, details)
		VALUES ($1, $2, $3, $4, $5, $6)`
	}
	if _, err := d.Pool.Exec(actx, q, reviewID, userID, userEmail, userName, action, det); err != nil {
		slog.Error("audit log failed", "error", err)
	}
}

// GetAuditLog returns a review's audit log, newest first.
func (d *DB) GetAuditLog(ctx context.Context, reviewID string) ([]AuditLogRow, error) {
	rows, err := d.Pool.Query(ctx, `SELECT id::text, review_id::text, user_id, user_email, user_name, action, details, created_at
		FROM review_audit_log WHERE review_id = $1 ORDER BY created_at DESC`, reviewID)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (AuditLogRow, error) {
		var a AuditLogRow
		var det []byte
		var t time.Time
		err := r.Scan(&a.ID, &a.ReviewID, &a.UserID, &a.UserEmail, &a.UserName, &a.Action, &det, &t)
		a.Details, a.CreatedAt = nullJSON(det), ISOTime(t)
		return a, err
	})
}

// LogAnnotationChange records a status change; errors are only logged.
func (d *DB) LogAnnotationChange(ctx context.Context, reviewID string, findingIndex int, userID string, userName *string, status string) {
	if _, err := d.Pool.Exec(context.WithoutCancel(ctx), `INSERT INTO annotation_history (review_id, finding_index, user_id, user_name, status)
		SELECT r.id, $2::int, $3::text, $4::text, $5::text FROM reviews r WHERE r.id = $1 FOR KEY SHARE`, reviewID, findingIndex, userID, userName, status); err != nil {
		slog.Error("annotation history failed", "error", err)
	}
}

// ConflictEntry is one user's latest status on a finding.
type ConflictEntry struct {
	UserID    string  `json:"userId"`
	UserName  *string `json:"userName"`
	Status    string  `json:"status"`
	CreatedAt ISOTime `json:"createdAt"`
}

// AnnotationConflict lists users disagreeing on one finding.
type AnnotationConflict struct {
	FindingIndex int             `json:"findingIndex"`
	Entries      []ConflictEntry `json:"entries"`
}

// GetAnnotationConflicts finds findings where users set different statuses.
func (d *DB) GetAnnotationConflicts(ctx context.Context, reviewID string) ([]AnnotationConflict, error) {
	rows, err := d.Pool.Query(ctx, `WITH latest_per_user AS (
       SELECT DISTINCT ON (finding_index, user_id) finding_index, user_id, user_name, status, created_at
       FROM annotation_history WHERE review_id = $1 ORDER BY finding_index, user_id, created_at DESC
     ), conflicting_findings AS (
       SELECT finding_index FROM latest_per_user GROUP BY finding_index HAVING COUNT(DISTINCT status) > 1
     )
     SELECT lpu.finding_index, lpu.user_id, lpu.user_name, lpu.status, lpu.created_at
     FROM latest_per_user lpu INNER JOIN conflicting_findings cf ON cf.finding_index = lpu.finding_index
     ORDER BY lpu.finding_index, lpu.created_at DESC`, reviewID)
	if err != nil {
		return nil, err
	}
	out := []AnnotationConflict{}
	idx := map[int]int{}
	_, err = rowsTo(rows, func(r pgx.Rows) (struct{}, error) {
		var fi int
		var e ConflictEntry
		var t time.Time
		if err := r.Scan(&fi, &e.UserID, &e.UserName, &e.Status, &t); err != nil {
			return struct{}{}, err
		}
		e.CreatedAt = ISOTime(t)
		i, ok := idx[fi]
		if !ok {
			idx[fi] = len(out)
			out = append(out, AnnotationConflict{FindingIndex: fi})
			i = len(out) - 1
		}
		out[i].Entries = append(out[i].Entries, e)
		return struct{}{}, nil
	})
	return out, err
}

// SeverityCount is a severity with a count.
type SeverityCount struct {
	Severity string `json:"severity"`
	Count    int    `json:"count"`
}

// SupervisorOverview are the supervisor dashboard numbers.
type SupervisorOverview struct {
	TotalReviews            int             `json:"totalReviews"`
	AvgFindingsPerReview    float64         `json:"avgFindingsPerReview"`
	MostCommonSeverity      *string         `json:"mostCommonSeverity"`
	ReviewsNeedingAttention int             `json:"reviewsNeedingAttention"`
	SeverityDistribution    []SeverityCount `json:"severityDistribution"`
}

// GetSupervisorOverview aggregates reviews (of one supervisor, or all when "").
func (d *DB) GetSupervisorOverview(ctx context.Context, supervisorID string) (*SupervisorOverview, error) {
	filter := ""
	var params []any
	if supervisorID != "" {
		filter = "AND supervisor_id = $1"
		params = append(params, supervisorID)
	}
	var raw []byte
	err := d.Pool.QueryRow(ctx, `
    WITH completed AS (
      SELECT id, feedback FROM reviews WHERE status = 'done' AND deleted_at IS NULL AND feedback IS NOT NULL
        AND jsonb_typeof(feedback->'findings') = 'array' `+filter+`
    ),
    finding_rows AS (SELECT c.id AS review_id, f.value AS finding FROM completed c, jsonb_array_elements(c.feedback->'findings') AS f(value)),
    severity_counts AS (SELECT finding->>'severity' AS severity, COUNT(*) AS cnt FROM finding_rows GROUP BY finding->>'severity'),
    review_finding_counts AS (SELECT review_id, COUNT(*) AS finding_count FROM finding_rows GROUP BY review_id),
    reviews_needing_attention AS (
      SELECT c.id AS review_id FROM completed c JOIN reviews r ON r.id = c.id
      WHERE r.feedback->>'overallAssessment' IN ('needs-work', 'acceptable')
        AND (jsonb_array_length(c.feedback->'findings') > 0
          AND jsonb_array_length(c.feedback->'findings') > COALESCE(
            (SELECT COUNT(*) FROM jsonb_each(r.annotations) AS a(key, val)
             WHERE a.val->>'status' IN ('dismissed', 'fixed') AND a.key::int < jsonb_array_length(c.feedback->'findings')), 0))
    )
    SELECT json_build_object(
      'totalReviews', (SELECT COUNT(*) FROM reviews WHERE deleted_at IS NULL `+filter+`),
      'avgFindings', (SELECT COALESCE(ROUND(AVG(finding_count), 1), 0) FROM review_finding_counts),
      'reviewsNeedingAttention', (SELECT COUNT(*) FROM reviews_needing_attention),
      'severityDistribution', COALESCE((SELECT json_agg(json_build_object('severity', severity, 'count', cnt) ORDER BY cnt DESC) FROM severity_counts), '[]'::json)
    )::text`, params...).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var v struct {
		TotalReviews            int             `json:"totalReviews"`
		AvgFindings             float64         `json:"avgFindings"`
		ReviewsNeedingAttention int             `json:"reviewsNeedingAttention"`
		SeverityDistribution    []SeverityCount `json:"severityDistribution"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	o := &SupervisorOverview{TotalReviews: v.TotalReviews, AvgFindingsPerReview: v.AvgFindings,
		ReviewsNeedingAttention: v.ReviewsNeedingAttention, SeverityDistribution: v.SeverityDistribution}
	if o.SeverityDistribution == nil {
		o.SeverityDistribution = []SeverityCount{}
	}
	if len(o.SeverityDistribution) > 0 {
		s := o.SeverityDistribution[0].Severity
		o.MostCommonSeverity = &s
	}
	return o, nil
}

// StudentReviewSummary is one review in the supervisor view.
type StudentReviewSummary struct {
	ID                string  `json:"id"`
	FileName          *string `json:"fileName"`
	Status            string  `json:"status"`
	Provider          string  `json:"provider"`
	ReviewMode        string  `json:"reviewMode"`
	CreatedAt         ISOTime `json:"createdAt"`
	FindingCount      int     `json:"findingCount"`
	OverallAssessment *string `json:"overallAssessment"`
}

// StudentGroup groups reviews by student.
type StudentGroup struct {
	UserID         string                 `json:"userId"`
	UserEmail      string                 `json:"userEmail"`
	UserName       string                 `json:"userName"`
	ReviewCount    int                    `json:"reviewCount"`
	LastReviewDate ISOTime                `json:"lastReviewDate"`
	AvgFindings    float64                `json:"avgFindings"`
	Reviews        []StudentReviewSummary `json:"reviews"`
}

// GetReviewsByUser groups reviews per student (supervisor) or per uploader (admin, supervisorID "").
func (d *DB) GetReviewsByUser(ctx context.Context, supervisorID string) ([]StudentGroup, error) {
	filter, groupCol := "", "r.user_id"
	var params []any
	if supervisorID != "" {
		filter, groupCol = "AND r.supervisor_id = $1", "COALESCE(r.student_id, r.user_id)"
		params = append(params, supervisorID)
	}
	rows, err := d.Pool.Query(ctx, `SELECT r.id::text, `+groupCol+`, COALESCE(st.email, r.user_email), COALESCE(st.name, r.user_name),
      r.file_name, r.status, r.provider, COALESCE(r.review_mode, 'proposal'), r.created_at,
      CASE WHEN r.feedback IS NOT NULL AND jsonb_typeof(r.feedback->'findings') = 'array' THEN jsonb_array_length(r.feedback->'findings') ELSE 0 END,
      r.feedback->>'overallAssessment'
    FROM reviews r LEFT JOIN users st ON st.id = r.student_id
    WHERE r.deleted_at IS NULL `+filter+` ORDER BY 3, r.created_at DESC`, params...)
	if err != nil {
		return nil, err
	}
	groups := []*StudentGroup{}
	byID := map[string]*StudentGroup{}
	_, err = rowsTo(rows, func(r pgx.Rows) (struct{}, error) {
		var s StudentReviewSummary
		var uid, email, name string
		var t time.Time
		if err := r.Scan(&s.ID, &uid, &email, &name, &s.FileName, &s.Status, &s.Provider, &s.ReviewMode, &t, &s.FindingCount, &s.OverallAssessment); err != nil {
			return struct{}{}, err
		}
		s.CreatedAt = ISOTime(t)
		g := byID[uid]
		if g == nil {
			g = &StudentGroup{UserID: uid, UserEmail: email, UserName: name, LastReviewDate: ISOTime(t), Reviews: []StudentReviewSummary{}}
			byID[uid] = g
			groups = append(groups, g)
		}
		g.ReviewCount++
		g.Reviews = append(g.Reviews, s)
		return struct{}{}, nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]StudentGroup, 0, len(groups))
	for _, g := range groups {
		done, total := 0, 0
		for _, r := range g.Reviews {
			if r.Status == "done" {
				done++
				total += r.FindingCount
			}
		}
		if done > 0 {
			g.AvgFindings = math.Round(float64(total)/float64(done)*10) / 10
		}
		out = append(out, *g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return time.Time(out[i].LastReviewDate).After(time.Time(out[j].LastReviewDate))
	})
	return out, nil
}

// GetPreviousReviewsForFile lists completed reviews of the same file by the
// same user that were created before the review excludeID, newest first.
func (d *DB) GetPreviousReviewsForFile(ctx context.Context, userID, fileName, excludeID string) ([]*ReviewRow, error) {
	rows, err := d.Pool.Query(ctx, `SELECT `+reviewCols+` FROM reviews r WHERE user_id = $1 AND file_name = $2 AND id != $3
		AND created_at < (SELECT created_at FROM reviews WHERE id = $3)
		AND status = 'done' AND feedback IS NOT NULL AND deleted_at IS NULL ORDER BY created_at DESC`, userID, fileName, excludeID)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (*ReviewRow, error) { return scanReview(r, false) })
}
