package db

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Comment is a supervisor comment on a finding (stored in reviews.annotations).
type Comment struct {
	ID             string    `json:"id"`
	Text           string    `json:"text"`
	AuthorName     string    `json:"authorName"`
	AuthorID       string    `json:"authorId,omitempty"`
	CreatedAt      string    `json:"createdAt"`
	ParentID       string    `json:"parentId,omitempty"`
	ThreadStatus   string    `json:"threadStatus,omitempty"`
	ResolvedBy     string    `json:"resolvedBy,omitempty"`
	ResolvedByName string    `json:"resolvedByName,omitempty"`
	ResolvedAt     string    `json:"resolvedAt,omitempty"`
	Replies        []Comment `json:"replies,omitempty"`
}

// AnnotationEntry is the per-finding annotation.
type AnnotationEntry struct {
	Status    string    `json:"status,omitempty"`
	UpdatedAt string    `json:"updatedAt"`
	Comments  []Comment `json:"comments,omitempty"`
}

// Annotations maps stringified finding indices to entries.
type Annotations map[string]AnnotationEntry

// ParseAnnotations decodes the JSONB value (null/invalid -> empty).
func ParseAnnotations(raw json.RawMessage) Annotations {
	a := Annotations{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &a)
	}
	if a == nil {
		a = Annotations{}
	}
	return a
}

// nowISO is JavaScript new Date().toISOString().
func nowISO() string { return ISOTime(time.Now()).String() }

// NowISO is exported for handlers.
func NowISO() string { return nowISO() }

func (d *DB) mergeAnnotations(ctx context.Context, reviewID string, fn func(Annotations) Annotations) (Annotations, error) {
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT annotations FROM reviews WHERE id = $1 FOR UPDATE`, reviewID).Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	merged := fn(ParseAnnotations(raw))
	b, err := json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE reviews SET annotations = $1::jsonb, updated_at = NOW() WHERE id = $2`, string(b), reviewID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return merged, nil
}

// StatusUpdate is a client-sent annotation status.
type StatusUpdate struct {
	Status    string
	UpdatedAt string
}

// SaveAnnotations applies status updates and keeps existing comments.
func (d *DB) SaveAnnotations(ctx context.Context, reviewID string, updates map[string]StatusUpdate) error {
	_, err := d.mergeAnnotations(ctx, reviewID, func(cur Annotations) Annotations {
		out := Annotations{}
		for k, e := range cur {
			if _, ok := updates[k]; !ok && len(e.Comments) > 0 {
				out[k] = AnnotationEntry{UpdatedAt: e.UpdatedAt, Comments: e.Comments}
			}
		}
		for k, u := range updates {
			e := AnnotationEntry{Status: u.Status, UpdatedAt: u.UpdatedAt}
			if ex, ok := cur[k]; ok && len(ex.Comments) > 0 {
				e.Comments = ex.Comments
			}
			out[k] = e
		}
		return out
	})
	return err
}

// AddComment appends a comment to a finding.
func (d *DB) AddComment(ctx context.Context, reviewID, findingIndex string, c Comment) (Annotations, error) {
	return d.mergeAnnotations(ctx, reviewID, func(cur Annotations) Annotations {
		e, ok := cur[findingIndex]
		if !ok {
			e = AnnotationEntry{UpdatedAt: nowISO()}
		}
		e.Comments = append(append([]Comment{}, e.Comments...), c)
		e.UpdatedAt = nowISO()
		cur[findingIndex] = e
		return cur
	})
}

// DeleteComment removes a comment and its direct replies.
func (d *DB) DeleteComment(ctx context.Context, reviewID, findingIndex, commentID string) (Annotations, error) {
	return d.mergeAnnotations(ctx, reviewID, func(cur Annotations) Annotations {
		e, ok := cur[findingIndex]
		if !ok || e.Comments == nil {
			return cur
		}
		kept := []Comment{}
		for _, c := range e.Comments {
			if c.ID != commentID && c.ParentID != commentID {
				kept = append(kept, c)
			}
		}
		if e.Status == "" && len(kept) == 0 {
			delete(cur, findingIndex)
			return cur
		}
		e.Comments, e.UpdatedAt = kept, nowISO()
		cur[findingIndex] = e
		return cur
	})
}

