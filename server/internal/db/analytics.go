package db

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// FailedReviewRow is one failed review for the admin page.
type FailedReviewRow struct {
	ID           string  `json:"id"`
	UserName     string  `json:"userName"`
	UserEmail    string  `json:"userEmail"`
	FileName     *string `json:"fileName"`
	Provider     string  `json:"provider"`
	ErrorMessage *string `json:"errorMessage"`
	RetryCount   int     `json:"retryCount"`
	CreatedAt    ISOTime `json:"createdAt"`
}

// ErrorCount is a common error message.
type ErrorCount struct {
	Error string `json:"error"`
	Count int    `json:"count"`
}

// FailedReviewsData is the failed reviews summary.
type FailedReviewsData struct {
	Reviews      []FailedReviewRow `json:"reviews"`
	TotalFailed  int               `json:"totalFailed"`
	TotalReviews int               `json:"totalReviews"`
	FailureRate  float64           `json:"failureRate"`
	CommonErrors []ErrorCount      `json:"commonErrors"`
}

// GetFailedReviews returns the latest 50 failed reviews and statistics.
func (d *DB) GetFailedReviews(ctx context.Context) (*FailedReviewsData, error) {
	rows, err := d.Pool.Query(ctx, `SELECT id, user_name, user_email, file_name, provider, error_message, retry_count, created_at
		FROM reviews WHERE status = 'error' AND deleted_at IS NULL ORDER BY created_at DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	list, err := rowsTo(rows, func(r pgx.Rows) (FailedReviewRow, error) {
		var x FailedReviewRow
		var t time.Time
		err := r.Scan(&x.ID, &x.UserName, &x.UserEmail, &x.FileName, &x.Provider, &x.ErrorMessage, &x.RetryCount, &t)
		x.CreatedAt = ISOTime(t)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	var total, failed int
	if err := d.Pool.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE status = 'error') FROM reviews WHERE deleted_at IS NULL`).Scan(&total, &failed); err != nil {
		return nil, err
	}
	erows, err := d.Pool.Query(ctx, `SELECT error_message, COUNT(*) FROM reviews
		WHERE status = 'error' AND error_message IS NOT NULL AND deleted_at IS NULL
		GROUP BY error_message ORDER BY COUNT(*) DESC LIMIT 5`)
	if err != nil {
		return nil, err
	}
	errs, err := rowsTo(erows, func(r pgx.Rows) (ErrorCount, error) { var e ErrorCount; return e, r.Scan(&e.Error, &e.Count) })
	if err != nil {
		return nil, err
	}
	rate := 0.0
	if total > 0 {
		rate = math.Round(float64(failed)/float64(total)*1000) / 10
	}
	return &FailedReviewsData{Reviews: list, TotalFailed: failed, TotalReviews: total, FailureRate: rate, CommonErrors: errs}, nil
}

