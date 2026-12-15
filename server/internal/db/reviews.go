package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ReviewRow mirrors the former ReviewRow (src/lib/db.ts).
type ReviewRow struct {
	ID                string          `json:"id"`
	UserID            string          `json:"userId"`
	UserEmail         string          `json:"userEmail"`
	UserName          string          `json:"userName"`
	Provider          string          `json:"provider"`
	Model             *string         `json:"model"`
	ReviewMode        string          `json:"reviewMode"`
	Status            string          `json:"status"`
	FileName          *string         `json:"fileName"`
	CreatedAt         ISOTime         `json:"createdAt"`
	UpdatedAt         ISOTime         `json:"updatedAt"`
	CompletedAt       *ISOTime        `json:"completedAt"`
	Feedback          json.RawMessage `json:"feedback"`
	ErrorMessage      *string         `json:"errorMessage"`
	ShareToken        *string         `json:"shareToken"`
	ShareExpiresAt    *ISOTime        `json:"shareExpiresAt"`
	SharePasswordHash *string         `json:"sharePasswordHash"`
	Annotations       json.RawMessage `json:"annotations"`
	PdfPath           *string         `json:"pdfPath"`
	SelectedGroups    json.RawMessage `json:"selectedGroups"`
	RetryCount        int             `json:"retryCount"`
	DeletedAt         *ISOTime        `json:"deletedAt"`
	WorkflowStatus    string          `json:"workflowStatus"`
	SupervisorID      *string         `json:"supervisorId"`
	StudentID         *string         `json:"studentId"`
	SupervisorName    *string         `json:"supervisorName"`
	StudentName       *string         `json:"studentName"`
	ContentHash       *string         `json:"contentHash"`
}

// SelectedGroupList decodes selected_groups.
func (r *ReviewRow) SelectedGroupList() []string {
	var out []string
	if len(r.SelectedGroups) > 0 && string(r.SelectedGroups) != "null" {
		_ = json.Unmarshal(r.SelectedGroups, &out)
	}
	return out
}

// reviewCols is the column list scanned by scanReview (r.* order independent).
const reviewCols = `r.id, r.user_id, r.user_email, r.user_name, r.provider, r.model, r.review_mode, r.status, r.file_name,
	r.created_at, r.updated_at, r.completed_at, r.feedback, r.error_message, r.share_token, r.share_expires_at,
	r.share_password_hash, r.annotations, r.pdf_path, r.selected_groups, r.retry_count, r.deleted_at,
	r.workflow_status, r.supervisor_id, r.student_id, r.content_hash`

func scanReview(row pgx.Row, withNames bool) (*ReviewRow, error) {
	var r ReviewRow
	var mode, wf *string
	var created, updated time.Time
	var completed, shareExp, deleted *time.Time
	var feedback, annotations, groups []byte
	dest := []any{&r.ID, &r.UserID, &r.UserEmail, &r.UserName, &r.Provider, &r.Model, &mode, &r.Status, &r.FileName,
		&created, &updated, &completed, &feedback, &r.ErrorMessage, &r.ShareToken, &shareExp,
		&r.SharePasswordHash, &annotations, &r.PdfPath, &groups, &r.RetryCount, &deleted,
		&wf, &r.SupervisorID, &r.StudentID, &r.ContentHash}
	if withNames {
		dest = append(dest, &r.SupervisorName, &r.StudentName)
	}
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	r.ReviewMode = "proposal"
	if mode != nil && *mode == "thesis" {
		r.ReviewMode = "thesis"
	}
	r.WorkflowStatus = "draft"
	if wf != nil {
		r.WorkflowStatus = *wf
	}
	r.CreatedAt, r.UpdatedAt = ISOTime(created), ISOTime(updated)
	r.CompletedAt, r.ShareExpiresAt, r.DeletedAt = isoPtr(completed), isoPtr(shareExp), isoPtr(deleted)
	r.Feedback = nullJSON(feedback)
	r.Annotations = json.RawMessage(annotations)
	if len(annotations) == 0 || string(annotations) == "null" {
		r.Annotations = json.RawMessage(`{}`)
	}
	r.SelectedGroups = nullJSON(groups)
	return &r, nil
}

func nullJSON(b []byte) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return json.RawMessage(b)
}

// ReviewMeta are the fields written when a review is created or finished.
type ReviewMeta struct {
	UserID, UserEmail, UserName, Provider string
	Model                                 *string
	ReviewMode                            string
	FileName                              *string
	SupervisorID, StudentID               *string
}

