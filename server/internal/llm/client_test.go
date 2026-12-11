package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeServer records requests and answers each with the next scripted SSE body.
type fakeServer struct {
	mu       sync.Mutex
	requests []recorded
	bodies   []string
	status   int
}

type recorded struct {
	Path, Query, Auth, APIKey string
	Body                      map[string]any
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.requests = append(f.requests, recorded{r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("api-key"), body})
	i := len(f.requests) - 1
	f.mu.Unlock()
	if f.status != 0 {
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, f.bodies[i%len(f.bodies)])
}

func chatSSE(reasoning []string, content string, usage bool) string {
	var b strings.Builder
	for _, r := range reasoning {
		fmt.Fprintf(&b, "data: {\"choices\":[{\"delta\":{\"reasoning\":%q}}]}\n\n", r)
	}
	// Content arrives in two pieces to check that chunks are joined.
	half := len(content) / 2
	for _, c := range []string{content[:half], content[half:]} {
		fmt.Fprintf(&b, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", c)
	}
	if usage {
		b.WriteString("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":40,\"completion_tokens_details\":{\"reasoning_tokens\":25}}}\n\n")
	}
	b.WriteString(": keep-alive comment\n\ndata: [DONE]\n\n")
	return b.String()
}

func TestChatCompletionsStream(t *testing.T) {
	f := &fakeServer{bodies: []string{chatSSE([]string{"think ", "more"}, "hello world", true)}}
	srv := httptest.NewServer(f)
	defer srv.Close()

	m := NewModel(&ProviderConfig{Provider: "logos-local", APIKey: "k1", BaseURL: srv.URL, Model: "Qwen/Qwen3.8-27B"}, Env{}, nil)
	var reasoning, content strings.Builder
	var usage *Usage
	err := m.Stream(context.Background(), []Message{
		{Role: "system", Text: "sys"},
		{Role: "user", Parts: []Part{{Text: "look"}, {ImageURL: "data:image/png;base64,AAAA"}}},
	}, func(c Chunk) {
		reasoning.WriteString(c.Reasoning)
		content.WriteString(c.Content)
		if c.Usage != nil {
			usage = c.Usage
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if reasoning.String() != "think more" || content.String() != "hello world" {
		t.Fatalf("reasoning %q content %q", reasoning.String(), content.String())
	}
	if usage == nil || usage.InputTokens != 100 || usage.OutputTokens != 40 || usage.ReasoningTokens != 25 {
		t.Fatalf("usage = %+v", usage)
	}
	req := f.requests[0]
	if req.Path != "/chat/completions" || req.Auth != "Bearer k1" || req.APIKey != "" || req.Query != "" {
		t.Fatalf("request = %+v", req)
	}
	if req.Body["model"] != "Qwen/Qwen3.8-27B" || req.Body["stream"] != true || req.Body["top_k"] != float64(20) {
		t.Fatalf("body = %v", req.Body)
	}
	kw, _ := req.Body["chat_template_kwargs"].(map[string]any)
	if kw["enable_thinking"] != true {
		t.Fatalf("qwen thinking mode not set: %v", req.Body)
	}
	msgs := req.Body["messages"].([]any)
	parts := msgs[1].(map[string]any)["content"].([]any)
	img := parts[1].(map[string]any)
	if img["type"] != "image_url" || img["image_url"].(map[string]any)["url"] != "data:image/png;base64,AAAA" {
		t.Fatalf("image part = %v", img)
	}
}

func TestReasoningContentField(t *testing.T) {
	body := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"rc\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n"
	f := &fakeServer{bodies: []string{body}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	m := NewModel(&ProviderConfig{Provider: "morpheus", APIKey: "k", BaseURL: srv.URL, Model: "gpt-oss-120b"}, Env{}, nil)
	var r strings.Builder
	if err := m.Stream(context.Background(), []Message{{Role: "user", Text: "hi"}}, func(c Chunk) { r.WriteString(c.Reasoning) }); err != nil {
		t.Fatal(err)
	}
	if r.String() != "rc" {
		t.Fatalf("reasoning = %q", r.String())
	}
	if f.requests[0].Body["reasoning_effort"] != "high" || f.requests[0].Body["chat_template_kwargs"] != nil {
		t.Fatalf("gpt-oss sampling = %v", f.requests[0].Body)
	}
}

func responsesSSE(summary, output string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":%q}\n\n", summary)
	fmt.Fprintf(&b, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", output)
	b.WriteString("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":9,\"output_tokens_details\":{\"reasoning_tokens\":3}}}}\n\n")
	return b.String()
}

func TestResponsesAPIAzure(t *testing.T) {
	f := &fakeServer{bodies: []string{responsesSSE("plan", "{}")}}
	srv := httptest.NewServer(f)
	defer srv.Close()

	cfg := &ProviderConfig{Provider: "cloud", APIKey: "az", BaseURL: srv.URL + "/openai/v1", AzureAPIVersion: "preview", Model: "gpt-6-luna"}
	m := NewModel(cfg, Env{}, nil)
	var reasoning, content strings.Builder
	var usage *Usage
	err := m.Stream(context.Background(), []Message{{Role: "user", Parts: []Part{{Text: "t"}, {ImageURL: "data:image/png;base64,BBBB"}}}}, func(c Chunk) {
		reasoning.WriteString(c.Reasoning)
		content.WriteString(c.Content)
		if c.Usage != nil {
			usage = c.Usage
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if reasoning.String() != "plan" || content.String() != "{}" {
		t.Fatalf("reasoning %q content %q", reasoning.String(), content.String())
	}
	if usage == nil || usage.InputTokens != 7 || usage.OutputTokens != 9 || usage.ReasoningTokens != 3 {
		t.Fatalf("usage = %+v", usage)
	}
	req := f.requests[0]
	if req.Path != "/openai/v1/responses" || req.Query != "api-version=preview" || req.APIKey != "az" || req.Auth != "Bearer az" {
		t.Fatalf("request = %+v", req)
	}
	r, _ := req.Body["reasoning"].(map[string]any)
	if r["summary"] != "auto" || r["effort"] == "" || r["effort"] == nil {
		t.Fatalf("reasoning field = %v", req.Body["reasoning"])
	}
	input := req.Body["input"].([]any)
	parts := input[0].(map[string]any)["content"].([]any)
	if parts[0].(map[string]any)["type"] != "input_text" || parts[1].(map[string]any)["type"] != "input_image" {
		t.Fatalf("input parts = %v", parts)
	}
}

func TestResponsesFailedEvent(t *testing.T) {
	body := "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"message\":\"content filter\"}}}\n\n"
	f := &fakeServer{bodies: []string{body}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	m := NewModel(&ProviderConfig{Provider: "cloud", APIKey: "k", BaseURL: srv.URL, Model: "gpt-6-luna"}, Env{}, nil)
	err := m.Stream(context.Background(), []Message{{Role: "user", Text: "x"}}, func(Chunk) {})
	if err == nil || err.Error() != "content filter" {
		t.Fatalf("err = %v", err)
	}
	if f.requests[0].Query != "" || f.requests[0].APIKey != "" {
		t.Fatalf("non-Azure request has Azure fields: %+v", f.requests[0])
	}
}

func TestAPIErrorStartsWithStatus(t *testing.T) {
	f := &fakeServer{status: 429}
	srv := httptest.NewServer(f)
	defer srv.Close()
	m := NewModel(&ProviderConfig{Provider: "logos-local", APIKey: "k", BaseURL: srv.URL, Model: "m"}, Env{}, nil)
	err := m.Stream(context.Background(), []Message{{Role: "user", Text: "x"}}, func(Chunk) {})
	if err == nil || !strings.HasPrefix(err.Error(), "429 ") {
		t.Fatalf("err = %v", err)
	}
}

func TestStructuredInvokeFixRetry(t *testing.T) {
	bad := `<think>hidden</think>{"findings": [{"severity": "fatal", "category": "writing", "title": "t", "description": "d", "locations": []}]}`
	good := "```json\n{\"findings\": [{\"severity\": \"minor\", \"category\": \"writing\", \"title\": \"t\", \"description\": \"d\", \"locations\": [{\"page\": 1, \"section\": null, \"quote\": \"q\"}], \"extra\": 1}]}\n```"
	f := &fakeServer{bodies: []string{chatSSE(nil, bad, true), chatSSE(nil, good, true)}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	m := NewModel(&ProviderConfig{Provider: "logos-local", APIKey: "k", BaseURL: srv.URL, Model: "m"}, Env{}, nil)

	out, usage, err := StructuredInvoke(context.Background(), m, []Message{{Role: "user", Text: "review"}}, "\nJSON please", ValidateCheckOutput, Callbacks{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(f.requests))
	}
	if len(out.Findings) != 1 || out.Findings[0].Severity != "minor" || *out.Findings[0].Locations[0].Page != 1 {
		t.Fatalf("out = %+v", out)
	}
	if usage == nil {
		t.Fatal("no usage")
	}
	msgs := f.requests[1].Body["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("retry messages = %d, want 3", len(msgs))
	}
	first := msgs[0].(map[string]any)["content"].(string)
	assistant := msgs[1].(map[string]any)["content"].(string)
	fix := msgs[2].(map[string]any)["content"].(string)
	if first != "review\nJSON please" {
		t.Fatalf("instructions not appended: %q", first)
	}
	if strings.Contains(assistant, "<think>") {
		t.Fatalf("think block sent back: %q", assistant)
	}
	if !strings.HasPrefix(fix, "The JSON you provided was invalid. Error: ") || !strings.Contains(fix, "severity") {
		t.Fatalf("fix prompt = %q", fix)
	}
}

func TestStructuredInvokeGivesUpAfterRetry(t *testing.T) {
	f := &fakeServer{bodies: []string{chatSSE(nil, "not json at all", false)}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	m := NewModel(&ProviderConfig{Provider: "logos-local", APIKey: "k", BaseURL: srv.URL, Model: "m"}, Env{}, nil)
	_, _, err := StructuredInvoke(context.Background(), m, []Message{{Role: "user", Text: "x"}}, "", ValidateCheckOutput, Callbacks{})
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(f.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(f.requests))
	}
}
