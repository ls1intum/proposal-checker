package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ExpiredReviewIDs lists reviews whose last change is older than cutoff.
func (d *DB) ExpiredReviewIDs(ctx context.Context, cutoff time.Time, limit int) ([]string, error) {
	rows, err := d.Pool.Query(ctx, `SELECT id::text FROM reviews WHERE updated_at < $1 ORDER BY updated_at LIMIT $2`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (string, error) { var s string; return s, r.Scan(&s) })
}

// PurgeReview deletes one review and its rows without foreign-key cascade if it
// is still older than cutoff. It returns the stored PDF path (if any) and
// whether the review was deleted.
func (d *DB) PurgeReview(ctx context.Context, id string, cutoff time.Time) (*string, bool, error) {
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var updated time.Time
	var pdfPath *string
	err = tx.QueryRow(ctx, `SELECT updated_at, pdf_path FROM reviews WHERE id = $1 FOR UPDATE`, id).Scan(&updated, &pdfPath)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !updated.Before(cutoff) {
		return nil, false, nil
	}
	for _, q := range []string{
		`DELETE FROM check_performance WHERE review_id = $1`,
		`DELETE FROM review_audit_log WHERE review_id = $1`,
		`DELETE FROM annotation_history WHERE review_id = $1`,
		`DELETE FROM reviews WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return pdfPath, true, nil
}
