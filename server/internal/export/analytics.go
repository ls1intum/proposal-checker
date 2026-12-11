// Package export serializes the admin analytics export (port of src/lib/analytics-export.ts).
package export

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/ls1intum/proposal-checker/server/internal/db"
)

var formulaStart = regexp.MustCompile(`^[=+\-@\t\r\n]`)
var needsQuote = regexp.MustCompile(`[",\r\n]`)

// CSVCell quotes one cell (RFC 4180) and neutralizes formula triggers in strings.
func CSVCell(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case *string:
		if x == nil {
			return ""
		}
		return CSVCell(*x)
	case *int64:
		if x == nil {
			return ""
		}
		return strconv.FormatInt(*x, 10)
	case *db.ISOTime:
		if x == nil {
			return ""
		}
		return CSVCell(x.String())
	case string:
		s := x
		if formulaStart.MatchString(s) {
			s = "'" + s
		}
		if needsQuote.MatchString(s) {
			return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
		}
		return s
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case bool:
		return strconv.FormatBool(x)
	}
	return fmt.Sprint(v)
}

type column struct {
	header string
	get    func(r *db.ExportRow) any
}

var columns = []column{
	{"review_id", func(r *db.ExportRow) any { return r.ReviewID }},
	{"user_email", func(r *db.ExportRow) any { return r.UserEmail }},
	{"file_name", func(r *db.ExportRow) any { return r.FileName }},
	{"status", func(r *db.ExportRow) any { return r.Status }},
	{"provider", func(r *db.ExportRow) any { return r.Provider }},
	{"review_mode", func(r *db.ExportRow) any { return r.ReviewMode }},
	{"finding_count", func(r *db.ExportRow) any { return r.FindingCount }},
	{"created_at", func(r *db.ExportRow) any { return r.CreatedAt.String() }},
	{"user_id", func(r *db.ExportRow) any { return r.UserID }},
	{"user_name", func(r *db.ExportRow) any { return r.UserName }},
	{"user_role", func(r *db.ExportRow) any { return r.UserRole }},
	{"model", func(r *db.ExportRow) any { return r.Model }},
	{"workflow_status", func(r *db.ExportRow) any { return r.WorkflowStatus }},
	{"completed_at", func(r *db.ExportRow) any { return r.CompletedAt }},
	{"duration_seconds", func(r *db.ExportRow) any { return r.DurationSeconds }},
	{"retry_count", func(r *db.ExportRow) any { return r.RetryCount }},
	{"is_shared", func(r *db.ExportRow) any { return r.IsShared }},
	{"selected_groups", func(r *db.ExportRow) any { return strings.Join(r.SelectedGroups, ";") }},
	{"tags", func(r *db.ExportRow) any { return strings.Join(r.Tags, ";") }},
	{"version_group_id", func(r *db.ExportRow) any { return r.VersionGroupID }},
	{"version_number", func(r *db.ExportRow) any { return r.VersionNumber }},
	{"overall_assessment", func(r *db.ExportRow) any { return r.OverallAssessment }},
	{"critical_count", func(r *db.ExportRow) any { return r.CriticalCount }},
	{"major_count", func(r *db.ExportRow) any { return r.MajorCount }},
	{"minor_count", func(r *db.ExportRow) any { return r.MinorCount }},
	{"suggestion_count", func(r *db.ExportRow) any { return r.SuggestionCount }},
	{"manual_finding_count", func(r *db.ExportRow) any { return r.ManualFindingCount }},
	{"failed_groups", func(r *db.ExportRow) any { return strings.Join(r.FailedGroups, ";") }},
	{"checks_run", func(r *db.ExportRow) any { return r.ChecksRun }},
	{"checks_failed", func(r *db.ExportRow) any { return r.ChecksFailed }},
	{"prompt_tokens", func(r *db.ExportRow) any { return r.PromptTokens }},
	{"completion_tokens", func(r *db.ExportRow) any { return r.CompletionTokens }},
	{"reasoning_tokens", func(r *db.ExportRow) any { return r.ReasoningTokens }},
	{"slowest_check_ms", func(r *db.ExportRow) any { return r.SlowestCheckMs }},
	{"dismissed_count", func(r *db.ExportRow) any { return r.DismissedCount }},
	{"fixed_count", func(r *db.ExportRow) any { return r.FixedCount }},
	{"comment_count", func(r *db.ExportRow) any { return r.CommentCount }},
	{"severity_override_count", func(r *db.ExportRow) any { return r.SeverityOverrideCount }},
}

