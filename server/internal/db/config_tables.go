package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// SeverityWeightRow is one row of severity_config.
type SeverityWeightRow struct {
	ID        string  `json:"id"`
	Severity  string  `json:"severity"`
	Weight    int     `json:"weight"`
	Color     string  `json:"color"`
	Label     string  `json:"label"`
	UpdatedAt ISOTime `json:"updatedAt"`
}

func scanSeverity(r pgx.Row) (SeverityWeightRow, error) {
	var s SeverityWeightRow
	var t time.Time
	err := r.Scan(&s.ID, &s.Severity, &s.Weight, &s.Color, &s.Label, &t)
	s.UpdatedAt = ISOTime(t)
	return s, err
}

// GetSeverityWeights lists severity weights, highest first.
func (d *DB) GetSeverityWeights(ctx context.Context) ([]SeverityWeightRow, error) {
	rows, err := d.Pool.Query(ctx, `SELECT id::text, severity, weight, color, label, updated_at FROM severity_config ORDER BY weight DESC`)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (SeverityWeightRow, error) { return scanSeverity(r) })
}

// UpdateSeverityWeight changes one weight.
func (d *DB) UpdateSeverityWeight(ctx context.Context, severity string, weight int) (*SeverityWeightRow, error) {
	s, err := scanSeverity(d.Pool.QueryRow(ctx, `UPDATE severity_config SET weight = $2, updated_at = NOW() WHERE severity = $1
		RETURNING id::text, severity, weight, color, label, updated_at`, severity, weight))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("Unknown severity: %s", severity)
	}
	return &s, err
}

// CheckGroupOrderRow is the display position of a check group.
type CheckGroupOrderRow struct {
	CheckGroup   string  `json:"checkGroup"`
	DisplayOrder int     `json:"displayOrder"`
	UpdatedAt    ISOTime `json:"updatedAt"`
}

// GetCheckGroupOrder lists the display order.
func (d *DB) GetCheckGroupOrder(ctx context.Context) ([]CheckGroupOrderRow, error) {
	rows, err := d.Pool.Query(ctx, `SELECT check_group, display_order, updated_at FROM check_group_order ORDER BY display_order ASC`)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (CheckGroupOrderRow, error) {
		var x CheckGroupOrderRow
		var t time.Time
		err := r.Scan(&x.CheckGroup, &x.DisplayOrder, &t)
		x.UpdatedAt = ISOTime(t)
		return x, err
	})
}

// OrderItem is one entry of an order update.
type OrderItem struct {
	CheckGroup   string `json:"checkGroup"`
	DisplayOrder int    `json:"displayOrder"`
}

// UpdateCheckGroupOrder updates all positions in one transaction.
func (d *DB) UpdateCheckGroupOrder(ctx context.Context, order []OrderItem) ([]CheckGroupOrderRow, error) {
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	for _, it := range order {
		if _, err := tx.Exec(ctx, `UPDATE check_group_order SET display_order = $1, updated_at = NOW() WHERE check_group = $2`, it.DisplayOrder, it.CheckGroup); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return d.GetCheckGroupOrder(ctx)
}
