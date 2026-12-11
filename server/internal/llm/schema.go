package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
)

// Output types (port of src/lib/llm/schemas.ts). Field order matches the Zod
// shapes so JSON output keeps the same key order as before.

// Location is a source location.
type Location struct {
	Page    *float64 `json:"page"`
	Section *string  `json:"section"`
	Quote   string   `json:"quote"`
}

// Finding is one finding.
type Finding struct {
	Severity                      string     `json:"severity"`
	Category                      string     `json:"category"`
	Title                         string     `json:"title"`
	Description                   string     `json:"description"`
	Locations                     []Location `json:"locations"`
	PreviouslyFlagged             *bool      `json:"previouslyFlagged,omitempty"`
	MatchedPreviousFindingIndices *[]int     `json:"matchedPreviousFindingIndices,omitempty"`
}

// ResolvedPrevious is a previous finding reported as resolved by a check group.
type ResolvedPrevious struct {
	PreviousFindingIndex int    `json:"previousFindingIndex"`
	Title                string `json:"title"`
	Reasoning            string `json:"reasoning"`
}

// CheckOutput is the output of one check group.
type CheckOutput struct {
	Findings                 []Finding          `json:"findings"`
	ResolvedPreviousFindings []ResolvedPrevious `json:"resolvedPreviousFindings,omitempty"`
}

// VCResolved etc. are the version comparison entries.
type VCResolved struct {
	PreviousFindingIndex int    `json:"previousFindingIndex"`
	Title                string `json:"title"`
	Severity             string `json:"severity"`
	Category             string `json:"category"`
	Reasoning            string `json:"reasoning"`
}

// VCPersistent is a persistent finding.
type VCPersistent struct {
	PreviousFindingIndex int    `json:"previousFindingIndex"`
	PreviousTitle        string `json:"previousTitle"`
	CurrentTitle         string `json:"currentTitle"`
	Severity             string `json:"severity"`
	Category             string `json:"category"`
	Conflicted           *bool  `json:"conflicted,omitempty"`
}

// VCUnreviewed is an unreviewed finding.
type VCUnreviewed struct {
	PreviousFindingIndex int    `json:"previousFindingIndex"`
	Title                string `json:"title"`
	Severity             string `json:"severity"`
	Category             string `json:"category"`
	Reason               string `json:"reason"`
}

// VCNew is a new finding.
type VCNew struct {
	Title    string `json:"title"`
	Severity string `json:"severity"`
	Category string `json:"category"`
}

// VersionComparison compares a review with its previous version.
type VersionComparison struct {
	PreviousReviewID   string         `json:"previousReviewId"`
	ResolvedFindings   []VCResolved   `json:"resolvedFindings"`
	PersistentFindings []VCPersistent `json:"persistentFindings"`
	UnreviewedFindings []VCUnreviewed `json:"unreviewedFindings"`
	NewFindings        []VCNew        `json:"newFindings"`
	ImprovementSummary string         `json:"improvementSummary"`
}

// FailedGroup describes a failed check group in the final feedback.
type FailedGroup struct {
	GroupID string `json:"groupId"`
	Label   string `json:"label"`
	Error   string `json:"error"`
}

// MergedFeedback is the final result stored in reviews.feedback.
type MergedFeedback struct {
	OverallAssessment string             `json:"overallAssessment"`
	Summary           string             `json:"summary"`
	Findings          []Finding          `json:"findings"`
	VersionComparison *VersionComparison `json:"versionComparison,omitempty"`
	FailedGroups      []FailedGroup      `json:"failedGroups,omitempty"`
}

// FindingCategories lists the allowed categories.
var FindingCategories = []string{"formatting", "structure", "citation", "methodology", "writing", "figures", "logic", "completeness", "other"}

var severities = []string{"critical", "major", "minor", "suggestion"}

// --- validation with Zod-like semantics ---

type issue struct {
	Code    string `json:"code"`
	Path    []any  `json:"path"`
	Message string `json:"message"`
}

type validator struct{ issues []issue }

func (v *validator) add(path []any, code, msg string) {
	p := append([]any{}, path...)
	v.issues = append(v.issues, issue{Code: code, Path: p, Message: msg})
}

// ValidationError lists schema violations. Error() has the Zod-like JSON text
// that is sent back to the model; LogSummary has no values from the output.
type ValidationError struct{ Issues []issue }

