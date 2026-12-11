package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// RequestTimeout matches the former 30-minute per-request timeout.
const RequestTimeout = 30 * time.Minute

// Part is one content part of a user message (text or PNG image as data URL).
type Part struct {
	Text     string
	ImageURL string
}

// Message is a chat message. Use Text for plain messages or Parts for multimodal ones.
type Message struct {
	Role  string // system, user, assistant
	Text  string
	Parts []Part
}

// Usage is the token usage reported by the API.
type Usage struct {
	InputTokens     int `json:"inputTokens"`
	OutputTokens    int `json:"outputTokens"`
	ReasoningTokens int `json:"reasoningTokens"`
}

// Chunk is one streamed piece: reasoning text, content text, or final usage.
type Chunk struct {
	Reasoning string
	Content   string
	Usage     *Usage
}

// Model is a configured LLM endpoint.
type Model struct {
	cfg        *ProviderConfig
	responses  bool
	effort     string
	sampling   map[string]any
	httpClient *http.Client
}

// Config returns the resolved provider configuration.
func (m *Model) Config() *ProviderConfig { return m.cfg }

var qwenRe = regexp.MustCompile(`(?i)qwen`)

// openWeightSampling returns the request fields per model family.
func openWeightSampling(model string) map[string]any {
	if qwenRe.MatchString(model) {
		return map[string]any{
			"temperature":          1.0,
			"top_p":                0.95,
			"reasoning_effort":     "xhigh",
			"top_k":                20,
			"min_p":                0,
			"chat_template_kwargs": map[string]any{"enable_thinking": true},
		}
	}
	return map[string]any{"temperature": 1.0, "top_p": 1.0, "reasoning_effort": "high", "top_k": 0}
}

// NewModel creates the model for a resolved provider configuration.
func NewModel(cfg *ProviderConfig, env Env, hc *http.Client) *Model {
	if hc == nil {
		hc = &http.Client{Timeout: RequestTimeout}
	}
	m := &Model{cfg: cfg, httpClient: hc}
	if cfg.Provider == "cloud" {
		m.responses = true
		m.effort = CloudReasoningEffort(cfg.Model, env)
		slog.Info("creating cloud model", "model", cfg.Model, "reasoning_effort", m.effort)
	} else {
		m.sampling = openWeightSampling(cfg.Model)
		slog.Info("creating model", "provider", cfg.Provider, "model", cfg.Model)
	}
	return m
}

// APIError is a non-2xx answer. Its message starts with the status code so the
// retry check (429, 502, ...) works like before.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%d %s", e.Status, apiErrorText(e.Body))
}

// apiErrorText keeps only the provider's error message (not the whole body)
// and caps it, so logs and stored errors do not carry long provider output.
func apiErrorText(body string) string {
	var v struct {
		Error any `json:"error"`
	}
	msg := strings.TrimSpace(body)
	if json.Unmarshal([]byte(body), &v) == nil {
		switch e := v.Error.(type) {
		case string:
			msg = e
		case map[string]any:
			if m, ok := e["message"].(string); ok {
				msg = m
			}
		}
	}
	if r := []rune(msg); len(r) > 300 {
		msg = string(r[:300]) + "…"
	}
	return msg
}

func (m *Model) endpoint(path string) string {
	u := m.cfg.BaseURL + path
	if m.cfg.AzureAPIVersion != "" {
		u += "?api-version=" + url.QueryEscape(m.cfg.AzureAPIVersion)
	}
	return u
}

