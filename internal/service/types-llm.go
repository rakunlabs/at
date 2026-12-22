package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// ─── Provider types ───

// SupportedProviderTypes is the canonical list of provider `type` strings
// accepted by the provider factory (cmd/at/main.go newProvider). Keep in
// sync with the factory switch and the UI type dropdown.
var SupportedProviderTypes = []string{
	"openai",
	"anthropic",
	"azure",
	"bedrock",
	"vertex",
	"vertex-gemini",
	"gemini",
	"cohere",
	"minimax",
	"systemone",
}

// IsSupportedProviderType reports whether t is a known provider type.
func IsSupportedProviderType(t string) bool {
	for _, s := range SupportedProviderTypes {
		if s == t {
			return true
		}
	}
	return false
}

// ─── LLM Provider Interfaces ───

// LLMProvider is the core interface for all LLM providers.
type LLMProvider interface {
	// Chat sends messages to the LLM and returns a response.
	// The model parameter allows per-request model override;
	// if empty, the provider's default model is used.
	// opts may be nil, in which case provider defaults are used.
	Chat(ctx context.Context, model string, messages []Message, tools []Tool, opts *ChatOptions) (*LLMResponse, error)
}

// LLMStreamProvider is optionally implemented by providers that support
// true server-sent event (SSE) streaming. The gateway checks for this
// interface via type assertion; if a provider doesn't implement it,
// the gateway falls back to calling Chat() and fake-streaming the result.
type LLMStreamProvider interface {
	ChatStream(ctx context.Context, model string, messages []Message, tools []Tool, opts *ChatOptions) (<-chan StreamChunk, http.Header, error)

	// Proxy forwards a raw HTTP request to the provider's API.
	// The path is relative to the provider's base URL.
	Proxy(w http.ResponseWriter, r *http.Request, path string) error
}

// ─── LLM Request Options ───

// ChatOptions contains optional per-request parameters that control
// generation behaviour. All pointer fields use nil to mean "use provider
// default". Providers ignore fields they don't support.
type ChatOptions struct {
	// MaxTokens limits the maximum number of output tokens.
	// Used by non-reasoning models (maps to max_tokens for OpenAI/Anthropic,
	// maxOutputTokens for Gemini).
	MaxTokens *int

	// MaxCompletionTokens is used by OpenAI reasoning models (o-series).
	// When set, it is sent as max_completion_tokens instead of max_tokens.
	MaxCompletionTokens *int

	// Temperature controls randomness (0.0–2.0).
	Temperature *float64

	// TopP controls nucleus sampling.
	TopP *float64

	// Stop sequences that cause the model to stop generating.
	Stop []string

	// Seed for deterministic generation (provider-dependent support).
	Seed *int

	// ResponseFormat requests a specific output format (e.g. {"type":"json_object"}).
	ResponseFormat map[string]any

	// ReasoningEffort controls thinking depth for reasoning models.
	// Agent values: "low", "medium", "high", "xhigh"; empty preserves defaults.
	// OpenAI-compatible adapters forward the value; model support varies.
	// xhigh is not mapped by the Anthropic/Gemini budget adapters.
	// For Anthropic: mapped to thinking budget (low=2048, medium=8192, high=24576).
	// For Gemini: mapped to thinkingBudget.
	ReasoningEffort string

	// Thinking enables extended thinking / chain-of-thought mode.
	// When non-nil, providers activate their native thinking mechanism.
	// This takes precedence over ReasoningEffort for Anthropic and Gemini.
	Thinking *ThinkingConfig

	// WebSearchOptions enables web search for models that support it.
	// For OpenAI: forwarded as web_search_options in the request body.
	// Currently supported by gpt-5-search-api (the gpt-4o search-preview
	// models were shut down on 2026-07-23).
	WebSearchOptions map[string]any

	// ToolChoice controls which (if any) tool the model must call.
	// Accepts the OpenAI shapes:
	//   - string: "none" | "auto" | "required"
	//   - object: {"type":"function","function":{"name":"my_tool"}}
	// Providers translate to their native shape (Anthropic tool_choice,
	// Gemini toolConfig.functionCallingConfig).
	ToolChoice any

	// ParallelToolCalls, when non-nil, controls whether the model may emit
	// multiple tool calls in a single response. Maps to OpenAI's
	// `parallel_tool_calls` and Anthropic's `disable_parallel_tool_use`
	// (inverted). Gemini accepts it via toolConfig (best-effort).
	ParallelToolCalls *bool

	// N is the requested choice count. Only 1 is representable by the current
	// provider response contract; adapters reject other values before inference.
	N *int

	// PresencePenalty (−2.0..2.0). OpenAI/Vertex passthrough.
	PresencePenalty *float64

	// FrequencyPenalty (−2.0..2.0). OpenAI/Vertex passthrough.
	FrequencyPenalty *float64

	// LogitBias maps token-id strings to bias values (−100..100).
	// OpenAI/Vertex passthrough.
	LogitBias map[string]int

	// User is an opaque end-user identifier for abuse tracking.
	// OpenAI/Vertex passthrough.
	User string

	// Logprobs requests that logprobs be returned. OpenAI/Vertex passthrough.
	Logprobs *bool

	// TopLogprobs (0..20) specifies how many top alternative tokens to return
	// alongside the chosen token. Requires Logprobs=true. OpenAI/Vertex passthrough.
	TopLogprobs *int

	// Store, Metadata, ServiceTier — newer OpenAI Platform fields.
	// Forwarded verbatim to OpenAI/Vertex; ignored elsewhere.
	Store       *bool
	Metadata    map[string]any
	ServiceTier string

	// Verbosity ("low" | "medium" | "high") steers answer length on GPT-5+.
	// Chat Completions `verbosity`, Responses `text.verbosity`.
	Verbosity string

	// PromptCacheKey routes requests sharing a prefix to the same cache. An
	// explicit key wins over the conversation key AT derives itself.
	PromptCacheKey string

	// SafetyIdentifier is OpenAI's stable end-user ID for abuse detection,
	// the successor of User.
	SafetyIdentifier string

	// ReasoningSummary ("auto" | "concise" | "detailed") and MaxToolCalls are
	// Responses API options; Chat Completions has no equivalent.
	ReasoningSummary string
	MaxToolCalls     *int

	// ExtraBody is merged into the upstream request body by every
	// provider adapter AFTER its own field mapping. Keys collide-overwrite
	// the adapter's own keys, so callers can use this to override what
	// AT would otherwise send (e.g. add Anthropic `cache_control`).
	ExtraBody map[string]any
}

