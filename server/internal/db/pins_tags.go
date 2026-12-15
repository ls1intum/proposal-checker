package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// GetPinnedReviewIDs returns the review ids a user pinned (table kept; feature dropped).
func (d *DB) GetPinnedReviewIDs(ctx context.Context, userID string) (map[string]bool, error) {
	rows, err := d.Pool.Query(ctx, `SELECT review_id FROM pinned_reviews WHERE user_id = $1`, userID)
	if err != nil {
		return nil, err
	}
	ids, err := rowsTo(rows, func(r pgx.Rows) (string, error) { var s string; return s, r.Scan(&s) })
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, err
}

// GetTagsForReviews returns tags per review id, ordered by tag (table kept; feature dropped).
func (d *DB) GetTagsForReviews(ctx context.Context, reviewIDs []string) (map[string][]string, error) {
	out := map[string][]string{}
	if len(reviewIDs) == 0 {
		return out, nil
	}
	rows, err := d.Pool.Query(ctx, `SELECT review_id, tag FROM review_tags WHERE review_id = ANY($1) ORDER BY tag`, reviewIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, tag string
		if err := rows.Scan(&id, &tag); err != nil {
			return nil, err
		}
		out[id] = append(out[id], tag)
	}
	return out, rows.Err()
}
