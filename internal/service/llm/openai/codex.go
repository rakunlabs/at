package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/common"
	"github.com/rakunlabs/at/internal/service/ratelimit"
)

const CodexDefaultResponsesURL = "https://chatgpt.com/backend-api/codex/responses"

// The model catalog filters by Codex protocol client version, not AT's release
// number. Keep this aligned with the supported upstream Codex contract.
const CodexClientVersion = "0.179.0"

// Selecting ChatGPT auth on the ordinary OpenAI preset must not send Codex
// credentials to the API-key /v1/chat/completions endpoint. Custom relays remain
// explicit overrides; only the standard OpenAI preset URLs are normalized.
func CodexResponsesURL(raw string) string {
	switch strings.TrimRight(raw, "/") {
	case "", "https://api.openai.com", "https://api.openai.com/v1", "https://api.openai.com/v1/chat/completions", "https://api.openai.com/v1/responses":
		return CodexDefaultResponsesURL
	default:
		return raw
	}
}

type codexModelsResponse struct {
	Models []struct {
		Slug string `json:"slug"`
	} `json:"models"`
}

// CodexProvider adapts AT's provider interfaces to the ChatGPT Codex Responses
// endpoint used by ChatGPT Plus and Pro subscriptions.
type CodexProvider struct {
	Model         string
	BaseURL       string
	AccountID     string
	ClientVersion string

	tokenSource TokenSource
	httpClient  *http.Client
	limiter     *ratelimit.Limiter
}

// CodexProviderOption configures a CodexProvider.
type CodexProviderOption func(*CodexProvider)

// WithCodexBaseURL overrides the Responses endpoint, primarily for tests.
func WithCodexBaseURL(baseURL string) CodexProviderOption {
	return func(p *CodexProvider) {
		p.BaseURL = CodexResponsesURL(baseURL)
	}
}

// WithCodexHTTPClient replaces the HTTP client used for inference and proxying.
func WithCodexHTTPClient(client *http.Client) CodexProviderOption {
	return func(p *CodexProvider) {
		if client != nil {
			p.httpClient = client
		}
	}
}

// WithCodexRateLimiter attaches a per-provider rate limiter.
func WithCodexRateLimiter(limiter *ratelimit.Limiter) CodexProviderOption {
	return func(p *CodexProvider) {
		p.limiter = limiter
	}
}

// WithCodexClientVersion sets the semver sent to the Codex model catalog.
func WithCodexClientVersion(version string) CodexProviderOption {
	return func(p *CodexProvider) {
		p.ClientVersion = NormalizeCodexClientVersion(version)
	}
}

// NormalizeCodexClientVersion normalizes an explicit Codex protocol version.
// Development/unknown values use the supported version, never 0.0.0.
func NormalizeCodexClientVersion(version string) string {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if index := strings.IndexByte(version, '-'); index >= 0 {
		version = version[:index]
	}
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return CodexClientVersion
	}
	for _, part := range parts {
		if part == "" {
			return CodexClientVersion
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return CodexClientVersion
			}
		}
	}
	return version
}

