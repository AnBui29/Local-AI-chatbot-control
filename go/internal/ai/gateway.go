// Package ai provides the in-process AI brain. This file owns the OpenAI
// Responses API gateway: the actual HTTP call to a provider, provider failover
// in priority order, per-provider circuit breaker and retry/backoff. It is the
// Go port of shared/ai_gateway.py (FailoverOpenAI._create_response).
package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Provider is one configured, enabled provider for a call. It is a plain value
// so this package does not import the providers registry (which imports ai).
type Provider struct {
	Priority int
	Name     string
	BaseURL  string
	APIKey   string
	Model    string
	Builtin  bool
}

// ResponsesRequest is the subset of the OpenAI Responses API the bots use.
// Model is normally empty: the gateway stamps each provider's configured model.
type ResponsesRequest struct {
	Model            string
	Instructions     string
	Input            any
	MaxOutputTokens  int
	Reasoning        map[string]any
	Text             map[string]any
	Tools            []map[string]any
	ToolChoice       any
	Store            *bool
	SafetyIdentifier string
	Include          []string
}

// ResponsesResult is the parsed, non-secret outcome of one successful call.
type ResponsesResult struct {
	Status       string
	OutputText   string
	Output       []map[string]any
	Model        string
	Priority     int
	ProviderName string
}

const (
	circuitAuthCooldownSeconds       = 300.0
	circuitTransientCooldownSeconds  = 60.0
	circuitOtherCooldownSeconds      = 30.0
	circuitMaxCooldownSeconds        = 300.0
	circuitTransientThreshold        = 1
	maxAttempts                      = 3
	rateLimitMaxWaitSeconds          = 60.0
	defaultModel                     = "gpt-5.6-luna"
)

var backoffSeconds = []float64{1.0, 3.0, 8.0}

type circuitState struct {
	failures     int
	openedUntil  time.Time
	halfOpen     bool
	lastAuth     bool
	lastCooldown time.Duration
}

// Gateway calls OpenAI-compatible providers with failover and circuit breaking.
type Gateway struct {
	HTTP     *http.Client
	mu       sync.Mutex
	circuits map[string]*circuitState
}

// NewGateway builds the gateway with a shared transport tuned for many
// concurrent calls to the same provider endpoints. The default transport keeps
// only 2 idle connections per host, so bursts from several bots tear down and
// re-handshake TLS constantly — a steady source of latency and spurious
// "connection" failures.
func NewGateway() *Gateway {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 100
	transport.MaxIdleConnsPerHost = 16
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 15 * time.Second
	return &Gateway{
		HTTP:     &http.Client{Timeout: 240 * time.Second, Transport: transport},
		circuits: map[string]*circuitState{},
	}
}

// providerKey identifies a provider by non-secret routing properties plus a
// credential fingerprint, so a saved config or changed key resets its circuit.
func providerKey(revision string, p Provider) string {
	return fmt.Sprintf("%s|%d|%s|%s", revision, p.Priority, p.BaseURL, credentialFingerprint(p.APIKey))
}

func credentialFingerprint(value string) string {
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])[:16]
}

type providerFailure struct {
	code        string
	status      int
	retryable   bool
	auth        bool
	rateLimited bool
	badRequest  bool
	retryAfter  *float64
}

func classifyProviderFailure(status int, errName string, retryAfter *float64) providerFailure {
	auth := status == 401 || status == 403 ||
		strings.Contains(errName, "authentication") || strings.Contains(errName, "permission") ||
		strings.Contains(errName, "unauthorized")
	rateLimited := status == 429 || strings.Contains(errName, "ratelimit") || strings.Contains(errName, "rate_limit")
	retryable := status == 408 || status == 409 || status == 425 || status == 429 || status >= 500 ||
		strings.Contains(errName, "timeout") || strings.Contains(errName, "connection") ||
		strings.Contains(errName, "rate") || strings.Contains(errName, "tempor")
	code := "provider_unavailable"
	switch {
	case auth:
		code = "auth_failed"
	case rateLimited:
		code = "rate_limited"
	case retryable:
		code = "transient"
	case status == 400 || status == 422:
		code = "bad_request"
	case status >= 100 && status <= 599:
		code = "provider_error"
	}
	if status < 100 || status > 599 {
		status = 0
	}
	return providerFailure{
		code:        code,
		status:      status,
		retryable:   retryable,
		auth:        auth,
		rateLimited: rateLimited,
		badRequest:  status == 400 || status == 422,
		retryAfter:  retryAfter,
	}
}