// ResolveThread resolves or reopens a top-level comment thread.
func (d *DB) ResolveThread(ctx context.Context, reviewID, findingIndex, commentID, userID, userName, status string) (Annotations, error) {
	return d.mergeAnnotations(ctx, reviewID, func(cur Annotations) Annotations {
		e, ok := cur[findingIndex]
		if !ok || e.Comments == nil {
			return cur
		}
		out := make([]Comment, 0, len(e.Comments))
		for _, c := range e.Comments {
			if c.ID == commentID && c.ParentID == "" {
				if status == "resolved" {
					c.ThreadStatus, c.ResolvedBy, c.ResolvedByName, c.ResolvedAt = "resolved", userID, userName, nowISO()
				} else {
					c = Comment{ID: c.ID, Text: c.Text, AuthorName: c.AuthorName, AuthorID: c.AuthorID, CreatedAt: c.CreatedAt, ThreadStatus: "open"}
				}
			}
			out = append(out, c)
		}
		e.Comments, e.UpdatedAt = out, nowISO()
		cur[findingIndex] = e
		return cur
	})
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func sortByCreated(cs []Comment) {
	sort.SliceStable(cs, func(i, j int) bool { return parseTime(cs[i].CreatedAt).Before(parseTime(cs[j].CreatedAt)) })
}

// SanitizeAnnotations strips authorId/resolvedBy and nests replies under
// their top-level comment, sorted oldest first.
func SanitizeAnnotations(a Annotations) map[string]any {
	out := map[string]any{}
	for k, e := range a {
		if len(e.Comments) == 0 {
			out[k] = e
			continue
		}
		cleaned := make([]Comment, len(e.Comments))
		for i, c := range e.Comments {
			c.AuthorID, c.ResolvedBy, c.Replies = "", "", nil
			cleaned[i] = c
		}
		replies := map[string][]Comment{}
		for _, c := range cleaned {
			if c.ParentID != "" {
				replies[c.ParentID] = append(replies[c.ParentID], c)
			}
		}
		for _, r := range replies {
			sortByCreated(r)
		}
		var top []Comment
		for _, c := range cleaned {
			if c.ParentID == "" {
				top = append(top, c)
			}
		}
		sortByCreated(top)
		threaded := make([]map[string]any, 0, len(top))
		for _, c := range top {
			m := commentMap(c)
			rs := make([]map[string]any, 0, len(replies[c.ID]))
			for _, r := range replies[c.ID] {
				rs = append(rs, commentMap(r))
			}
			m["replies"] = rs
			threaded = append(threaded, m)
		}
		entry := map[string]any{"updatedAt": e.UpdatedAt, "comments": threaded}
		if e.Status != "" {
			entry["status"] = e.Status
		}
		out[k] = entry
	}
	return out
}

func commentMap(c Comment) map[string]any {
	b, _ := json.Marshal(c)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

// ClaimReviewForRetry resets a review to running and increments retry_count.
// It claims an errored review, or a running one whose worker has ended (the
// caller checks that no session is active; one replica holds all sessions).
// expectedRetry makes concurrent claims of the same attempt fail. Returns
// ErrNotFound if the claim failed.
func (d *DB) ClaimReviewForRetry(ctx context.Context, id, model string, expectedRetry int) (*ReviewRow, error) {
	r, err := scanReview(d.Pool.QueryRow(ctx, `UPDATE reviews r SET status = 'running', model = $2, error_message = NULL,
		feedback = NULL, completed_at = NULL, annotations = '{}', retry_count = retry_count + 1, updated_at = NOW()
		WHERE id = $1 AND retry_count = $3 AND status IN ('error', 'running') AND deleted_at IS NULL
		RETURNING `+reviewCols, id, model, expectedRetry), false)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// RoleProviderRow is one row of role_provider_config.
type RoleProviderRow struct {
	Role      string   `json:"role"`
	Providers []string `json:"providers"`
	UpdatedAt ISOTime  `json:"updatedAt"`
}

// GetRoleProviderConfig lists the provider allowlist per role.
func (d *DB) GetRoleProviderConfig(ctx context.Context) ([]RoleProviderRow, error) {
	rows, err := d.Pool.Query(ctx, `SELECT role, providers, updated_at FROM role_provider_config ORDER BY role`)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (RoleProviderRow, error) {
		var x RoleProviderRow
		var t time.Time
		err := r.Scan(&x.Role, &x.Providers, &t)
		x.UpdatedAt = ISOTime(t)
		return x, err
	})
}

// UpdateRoleProviders stores the canonical (deduplicated, sorted) provider list.
func (d *DB) UpdateRoleProviders(ctx context.Context, role string, providers []string) (*RoleProviderRow, error) {
	set := map[string]bool{}
	var canon []string
	for _, p := range providers {
		if !set[p] {
			set[p] = true
			canon = append(canon, p)
		}
	}
	sort.Strings(canon)
	var x RoleProviderRow
	var t time.Time
	err := d.Pool.QueryRow(ctx, `INSERT INTO role_provider_config (role, providers) VALUES ($1, $2)
		ON CONFLICT (role) DO UPDATE SET providers = EXCLUDED.providers, updated_at = NOW()
		RETURNING role, providers, updated_at`, role, canon).Scan(&x.Role, &x.Providers, &t)
	x.UpdatedAt = ISOTime(t)
	return &x, err
}