// GetAnalytics returns the aggregate analytics as JSON (numbers as JSON numbers).
func (d *DB) GetAnalytics(ctx context.Context) (json.RawMessage, error) {
	var raw []byte
	err := d.Pool.QueryRow(ctx, `
    WITH
    severities(sev) AS (VALUES ('critical'),('major'),('minor'),('suggestion')),
    status_counts AS (SELECT status, COUNT(*) AS cnt FROM reviews WHERE deleted_at IS NULL GROUP BY status),
    provider_counts AS (SELECT provider, COUNT(*) AS cnt FROM reviews WHERE deleted_at IS NULL GROUP BY provider),
    daily_series AS (
      SELECT gs::date AS day FROM generate_series((NOW() AT TIME ZONE 'UTC')::date - 29, (NOW() AT TIME ZONE 'UTC')::date, '1 day'::interval) AS gs
    ),
    daily_counts AS (
      SELECT ds.day, COUNT(r.id) AS cnt FROM daily_series ds
      LEFT JOIN reviews r ON r.created_at >= (ds.day::timestamp AT TIME ZONE 'UTC')
        AND r.created_at < ((ds.day + 1)::timestamp AT TIME ZONE 'UTC') AND r.deleted_at IS NULL
      GROUP BY ds.day ORDER BY ds.day
    ),
    completed_reviews AS (
      SELECT id, CASE WHEN feedback IS NOT NULL AND jsonb_typeof(feedback->'findings') = 'array' THEN feedback->'findings' ELSE '[]'::jsonb END AS findings
      FROM reviews WHERE status = 'done' AND deleted_at IS NULL
    ),
    per_review_severity AS (
      SELECT c.id, s.sev AS severity,
        (SELECT COUNT(*) FROM jsonb_array_elements(c.findings) f WHERE f.value->>'severity' = s.sev) AS cnt
      FROM completed_reviews c CROSS JOIN severities s
    ),
    severity_avg AS (
      SELECT s.sev AS severity, COALESCE(ROUND(AVG(prs.cnt), 1), 0) AS avg_count
      FROM severities s LEFT JOIN per_review_severity prs ON prs.severity = s.sev GROUP BY s.sev
    ),
    finding_rows AS (SELECT f.value->>'category' AS category FROM completed_reviews c, jsonb_array_elements(c.findings) AS f(value)),
    category_counts AS (SELECT category, COUNT(*) AS cnt FROM finding_rows GROUP BY category ORDER BY cnt DESC LIMIT 10),
    user_counts AS (
      SELECT user_id, MAX(user_name) AS user_name, MAX(user_email) AS user_email, COUNT(*) AS cnt
      FROM reviews WHERE deleted_at IS NULL GROUP BY user_id ORDER BY cnt DESC LIMIT 5
    )
    SELECT json_build_object(
      'totalReviews', (SELECT COALESCE(SUM(cnt), 0) FROM status_counts),
      'byStatus', COALESCE((SELECT json_agg(json_build_object('status', status, 'count', cnt)) FROM status_counts), '[]'::json),
      'byProvider', COALESCE((SELECT json_agg(json_build_object('provider', provider, 'count', cnt)) FROM provider_counts), '[]'::json),
      'daily', COALESCE((SELECT json_agg(json_build_object('day', day, 'count', cnt) ORDER BY day) FROM daily_counts), '[]'::json),
      'severityAvg', COALESCE((SELECT json_agg(json_build_object('severity', severity, 'avgCount', avg_count)) FROM severity_avg), '[]'::json),
      'topCategories', COALESCE((SELECT json_agg(json_build_object('category', category, 'count', cnt)) FROM category_counts), '[]'::json),
      'topUsers', COALESCE((SELECT json_agg(json_build_object('userId', user_id, 'userName', user_name, 'userEmail', user_email, 'count', cnt)) FROM user_counts), '[]'::json)
    )::text`).Scan(&raw)
	return json.RawMessage(raw), err
}

// ExportCheck is one check run in the export.
type ExportCheck struct {
	CheckGroup       string `json:"checkGroup"`
	Status           string `json:"status"`
	DurationMs       int64  `json:"durationMs"`
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	ReasoningTokens  int64  `json:"reasoningTokens"`
}

// ExportRow is one review in the analytics export (field order = former JSON).
type ExportRow struct {
	ReviewID              string           `json:"reviewId"`
	UserEmail             string           `json:"userEmail"`
	FileName              *string          `json:"fileName"`
	Status                string           `json:"status"`
	Provider              string           `json:"provider"`
	ReviewMode            string           `json:"reviewMode"`
	FindingCount          int64            `json:"findingCount"`
	CreatedAt             ISOTime          `json:"createdAt"`
	UserID                string           `json:"userId"`
	UserName              string           `json:"userName"`
	UserRole              *string          `json:"userRole"`
	Model                 *string          `json:"model"`
	WorkflowStatus        string           `json:"workflowStatus"`
	CompletedAt           *ISOTime         `json:"completedAt"`
	DurationSeconds       *int64           `json:"durationSeconds"`
	RetryCount            int64            `json:"retryCount"`
	IsShared              bool             `json:"isShared"`
	SelectedGroups        []string         `json:"selectedGroups"`
	Tags                  []string         `json:"tags"`
	VersionGroupID        *string          `json:"versionGroupId"`
	VersionNumber         *int64           `json:"versionNumber"`
	OverallAssessment     *string          `json:"overallAssessment"`
	CriticalCount         int64            `json:"criticalCount"`
	MajorCount            int64            `json:"majorCount"`
	MinorCount            int64            `json:"minorCount"`
	SuggestionCount       int64            `json:"suggestionCount"`
	ManualFindingCount    int64            `json:"manualFindingCount"`
	CategoryCounts        map[string]int64 `json:"categoryCounts"`
	FailedGroups          []string         `json:"failedGroups"`
	ChecksRun             int64            `json:"checksRun"`
	ChecksFailed          int64            `json:"checksFailed"`
	PromptTokens          int64            `json:"promptTokens"`
	CompletionTokens      int64            `json:"completionTokens"`
	ReasoningTokens       int64            `json:"reasoningTokens"`
	SlowestCheckMs        *int64           `json:"slowestCheckMs"`
	Checks                []ExportCheck    `json:"checks"`
	DismissedCount        int64            `json:"dismissedCount"`
	FixedCount            int64            `json:"fixedCount"`
	CommentCount          int64            `json:"commentCount"`
	SeverityOverrideCount int64            `json:"severityOverrideCount"`
}

