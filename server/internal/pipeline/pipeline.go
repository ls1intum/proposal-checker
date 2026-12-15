// Package pipeline runs one review end to end (port of src/lib/pipeline/review-pipeline.ts).
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"time"

	"github.com/ls1intum/proposal-checker/server/internal/llm"
	"github.com/ls1intum/proposal-checker/server/internal/pdf"
	"github.com/ls1intum/proposal-checker/server/internal/tokens"
)

// Timeout is the hard limit for one pipeline run.
var Timeout = 60 * time.Minute

const maxResolutionReportChars = 4000

// Callbacks receive pipeline progress.
type Callbacks struct {
	OnStep        func(step, status string)
	OnCheckStart  func(group string)
	OnCheckDone   func(group string, findings int, usage *llm.Usage)
	OnCheckFailed func(group, err string)
	OnCheckTokens func(group string, n int, phase llm.Phase)
	OnCheckThink  func(group, text string)
	OnMergeTokens func(n int, phase llm.Phase)
	OnMergeThink  func(text string)
	OnMergeUsage  func(u llm.Usage)
	OnInputTokens func(n int)
	OnResult      func(fb *llm.MergedFeedback)
	OnError       func(msg string)
	OnPerformance func(group string, d time.Duration, usage *llm.Usage, status string)
}

// Options configure one run.
type Options struct {
	Model          *llm.Model
	Mode           string
	SelectedGroups []string // nil = all mode groups
	MaxPages       int
	// Previous version (revision review)
	PrevFindings    []llm.Finding
	PrevAssessment  string
	PrevReviewID    string
	PrevAdjudicated map[int]*llm.Adjudication
}

// Run executes the pipeline. Cancelling ctx (user cancel) ends it without an error callback.
func Run(cancelCtx context.Context, data []byte, o Options, cb Callbacks) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(cancelCtx), Timeout)
	defer cancel()
	stop := context.AfterFunc(cancelCtx, cancel)
	defer stop()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("pipeline panicked", "panic", r)
			cb.OnError("An unknown error occurred")
		}
	}()

	err := run(ctx, data, o, cb)
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		if cancelCtx.Err() != nil {
			slog.Info("review cancelled by user")
			return
		}
		minutes := int(math.Round(Timeout.Minutes()))
		slog.Error("review timed out", "minutes", minutes)
		cb.OnError(fmt.Sprintf("Review timed out after %d minutes", minutes))
		return
	}
	slog.Error("pipeline failed", "error", llm.LogSafe(err))
	cb.OnError(err.Error())
}

