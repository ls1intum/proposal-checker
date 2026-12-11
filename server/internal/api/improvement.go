package api

import (
	"encoding/json"
	"math"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/db"
)

// Port of src/lib/review-improvement.ts.

type sevCounts struct {
	Critical   int `json:"critical"`
	Major      int `json:"major"`
	Minor      int `json:"minor"`
	Suggestion int `json:"suggestion"`
}

type issue struct {
	Title    string `json:"title"`
	Severity string `json:"severity"`
	Category string `json:"category"`
}

type improvementSummary struct {
	Available        bool      `json:"available"`
	PreviousCounts   sevCounts `json:"previousCounts"`
	CurrentCounts    sevCounts `json:"currentCounts"`
	PreviousTotal    int       `json:"previousTotal"`
	CurrentTotal     int       `json:"currentTotal"`
	Fixed            []issue   `json:"fixed"`
	NewIssues        []issue   `json:"newIssues"`
	Persistent       []issue   `json:"persistent"`
	ImprovementScore float64   `json:"improvementScore"`
	PreviousDate     string    `json:"previousDate"`
	PreviousReviewID string    `json:"previousReviewId"`
}

type fbFinding struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Severity    string `json:"severity"`
	Category    string `json:"category"`
}

type fbForImprovement struct {
	Findings          []fbFinding `json:"findings"`
	VersionComparison *struct {
		PreviousReviewID string  `json:"previousReviewId"`
		ResolvedFindings []issue `json:"resolvedFindings"`
		NewFindings      []issue `json:"newFindings"`
		Persistent       []struct {
			CurrentTitle string `json:"currentTitle"`
			Severity     string `json:"severity"`
			Category     string `json:"category"`
		} `json:"persistentFindings"`
	} `json:"versionComparison"`
}

func parseFB(raw json.RawMessage) *fbForImprovement {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var f fbForImprovement
	if json.Unmarshal(raw, &f) != nil {
		return nil
	}
	return &f
}

var severityWeights = map[string]int{"critical": 4, "major": 3, "minor": 2, "suggestion": 1}

func countSev(fs []fbFinding) sevCounts {
	var c sevCounts
	for _, f := range fs {
		switch f.Severity {
		case "critical":
			c.Critical++
		case "major":
			c.Major++
		case "minor":
			c.Minor++
		case "suggestion":
			c.Suggestion++
		}
	}
	return c
}

func isJSWS(r rune) bool { return unicode.IsSpace(r) || r == 0xFEFF }

// splitWS mirrors s.split(/\s+/) (keeps a leading/trailing empty token).
func splitWS(s string) []string {
	var out []string
	var cur strings.Builder
	inWS := false
	for _, r := range s {
		if isJSWS(r) {
			if !inWS {
				out = append(out, cur.String())
				cur.Reset()
				inWS = true
			}
			continue
		}
		inWS = false
		cur.WriteRune(r)
	}
	return append(out, cur.String())
}

func tokenSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, t := range splitWS(strings.ToLower(s)) {
		m[t] = true
	}
	return m
}

func findingSimilarity(a, b fbFinding) float64 {
	if strings.TrimSpace(strings.ToLower(a.Title)) == strings.TrimSpace(strings.ToLower(b.Title)) {
		return 1
	}
	ta, tb := tokenSet(a.Title+" "+a.Description), tokenSet(b.Title+" "+b.Description)
	overlap := 0
	for t := range ta {
		if tb[t] {
			overlap++
		}
	}
	den := len(ta)
	if len(tb) < den {
		den = len(tb)
	}
	if den == 0 {
		return 0
	}
	bonus := 0.0
	if a.Category == b.Category {
		bonus = 0.1
	}
	return math.Min(float64(overlap)/float64(den)+bonus, 1)
}

func score(prev, curr []fbFinding) float64 {
	pw, cw := 0, 0
	for _, f := range prev {
		pw += severityWeights[f.Severity]
	}
	for _, f := range curr {
		cw += severityWeights[f.Severity]
	}
	if pw == 0 {
		if cw == 0 {
			return 100
		}
		return 0
	}
	red := float64(pw-cw) / float64(pw)
	return math.Floor(math.Max(0, math.Min(100, red*100)) + 0.5)
}

