package llm

import (
	"embed"
	"regexp"
	"strings"
)

//go:embed prompts guidelines
var promptFS embed.FS

func mustRead(name string) string {
	b, err := promptFS.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// GroupMeta is a check group id and label.
type GroupMeta struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// GroupLabels holds the labels of all check groups.
var GroupLabels = map[string]string{
	"structure":                     "Structure & Completeness",
	"problem-motivation-objectives": "Problem & Motivation & Objectives",
	"bibliography":                  "Bibliography & Citations",
	"figures":                       "Figures & Diagrams",
	"writing-style":                 "Writing Style",
	"writing-structure":             "Paragraph Structure",
	"writing-formatting":            "Formatting & Terminology",
	"ai-transparency":               "AI Transparency Statement",
	"schedule":                      "Schedule Quality",
	"related-work":                  "Related Work",
	"methodology":                   "Methodology",
	"evaluation":                    "Evaluation",
}

var proposalGroups = []string{"structure", "problem-motivation-objectives", "bibliography", "figures",
	"writing-style", "writing-structure", "writing-formatting", "ai-transparency", "schedule"}

var thesisGroups = []string{"structure", "problem-motivation-objectives", "bibliography", "figures",
	"writing-style", "writing-structure", "writing-formatting", "ai-transparency",
	"related-work", "methodology", "evaluation"}

// CheckGroups returns the group ids of a review mode in canonical order.
func CheckGroups(mode string) []string {
	if mode == "thesis" {
		return append([]string(nil), thesisGroups...)
	}
	return append([]string(nil), proposalGroups...)
}

// GroupCategories maps check groups to the finding categories they cover.
var GroupCategories = map[string][]string{
	"structure":                     {"structure", "completeness"},
	"problem-motivation-objectives": {"logic", "completeness"},
	"bibliography":                  {"citation"},
	"figures":                       {"figures"},
	"writing-style":                 {"writing"},
	"writing-structure":             {"writing", "structure"},
	"writing-formatting":            {"formatting"},
	"ai-transparency":               {"completeness", "other"},
	"schedule":                      {"completeness", "other"},
	"related-work":                  {"citation", "completeness"},
	"methodology":                   {"methodology"},
	"evaluation":                    {"methodology", "completeness"},
}

var guidelineMapping = map[string][]string{
	"structure":                     {"proposal"},
	"problem-motivation-objectives": {"proposal"},
	"bibliography":                  {"proposal", "scientificWriting"},
	"figures":                       {"proposal", "scientificWriting"},
	"writing-style":                 {"scientificWriting"},
	"writing-structure":             {"scientificWriting"},
	"writing-formatting":            {"scientificWriting"},
	"ai-transparency":               {"aiTransparency"},
	"schedule":                      {"proposal"},
	"related-work":                  {"scientificWriting"},
	"methodology":                   {"scientificWriting"},
	"evaluation":                    {"scientificWriting"},
}

var guidelineLabels = map[string]string{
	"proposal":          "Proposal Guidelines",
	"scientificWriting": "Scientific Writing Guidelines",
	"aiTransparency":    "AI Transparency Guidelines",
}

var guidelineFiles = map[string]string{
	"proposal":          "guidelines/proposal.md",
	"scientificWriting": "guidelines/scientific-writing.md",
	"aiTransparency":    "guidelines/ai-transparency.md",
}

// Guideline returns an embedded guideline file by name (proposal.md, ...).
func Guideline(file string) (string, bool) {
	b, err := promptFS.ReadFile("guidelines/" + file)
	return string(b), err == nil
}

func basePrompt(mode, group string) string {
	if mode == "thesis" {
		if b, err := promptFS.ReadFile("prompts/thesis/" + group + ".md"); err == nil {
			return string(b)
		}
	}
	return mustRead("prompts/proposal/" + group + ".md")
}

// CheckGroupPrompts builds the system prompts with guideline reference material.
func CheckGroupPrompts(mode string) map[string]string {
	out := map[string]string{}
	for _, g := range CheckGroups(mode) {
		base := basePrompt(mode, g)
		keys := guidelineMapping[g]
		if len(keys) == 0 {
			out[g] = base
			continue
		}
		sections := make([]string, 0, len(keys))
		for _, k := range keys {
			sections = append(sections, "### "+guidelineLabels[k]+"\n\n"+mustRead(guidelineFiles[k]))
		}
		out[g] = base + "\n\n---\n\n## Reference Guidelines\n\nThe following are the official guidelines from the research group. Use them as additional context to inform your review, but keep your evaluation focused on the specific rules listed above.\n\n" + strings.Join(sections, "\n\n")
	}
	return out
}

// CheckJSONInstructions and MergeJSONInstructions are the schema instructions appended to prompts.
var (
	CheckJSONInstructions = mustRead("prompts/json-check.txt")
	MergeJSONInstructions = mustRead("prompts/json-merge.txt")
)

func mergerSystemPrompt(mode string) string {
	if mode == "thesis" {
		return mustRead("prompts/merger-thesis.txt")
	}
	return mustRead("prompts/merger-proposal.txt")
}

var categoryRules = []struct {
	re  *regexp.Regexp
	cat string
}{
	{regexp.MustCompile(`(?i)format|terminol|title\s*case|heading`), "formatting"},
	{regexp.MustCompile(`(?i)structur|section|length|missing`), "structure"},
	{regexp.MustCompile(`(?i)citat|bibliograph|reference|footnote`), "citation"},
	{regexp.MustCompile(`(?i)method|approach|design`), "methodology"},
	{regexp.MustCompile(`(?i)writ|style|voice|grammar|paragraph|contraction|filler|sentence`), "writing"},
	{regexp.MustCompile(`(?i)figur|diagram|image|caption|uml`), "figures"},
	{regexp.MustCompile(`(?i)logic|argument|reasoning|coherence`), "logic"},
	{regexp.MustCompile(`(?i)complet|missing|absent|lack|schedul|transparen`), "completeness"},
}

// NormalizeCategory maps a free-form category to a known one ("other" as fallback).
func NormalizeCategory(raw string) string {
	if raw == "" {
		return "other"
	}
	lower := strings.TrimSpace(strings.ToLower(raw))
	for _, c := range FindingCategories {
		if c == lower {
			return c
		}
	}
	for _, r := range categoryRules {
		if r.re.MatchString(lower) {
			return r.cat
		}
	}
	return "other"
}