func (m *Model) chatBody(msgs []Message) map[string]any {
	out := make([]map[string]any, 0, len(msgs))
	for _, msg := range msgs {
		if msg.Parts == nil {
			out = append(out, map[string]any{"role": msg.Role, "content": msg.Text})
			continue
		}
		parts := make([]map[string]any, 0, len(msg.Parts))
		for _, p := range msg.Parts {
			if p.ImageURL != "" {
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": p.ImageURL}})
			} else {
				parts = append(parts, map[string]any{"type": "text", "text": p.Text})
			}
		}
		out = append(out, map[string]any{"role": msg.Role, "content": parts})
	}
	body := map[string]any{
		"model":          m.cfg.Model,
		"messages":       out,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	for k, v := range m.sampling {
		body[k] = v
	}
	return body
}

func (m *Model) responsesBody(msgs []Message) map[string]any {
	input := make([]map[string]any, 0, len(msgs))
	for _, msg := range msgs {
		if msg.Parts == nil {
			input = append(input, map[string]any{"type": "message", "role": msg.Role, "content": msg.Text})
			continue
		}
		parts := make([]map[string]any, 0, len(msg.Parts))
		for _, p := range msg.Parts {
			if p.ImageURL != "" {
				parts = append(parts, map[string]any{"type": "input_image", "image_url": p.ImageURL, "detail": "auto"})
			} else {
				parts = append(parts, map[string]any{"type": "input_text", "text": p.Text})
			}
		}
		input = append(input, map[string]any{"type": "message", "role": msg.Role, "content": parts})
	}
	return map[string]any{
		"model":     m.cfg.Model,
		"input":     input,
		"stream":    true,
		"reasoning": map[string]any{"effort": m.effort, "summary": "auto"},
	}
}

// Stream sends the messages and calls fn for every chunk until the stream ends.
func (m *Model) Stream(ctx context.Context, msgs []Message, fn func(Chunk)) error {
	var path string
	var body map[string]any
	if m.responses {
		path, body = "/responses", m.responsesBody(msgs)
	} else {
		path, body = "/chat/completions", m.chatBody(msgs)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint(path), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+m.cfg.APIKey)
	if m.cfg.AzureAPIVersion != "" {
		req.Header.Set("api-key", m.cfg.APIKey)
	}
	resp, err := m.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("connection error: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &APIError{Status: resp.StatusCode, Body: string(data)}
	}
	if m.responses {
		return readSSE(resp.Body, parseResponsesEvent(fn))
	}
	return readSSE(resp.Body, parseChatEvent(fn))
}

// readSSE parses "event:"/"data:" blocks and calls handle(event, data) per block.
func readSSE(r io.Reader, handle func(event, data string) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var event string
	var data strings.Builder
	flush := func() error {
		if data.Len() == 0 && event == "" {
			return nil
		}
		d := data.String()
		ev := event
		event = ""
		data.Reset()
		return handle(ev, d)
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if err := flush(); err != nil {
				return err
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("stream read failed: %w", err)
	}
	return flush()
}

func parseChatEvent(fn func(Chunk)) func(string, string) error {
	return func(_ string, data string) error {
		if data == "" || data == "[DONE]" {
			return nil
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          *string `json:"content"`
					Reasoning        *string `json:"reasoning"`
					ReasoningContent *string `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens            int `json:"prompt_tokens"`
				CompletionTokens        int `json:"completion_tokens"`
				CompletionTokensDetails *struct {
					ReasoningTokens int `json:"reasoning_tokens"`
				} `json:"completion_tokens_details"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("invalid stream chunk: %w", err)
		}
		if ev.Error != nil {
			return &ProviderError{Message: ev.Error.Message}
		}
		var c Chunk
		if len(ev.Choices) > 0 {
			d := ev.Choices[0].Delta
			if d.ReasoningContent != nil {
				c.Reasoning = *d.ReasoningContent
			} else if d.Reasoning != nil {
				c.Reasoning = *d.Reasoning
			}
			if d.Content != nil {
				c.Content = *d.Content
			}
		}
		if ev.Usage != nil {
			u := &Usage{InputTokens: ev.Usage.PromptTokens, OutputTokens: ev.Usage.CompletionTokens}
			if ev.Usage.CompletionTokensDetails != nil {
				u.ReasoningTokens = ev.Usage.CompletionTokensDetails.ReasoningTokens
			}
			c.Usage = u
		}
		fn(c)
		return nil
	}
}

func parseResponsesEvent(fn func(Chunk)) func(string, string) error {
	return func(event, data string) error {
		if data == "" || data == "[DONE]" {
			return nil
		}
		var ev struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Message  string `json:"message"`
			Response *struct {
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
				Usage *struct {
					InputTokens         int `json:"input_tokens"`
					OutputTokens        int `json:"output_tokens"`
					OutputTokensDetails *struct {
						ReasoningTokens int `json:"reasoning_tokens"`
					} `json:"output_tokens_details"`
				} `json:"usage"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("invalid stream event: %w", err)
		}
		t := ev.Type
		if t == "" {
			t = event
		}
		switch t {
		case "response.reasoning_summary_text.delta":
			fn(Chunk{Reasoning: ev.Delta})
		case "response.output_text.delta":
			fn(Chunk{Content: ev.Delta})
		case "response.completed", "response.incomplete":
			if ev.Response != nil && ev.Response.Usage != nil {
				u := &Usage{InputTokens: ev.Response.Usage.InputTokens, OutputTokens: ev.Response.Usage.OutputTokens}
				if ev.Response.Usage.OutputTokensDetails != nil {
					u.ReasoningTokens = ev.Response.Usage.OutputTokensDetails.ReasoningTokens
				}
				fn(Chunk{Usage: u})
			}
		case "response.failed":
			msg := "Response failed"
			if ev.Response != nil && ev.Response.Error != nil {
				msg = ev.Response.Error.Message
			}
			return &ProviderError{Message: msg}
		case "error":
			if ev.Message == "" {
				ev.Message = "stream error"
			}
			return &ProviderError{Message: ev.Message}
		}
		return nil
	}
}