func (e *ValidationError) Error() string {
	b, _ := json.MarshalIndent(e.Issues, "", "  ")
	return string(b)
}

// LogSummary returns "code at path" items without any model output.
func (e *ValidationError) LogSummary() []string {
	out := make([]string, 0, len(e.Issues))
	for _, i := range e.Issues {
		parts := make([]string, len(i.Path))
		for k, p := range i.Path {
			parts[k] = fmt.Sprint(p)
		}
		out = append(out, i.Code+" at "+strings.Join(parts, "."))
	}
	return out
}

func (v *validator) err() error {
	if len(v.issues) == 0 {
		return nil
	}
	return &ValidationError{Issues: v.issues}
}

func at(path []any, k any) []any { return append(append([]any{}, path...), k) }

func typeName(x any) string {
	switch x.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case json.Number:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

// field returns the value and whether the key is present (undefined vs present).
func field(obj map[string]any, k string) (any, bool) {
	x, ok := obj[k]
	return x, ok
}

func (v *validator) required(obj map[string]any, k string, path []any) (any, bool) {
	x, ok := field(obj, k)
	if !ok {
		v.add(at(path, k), "invalid_type", "Required")
		return nil, false
	}
	return x, true
}

func (v *validator) str(x any, path []any) (string, bool) {
	s, ok := x.(string)
	if !ok {
		v.add(path, "invalid_type", "Expected string, received "+typeName(x))
	}
	return s, ok
}

func (v *validator) strMax(x any, path []any, max int) (string, bool) {
	s, ok := v.str(x, path)
	if ok && len(utf16.Encode([]rune(s))) > max {
		v.add(path, "too_big", fmt.Sprintf("String must contain at most %d character(s)", max))
		return s, false
	}
	return s, ok
}

func (v *validator) enum(x any, path []any, values []string) (string, bool) {
	s, ok := x.(string)
	if ok {
		for _, e := range values {
			if e == s {
				return s, true
			}
		}
	}
	v.add(path, "invalid_enum_value", fmt.Sprintf("Invalid enum value. Expected %s, received '%v'", quoteList(values), x))
	return "", false
}

func quoteList(vs []string) string {
	var b bytes.Buffer
	for i, s := range vs {
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString("'" + s + "'")
	}
	return b.String()
}

func (v *validator) num(x any, path []any) (float64, bool) {
	n, ok := x.(json.Number)
	if !ok {
		v.add(path, "invalid_type", "Expected number, received "+typeName(x))
		return 0, false
	}
	f, err := n.Float64()
	if err != nil {
		v.add(path, "invalid_type", "Expected number, received nan")
		return 0, false
	}
	return f, true
}

func (v *validator) nonNegInt(x any, path []any) (int, bool) {
	f, ok := v.num(x, path)
	if !ok {
		return 0, false
	}
	if f != float64(int64(f)) {
		v.add(path, "invalid_type", "Expected integer, received float")
		return 0, false
	}
	if f < 0 {
		v.add(path, "too_small", "Number must be greater than or equal to 0")
		return 0, false
	}
	return int(f), true
}

func (v *validator) boolean(x any, path []any) (bool, bool) {
	b, ok := x.(bool)
	if !ok {
		v.add(path, "invalid_type", "Expected boolean, received "+typeName(x))
	}
	return b, ok
}

func (v *validator) object(x any, path []any) (map[string]any, bool) {
	m, ok := x.(map[string]any)
	if !ok {
		v.add(path, "invalid_type", "Expected object, received "+typeName(x))
	}
	return m, ok
}

func (v *validator) array(x any, path []any) ([]any, bool) {
	a, ok := x.([]any)
	if !ok {
		v.add(path, "invalid_type", "Expected array, received "+typeName(x))
	}
	return a, ok
}

// withDefault returns def when the key is missing (Zod .default()).
func withDefault(obj map[string]any, k string, def any) any {
	if x, ok := obj[k]; ok {
		return x
	}
	return def
}

func (v *validator) finding(x any, path []any) Finding {
	var f Finding
	obj, ok := v.object(x, path)
	if !ok {
		return f
	}
	if x, ok := v.required(obj, "severity", path); ok {
		f.Severity, _ = v.enum(x, at(path, "severity"), severities)
	}
	if x, ok := v.required(obj, "category", path); ok {
		f.Category, _ = v.enum(x, at(path, "category"), FindingCategories)
	}
	if x, ok := v.required(obj, "title", path); ok {
		f.Title, _ = v.str(x, at(path, "title"))
	}
	if x, ok := v.required(obj, "description", path); ok {
		f.Description, _ = v.str(x, at(path, "description"))
	}
	if x, ok := v.required(obj, "locations", path); ok {
		lp := at(path, "locations")
		if arr, ok := v.array(x, lp); ok {
			f.Locations = make([]Location, 0, len(arr))
			for i, e := range arr {
				f.Locations = append(f.Locations, v.location(e, at(lp, i)))
			}
		}
	}
	if x, ok := field(obj, "previouslyFlagged"); ok {
		if b, ok := v.boolean(x, at(path, "previouslyFlagged")); ok {
			f.PreviouslyFlagged = &b
		}
	}
	if x, ok := field(obj, "matchedPreviousFindingIndices"); ok {
		mp := at(path, "matchedPreviousFindingIndices")
		if arr, ok := v.array(x, mp); ok {
			idx := make([]int, 0, len(arr))
			for i, e := range arr {
				n, _ := v.nonNegInt(e, at(mp, i))
				idx = append(idx, n)
			}
			f.MatchedPreviousFindingIndices = &idx
		}
	}
	return f
}

func (v *validator) location(x any, path []any) Location {
	var l Location
	obj, ok := v.object(x, path)
	if !ok {
		return l
	}
	if x, ok := v.required(obj, "page", path); ok && x != nil {
		if n, ok := v.num(x, at(path, "page")); ok {
			l.Page = &n
		}
	}
	if x, ok := v.required(obj, "section", path); ok && x != nil {
		if s, ok := v.str(x, at(path, "section")); ok {
			l.Section = &s
		}
	}
	if x, ok := v.required(obj, "quote", path); ok {
		l.Quote, _ = v.str(x, at(path, "quote"))
	}
	return l
}

func (v *validator) findings(obj map[string]any, path []any, max int) []Finding {
	x, ok := v.required(obj, "findings", path)
	if !ok {
		return nil
	}
	fp := at(path, "findings")
	arr, ok := v.array(x, fp)
	if !ok {
		return nil
	}
	if max > 0 && len(arr) > max {
		v.add(fp, "too_big", fmt.Sprintf("Array must contain at most %d element(s)", max))
	}
	out := make([]Finding, 0, len(arr))
	for i, e := range arr {
		out = append(out, v.finding(e, at(fp, i)))
	}
	return out
}

func decodeLoose(text string) (any, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, fmt.Errorf("Unexpected non-whitespace character after JSON")
	}
	return x, nil
}

