package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/drhythm/ghostwriter/internal/config"
)

func testConfig(t *testing.T, baseURL string) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.BaseURL = baseURL
	cfg.APIKey = "secret-key"
	cfg.RequestTimeout = 5 * time.Second
	cfg.SiteURL = "https://example.test"
	cfg.SiteName = "ghostwriter-tests"
	return cfg
}

// newTestClient returns a client with retries disabled and no backoff sleep so
// failure paths stay fast.
func newTestClient(cfg config.Config) *Client {
	c := New(cfg)
	c.retries = 0
	c.sleep = func(context.Context, time.Duration) {}
	return c
}

func TestChatSendsAuthAndParsesUsage(t *testing.T) {
	var gotBody map[string]any
	var gotAuth, gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("body: %v", err)
		}
		io.WriteString(w, `{
			"model":"deepseek/x",
			"choices":[{"message":{"role":"assistant","content":"{\"lines\":[\"one\"]}"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":120,"completion_tokens":30,"total_cost":0.0000042}
		}`)
	}))
	defer srv.Close()

	c := newTestClient(testConfig(t, srv.URL))
	resp, err := c.Chat(context.Background(), Request{
		Model: "deepseek/x", Messages: []Message{{Role: "user", Content: "hi"}},
		MaxTokens: 100, Temperature: 0.4,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if gotContentType != "application/json" {
		t.Fatalf("content type = %q", gotContentType)
	}
	if gotBody["model"] != "deepseek/x" || gotBody["max_tokens"].(float64) != 100 {
		t.Fatalf("request body = %v", gotBody)
	}
	if _, ok := gotBody["provider"]; ok {
		t.Fatal("non-OpenRouter endpoints must not receive provider routing fields")
	}
	if resp.Content != `{"lines":["one"]}` {
		t.Fatalf("content = %q", resp.Content)
	}
	if resp.PromptTokens != 120 || resp.OutputTokens != 30 {
		t.Fatalf("usage = %d/%d", resp.PromptTokens, resp.OutputTokens)
	}
	if resp.CostUSD != 0.0000042 || resp.Estimated {
		t.Fatalf("cost = %v estimated=%v", resp.CostUSD, resp.Estimated)
	}
}

func TestOpenRouterFields(t *testing.T) {
	var body map[string]any
	var referer, title string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		referer = r.Header.Get("HTTP-Referer")
		title = r.Header.Get("X-Title")
		_ = json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	c := newTestClient(testConfig(t, srv.URL))
	c.isOpenRouter = true // pretend this local server is OpenRouter
	if _, err := c.Chat(context.Background(), Request{
		Model: "m", Messages: []Message{{Role: "user", Content: "hi"}},
		MaxTokens: 10, DisableReasoning: true, JSON: true,
	}); err != nil {
		t.Fatalf("Chat: %v", err)
	}

	provider, ok := body["provider"].(map[string]any)
	if !ok || provider["sort"] != "price" || provider["allow_fallbacks"] != true {
		t.Fatalf("provider routing = %v", body["provider"])
	}
	reasoning, ok := body["reasoning"].(map[string]any)
	if !ok || reasoning["enabled"] != false {
		t.Fatalf("reasoning = %v", body["reasoning"])
	}
	usage, ok := body["usage"].(map[string]any)
	if !ok || usage["include"] != true {
		t.Fatalf("usage accounting = %v", body["usage"])
	}
	if format, ok := body["response_format"].(map[string]any); !ok || format["type"] != "json_object" {
		t.Fatalf("response_format = %v", body["response_format"])
	}
	if referer != "https://example.test" || title != "ghostwriter-tests" {
		t.Fatalf("attribution headers = %q, %q", referer, title)
	}
}

func TestChatDropsReasoningFieldWhenProviderRefuses(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if _, ok := body["reasoning"]; ok {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"Reasoning is mandatory for this endpoint and cannot be disabled."}}`)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	c := newTestClient(testConfig(t, srv.URL))
	c.isOpenRouter = true
	req := Request{Model: "openai/gpt-oss-20b", Messages: []Message{{Role: "user", Content: "hi"}}, DisableReasoning: true}
	resp, err := c.Chat(context.Background(), req)
	if err != nil {
		t.Fatalf("Chat should recover by dropping the field: %v", err)
	}
	if resp.Content != "ok" {
		t.Fatalf("content = %q", resp.Content)
	}
	if len(bodies) != 2 {
		t.Fatalf("attempts = %d, want 2", len(bodies))
	}
	if _, ok := bodies[0]["reasoning"]; !ok {
		t.Fatal("first attempt should try the disabled reasoning field")
	}
	if _, ok := bodies[1]["reasoning"]; ok {
		t.Fatal("retry must omit the reasoning field")
	}

	// A second request to the same model must not repeat the failed attempt.
	if _, err := c.Chat(context.Background(), req); err != nil {
		t.Fatalf("second Chat: %v", err)
	}
	if len(bodies) != 3 {
		t.Fatalf("attempts = %d, want 3 (the refusal is remembered)", len(bodies))
	}
	if _, ok := bodies[2]["reasoning"]; ok {
		t.Fatal("remembered refusal should omit the field from the start")
	}
}

func TestChatStatusErrorIncludesProviderMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"message":"model not found","code":400}}`)
	}))
	defer srv.Close()

	_, err := newTestClient(testConfig(t, srv.URL)).Chat(context.Background(), Request{
		Model: "missing", Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "model not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestChatRetriesTransientFailures(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	c := newTestClient(testConfig(t, srv.URL))
	c.retries = 2
	if _, err := c.Chat(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}

func TestChatDoesNotRetryClientErrors(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"bad key"}}`)
	}))
	defer srv.Close()

	c := newTestClient(testConfig(t, srv.URL))
	c.retries = 2
	if _, err := c.Chat(context.Background(), Request{Model: "m", Messages: []Message{{Role: "user", Content: "hi"}}}); err == nil {
		t.Fatal("expected an error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestChatHandlesContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, `{"choices":[]}`)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := newTestClient(testConfig(t, srv.URL)).Chat(ctx, Request{
		Model: "m", Messages: []Message{{Role: "user", Content: "hi"}},
	}); err == nil {
		t.Fatal("expected an error for a cancelled request")
	}
}

func TestParseResponseRejectsEmptyChoices(t *testing.T) {
	if _, err := parseResponse([]byte(`{"choices":[]}`)); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := parseResponse([]byte(`not json`)); err == nil {
		t.Fatal("expected an error")
	}
}

func TestCostMathAndFormatting(t *testing.T) {
	m := config.Model{InputPricePer1MUSD: 0.03, OutputPricePer1MUSD: 0.12}
	if got := Cost(m, 1_000_000, 1_000_000); got != 0.15 {
		t.Fatalf("Cost = %v", got)
	}
	if got := WorstCaseCost(m, 1000, 500); got != 0.00009 {
		t.Fatalf("WorstCaseCost = %v", got)
	}
	cases := map[float64]string{0: "$0", 1.5: "$1.50", 0.005: "$0.005", 0.0000187: "$0.000019", 0.000001: "$0.000001"}
	for in, want := range cases {
		if got := FormatUSD(in); got != want {
			t.Fatalf("FormatUSD(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestEstimateAndPromptTokens(t *testing.T) {
	if EstimateTokens("") != 0 {
		t.Fatal("empty string should estimate to zero")
	}
	if got := EstimateTokens("abcd"); got != 1 {
		t.Fatalf("EstimateTokens = %d", got)
	}
	if got := PromptTokens([]Message{{Role: "user", Content: strings.Repeat("a", 400)}}); got < 100 {
		t.Fatalf("PromptTokens = %d, expected about 100", got)
	}
}