// lockPeople takes transaction-scoped advisory locks for the given user IDs,
// in a fixed order. Review creation and account erasure take them, so they run
// one after the other for the same person.
func lockPeople(ctx context.Context, tx pgx.Tx, ids ...string) error {
	seen := map[string]bool{}
	var list []string
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			list = append(list, id)
		}
	}
	sort.Strings(list)
	for _, id := range list {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7316))`, id); err != nil {
			return err
		}
	}
	return nil
}

// peopleErased reports, after lockPeople, whether the uploader or the assigned
// student was erased. EraseAllUserData marks the user before its transaction
// takes the lock, so with the lock held this check sees every erasure that
// could miss the new row (one replica; the mark lives in memory).
func peopleErased(m ReviewMeta) bool {
	return IsErased(m.UserID) || (m.StudentID != nil && IsErased(*m.StudentID))
}

// InsertReview stores a new running review. It returns ErrUserErased when the
// uploader or the assigned student was erased (an erasure that ran meanwhile).
func (d *DB) InsertReview(ctx context.Context, id string, m ReviewMeta, pdfPath *string, selectedGroups []string, contentHash *string) error {
	var groups any
	if selectedGroups != nil {
		b, _ := json.Marshal(selectedGroups)
		groups = string(b)
	}
	mode := m.ReviewMode
	if mode == "" {
		mode = "proposal"
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	student := ""
	if m.StudentID != nil {
		student = *m.StudentID
	}
	if err := lockPeople(ctx, tx, m.UserID, student); err != nil {
		return err
	}
	if peopleErased(m) {
		return ErrUserErased
	}
	if _, err := tx.Exec(ctx, `INSERT INTO reviews (id, user_id, user_email, user_name, provider, model, review_mode, file_name, pdf_path, selected_groups, supervisor_id, student_id, content_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT (id) DO NOTHING`,
		id, m.UserID, m.UserEmail, m.UserName, m.Provider, m.Model, mode, m.FileName, pdfPath, groups, m.SupervisorID, m.StudentID, contentHash); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// finishReview writes a terminal state. It only updates the existing row, and
// only while it is still the same running attempt (status 'running' and the
// given retry_count): late results of a cancelled or superseded attempt cannot
// overwrite newer state, and a review deleted by account erasure is never
// written back.
func (d *DB) finishReview(ctx context.Context, id, status string, feedback any, errMsg *string, m ReviewMeta, retryCount int) error {
	if IsErased(m.UserID) || (m.StudentID != nil && IsErased(*m.StudentID)) {
		return ErrNotCurrent
	}
	var fb any
	if feedback != nil {
		b, err := json.Marshal(feedback)
		if err != nil {
			return err
		}
		fb = string(b)
	}
	setClause := `status = 'done', feedback = $2, error_message = NULL`
	args := []any{id, fb, retryCount}
	if status == "error" {
		setClause = `status = 'error', error_message = $2, feedback = NULL`
		args = []any{id, errMsg, retryCount}
	}
	tag, err := d.Pool.Exec(ctx, `UPDATE reviews SET `+setClause+`, completed_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status = 'running' AND retry_count = $3 AND deleted_at IS NULL`, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		slog.Warn("terminal review write skipped: attempt no longer current", "review_id", id, "status", status, "retry_count", retryCount)
		return ErrNotCurrent
	}
	return nil
}

// ErrNotCurrent means a terminal write changed nothing: the review was deleted,
// or another attempt or a cancel already ended it.
var ErrNotCurrent = errors.New("review attempt is no longer current")

// CompleteReview stores the feedback of a finished attempt.
func (d *DB) CompleteReview(ctx context.Context, id string, feedback any, m ReviewMeta, retryCount int) error {
	return d.finishReview(ctx, id, "done", feedback, nil, m, retryCount)
}

// FailReview stores the error of a failed attempt.
func (d *DB) FailReview(ctx context.Context, id, msg string, m ReviewMeta, retryCount int) error {
	return d.finishReview(ctx, id, "error", nil, &msg, m, retryCount)
}

// AddManualFinding appends a finding; returns its index or -1 when the review is not complete.
func (d *DB) AddManualFinding(ctx context.Context, reviewID string, finding any) (int, error) {
	b, err := json.Marshal(finding)
	if err != nil {
		return -1, err
	}
	var n int
	err = d.Pool.QueryRow(ctx, `UPDATE reviews SET feedback = jsonb_set(feedback, '{findings}',
		COALESCE(feedback->'findings', '[]'::jsonb) || $2::jsonb), updated_at = NOW()
		WHERE id = $1 AND status = 'done' AND feedback IS NOT NULL
		RETURNING jsonb_array_length(feedback->'findings')`, reviewID, string(b)).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return -1, nil
	}
	if err != nil {
		return -1, err
	}
	return n - 1, nil
}

// SoftDeleteReview marks a review deleted. Returns false if nothing changed.
func (d *DB) SoftDeleteReview(ctx context.Context, id string) (bool, error) {
	tag, err := d.Pool.Exec(ctx, `UPDATE reviews SET deleted_at = NOW(), updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL`, id)
	return tag.RowsAffected() > 0, err
}

// GetReviewPeople returns owner, student and supervisor of a review, also when
// it is soft-deleted (for access checks), or nil when there is no such row.
func (d *DB) GetReviewPeople(ctx context.Context, id string) (*ReviewRow, error) {
	var r ReviewRow
	err := d.Pool.QueryRow(ctx, `SELECT user_id, student_id, supervisor_id FROM reviews WHERE id = $1`, id).Scan(&r.UserID, &r.StudentID, &r.SupervisorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.ID = id
	return &r, nil
}

// GetReviewByID returns a non-deleted review with supervisor/student names,
// or nil when there is none (like the former getReviewById).
func (d *DB) GetReviewByID(ctx context.Context, id string) (*ReviewRow, error) {
	r, err := scanReview(d.Pool.QueryRow(ctx, `SELECT `+reviewCols+`, su.name, st.name FROM reviews r
		LEFT JOIN users su ON su.id = r.supervisor_id LEFT JOIN users st ON st.id = r.student_id
		WHERE r.id = $1 AND r.deleted_at IS NULL`, id), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

var allowedSort = map[string]bool{"created_at": true, "file_name": true, "provider": true, "status": true, "user_name": true, "workflow_status": true}

// ReviewQuery are the list filters.
type ReviewQuery struct {
	UserID  string // "" = all (admin)
	Limit   int
	Offset  int
	SortBy  string
	SortDir string
	Search  string
}

func reviewWhere(userID, search string) (string, []any) {
	conds := []string{"deleted_at IS NULL"}
	var params []any
	if userID != "" {
		params = append(params, userID)
		conds = append(conds, fmt.Sprintf("(user_id = $%d OR student_id = $%d)", len(params), len(params)))
	}
	if search != "" {
		params = append(params, "%"+search+"%")
		n := len(params)
		conds = append(conds, fmt.Sprintf("(file_name ILIKE $%d OR user_name ILIKE $%d OR user_email ILIKE $%d OR EXISTS (SELECT 1 FROM review_tags rt WHERE rt.review_id = reviews.id AND rt.tag ILIKE $%d))", n, n, n, n))
	}
	return "WHERE " + strings.Join(conds, " AND "), params
}

// QueryReviews lists reviews.
func (d *DB) QueryReviews(ctx context.Context, q ReviewQuery) ([]*ReviewRow, error) {
	where, params := reviewWhere(q.UserID, q.Search)
	col := "created_at"
	if allowedSort[q.SortBy] {
		col = q.SortBy
	}
	dir := "DESC"
	if q.SortDir == "asc" {
		dir = "ASC"
	}
	params = append(params, q.Limit, q.Offset)
	sql := fmt.Sprintf(`SELECT %s FROM reviews r %s ORDER BY %s %s, id DESC LIMIT $%d OFFSET $%d`,
		reviewCols, strings.Replace(where, "reviews.id", "r.id", 1), col, dir, len(params)-1, len(params))
	rows, err := d.Pool.Query(ctx, sql, params...)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (*ReviewRow, error) { return scanReview(r, false) })
}

// GroupedReviewItem is a row of the "group by file" view.
type GroupedReviewItem struct {
	ID           string  `json:"id"`
	FileName     *string `json:"fileName"`
	UserID       string  `json:"userId"`
	UserName     string  `json:"userName"`
	CreatedAt    ISOTime `json:"createdAt"`
	Status       string  `json:"status"`
	FindingCount int     `json:"findingCount"`
}

const groupedCap = 500

// QueryReviewsGrouped returns at most 500 lightweight rows.
func (d *DB) QueryReviewsGrouped(ctx context.Context, userID, search string) ([]GroupedReviewItem, int, bool, error) {
	where, params := reviewWhere(userID, search)
	var total int
	if err := d.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM reviews `+where, params...).Scan(&total); err != nil {
		return nil, 0, false, err
	}
	rows, err := d.Pool.Query(ctx, `SELECT id, file_name, user_id, user_name, created_at, status,
		CASE WHEN feedback IS NOT NULL AND jsonb_typeof(feedback->'findings') = 'array' THEN jsonb_array_length(feedback->'findings') ELSE 0 END
		FROM reviews `+where+` ORDER BY created_at DESC, id DESC LIMIT `+strconv.Itoa(groupedCap), params...)
	if err != nil {
		return nil, 0, false, err
	}
	items, err := rowsTo(rows, func(r pgx.Rows) (GroupedReviewItem, error) {
		var it GroupedReviewItem
		var t time.Time
		err := r.Scan(&it.ID, &it.FileName, &it.UserID, &it.UserName, &t, &it.Status, &it.FindingCount)
		it.CreatedAt = ISOTime(t)
		return it, err
	})
	return items, total, total > groupedCap, err
}

