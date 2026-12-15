package db

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// Port of getStudentScoreTrends, getScoreTrendsSummary and getFindingImpactMatrix
// (admin dashboard panels "Student Score Trends" and "Finding Impact Matrix").

// ScoreTrendPoint is one completed review of a student.
type ScoreTrendPoint struct {
	ReviewID          string  `json:"reviewId"`
	FileName          *string `json:"fileName"`
	Date              ISOTime `json:"date"`
	QualityScore      float64 `json:"qualityScore"`
	FindingCount      int     `json:"findingCount"`
	OverallAssessment *string `json:"overallAssessment"`
}

// ScoreTrendStudent is the trend of one uploader.
type ScoreTrendStudent struct {
	UserID          string            `json:"userId"`
	UserName        string            `json:"userName"`
	UserEmail       string            `json:"userEmail"`
	ReviewCount     int               `json:"reviewCount"`
	AvgScore        float64           `json:"avgScore"`
	LatestScore     float64           `json:"latestScore"`
	Trend           string            `json:"trend"`
	ImprovementRate float64           `json:"improvementRate"`
	LastReviewDate  ISOTime           `json:"lastReviewDate"`
	Points          []ScoreTrendPoint `json:"points"`
}

// TrendRef names a student in the summary.
type TrendRef struct {
	UserID          string  `json:"userId"`
	UserName        string  `json:"userName"`
	ImprovementRate float64 `json:"improvementRate"`
}

// ScoreTrendsSummary aggregates all students.
type ScoreTrendsSummary struct {
	TotalStudents      int       `json:"totalStudents"`
	AvgImprovementRate float64   `json:"avgImprovementRate"`
	BestImprover       *TrendRef `json:"bestImprover"`
	WorstTrending      *TrendRef `json:"worstTrending"`
	ImprovingCount     int       `json:"improvingCount"`
	DecliningCount     int       `json:"decliningCount"`
	StableCount        int       `json:"stableCount"`
}