// NewCodexProvider creates a provider for the ChatGPT Codex Responses API.
func NewCodexProvider(model, accountID string, tokenSource TokenSource, opts ...CodexProviderOption) *CodexProvider {
	p := &CodexProvider{
		Model:         model,
		BaseURL:       CodexDefaultResponsesURL,
		AccountID:     accountID,
		ClientVersion: CodexClientVersion,
		tokenSource:   tokenSource,
		httpClient:    http.DefaultClient,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// SetTokenRefreshCallback wires persistence to a refreshable Codex token source.
func (p *CodexProvider) SetTokenRefreshCallback(fn CodexTokenRefreshCallback) {
	if source, ok := p.tokenSource.(*CodexTokenSource); ok {
		source.SetRefreshCallback(fn)
	}
}

// SetTokenReloadCallback wires recovery from credentials rotated by another process.
func (p *CodexProvider) SetTokenReloadCallback(fn CodexTokenReloadCallback) {
	if source, ok := p.tokenSource.(*CodexTokenSource); ok {
		source.SetReloadCallback(fn)
	}
}

func (p *CodexProvider) SetTokenCoordinator(fn CodexTokenCoordinator) {
	if source, ok := p.tokenSource.(*CodexTokenSource); ok {
		source.SetCoordinator(fn)
	}
}

func (p *CodexProvider) accountID() string {
	if source, ok := p.tokenSource.(interface{ AccountID() string }); ok {
		if accountID := source.AccountID(); accountID != "" {
			return accountID
		}
	}
	return p.AccountID
}

func (p *CodexProvider) authorize(ctx context.Context, req *http.Request) error {
	if p.tokenSource == nil {
		return fmt.Errorf("token source for Codex is not configured")
	}
	token, err := p.tokenSource.Token(ctx)
	if err != nil {
		return fmt.Errorf("get Codex access token: %w", err)
	}
	if token == "" {
		return fmt.Errorf("token source for Codex returned an empty access token")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	accountID := p.accountID()
	if accountID == "" {
		return fmt.Errorf("ChatGPT account ID is missing; authorize the provider again")
	}
	req.Header.Set("ChatGPT-Account-ID", accountID)
	if req.Header.Get("Originator") == "" {
		req.Header.Set("Originator", "codex_cli_rs")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "at")
	}
	return nil
}

// Chat implements service.LLMProvider by collecting the Codex SSE stream.
func (p *CodexProvider) Chat(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (*service.LLMResponse, error) {
	stream, headers, err := p.ChatStream(ctx, model, messages, tools, opts)
	if err != nil {
		return nil, err
	}

	return collectResponsesStream(stream, headers, codexStreamLabel)
}

// ChatStream implements service.LLMStreamProvider using the Responses SSE protocol.
func (p *CodexProvider) ChatStream(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (<-chan service.StreamChunk, http.Header, error) {
	if err := common.ValidateSingleChoice(opts); err != nil {
		return nil, nil, err
	}
	if model == "" {
		model = p.Model
	}
	release, err := p.limiter.Acquire(ctx, common.EstimateInputTokens("", messages, tools))
	if err != nil {
		return nil, nil, err
	}
	releaseOnce := sync.OnceFunc(release)

	request := buildCodexRequest(model, messages, tools, opts)
	session := codexPromptCacheKey(ctx, request)
	body, err := json.Marshal(request)
	if err != nil {
		releaseOnce()
		return nil, nil, fmt.Errorf("marshal Codex request: %w", err)
	}
	send := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("build Codex request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		if session != "" {
			req.Header.Set("session_id", session)
		}
		if err := p.authorize(ctx, req); err != nil {
			return nil, err
		}
		return p.httpClient.Do(req)
	}

	resp, err := send()
	if err != nil {
		releaseOnce()
		return nil, nil, fmt.Errorf("request to Codex failed: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp, err = p.recoverUnauthorized(ctx, resp, send)
		if err != nil {
			releaseOnce()
			return nil, nil, fmt.Errorf("request recovery for Codex failed: %w", err)
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close() //nolint:errcheck
		defer releaseOnce()
		respBody, _ := io.ReadAll(resp.Body)
		return nil, nil, codexHTTPError(resp, respBody)
	}

	ch := make(chan service.StreamChunk, 64)
	go p.readCodexStream(resp, ch, releaseOnce)
	return common.StreamWithContext(ctx, ch, resp.Body), resp.Header, nil
}

// Models returns the model slugs available to the connected ChatGPT account.
func (p *CodexProvider) Models(ctx context.Context) ([]string, error) {
	modelsURL, err := p.proxyURL("/models", "")
	if err != nil {
		return nil, err
	}
	query := modelsURL.Query()
	query.Set("client_version", p.ClientVersion)
	modelsURL.RawQuery = query.Encode()
	send := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("build Codex models request: %w", err)
		}
		if err := p.authorize(ctx, req); err != nil {
			return nil, err
		}
		return p.httpClient.Do(req)
	}
	resp, err := send()
	if err != nil {
		return nil, fmt.Errorf("models request to Codex failed: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp, err = p.recoverUnauthorized(ctx, resp, send)
		if err != nil {
			return nil, fmt.Errorf("models request recovery for Codex failed: %w", err)
		}
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read Codex models response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, codexHTTPError(resp, body)
	}
	var result codexModelsResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse Codex models response: %w", err)
	}
	models := make([]string, 0, len(result.Models))
	for _, model := range result.Models {
		if model.Slug != "" {
			models = append(models, model.Slug)
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("no available model slugs were returned by Codex; verify this ChatGPT account has Codex access and reconnect it in Providers; the existing model list was not changed")
	}
	return models, nil
}

func (p *CodexProvider) recoverUnauthorized(ctx context.Context, resp *http.Response, send func() (*http.Response, error)) (*http.Response, error) {
	source, ok := p.tokenSource.(*CodexTokenSource)
	if !ok {
		return resp, nil
	}
	rejected := ""
	if resp.Request != nil {
		rejected = strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer ")
	}
	_ = resp.Body.Close()
	reloaded, err := source.Reload(ctx)
	if err != nil {
		return nil, err
	}
	if reloaded {
		resp, err = send()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusUnauthorized {
			return resp, nil
		}
		if resp.Request != nil {
			rejected = strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer ")
		}
		_ = resp.Body.Close()
	}
	if rejected != "" {
		source.InvalidateToken(rejected)
	} else {
		source.Invalidate()
	}
	return send()
}

func codexErrorDetails(body []byte) (message, code, param string) {
	var envelope struct {
		Error   *OpenAIError `json:"error"`
		Message string       `json:"message"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		if envelope.Error != nil {
			code = envelope.Error.Code
			param = envelope.Error.Param
			if envelope.Error.Message != "" {
				return envelope.Error.Message, code, param
			}
		}
		if envelope.Message != "" {
			return envelope.Message, code, param
		}
	}
	return truncate(strings.TrimSpace(string(body)), 500), code, param
}

func codexHTTPError(resp *http.Response, body []byte) error {
	return responsesHTTPError(resp, body, codexStreamLabel)
}

func responsesHTTPError(resp *http.Response, body []byte, label responsesLabel) error {
	message, code, param := codexErrorDetails(body)
	underlying := fmt.Errorf("API for %s returned status %d: %s", label.name, resp.StatusCode, message)
	if resp.StatusCode == http.StatusTooManyRequests {
		return &service.RateLimitError{
			StatusCode: resp.StatusCode,
			RetryAfter: common.ParseRetryAfter(resp.Header),
			Provider:   label.provider,
			Message:    message,
			Underlying: underlying,
		}
	}
	return &service.UpstreamError{
		Provider:   label.provider,
		StatusCode: resp.StatusCode,
		Code:       code,
		Param:      param,
		Message:    message,
		Underlying: underlying,
	}
}

type codexSSEEvent struct {
	OutputIndex  int             `json:"output_index"`
	ContentIndex int             `json:"content_index"`
	SummaryIndex int             `json:"summary_index"`
	Type         string          `json:"type"`
	Delta        string          `json:"delta"`
	Text         string          `json:"text"`
	Item         json.RawMessage `json:"item"`
	Response     json.RawMessage `json:"response"`
}

type codexResponseItem struct {
	Type             string          `json:"type"`
	CallID           string          `json:"call_id"`
	Name             string          `json:"name"`
	Arguments        string          `json:"arguments"`
	EncryptedContent string          `json:"encrypted_content"`
	Summary          json.RawMessage `json:"summary"`
	Content          []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

type codexCompletedResponse struct {
	Usage *struct {
		InputTokens       int `json:"input_tokens"`
		OutputTokens      int `json:"output_tokens"`
		TotalTokens       int `json:"total_tokens"`
		InputTokenDetails *struct {
			CachedTokens     int `json:"cached_tokens"`
			CacheWriteTokens int `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
		OutputTokenDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

func (p *CodexProvider) readCodexStream(resp *http.Response, ch chan<- service.StreamChunk, release func()) {
	readResponsesStream(resp, ch, release, codexStreamLabel)
}

// responsesLabel names a Responses endpoint in errors: name for people,
// provider for typed errors.
type responsesLabel struct {
	name     string
	provider string
}

var codexStreamLabel = responsesLabel{name: "Codex", provider: "openai-codex"}

// readResponsesStream converts a Responses API SSE stream into stream chunks.
// It serves the ChatGPT Codex backend, the OpenAI API and GitHub Copilot.
func readResponsesStream(resp *http.Response, ch chan<- service.StreamChunk, release func(), label responsesLabel) {
	defer close(ch)
	defer resp.Body.Close() //nolint:errcheck
	defer release()

	// Done events repeat deltas, but only for their own output/content part.
	// A response-wide flag drops later messages and summary parts.
	type partKey struct{ output, part int }
	emittedText := make(map[partKey]bool)
	emittedReasoning := make(map[partKey]bool)
	var sawToolCall bool
	var sawOutput bool
	var pendingReasoningState string
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			finishReason := "stop"
			if sawToolCall {
				finishReason = "tool_calls"
			}
			ch <- service.StreamChunk{FinishReason: finishReason}
			return
		}
		var event codexSSEEvent
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			ch <- service.StreamChunk{Error: fmt.Errorf("parse %s SSE event: %w", label.name, err)}
			return
		}

		textKey := partKey{event.OutputIndex, event.ContentIndex}
		reasoningKey := partKey{event.OutputIndex, event.SummaryIndex}
		switch event.Type {
		case "response.output_text.delta":
			if event.Delta != "" {
				sawOutput = true
				emittedText[textKey] = true
				ch <- service.StreamChunk{Content: event.Delta}
			}
		case "response.output_text.done":
			if !emittedText[textKey] && event.Text != "" {
				sawOutput = true
				emittedText[textKey] = true
				ch <- service.StreamChunk{Content: event.Text}
			}
		case "response.reasoning_summary_text.delta":
			if event.Delta != "" {
				sawOutput = true
				emittedReasoning[reasoningKey] = true
				ch <- service.StreamChunk{ReasoningContent: event.Delta}
			}
		case "response.reasoning_summary_text.done":
			if !emittedReasoning[reasoningKey] && event.Text != "" {
				sawOutput = true
				emittedReasoning[reasoningKey] = true
				ch <- service.StreamChunk{ReasoningContent: event.Text}
			}
		case "response.output_item.done":
			var item codexResponseItem
			if err := json.Unmarshal(event.Item, &item); err != nil {
				ch <- service.StreamChunk{Error: fmt.Errorf("parse %s output item: %w", label.name, err)}
				return
			}
			switch item.Type {
			case "reasoning":
				if item.EncryptedContent != "" {
					pendingReasoningState = string(event.Item)
				}
			case "function_call":
				arguments, err := parseToolArguments(item.Arguments)
				if err != nil {
					ch <- service.StreamChunk{Error: fmt.Errorf("parse %s function arguments: %w", label.name, err)}
					return
				}
				sawToolCall = true
				ch <- service.StreamChunk{ToolCalls: []service.ToolCall{{
					ID:               item.CallID,
					Name:             item.Name,
					Arguments:        arguments,
					ThoughtSignature: pendingReasoningState,
				}}}
				pendingReasoningState = ""
			case "message":
				for i, content := range item.Content {
					key := partKey{event.OutputIndex, i}
					if content.Type == "output_text" && content.Text != "" && !emittedText[key] {
						sawOutput = true
						emittedText[key] = true
						ch <- service.StreamChunk{Content: content.Text}
					}
				}
			}
		case "response.completed":
			var response codexCompletedResponse
			if err := json.Unmarshal(event.Response, &response); err != nil {
				ch <- service.StreamChunk{Error: fmt.Errorf("parse %s completed response: %w", label.name, err)}
				return
			}
			finishReason := "stop"
			if sawToolCall {
				finishReason = "tool_calls"
			}
			chunk := service.StreamChunk{FinishReason: finishReason}
			if response.Usage != nil {
				usage := codexServiceUsage(response)
				chunk.Usage = &usage
			}
			ch <- chunk
			return
		case "response.failed", "response.incomplete":
			var response codexCompletedResponse
			_ = json.Unmarshal(event.Response, &response)
			// An answer cut off by the output limit or a content filter is a
			// stop reason, not a failure, as long as no tool call is pending:
			// callers recover from "length" (shorter writes, continuation).
			if event.Type == "response.incomplete" && !sawToolCall && response.IncompleteDetails != nil {
				reason := ""
				switch response.IncompleteDetails.Reason {
				case "max_output_tokens":
					reason = "length"
				case "content_filter":
					reason = "content_filter"
				}
				if reason != "" {
					chunk := service.StreamChunk{FinishReason: reason}
					if response.Usage != nil {
						usage := codexServiceUsage(response)
						chunk.Usage = &usage
					}
					ch <- chunk
					return
				}
			}
			message := event.Type
			if response.Error != nil && response.Error.Message != "" {
				message = response.Error.Message
			}
			if response.Error != nil && response.Error.Code == "rate_limit_exceeded" {
				ch <- service.StreamChunk{Error: &service.RateLimitError{
					StatusCode: http.StatusTooManyRequests,
					Provider:   label.provider,
					Message:    message,
					Underlying: fmt.Errorf("%s event %s: %s", strings.ToLower(label.name), event.Type, message),
				}}
				return
			}
			ch <- service.StreamChunk{Error: fmt.Errorf("%s event %s: %s", strings.ToLower(label.name), event.Type, message)}
			return
		}
	}
	if err := scanner.Err(); err != nil {
		ch <- service.StreamChunk{Error: fmt.Errorf("read %s SSE stream: %w", label.name, err)}
		return
	}
	// response.completed returns from the loop, so reaching here means the
	// stream ended without it.
	if sawOutput && !sawToolCall {
		ch <- service.StreamChunk{FinishReason: "stop"}
	} else {
		ch <- service.StreamChunk{Error: fmt.Errorf("stream from %s closed before response.completed", label.name)}
	}
}

func codexServiceUsage(response codexCompletedResponse) service.Usage {
	u := response.Usage
	if u == nil {
		return service.Usage{}
	}
	var cached, cacheWrite, reasoning int
	if u.InputTokenDetails != nil {
		cached = u.InputTokenDetails.CachedTokens
		cacheWrite = u.InputTokenDetails.CacheWriteTokens
	}
	if u.OutputTokenDetails != nil {
		reasoning = u.OutputTokenDetails.ReasoningTokens
	}
	prompt := u.InputTokens - cached - cacheWrite
	if prompt < 0 {
		prompt = 0
	}
	return service.Usage{
		PromptTokens:     prompt,
		CompletionTokens: u.OutputTokens,
		CacheReadTokens:  cached,
		CacheWriteTokens: cacheWrite,
		TotalTokens:      u.TotalTokens,
		ReasoningTokens:  reasoning,
	}
}

// Proxy forwards native requests through the Codex authentication and limiter.
func (p *CodexProvider) Proxy(w http.ResponseWriter, r *http.Request, path string) error {
	target, err := p.proxyURL(path, r.URL.RawQuery)
	if err != nil {
		return err
	}
	// An estimate is the intended semantic for a self-imposed throttle; it is
	// deliberately not what gets written to cost_events. Passing 0 here spent an
	// RPM and a concurrency slot but never counted against input-TPM.
	release, err := p.limiter.Acquire(r.Context(), common.ProxyInputWeight(r))
	if err != nil {
		return err
	}
	defer release()
	r = r.Clone(r.Context())
	r.Header.Del("Cookie")
	if err := p.authorize(r.Context(), r); err != nil {
		return err
	}

	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			req := pr.Out
			req.URL = target
			req.Host = target.Host
		},
		ModifyResponse: common.ProxyResponseObserver(r.Context()),
		Transport:      p.httpClient.Transport,
		ErrorHandler: func(writer http.ResponseWriter, _ *http.Request, proxyErr error) {
			slog.Error("Codex proxy error", "error", proxyErr)
			http.Error(writer, fmt.Sprintf("proxy error: %v", proxyErr), http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
	return nil
}

func (p *CodexProvider) proxyURL(path, rawQuery string) (*url.URL, error) {
	base, err := url.Parse(p.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse Codex base URL: %w", err)
	}
	if path != "" {
		rootPath := strings.TrimSuffix(strings.TrimRight(base.Path, "/"), "/responses")
		base.Path = strings.TrimSuffix(rootPath, "/") + "/" + strings.TrimPrefix(path, "/")
	}
	if rawQuery != "" {
		if base.RawQuery == "" {
			base.RawQuery = rawQuery
		} else {
			base.RawQuery += "&" + rawQuery
		}
	}
	return base, nil
}

func buildCodexRequest(model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) map[string]any {
	return buildResponsesRequest(model, messages, tools, opts, responsesStyleCodex)
}

// responsesStyle selects the controls a Responses endpoint accepts.
type responsesStyle int

const (
	// responsesStyleCodex is the ChatGPT Codex backend: streamed, never
	// stored, always reasoning, and no output-limit or sampling controls.
	responsesStyleCodex responsesStyle = iota
	// responsesStyleAPI is the public Responses API (OpenAI, GitHub Copilot):
	// it takes the usual generation controls, and reasoning settings only on
	// reasoning models, which reject them otherwise.
	responsesStyleAPI
)

func buildResponsesRequest(model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions, style responsesStyle) map[string]any {
	requestTools := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		strict := false
		if tool.Strict != nil {
			strict = *tool.Strict
		}
		requestTools = append(requestTools, map[string]any{
			"type":        "function",
			"name":        tool.Name,
			"description": tool.Description,
			"parameters":  service.CopyJSONSchema(tool.InputSchema),
			"strict":      strict,
		})
	}

	// Copilot's catalog names models the effort table does not know (MAI
	// Code, new GPT revisions), so an explicit effort also marks a model as
	// reasoning; "none" never does.
	reasoningModel := style == responsesStyleCodex || responsesReasoningModel(model) ||
		(opts != nil && opts.ReasoningEffort != "" && opts.ReasoningEffort != "none")
	reasoning := map[string]any{"summary": "auto"}
	request := map[string]any{
		"model": model,
		"input": codexInput(messages),
	}
	if style == responsesStyleCodex {
		request["instructions"] = ""
		request["tools"] = requestTools
		request["tool_choice"] = "auto"
		request["parallel_tool_calls"] = true
	} else if len(requestTools) > 0 {
		request["tools"] = requestTools
		request["tool_choice"] = "auto"
	}
	if reasoningModel {
		request["reasoning"] = reasoning
	}
	if opts != nil {
		if opts.ToolChoice != nil && (style == responsesStyleCodex || len(requestTools) > 0) {
			request["tool_choice"] = codexToolChoice(opts.ToolChoice)
		}
		if opts.ParallelToolCalls != nil && (style == responsesStyleCodex || len(requestTools) > 0) {
			request["parallel_tool_calls"] = *opts.ParallelToolCalls
		}
		if opts.ReasoningEffort != "" && reasoningModel {
			reasoning["effort"] = opts.ReasoningEffort
		}
		if len(opts.ResponseFormat) > 0 {
			request["text"] = map[string]any{"format": codexTextFormat(opts.ResponseFormat)}
		}
		if opts.ServiceTier != "" {
			request["service_tier"] = opts.ServiceTier
		}
		if opts.Verbosity != "" {
			text, _ := request["text"].(map[string]any)
			if text == nil {
				text = map[string]any{}
				request["text"] = text
			}
			text["verbosity"] = opts.Verbosity
		}
		if opts.ReasoningSummary != "" && reasoningModel {
			reasoning["summary"] = opts.ReasoningSummary
		}
		if style == responsesStyleCodex && opts.PromptCacheKey != "" {
			// The API style gets it from applyRequestIdentity (host allowlist).
			request["prompt_cache_key"] = opts.PromptCacheKey
		}
		if style == responsesStyleAPI {
			if opts.MaxToolCalls != nil {
				request["max_tool_calls"] = *opts.MaxToolCalls
			}
			// ChatGPT's Codex endpoint does not accept these; the public
			// Responses API does.
			if opts.MaxCompletionTokens != nil {
				request["max_output_tokens"] = *opts.MaxCompletionTokens
			} else if opts.MaxTokens != nil {
				request["max_output_tokens"] = *opts.MaxTokens
			}
			if opts.Temperature != nil {
				request["temperature"] = *opts.Temperature
			}
			if opts.TopP != nil {
				request["top_p"] = *opts.TopP
			}
			if len(opts.Metadata) > 0 {
				request["metadata"] = opts.Metadata
			}
			if opts.User != "" {
				request["user"] = opts.User
			}
			if opts.TopLogprobs != nil {
				request["top_logprobs"] = *opts.TopLogprobs
			}
		}
		// ExtraBody remains available for explicitly opting into fields the
		// endpoint accepts but AT does not map.
		for key, value := range opts.ExtraBody {
			request[key] = value
		}
	}
	// Stateless: the whole conversation is sent on every call (AT never keeps
	// previous_response_id), so nothing is stored upstream. Reasoning state
	// travels as encrypted items instead and is replayed with tool calls.
	request["stream"] = true
	request["store"] = false
	if reasoningModel {
		request["include"] = []string{"reasoning.encrypted_content"}
	} else {
		delete(request, "include")
		// A conversation that switched models can carry reasoning items a
		// non-reasoning model rejects.
		if input, ok := request["input"].([]any); ok {
			request["input"] = dropReasoningItems(input)
		}
	}
	return request
}

func dropReasoningItems(input []any) []any {
	out := input[:0:0]
	for _, item := range input {
		if m, ok := item.(map[string]any); ok && m["type"] == "reasoning" {
			continue
		}
		out = append(out, item)
	}
	return out
}

// responsesReasoningModel reports whether a model takes reasoning settings.
// Unknown models get none: a non-reasoning model rejects them, while a
// reasoning model still reasons at its default effort without them.
func responsesReasoningModel(model string) bool {
	efforts, known := service.DetectModelReasoningEfforts("openai", model)
	return known && len(efforts) > 0
}

// codexPromptCacheKey sets prompt_cache_key to the conversation identity, as
// the Codex CLI does. OpenAI routes requests to the machine holding the cached
// prefix by this key; without it consecutive turns land on different machines
// and most of a growing prompt is billed uncached. An explicit key (ExtraBody)
// wins. Returns the key in effect, also sent as the session_id header.
func codexPromptCacheKey(ctx context.Context, request map[string]any) string {
	if key, _ := request["prompt_cache_key"].(string); key != "" {
		return key
	}
	key := service.UpstreamSessionFromContext(ctx)
	if key != "" {
		request["prompt_cache_key"] = key
	}
	return key
}

func codexToolChoice(choice any) any {
	object, ok := choice.(map[string]any)
	if !ok {
		return choice
	}
	if object["type"] != "function" {
		return choice
	}
	function, _ := object["function"].(map[string]any)
	name, _ := function["name"].(string)
	if name == "" {
		return choice
	}
	return map[string]any{"type": "function", "name": name}
}

func codexTextFormat(format map[string]any) map[string]any {
	if format["type"] != "json_schema" {
		return format
	}
	jsonSchema, _ := format["json_schema"].(map[string]any)
	if jsonSchema == nil {
		return format
	}
	result := map[string]any{"type": "json_schema"}
	for _, key := range []string{"name", "schema", "strict", "description"} {
		if value, ok := jsonSchema[key]; ok {
			result[key] = value
		}
	}
	return result
}

func codexInput(messages []service.Message) []any {
	var input []any
	for _, message := range messages {
		switch content := message.Content.(type) {
		case []service.ContentBlock:
			input = append(input, codexContentBlockInput(message.Role, content)...)
		case map[string]any:
			input = append(input, codexMapMessageInput(content)...)
		default:
			if text := codexContentText(content); text != "" {
				input = append(input, codexMessageItem(message.Role, text))
			}
		}
	}
	return input
}

func codexContentBlockInput(role string, blocks []service.ContentBlock) []any {
	var input []any
	var content []any
	for _, block := range blocks {
		switch block.Type {
		case "text":
			content = append(content, codexTextItem(role, block.Text))
		case "image", "image_url":
			if role == "assistant" || block.Source == nil {
				continue
			}
			imageURL := block.Source.URL
			if imageURL == "" && block.Source.Data != "" {
				imageURL = "data:" + block.Source.MediaType + ";base64," + block.Source.Data
			}
			if imageURL != "" {
				content = append(content, map[string]any{"type": "input_image", "image_url": imageURL})
			}
		case "document":
			if role == "assistant" || block.Source == nil {
				continue
			}
			file := map[string]any{"type": "input_file"}
			if block.Source.Data != "" {
				filename := block.Source.Filename
				if filename == "" {
					filename = "document"
					if block.Source.MediaType == "application/pdf" {
						filename += ".pdf"
					}
				}
				file["filename"] = filename
				file["file_data"] = "data:" + block.Source.MediaType + ";base64," + block.Source.Data
			} else if block.Source.URL != "" {
				file["file_url"] = block.Source.URL
			} else {
				continue
			}
			content = append(content, file)
		case "tool_use":
			args := block.Input
			if args == nil {
				args = map[string]any{}
			}
			arguments, _ := json.Marshal(args)
			input = appendMessageContent(input, role, content)
			content = nil
			input = appendCodexReasoningState(input, block.ThoughtSignature)
			input = append(input, map[string]any{
				"type":      "function_call",
				"call_id":   block.ID,
				"name":      block.Name,
				"arguments": string(arguments),
			})
		case "tool_result":
			input = appendMessageContent(input, role, content)
			content = nil
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": block.ToolUseID,
				// The Responses function_call_output field is a string.
				"output": block.ContentText(),
			})
		}
	}
	return appendMessageContent(input, role, content)
}

func codexMapMessageInput(message map[string]any) []any {
	if itemType, _ := message["type"].(string); itemType != "" && itemType != "message" {
		return []any{message}
	}
	role, _ := message["role"].(string)
	if role == "tool" {
		callID, _ := message["tool_call_id"].(string)
		return []any{map[string]any{
			"type":    "function_call_output",
			"call_id": callID,
			"output":  codexContentText(message["content"]),
		}}
	}
	var input []any
	input = appendMessageContent(input, role, codexMapContent(role, message["content"]))
	for _, call := range codexObjectSlice(message["tool_calls"]) {
		function, _ := call["function"].(map[string]any)
		thoughtSignature, _ := call["thought_signature"].(string)
		input = appendCodexReasoningState(input, thoughtSignature)
		input = append(input, map[string]any{
			"type":      "function_call",
			"call_id":   call["id"],
			"name":      function["name"],
			"arguments": function["arguments"],
		})
	}
	return input
}

// Translate Chat Completions multipart content without flattening away media.
// Native Responses content is already in the correct shape and is preserved.
func codexMapContent(role string, value any) []any {
	if text, ok := value.(string); ok {
		if text == "" {
			return nil
		}
		return []any{codexTextItem(role, text)}
	}
	var content []any
	for _, part := range codexObjectSlice(value) {
		switch part["type"] {
		case "text":
			if text, ok := part["text"].(string); ok {
				content = append(content, codexTextItem(role, text))
			}
		case "image_url":
			image, _ := part["image_url"].(map[string]any)
			if url, ok := image["url"].(string); ok && url != "" {
				block := map[string]any{"type": "input_image", "image_url": url}
				if detail, ok := image["detail"]; ok {
					block["detail"] = detail
				}
				content = append(content, block)
			}
		case "file":
			if file, ok := part["file"].(map[string]any); ok {
				block := map[string]any{"type": "input_file"}
				for _, key := range []string{"file_id", "filename", "file_data", "file_url"} {
					if v, ok := file[key]; ok {
						block[key] = v
					}
				}
				content = append(content, block)
			}
		case "input_text", "output_text", "input_image", "input_file", "refusal":
			content = append(content, part)
		}
	}
	return content
}

func appendCodexReasoningState(input []any, signature string) []any {
	if signature == "" {
		return input
	}
	var item map[string]any
	if json.Unmarshal([]byte(signature), &item) != nil || item["type"] != "reasoning" || item["encrypted_content"] == nil {
		return input
	}
	return append(input, item)
}

func codexMessageItem(role, text string) map[string]any {
	if role == "system" {
		role = "developer"
	}
	return map[string]any{
		"type":    "message",
		"role":    role,
		"content": []any{codexTextItem(role, text)},
	}
}

func codexTextItem(role, text string) map[string]any {
	itemType := "input_text"
	if role == "assistant" {
		itemType = "output_text"
	}
	return map[string]any{"type": itemType, "text": text}
}

func appendMessageContent(input []any, role string, content []any) []any {
	if len(content) == 0 {
		return input
	}
	if role == "system" {
		role = "developer"
	}
	return append(input, map[string]any{"type": "message", "role": role, "content": content})
}

func codexContentText(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case []any:
		var text strings.Builder
		for _, item := range value {
			if part, ok := item.(map[string]any); ok {
				if value, _ := part["text"].(string); value != "" {
					text.WriteString(value)
				}
			}
		}
		return text.String()
	case []map[string]any:
		var text strings.Builder
		for _, part := range value {
			if value, _ := part["text"].(string); value != "" {
				text.WriteString(value)
			}
		}
		return text.String()
	default:
		if value == nil {
			return ""
		}
		data, _ := json.Marshal(value)
		return string(data)
	}
}

func codexObjectSlice(value any) []map[string]any {
	switch items := value.(type) {
	case []map[string]any:
		return items
	case []any:
		result := make([]map[string]any, 0, len(items))
		for _, item := range items {
			if object, ok := item.(map[string]any); ok {
				result = append(result, object)
			}
		}
		return result
	default:
		return nil
	}
}

var (
	_ service.LLMProvider       = (*CodexProvider)(nil)
	_ service.LLMStreamProvider = (*CodexProvider)(nil)
)