func compareReviews(prev, curr []fbFinding, prevDate, prevID string) improvementSummary {
	s := improvementSummary{Available: true, PreviousCounts: countSev(prev), CurrentCounts: countSev(curr),
		PreviousTotal: len(prev), CurrentTotal: len(curr), Fixed: []issue{}, NewIssues: []issue{}, Persistent: []issue{},
		PreviousDate: prevDate, PreviousReviewID: prevID}
	mp, mc := map[int]bool{}, map[int]bool{}
	for pi := range prev {
		best, bestCi := 0.0, -1
		for ci := range curr {
			if mc[ci] {
				continue
			}
			if sc := findingSimilarity(prev[pi], curr[ci]); sc > best {
				best, bestCi = sc, ci
			}
		}
		if best >= 0.55 && bestCi >= 0 {
			mp[pi], mc[bestCi] = true, true
			s.Persistent = append(s.Persistent, issue{curr[bestCi].Title, curr[bestCi].Severity, curr[bestCi].Category})
		}
	}
	for pi, f := range prev {
		if !mp[pi] {
			s.Fixed = append(s.Fixed, issue{f.Title, f.Severity, f.Category})
		}
	}
	for ci, f := range curr {
		if !mc[ci] {
			s.NewIssues = append(s.NewIssues, issue{f.Title, f.Severity, f.Category})
		}
	}
	s.ImprovementScore = score(prev, curr)
	return s
}

func (s *Server) getImprovement(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return
	}
	// Same rule as GET /api/review/:id (the former route let every PhD user in).
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	unavailable := func() { writeJSON(c, 200, gin.H{"available": false}) }
	cur := parseFB(r.Feedback)
	if r.Status != "done" || cur == nil || cur.Findings == nil {
		unavailable()
		return
	}
	ctx := c.Request.Context()
	if vc := cur.VersionComparison; vc != nil {
		chain, err := s.DB.GetPreviousVersionReviewID(ctx, r.ID)
		if err != nil {
			internal(c, "Failed to load versions", err)
			return
		}
		if chain != nil && *chain == vc.PreviousReviewID {
			pr, err := s.DB.GetReviewByID(ctx, vc.PreviousReviewID)
			if err != nil {
				internal(c, "Failed to load review", err)
				return
			}
			if pr != nil && pr.UserID == r.UserID {
				if pf := parseFB(pr.Feedback); pf != nil && pf.Findings != nil {
					sum := improvementSummary{Available: true, PreviousCounts: countSev(pf.Findings), CurrentCounts: countSev(cur.Findings),
						PreviousTotal: len(pf.Findings), CurrentTotal: len(cur.Findings), Fixed: []issue{}, NewIssues: []issue{}, Persistent: []issue{},
						ImprovementScore: score(pf.Findings, cur.Findings), PreviousDate: pr.CreatedAt.String(), PreviousReviewID: vc.PreviousReviewID}
					sum.Fixed = append(sum.Fixed, vc.ResolvedFindings...)
					sum.NewIssues = append(sum.NewIssues, vc.NewFindings...)
					for _, p := range vc.Persistent {
						sum.Persistent = append(sum.Persistent, issue{p.CurrentTitle, p.Severity, p.Category})
					}
					writeJSON(c, 200, sum)
					return
				}
			}
		}
	}
	prevID, err := s.DB.GetPreviousVersionReviewID(ctx, r.ID)
	if err != nil {
		internal(c, "Failed to load versions", err)
		return
	}
	if prevID != nil {
		pr, err := s.DB.GetReviewByID(ctx, *prevID)
		if err != nil {
			internal(c, "Failed to load review", err)
			return
		}
		if pr != nil {
			if pf := parseFB(pr.Feedback); pf != nil && pf.Findings != nil {
				writeJSON(c, 200, compareReviews(pf.Findings, cur.Findings, pr.CreatedAt.String(), pr.ID))
				return
			}
		}
	}
	if r.FileName == nil || *r.FileName == "" {
		unavailable()
		return
	}
	prevs, err := s.DB.GetPreviousReviewsForFile(ctx, r.UserID, *r.FileName, r.ID)
	if err != nil {
		internal(c, "Failed to load previous reviews", err)
		return
	}
	if len(prevs) == 0 {
		unavailable()
		return
	}
	pf := parseFB(prevs[0].Feedback)
	if pf == nil || pf.Findings == nil {
		unavailable()
		return
	}
	writeJSON(c, 200, compareReviews(pf.Findings, cur.Findings, prevs[0].CreatedAt.String(), prevs[0].ID))
}

