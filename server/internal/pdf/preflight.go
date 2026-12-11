package pdf

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"
)

// Warning is one preflight warning.
type Warning struct {
	ID         string `json:"id"`
	Severity   string `json:"severity"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion"`
}

const charsPerPage = 2750

var (
	reBib          = regexp.MustCompile(`\b(references|bibliography|works\s+cited|cited\s+literature)\b`)
	reCitations    = regexp.MustCompile(`\[\d+\]|\(\w+(?:\s+et\s+al\.?)?,?\s*\d{4}\)`)
	reFigures      = regexp.MustCompile(`(?i)\b(figure|fig\.|table|diagram|illustration)\s*\d`)
	reNumHeadings  = regexp.MustCompile(`\n\s*\d+(\.\d+)*\.?\s+[A-Z]`)
	reCommonHeads  = regexp.MustCompile(`(?i)\b(introduction|abstract|conclusion|related\s+work|background|evaluation|discussion|results|schedule|timeline|motivation|problem|objectives?)\b`)
	commonSections = []section{
		{"Introduction", regexp.MustCompile(`(?i)\b(introduction|einleitung)\b`)},
		{"Problem", regexp.MustCompile(`(?i)\b(problem|problemstellung)\b`)},
		{"Motivation", regexp.MustCompile(`(?i)\b(motivation)\b`)},
	}
	proposalSections = []section{
		{"Objective", regexp.MustCompile(`(?i)\b(objectives?|zielsetzung|goals?)\b`)},
		{"Schedule", regexp.MustCompile(`(?i)\b(schedule|timeline|time\s*plan|milestones?|gantt|work\s*plan|project\s*plan|zeitplan)\b`)},
	}
	thesisSections = []section{
		{"Conclusion", regexp.MustCompile(`(?i)\b(conclusion|fazit|summary\s+and\s+conclusion|concluding\s+remarks)\b`)},
	}
)

type section struct {
	name string
	re   *regexp.Regexp
}

// Preflight runs the lightweight structure checks (port of preflight.ts).
func Preflight(fullText string, pageCount int, mode string) []Warning {
	w := []Warning{}
	lower := strings.ToLower(fullText)
	est := float64(len(utf16.Encode([]rune(fullText)))) / charsPerPage
	if pageCount < 3 && est < 2.5 {
		s := "Thesis proposals typically require 4-6 pages. Ensure your document is complete before submitting."
		if mode == "thesis" {
			s = "A thesis is expected to be a substantial document. Ensure your document is complete before submitting."
		}
		w = append(w, Warning{"short-document", "warning", "Document appears very short (fewer than 3 pages of text content)", s})
	}
	hasBib, hasCit := reBib.MatchString(lower), reCitations.MatchString(fullText)
	if !hasBib && !hasCit {
		w = append(w, Warning{"no-bibliography", "warning", "No bibliography or references section detected",
			"Academic proposals require a references section. Add a 'References' or 'Bibliography' heading with proper citations."})
	} else if !hasBib && hasCit {
		w = append(w, Warning{"no-bibliography-heading", "info", "Citations found in text but no references section heading detected",
			"Ensure your document has a clearly labeled 'References' or 'Bibliography' section."})
	}
	if !reFigures.MatchString(fullText) {
		w = append(w, Warning{"no-figures", "info", "No figures or tables detected in the document",
			"Consider adding diagrams, figures, or tables to illustrate your approach, timeline, or system architecture."})
	}
	hasNum, hasCommon := reNumHeadings.MatchString(fullText), reCommonHeads.MatchString(fullText)
	if !hasNum && !hasCommon {
		w = append(w, Warning{"no-headings", "warning", "No section headings detected in the document",
			"Structure your proposal with clear section headings (e.g., Introduction, Problem, Motivation, Objective, Schedule)."})
	}
	secs := append([]section{}, commonSections...)
	if mode == "thesis" {
		secs = append(secs, thesisSections...)
	} else {
		secs = append(secs, proposalSections...)
	}
	var missing []string
	for _, s := range secs {
		if !s.re.MatchString(fullText) {
			missing = append(missing, s.name)
		}
	}
	if len(missing) > 0 && hasCommon {
		w = append(w, Warning{"missing-sections", "info", "Potentially missing sections: " + strings.Join(missing, ", "),
			"Review the proposal guidelines to ensure all required sections are included."})
	}
	if mode == "proposal" && pageCount > 15 && est > 12 {
		w = append(w, Warning{"long-document", "info", fmt.Sprintf("Document is %d pages long, which exceeds the typical proposal length", pageCount),
			"If this is a full thesis rather than a proposal, consider selecting the 'Thesis' review mode instead."})
	} else if mode == "thesis" && pageCount < 15 && est < 12 {
		w = append(w, Warning{"short-thesis", "info", fmt.Sprintf("Document is %d pages long, which is short for a thesis", pageCount),
			"If this is a proposal rather than a full thesis, consider selecting the 'Proposal' review mode instead."})
	}
	return w
}
