package antropic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"runtime"
	"strings"
	"sync"

	"github.com/rakunlabs/ok"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/common"
	"github.com/rakunlabs/at/internal/service/ratelimit"
)

const DefaultBaseURL = "https://api.anthropic.com"

// DefaultMaxTokens is the default max_tokens value sent to the Anthropic API.
// Anthropic requires max_tokens on every request, unlike other providers.
// Leave room for structured artifacts and tool arguments; the historical 4096
// default truncated agent writes. Older models use their smaller output limits.
// Matches OpenCode's default output budget and Claude Code's unknown-model
// fallback: https://code.claude.com/docs/en/env-vars#variables
const DefaultMaxTokens = 32000

func defaultMaxTokensForModel(model string) int {
	model = strings.ToLower(model)
	switch {
	case strings.HasPrefix(model, "claude-3-5-"), strings.HasPrefix(model, "claude-3.5-"):
		return 8192
	case strings.HasPrefix(model, "claude-3-opus"),
		strings.HasPrefix(model, "claude-3-sonnet"),
		strings.HasPrefix(model, "claude-3-haiku"),
		strings.HasPrefix(model, "claude-2"),
		strings.HasPrefix(model, "claude-instant"):
		return 4096
	default:
		return DefaultMaxTokens
	}
}

type Provider struct {
	APIKey    string
	Model     string
	BaseURL   string
	MaxTokens int

	Client      *ok.Client
	tokenSource TokenSource

	// limiter is shared by all callers of this provider; nil means no
	// rate limiting. When set, every Chat/ChatStream call must Acquire
	// before issuing the upstream request.
	limiter *ratelimit.Limiter

	// systemForEstimate is an optional default system prompt used by the
	// rate limiter to weight ITPM. Providers that build their own system
	// message internally don't need to set this.
	systemForEstimate string

	// session* fields back the X-Claude-Code-Session-Id header. Lazily
	// initialised the first time setOAuthHeaders runs so static-key
	// callers don't pay the UUID cost. The session ID is stable for
	// the lifetime of the Provider — Anthropic's billing pipeline uses
	// it to apply the correct per-session quota window instead of
	// treating each call as fresh untrusted traffic.
	sessionMu   sync.Mutex
	sessionUUID string

	// promptCachingDisabled, when true, opts the provider out of the
	// default ephemeral cache_control markers that AT installs on the
	// system block and the last few message turns. Default OFF means
	// caching IS applied (best-effort, no behaviour change if the model
	// doesn't support it — the field is ignored).
	promptCachingDisabled bool
	// cacheTTL "5m"/"1h" requests a cache lifetime on AT's markers.
	cacheTTL     string
	extraHeaders http.Header

	// transport replaces the network path (see WithTransport).
	transport http.RoundTripper
	// nativeSearchDisabled keeps a synthetic web_search tool a plain function
	// tool instead of Anthropic's server-side search (see WithoutNativeWebSearch).
	nativeSearchDisabled bool
	// webSearchMode selects the server-side search version (see WithWebSearch).
	webSearchMode string
	// structuredOutputsDisabled keeps json_schema on the prompt instruction
	// (see WithoutNativeStructuredOutputs).
	structuredOutputsDisabled bool
}

// WithoutNativeStructuredOutputs keeps a json_schema response_format as a
// system-prompt instruction instead of output_config.format, for hosts that
// serve the Messages API without structured outputs.
func WithoutNativeStructuredOutputs() Option {
	return func(p *Provider) {
		p.structuredOutputsDisabled = true
	}
}

// Web search modes for WithWebSearch.
const (
	// WebSearchBasic is web_search_20250305: every result enters the context.
	// Available on every platform and eligible for zero data retention.
	WebSearchBasic = ""
	// WebSearchDynamic is web_search_20260318: Claude filters results with
	// code before they reach the context. Claude 4.6+ on Anthropic-hosted
	// platforms only, and outside ZDR/HIPAA by default.
	WebSearchDynamic = "dynamic"
)

// WithWebSearch selects the server-side web search tool version.
func WithWebSearch(mode string) Option {
	return func(p *Provider) {
		p.webSearchMode = mode
	}
}

// webSearchTool is the server tool sent for a synthetic web_search tool.
func (p *Provider) webSearchTool() map[string]any {
	if p.webSearchMode == WebSearchDynamic {
		// AT drops server-tool result blocks from its responses, so the
		// nested search blocks code execution consumed are not needed.
		return map[string]any{"type": "web_search_20260318", "name": "web_search", "response_inclusion": "excluded"}
	}
	return map[string]any{"type": "web_search_20250305", "name": "web_search"}
}

// WithTransport sends every request through rt; proxy and TLS settings do not
// apply. GitHub Copilot uses it to authenticate its Messages endpoint.
func WithTransport(rt http.RoundTripper) Option {
	return func(p *Provider) {
		p.transport = rt
	}
}

// WithoutNativeWebSearch leaves a web_search tool to the caller, for hosts
// that serve the Messages API without Anthropic's server tools.
func WithoutNativeWebSearch() Option {
	return func(p *Provider) {
		p.nativeSearchDisabled = true
	}
}

// WithCacheTTL requests a prompt-cache lifetime ("5m" or "1h") on the
// markers AT installs; empty keeps Anthropic's five-minute default.
func WithCacheTTL(ttl string) Option {
	return func(p *Provider) {
		p.cacheTTL = ttl
	}
}

// Option configures the Provider.
type Option func(*Provider)

// WithExtraHeaders installs operator-configured upstream headers. Internal AT
// controls are consumed locally and OAuth credentials always take precedence.
func WithExtraHeaders(values map[string]string) Option {
	return func(p *Provider) {
		p.extraHeaders = make(http.Header)
		for key, value := range values {
			if strings.EqualFold(key, "at-prompt-caching") {
				if strings.EqualFold(value, "off") {
					p.promptCachingDisabled = true
				}
				continue
			}
			p.extraHeaders.Set(key, value)
		}
	}
}

// WithTokenSource sets a token source for per-request authentication.
// When set, the token source is called before each request and the returned
// token is used as Authorization: Bearer, overriding the static X-Api-Key.
func WithTokenSource(ts TokenSource) Option {
	return func(p *Provider) {
		p.tokenSource = ts
	}
}

// WithMaxTokens sets the default max_tokens value for requests.
// If not positive, a model-aware default is selected for each request.
func WithMaxTokens(n int) Option {
	return func(p *Provider) {
		p.MaxTokens = n
	}
}

// WithRateLimiter attaches a per-provider rate limiter. All Chat and
// ChatStream calls will Acquire before issuing the upstream request.
// Pass nil (or omit the option) to disable limiting.
func WithRateLimiter(l *ratelimit.Limiter) Option {
	return func(p *Provider) {
		p.limiter = l
	}
}

// WithPromptCachingDisabled turns off the automatic ephemeral cache_control
// markers that AT installs on the system block + last message turns.
// Default behaviour is ON.
func WithPromptCachingDisabled(disabled bool) Option {
	return func(p *Provider) {
		p.promptCachingDisabled = disabled
	}
}

// SetTokenRefreshCallback wires a callback on the provider's OAuthTokenSource
// (if present) so that refreshed tokens can be persisted to the store.
// This is a no-op if the provider does not use an OAuthTokenSource.
func (p *Provider) SetTokenRefreshCallback(fn TokenRefreshCallback) {
	if ts, ok := p.tokenSource.(*OAuthTokenSource); ok {
		ts.SetRefreshCallback(fn)
	}
}

// SetTokenCoordinator wires the durable refresh coordinator on the provider's
// OAuthTokenSource (if present) so concurrent sources for the same provider
// cannot spend the same single-use refresh credential twice.
// This is a no-op if the provider does not use an OAuthTokenSource.
func (p *Provider) SetTokenCoordinator(fn TokenCoordinator) {
	if ts, ok := p.tokenSource.(*OAuthTokenSource); ok {
		ts.SetCoordinator(fn)
	}
}

type AnthropicResponse struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Error      Error          `json:"error"`
	Role       string         `json:"role"`
	Content    []ContentBlock `json:"content"`
	Model      string         `json:"model"`
	StopReason string         `json:"stop_reason"`
	Usage      Usage          `json:"usage"`
}

type Error struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// Response structures
type ContentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	Thinking  string         `json:"thinking"`
	Signature string         `json:"signature"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     map[string]any `json:"input"`
}

type Usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	OutputTokensDetails      struct {
		ThinkingTokens int `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
}