// --- revision summary ---

type revisionResponse struct {
	Available bool `json:"available"`
	*db.RevisionSummaryRow
}

func (s *Server) revisionPrelude(c *gin.Context) (*db.ReviewRow, bool) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return nil, false
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return nil, false
	}
	// Same rule as GET /api/review/:id (the former route let every PhD user in).
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return nil, false
	}
	c.Set("sess", sess)
	return r, true
}

func (s *Server) getRevisionSummary(c *gin.Context) {
	r, ok := s.revisionPrelude(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if old := c.Query("oldReviewId"); old != "" {
		if !isUUID(old) {
			jsonErr(c, 400, "Invalid oldReviewId")
			return
		}
		sum, err := s.DB.GetRevisionSummary(ctx, old, r.ID)
		if err != nil {
			internal(c, "Failed to load summary", err)
			return
		}
		if sum == nil {
			writeJSON(c, 200, gin.H{"available": false})
			return
		}
		writeJSON(c, 200, revisionResponse{true, sum})
		return
	}
	list, err := s.DB.ListRevisionSummariesForReview(ctx, r.ID)
	if err != nil {
		internal(c, "Failed to load summaries", err)
		return
	}
	if len(list) > 0 {
		writeJSON(c, 200, revisionResponse{true, &list[0]})
		return
	}
	g, err := s.DB.GetVersionGroup(ctx, r.ID)
	if err != nil {
		internal(c, "Failed to load versions", err)
		return
	}
	if g != nil && len(g.Versions) >= 2 {
		var this *db.ReviewVersionRow
		for i := range g.Versions {
			if g.Versions[i].ReviewID == r.ID {
				this = &g.Versions[i]
			}
		}
		if this != nil && this.VersionNumber > 1 {
			for _, v := range g.Versions {
				if v.VersionNumber == this.VersionNumber-1 {
					gen, err := s.DB.GenerateRevisionSummary(ctx, v.ReviewID, r.ID)
					if err != nil {
						internal(c, "Failed to generate summary", err)
						return
					}
					if gen != nil {
						writeJSON(c, 200, revisionResponse{true, gen})
						return
					}
					break
				}
			}
		}
	}
	writeJSON(c, 200, gin.H{"available": false})
}

func (s *Server) postRevisionSummary(c *gin.Context) {
	r, ok := s.revisionPrelude(c)
	if !ok {
		return
	}
	sessAny, _ := c.Get("sess")
	sess := sessAny.(*sessionT)
	body, ok := bindJSON(c, "Invalid JSON body")
	if !ok {
		return
	}
	old := ""
	if v, ok := body["oldReviewId"].(string); ok {
		old = strings.TrimSpace(v)
	}
	if old == "" || !isUUID(old) {
		jsonErr(c, 400, "Valid oldReviewId is required")
		return
	}
	if old == r.ID {
		jsonErr(c, 400, "Cannot compare a review to itself")
		return
	}
	ctx := c.Request.Context()
	or, err := s.DB.GetReviewByID(ctx, old)
	if err != nil {
		internal(c, "Failed to load review", err)
		return
	}
	if or == nil || !canAccessReview(sess, or) {
		jsonErr(c, 404, "Old review not found")
		return
	}
	sum, err := s.DB.GenerateRevisionSummary(ctx, old, r.ID)
	if err != nil {
		internal(c, "Failed to generate summary", err)
		return
	}
	if sum == nil {
		jsonErr(c, 422, "Could not generate summary — both reviews must be completed with feedback")
		return
	}
	writeJSON(c, 200, sum)
}