// ThinkingConfig enables extended thinking / chain-of-thought.
type ThinkingConfig struct {
	// Type is "enabled", "disabled", "adaptive" or "between_tools"
	// (provider-dependent).
	Type string
	// BudgetTokens is the token budget for the thinking phase.
	// 0 means the provider should use its own default.
	BudgetTokens int
	// Display is Anthropic's thinking display ("summarized", "omitted",
	// "updates"). Empty lets the adapter choose.
	Display string
}

// ─── LLM Message & Response Types ───

// Message represents a chat message with role and content.
type Message struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // Can be string or array of content blocks
}

// ContentBlock represents a structured content block within a message.
type ContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// Thinking and Signature carry an unmodified, provider-signed reasoning
	// block when it is safe to replay during a tool-use continuation.
	Thinking  string         `json:"thinking,omitempty"`
	Signature string         `json:"signature,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     map[string]any `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	// Content is a tool_result payload: either a string or a []ContentBlock.
	//
	// It is deliberately not a plain string. A tool result may carry an image —
	// a browser tool's screenshot is the ordinary case — and a string field
	// silently discarded every non-text part on the way to the provider,
	// whatever route the request took. Use ContentText() where a flat string is
	// the correct semantic (token estimation, OpenAI-shape output) and type-
	// switch where the provider can carry structure.
	//
	// The JSON tag is unchanged and a string still marshals identically, so
	// persisted history stays readable and no migration is required.
	Content any          `json:"content,omitempty"`
	Source  *MediaSource `json:"source,omitempty"` // For media content blocks (images, documents, audio, video — Anthropic format)
	// ThoughtSignature is opaque provider reasoning state (for example Gemini's
	// thoughtSignature or Codex encrypted reasoning) that must be echoed back on
	// the corresponding tool_use block across function-calling turns.
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

// ContentText flattens Content to a string for consumers where a string is the
// correct semantic: token estimation, and providers whose tool-result field is
// textual. Structured parts contribute their text; non-text parts contribute a
// short placeholder so the reader can tell something was there rather than
// seeing a silently shorter result.
func (b ContentBlock) ContentText() string {
	switch v := b.Content.(type) {
	case nil:
		return ""
	case string:
		return v
	case []ContentBlock:
		return flattenContentBlocks(v)
	case []any:
		blocks := make([]ContentBlock, 0, len(v))
		for _, item := range v {
			if block, ok := item.(ContentBlock); ok {
				blocks = append(blocks, block)
			}
		}

		return flattenContentBlocks(blocks)
	}

	return ""
}