func anthropicServiceUsage(u Usage) service.Usage {
	total := u.InputTokens + u.OutputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	return service.Usage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		ReasoningTokens:  u.OutputTokensDetails.ThinkingTokens,
		CacheReadTokens:  u.CacheReadInputTokens,
		CacheWriteTokens: u.CacheCreationInputTokens,
		TotalTokens:      total,
	}
}

func usagePtr(u service.Usage) *service.Usage {
	return &u
}

func New(apiKey, model, baseURL, proxy string, insecureSkipVerify bool, opts ...Option) (*Provider, error) {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	baseURL = strings.TrimSuffix(baseURL, "/")

	// Apply options early so we know whether a tokenSource is configured
	// before building the client default headers.
	p := &Provider{
		APIKey:  apiKey,
		Model:   model,
		BaseURL: baseURL,
	}

	for _, o := range opts {
		o(p)
	}

	headers := http.Header{
		"Anthropic-Version": []string{"2023-06-01"},
		"Content-Type":      []string{"application/json"},
	}
	// Only set X-Api-Key as a default header when using static key auth.
	// When a tokenSource is configured (e.g. OAuth), Bearer auth is used
	// per-request instead. We must NOT add X-Api-Key to the client defaults
	// here, because the transport injects defaults when the header key is
	// absent, so leaving it out ensures the OAuth paths
	// (which never set X-Api-Key) won't accidentally send an empty one.
	if apiKey != "" && p.tokenSource == nil {
		headers["X-Api-Key"] = []string{apiKey}
	}
	for key, values := range p.extraHeaders {
		headers[key] = append([]string(nil), values...)
	}
	if p.tokenSource != nil {
		headers.Del("X-Api-Key")
		headers.Del("Authorization")
	}

	clientOpts := []ok.OptionClientFn{
		ok.WithBaseURL(baseURL),
		ok.WithLogger(slog.Default()),
		ok.WithDisableRetry(true),
		ok.WithEnableEnvValues(false),
		common.WithDefaultHeaders(headers),
	}
	if p.transport != nil {
		clientOpts = append(clientOpts, ok.WithBaseTransport(p.transport))
	} else {
		if proxy != "" {
			clientOpts = append(clientOpts, ok.WithProxy(proxy))
		}
		if insecureSkipVerify {
			clientOpts = append(clientOpts, ok.WithInsecureSkipVerify(true))
		}
	}

	client, err := ok.New(clientOpts...)
	if err != nil {
		return nil, err
	}

	p.Client = client

	return p, nil
}

func (p *Provider) Chat(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (*service.LLMResponse, error) {
	resp, err := p.chatOnce(ctx, model, messages, tools, opts)
	if p.retryWithRequiredCLIVersion(err) {
		return p.chatOnce(ctx, model, messages, tools, opts)
	}
	return resp, err
}

// retryWithRequiredCLIVersion reports whether an OAuth request was refused
// only because the advertised Claude Code version is too old for the model,
// after adopting the version the refusal names.
func (p *Provider) retryWithRequiredCLIVersion(err error) bool {
	if err == nil || p.tokenSource == nil {
		return false
	}
	var upstream *service.UpstreamError
	if !errors.As(err, &upstream) {
		return false
	}
	return adoptRequiredClaudeCodeVersion(upstream.Message)
}

func (p *Provider) chatOnce(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (*service.LLMResponse, error) {
	if err := common.ValidateSingleChoice(opts); err != nil {
		return nil, err
	}
	if model == "" {
		model = p.Model
	}

	// Rate limit before issuing the request. Acquire returns immediately
	// when no limiter is configured (nil receiver is a no-op).
	release, err := p.limiter.Acquire(ctx, common.EstimateInputTokens(p.systemForEstimate, messages, tools))
	if err != nil {
		return nil, err
	}
	defer release()

	reqBody := p.buildRequestBody(model, messages, tools, opts)
	jsonData, _ := json.Marshal(reqBody)

	// On the OAuth path Anthropic expects /v1/messages?beta=true. The
	// `?beta=true` query string activates the experimental message
	// envelope Claude Code uses; without it the request is rejected
	// before billing validation even runs. Static-API-key callers
	// don't get the query param (it changes accounting on that path).
	requestPath := "/v1/messages"
	if p.tokenSource != nil {
		requestPath = "/v1/messages?beta=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestPath, bytes.NewBuffer(jsonData))
	if err != nil {
		return nil, err
	}

	// If a token source is configured, get a fresh token and use Bearer auth.
	if p.tokenSource != nil {
		token, err := p.tokenSource.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to get auth token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("anthropic-beta", oauthBetaHeader(model, reqBody))
		p.setOAuthHeaders(req, model)
	}

	// Debug-log minimal request info for OAuth troubleshooting.
	if p.tokenSource != nil {
		slog.Debug("anthropic oauth request",
			"url", "/v1/messages",
			"model", model,
			"body_length", len(jsonData),
		)
	}

	var result AnthropicResponse
	var headers http.Header
	var statusCode int
	var rawBody string
	if err := p.Client.Do(req, func(r *http.Response) error {
		headers = r.Header
		statusCode = r.StatusCode
		bodyData, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}

		rawBody = string(bodyData)
		if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
			_ = json.Unmarshal(bodyData, &result)
			return nil
		}

		if err := json.Unmarshal(bodyData, &result); err != nil {
			return fmt.Errorf("failed to decode response (status %d): %w (body: %s)", r.StatusCode, err, rawBody)
		}

		return nil
	}); err != nil {
		return nil, err
	}

	llmResp := &service.LLMResponse{
		Finished:     result.StopReason != "tool_use",
		FinishReason: result.StopReason,
		Header:       headers,
	}

	if result.Type == "error" || statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		errMsg := result.Error.Message
		if errMsg == "" {
			errMsg = strings.TrimSpace(rawBody)
		}
		if errMsg == "" {
			errMsg = "unknown error"
		}
		slog.Error("anthropic API error",
			"error_type", result.Error.Type,
			"status", statusCode,
			"message", errMsg,
			"model", model,
		)
		// Surface 429 (rate_limit) and 529 (overloaded) as typed
		// *RateLimitError so the agent retry loop and the gateway
		// retry path can honour Retry-After. 529 is Anthropic's
		// non-standard "overloaded" status — empirically transient
		// and worth retrying just like a 429. The opencode-claude-auth
		// reference plugin does the same (retries 429+529 with
		// exponential backoff).
		if isAnthropicTransientStatus(statusCode) ||
			result.Error.Type == "rate_limit_error" ||
			result.Error.Type == "overloaded_error" {
			return nil, &service.RateLimitError{
				StatusCode: statusCode,
				RetryAfter: common.ParseRetryAfter(headers),
				Provider:   "anthropic",
				Message:    errMsg,
				Underlying: fmt.Errorf("anthropic API error [%s] (status %d): %s", result.Error.Type, statusCode, errMsg),
			}
		}
		underlying := fmt.Errorf("anthropic API error [%s] (status %d): %s", result.Error.Type, statusCode, errMsg)
		return nil, &service.UpstreamError{
			Provider:   "anthropic",
			StatusCode: statusCode,
			Code:       result.Error.Type,
			Message:    errMsg,
			Underlying: underlying,
		}
	}

	// Map upstream usage to the internal Usage struct.
	llmResp.Usage = anthropicServiceUsage(result.Usage)

	thinkingBlocks := 0
	for _, block := range result.Content {
		switch block.Type {
		case "thinking":
			thinkingBlocks++
			llmResp.ReasoningContent += block.Thinking
			// The normalized response can safely replay one complete thinking
			// block. If an upstream ever returns multiple signed blocks in one
			// response, leave the signature empty rather than combining blocks
			// into a payload Anthropic would reject as modified.
			if thinkingBlocks == 1 {
				llmResp.ReasoningSignature = block.Signature
			} else {
				llmResp.ReasoningSignature = ""
			}
		case "text":
			llmResp.Content += block.Text
		case "tool_use":
			input := block.Input
			if input == nil {
				input = map[string]any{}
			}
			// On the OAuth path we PascalCased + mcp_-prefixed every
			// tool name on the way out (see transformAnthropicSystem)
			// so the assistant returns the same shape. Strip the
			// prefix here so AT's tool dispatcher (which registered
			// the original name) sees the call.
			name := block.Name
			if p.tokenSource != nil {
				name = restoreOAuthToolName(name, tools)
			}
			llmResp.ToolCalls = append(llmResp.ToolCalls, service.ToolCall{
				ID:        block.ID,
				Name:      name,
				Arguments: input,
			})
		}
	}

	return llmResp, nil
}

