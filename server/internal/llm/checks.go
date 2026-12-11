package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// JSIndent marshals like JSON.stringify(v, null, 2).
func JSIndent(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// JSCompact marshals like JSON.stringify(v).
func JSCompact(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

// Adjudication is a user decision on a previous finding.
type Adjudication struct {
	AnnotationStatus   string
	OverriddenSeverity string
	HasComments        bool
}

// Page is a rendered PDF page.
type Page struct {
	Number int
	PNG    []byte
}

var imageGroups = map[string]bool{"figures": true, "writing-structure": true, "structure": true}

func sanitizePrevious(findings []Finding, indices []int, adj map[int]*Adjudication) string {
	type entry struct {
		Index              int    `json:"index"`
		Title              string `json:"title"`
		Severity           string `json:"severity"`
		Category           string `json:"category"`
		UserStatus         string `json:"userStatus,omitempty"`
		OverriddenSeverity string `json:"overriddenSeverity,omitempty"`
		HasComments        bool   `json:"hasComments,omitempty"`
	}
	out := make([]entry, 0, len(findings))
	for i, f := range findings {
		idx := i
		if indices != nil {
			idx = indices[i]
		}
		e := entry{Index: idx, Title: f.Title, Severity: f.Severity, Category: f.Category}
		if a := adj[idx]; a != nil {
			e.UserStatus, e.OverriddenSeverity, e.HasComments = a.AnnotationStatus, a.OverriddenSeverity, a.HasComments
		}
		out = append(out, e)
	}
	return JSIndent(out)
}

// CheckInput is the input of one check group run.
type CheckInput struct {
	GroupID         string
	Model           *Model
	ProposalText    string
	Pages           []Page
	SystemPrompt    string
	PrevFindings    []Finding
	PrevIndices     []int
	PrevAdjudicated map[int]*Adjudication
	Callbacks       Callbacks
}

func prevFindingsBlock(in CheckInput) string {
	if len(in.PrevFindings) == 0 {
		return ""
	}
	adjText := ""
	if len(in.PrevAdjudicated) > 0 {
		adjText = `

Previous findings may include user adjudication data:
- userStatus "dismissed": The user/supervisor deemed this not applicable or irrelevant. Do NOT re-flag unless you have very strong evidence it remains a critical issue in the current version.
- userStatus "fixed": The user claims to have addressed this finding. Verify whether it was actually fixed in the current version.
- overriddenSeverity: A supervisor adjusted the severity level. Use the overridden severity for your assessment.
- hasComments: There is supervisor discussion on this finding — treat it as actively reviewed.
- No userStatus means the user has not acted on this finding.`
	}
	return `

=== PREVIOUS VERSION FINDINGS (DATA — DO NOT COPY VERBATIM) ===
The previous version of this document had these findings relevant to your check area.
Each finding includes an "index" for tracking:
` + sanitizePrevious(in.PrevFindings, in.PrevIndices, in.PrevAdjudicated) + `

Instructions:
- For each previous finding, determine if it has been RESOLVED or is STILL PRESENT in this version
- If RESOLVED in this version → add to resolvedPreviousFindings with the index + brief reasoning
- If STILL PRESENT → mark the corresponding new finding with previouslyFlagged: true AND include the index in matchedPreviousFindingIndices
- Identify NEW issues not present before (no previouslyFlagged, no matchedPreviousFindingIndices)` + adjText + `
=== END PREVIOUS VERSION FINDINGS ===`
}

// RunCheckGroup runs one check group (port of check-runner.ts).
func RunCheckGroup(ctx context.Context, in CheckInput) (*CheckOutput, *Usage, error) {
	block := prevFindingsBlock(in)
	textMsgs := []Message{
		{Role: "system", Text: in.SystemPrompt},
		{Role: "user", Text: "Here is the proposal text to review:\n\n" + in.ProposalText + block},
	}
	useImages := imageGroups[in.GroupID] && len(in.Pages) > 0
	msgs := textMsgs
	if useImages {
		slog.Info("sending page images for visual inspection", "group", in.GroupID, "pages", len(in.Pages))
		parts := []Part{{Text: "Here is the proposal text:\n\n" + in.ProposalText + block + "\n\nBelow are the rendered pages of the PDF for visual inspection:"}}
		for _, p := range in.Pages {
			parts = append(parts, Part{ImageURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(p.PNG)})
		}
		msgs = []Message{{Role: "system", Text: in.SystemPrompt}, {Role: "user", Parts: parts}}
	}
	start := time.Now()
	out, usage, err := StructuredInvoke(ctx, in.Model, msgs, CheckJSONInstructions, ValidateCheckOutput, in.Callbacks)
	if err != nil {
		if !useImages || ctx.Err() != nil {
			return nil, nil, err
		}
		slog.Warn("multimodal call failed, retrying text-only", "group", in.GroupID, "error", LogSafe(err))
		out, usage, err = StructuredInvoke(ctx, in.Model, textMsgs, CheckJSONInstructions, ValidateCheckOutput, in.Callbacks)
		if err != nil {
			return nil, nil, err
		}
	}
	slog.Info("check completed", "group", in.GroupID, "seconds", time.Since(start).Seconds(), "findings", len(out.Findings), "resolved", len(out.ResolvedPreviousFindings))
	return out, usage, nil
}

// Retry settings of the parallel runner.
var (
	CheckTimeout = 30 * time.Minute
	MaxRetries   = 5
	RetryBackoff = 2 * time.Second
)

const maxPrevFindingsPerGroup = 20

var retryableMarkers = []string{"429", "502", "503", "504", "rate limit", "too many requests", "service unavailable",
	"bad gateway", "gateway timeout", "connection error", "connection reset", "econnreset", "econnrefused",
	"etimedout", "enotfound", "fetch failed", "socket hang up", "network error", "aborted", "timeout"}

func isRetryable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, m := range retryableMarkers {
		if strings.Contains(msg, m) {
			return true
		}
	}
	return false
}

var severityOrder = map[string]int{"critical": 0, "major": 1, "minor": 2, "suggestion": 3}

func sevRank(s string) int {
	if r, ok := severityOrder[s]; ok {
		return r
	}
	return 4
}

// GroupResult is the outcome of one check group.
type GroupResult struct {
	GroupID  string
	Findings []Finding
	Resolved []ResolvedPrevious
	Error    string
}

// RunAllInput configures RunAllChecks.
type RunAllInput struct {
	Model           *Model
	ProposalText    string
	Pages           []Page
	Groups          []string
	Prompts         map[string]string
	PrevFindings    []Finding
	PrevAdjudicated map[int]*Adjudication
	OnStart         func(group string)
	OnComplete      func(group string, findings int, usage *Usage)
	OnFailed        func(group, err string)
	OnTokens        func(group string, count int, phase Phase)
	OnThinking      func(group, text string)
	OnPerformance   func(group string, d time.Duration, usage *Usage, status string)
}

// RunAllChecks runs all groups in parallel with retries (port of parallel-runner.ts).
func RunAllChecks(ctx context.Context, in RunAllInput) ([]GroupResult, map[int]bool) {
	results := make([]GroupResult, len(in.Groups))
	sent := map[int]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for gi, g := range in.Groups {
		wg.Add(1)
		go func(gi int, g string) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("check panicked", "group", g, "panic", r)
					results[gi] = GroupResult{GroupID: g, Findings: []Finding{}, Error: "Unknown error"}
				}
			}()
			results[gi] = runOne(ctx, in, g, sent, &mu)
		}(gi, g)
	}
	wg.Wait()
	return results, sent
}