// GetReviewCount counts reviews for the list filters.
func (d *DB) GetReviewCount(ctx context.Context, userID, search string) (int, error) {
	where, params := reviewWhere(userID, search)
	var n int
	err := d.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM reviews `+where, params...).Scan(&n)
	return n, err
}

// ShareReview creates (or returns the existing) share token. The expiry and the
// password hash are the stored state; existed reports that a link already
// existed, so the request's settings were not applied.
func (d *DB) ShareReview(ctx context.Context, id string, expiresAt *time.Time, passwordHash *string) (token string, exp *ISOTime, storedHash *string, existed bool, err error) {
	for attempt := 0; attempt < 3; attempt++ {
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		newToken := hex.EncodeToString(b) // 16 hex chars, same format as before
		var tok string
		var stored *time.Time
		var hash *string
		err := d.Pool.QueryRow(ctx, `UPDATE reviews SET share_token = COALESCE(share_token, $2),
			share_expires_at = CASE WHEN share_token IS NULL THEN $3 ELSE share_expires_at END,
			share_password_hash = CASE WHEN share_token IS NULL THEN $4 ELSE share_password_hash END,
			updated_at = CASE WHEN share_token IS NULL THEN NOW() ELSE updated_at END
			WHERE id = $1 RETURNING share_token, share_expires_at, share_password_hash`, id, newToken, expiresAt, passwordHash).Scan(&tok, &stored, &hash)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, nil, false, ErrNotFound
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && attempt < 2 {
			continue
		}
		if err != nil {
			return "", nil, nil, false, err
		}
		return tok, isoPtr(stored), hash, tok != newToken, nil
	}
	return "", nil, nil, false, errors.New("failed to generate unique share token")
}

// UnshareReview revokes the share link.
func (d *DB) UnshareReview(ctx context.Context, id string) error {
	_, err := d.Pool.Exec(ctx, `UPDATE reviews SET share_token = NULL, share_expires_at = NULL, share_password_hash = NULL, updated_at = NOW() WHERE id = $1`, id)
	return err
}

// GetReviewByShareToken loads a review by token (includes the password hash; internal use).
func (d *DB) GetReviewByShareToken(ctx context.Context, token string) (*ReviewRow, error) {
	r, err := scanReview(d.Pool.QueryRow(ctx, `SELECT `+reviewCols+` FROM reviews r WHERE share_token = $1 AND deleted_at IS NULL`, token), false)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

// SharedReviewMeta is the metadata of a share link.
type SharedReviewMeta struct{ HasPassword, Expired bool }

// GetSharedReviewMeta checks a share token.
func (d *DB) GetSharedReviewMeta(ctx context.Context, token string) (*SharedReviewMeta, error) {
	var m SharedReviewMeta
	err := d.Pool.QueryRow(ctx, `SELECT share_password_hash IS NOT NULL,
		CASE WHEN share_expires_at IS NOT NULL AND share_expires_at < NOW() THEN TRUE ELSE FALSE END
		FROM reviews WHERE share_token = $1 AND deleted_at IS NULL`, token).Scan(&m.HasPassword, &m.Expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

// SharedReviewData is the safe projection for share links.
type SharedReviewData struct {
	ID          string
	Status      string
	Provider    string
	ReviewMode  string
	FileName    *string
	CreatedAt   ISOTime
	Feedback    json.RawMessage
	UserName    string
	Annotations json.RawMessage
}

// GetSharedReviewFull loads the shared review if the token is active.
func (d *DB) GetSharedReviewFull(ctx context.Context, token string) (*SharedReviewData, error) {
	var s SharedReviewData
	var mode *string
	var t time.Time
	var fb, ann []byte
	err := d.Pool.QueryRow(ctx, `SELECT id, status, provider, review_mode, file_name, created_at, feedback, user_name, annotations
		FROM reviews WHERE share_token = $1 AND (share_expires_at IS NULL OR share_expires_at > NOW()) AND deleted_at IS NULL`, token).
		Scan(&s.ID, &s.Status, &s.Provider, &mode, &s.FileName, &t, &fb, &s.UserName, &ann)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	s.ReviewMode = "proposal"
	if mode != nil && *mode == "thesis" {
		s.ReviewMode = "thesis"
	}
	s.CreatedAt = ISOTime(t)
	s.Feedback = nullJSON(fb)
	s.Annotations = json.RawMessage(ann)
	if len(ann) == 0 || string(ann) == "null" {
		s.Annotations = json.RawMessage(`{}`)
	}
	return &s, nil
}