// ─── Streaming ───

// Anthropic SSE event types for streaming.
type streamEvent struct {
	Type  string          `json:"type"`
	Delta json.RawMessage `json:"delta,omitempty"`
	Usage *Usage          `json:"usage,omitempty"`

	// For content_block_start
	ContentBlock *ContentBlock `json:"content_block,omitempty"`
}

type textDelta struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type thinkingDelta struct {
	Type     string `json:"type"`
	Thinking string `json:"thinking"`
}

type toolInputDelta struct {
	Type        string `json:"type"`
	PartialJSON string `json:"partial_json"`
}

type messageDelta struct {
	StopReason string `json:"stop_reason"`
}

// messageStartBody is the top-level structure of an Anthropic message_start event.
type messageStartBody struct {
	Type    string               `json:"type"`
	Message *messageStartMessage `json:"message,omitempty"`
}

type messageStartMessage struct {
	Usage *Usage `json:"usage,omitempty"` // input_tokens on message_start
}

// ChatStream implements service.LLMStreamProvider for Anthropic's SSE format.
func (p *Provider) ChatStream(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (<-chan service.StreamChunk, http.Header, error) {
	ch, header, err := p.chatStreamOnce(ctx, model, messages, tools, opts)
	if p.retryWithRequiredCLIVersion(err) {
		return p.chatStreamOnce(ctx, model, messages, tools, opts)
	}
	return ch, header, err
}

func (p *Provider) chatStreamOnce(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (<-chan service.StreamChunk, http.Header, error) {
	if err := common.ValidateSingleChoice(opts); err != nil {
		return nil, nil, err
	}
	if model == "" {
		model = p.Model
	}

	// Rate limit before issuing the request. The release runs after the
	// stream goroutine finishes; for synchronous error paths we release
	// immediately via the helper below.
	release, err := p.limiter.Acquire(ctx, common.EstimateInputTokens(p.systemForEstimate, messages, tools))
	if err != nil {
		return nil, nil, err
	}
	releaseOnce := func() {
		if release != nil {
			release()
			release = nil
		}
	}

	reqBody := p.buildRequestBody(model, messages, tools, opts)
	reqBody["stream"] = true

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		releaseOnce()
		return nil, nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	slog.Debug("anthropic stream request",
		"model", model,
		"messages_count", len(messages),
		"tools_count", len(tools),
		"body_size", len(jsonData),
	)

	// Same OAuth-only ?beta=true switch as the Chat path. See the
	// comment in Chat() for why this matters.
	streamPath := "/v1/messages"
	if p.tokenSource != nil {
		streamPath = "/v1/messages?beta=true"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, streamPath, bytes.NewBuffer(jsonData))
	if err != nil {
		releaseOnce()
		return nil, nil, err
	}

	// If a token source is configured, get a fresh token and use Bearer auth.
	if p.tokenSource != nil {
		token, err := p.tokenSource.Token(ctx)
		if err != nil {
			releaseOnce()
			return nil, nil, fmt.Errorf("failed to get auth token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("anthropic-beta", oauthBetaHeader(model, reqBody))
		p.setOAuthHeaders(req, model)
	}

	// Log outgoing headers for debugging auth issues.
	slog.Debug("anthropic stream request headers",
		"has_auth", req.Header.Get("Authorization") != "",
		"has_x_api_key", req.Header.Get("X-Api-Key") != "",
		"has_beta", req.Header.Get("anthropic-beta") != "",
	)

	// Use the underlying HTTP client directly for streaming.
	resp, err := p.Client.HTTP.Do(req)
	if err != nil {
		releaseOnce()
		return nil, nil, fmt.Errorf("streaming request failed: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close() //nolint:errcheck
		defer releaseOnce()
		bodyData, _ := io.ReadAll(resp.Body)
		slog.Error("anthropic stream error",
			"status", resp.StatusCode,
			"response", string(bodyData),
			"model", model,
		)
		// Surface 429 (rate_limit) and 529 (overloaded) as typed
		// *RateLimitError so the gateway and agent retry loops can
		// honour Retry-After.
		if isAnthropicTransientStatus(resp.StatusCode) {
			return nil, nil, &service.RateLimitError{
				StatusCode: resp.StatusCode,
				RetryAfter: common.ParseRetryAfter(resp.Header),
				Provider:   "anthropic",
				Message:    string(bodyData),
				Underlying: fmt.Errorf("anthropic returned status %d: %s", resp.StatusCode, string(bodyData)),
			}
		}
		msg := strings.TrimSpace(string(bodyData))
		code := ""
		var envelope AnthropicResponse
		if json.Unmarshal(bodyData, &envelope) == nil {
			if envelope.Error.Message != "" {
				msg = envelope.Error.Message
			}
			code = envelope.Error.Type
		}
		underlying := fmt.Errorf("anthropic returned status %d: %s", resp.StatusCode, msg)
		return nil, nil, &service.UpstreamError{
			Provider:   "anthropic",
			StatusCode: resp.StatusCode,
			Code:       code,
			Message:    msg,
			Underlying: underlying,
		}
	}

	ch := make(chan service.StreamChunk, 64)

	go func() {
		defer close(ch)
		defer resp.Body.Close() //nolint:errcheck
		defer releaseOnce()

		// Track the current content block for tool_use streaming.
		// Anthropic streams tool input as partial JSON fragments that
		// need to be accumulated and parsed at the end.
		var currentToolID string
		var currentToolName string
		var toolInputBuf strings.Builder

		// Track whether the current content block is a thinking block.
		var inThinkingBlock bool

		// Accumulate token usage from message_start and message_delta events.
		var usage Usage
		finished := false
		sawOutput := false
		sawToolCall := false

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 10*1024*1024) // 10MB max line size (images can produce large SSE events)
		for scanner.Scan() {
			line := scanner.Text()

			// Skip empty lines and SSE comments
			if line == "" || strings.HasPrefix(line, ":") {
				continue
			}

			// We only care about data lines
			if !strings.HasPrefix(line, "data:") {
				continue
			}

			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))

			var event streamEvent
			if err := json.Unmarshal([]byte(data), &event); err != nil {
				ch <- service.StreamChunk{Error: fmt.Errorf("failed to parse SSE event: %w", err)}
				return
			}

			switch event.Type {
			case "message_start":
				// message_start contains initial usage (input_tokens).
				var msb messageStartBody
				if err := json.Unmarshal([]byte(data), &msb); err == nil && msb.Message != nil && msb.Message.Usage != nil {
					usage.InputTokens = msb.Message.Usage.InputTokens
					usage.CacheCreationInputTokens = msb.Message.Usage.CacheCreationInputTokens
					usage.CacheReadInputTokens = msb.Message.Usage.CacheReadInputTokens
				}

			case "content_block_start":
				// A new content block is starting. Track its type so deltas
				// can be routed correctly.
				if event.ContentBlock != nil {
					switch event.ContentBlock.Type {
					case "tool_use":
						currentToolID = event.ContentBlock.ID
						// Strip mcp_ prefix on OAuth path (we added it
						// going out — see transformAnthropicSystem).
						name := event.ContentBlock.Name
						if p.tokenSource != nil {
							name = restoreOAuthToolName(name, tools)
						}
						currentToolName = name
						toolInputBuf.Reset()
						inThinkingBlock = false
					case "thinking":
						inThinkingBlock = true
					default:
						inThinkingBlock = false
					}
				}

			case "content_block_delta":
				if len(event.Delta) == 0 {
					continue
				}

				// Try thinking delta first (when inside a thinking block).
				if inThinkingBlock {
					var tkd thinkingDelta
					if err := json.Unmarshal(event.Delta, &tkd); err == nil && tkd.Type == "thinking_delta" {
						sawOutput = sawOutput || tkd.Thinking != ""
						ch <- service.StreamChunk{ReasoningContent: tkd.Thinking}
						continue
					}
				}

				// Try text delta first
				var td textDelta
				if err := json.Unmarshal(event.Delta, &td); err == nil && td.Type == "text_delta" {
					sawOutput = sawOutput || td.Text != ""
					ch <- service.StreamChunk{Content: td.Text}
					continue
				}

				// Try tool input delta
				var tid toolInputDelta
				if err := json.Unmarshal(event.Delta, &tid); err == nil && tid.Type == "input_json_delta" {
					toolInputBuf.WriteString(tid.PartialJSON)
				}

			case "content_block_stop":
				// If we were accumulating tool input, parse and emit it now.
				if currentToolID != "" {
					args := map[string]any{}
					if toolInputBuf.Len() > 0 {
						if err := json.Unmarshal([]byte(toolInputBuf.String()), &args); err != nil {
							ch <- service.StreamChunk{Error: fmt.Errorf("failed to decode tool arguments for %q: %w", currentToolName, err)}
							return
						}
						if args == nil {
							ch <- service.StreamChunk{Error: fmt.Errorf("invalid tool arguments for %q: expected a JSON object", currentToolName)}
							return
						}
					}
					ch <- service.StreamChunk{
						ToolCalls: []service.ToolCall{{
							ID:        currentToolID,
							Name:      currentToolName,
							Arguments: args,
						}},
					}
					sawToolCall = true
					currentToolID = ""
					currentToolName = ""
					toolInputBuf.Reset()
				}

			case "message_delta":
				// Anthropic puts cumulative output usage beside delta, not inside it.
				if event.Usage != nil {
					usage.OutputTokens = event.Usage.OutputTokens
					usage.OutputTokensDetails = event.Usage.OutputTokensDetails
				}
				if len(event.Delta) == 0 {
					continue
				}
				var md messageDelta
				if err := json.Unmarshal(event.Delta, &md); err == nil {
					if md.StopReason != "" {
						finished = true
						// Pass the raw Anthropic stop_reason through; the gateway
						// will map it onto OpenAI's vocabulary (end_turn → stop,
						// max_tokens → length, tool_use → tool_calls,
						// stop_sequence → stop).
						ch <- service.StreamChunk{FinishReason: md.StopReason}
					}
				}

			case "message_stop":
				// Emit accumulated usage on the final event.
				chunk := service.StreamChunk{Usage: usagePtr(anthropicServiceUsage(usage))}
				if !finished {
					chunk.FinishReason = "stop"
					if sawToolCall {
						chunk.FinishReason = "tool_use"
					}
				}
				ch <- chunk
				return

			case "error":
				var errMsg struct {
					Error Error `json:"error"`
				}
				if err := json.Unmarshal([]byte(data), &errMsg); err == nil {
					msg := errMsg.Error.Message
					if msg == "" {
						msg = "unknown error"
					}
					ch <- service.StreamChunk{Error: fmt.Errorf("anthropic API error [%s]: %s", errMsg.Error.Type, msg)}
				} else {
					ch <- service.StreamChunk{Error: fmt.Errorf("anthropic stream error: %s", data)}
				}
				return
			}
		}

		if err := scanner.Err(); err != nil {
			ch <- service.StreamChunk{Error: fmt.Errorf("stream read error: %w", err)}
		} else if finished {
			// message_delta already supplied the protocol-level stop reason;
			// tolerate compatible proxies that omit the trailing message_stop.
			ch <- service.StreamChunk{Usage: usagePtr(anthropicServiceUsage(usage))}
		} else if sawOutput && !sawToolCall && currentToolID == "" {
			ch <- service.StreamChunk{
				FinishReason: "stop",
				Usage:        usagePtr(anthropicServiceUsage(usage)),
			}
		} else {
			ch <- service.StreamChunk{Error: fmt.Errorf("stream from Anthropic closed before message_stop: %w", io.ErrUnexpectedEOF)}
		}
	}()

	return common.StreamWithContext(ctx, ch, resp.Body), resp.Header, nil
}

func (p *Provider) Proxy(w http.ResponseWriter, r *http.Request, path string) error {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	baseURL := p.BaseURL
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}

	targetURL, err := url.Parse(baseURL + path)
	if err != nil {
		return fmt.Errorf("invalid target URL: %w", err)
	}
	if r.URL.RawQuery != "" {
		if targetURL.RawQuery == "" {
			targetURL.RawQuery = r.URL.RawQuery
		} else {
			targetURL.RawQuery += "&" + r.URL.RawQuery
		}
	}
	if p.tokenSource != nil && targetURL.Path == "/v1/messages" {
		q := targetURL.Query()
		if q.Get("beta") == "" {
			q.Set("beta", "true")
			targetURL.RawQuery = q.Encode()
		}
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
	r.Header.Del("Authorization")
	r.Header.Del("Cookie")
	var token, bodyModel string
	var bodyMap map[string]any
	if p.tokenSource != nil {
		token, err = p.tokenSource.Token(r.Context())
		if err != nil {
			return fmt.Errorf("get Anthropic proxy token: %w", err)
		}
		if token == "" {
			return fmt.Errorf("proxy token for Anthropic is empty")
		}
		if r.Body != nil {
			bodyBytes, readErr := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if readErr != nil {
				return fmt.Errorf("read Anthropic proxy body: %w", readErr)
			}
			r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			if json.Unmarshal(bodyBytes, &bodyMap) == nil {
				bodyModel, _ = bodyMap["model"].(string)
			}
		}
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			req := pr.Out
			req.URL = targetURL
			req.Host = targetURL.Host

			// Auth
			if p.tokenSource != nil {
				req.Header.Set("Authorization", "Bearer "+token)
				oauthFlags := oauthBetaHeader(bodyModel, bodyMap)
				// Merge beta flags for OAuth compatibility.
				beta := req.Header.Get("anthropic-beta")
				if beta != "" {
					// Merge unique flags.
					existing := strings.Split(beta, ",")
					required := strings.Split(oauthFlags, ",")
					seen := make(map[string]bool)
					var merged []string
					for _, f := range append(required, existing...) {
						f = strings.TrimSpace(f)
						if f != "" && !seen[f] {
							seen[f] = true
							merged = append(merged, f)
						}
					}
					beta = strings.Join(merged, ",")
				} else {
					beta = oauthFlags
				}
				req.Header.Set("anthropic-beta", beta)
				// Set OAuth-required headers (Stainless, session id,
				// request id, x-app, dangerous-direct-browser, etc.).
				// setOAuthHeaders also clears x-api-key for us.
				p.setOAuthHeaders(req, bodyModel)
				req.Header.Set("anthropic-version", "2023-06-01")
			} else if p.APIKey != "" {
				req.Header.Set("x-api-key", p.APIKey)
				req.Header.Set("anthropic-version", "2023-06-01")
			}
		},
		ModifyResponse: common.ProxyResponseObserver(r.Context()),
		Transport:      p.Client.HTTP.Transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if err == context.Canceled {
				// Client disconnected
				return
			}
			slog.Error("proxy error", "error", err)
			http.Error(w, fmt.Sprintf("proxy error: %v", err), http.StatusBadGateway)
		},
	}

	// Disable retries for proxy requests
	ctx := ok.CtxWithRetryPolicy(r.Context(), ok.OptionRetry.WithRetryDisable())
	r = r.WithContext(ctx)

	proxy.ServeHTTP(w, r)
	return nil
}