// ToCSV writes one row per review, starting with a UTF-8 BOM.
func ToCSV(rows []db.ExportRow) string {
	var b strings.Builder
	b.WriteString("\uFEFF")
	for i, c := range columns {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(c.header)
	}
	b.WriteString("\r\n")
	for i := range rows {
		for j, c := range columns {
			if j > 0 {
				b.WriteByte(',')
			}
			b.WriteString(CSVCell(c.get(&rows[i])))
		}
		b.WriteString("\r\n")
	}
	return b.String()
}

// Totals mirrors AnalyticsExportTotals.
type Totals struct {
	ReviewCount  int              `json:"reviewCount"`
	UniqueUsers  int              `json:"uniqueUsers"`
	ByStatus     map[string]int64 `json:"byStatus"`
	ByAssessment map[string]int64 `json:"byAssessment"`
	ByProvider   map[string]int64 `json:"byProvider"`
	ByModel      map[string]int64 `json:"byModel"`
	ByReviewMode map[string]int64 `json:"byReviewMode"`
	ByUserRole   map[string]int64 `json:"byUserRole"`
	Findings     struct {
		Total      int64            `json:"total"`
		Critical   int64            `json:"critical"`
		Major      int64            `json:"major"`
		Minor      int64            `json:"minor"`
		Suggestion int64            `json:"suggestion"`
		Manual     int64            `json:"manual"`
		Dismissed  int64            `json:"dismissed"`
		Fixed      int64            `json:"fixed"`
		ByCategory map[string]int64 `json:"byCategory"`
	} `json:"findings"`
	Checks struct {
		Run    int64 `json:"run"`
		Failed int64 `json:"failed"`
	} `json:"checks"`
	Tokens struct {
		Prompt     int64 `json:"prompt"`
		Completion int64 `json:"completion"`
		Reasoning  int64 `json:"reasoning"`
	} `json:"tokens"`
	AvgDurationSeconds *int64 `json:"avgDurationSeconds"`
}

func orUnknown(s *string) string {
	if s == nil {
		return "unknown"
	}
	return *s
}

// ComputeTotals aggregates the export rows.
func ComputeTotals(rows []db.ExportRow) Totals {
	t := Totals{ReviewCount: len(rows), ByStatus: map[string]int64{}, ByAssessment: map[string]int64{}, ByProvider: map[string]int64{},
		ByModel: map[string]int64{}, ByReviewMode: map[string]int64{}, ByUserRole: map[string]int64{}}
	t.Findings.ByCategory = map[string]int64{}
	users := map[string]bool{}
	var durSum, durN int64
	for i := range rows {
		r := &rows[i]
		users[r.UserID] = true
		t.ByStatus[r.Status]++
		if r.Status == "done" {
			t.ByAssessment[orUnknown(r.OverallAssessment)]++
			if r.DurationSeconds != nil {
				durSum += *r.DurationSeconds
				durN++
			}
		}
		t.ByProvider[r.Provider]++
		t.ByModel[orUnknown(r.Model)]++
		t.ByReviewMode[r.ReviewMode]++
		t.ByUserRole[orUnknown(r.UserRole)]++
		t.Findings.Total += r.FindingCount
		t.Findings.Critical += r.CriticalCount
		t.Findings.Major += r.MajorCount
		t.Findings.Minor += r.MinorCount
		t.Findings.Suggestion += r.SuggestionCount
		t.Findings.Manual += r.ManualFindingCount
		t.Findings.Dismissed += r.DismissedCount
		t.Findings.Fixed += r.FixedCount
		for k, n := range r.CategoryCounts {
			t.Findings.ByCategory[k] += n
		}
		t.Checks.Run += r.ChecksRun
		t.Checks.Failed += r.ChecksFailed
		t.Tokens.Prompt += r.PromptTokens
		t.Tokens.Completion += r.CompletionTokens
		t.Tokens.Reasoning += r.ReasoningTokens
	}
	t.UniqueUsers = len(users)
	if durN > 0 {
		avg := int64(math.Floor(float64(durSum)/float64(durN) + 0.5))
		t.AvgDurationSeconds = &avg
	}
	return t
}