func run(ctx context.Context, data []byte, o Options, cb Callbacks) error {
	cb.OnStep("extract", "active")
	slog.Info("extracting text from PDF", "mb", float64(len(data))/1024/1024)
	ex, err := pdf.Extract(ctx, data)
	if err != nil {
		return err
	}
	if ex.PageCount > o.MaxPages {
		hint := "Thesis proposals should be 4-6 pages. If this is a full thesis, select the 'Thesis' review mode instead."
		if o.Mode == "thesis" {
			hint = "Consider splitting very large documents or reducing appendix content."
		}
		cb.OnError(fmt.Sprintf("PDF has %d pages, but the maximum allowed for %s mode is %d. %s", ex.PageCount, o.Mode, o.MaxPages, hint))
		return nil
	}
	var pages []llm.Page
	if rp, err := pdf.Render(ctx, data); err != nil {
		slog.Warn("PDF page rendering failed (image-enabled checks will use text only)", "error", err.Error())
	} else {
		for _, p := range rp {
			pages = append(pages, llm.Page{Number: p.Number, PNG: p.PNG})
		}
	}
	cb.OnStep("extract", "done")

	cb.OnStep("check", "active")
	groups := llm.CheckGroups(o.Mode)
	if len(o.SelectedGroups) > 0 {
		sel := map[string]bool{}
		for _, g := range o.SelectedGroups {
			sel[g] = true
		}
		var f []string
		for _, g := range groups {
			if sel[g] {
				f = append(f, g)
			}
		}
		groups = f
	}
	prompts := llm.CheckGroupPrompts(o.Mode)
	userMsg := "Here is the proposal text to review:\n\n" + ex.FullText
	userTokens := tokens.Count(userMsg)
	cumulative := 0
	for _, g := range groups {
		cumulative += tokens.Count(prompts[g]) + userTokens
	}
	cb.OnInputTokens(cumulative)

	results, sent := llm.RunAllChecks(ctx, llm.RunAllInput{
		Model: o.Model, ProposalText: ex.FullText, Pages: pages, Groups: groups, Prompts: prompts,
		PrevFindings: o.PrevFindings, PrevAdjudicated: o.PrevAdjudicated,
		OnStart: cb.OnCheckStart, OnComplete: cb.OnCheckDone, OnFailed: cb.OnCheckFailed,
		OnTokens: cb.OnCheckTokens, OnThinking: cb.OnCheckThink, OnPerformance: cb.OnPerformance,
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	cb.OnStep("check", "done")

	var failed []llm.FailedGroup
	for _, r := range results {
		if r.Error != "" {
			label := llm.GroupLabels[r.GroupID]
			if label == "" {
				label = r.GroupID
			}
			failed = append(failed, llm.FailedGroup{GroupID: r.GroupID, Label: label, Error: r.Error})
		}
	}
	if len(failed) == len(results) {
		names := ""
		for i, f := range failed {
			if i > 0 {
				names += ", "
			}
			names += f.Label
		}
		cb.OnError(fmt.Sprintf("All check groups failed: %s. Please try again later.", names))
		return nil
	}

	isRevision := len(o.PrevFindings) > 0 && o.PrevReviewID != ""
	var rc *llm.RevisionContext
	if isRevision {
		rc = buildRevisionContext(o, results, sent)
	}

	cb.OnStep("merge", "active")
	var allFindings []llm.Finding
	for _, r := range results {
		allFindings = append(allFindings, r.Findings...)
	}
	if allFindings == nil {
		allFindings = []llm.Finding{}
	}
	cumulative += tokens.Count(llm.JSIndent(allFindings)) + tokens.Count("You are an expert thesis proposal reviewer")
	cb.OnInputTokens(cumulative)

	merged, usage, err := llm.MergeFindings(ctx, o.Model, llm.MergeInput{
		Results: results, PreviousFindings: o.PrevFindings, PreviousAssessment: o.PrevAssessment,
		Revision: rc, Mode: o.Mode,
		Callbacks: llm.Callbacks{OnToken: cb.OnMergeTokens, OnThinking: cb.OnMergeThink},
	})
	if err != nil {
		return err
	}
	if usage != nil {
		cb.OnMergeUsage(*usage)
	}
	cb.OnStep("merge", "done")

	vc := merged.VersionComparison
	if isRevision && vc != nil && rc != nil {
		max := len(rc.PreviousFindings)
		bad := func(i int) bool { return i < 0 || i >= max }
		invalid := false
		for _, f := range vc.ResolvedFindings {
			invalid = invalid || bad(f.PreviousFindingIndex)
		}
		for _, f := range vc.PersistentFindings {
			invalid = invalid || bad(f.PreviousFindingIndex)
		}
		for _, f := range vc.UnreviewedFindings {
			invalid = invalid || bad(f.PreviousFindingIndex)
		}
		if invalid {
			slog.Warn("merger versionComparison has out-of-bounds indices, using fallback")
			vc = nil
		}
	}
	if isRevision && vc == nil && rc != nil {
		vc = fallbackVersionComparison(rc, merged.Findings)
	}
	merged.VersionComparison = vc
	if len(failed) > 0 {
		merged.FailedGroups = failed
	}
	cb.OnResult(merged)
	return nil
}

func buildRevisionContext(o Options, results []llm.GroupResult, sent map[int]bool) *llm.RevisionContext {
	prev := o.PrevFindings
	persistent := map[int]bool{}
	var conflicted []int
	conflictSet := map[int]bool{}
	addConflict := func(i int) {
		if !conflictSet[i] {
			conflictSet[i] = true
			conflicted = append(conflicted, i)
		}
	}
	for _, r := range results {
		if r.Error != "" {
			continue
		}
		for _, f := range r.Findings {
			if f.MatchedPreviousFindingIndices == nil {
				continue
			}
			for _, idx := range *f.MatchedPreviousFindingIndices {
				if idx >= 0 && idx < len(prev) {
					if a := o.PrevAdjudicated[idx]; a != nil && a.AnnotationStatus == "dismissed" {
						addConflict(idx)
					}
					persistent[idx] = true
				}
			}
		}
	}
	var agg []llm.ResolvedPrevious
	seen := map[int]bool{}
	for _, r := range results {
		if r.Error != "" {
			continue
		}
		for _, rp := range r.Resolved {
			i := rp.PreviousFindingIndex
			if i < 0 || i >= len(prev) {
				continue
			}
			if persistent[i] {
				addConflict(i)
				continue
			}
			if !seen[i] {
				seen[i] = true
				rp.Reasoning = utf16Slice(rp.Reasoning, 200)
				agg = append(agg, rp)
			}
		}
	}
	if len(llm.JSCompact(nonNil(agg))) > maxResolutionReportChars {
		sev := func(r llm.ResolvedPrevious) int {
			s := "suggestion"
			if r.PreviousFindingIndex < len(prev) {
				s = prev[r.PreviousFindingIndex].Severity
			}
			return sevRank(s)
		}
		sort.SliceStable(agg, func(a, b int) bool { return sev(agg[b]) < sev(agg[a]) })
		sizes := make([]int, len(agg))
		total := 2
		for i, r := range agg {
			sizes[i] = len(llm.JSCompact(r))
			total += sizes[i]
		}
		if len(sizes) > 1 {
			total += len(sizes) - 1
		}
		for len(agg) > 0 && total > maxResolutionReportChars {
			removed := sizes[0]
			sizes, agg = sizes[1:], agg[1:]
			total -= removed
			if len(agg) > 0 {
				total--
			}
		}
	}
	cats := map[string]bool{}
	for _, r := range results {
		if r.Error != "" {
			continue
		}
		for _, c := range llm.GroupCategories[r.GroupID] {
			cats[c] = true
		}
	}
	return &llm.RevisionContext{
		PreviousReviewID: o.PrevReviewID, PreviousFindings: prev, PreviousAssessment: o.PrevAssessment,
		AggregatedResolutions: nonNil(agg), SuccessfulCategories: cats, ConflictedIndices: conflicted,
		PreviousAdjudicated: o.PrevAdjudicated, SentPreviousIndices: sent,
	}
}

func nonNil(a []llm.ResolvedPrevious) []llm.ResolvedPrevious {
	if a == nil {
		return []llm.ResolvedPrevious{}
	}
	return a
}

func sevRank(s string) int {
	switch s {
	case "critical":
		return 0
	case "major":
		return 1
	case "minor":
		return 2
	case "suggestion":
		return 3
	}
	return 4
}

func fallbackVersionComparison(rc *llm.RevisionContext, merged []llm.Finding) *llm.VersionComparison {
	prev := rc.PreviousFindings
	resolvedIdx := map[int]bool{}
	for _, r := range rc.AggregatedResolutions {
		resolvedIdx[r.PreviousFindingIndex] = true
	}
	conflicted := map[int]bool{}
	for _, i := range rc.ConflictedIndices {
		conflicted[i] = true
	}
	vc := &llm.VersionComparison{PreviousReviewID: rc.PreviousReviewID, ResolvedFindings: []llm.VCResolved{},
		PersistentFindings: []llm.VCPersistent{}, UnreviewedFindings: []llm.VCUnreviewed{}, NewFindings: []llm.VCNew{}}
	persistent := map[int]bool{}
	for _, f := range merged {
		if f.MatchedPreviousFindingIndices == nil {
			continue
		}
		for _, idx := range *f.MatchedPreviousFindingIndices {
			if idx >= 0 && idx < len(prev) && !persistent[idx] {
				persistent[idx] = true
				c := resolvedIdx[idx] || conflicted[idx]
				delete(resolvedIdx, idx)
				p := llm.VCPersistent{PreviousFindingIndex: idx, PreviousTitle: prev[idx].Title, CurrentTitle: f.Title,
					Severity: prev[idx].Severity, Category: llm.NormalizeCategory(prev[idx].Category)}
				if c {
					t := true
					p.Conflicted = &t
				}
				vc.PersistentFindings = append(vc.PersistentFindings, p)
			}
		}
	}
	for _, r := range rc.AggregatedResolutions {
		if resolvedIdx[r.PreviousFindingIndex] {
			pf := prev[r.PreviousFindingIndex]
			vc.ResolvedFindings = append(vc.ResolvedFindings, llm.VCResolved{PreviousFindingIndex: r.PreviousFindingIndex, Title: r.Title,
				Severity: pf.Severity, Category: llm.NormalizeCategory(pf.Category), Reasoning: r.Reasoning})
		}
	}
	accounted := map[int]bool{}
	for i := range resolvedIdx {
		accounted[i] = true
	}
	for i := range persistent {
		accounted[i] = true
	}
	for i, pf := range prev {
		if accounted[i] {
			continue
		}
		cat := llm.NormalizeCategory(pf.Category)
		if !rc.SuccessfulCategories[cat] {
			vc.UnreviewedFindings = append(vc.UnreviewedFindings, llm.VCUnreviewed{PreviousFindingIndex: i, Title: pf.Title, Severity: pf.Severity,
				Category: cat, Reason: fmt.Sprintf("Check group covering %q category failed", cat)})
			accounted[i] = true
		} else if rc.SentPreviousIndices != nil && !rc.SentPreviousIndices[i] {
			vc.UnreviewedFindings = append(vc.UnreviewedFindings, llm.VCUnreviewed{PreviousFindingIndex: i, Title: pf.Title, Severity: pf.Severity,
				Category: cat, Reason: "Exceeded per-group context limit"})
			accounted[i] = true
		}
	}
	for i, pf := range prev {
		if accounted[i] {
			continue
		}
		vc.ResolvedFindings = append(vc.ResolvedFindings, llm.VCResolved{PreviousFindingIndex: i, Title: pf.Title, Severity: pf.Severity,
			Category: llm.NormalizeCategory(pf.Category), Reasoning: "Not flagged by any check group in the new version"})
	}
	for _, f := range merged {
		if f.MatchedPreviousFindingIndices != nil && len(*f.MatchedPreviousFindingIndices) > 0 {
			continue
		}
		if f.PreviouslyFlagged != nil && *f.PreviouslyFlagged {
			continue
		}
		vc.NewFindings = append(vc.NewFindings, llm.VCNew{Title: f.Title, Severity: f.Severity, Category: llm.NormalizeCategory(f.Category)})
	}
	vc.ImprovementSummary = fmt.Sprintf("%d issue(s) resolved, %d persistent, %d new issue(s) found.", len(vc.ResolvedFindings), len(vc.PersistentFindings), len(vc.NewFindings))
	return vc
}

func utf16Slice(s string, n int) string {
	count := 0
	for i, r := range s {
		w := 1
		if r >= 0x10000 {
			w = 2
		}
		if count+w > n {
			return s[:i]
		}
		count += w
	}
	return s
}