// buildRequestBody creates the common request body for Chat and ChatStream.
func (p *Provider) buildRequestBody(model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) map[string]any {
	anthropicTools := make([]map[string]any, 0, len(tools))
	webSearchAdded := false
	for _, tool := range tools {
		// Synthetic web-search tool name → Anthropic's server-side
		// web_search tool. Mirrors the gemini adapter, which converts the
		// same names into googleSearch grounding, so an agent can declare
		// one `web_search` tool and get native internet search on both
		// providers. The search runs server-side within a single request;
		// results come back as web_search_tool_result blocks that the
		// model folds into its text answer.
		if isAnthropicBuiltinSearchName(tool.Name) {
			// Under a static API key, convert to Anthropic's server-side
			// web search (webSearchTool; a billed product available to the
			// Messages API). Under Claude Code OAuth (tokenSource != nil)
			// that server tool is NOT provisioned by the user:inference
			// scope, so the model would be handed a tool it can never
			// execute — searches silently fail and the model falls back to
			// stale training data. There we instead leave the caller's own
			// web_search tool as a normal function tool and let the agent
			// loop dispatch it as an independently configured function tool,
			// which is provider-agnostic and actually runs.
			if p.tokenSource == nil && !p.nativeSearchDisabled {
				if !webSearchAdded {
					anthropicTools = append(anthropicTools, p.webSearchTool())
					webSearchAdded = true
				}
				continue
			}
			// OAuth fall-through: emit a single web_search function tool
			// (deduped), then let the normal custom-tool path below build it.
			if webSearchAdded {
				continue
			}
			webSearchAdded = true
		}
		// Preserve native JSON Schema references and constraints. Only clean
		// annotation metadata; never apply Gemini's restrictive schema filter.
		sanitized := service.CopyJSONSchema(tool.InputSchema)
		cleanedSchema := cleanToolSchema(sanitized)
		anthropicTools = append(anthropicTools, map[string]any{
			"name":         tool.Name,
			"description":  tool.Description,
			"input_schema": cleanedSchema,
		})
	}

	// Extract system messages — Anthropic uses a top-level "system" parameter
	// rather than including system messages in the messages array.
	var systemPrompt string
	var filteredMessages []service.Message
	for _, msg := range messages {
		if msg.Role == "system" {
			if s, ok := msg.Content.(string); ok {
				if systemPrompt != "" {
					systemPrompt += "\n"
				}
				systemPrompt += s
			}
		} else {
			filteredMessages = append(filteredMessages, msg)
		}
	}

	// OAuth via Claude Code beta requires a system identity prefix.
	// Inject it if not already present.
	if p.tokenSource != nil {
		if !strings.Contains(systemPrompt, claudeCodeSystemIdentity) {
			if systemPrompt != "" {
				systemPrompt = claudeCodeSystemIdentity + "\n" + systemPrompt
			} else {
				systemPrompt = claudeCodeSystemIdentity
			}
		}
	}

	// Anthropic requires messages to strictly alternate between user and assistant.
	// Merge consecutive messages with the same role into a single message.
	filteredMessages = mergeConsecutiveMessages(filteredMessages)

	// Convert content blocks to raw maps so we control exactly which fields
	// are present.  Anthropic requires "input" on tool_use blocks, but Go's
	// omitempty drops empty maps, so struct serialization can't guarantee it.
	for i := range filteredMessages {
		filteredMessages[i].Content = convertContent(filteredMessages[i].Content)
	}

	// Re-run the orphan + adjacency repair AFTER the merge+convert
	// step. The loop governor already calls loopgov.RepairToolPairs
	// on the windowed slice, but mergeConsecutiveMessages can
	// re-introduce adjacency orphans: if loopgov dropped a user
	// tool_result that sat between two assistant messages, those
	// assistants now collapse into one — leaving the kept tool_use
	// blocks no longer immediately followed by their matching
	// tool_result. Anthropic rejects the request with "tool_use ids
	// were found without tool_result blocks immediately after... must
	// have a corresponding tool_result block in the next message".
	// Trailing assistant tool_use messages with no following user
	// message at all (e.g. interrupted resumed conversations) hit the
	// same error. We coerce the post-merge slice into the []any shape
	// repairToolPairsAny operates on so this protection runs on every
	// path, not just OAuth (transformAnthropicSystem also calls the
	// same function later for OAuth-specific reasons; the second pass
	// is idempotent).
	msgsAnyForRepair := make([]any, 0, len(filteredMessages))
	for _, m := range filteredMessages {
		msgsAnyForRepair = append(msgsAnyForRepair, map[string]any{
			"role":    m.Role,
			"content": m.Content,
		})
	}
	repaired := repairToolPairsAny(msgsAnyForRepair)
	// Rebuild filteredMessages from the repaired any-shape so
	// downstream logic (system relocation for OAuth, tool name
	// prefixing) sees the cleaned slice. The rebuild is unconditional
	// because repairToolPairsAny may mutate content blocks in place
	// even when len() is unchanged.
	filteredMessages = filteredMessages[:0]
	for _, m := range repaired {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		role, _ := mm["role"].(string)
		filteredMessages = append(filteredMessages, service.Message{
			Role:    role,
			Content: mm["content"],
		})
	}
	if len(filteredMessages) > 0 && filteredMessages[0].Role != "user" {
		filteredMessages = append([]service.Message{{Role: "user", Content: common.LeadingUserPlaceholder}}, filteredMessages...)
	}

	// Determine max_tokens: client override > explicit provider default > model
	// default. Resolve against the requested model, not just the provider's model,
	// since gateway callers can switch models on the same provider instance.
	maxTokens := p.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokensForModel(model)
	}
	if opts != nil {
		if opts.MaxCompletionTokens != nil {
			maxTokens = *opts.MaxCompletionTokens
		} else if opts.MaxTokens != nil {
			maxTokens = *opts.MaxTokens
		}
	}

	reqBody := map[string]any{
		"model":      model,
		"max_tokens": maxTokens,
		"messages":   filteredMessages,
	}
	if systemPrompt != "" {
		// Always use plain string format for system prompt.
		// The array format [{"type":"text","text":"..."}] causes 400 errors
		// when combined with tools in Claude Code OAuth requests.
		reqBody["system"] = systemPrompt
	}
	if len(tools) > 0 {
		reqBody["tools"] = anthropicTools
	}

	// Apply per-request generation options.
	if opts != nil {
		if opts.Temperature != nil {
			reqBody["temperature"] = *opts.Temperature
		}
		// Only Anthropic's own tiers: OpenAI's ("priority", "flex", …) would
		// be refused, which matters when a fallback chain crosses families.
		if opts.ServiceTier == "auto" || opts.ServiceTier == "standard_only" {
			reqBody["service_tier"] = opts.ServiceTier
		}
		if opts.TopP != nil {
			reqBody["top_p"] = *opts.TopP
		}
		if len(opts.Stop) > 0 {
			reqBody["stop_sequences"] = opts.Stop
		}

		// Translate tool_choice to Anthropic's shape.
		// OpenAI accepts: "none" | "auto" | "required" | {type:"function",function:{name:...}}
		// Anthropic accepts: {type:"auto"} | {type:"any"} | {type:"tool", name:"..."} | {type:"none"}
		if opts.ToolChoice != nil && len(tools) > 0 {
			if tc := translateAnthropicToolChoice(opts.ToolChoice); tc != nil {
				// Fable/Mythos 5.1+, Opus 5.5+ and Sonnet 5.5+ answer a forced
				// choice (any/tool) with a 400 on every thinking setting; auto
				// is the documented replacement and keeps the request alive.
				if (tc["type"] == "any" || tc["type"] == "tool") && service.AnthropicRejectsForcedToolUse(model) {
					tc = map[string]any{"type": "auto"}
				}
				reqBody["tool_choice"] = tc
			}
		}
		// Anthropic uses the inverse: disable_parallel_tool_use
		if opts.ParallelToolCalls != nil {
			tc, _ := reqBody["tool_choice"].(map[string]any)
			if tc == nil {
				tc = map[string]any{"type": "auto"}
			}
			tc["disable_parallel_tool_use"] = !*opts.ParallelToolCalls
			reqBody["tool_choice"] = tc
		}

		// response_format: json_schema uses native structured outputs
		// (output_config.format) on models that support them, so the API
		// guarantees schema-valid JSON. Older models, MiniMax and plain
		// json_object keep the best-effort system-prompt instruction.
		if format := anthropicNativeOutputFormat(model, opts.ResponseFormat); format != nil && !p.structuredOutputsDisabled {
			outputConfig(reqBody)["format"] = format
		} else if jsonInstr := anthropicResponseFormatInstruction(opts.ResponseFormat); jsonInstr != "" {
			existing, _ := reqBody["system"].(string)
			if existing != "" {
				reqBody["system"] = existing + "\n\n" + jsonInstr
			} else {
				reqBody["system"] = jsonInstr
			}
		}

		// Thinking / extended thinking support.
		// Direct thinking config takes precedence over reasoning_effort mapping.
		// between_tools (Sonnet 5.5) skips up-front thinking and, like
		// adaptive, is steered by effort; the API rejects it at xhigh/max.
		// Always-thinking models (Fable, Mythos, Opus/Sonnet 5.5+) reject
		// "disabled", and only Sonnet 5.5 takes "between_tools". A type the
		// model rejects becomes the closest one it accepts instead of a 400
		// (a fallback chain can land on such a model): between_tools, then
		// disabled, then adaptive thinking at low effort, the documented way
		// to think least on a model that always thinks.
		thinkingType := ""
		if opts.Thinking != nil {
			thinkingType = opts.Thinking.Type
			if (thinkingType == "disabled" || thinkingType == "between_tools") && !service.AnthropicAcceptsThinkingType(model, thinkingType) {
				switch {
				case service.AnthropicAcceptsThinkingType(model, "between_tools"):
					thinkingType = "between_tools"
				case service.AnthropicAcceptsThinkingType(model, "disabled"):
					thinkingType = "disabled"
				default:
					thinkingType = "adaptive"
				}
			}
		}
		if thinkingType == "adaptive" && opts.Thinking.Type != "adaptive" {
			reqBody["thinking"] = map[string]any{"type": "adaptive"}
			effort := opts.ReasoningEffort
			if opts.Thinking.Type == "disabled" || effort == "" || effort == "none" || effort == "minimal" {
				effort = "low"
			}
			outputConfig(reqBody)["effort"] = effort
		} else if thinkingType == "between_tools" && opts.Thinking.Type != "between_tools" {
			// between_tools is rejected above high effort.
			reqBody["thinking"] = map[string]any{"type": "between_tools"}
			if effort := opts.ReasoningEffort; effort != "" && effort != "xhigh" && effort != "max" {
				outputConfig(reqBody)["effort"] = effort
			}
		} else if thinkingType == "adaptive" || thinkingType == "disabled" || thinkingType == "between_tools" {
			reqBody["thinking"] = map[string]any{"type": thinkingType}
			if thinkingType != "disabled" && opts.ReasoningEffort != "" {
				outputConfig(reqBody)["effort"] = opts.ReasoningEffort
			}
		} else if opts.Thinking != nil && opts.Thinking.Type == "enabled" {
			budget := opts.Thinking.BudgetTokens
			if budget <= 0 {
				budget = 10000 // sensible default
			}
			reqBody["thinking"] = map[string]any{
				"type":          "enabled",
				"budget_tokens": budget,
			}
			// Anthropic requires max_tokens >= budget_tokens for thinking models.
			// Ensure we have enough headroom for the actual response.
			if maxTokens < budget+1024 {
				reqBody["max_tokens"] = budget + 1024
			}
		} else if opts.ReasoningEffort != "" {
			switch {
			case service.AnthropicThinkingMode(model) == "adaptive" || service.MiniMaxThinkingMode(model) == "effort":
				// Claude 4.6+ steers thinking with output_config.effort; 4.7+
				// rejects {type: enabled} outright. Adaptive thinking is
				// accepted by every model in this class. MiniMax-M3.1-Flash
				// takes the same pair on its Anthropic-compatible API.
				reqBody["thinking"] = map[string]any{"type": "adaptive"}
				outputConfig(reqBody)["effort"] = opts.ReasoningEffort
			case service.MiniMaxThinkingMode(model) == "adaptive":
				// MiniMax-M3 can only switch adaptive thinking on; it has no
				// depth control and thinking budgets are not accepted.
				reqBody["thinking"] = map[string]any{"type": "adaptive"}
			default:
				// Extended-thinking models take a token budget instead.
				var budget int
				switch opts.ReasoningEffort {
				case "low":
					budget = 2048
				case "medium":
					budget = 8192
				case "high":
					budget = 24576
				}
				if budget > 0 {
					reqBody["thinking"] = map[string]any{
						"type":          "enabled",
						"budget_tokens": budget,
					}
					// Ensure max_tokens accommodates the thinking budget.
					if maxTokens < budget+1024 {
						reqBody["max_tokens"] = budget + 1024
					}
				}
			}
		}
	}

	// OAuth user:inference scope requires extended thinking for Claude 4.x
	// Sonnet/Opus models. If thinking was not already configured above,
	// auto-enable it with a sensible default budget.
	if p.tokenSource != nil {
		if _, hasThinking := reqBody["thinking"]; !hasThinking && modelRequiresThinking(model) {
			if service.AnthropicThinkingMode(model) == "adaptive" {
				reqBody["thinking"] = map[string]any{"type": "adaptive"}
			} else {
				budget := 10000
				reqBody["thinking"] = map[string]any{
					"type":          "enabled",
					"budget_tokens": budget,
				}
				if maxTokens < budget+1024 {
					reqBody["max_tokens"] = budget + 1024
				}
			}
		}
	}

	// Claude 5+ omits thinking text unless display is "summarized", so a
	// stream shows nothing for minutes while the model thinks. Ask for the
	// summary (no extra cost) unless the caller chose a display or turned
	// thinking off. Kept constant per model: changing display breaks the
	// prompt cache.
	thinkingBlock, _ := reqBody["thinking"].(map[string]any)
	if opts != nil && opts.Thinking != nil && opts.Thinking.Display != "" {
		if thinkingBlock == nil && service.AnthropicThinkingMode(model) == "adaptive" {
			thinkingBlock = map[string]any{"type": "adaptive"}
			reqBody["thinking"] = thinkingBlock
		}
		if thinkingBlock != nil && thinkingBlock["type"] != "disabled" {
			thinkingBlock["display"] = opts.Thinking.Display
		}
	} else if service.AnthropicHidesThinkingByDefault(model) {
		switch {
		case thinkingBlock == nil:
			reqBody["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
		case thinkingBlock["type"] != "disabled":
			thinkingBlock["display"] = "summarized"
		}
	}

	// OAuth path: rewrite the body to match Claude Code's wire format
	// exactly (billing-text system block, identity-prefix-as-its-own-
	// entry, third-party system relocated to first user message,
	// PascalCase mcp_ tool names, repaired tool_use/tool_result pairs).
	// Without this, Anthropic's OAuth billing pipeline classifies the
	// caller as "external" traffic and applies aggressive rate limits
	// regardless of the user's Claude Pro/Max plan — that's the root
	// cause of the empty-body 429s users were hitting on this path.
	//
	// We have to coerce messages from []service.Message to []any first
	// so transformAnthropicSystem can mutate map entries in place; the
	// service.Message struct doesn't carry the cache_control / billing
	// fields we need to manipulate.
	if p.tokenSource != nil {
		// Convert messages slice to []any so the transform can mutate.
		msgsAny := make([]any, 0, len(filteredMessages))
		for _, m := range filteredMessages {
			msgsAny = append(msgsAny, map[string]any{
				"role":    m.Role,
				"content": m.Content,
			})
		}
		reqBody["messages"] = msgsAny

		// Convert tools to []any too so the transform's tools loop can
		// mutate the names in place.
		if t, ok := reqBody["tools"].([]map[string]any); ok {
			toolsAny := make([]any, len(t))
			for i, x := range t {
				toolsAny[i] = x
			}
			reqBody["tools"] = toolsAny
		}

		entrypoint := claudeCodeEntrypoint
		transformAnthropicSystem(reqBody, claudeCodeVersion(), entrypoint)
	}

	// Default-on prompt caching: install ephemeral cache_control markers
	// on the system block, all tools (single marker on the last one), and
	// the last few message turns. This is a no-op on models that don't
	// support caching, and reduces cost ~90% on repeated system prompts /
	// tool definitions for models that do.
	//
	// Skip only when the operator explicitly disabled it. Claude Code OAuth
	// enables prompt caching through a beta header, but still requires explicit
	// cache_control breakpoints in the request body.
	if !p.promptCachingDisabled {
		installPromptCacheMarkers(reqBody, p.cacheTTL)
	}

	// extra_body is merged last so callers can override our keys. This is
	// the litellm-style escape hatch for Anthropic-native fields we don't
	// surface (cache_control on tools, beta toggles, citations, …).
	if opts != nil {
		for k, v := range opts.ExtraBody {
			reqBody[k] = v
		}
	}

	return reqBody
}

