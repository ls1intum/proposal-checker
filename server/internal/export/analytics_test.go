package export

import (
	"strings"
	"testing"

	"github.com/ls1intum/proposal-checker/server/internal/db"
)

// Ported from tests/analytics-export.test.mjs.
func TestCSVCell(t *testing.T) {
	cases := map[any]string{
		"plain": "plain", `a "b", c`: `"a ""b"", c"`, "line\nbreak": "\"line\nbreak\"",
		`=HYPERLINK("x")`: `"'=HYPERLINK(""x"")"`, "+1": "'+1", "@sum": "'@sum", "\n=1+1": "\"'\n=1+1\"",
		int64(-5): "-5", false: "false",
	}
	for in, want := range cases {
		if got := CSVCell(in); got != want {
			t.Errorf("CSVCell(%#v) = %q, want %q", in, got, want)
		}
	}
	if CSVCell(nil) != "" || CSVCell((*string)(nil)) != "" {
		t.Error("nil cells must be empty")
	}
}

func row(id, user, status string, assess *string, dur *int64, cats map[string]int64, failed int64) db.ExportRow {
	return db.ExportRow{ReviewID: id, UserID: user, UserEmail: user + "@x", Status: status, Provider: "cloud", ReviewMode: "proposal",
		OverallAssessment: assess, DurationSeconds: dur, CategoryCounts: cats, ChecksFailed: failed,
		FindingCount: sumCats(cats), SelectedGroups: []string{"structure", "writing"}, Tags: []string{}, FailedGroups: []string{}}
}

func sumCats(m map[string]int64) int64 {
	var s int64
	for _, v := range m {
		s += v
	}
	return s
}

func p[T any](v T) *T { return &v }

func TestTotalsAndCSV(t *testing.T) {
	rows := []db.ExportRow{
		row("r1", "u1", "done", p("acceptable"), p(int64(100)), map[string]int64{"structure": 2, "writing": 1}, 0),
		row("r2", "u1", "done", p("acceptable"), p(int64(300)), map[string]int64{"writing": 3}, 0),
		row("r3", "u2", "error", nil, nil, map[string]int64{}, 2),
	}
	tot := ComputeTotals(rows)
	if tot.ReviewCount != 3 || tot.UniqueUsers != 2 || tot.ByStatus["done"] != 2 || tot.ByStatus["error"] != 1 ||
		len(tot.ByAssessment) != 1 || tot.ByAssessment["acceptable"] != 2 || tot.Findings.Total != 6 ||
		tot.Findings.ByCategory["structure"] != 2 || tot.Findings.ByCategory["writing"] != 4 || tot.Checks.Failed != 2 ||
		tot.AvgDurationSeconds == nil || *tot.AvgDurationSeconds != 200 {
		t.Fatalf("unexpected totals: %+v", tot)
	}
	csv := ToCSV(rows)
	if !strings.HasPrefix(csv, "\uFEFFreview_id,user_email,file_name,status,provider,review_mode,finding_count,created_at,") {
		t.Fatal("header order changed")
	}
	if !strings.Contains(csv, "structure;writing") {
		t.Fatal("selected groups not joined")
	}
	if e := ComputeTotals(nil); e.ReviewCount != 0 || e.AvgDurationSeconds != nil {
		t.Fatal("empty export")
	}
}