// ContentBlocks returns the structured form of Content, if it has one.
func (b ContentBlock) ContentBlocks() ([]ContentBlock, bool) {
	switch v := b.Content.(type) {
	case []ContentBlock:
		return v, true
	case []any:
		blocks := make([]ContentBlock, 0, len(v))
		for _, item := range v {
			block, ok := item.(ContentBlock)
			if !ok {
				return nil, false
			}
			blocks = append(blocks, block)
		}

		return blocks, true
	}

	return nil, false
}

// HasContent reports whether the block carries any tool-result payload. It
// replaces the `Content != ""` checks that a string field allowed.
func (b ContentBlock) HasContent() bool {
	switch v := b.Content.(type) {
	case string:
		return v != ""
	case []ContentBlock:
		return len(v) > 0
	case []any:
		return len(v) > 0
	}

	return false
}

func flattenContentBlocks(blocks []ContentBlock) string {
	var out strings.Builder
	for _, block := range blocks {
		switch block.Type {
		case "text", "":
			out.WriteString(block.Text)
		case "image":
			out.WriteString("[image]")
		case "document":
			out.WriteString("[document]")
		default:
			out.WriteString("[" + block.Type + "]")
		}
	}

	return out.String()
}

// MediaSource represents a media source for content blocks (images, documents, audio, video).
// Used by Anthropic-format content blocks where the source contains base64-encoded data
// or a URL reference.
type MediaSource struct {
	// Filename is adapter-only metadata for native file inputs. It is not part
	// of Anthropic's source object and must not be marshaled into that object.
	Filename  string `json:"-"`
	Type      string `json:"type"`                 // "base64" or "url"
	MediaType string `json:"media_type,omitempty"` // e.g. "image/png", "application/pdf", "audio/wav"
	Data      string `json:"data,omitempty"`       // base64-encoded data (when type="base64")
	URL       string `json:"url,omitempty"`        // URL reference (when type="url")
}

// Usage contains token usage statistics from the upstream provider.
type Usage struct {
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  int
	CacheWriteTokens int
	TotalTokens      int

	// ReasoningTokens is the number of "thinking" tokens consumed
	// (OpenAI o-series, Anthropic extended thinking, Gemini thinking).
	// These are a subset of CompletionTokens.
	ReasoningTokens int

	// AudioTokens (input side) and AudioOutputTokens (output side) capture
	// audio token counts on multimodal models. Subset of PromptTokens /
	// CompletionTokens respectively.
	AudioPromptTokens     int
	AudioCompletionTokens int

	// RequestInputTokens is the input size of the main request when the
	// counters above also include helper calls (history compaction). Rates that
	// depend on prompt length use it; zero means TotalInputTokens.
	RequestInputTokens int
}

// PricedInputTokens is the prompt length that selects a long-context rate.
func (u Usage) PricedInputTokens() int {
	if u.RequestInputTokens > 0 {
		return u.RequestInputTokens
	}
	return u.TotalInputTokens()
}

