// Package llm speaks the OpenAI-compatible chat completions protocol to the
// endpoint configured in ~/.ghostwriterconf.
//
// It adds three things the raw API does not guarantee: OpenRouter attribution
// and provider-routing fields, a worst-case cost estimate that is checked
// before the request leaves the machine, and a single normalised response that
// carries token usage so the ledger can record what was actually spent.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drhythm/ghostwriter/internal/config"
)

// Message is one chat turn. Roles are "system", "user", and "assistant".
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request describes one completion. Model and prices are resolved by the caller
// from the tier it selected, so the client itself is tier-agnostic.
type Request struct {
	Model       string
	Messages    []Message
	MaxTokens   int
	Temperature float64
	// JSON asks the provider to constrain the reply to a JSON object. Providers
	// that ignore it still work because responses are parsed leniently.
	JSON bool
	// DisableReasoning asks OpenRouter to suppress reasoning tokens.
	DisableReasoning bool
}

// Response is a completed completion plus what it cost.
type Response struct {
	Content      string
	Model        string
	PromptTokens int
	OutputTokens int
	// CostUSD is the provider-reported cost when available, otherwise the
	// configured-price estimate. Estimated records which one it is.
	CostUSD   float64
	Estimated bool
}

// Client is safe for concurrent use.
type Client struct {
	cfg    config.Config
	http   *http.Client
	origin string
	// isOpenRouter enables OpenRouter-only request fields and attribution
	// headers. Tests override it against a local server.
	isOpenRouter bool
	// retries counts additional attempts for transient status codes. Tests set
	// it to zero to keep failures fast.
	retries int
	// sleep lets tests skip the backoff.
	sleep func(context.Context, time.Duration)

	mu sync.Mutex
	// reasoningBlocked records models that reject a disabled reasoning field.
	// Providers differ on this; remembering the refusal avoids paying for the
	// same 400 on every subsequent section.
	reasoningBlocked map[string]bool
}

// New returns a client bound to the configured endpoint.
func New(cfg config.Config) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 4
	return &Client{
		cfg:          cfg,
		http:         &http.Client{Timeout: cfg.RequestTimeout, Transport: transport},
		origin:       strings.TrimRight(cfg.BaseURL, "/"),
		isOpenRouter: strings.Contains(cfg.BaseURL, "openrouter.ai"),
		retries:      2,
		sleep:        sleepCtx,
	}
}

// EstimateTokens approximates a token count from character length. It is
// deliberately conservative (four characters per token) because it feeds the
// pre-flight budget check, where under-estimating costs money.
func EstimateTokens(s string) int {
	if s == "" {
		return 0
	}
	n := len([]rune(s)) / 4
	if n < 1 {
		n = 1
	}
	return n
}

// Cost converts token counts into dollars using a tier's configured prices.
func Cost(m config.Model, promptTokens, outputTokens int) float64 {
	return float64(promptTokens)/1e6*m.InputPricePer1MUSD +
		float64(outputTokens)/1e6*m.OutputPricePer1MUSD
}

// WorstCaseCost is the cost of a request that uses all its allowed output
// tokens. Caps are enforced against this number, not the observed usage, so a
// provider that ignores max_tokens cannot overspend silently.
func WorstCaseCost(m config.Model, promptTokens, maxOutputTokens int) float64 {
	return Cost(m, promptTokens, maxOutputTokens)
}

// PromptTokens sums the estimate over a message list, including per-message
// role and formatting overhead.
func PromptTokens(msgs []Message) int {
	total := 0
	for _, m := range msgs {
		total += EstimateTokens(m.Content) + EstimateTokens(m.Role) + 4
	}
	return total
}

// APIError is a non-2xx provider response. It carries the status code so that
// callers can react to a specific class of refusal without matching strings.
type APIError struct {
	Status  int
	Message string
}

// Error renders the provider's own message, which is usually actionable.
func (e *APIError) Error() string {
	return fmt.Sprintf("provider returned %d: %s", e.Status, e.Message)
}