// installPromptCacheMarkers attaches `cache_control: {type: "ephemeral"}`
// to the system block, the last tool, and the last message content block.
// Idempotent — re-running does nothing if a marker is already present.
func installPromptCacheMarkers(reqBody map[string]any, ttl string) {
	cacheMark := map[string]any{"type": "ephemeral"}
	if ttl != "" {
		cacheMark["ttl"] = ttl
	}

	// System: convert string to [{type:"text", text:"...", cache_control: ...}]
	switch sys := reqBody["system"].(type) {
	case string:
		if sys != "" {
			reqBody["system"] = []any{map[string]any{
				"type":          "text",
				"text":          sys,
				"cache_control": cacheMark,
			}}
		}
	case []any:
		// Already an array — mark the last block if no marker present.
		if n := len(sys); n > 0 {
			if last, ok := sys[n-1].(map[string]any); ok {
				if _, has := last["cache_control"]; !has {
					last["cache_control"] = cacheMark
				}
			}
		}
	case []map[string]any:
		if n := len(sys); n > 0 {
			last := sys[n-1]
			if _, has := last["cache_control"]; !has {
				last["cache_control"] = cacheMark
			}
		}
	}

	// Tools: mark the last tool to cache the whole tool definition block.
	if tools, ok := reqBody["tools"].([]map[string]any); ok && len(tools) > 0 {
		last := tools[len(tools)-1]
		if _, has := last["cache_control"]; !has {
			last["cache_control"] = cacheMark
		}
	} else if toolsAny, ok := reqBody["tools"].([]any); ok && len(toolsAny) > 0 {
		if last, ok := toolsAny[len(toolsAny)-1].(map[string]any); ok {
			if _, has := last["cache_control"]; !has {
				last["cache_control"] = cacheMark
			}
		}
	}

	// Messages: mark the LAST content block on the LAST message.
	// Anthropic's prompt cache breakpoint hashes everything up to and
	// including the marked block, so putting it on the last message
	// caches the full conversation prefix for the next turn.
	switch m := reqBody["messages"].(type) {
	case []service.Message:
		if len(m) == 0 {
			return
		}
		markMessageContent(m[len(m)-1].Content, cacheMark, func(content any) {
			m[len(m)-1].Content = content
		})
		reqBody["messages"] = m
	case []any:
		if len(m) == 0 {
			return
		}
		last, ok := m[len(m)-1].(map[string]any)
		if !ok {
			return
		}
		markMessageContent(last["content"], cacheMark, func(content any) {
			last["content"] = content
		})
	default:
		return
	}
}