// TotalInputTokens returns all input-side tokens, including prompt-cache reads
// and writes. PromptTokens is normalized to non-cache input tokens by provider
// adapters so cost math can price each bucket independently.
func (u Usage) TotalInputTokens() int {
	return u.PromptTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// TotalTokenCount returns a populated provider total when available, otherwise
// derives the total from the normalized usage buckets.
func (u Usage) TotalTokenCount() int {
	if u.TotalTokens > 0 {
		return u.TotalTokens
	}
	return u.TotalInputTokens() + u.CompletionTokens
}

// InlineImage represents a base64-encoded image returned by a provider (e.g. Gemini).
type InlineImage struct {
	MimeType string // e.g. "image/png"
	Data     string // base64-encoded
}

// StreamChunk represents a single chunk in a streaming response.
type StreamChunk struct {
	// Content is the text delta for this chunk (may be empty).
	Content string

	// ReasoningContent is the reasoning/thinking text delta for this chunk.
	// Populated by providers that support thinking tokens (e.g. Gemini 2.5+
	// thinking models, Anthropic extended thinking).
	ReasoningContent string

	// InlineImages contains any base64-encoded images in this chunk (e.g. from Gemini image generation).
	InlineImages []InlineImage

	// ToolCalls contains tool call deltas for this chunk.
	ToolCalls []ToolCall

	// FinishReason is set on the final chunk: "stop" or "tool_calls".
	// Empty string means this is not the final chunk.
	FinishReason string

	// Usage, when non-nil, contains the final token usage statistics for
	// the entire streamed response. Providers set this on the last chunk.
	Usage *Usage

	// Error, if non-nil, indicates the stream encountered an error.
	Error error
}

// LLMResponse is the full response from an LLM provider call.
type LLMResponse struct {
	Content          string
	ReasoningContent string
	// ReasoningSignature is populated only when ReasoningContent represents one
	// complete signed block that can be replayed without modification.
	ReasoningSignature string
	InlineImages       []InlineImage
	ToolCalls          []ToolCall
	Finished           bool
	Usage              Usage
	Header             http.Header

	// FinishReason is the upstream finish reason normalised to OpenAI's
	// vocabulary: "stop" | "length" | "content_filter" | "tool_calls" |
	// "function_call". Empty string means the provider did not report one
	// (callers fall back to deriving from Finished).
	FinishReason string

	// Refusal carries the model's explanation for declining to answer. OpenAI
	// returns it instead of Content (which is then null) on structured-output
	// and safety refusals, keeping finish_reason "stop" — so without this
	// field a refusal is indistinguishable from an empty response.
	Refusal string

	// SystemFingerprint is the OpenAI `system_fingerprint` value when the
	// upstream provider reports it. Forwarded verbatim to clients.
	SystemFingerprint string

	// Logprobs, when non-nil, contains the raw logprobs object from the
	// upstream response. Forwarded verbatim to clients (OpenAI passthrough).
	Logprobs any
}

// ToolCall represents a single tool invocation within an LLM response.
type ToolCall struct {
	ID        string
	Name      string
	Arguments map[string]any
	// ThoughtSignature is opaque provider reasoning state that must be echoed
	// back in the subsequent request to preserve function-calling continuity.
	ThoughtSignature string
}

// ─── Errors ───

// UpstreamError is returned when an LLM provider responds with a non-success
// HTTP status. It preserves the upstream status and provider error code so
// callers can distinguish permanent request errors from transient failures.
type UpstreamError struct {
	Provider   string
	StatusCode int
	Code       string
	Param      string
	Message    string
	Underlying error
}

func (e *UpstreamError) Error() string {
	provider := e.Provider
	if provider == "" {
		provider = "upstream"
	}

	msg := fmt.Sprintf("%s upstream error", provider)
	if e.StatusCode != 0 {
		msg += fmt.Sprintf(" (status %d)", e.StatusCode)
	}
	if e.Code != "" {
		msg += fmt.Sprintf(" [%s]", e.Code)
	}
	if e.Param != "" {
		msg += fmt.Sprintf(" (param %s)", e.Param)
	}
	if e.Message != "" {
		msg += ": " + e.Message
	} else if e.Underlying != nil {
		msg += ": " + e.Underlying.Error()
	}
	return msg
}

func (e *UpstreamError) Unwrap() error { return e.Underlying }

// RateLimitError is returned by LLM providers when the upstream API
// responds with HTTP 429 (or an equivalent rate-limit signal). Callers
// (e.g. retry loops in org delegation) can use errors.As to detect it
// and honour the suggested RetryAfter delay.
type RateLimitError struct {
	// StatusCode is the HTTP status returned by the upstream API
	// (typically 429).
	StatusCode int

	// RetryAfter is the parsed Retry-After header value. 0 if the
	// header was missing or unparseable — in that case callers should
	// fall back to their own backoff.
	RetryAfter time.Duration

	// Provider is the upstream provider name ("anthropic", "openai", …).
	Provider string

	// Message is the upstream error message, if any.
	Message string

	// Underlying is the wrapped error from the lower layer.
	Underlying error
}

func (e *RateLimitError) Error() string {
	parts := fmt.Sprintf("%s rate_limit (status %d)", e.Provider, e.StatusCode)
	if e.RetryAfter > 0 {
		parts += fmt.Sprintf(", retry-after %s", e.RetryAfter)
	}
	if e.Message != "" {
		parts += ": " + e.Message
	}
	return parts
}

func (e *RateLimitError) Unwrap() error { return e.Underlying }

// IsRateLimitError reports whether err is or wraps a *RateLimitError.
func IsRateLimitError(err error) bool {
	var rle *RateLimitError
	return errors.As(err, &rle)
}
