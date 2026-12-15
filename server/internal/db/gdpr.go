package db

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// pgTimestampJSON matches a timestamptz as PostgreSQL writes it in JSON.
var pgTimestampJSON = regexp.MustCompile(`"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?[+-]\d{2}:\d{2}"`)

// jsTimestamps rewrites timestamps to the format the former server sent
// (node-pg Date, then toISOString: UTC, milliseconds truncated, "Z").
// It works on the JSON text so the column order of each row stays.
func jsTimestamps(raw []byte) []byte {
	return pgTimestampJSON.ReplaceAllFunc(raw, func(m []byte) []byte {
		t, err := time.Parse("2006-01-02T15:04:05.999999999-07:00", string(m[1:len(m)-1]))
		if err != nil {
			return m
		}
		return []byte(`"` + t.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z") + `"`)
	})
}

// queryJSONRows returns the rows of a query as a list of JSON objects.
func queryJSONRows(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sql string, args ...any) ([]json.RawMessage, error) {
	var raw []byte
	if err := q.QueryRow(ctx, `SELECT COALESCE(json_agg(t), '[]'::json) FROM (`+sql+`) t`, args...).Scan(&raw); err != nil {
		return nil, err
	}
	var out []json.RawMessage
	err := json.Unmarshal(jsTimestamps(raw), &out)
	return out, err
}

func idOf(r json.RawMessage) string {
	var v struct {
		ID any `json:"id"`
	}
	_ = json.Unmarshal(r, &v)
	return fmt.Sprint(v.ID)
}

// ExportAllUserData returns every row linked to a user, grouped by table
// (GDPR Art. 15). Same tables and rules as the former exportAllUserData.
func (d *DB) ExportAllUserData(ctx context.Context, userID string) (map[string][]json.RawMessage, error) {
	data := map[string][]json.RawMessage{}
	add := func(table string, rows []json.RawMessage, dedupe bool) {
		if len(rows) == 0 {
			return
		}
		if !dedupe {
			data[table] = rows
			return
		}
		seen := map[string]bool{}
		for _, r := range data[table] {
			seen[idOf(r)] = true
		}
		for _, r := range rows {
			if !seen[idOf(r)] {
				data[table] = append(data[table], r)
			}
		}
	}
	q := func(sql string, args ...any) []json.RawMessage {
		rows, err := queryJSONRows(ctx, d.Pool, sql, args...)
		if err != nil {
			panic(err)
		}
		return rows
	}
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(error); ok {
					err = e
					return
				}
				panic(r)
			}
		}()
		users := q(`SELECT * FROM users WHERE id = $1`, userID)
		data["users"] = users
		full := q(`SELECT * FROM reviews WHERE user_id = $1 OR student_id = $1`, userID)
		sup := q(`SELECT id, user_id, status, provider, review_mode, file_name, created_at, updated_at, completed_at, supervisor_id, student_id
			FROM reviews WHERE supervisor_id = $1 AND user_id != $1 AND (student_id IS NULL OR student_id != $1)`, userID)
		data["reviews"] = append(append([]json.RawMessage{}, full...), sup...)
		var ids []string
		for _, r := range full {
			ids = append(ids, idOf(r))
		}
		if len(ids) > 0 {
			for _, t := range []string{"check_performance", "review_audit_log", "annotation_history", "review_notes", "review_tags",
				"review_assignments", "finding_resolutions", "token_usage", "review_versions", "finding_sla", "severity_overrides", "finding_approvals"} {
				add(t, q(`SELECT * FROM `+t+` WHERE review_id = ANY($1::uuid[])`, ids), false)
			}
			pr := q(`SELECT * FROM proposal_relationships WHERE source_review_id = ANY($1::uuid[])`, ids)
			add("proposal_relationships", pr, false)
			add("proposal_relationships", q(`SELECT * FROM proposal_relationships WHERE target_review_id = ANY($1::uuid[])`, ids), true)
			// Both sides must be the user's own reviews (a summary of a mixed pair would show another person's findings).
			add("revision_summaries", q(`SELECT * FROM revision_summaries WHERE old_review_id = ANY($1::uuid[]) AND new_review_id = ANY($1::uuid[])`, ids), false)
		}
		for _, t := range []string{"notifications", "pinned_reviews", "readiness_checklists", "comment_reactions"} {
			add(t, q(`SELECT * FROM `+t+` WHERE user_id = $1`, userID), false)
		}
		add("peer_pairings", q(`SELECT * FROM peer_pairings WHERE student_a_id = $1 OR student_b_id = $1`, userID), false)
		for _, tc := range [][2]string{{"review_audit_log", "user_id"}, {"annotation_history", "user_id"}, {"review_notes", "user_id"},
			{"finding_resolutions", "changed_by"}, {"severity_overrides", "changed_by"}, {"finding_approvals", "approved_by"},
			{"review_assignments", "assigned_to"}, {"review_assignments", "assigned_by"}, {"review_tags", "created_by"},
			{"finding_sla", "set_by"}, {"proposal_relationships", "created_by"}} {
			add(tc[0], q(`SELECT * FROM `+tc[0]+` WHERE `+tc[1]+` = $1`, userID), true)
		}
		for _, tc := range [][2]string{{"review_templates", "created_by"}, {"prompt_snippets", "created_by"}, {"custom_prompts", "updated_by"},
			{"submission_deadlines", "created_by"}, {"review_schedules", "created_by"}, {"finding_patterns", "created_by"}} {
			add(tc[0], q(`SELECT * FROM `+tc[0]+` WHERE `+tc[1]+` = $1`, userID), false)
		}
		add("review_schedules", q(`SELECT * FROM review_schedules WHERE $1 = ANY(target_users)`, userID), true)
	}()
	return data, err
}

// EraseResult reports what an erasure deleted.
type EraseResult struct {
	DeletedReviewCount int
	DeletedReviewIDs   []string
	DeletedPdfPaths    []string
}

// EraseAllUserData permanently deletes a user's data (GDPR Art. 17), with the
// same ownership rules as the former eraseAllUserData.
func (d *DB) EraseAllUserData(ctx context.Context, userID string) (*EraseResult, error) {
	MarkErased(userID)
	res, err := d.eraseTx(ctx, userID)
	if err != nil {
		erasedMu.Lock()
		delete(erasedUserIDs, userID)
		erasedMu.Unlock()
		return nil, err
	}
	upsertedMu.Lock()
	for k := range upsertedUsers {
		if len(k) > len(userID) && k[:len(userID)+1] == userID+":" {
			delete(upsertedUsers, k)
		}
	}
	upsertedMu.Unlock()
	return res, nil
}

func (d *DB) eraseTx(ctx context.Context, userID string) (*EraseResult, error) {
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Wait for reviews being created for this person; later ones see the
	// erasure (see InsertReview).
	if err := lockPeople(ctx, tx, userID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id::text, pdf_path FROM reviews WHERE student_id = $1 OR (user_id = $1 AND (student_id IS NULL OR student_id = $1)) FOR UPDATE`, userID)
	if err != nil {
		return nil, err
	}
	type idPath struct {
		id   string
		path *string
	}
	list, err := rowsTo(rows, func(r pgx.Rows) (idPath, error) { var x idPath; return x, r.Scan(&x.id, &x.path) })
	if err != nil {
		return nil, err
	}
	res := &EraseResult{DeletedPdfPaths: []string{}}
	var ids []string
	for _, x := range list {
		ids = append(ids, x.id)
		if x.path != nil && *x.path != "" {
			res.DeletedPdfPaths = append(res.DeletedPdfPaths, *x.path)
		}
	}
	res.DeletedReviewCount = len(ids)
	res.DeletedReviewIDs = ids
	exec := func(sql string, args ...any) error { _, err := tx.Exec(ctx, sql, args...); return err }

	// Reviews uploaded for a student move to the student. A run of such a
	// review was stopped with the account, so it ends as cancelled.
	if err := exec(`UPDATE reviews SET user_id = student_id,
		user_email = COALESCE((SELECT email FROM users WHERE users.id = reviews.student_id), user_email),
		user_name = COALESCE((SELECT name FROM users WHERE users.id = reviews.student_id), user_name),
		status = CASE WHEN status = 'running' THEN 'error' ELSE status END,
		error_message = CASE WHEN status = 'running' THEN 'Cancelled: the uploader deleted their account' ELSE error_message END,
		supervisor_id = NULL, student_id = NULL, updated_at = NOW()
		WHERE user_id = $1 AND student_id IS NOT NULL AND student_id != $1`, userID); err != nil {
		return nil, err
	}
	// A review a third person (an admin) uploaded for this supervisor's student
	// moves to the student too; otherwise the student would lose it.
	if err := exec(`UPDATE reviews SET user_id = student_id,
		user_email = COALESCE((SELECT email FROM users WHERE users.id = reviews.student_id), user_email),
		user_name = COALESCE((SELECT name FROM users WHERE users.id = reviews.student_id), user_name),
		supervisor_id = NULL, student_id = NULL, updated_at = NOW()
		WHERE supervisor_id = $1 AND user_id != $1 AND student_id IS NOT NULL AND student_id != $1 AND user_id != student_id`, userID); err != nil {
		return nil, err
	}
	if err := exec(`UPDATE reviews SET supervisor_id = NULL, student_id = NULL, updated_at = NOW() WHERE supervisor_id = $1 AND user_id != $1`, userID); err != nil {
		return nil, err
	}
	excl := ids
	if len(excl) == 0 {
		excl = []string{"00000000-0000-0000-0000-000000000000"}
	}
	arows, err := tx.Query(ctx, `SELECT id::text, annotations FROM reviews WHERE annotations IS NOT NULL AND id != ALL($1::uuid[]) AND annotations::text LIKE $2`,
		excl, "%"+userID+"%")
	if err != nil {
		return nil, err
	}
	type idAnn struct {
		id  string
		raw []byte
	}
	anns, err := rowsTo(arows, func(r pgx.Rows) (idAnn, error) { var x idAnn; return x, r.Scan(&x.id, &x.raw) })
	if err != nil {
		return nil, err
	}
	for _, x := range anns {
		a := ParseAnnotations(x.raw)
		changed := false
		for k, e := range a {
			if len(e.Comments) == 0 {
				continue
			}
			kept := []Comment{}
			for _, c := range e.Comments {
				if c.AuthorID == userID {
					continue
				}
				if c.ResolvedBy == userID {
					c.ResolvedBy, c.ResolvedByName = "", ""
					changed = true
				}
				kept = append(kept, c)
			}
			if len(kept) != len(e.Comments) {
				changed = true
			}
			if len(kept) == 0 {
				e.Comments = nil
			} else {
				e.Comments = kept
			}
			a[k] = e
		}
		if changed {
			b, _ := json.Marshal(a)
			if err := exec(`UPDATE reviews SET annotations = $1, updated_at = NOW() WHERE id = $2`, string(b), x.id); err != nil {
				return nil, err
			}
		}
	}
	stmts := []string{
		`DELETE FROM comment_reactions WHERE user_id = $1`,
		`DELETE FROM peer_pairings WHERE student_a_id = $1 OR student_b_id = $1`,
		`DELETE FROM readiness_checklists WHERE user_id = $1`,
		`DELETE FROM pinned_reviews WHERE user_id = $1`,
		`DELETE FROM notifications WHERE user_id = $1`,
	}
	for _, s := range stmts {
		if err := exec(s, userID); err != nil {
			return nil, err
		}
	}
	if len(ids) > 0 {
		for _, s := range []string{
			`DELETE FROM check_performance WHERE review_id = ANY($1::uuid[])`,
			`DELETE FROM review_audit_log WHERE review_id = ANY($1::uuid[])`,
			`DELETE FROM annotation_history WHERE review_id = ANY($1::uuid[])`,
			`DELETE FROM revision_summaries WHERE old_review_id = ANY($1::uuid[]) OR new_review_id = ANY($1::uuid[])`,
		} {
			if err := exec(s, ids); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range []string{
		`DELETE FROM review_audit_log WHERE user_id = $1`,
		`DELETE FROM annotation_history WHERE user_id = $1`,
		`DELETE FROM review_notes WHERE user_id = $1`,
		`DELETE FROM finding_resolutions WHERE changed_by = $1`,
		`DELETE FROM severity_overrides WHERE changed_by = $1`,
		`DELETE FROM finding_approvals WHERE approved_by = $1`,
		`DELETE FROM review_assignments WHERE assigned_to = $1 OR assigned_by = $1`,
		`DELETE FROM finding_sla WHERE set_by = $1`,
		`DELETE FROM review_tags WHERE created_by = $1`,
		`DELETE FROM proposal_relationships WHERE created_by = $1`,
		`UPDATE review_templates SET created_by = 'deleted-user' WHERE created_by = $1`,
		`UPDATE prompt_snippets SET created_by = 'deleted-user' WHERE created_by = $1`,
		`UPDATE custom_prompts SET updated_by = 'deleted-user' WHERE updated_by = $1`,
		`UPDATE submission_deadlines SET created_by = 'deleted-user' WHERE created_by = $1`,
		`UPDATE review_schedules SET created_by = 'deleted-user' WHERE created_by = $1`,
		`UPDATE finding_patterns SET created_by = 'deleted-user' WHERE created_by = $1`,
		`UPDATE review_schedules SET target_users = array_remove(target_users, $1) WHERE $1 = ANY(target_users)`,
		`DELETE FROM app_sessions WHERE user_id = $1`,
	} {
		if err := exec(s, userID); err != nil {
			return nil, err
		}
	}
	if len(ids) > 0 {
		if err := exec(`DELETE FROM reviews WHERE id = ANY($1::uuid[])`, ids); err != nil {
			return nil, err
		}
	}
	if err := exec(`DELETE FROM users WHERE id = $1`, userID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return res, nil
}