func markMessageContent(content any, cacheMark map[string]any, set func(any)) {
	switch c := content.(type) {
	case string:
		if c != "" {
			set([]any{map[string]any{
				"type":          "text",
				"text":          c,
				"cache_control": cacheMark,
			}})
		}
	default:
		blocks := contentToAnySlice(content)
		if n := len(blocks); n > 0 {
			if last, ok := blocks[n-1].(map[string]any); ok {
				if _, has := last["cache_control"]; !has {
					last["cache_control"] = cacheMark
				}
			}
		}
	}
}

// mergeConsecutiveMessages merges adjacent messages that share the same role.
// Anthropic requires strict user/assistant alternation. When two or more
// consecutive messages have the same role, their content is concatenated
// (strings joined with newlines, content-block arrays appended).
func mergeConsecutiveMessages(msgs []service.Message) []service.Message {
	if len(msgs) <= 1 {
		return msgs
	}

	merged := make([]service.Message, 0, len(msgs))
	merged = append(merged, msgs[0])

	for i := 1; i < len(msgs); i++ {
		last := &merged[len(merged)-1]
		if msgs[i].Role == last.Role {
			// Same role — merge content.
			last.Content = mergeContent(last.Content, msgs[i].Content)
		} else {
			merged = append(merged, msgs[i])
		}
	}

	return merged
}