// Chat sends the request and returns the reply. Non-2xx responses and provider
// error objects become errors; transient status codes are retried.
//
// A provider that refuses a disabled reasoning field costs one extra round trip
// the first time and none afterwards: the model is remembered in the client.
func (c *Client) Chat(ctx context.Context, req Request) (*Response, error) {
	disable := req.DisableReasoning && !c.reasoningBlockedFor(req.Model)
	body, err := c.marshal(req, disable)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt <= c.retries; attempt++ {
		if attempt > 0 {
			c.sleep(ctx, time.Duration(attempt)*time.Second)
		}
		resp, status, retry, err := c.do(ctx, body)
		if err == nil {
			return resp, nil
		}
		if disable && isReasoningRefusal(status, err) {
			c.markReasoningBlocked(req.Model)
			disable = false
			if body, err = c.marshal(req, false); err != nil {
				return nil, err
			}
			// Do not consume the transient-retry budget on this exchange.
			attempt--
			continue
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return nil, lastErr
}

// marshal builds the JSON body, adding OpenRouter fields only when the endpoint
// is OpenRouter. Unknown fields make stricter self-hosted servers reject the
// request, so they are not sent unconditionally.
func (c *Client) marshal(req Request, disableReasoning bool) ([]byte, error) {
	payload := map[string]any{
		"model":       req.Model,
		"messages":    req.Messages,
		"max_tokens":  req.MaxTokens,
		"temperature": req.Temperature,
		"stream":      false,
	}
	if req.JSON {
		payload["response_format"] = map[string]any{"type": "json_object"}
	}
	if c.openRouter() {
		if c.cfg.ProviderSort != "" {
			payload["provider"] = map[string]any{
				"sort":            c.cfg.ProviderSort,
				"allow_fallbacks": true,
			}
		}
		if disableReasoning {
			payload["reasoning"] = map[string]any{"enabled": false}
		}
		// Ask OpenRouter to return the real cost in the usage block so the
		// ledger records what was billed rather than what we predicted.
		payload["usage"] = map[string]any{"include": true}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	return body, nil
}

func (c *Client) openRouter() bool { return c.isOpenRouter }

func (c *Client) reasoningBlockedFor(model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reasoningBlocked[model]
}

func (c *Client) markReasoningBlocked(model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reasoningBlocked == nil {
		c.reasoningBlocked = map[string]bool{}
	}
	c.reasoningBlocked[model] = true
}

// isReasoningRefusal reports whether the provider rejected the request because
// the reasoning field cannot be disabled on this model.
func isReasoningRefusal(status int, err error) bool {
	if status != http.StatusBadRequest {
		return false
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return strings.Contains(strings.ToLower(apiErr.Message), "reasoning")
}

// do performs one HTTP round trip. retry reports whether the failure looks
// transient.
func (c *Client) do(ctx context.Context, body []byte) (resp *Response, status int, retry bool, err error) {
	url := c.origin + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, false, fmt.Errorf("build request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	httpReq.Header.Set("Accept", "application/json")
	if c.openRouter() {
		if c.cfg.SiteURL != "" {
			httpReq.Header.Set("HTTP-Referer", c.cfg.SiteURL)
		}
		if c.cfg.SiteName != "" {
			httpReq.Header.Set("X-Title", c.cfg.SiteName)
		}
	}

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		// A timeout or a refused connection is worth one more try; a cancelled
		// context is not.
		if ctx.Err() != nil {
			return nil, 0, false, fmt.Errorf("request cancelled: %w", ctx.Err())
		}
		return nil, 0, true, fmt.Errorf("call %s: %w", url, err)
	}
	defer httpResp.Body.Close()

	// Cap the read: a misbehaving provider must not be able to exhaust memory.
	raw, err := io.ReadAll(io.LimitReader(httpResp.Body, 8<<20))
	if err != nil {
		return nil, httpResp.StatusCode, true, fmt.Errorf("read response: %w", err)
	}

	if httpResp.StatusCode < 200 || httpResp.StatusCode > 299 {
		retry = isTransient(httpResp.StatusCode)
		return nil, httpResp.StatusCode, retry, statusError(httpResp.StatusCode, raw)
	}

	out, err := parseResponse(raw)
	if err != nil {
		return nil, httpResp.StatusCode, false, err
	}
	return out, httpResp.StatusCode, false, nil
}

// apiResponse mirrors only the fields ghostwriter reads. Everything else in the
// provider payload is ignored so that schema additions do not break the client.
type apiResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int     `json:"prompt_tokens"`
		CompletionTokens int     `json:"completion_tokens"`
		TotalCost        float64 `json:"total_cost"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
	} `json:"error"`
}

func parseResponse(raw []byte) (*Response, error) {
	var apiResp apiResponse
	if err := json.Unmarshal(raw, &apiResp); err != nil {
		return nil, fmt.Errorf("parse response: %w (body: %s)", err, snippet(raw))
	}
	if apiResp.Error != nil {
		return nil, fmt.Errorf("provider error: %s", apiResp.Error.Message)
	}
	if len(apiResp.Choices) == 0 {
		return nil, fmt.Errorf("provider returned no choices (body: %s)", snippet(raw))
	}
	out := &Response{
		Content:      apiResp.Choices[0].Message.Content,
		Model:        apiResp.Model,
		PromptTokens: apiResp.Usage.PromptTokens,
		OutputTokens: apiResp.Usage.CompletionTokens,
	}
	if apiResp.Usage.TotalCost > 0 {
		out.CostUSD = apiResp.Usage.TotalCost
	} else {
		out.Estimated = true
	}
	return out, nil
}

func statusError(code int, raw []byte) error {
	var apiResp apiResponse
	if json.Unmarshal(raw, &apiResp) == nil && apiResp.Error != nil && apiResp.Error.Message != "" {
		return &APIError{Status: code, Message: apiResp.Error.Message}
	}
	return &APIError{Status: code, Message: snippet(raw)}
}

func isTransient(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func snippet(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// FormatUSD renders a cost with enough precision that a single draft never
// displays as "$0.00". Very small amounts are shown in cents-like form.
func FormatUSD(v float64) string {
	if v == 0 {
		return "$0"
	}
	if math.Abs(v) >= 0.01 {
		return fmt.Sprintf("$%.2f", v)
	}
	s := strconv.FormatFloat(v, 'f', 6, 64)
	s = strings.TrimRight(s, "0")
	if strings.HasSuffix(s, ".") {
		s += "00"
	}
	return "$" + s
}