// circuitAllows reports whether the circuit is callable, marking it half-open.
func (g *Gateway) circuitAllows(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.circuits[key]
	if state == nil {
		return true
	}
	if time.Now().Before(state.openedUntil) {
		return false
	}
	if state.halfOpen {
		return false
	}
	state.halfOpen = true
	return true
}

func (g *Gateway) circuitSuccess(key string) {
	g.mu.Lock()
	delete(g.circuits, key)
	g.mu.Unlock()
}

func (g *Gateway) circuitFailure(key string, failure providerFailure) {
	g.mu.Lock()
	defer g.mu.Unlock()
	state := g.circuits[key]
	if state == nil {
		state = &circuitState{}
		g.circuits[key] = state
	}
	state.failures++
	state.lastAuth = failure.auth
	threshold := circuitTransientThreshold
	if failure.auth {
		threshold = 1
	}
	if state.halfOpen || state.failures >= threshold {
		cooldown := circuitOtherCooldownSeconds
		if failure.auth {
			cooldown = circuitAuthCooldownSeconds
		} else if failure.retryable {
			cooldown = circuitTransientCooldownSeconds
		}
		used := time.Duration(cooldown * float64(time.Second))
		if state.lastCooldown > 0 {
			used = state.lastCooldown * 2
		}
		if used > time.Duration(circuitMaxCooldownSeconds*float64(time.Second)) {
			used = time.Duration(circuitMaxCooldownSeconds * float64(time.Second))
		}
		state.openedUntil = time.Now().Add(used)
		state.lastCooldown = used
		state.halfOpen = false
	}
}

func backoffDelay(attempt int) time.Duration {
	index := attempt - 1
	if index < 0 {
		index = 0
	}
	if index >= len(backoffSeconds) {
		index = len(backoffSeconds) - 1
	}
	base := backoffSeconds[index]
	jitter := base * 0.2
	delay := base + (rand.Float64()*2-1)*jitter
	if delay < 0 {
		delay = 0
	}
	return time.Duration(delay * float64(time.Second))
}

// CreateResponse runs one Responses API call with failover, circuit and retry.
func (g *Gateway) CreateResponse(ctx context.Context, providers []Provider, req ResponsesRequest, revision string) (*ResponsesResult, error) {
	if len(providers) == 0 {
		return nil, fmt.Errorf("Chua cau hinh API AI tong hoac OpenAI du phong")
	}
	for _, p := range providers {
		key := providerKey(revision, p)
		if !g.circuitAllows(key) {
			continue
		}
		callReq := req
		callReq.Model = strings.TrimSpace(req.Model)
		if callReq.Model == "" {
			callReq.Model = strings.TrimSpace(p.Model)
		}
		if callReq.Model == "" {
			callReq.Model = defaultModel
		}
		if callReq.Reasoning == nil && modelHasReasoningMarker(callReq.Model) {
			callReq.Reasoning = map[string]any{"mode": "disabled"}
		}

		for attempt := 1; attempt <= maxAttempts; attempt++ {
			result, failure, err := g.callProvider(ctx, p, callReq)
			if err == nil {
				unusable := result.Status != "completed" ||
					(result.OutputText == "" && !hasFunctionCall(result.Output)) ||
					(forcedToolName(callReq.ToolChoice) != "" && !hasFunctionCallNamed(result.Output, forcedToolName(callReq.ToolChoice)))
				if unusable {
					if attempt == 1 {
						continue
					}
					g.circuitFailure(key, providerFailure{retryable: true})
					break
				}
				g.circuitSuccess(key)
				result.Priority = p.Priority
				result.ProviderName = p.Name
				return result, nil
			}
			if failure.badRequest {
				g.circuitFailure(key, failure)
				return nil, fmt.Errorf("provider bad request")
			}
			if failure.rateLimited {
				wait := time.Duration(rateLimitMaxWaitSeconds * float64(time.Second))
				if failure.retryAfter != nil && *failure.retryAfter <= rateLimitMaxWaitSeconds {
					wait = time.Duration(*failure.retryAfter * float64(time.Second))
				} else if failure.retryAfter != nil && *failure.retryAfter > rateLimitMaxWaitSeconds {
					g.circuitFailure(key, failure)
					break
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(wait):
				}
				continue
			}
			if failure.auth {
				g.circuitFailure(key, failure)
				break
			}
			if attempt < maxAttempts {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(backoffDelay(attempt)):
				}
				continue
			}
			g.circuitFailure(key, failure)
			break
		}
	}
	return nil, fmt.Errorf("Tat ca API AI deu loi")
}