// mergeContent combines two message Content values.
// Content can be a string or []ContentBlock (or []any after conversion).
func mergeContent(a, b any) any {
	aStr, aIsStr := a.(string)
	bStr, bIsStr := b.(string)

	if aIsStr && bIsStr {
		return aStr + "\n" + bStr
	}

	// Convert both to slices and concatenate.
	aSlice := contentToSlice(a)
	bSlice := contentToSlice(b)
	return append(aSlice, bSlice...)
}

// contentToSlice normalizes message content to a []any slice.
func contentToSlice(c any) []any {
	switch v := c.(type) {
	case string:
		return []any{map[string]any{"type": "text", "text": v}}
	case []any:
		return v
	case []service.ContentBlock:
		// Convert each block to its final map form so that subsequent
		// merging/marshalling never sees a raw ContentBlock struct (whose
		// Input map[string]any `json:"input,omitempty"` tag would drop an
		// empty-but-required "input" field on tool_use blocks, causing
		// Anthropic/MiniMax to reject the request with
		// "invalid function arguments json string").
		out := make([]any, len(v))
		for i, b := range v {
			out[i] = contentBlockToMap(b)
		}
		return out
	default:
		return []any{c}
	}
}

// cleanToolSchema removes the JSON Schema metadata "title" field that some
// MCP providers include (e.g., "title": "text_to_audioArguments") but which
// Anthropic's API may not accept. It only removes "title" from schema
// definition objects (those that have a "type" key), NOT from the "properties"
// map where "title" is a legitimate property name.
func cleanToolSchema(schema any) any {
	switch v := schema.(type) {
	case map[string]any:
		// Only remove "title" if this looks like a JSON Schema definition
		// (has "type" or "properties" key), NOT if we're inside a "properties" map.
		if _, hasType := v["type"]; hasType {
			delete(v, "title")
		} else if _, hasProps := v["properties"]; hasProps {
			delete(v, "title")
		}
		// Recursively clean nested schemas, but skip the "properties" map's
		// direct children keys (those are field names, not schema metadata).
		for key, val := range v {
			switch key {
			case "properties", "$defs", "definitions", "patternProperties":
				// Inside "properties", each value is a schema definition — clean those.
				if propsMap, ok := val.(map[string]any); ok {
					for propName, propSchema := range propsMap {
						propsMap[propName] = cleanToolSchema(propSchema)
					}
				}
			case "items", "additionalProperties", "anyOf", "oneOf", "allOf", "not", "if", "then", "else":
				v[key] = cleanToolSchema(val)
			}
		}
		return v
	case []any:
		for i, val := range v {
			v[i] = cleanToolSchema(val)
		}
		return v
	default:
		return schema
	}
}

// setOAuthHeaders adds the HTTP headers Anthropic's OAuth billing
// pipeline requires to recognise the caller as legitimate Claude Code
// traffic. Without this set Anthropic falls back to the much tighter
// "external" rate limits and 429s the user even when their plan has
// plenty of headroom.
//
// Header set mirrors opencode-claude-auth's buildRequestHeaders +
// getStainlessHeaders. The big departure from the legacy code in
// this file is that we no longer emit the `x-anthropic-billing-header`
// HTTP header — the billing string belongs in the request body's
// system[0] block (see signing.go and transformAnthropicSystem). The
// HTTP-header form was a misread of the upstream protocol that left
// the request unbilled and rate-limited.
func (p *Provider) setOAuthHeaders(req *http.Request, model string) {
	// User-Agent: matches the SDK shape Anthropic's billing pipeline
	// expects. Note the "(external, sdk-cli)" trailer — the older
	// "(external, cli)" form is treated as a different client surface
	// and gets stricter throttling.
	req.Header.Set("User-Agent", "claude-cli/"+claudeCodeVersion()+" (external, sdk-cli)")
	req.Header.Set("x-app", "cli")
	req.Header.Set("anthropic-dangerous-direct-browser-access", "true")

	// Per-session and per-request UUIDs let Anthropic correlate
	// rate-limit windows to the same caller and apply the right
	// per-session quota rather than a default per-request bucket.
	// Session ID is stable across all requests from the same Provider
	// instance (see Provider.sessionID, lazily initialised).
	req.Header.Set("X-Claude-Code-Session-Id", p.sessionID())
	req.Header.Set("x-client-request-id", newRequestUUID())

	// Stainless SDK headers. The Anthropic SDK ships with these on
	// every request; the billing pipeline uses them to identify the
	// SDK family. Plugin sets them all unconditionally.
	for k, v := range stainlessHeaders() {
		// Don't overwrite anything an upstream caller (e.g. the
		// gateway proxy) explicitly set.
		if req.Header.Get(k) == "" {
			req.Header.Set(k, v)
		}
	}

	// Defensive: ensure no stale x-api-key from a static-key code path
	// is still in the request when we're using OAuth.
	req.Header.Del("x-api-key")
}

// claudeCodeSystemIdentity is the required system identity prefix for
// Claude Code OAuth requests. Anthropic's API expects this when using
// the claude-code beta flag.
const claudeCodeSystemIdentity = "You are Claude Code, Anthropic's official CLI for Claude."

