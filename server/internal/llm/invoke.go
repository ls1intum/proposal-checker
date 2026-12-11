package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

// Phase is thinking or generating.
type Phase string

// Phases.
const (
	Thinking   Phase = "thinking"
	Generating Phase = "generating"
)

// Callbacks receive streaming progress.
type Callbacks struct {
	OnToken    func(count int, phase Phase)
	OnThinking func(text string)
}

var (
	reFenceJSON      = regexp.MustCompile("```json\\s*")
	reFence          = regexp.MustCompile("```\\s*")
	reThinkClosed    = regexp.MustCompile(`<think>[\s\S]*?</think>`)
	reThinkingClosed = regexp.MustCompile(`<thinking>[\s\S]*?</thinking>`)
	reThinkOpen      = regexp.MustCompile(`<think>[\s\S]*`)
	reThinkingOpen   = regexp.MustCompile(`<thinking>[\s\S]*`)
)

func stripThink(s string) string {
	s = reThinkClosed.ReplaceAllString(s, "")
	s = reThinkingClosed.ReplaceAllString(s, "")
	s = reThinkOpen.ReplaceAllString(s, "")
	s = reThinkingOpen.ReplaceAllString(s, "")
	return s
}

// extractJSON mirrors tryParseJson's cleanup: drop fences and think blocks, cut to the outer braces.
func extractJSON(text string) string {
	c := reFenceJSON.ReplaceAllString(text, "")
	c = reFence.ReplaceAllString(c, "")
	c = strings.TrimSpace(stripThink(c))
	first, last := strings.Index(c, "{"), strings.LastIndex(c, "}")
	if first != -1 && last != -1 && last > first {
		c = c[first : last+1]
	}
	return c
}

func parseWith[T any](text string, validate func(any) (T, error)) (T, error) {
	var zero T
	x, err := decodeLoose(extractJSON(text))
	if err != nil {
		return zero, err
	}
	return validate(x)
}

// appendInstructions adds the JSON instructions to the last plain user message,
// or as a new user message (multimodal last message), like before.
func appendInstructions(msgs []Message, instr string) []Message {
	out := append([]Message(nil), msgs...)
	last := out[len(out)-1]
	if last.Role == "user" && last.Parts == nil {
		out[len(out)-1] = Message{Role: "user", Text: last.Text + instr}
	} else {
		out = append(out, Message{Role: "user", Text: instr})
	}
	return out
}

// streamCollect streams one call and returns the content text and usage, with
// the same phase detection as the former streamCollect.
func streamCollect(ctx context.Context, m *Model, msgs []Message, cb Callbacks) (string, *Usage, error) {
	var full, thinking strings.Builder
	tokens := 0
	seenContent := false
	var usage *Usage
	err := m.Stream(ctx, msgs, func(c Chunk) {
		if c.Reasoning != "" {
			thinking.WriteString(c.Reasoning)
			if cb.OnThinking != nil {
				cb.OnThinking(thinking.String())
			}
			tokens++
			if cb.OnToken != nil {
				cb.OnToken(tokens, Thinking)
			}
		}
		full.WriteString(c.Content)
		if c.Content != "" {
			tokens++
		}
		if !seenContent && c.Content != "" {
			ft := full.String()
			switch {
			case strings.Contains(ft, "<think>") && !strings.Contains(ft, "</think>"):
				if cb.OnThinking != nil && thinking.Len() == 0 {
					if cl := strings.TrimSpace(strings.ReplaceAll(ft, "<think>", "")); cl != "" {
						cb.OnThinking(cl)
					}
				}
			case strings.Contains(ft, "</think>"):
				end := strings.Index(ft, "</think>")
				if strings.TrimSpace(ft[end+len("</think>"):]) != "" {
					seenContent = true
				}
				if cb.OnThinking != nil && thinking.Len() == 0 {
					start := strings.Index(ft, "<think>") + len("<think>")
					if start <= end {
						if cl := strings.TrimSpace(ft[start:end]); cl != "" {
							cb.OnThinking(cl)
						}
					}
				}
			default:
				seenContent = true
			}
		}
		phase := Thinking
		if seenContent {
			phase = Generating
		}
		if cb.OnToken != nil {
			cb.OnToken(tokens, phase)
		}
		if c.Usage != nil {
			usage = c.Usage
		}
	})
	return full.String(), usage, err
}

// StructuredInvoke runs the prompt-based JSON strategy (attempt 2) and one fix
// retry (attempt 3). Native structured output (attempt 1) was never used by the
// configured providers, so it is not ported.
func StructuredInvoke[T any](ctx context.Context, m *Model, msgs []Message, instructions string, validate func(any) (T, error), cb Callbacks) (T, *Usage, error) {
	var zero T
	augmented := appendInstructions(msgs, instructions)
	text, usage, err := streamCollect(ctx, m, augmented, cb)
	if err != nil {
		return zero, nil, err
	}
	data, perr := parseWith(text, validate)
	if perr == nil {
		return data, usage, nil
	}
	// Log only the kind of problem: model output may quote the document.
	var ve *ValidationError
	if errors.As(perr, &ve) {
		slog.Info("JSON validation failed, retrying with fix prompt", "issues", ve.LogSummary(), "output_bytes", len(text))
	} else {
		slog.Info("JSON parse failed, retrying with fix prompt", "output_bytes", len(text))
	}
	retry := append(append([]Message(nil), augmented...),
		Message{Role: "assistant", Text: strings.TrimSpace(stripThink(text))},
		Message{Role: "user", Text: fmt.Sprintf("The JSON you provided was invalid. Error: %s\n\nPlease output ONLY valid JSON matching the schema. No markdown fences, no extra text.", perr.Error())},
	)
	text2, usage2, err := streamCollect(ctx, m, retry, cb)
	if err != nil {
		return zero, nil, err
	}
	data, perr = parseWith(text2, validate)
	if perr != nil {
		return zero, nil, fmt.Errorf("Failed to get valid structured output after retry: %s", perr.Error())
	}
	switch {
	case usage != nil && usage2 != nil:
		return data, &Usage{usage.InputTokens + usage2.InputTokens, usage.OutputTokens + usage2.OutputTokens, usage.ReasoningTokens + usage2.ReasoningTokens}, nil
	case usage2 != nil:
		return data, usage2, nil
	default:
		return data, usage, nil
	}
}