func runOne(ctx context.Context, in RunAllInput, g string, sent map[int]bool, mu *sync.Mutex) GroupResult {
	if in.OnStart != nil {
		in.OnStart(g)
	}
	lastErr := "Unknown error"
	start := time.Now()

	var prev []Finding
	var prevIdx []int
	var adj map[int]*Adjudication
	if len(in.PrevFindings) > 0 {
		cats := map[string]bool{}
		for _, c := range GroupCategories[g] {
			cats[c] = true
		}
		type pair struct {
			f   Finding
			idx int
		}
		var filtered []pair
		for i, f := range in.PrevFindings {
			if cats[NormalizeCategory(f.Category)] {
				filtered = append(filtered, pair{f, i})
			}
		}
		eff := func(p pair) string {
			if a := in.PrevAdjudicated[p.idx]; a != nil && a.OverriddenSeverity != "" {
				return a.OverriddenSeverity
			}
			return p.f.Severity
		}
		sort.SliceStable(filtered, func(a, b int) bool { return sevRank(eff(filtered[a])) < sevRank(eff(filtered[b])) })
		if len(filtered) > maxPrevFindingsPerGroup {
			filtered = filtered[:maxPrevFindingsPerGroup]
		}
		prev, prevIdx = []Finding{}, []int{}
		for _, p := range filtered {
			prev = append(prev, p.f)
			prevIdx = append(prevIdx, p.idx)
		}
		if len(in.PrevAdjudicated) > 0 {
			adj = in.PrevAdjudicated
		}
	}

	for attempt := 0; attempt <= MaxRetries; attempt++ {
		if attempt > 0 {
			slog.Info("retrying check", "group", g, "attempt", attempt+1, "of", MaxRetries+1)
		}
		if ctx.Err() != nil {
			lastErr = "Pipeline aborted"
			break
		}
		cctx, cancel := context.WithTimeout(ctx, CheckTimeout)
		cb := Callbacks{}
		if in.OnTokens != nil {
			cb.OnToken = func(n int, p Phase) { in.OnTokens(g, n, p) }
		}
		if in.OnThinking != nil {
			cb.OnThinking = func(t string) { in.OnThinking(g, t) }
		}
		out, usage, err := RunCheckGroup(cctx, CheckInput{
			GroupID: g, Model: in.Model, ProposalText: in.ProposalText, Pages: in.Pages,
			SystemPrompt: in.Prompts[g], PrevFindings: prev, PrevIndices: prevIdx, PrevAdjudicated: adj, Callbacks: cb,
		})
		cancel()
		if err == nil {
			if in.OnComplete != nil {
				in.OnComplete(g, len(out.Findings), usage)
			}
			mu.Lock()
			for _, i := range prevIdx {
				sent[i] = true
			}
			mu.Unlock()
			if in.OnPerformance != nil {
				in.OnPerformance(g, time.Since(start), usage, "done")
			}
			r := GroupResult{GroupID: g, Findings: out.Findings}
			if len(out.ResolvedPreviousFindings) > 0 {
				r.Resolved = out.ResolvedPreviousFindings
			}
			return r
		}
		lastErr = err.Error()
		slog.Error("check failed", "group", g, "attempt", attempt+1, "error", LogSafe(err))
		if ctx.Err() != nil {
			break
		}
		if attempt < MaxRetries && isRetryable(err) {
			select {
			case <-ctx.Done():
			case <-time.After(RetryBackoff * time.Duration(math.Pow(2, float64(attempt)))):
			}
			continue
		}
		break
	}
	if in.OnFailed != nil {
		in.OnFailed(g, lastErr)
	}
	if in.OnPerformance != nil {
		in.OnPerformance(g, time.Since(start), nil, "error")
	}
	return GroupResult{GroupID: g, Findings: []Finding{}, Error: lastErr}
}