// ValidateCheckOutput applies checkGroupOutputSchema.
func ValidateCheckOutput(x any) (*CheckOutput, error) {
	v := &validator{}
	out := &CheckOutput{}
	obj, ok := v.object(x, nil)
	if ok {
		out.Findings = v.findings(obj, nil, 0)
		if r, ok := field(obj, "resolvedPreviousFindings"); ok {
			p := []any{"resolvedPreviousFindings"}
			if arr, ok := v.array(r, p); ok {
				out.ResolvedPreviousFindings = make([]ResolvedPrevious, 0, len(arr))
				for i, e := range arr {
					ep := at(p, i)
					var rp ResolvedPrevious
					if o, ok := v.object(e, ep); ok {
						if x, ok := v.required(o, "previousFindingIndex", ep); ok {
							rp.PreviousFindingIndex, _ = v.nonNegInt(x, at(ep, "previousFindingIndex"))
						}
						rp.Title, _ = v.str(withDefault(o, "title", ""), at(ep, "title"))
						rp.Reasoning, _ = v.strMax(withDefault(o, "reasoning", ""), at(ep, "reasoning"), 200)
					}
					out.ResolvedPreviousFindings = append(out.ResolvedPreviousFindings, rp)
				}
			}
		}
	}
	return out, v.err()
}

var uuidRe = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidateMergedFeedback applies mergedFeedbackSchema.
func ValidateMergedFeedback(x any) (*MergedFeedback, error) {
	v := &validator{}
	out := &MergedFeedback{}
	obj, ok := v.object(x, nil)
	if !ok {
		return out, v.err()
	}
	if x, ok := v.required(obj, "overallAssessment", nil); ok {
		out.OverallAssessment, _ = v.enum(x, []any{"overallAssessment"}, []string{"good", "acceptable", "needs-work"})
	}
	if x, ok := v.required(obj, "summary", nil); ok {
		out.Summary, _ = v.str(x, []any{"summary"})
	}
	out.Findings = v.findings(obj, nil, 25)
	if x, ok := field(obj, "versionComparison"); ok {
		out.VersionComparison = v.versionComparison(x, []any{"versionComparison"})
	}
	return out, v.err()
}

