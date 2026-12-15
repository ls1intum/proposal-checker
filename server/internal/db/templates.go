package db

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReviewTemplateRow is a saved selection of check groups.
type ReviewTemplateRow struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	CheckGroups json.RawMessage `json:"checkGroups"`
	ReviewMode  string          `json:"reviewMode"`
	CreatedBy   string          `json:"createdBy"`
	CreatedAt   ISOTime         `json:"createdAt"`
	UpdatedAt   ISOTime         `json:"updatedAt"`
}

const templateCols = `id, name, description, check_groups, review_mode, created_by, created_at, updated_at`

func scanTemplate(r pgx.Row) (ReviewTemplateRow, error) {
	var t ReviewTemplateRow
	var mode string
	var groups []byte
	var c, u time.Time
	err := r.Scan(&t.ID, &t.Name, &t.Description, &groups, &mode, &t.CreatedBy, &c, &u)
	t.CheckGroups = nullJSON(groups)
	t.ReviewMode = "proposal"
	if mode == "thesis" {
		t.ReviewMode = "thesis"
	}
	t.CreatedAt, t.UpdatedAt = ISOTime(c), ISOTime(u)
	return t, err
}

func (d *DB) seedDefaultTemplates(ctx context.Context) error {
	var n int
	if err := d.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM review_templates`).Scan(&n); err != nil || n > 0 {
		return err
	}
	j := func(v []string) string { b, _ := json.Marshal(v); return string(b) }
	_, err := d.Pool.Exec(ctx, `INSERT INTO review_templates (name, description, check_groups, review_mode, created_by) VALUES
      ('Full Proposal Review', 'All checks for a thesis proposal', $1, 'proposal', 'system'),
      ('Quick Proposal Check', 'Structure and writing checks only', $2, 'proposal', 'system'),
      ('Thesis Review', 'Comprehensive thesis review with all checks', $3, 'thesis', 'system')`,
		j([]string{"structure", "problem-motivation-objectives", "bibliography", "figures", "writing-style", "writing-structure", "writing-formatting", "ai-transparency", "schedule"}),
		j([]string{"structure", "writing-style", "writing-structure", "writing-formatting"}),
		j([]string{"structure", "problem-motivation-objectives", "bibliography", "figures", "writing-style", "writing-structure", "writing-formatting", "ai-transparency", "schedule", "related-work", "methodology", "evaluation"}))
	return err
}

// GetReviewTemplates lists templates (seeding the defaults into an empty table).
func (d *DB) GetReviewTemplates(ctx context.Context) ([]ReviewTemplateRow, error) {
	if err := d.seedDefaultTemplates(ctx); err != nil {
		return nil, err
	}
	rows, err := d.Pool.Query(ctx, `SELECT `+templateCols+` FROM review_templates ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (ReviewTemplateRow, error) { return scanTemplate(r) })
}

// GetReviewTemplateByID returns one template.
func (d *DB) GetReviewTemplateByID(ctx context.Context, id string) (*ReviewTemplateRow, error) {
	t, err := scanTemplate(d.Pool.QueryRow(ctx, `SELECT `+templateCols+` FROM review_templates WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &t, err
}

// TemplateInput is the editable part of a template.
type TemplateInput struct {
	Name, Description, ReviewMode string
	CheckGroups                   []string
}

// CreateReviewTemplate inserts a template.
func (d *DB) CreateReviewTemplate(ctx context.Context, in TemplateInput, createdBy string) (*ReviewTemplateRow, error) {
	g, _ := json.Marshal(in.CheckGroups)
	t, err := scanTemplate(d.Pool.QueryRow(ctx, `INSERT INTO review_templates (name, description, check_groups, review_mode, created_by)
		VALUES ($1, $2, $3, $4, $5) RETURNING `+templateCols, in.Name, in.Description, string(g), in.ReviewMode, createdBy))
	return &t, err
}

// UpdateReviewTemplate updates a template (ErrNotFound if missing).
func (d *DB) UpdateReviewTemplate(ctx context.Context, id string, in TemplateInput) (*ReviewTemplateRow, error) {
	g, _ := json.Marshal(in.CheckGroups)
	t, err := scanTemplate(d.Pool.QueryRow(ctx, `UPDATE review_templates SET name = $2, description = $3, check_groups = $4,
		review_mode = $5, updated_at = NOW() WHERE id = $1 RETURNING `+templateCols, id, in.Name, in.Description, string(g), in.ReviewMode))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &t, err
}

// DeleteReviewTemplate deletes a template.
func (d *DB) DeleteReviewTemplate(ctx context.Context, id string) (bool, error) {
	tag, err := d.Pool.Exec(ctx, `DELETE FROM review_templates WHERE id = $1`, id)
	return tag.RowsAffected() > 0, err
}

// CheckPerformance is one per-check metrics row.
type CheckPerformance struct {
	ReviewID, CheckGroup, Status                                string
	DurationMs, PromptTokens, CompletionTokens, ReasoningTokens int
}

// InsertCheckPerformance records the metrics of one check run.
func (d *DB) InsertCheckPerformance(ctx context.Context, e CheckPerformance) error {
	// Written only while the review row exists: a late write after an erasure
	// or retention purge would otherwise stay behind (no foreign key).
	_, err := d.Pool.Exec(ctx, `INSERT INTO check_performance (review_id, check_group, duration_ms, prompt_tokens, completion_tokens, reasoning_tokens, status)
		SELECT r.id, $2::text, $3::int, $4::int, $5::int, $6::int, $7::text FROM reviews r WHERE r.id = $1 FOR KEY SHARE`,
		e.ReviewID, e.CheckGroup, e.DurationMs, e.PromptTokens, e.CompletionTokens, e.ReasoningTokens, e.Status)
	return err
}

// CheckGroupMetrics are per-group averages.
type CheckGroupMetrics struct {
	CheckGroup          string  `json:"checkGroup"`
	AvgDurationMs       float64 `json:"avgDurationMs"`
	AvgPromptTokens     float64 `json:"avgPromptTokens"`
	AvgCompletionTokens float64 `json:"avgCompletionTokens"`
	AvgReasoningTokens  float64 `json:"avgReasoningTokens"`
	TotalRuns           int     `json:"totalRuns"`
	ErrorCount          int     `json:"errorCount"`
	FailureRate         float64 `json:"failureRate"`
}

// GetCheckGroupMetrics aggregates check_performance.
func (d *DB) GetCheckGroupMetrics(ctx context.Context) ([]CheckGroupMetrics, error) {
	rows, err := d.Pool.Query(ctx, `SELECT check_group, ROUND(AVG(duration_ms))::float8, ROUND(AVG(prompt_tokens))::float8,
		ROUND(AVG(completion_tokens))::float8, ROUND(AVG(reasoning_tokens))::float8, COUNT(*), COUNT(*) FILTER (WHERE status = 'error')
		FROM check_performance GROUP BY check_group ORDER BY check_group`)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (CheckGroupMetrics, error) {
		var m CheckGroupMetrics
		err := r.Scan(&m.CheckGroup, &m.AvgDurationMs, &m.AvgPromptTokens, &m.AvgCompletionTokens, &m.AvgReasoningTokens, &m.TotalRuns, &m.ErrorCount)
		if m.TotalRuns > 0 {
			m.FailureRate = math.Round(float64(m.ErrorCount)/float64(m.TotalRuns)*1000) / 10
		}
		return m, err
	})
}