// GetStudentScoreTrends returns per-uploader score trends ("" = all users).
func (d *DB) GetStudentScoreTrends(ctx context.Context, userID string) ([]ScoreTrendStudent, error) {
	weights := map[string]float64{}
	wr, err := d.Pool.Query(ctx, `SELECT severity, weight FROM severity_config`)
	if err != nil {
		return nil, err
	}
	for wr.Next() {
		var sev string
		var w int
		if err := wr.Scan(&sev, &w); err != nil {
			wr.Close()
			return nil, err
		}
		weights[sev] = float64(w)
	}
	wr.Close()
	if err := wr.Err(); err != nil {
		return nil, err
	}

	q := `SELECT r.user_id, r.user_name, r.user_email, r.id::text, r.file_name, r.created_at,
		r.feedback->>'overallAssessment', r.feedback->'findings'
		FROM reviews r
		WHERE r.status = 'done' AND r.deleted_at IS NULL AND r.feedback IS NOT NULL
		AND jsonb_typeof(r.feedback->'findings') = 'array'`
	args := []any{}
	if userID != "" {
		q += ` AND r.user_id = $1`
		args = append(args, userID)
	}
	q += ` ORDER BY r.user_id, r.created_at ASC`
	rows, err := d.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type entry struct {
		name, email string
		points      []ScoreTrendPoint
		last        time.Time
	}
	var order []string
	byUser := map[string]*entry{}
	for rows.Next() {
		var uid, name, email, id string
		var fileName, assessment *string
		var created time.Time
		var findingsRaw []byte
		if err := rows.Scan(&uid, &name, &email, &id, &fileName, &created, &assessment, &findingsRaw); err != nil {
			return nil, err
		}
		var findings []struct {
			Severity *string `json:"severity"`
		}
		_ = json.Unmarshal(findingsRaw, &findings)
		deduction := 0.0
		for _, f := range findings {
			sev := "suggestion"
			if f.Severity != nil {
				sev = *f.Severity
			}
			deduction += weights[sev]
		}
		score := 100 - deduction
		if score < 0 {
			score = 0
		}
		e := byUser[uid]
		if e == nil {
			e = &entry{name: name, email: email, last: created}
			byUser[uid] = e
			order = append(order, uid)
		}
		e.points = append(e.points, ScoreTrendPoint{ReviewID: id, FileName: fileName, Date: ISOTime(created),
			QualityScore: score, FindingCount: len(findings), OverallAssessment: assessment})
		if created.After(e.last) {
			e.last = created
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	students := make([]ScoreTrendStudent, 0, len(order))
	for _, uid := range order {
		e := byUser[uid]
		n := len(e.points)
		sum := 0.0
		for _, p := range e.points {
			sum += p.QualityScore
		}
		avg := 0.0
		if n > 0 {
			avg = jsRound(sum/float64(n)*10) / 10
		}
		trend, rate := "stable", 0.0
		if n >= 2 {
			xMean := float64(n-1) / 2
			yMean := sum / float64(n)
			num, den := 0.0, 0.0
			for i, p := range e.points {
				num += (float64(i) - xMean) * (p.QualityScore - yMean)
				den += (float64(i) - xMean) * (float64(i) - xMean)
			}
			if den != 0 {
				rate = jsRound(num/den*100) / 100
			}
			if rate >= 2 {
				trend = "improving"
			} else if rate <= -2 {
				trend = "declining"
			}
		}
		latest := 0.0
		if n > 0 {
			latest = e.points[n-1].QualityScore
		}
		students = append(students, ScoreTrendStudent{UserID: uid, UserName: e.name, UserEmail: e.email, ReviewCount: n,
			AvgScore: avg, LatestScore: latest, Trend: trend, ImprovementRate: rate, LastReviewDate: ISOTime(e.last), Points: e.points})
	}
	sort.SliceStable(students, func(i, j int) bool {
		return time.Time(students[i].LastReviewDate).After(time.Time(students[j].LastReviewDate))
	})
	return students, nil
}

// ScoreTrendsSummaryOf aggregates the result of GetStudentScoreTrends("").
func ScoreTrendsSummaryOf(students []ScoreTrendStudent) ScoreTrendsSummary {
	out := ScoreTrendsSummary{TotalStudents: len(students)}
	if len(students) == 0 {
		return out
	}
	sum := 0.0
	var best, worst *ScoreTrendStudent
	for i := range students {
		s := &students[i]
		sum += s.ImprovementRate
		switch s.Trend {
		case "improving":
			out.ImprovingCount++
		case "declining":
			out.DecliningCount++
		default:
			out.StableCount++
		}
		if s.ReviewCount < 2 {
			continue
		}
		// Same tie rules as Array.reduce with ">" and "<": the first one wins.
		if best == nil || s.ImprovementRate > best.ImprovementRate {
			best = s
		}
		if worst == nil || s.ImprovementRate < worst.ImprovementRate {
			worst = s
		}
	}
	out.AvgImprovementRate = jsRound(sum/float64(len(students))*100) / 100
	if best != nil {
		out.BestImprover = &TrendRef{best.UserID, best.UserName, best.ImprovementRate}
	}
	if worst != nil {
		out.WorstTrending = &TrendRef{worst.UserID, worst.UserName, worst.ImprovementRate}
	}
	return out
}

// ImpactMatrixCell counts findings of one category and severity.
type ImpactMatrixCell struct {
	Category string `json:"category"`
	Severity string `json:"severity"`
	Count    int    `json:"count"`
}

// ImpactMatrixData is the category x severity matrix over completed reviews.
type ImpactMatrixData struct {
	Cells        []ImpactMatrixCell `json:"cells"`
	TotalReviews int                `json:"totalReviews"`
}

// GetFindingImpactMatrix counts findings per category and severity.
func (d *DB) GetFindingImpactMatrix(ctx context.Context) (*ImpactMatrixData, error) {
	var raw []byte
	err := d.Pool.QueryRow(ctx, `
		WITH completed AS (
			SELECT id, feedback->'findings' AS findings FROM reviews
			WHERE status = 'done' AND deleted_at IS NULL AND feedback IS NOT NULL
			AND jsonb_typeof(feedback->'findings') = 'array'
		),
		exploded AS (
			SELECT COALESCE(f.value->>'category', 'other') AS category,
				COALESCE(f.value->>'severity', 'suggestion') AS severity
			FROM completed c, jsonb_array_elements(c.findings) AS f(value)
		),
		matrix AS (SELECT category, severity, COUNT(*)::int AS count FROM exploded GROUP BY category, severity),
		review_count AS (SELECT COUNT(*)::int AS cnt FROM completed)
		SELECT json_build_object(
			'cells', COALESCE((SELECT json_agg(json_build_object('category', category, 'severity', severity, 'count', count)) FROM matrix), '[]'::json),
			'totalReviews', (SELECT cnt FROM review_count))`).Scan(&raw)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out ImpactMatrixData
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if out.Cells == nil {
		out.Cells = []ImpactMatrixCell{}
	}
	return &out, nil
}