func (v *validator) sevCat(o map[string]any, p []any) (string, string) {
	s, _ := v.enum(withDefault(o, "severity", "minor"), at(p, "severity"), severities)
	c, _ := v.enum(withDefault(o, "category", "other"), at(p, "category"), FindingCategories)
	return s, c
}

func (v *validator) list(o map[string]any, k string, p []any, each func(map[string]any, []any)) {
	x, ok := v.required(o, k, p)
	if !ok {
		return
	}
	lp := at(p, k)
	arr, ok := v.array(x, lp)
	if !ok {
		return
	}
	for i, e := range arr {
		ep := at(lp, i)
		if eo, ok := v.object(e, ep); ok {
			each(eo, ep)
		}
	}
}

func (v *validator) versionComparison(x any, p []any) *VersionComparison {
	o, ok := v.object(x, p)
	if !ok {
		return nil
	}
	vc := &VersionComparison{ResolvedFindings: []VCResolved{}, PersistentFindings: []VCPersistent{}, UnreviewedFindings: []VCUnreviewed{}, NewFindings: []VCNew{}}
	if x, ok := v.required(o, "previousReviewId", p); ok {
		if s, ok := v.str(x, at(p, "previousReviewId")); ok {
			if !uuidRe.MatchString(s) {
				v.add(at(p, "previousReviewId"), "invalid_string", "Invalid uuid")
			}
			vc.PreviousReviewID = s
		}
	}
	idx := func(e map[string]any, ep []any) int {
		if x, ok := v.required(e, "previousFindingIndex", ep); ok {
			n, _ := v.nonNegInt(x, at(ep, "previousFindingIndex"))
			return n
		}
		return 0
	}
	v.list(o, "resolvedFindings", p, func(e map[string]any, ep []any) {
		r := VCResolved{PreviousFindingIndex: idx(e, ep)}
		r.Title, _ = v.str(withDefault(e, "title", "(resolved finding)"), at(ep, "title"))
		r.Severity, r.Category = v.sevCat(e, ep)
		r.Reasoning, _ = v.strMax(withDefault(e, "reasoning", ""), at(ep, "reasoning"), 200)
		vc.ResolvedFindings = append(vc.ResolvedFindings, r)
	})
	v.list(o, "persistentFindings", p, func(e map[string]any, ep []any) {
		r := VCPersistent{PreviousFindingIndex: idx(e, ep)}
		r.PreviousTitle, _ = v.str(withDefault(e, "previousTitle", ""), at(ep, "previousTitle"))
		r.CurrentTitle, _ = v.str(withDefault(e, "currentTitle", ""), at(ep, "currentTitle"))
		r.Severity, r.Category = v.sevCat(e, ep)
		if x, ok := field(e, "conflicted"); ok {
			if b, ok := v.boolean(x, at(ep, "conflicted")); ok {
				r.Conflicted = &b
			}
		}
		vc.PersistentFindings = append(vc.PersistentFindings, r)
	})
	v.list(o, "unreviewedFindings", p, func(e map[string]any, ep []any) {
		r := VCUnreviewed{PreviousFindingIndex: idx(e, ep)}
		r.Title, _ = v.str(withDefault(e, "title", "(unreviewed finding)"), at(ep, "title"))
		r.Severity, r.Category = v.sevCat(e, ep)
		r.Reason, _ = v.str(withDefault(e, "reason", "Check group did not evaluate this finding"), at(ep, "reason"))
		vc.UnreviewedFindings = append(vc.UnreviewedFindings, r)
	})
	v.list(o, "newFindings", p, func(e map[string]any, ep []any) {
		r := VCNew{}
		r.Title, _ = v.str(withDefault(e, "title", "(new finding)"), at(ep, "title"))
		r.Severity, r.Category = v.sevCat(e, ep)
		vc.NewFindings = append(vc.NewFindings, r)
	})
	vc.ImprovementSummary, _ = v.str(withDefault(o, "improvementSummary", ""), at(p, "improvementSummary"))
	return vc
}
