package db

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
)

// ReviewVersionRow mirrors the former ReviewVersionRow.
type ReviewVersionRow struct {
	ID            string  `json:"id"`
	GroupID       string  `json:"groupId"`
	ReviewID      string  `json:"reviewId"`
	VersionNumber int     `json:"versionNumber"`
	CreatedAt     ISOTime `json:"createdAt"`
}

// VersionGroup is a version group with its versions in order.
type VersionGroup struct {
	GroupID  string             `json:"groupId"`
	Versions []ReviewVersionRow `json:"versions"`
}

const versionCols = `id, group_id, review_id, version_number, created_at`

func scanVersion(r pgx.Row) (ReviewVersionRow, error) {
	var v ReviewVersionRow
	var created time.Time
	err := r.Scan(&v.ID, &v.GroupID, &v.ReviewID, &v.VersionNumber, &created)
	v.CreatedAt = ISOTime(created)
	return v, err
}

// LinkReviewVersion adds a review to a version group (a new group when groupID is empty).
func (d *DB) LinkReviewVersion(ctx context.Context, reviewID, groupID string) (*ReviewVersionRow, error) {
	gid := groupID
	if gid == "" {
		if err := d.Pool.QueryRow(ctx, "SELECT gen_random_uuid()::text").Scan(&gid); err != nil {
			return nil, err
		}
	}
	var maxVer int
	if err := d.Pool.QueryRow(ctx, "SELECT COALESCE(MAX(version_number), 0) FROM review_versions WHERE group_id = $1", gid).Scan(&maxVer); err != nil {
		return nil, err
	}
	v, err := scanVersion(d.Pool.QueryRow(ctx, `INSERT INTO review_versions (group_id, review_id, version_number)
		VALUES ($1, $2, $3) ON CONFLICT (review_id) DO NOTHING RETURNING `+versionCols, gid, reviewID, maxVer+1))
	if errors.Is(err, pgx.ErrNoRows) {
		v, err = scanVersion(d.Pool.QueryRow(ctx, "SELECT "+versionCols+" FROM review_versions WHERE review_id = $1", reviewID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.New("Failed to link review version")
		}
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// GetVersionGroup returns the version group of a review, or nil.
func (d *DB) GetVersionGroup(ctx context.Context, reviewID string) (*VersionGroup, error) {
	var gid string
	err := d.Pool.QueryRow(ctx, "SELECT group_id FROM review_versions WHERE review_id = $1", reviewID).Scan(&gid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d.GetVersionGroupByGroupID(ctx, gid)
}

// GetVersionGroupByGroupID returns all versions of a group ordered by version number, or nil.
func (d *DB) GetVersionGroupByGroupID(ctx context.Context, groupID string) (*VersionGroup, error) {
	rows, err := d.Pool.Query(ctx, "SELECT "+versionCols+" FROM review_versions WHERE group_id = $1 ORDER BY version_number ASC", groupID)
	if err != nil {
		return nil, err
	}
	vs, err := rowsTo(rows, func(r pgx.Rows) (ReviewVersionRow, error) { return scanVersion(r) })
	if err != nil || len(vs) == 0 {
		return nil, err
	}
	return &VersionGroup{GroupID: groupID, Versions: vs}, nil
}

// UnlinkReviewVersion removes a review from its version group.
func (d *DB) UnlinkReviewVersion(ctx context.Context, reviewID string) (bool, error) {
	tag, err := d.Pool.Exec(ctx, "DELETE FROM review_versions WHERE review_id = $1", reviewID)
	return tag.RowsAffected() > 0, err
}

// FindDuplicateReview finds a completed review with the same content, mode, owner, provider and model.
func (d *DB) FindDuplicateReview(ctx context.Context, contentHash, reviewMode, ownerID, provider string, model *string) (*ReviewRow, error) {
	r, err := scanReview(d.Pool.QueryRow(ctx, `SELECT `+reviewCols+`, su.name, st.name
		FROM reviews r
		LEFT JOIN users su ON su.id = r.supervisor_id
		LEFT JOIN users st ON st.id = r.student_id
		WHERE r.content_hash = $1
		  AND r.review_mode = $2
		  AND COALESCE(r.student_id, r.user_id) = $3
		  AND r.provider = $4
		  AND r.model IS NOT DISTINCT FROM $5
		  AND r.status = 'done'
		  AND r.deleted_at IS NULL
		ORDER BY r.created_at DESC
		LIMIT 1`, contentHash, reviewMode, ownerID, provider, model), true)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// Errors returned by CreateVersionedReview (messages match the former server).
var (
	ErrParentNotFound  = errors.New("Parent review not found")
	ErrParentNotDone   = errors.New("Parent review is not completed")
	ErrParentNotLatest = errors.New("Can only upload a new version from the latest version in the group")
	ErrUserErased      = errors.New("User account has been erased")
)

// CreateVersionedReview inserts a new running review as the next version of the parent's group.
func (d *DB) CreateVersionedReview(ctx context.Context, parentID, id string, m ReviewMeta, pdfPath *string, selectedGroups []string, contentHash *string) (int, string, error) {
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	student := ""
	if m.StudentID != nil {
		student = *m.StudentID
	}
	if err := lockPeople(ctx, tx, m.UserID, student); err != nil {
		return 0, "", err
	}
	if peopleErased(m) {
		return 0, "", ErrUserErased
	}

	var status string
	err = tx.QueryRow(ctx, "SELECT status FROM reviews WHERE id = $1 FOR UPDATE", parentID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", ErrParentNotFound
	}
	if err != nil {
		return 0, "", err
	}
	if status != "done" {
		return 0, "", ErrParentNotDone
	}
	var groupID string
	var parentVersion int
	err = tx.QueryRow(ctx, "SELECT group_id, version_number FROM review_versions WHERE review_id = $1", parentID).Scan(&groupID, &parentVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		if err = tx.QueryRow(ctx, "SELECT gen_random_uuid()::text").Scan(&groupID); err != nil {
			return 0, "", err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO review_versions (group_id, review_id, version_number) VALUES ($1, $2, 1)", groupID, parentID); err != nil {
			return 0, "", err
		}
		parentVersion = 1
	} else if err != nil {
		return 0, "", err
	}
	var maxVer int
	if err = tx.QueryRow(ctx, "SELECT COALESCE(MAX(version_number), 0) FROM review_versions WHERE group_id = $1", groupID).Scan(&maxVer); err != nil {
		return 0, "", err
	}
	if parentVersion != maxVer {
		return 0, "", ErrParentNotLatest
	}
	next := maxVer + 1
	var groups any
	if selectedGroups != nil {
		b, _ := json.Marshal(selectedGroups)
		groups = string(b)
	}
	mode := m.ReviewMode
	if mode == "" {
		mode = "proposal"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO reviews (id, user_id, user_email, user_name, provider, model, review_mode, file_name, pdf_path, selected_groups, supervisor_id, student_id, content_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		id, m.UserID, m.UserEmail, m.UserName, m.Provider, m.Model, mode, m.FileName, pdfPath, groups, m.SupervisorID, m.StudentID, contentHash); err != nil {
		return 0, "", err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO review_versions (group_id, review_id, version_number) VALUES ($1, $2, $3)", groupID, id, next); err != nil {
		return 0, "", err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, "", err
	}
	return next, groupID, nil
}

// GetPreviousVersionReviewID returns the closest earlier, not deleted version of a review.
func (d *DB) GetPreviousVersionReviewID(ctx context.Context, reviewID string) (*string, error) {
	var gid string
	var ver int
	err := d.Pool.QueryRow(ctx, "SELECT group_id, version_number FROM review_versions WHERE review_id = $1", reviewID).Scan(&gid, &ver)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var prev string
	err = d.Pool.QueryRow(ctx, `SELECT rv.review_id FROM review_versions rv JOIN reviews r ON r.id = rv.review_id
		WHERE rv.group_id = $1 AND rv.version_number < $2 AND r.deleted_at IS NULL
		ORDER BY rv.version_number DESC LIMIT 1`, gid, ver).Scan(&prev)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &prev, nil
}

// FindingAdjudication mirrors the former FindingAdjudication.
type FindingAdjudication struct {
	AnnotationStatus   string `json:"annotationStatus,omitempty"`
	OverriddenSeverity string `json:"overriddenSeverity,omitempty"`
	HasComments        bool   `json:"hasComments,omitempty"`
}

// GetAdjudicationsForReview combines annotation statuses, comments and severity overrides per finding index.
func (d *DB) GetAdjudicationsForReview(ctx context.Context, reviewID string) (map[int]*FindingAdjudication, error) {
	out := map[int]*FindingAdjudication{}
	var raw []byte
	err := d.Pool.QueryRow(ctx, "SELECT annotations FROM reviews WHERE id = $1", reviewID).Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if len(raw) > 0 {
		var entries map[string]struct {
			Status   any   `json:"status"`
			Comments []any `json:"comments"`
		}
		if json.Unmarshal(raw, &entries) == nil {
			for key, e := range entries {
				idx, ok := jsParseInt(key)
				if !ok || idx < 0 {
					continue
				}
				adj := &FindingAdjudication{}
				if s, _ := e.Status.(string); s == "dismissed" || s == "fixed" {
					adj.AnnotationStatus = s
				}
				if len(e.Comments) > 0 {
					adj.HasComments = true
				}
				if adj.AnnotationStatus != "" || adj.HasComments {
					out[idx] = adj
				}
			}
		}
	}
	rows, err := d.Pool.Query(ctx, `SELECT DISTINCT ON (finding_index) finding_index, new_severity
		FROM severity_overrides WHERE review_id = $1 ORDER BY finding_index, created_at DESC`, reviewID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var idx int
		var sev string
		if err := rows.Scan(&idx, &sev); err != nil {
			return nil, err
		}
		if out[idx] == nil {
			out[idx] = &FindingAdjudication{}
		}
		out[idx].OverriddenSeverity = sev
	}
	return out, rows.Err()
}

// jsParseInt mimics parseInt(s, 10): optional whitespace and sign, then leading digits.
func jsParseInt(s string) (int, bool) {
	s = strings.TrimLeftFunc(s, unicode.IsSpace)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	n, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0, false
	}
	if neg {
		n = -n
	}
	return n, true
}

// --- Revision summaries ---

// RevisionFinding is a fixed or new finding in a revision summary.
type RevisionFinding struct {
	Title    string `json:"title"`
	Category string `json:"category"`
	Severity string `json:"severity"`
}

// RevisionPersistent is a matched finding pair.
type RevisionPersistent struct {
	OldTitle   string  `json:"oldTitle"`
	NewTitle   string  `json:"newTitle"`
	Category   string  `json:"category"`
	Similarity float64 `json:"similarity"`
}

// RevisionSummaryData is stored as JSONB.
type RevisionSummaryData struct {
	FixedFindings      []RevisionFinding    `json:"fixedFindings"`
	NewFindings        []RevisionFinding    `json:"newFindings"`
	PersistentFindings []RevisionPersistent `json:"persistentFindings"`
	ImprovementPct     float64              `json:"improvementPct"`
}

// RevisionSummaryRow mirrors the former RevisionSummaryRow.
type RevisionSummaryRow struct {
	ID              string          `json:"id"`
	OldReviewID     string          `json:"oldReviewId"`
	NewReviewID     string          `json:"newReviewId"`
	FixedCount      int             `json:"fixedCount"`
	NewCount        int             `json:"newCount"`
	PersistentCount int             `json:"persistentCount"`
	Summary         json.RawMessage `json:"summary"`
	CreatedAt       ISOTime         `json:"createdAt"`
}

const revisionCols = `id, old_review_id, new_review_id, fixed_count, new_count, persistent_count, summary, created_at`

func scanRevision(r pgx.Row) (RevisionSummaryRow, error) {
	var s RevisionSummaryRow
	var fixed, nw, pers *int
	var summary []byte
	var created time.Time
	err := r.Scan(&s.ID, &s.OldReviewID, &s.NewReviewID, &fixed, &nw, &pers, &summary, &created)
	if fixed != nil {
		s.FixedCount = *fixed
	}
	if nw != nil {
		s.NewCount = *nw
	}
	if pers != nil {
		s.PersistentCount = *pers
	}
	s.Summary = json.RawMessage(summary)
	if len(summary) == 0 || string(summary) == "null" {
		s.Summary = json.RawMessage(`{"fixedFindings":[],"newFindings":[],"persistentFindings":[],"improvementPct":0}`)
	}
	s.CreatedAt = ISOTime(created)
	return s, err
}

type feedbackFinding struct {
	Title    string `json:"title"`
	Category string `json:"category"`
	Severity string `json:"severity"`
}

type feedbackForSummary struct {
	Findings          []feedbackFinding `json:"findings"`
	VersionComparison *struct {
		PreviousReviewID string            `json:"previousReviewId"`
		ResolvedFindings []feedbackFinding `json:"resolvedFindings"`
		NewFindings      []feedbackFinding `json:"newFindings"`
		Persistent       []struct {
			PreviousTitle string `json:"previousTitle"`
			CurrentTitle  string `json:"currentTitle"`
			Category      string `json:"category"`
		} `json:"persistentFindings"`
	} `json:"versionComparison"`
}

// jsRound mimics Math.round for finite numbers.
func jsRound(x float64) float64 { return math.Floor(x + 0.5) }

func pct(fixed, persistent int) float64 {
	if fixed+persistent == 0 {
		return 0
	}
	return jsRound(float64(fixed) / float64(fixed+persistent) * 100)
}

// JaccardSimilarity is the word-overlap similarity used by the former server.
func JaccardSimilarity(a, b string) float64 {
	wa, wb := wordSet(a), wordSet(b)
	if len(wa) == 0 && len(wb) == 0 {
		return 1
	}
	if len(wa) == 0 || len(wb) == 0 {
		return 0
	}
	inter := 0
	for w := range wa {
		if wb[w] {
			inter++
		}
	}
	union := len(wa) + len(wb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// wordSet lowercases, removes everything except ASCII word characters and whitespace
// (JS /[^\w\s]/g), then splits on whitespace.
func wordSet(s string) map[string]bool {
	var sb strings.Builder
	for _, r := range strings.ToLower(s) {
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || isJSSpace(r) {
			sb.WriteRune(r)
		}
	}
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(sb.String(), isJSSpace) {
		out[w] = true
	}
	return out
}

func isJSSpace(r rune) bool { return unicode.IsSpace(r) || r == 0xFEFF }

const similarityThreshold = 0.5

// GenerateRevisionSummary computes and stores the change summary between two completed reviews.
func (d *DB) GenerateRevisionSummary(ctx context.Context, oldID, newID string) (*RevisionSummaryRow, error) {
	oldR, err := d.GetReviewByID(ctx, oldID)
	if err != nil {
		return nil, err
	}
	newR, err := d.GetReviewByID(ctx, newID)
	if err != nil {
		return nil, err
	}
	if oldR == nil || newR == nil || oldR.Status != "done" || newR.Status != "done" {
		return nil, nil
	}
	var oldFb, newFb feedbackForSummary
	if json.Unmarshal(oldR.Feedback, &oldFb) != nil || json.Unmarshal(newR.Feedback, &newFb) != nil {
		return nil, nil
	}
	if oldFb.Findings == nil || newFb.Findings == nil {
		return nil, nil
	}
	data := RevisionSummaryData{FixedFindings: []RevisionFinding{}, NewFindings: []RevisionFinding{}, PersistentFindings: []RevisionPersistent{}}
	if vc := newFb.VersionComparison; vc != nil && vc.PreviousReviewID == oldID {
		for _, f := range vc.ResolvedFindings {
			data.FixedFindings = append(data.FixedFindings, RevisionFinding(f))
		}
		for _, f := range vc.NewFindings {
			data.NewFindings = append(data.NewFindings, RevisionFinding(f))
		}
		for _, f := range vc.Persistent {
			data.PersistentFindings = append(data.PersistentFindings, RevisionPersistent{OldTitle: f.PreviousTitle, NewTitle: f.CurrentTitle, Category: f.Category, Similarity: 1})
		}
	} else {
		oldF, newF := oldFb.Findings, newFb.Findings
		matchedOld, matchedNew := map[int]bool{}, map[int]bool{}
		for ni := range newF {
			best, bestIdx := 0.0, -1
			for oi := range oldF {
				if matchedOld[oi] || strings.ToLower(oldF[oi].Category) != strings.ToLower(newF[ni].Category) {
					continue
				}
				if s := JaccardSimilarity(oldF[oi].Title, newF[ni].Title); s > best {
					best, bestIdx = s, oi
				}
			}
			if best >= similarityThreshold && bestIdx >= 0 {
				matchedOld[bestIdx], matchedNew[ni] = true, true
				data.PersistentFindings = append(data.PersistentFindings, RevisionPersistent{
					OldTitle: oldF[bestIdx].Title, NewTitle: newF[ni].Title, Category: newF[ni].Category,
					Similarity: jsRound(best*100) / 100,
				})
			}
		}
		for i, f := range oldF {
			if !matchedOld[i] {
				data.FixedFindings = append(data.FixedFindings, RevisionFinding(f))
			}
		}
		for i, f := range newF {
			if !matchedNew[i] {
				data.NewFindings = append(data.NewFindings, RevisionFinding(f))
			}
		}
	}
	data.ImprovementPct = pct(len(data.FixedFindings), len(data.PersistentFindings))
	b, _ := json.Marshal(data)
	row, err := scanRevision(d.Pool.QueryRow(ctx, `INSERT INTO revision_summaries (old_review_id, new_review_id, fixed_count, new_count, persistent_count, summary)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (old_review_id, new_review_id) DO UPDATE SET
		  fixed_count = $3, new_count = $4, persistent_count = $5, summary = $6, created_at = NOW()
		RETURNING `+revisionCols, oldID, newID, len(data.FixedFindings), len(data.NewFindings), len(data.PersistentFindings), string(b)))
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// GetRevisionSummary returns the stored summary for a pair, or nil.
func (d *DB) GetRevisionSummary(ctx context.Context, oldID, newID string) (*RevisionSummaryRow, error) {
	row, err := scanRevision(d.Pool.QueryRow(ctx, "SELECT "+revisionCols+" FROM revision_summaries WHERE old_review_id = $1 AND new_review_id = $2", oldID, newID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ListRevisionSummariesForReview lists summaries where the review is the newer side.
func (d *DB) ListRevisionSummariesForReview(ctx context.Context, reviewID string) ([]RevisionSummaryRow, error) {
	rows, err := d.Pool.Query(ctx, "SELECT "+revisionCols+" FROM revision_summaries WHERE new_review_id = $1 ORDER BY created_at DESC", reviewID)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (RevisionSummaryRow, error) { return scanRevision(r) })
}