func (g *Gateway) callProvider(ctx context.Context, p Provider, req ResponsesRequest) (*ResponsesResult, providerFailure, error) {
	payload := map[string]any{"model": req.Model}
	if req.Instructions != "" {
		payload["instructions"] = req.Instructions
	}
	if req.Input != nil {
		payload["input"] = req.Input
	}
	if req.MaxOutputTokens > 0 {
		payload["max_output_tokens"] = req.MaxOutputTokens
	}
	if req.Reasoning != nil {
		payload["reasoning"] = req.Reasoning
	}
	if req.Text != nil {
		payload["text"] = req.Text
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	}
	if req.ToolChoice != nil {
		payload["tool_choice"] = req.ToolChoice
	}
	if req.Store != nil {
		payload["store"] = *req.Store
	}
	if req.SafetyIdentifier != "" {
		payload["safety_identifier"] = req.SafetyIdentifier
	}
	if req.Include != nil {
		payload["include"] = req.Include
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, providerFailure{code: "bad_request", badRequest: true}, err
	}
	url := strings.TrimRight(p.BaseURL, "/") + "/responses"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, providerFailure{code: "provider_unavailable"}, err
	}
	request.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	response, err := g.HTTP.Do(request)
	if err != nil {
		name := err.Error()
		if ctx.Err() != nil {
			name = "timeout"
		}
		return nil, classifyProviderFailure(0, name, nil), err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if response.StatusCode >= 400 {
		retryAfter := readRetryAfter(response.Header)
		failure := classifyProviderFailure(response.StatusCode, "", retryAfter)
		return nil, failure, fmt.Errorf("provider %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	var decoded struct {
		Status     string           `json:"status"`
		Model      string           `json:"model"`
		OutputText string           `json:"output_text"`
		Output     []map[string]any `json:"output"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, providerFailure{code: "provider_unavailable", retryable: true}, fmt.Errorf("provider response JSON invalid: %w", err)
	}
	outputText := strings.TrimSpace(decoded.OutputText)
	if outputText == "" {
		outputText = extractOutputText(decoded.Output)
	}
	return &ResponsesResult{
		Status:     strings.TrimSpace(decoded.Status),
		OutputText: outputText,
		Output:     decoded.Output,
		Model:      decoded.Model,
	}, providerFailure{}, nil
}

func readRetryAfter(header http.Header) *float64 {
	raw := header.Get("Retry-After")
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || value < 0 {
		return nil
	}
	return &value
}

func extractOutputText(output []map[string]any) string {
	var parts []string
	for _, item := range output {
		if item == nil || asString(item["type"]) != "message" {
			continue
		}
		content, _ := item["content"].([]any)
		for _, entry := range content {
			obj, ok := entry.(map[string]any)
			if !ok || asString(obj["type"]) != "output_text" {
				continue
			}
			if text := asString(obj["text"]); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func hasFunctionCall(output []map[string]any) bool {
	return hasFunctionCallNamed(output, "")
}

func hasFunctionCallNamed(output []map[string]any, name string) bool {
	for _, item := range output {
		if item == nil || asString(item["type"]) != "function_call" {
			continue
		}
		if name == "" || asString(item["name"]) == name {
			return true
		}
	}
	return false
}

func forcedToolName(toolChoice any) string {
	obj, ok := toolChoice.(map[string]any)
	if !ok || asString(obj["type"]) != "function" {
		return ""
	}
	return asString(obj["name"])
}

func modelHasReasoningMarker(model string) bool {
	lower := strings.ToLower(model)
	for _, marker := range []string{"deepseek", "o1", "o3", "reasoning"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// CallOne makes a single provider call without failover or circuit breaking.
// The provider "Test" action must always probe the chosen provider, even when
// its circuit is open (mirrors shared/ai_gateway.test_provider).
func (g *Gateway) CallOne(ctx context.Context, p Provider, req ResponsesRequest) (*ResponsesResult, error) {
	callReq := req
	callReq.Model = strings.TrimSpace(req.Model)
	if callReq.Model == "" {
		callReq.Model = strings.TrimSpace(p.Model)
	}
	if callReq.Model == "" {
		callReq.Model = defaultModel
	}
	result, failure, err := g.callProvider(ctx, p, callReq)
	if err != nil {
		_ = failure
		return nil, err
	}
	if result.Status != "completed" {
		return nil, fmt.Errorf("provider status %q", result.Status)
	}
	return result, nil
}

func asString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", typed)
	}
}