// oauthBetaHeader returns the anthropic-beta header value for OAuth requests.
//
// Tracked against the upstream Claude Code CLI (kept in sync with
// opencode-claude-auth's src/model-config.ts:baseBetas):
//   - claude-code-20250219: enables the OAuth user:inference scope
//   - oauth-2025-04-20: bearer-token request format
//   - interleaved-thinking-2025-05-14: extended thinking interleaving
//   - prompt-caching-scope-2026-01-05: prompt caching with OAuth tokens
//   - context-management-2025-06-27: server-side context management
//   - thinking-token-count-2026-05-13: streamed thinking token counts
//
// Current Claude Code does not send the claude-code, interleaved-thinking,
// or thinking-token-count betas to Haiku. Advisor and extended-cache-TTL
// flags are feature-specific and are not advertised because AT does not send
// those request fields.
func oauthBetaHeader(model string, _ map[string]any) string {
	flags := []string{
		"oauth-2025-04-20",
		"prompt-caching-scope-2026-01-05",
		"context-management-2025-06-27",
	}
	if !strings.Contains(strings.ToLower(model), "haiku") {
		flags = append([]string{
			"claude-code-20250219",
			"interleaved-thinking-2025-05-14",
			"thinking-token-count-2026-05-13",
		}, flags...)
	}
	return strings.Join(flags, ",")
}

// claudeCodeCLIVersion is the Claude CLI version we advertise on
// OAuth requests. Tracked against the upstream Claude Code CLI;
// kept in sync with the opencode-claude-auth plugin's
// src/model-config.ts:ccVersion. Anthropic's OAuth billing pipeline
// uses this value (combined with the message-text-derived suffix —
// see signing.go) to identify legitimate Claude Code traffic.
//
// Override at runtime via the ANTHROPIC_CLI_VERSION env var if
// Anthropic bumps the CLI before we publish a new release. A refusal naming
// a newer required version is also adopted automatically and the request
// retried once (adoptRequiredClaudeCodeVersion).
const claudeCodeCLIVersion = "2.1.355"

// claudeCodeEntrypoint is the cc_entrypoint value embedded in the
// billing system text block. Plugin uses "sdk-cli" (not "cli") so we
// match — the value identifies the SDK/library shape of the caller
// and Anthropic's billing pipeline treats them differently.
const claudeCodeEntrypoint = "sdk-cli"

// isAnthropicTransientStatus reports whether an upstream HTTP status
// from Anthropic warrants treatment as a transient *RateLimitError.
// 429 is the standard rate limit. 529 is Anthropic's non-standard
// "overloaded" status — empirically transient and worth retrying
// (the upstream Claude CLI and opencode-claude-auth plugin both do).
func isAnthropicTransientStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests, // 429
		529: // anthropic-specific overloaded
		return true
	}
	return false
}

// sessionID returns the per-Provider stable UUID used for the
// X-Claude-Code-Session-Id header. Created on first call and reused
// for every subsequent request from the same Provider instance,
// matching opencode-claude-auth's per-process sessionId.
func (p *Provider) sessionID() string {
	p.sessionMu.Lock()
	defer p.sessionMu.Unlock()
	if p.sessionUUID == "" {
		p.sessionUUID = newRequestUUID()
	}
	return p.sessionUUID
}

// newRequestUUID returns a new RFC 4122 v4 UUID. Used for both the
// per-session ID and the per-request `x-client-request-id` header.
// We don't pull in google/uuid for one helper — 16 random bytes with
// the right v4 marker bits is six lines.
func newRequestUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Fallback: a deterministic placeholder is still better than
		// crashing the request — Anthropic accepts any non-empty UUID.
		return "00000000-0000-0000-0000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40 // v4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

// stainlessHeaders returns the static set of `x-stainless-*` headers
// the Anthropic SDK emits. Anthropic's billing pipeline reads these to
// identify the SDK family — they're advisory but their absence is one
// of the signals the pipeline uses to flag callers as untrusted.
//
// `x-stainless-os` and `x-stainless-arch` are derived from runtime so
// the values look authentic on each host. `x-stainless-runtime` is
// always "go" rather than the JS SDK's "node" — Anthropic accepts both.
func stainlessHeaders() map[string]string {
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "MacOS"
	}
	arch := runtime.GOARCH
	return map[string]string{
		"x-stainless-arch":            arch,
		"x-stainless-lang":            "go",
		"x-stainless-os":              osName,
		"x-stainless-package-version": "0.81.0",
		"x-stainless-retry-count":     "0",
		"x-stainless-runtime":         "go",
		"x-stainless-runtime-version": runtime.Version(),
		"x-stainless-timeout":         "600",
	}
}

// modelRequiresThinking returns true for Claude 4.x Sonnet/Opus models
// that require extended thinking when used via OAuth user:inference scope.
func modelRequiresThinking(model string) bool {
	m := strings.ToLower(model)
	// Claude 4 Sonnet, Opus, and their variants (e.g. claude-sonnet-4-6,
	// claude-opus-4-6, claude-sonnet-4-20250514, etc.)
	// Haiku models and Claude 3.x do NOT require thinking.
	if strings.Contains(m, "sonnet-4") || strings.Contains(m, "opus-4") {
		return true
	}
	return false
}

// convertContent ensures tool_use content blocks always have the "input"
// field.  It converts []service.ContentBlock to []map[string]any so that
// json.Marshal cannot drop the field via omitempty.
func convertContent(content any) any {
	switch blocks := content.(type) {
	case []service.ContentBlock:
		// Keep one block-slice representation through repair, OAuth transforms,
		// and cache installation. A []map slice serializes identically but was
		// silently skipped by those []any consumers, losing conversation cache
		// breakpoints and leaving historical tool names untransformed.
		out := make([]any, 0, len(blocks))
		for _, b := range blocks {
			if block := contentBlockToMap(b); block != nil {
				out = append(out, block)
			}
		}
		return out
	case []map[string]any:
		return convertContent(contentToAnySlice(blocks))
	case []any:
		out := make([]any, 0, len(blocks))
		for _, b := range blocks {
			switch elem := b.(type) {
			case service.ContentBlock:
				// A raw struct slipped through (e.g. via mergeContent).
				// Normalize via contentBlockToMap so tool_use blocks
				// always carry an "input" object.
				if block := contentBlockToMap(elem); block != nil {
					out = append(out, block)
				}
			case map[string]any:
				elem = maps.Clone(elem)
				if elem["type"] == "thinking" {
					signature, _ := elem["signature"].(string)
					if signature == "" {
						continue
					}
					thinking, _ := elem["thinking"].(string)
					out = append(out, map[string]any{
						"type":      "thinking",
						"thinking":  thinking,
						"signature": signature,
					})
					continue
				}
				if elem["type"] == "tool_use" {
					if _, has := elem["input"]; !has {
						elem["input"] = map[string]any{}
					}
				}
				out = append(out, elem)
			default:
				out = append(out, elem)
			}
		}
		return out
	default:
		return content
	}
}

func contentBlockToMap(b service.ContentBlock) map[string]any {
	switch b.Type {
	case "thinking":
		if b.Signature == "" {
			return nil
		}
		return map[string]any{
			"type":      "thinking",
			"thinking":  b.Thinking,
			"signature": b.Signature,
		}
	case "tool_use":
		input := b.Input
		if input == nil {
			input = map[string]any{}
		}
		m := map[string]any{
			"type":  "tool_use",
			"id":    b.ID,
			"name":  b.Name,
			"input": input,
		}
		return m
	case "tool_result":
		m := map[string]any{
			"type":        "tool_result",
			"tool_use_id": b.ToolUseID,
		}
		// Anthropic accepts either a string or a block array here, so a
		// structured result is emitted natively: an image inside a tool result
		// (a browser tool's screenshot) reaches the model instead of being
		// flattened to text. A string result serializes exactly as before.
		if blocks, structured := b.ContentBlocks(); structured {
			parts := make([]any, 0, len(blocks))
			for _, part := range blocks {
				parts = append(parts, contentBlockToMap(part))
			}
			if len(parts) > 0 {
				m["content"] = parts
			}
		} else if text := b.ContentText(); text != "" {
			m["content"] = text
		}
		return m
	case "image", "document", "audio", "video":
		// Media content blocks carry their data in a Source field
		// (base64-encoded or URL reference).
		m := map[string]any{"type": b.Type}
		if b.Source != nil {
			m["source"] = b.Source
		}
		return m
	default: // "text", etc.
		m := map[string]any{"type": b.Type}
		if b.Text != "" {
			m["text"] = b.Text
		}
		return m
	}
}