// GetAnalyticsForDateRange returns one export row per non-deleted review.
// startDate/endDate are YYYY-MM-DD (validated by the handler); endDate is inclusive.
func (d *DB) GetAnalyticsForDateRange(ctx context.Context, startDate, endDate string) ([]ExportRow, error) {
	conds := []string{"r.deleted_at IS NULL"}
	var params []any
	if startDate != "" {
		params = append(params, startDate)
		conds = append(conds, fmt.Sprintf("r.created_at >= $%d::timestamptz", len(params)))
	}
	if endDate != "" {
		params = append(params, endDate)
		conds = append(conds, fmt.Sprintf("r.created_at < ($%d::date + 1)::timestamptz", len(params)))
	}
	rows, err := d.Pool.Query(ctx, `SELECT r.id, r.user_id, r.user_email, r.user_name, u.role, r.file_name, r.status,
       COALESCE(r.workflow_status, 'draft'), r.provider, r.model, COALESCE(r.review_mode, 'proposal'), r.created_at, r.completed_at,
       EXTRACT(EPOCH FROM (r.completed_at - r.created_at))::float8, r.retry_count, (r.share_token IS NOT NULL),
       CASE WHEN jsonb_typeof(r.selected_groups) = 'array' THEN r.selected_groups ELSE '[]'::jsonb END,
       r.feedback->>'overallAssessment',
       f.finding_count, f.critical_count, f.major_count, f.minor_count, f.suggestion_count, f.manual_count,
       fc.category_counts, fg.failed_groups, cp.checks_run, cp.checks_failed, cp.prompt_tokens, cp.completion_tokens,
       cp.reasoning_tokens, cp.slowest_check_ms, cp.checks, a.dismissed_count, a.fixed_count, a.comment_count,
       so.override_count, rv.group_id::text, rv.version_number, t.tags
     FROM reviews r
     LEFT JOIN users u ON u.id = r.user_id
     LEFT JOIN LATERAL (
       SELECT COUNT(*) AS finding_count,
         COUNT(*) FILTER (WHERE e->>'severity' = 'critical') AS critical_count,
         COUNT(*) FILTER (WHERE e->>'severity' = 'major') AS major_count,
         COUNT(*) FILTER (WHERE e->>'severity' = 'minor') AS minor_count,
         COUNT(*) FILTER (WHERE e->>'severity' = 'suggestion') AS suggestion_count,
         COUNT(*) FILTER (WHERE e->'manual' = 'true'::jsonb) AS manual_count
       FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.feedback->'findings') = 'array' THEN r.feedback->'findings' ELSE '[]'::jsonb END) e
     ) f ON true
     LEFT JOIN LATERAL (
       SELECT COALESCE(jsonb_object_agg(cat, n), '{}'::jsonb) AS category_counts FROM (
         SELECT COALESCE(e->>'category', 'unknown') AS cat, COUNT(*) AS n
         FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.feedback->'findings') = 'array' THEN r.feedback->'findings' ELSE '[]'::jsonb END) e
         GROUP BY 1) c
     ) fc ON true
     LEFT JOIN LATERAL (
       SELECT COALESCE(array_agg(g->>'groupId') FILTER (WHERE g->>'groupId' IS NOT NULL), '{}') AS failed_groups
       FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.feedback->'failedGroups') = 'array' THEN r.feedback->'failedGroups' ELSE '[]'::jsonb END) g
     ) fg ON true
     LEFT JOIN LATERAL (
       SELECT COUNT(*) AS checks_run, COUNT(*) FILTER (WHERE status = 'error') AS checks_failed,
         COALESCE(SUM(prompt_tokens), 0)::bigint AS prompt_tokens, COALESCE(SUM(completion_tokens), 0)::bigint AS completion_tokens,
         COALESCE(SUM(reasoning_tokens), 0)::bigint AS reasoning_tokens, MAX(duration_ms)::bigint AS slowest_check_ms,
         COALESCE(jsonb_agg(jsonb_build_object('checkGroup', check_group, 'status', status, 'durationMs', duration_ms,
           'promptTokens', prompt_tokens, 'completionTokens', completion_tokens, 'reasoningTokens', reasoning_tokens)
           ORDER BY created_at, check_group), '[]'::jsonb) AS checks
       FROM check_performance WHERE review_id = r.id
     ) cp ON true
     LEFT JOIN LATERAL (
       SELECT COUNT(*) FILTER (WHERE value->>'status' = 'dismissed') AS dismissed_count,
         COUNT(*) FILTER (WHERE value->>'status' = 'fixed') AS fixed_count,
         COALESCE(SUM(CASE WHEN jsonb_typeof(value->'comments') = 'array' THEN jsonb_array_length(value->'comments') ELSE 0 END), 0)::bigint AS comment_count
       FROM jsonb_each(CASE WHEN jsonb_typeof(r.annotations) = 'object' THEN r.annotations ELSE '{}'::jsonb END)
     ) a ON true
     LEFT JOIN LATERAL (SELECT COUNT(*) AS override_count FROM severity_overrides WHERE review_id = r.id) so ON true
     LEFT JOIN review_versions rv ON rv.review_id = r.id
     LEFT JOIN LATERAL (SELECT COALESCE(array_agg(tag ORDER BY tag), '{}') AS tags FROM review_tags WHERE review_id = r.id) t ON true
     WHERE `+strings.Join(conds, " AND ")+` ORDER BY r.created_at DESC`, params...)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (ExportRow, error) {
		var x ExportRow
		var created time.Time
		var completed *time.Time
		var dur *float64
		var groups, cats, checks []byte
		var versionNum *int32
		err := r.Scan(&x.ReviewID, &x.UserID, &x.UserEmail, &x.UserName, &x.UserRole, &x.FileName, &x.Status,
			&x.WorkflowStatus, &x.Provider, &x.Model, &x.ReviewMode, &created, &completed, &dur, &x.RetryCount, &x.IsShared,
			&groups, &x.OverallAssessment, &x.FindingCount, &x.CriticalCount, &x.MajorCount, &x.MinorCount, &x.SuggestionCount,
			&x.ManualFindingCount, &cats, &x.FailedGroups, &x.ChecksRun, &x.ChecksFailed, &x.PromptTokens, &x.CompletionTokens,
			&x.ReasoningTokens, &x.SlowestCheckMs, &checks, &x.DismissedCount, &x.FixedCount, &x.CommentCount,
			&x.SeverityOverrideCount, &x.VersionGroupID, &versionNum, &x.Tags)
		if err != nil {
			return x, err
		}
		x.CreatedAt, x.CompletedAt = ISOTime(created), isoPtr(completed)
		if dur != nil {
			v := int64(math.Round(*dur))
			x.DurationSeconds = &v
		}
		if versionNum != nil {
			v := int64(*versionNum)
			x.VersionNumber = &v
		}
		var anyGroups []any
		_ = json.Unmarshal(groups, &anyGroups)
		x.SelectedGroups = make([]string, 0, len(anyGroups))
		for _, g := range anyGroups {
			x.SelectedGroups = append(x.SelectedGroups, fmt.Sprint(g))
		}
		x.CategoryCounts = map[string]int64{}
		_ = json.Unmarshal(cats, &x.CategoryCounts)
		x.Checks = []ExportCheck{}
		_ = json.Unmarshal(checks, &x.Checks)
		if x.FailedGroups == nil {
			x.FailedGroups = []string{}
		}
		if x.Tags == nil {
			x.Tags = []string{}
		}
		return x, nil
	})
}
