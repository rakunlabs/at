package wire

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// OpenAI request/response types used by the gateway.

// ChatCompletionRequest is the OpenAI-compatible request body.
type ChatCompletionRequest struct {
	Model         string          `json:"model"`
	Messages      []OpenAIMessage `json:"messages"`
	Tools         []OpenAITool    `json:"tools,omitempty"`
	ToolChoice    json.RawMessage `json:"tool_choice,omitempty"` // string or object
	Stream        bool            `json:"stream,omitempty"`
	StreamOptions *StreamOptions  `json:"stream_options,omitempty"`

	// Generation parameters
	MaxTokens           *int            `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int            `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	N                   *int            `json:"n,omitempty"`
	Stop                json.RawMessage `json:"stop,omitempty"` // string or []string
	Seed                *int            `json:"seed,omitempty"`
	ResponseFormat      map[string]any  `json:"response_format,omitempty"`
	PresencePenalty     *float64        `json:"presence_penalty,omitempty"`
	FrequencyPenalty    *float64        `json:"frequency_penalty,omitempty"`
	LogitBias           map[string]int  `json:"logit_bias,omitempty"`
	User                string          `json:"user,omitempty"`
	Logprobs            *bool           `json:"logprobs,omitempty"`
	TopLogprobs         *int            `json:"top_logprobs,omitempty"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls,omitempty"`
	ServiceTier         string          `json:"service_tier,omitempty"`
	Store               *bool           `json:"store,omitempty"`
	Metadata            map[string]any  `json:"metadata,omitempty"`
	Verbosity           string          `json:"verbosity,omitempty"`
	PromptCacheKey      string          `json:"prompt_cache_key,omitempty"`
	SafetyIdentifier    string          `json:"safety_identifier,omitempty"`

	// Reasoning / thinking parameters
	ReasoningEffort string       `json:"reasoning_effort,omitempty"` // "low", "medium", "high"
	Thinking        *ThinkingReq `json:"thinking,omitempty"`

	// Web search (OpenAI search models)
	WebSearchOptions map[string]any `json:"web_search_options,omitempty"`

	// ─── AT extensions (litellm-inspired ergonomics) ───

	// AtFallbacks lists alternative "provider/model" IDs to try when the
	// primary fails with a retryable upstream error (429/529/5xx). Each
	// fallback gets one attempt in declared order. The actual model used
	// is reflected in the `x-at-model-used` response header.
	AtFallbacks []string `json:"at_fallbacks,omitempty"`

	// ExtraBody is merged into the upstream provider request body AFTER
	// our own field mapping. Use it to forward provider-native parameters
	// we don't surface as first-class fields (e.g. Anthropic
	// `cache_control`, Gemini `safetySettings`, OpenAI experimental flags).
	// Keys collide-overwrite our own keys.
	ExtraBody map[string]any `json:"extra_body,omitempty"`

	// MockResponse, when non-empty, short-circuits the upstream call and
	// returns a synthesized response immediately. Intended for SDK
	// integration tests so CI doesn't burn tokens. Streaming requests
	// emit a single content chunk followed by finish_reason=stop.
	MockResponse string `json:"mock_response,omitempty"`

	// TimeoutMs bounds the upstream call. When set, the gateway derives a
	// `context.WithTimeout(ctx, d)` before issuing the provider request.
	// 0 means use the inherited request context (no extra cap).
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

// ThinkingReq is the client-facing thinking configuration.
type ThinkingReq struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
	Display      string `json:"display,omitempty"`
}

// StreamOptions controls optional streaming behaviour.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type OpenAIMessage struct {
	Role       string           `json:"role"`
	Content    json.RawMessage  `json:"content"` // string or array
	ToolCalls  []OpenAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Name       string           `json:"name,omitempty"`
}

type OpenAIToolCall struct {
	Index    *int               `json:"index,omitempty"`
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function OpenAIFunctionCall `json:"function"`
	// ThoughtSignature is a Gemini-specific extension: an opaque token that
	// preserves the model's reasoning state across function-calling turns.
	// Clients must echo it back on assistant messages so the gateway can
	// restore it when rebuilding the Gemini request.
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

type OpenAIFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type OpenAITool struct {
	Type     string         `json:"type"`
	Function OpenAIFunction `json:"function"`
}

type OpenAIFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Strict      *bool          `json:"strict,omitempty"`
}

// ChatCompletionResponse is the OpenAI-compatible response body.
type ChatCompletionResponse struct {
	ID                string                 `json:"id"`
	Object            string                 `json:"object"`
	Created           int64                  `json:"created"`
	Model             string                 `json:"model"`
	Choices           []ChatCompletionChoice `json:"choices"`
	Usage             ChatCompletionUsage    `json:"usage"`
	SystemFingerprint string                 `json:"system_fingerprint,omitempty"`
	ServiceTier       string                 `json:"service_tier,omitempty"`
}

type ChatCompletionChoice struct {
	Index        int                   `json:"index"`
	Message      ChatCompletionMessage `json:"message"`
	FinishReason string                `json:"finish_reason"`
	Logprobs     any                   `json:"logprobs,omitempty"`
}

type ChatCompletionMessage struct {
	Role             string           `json:"role"`
	Content          *string          `json:"content"`
	ReasoningContent *string          `json:"reasoning_content,omitempty"`
	ToolCalls        []OpenAIToolCall `json:"tool_calls,omitempty"`
	Refusal          *string          `json:"refusal,omitempty"`
}

type ChatCompletionUsage struct {
	PromptTokens            int                                    `json:"prompt_tokens"`
	CompletionTokens        int                                    `json:"completion_tokens"`
	TotalTokens             int                                    `json:"total_tokens"`
	PromptTokensDetails     *ChatCompletionPromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *ChatCompletionCompletionTokensDetails `json:"completion_tokens_details,omitempty"`
	// AtCostCents is set only on the browser Chats endpoint: the call's cost
	// from installation pricing, absent when the model has no price.
	AtCostCents *float64 `json:"at_cost_cents,omitempty"`
}

type ChatCompletionPromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"`
	// CacheWriteTokens are prompt tokens written to the provider's cache
	// (Anthropic cache creation); the OpenRouter field name.
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	AudioTokens      int `json:"audio_tokens,omitempty"`
}

type ChatCompletionCompletionTokensDetails struct {
	ReasoningTokens          int `json:"reasoning_tokens,omitempty"`
	AudioTokens              int `json:"audio_tokens,omitempty"`
	AcceptedPredictionTokens int `json:"accepted_prediction_tokens,omitempty"`
	RejectedPredictionTokens int `json:"rejected_prediction_tokens,omitempty"`
}

// OpenAI /v1/models response types.

type ModelsResponse struct {
	Object string      `json:"object"`
	Data   []ModelData `json:"data"`
}

type ModelData struct {
	ID               string                    `json:"id"`
	Object           string                    `json:"object"`
	OwnedBy          string                    `json:"owned_by"`
	ContextLength    int                       `json:"context_length,omitempty"`
	MaxOutputTokens  int                       `json:"max_output_tokens,omitempty"`
	InputModalities  []string                  `json:"input_modalities,omitempty"`
	OutputModalities []string                  `json:"output_modalities,omitempty"`
	Capabilities     *GatewayModelCapabilities `json:"capabilities,omitempty"`
	// RoutingProfile marks an entry that is a stored model chain rather than a
	// concrete provider model. It is an AT extension on an otherwise standard
	// OpenAI object; the object stays "model" so that clients with a fixed model
	// picker — which is the reason profiles exist — actually render it.
	RoutingProfile bool `json:"at_routing_profile,omitempty"`
	// Mode is internal metadata used by richer catalog projections. Keep it off
	// the established OpenAI models response wire shape.
	Mode string `json:"-"`
}

// GatewayModelCapabilities carries optional model metadata understood by dynamic
// OpenAI-compatible catalog clients such as OmniRoute and OpenCode. These are
// extensions to the OpenAI model object; clients that only implement the
// standard shape safely ignore them.
type GatewayModelCapabilities struct {
	Vision      *bool `json:"vision,omitempty"`
	Attachment  *bool `json:"attachment,omitempty"`
	ToolCalling *bool `json:"tool_calling,omitempty"`
	Reasoning   *bool `json:"reasoning,omitempty"`
	// ReasoningEfforts is the ascending list of accepted reasoning_effort
	// values (AT extension).
	ReasoningEfforts  []string `json:"reasoning_efforts,omitempty"`
	StructuredOutput  *bool    `json:"structured_output,omitempty"`
	Temperature       *bool    `json:"temperature,omitempty"`
	ParallelToolCalls *bool    `json:"parallel_tool_calls,omitempty"`
	WebSearch         *bool    `json:"web_search,omitempty"`
	PromptCaching     *bool    `json:"prompt_caching,omitempty"`
	PDFInput          *bool    `json:"pdf_input,omitempty"`
	AudioInput        *bool    `json:"audio_input,omitempty"`
	VideoInput        *bool    `json:"video_input,omitempty"`
}

// ─── Streaming response types (SSE / chat.completion.chunk format) ───

// ChatCompletionChunk is the OpenAI-compatible streaming chunk response.
type ChatCompletionChunk struct {
	ID                string               `json:"id"`
	Object            string               `json:"object"` // "chat.completion.chunk"
	Created           int64                `json:"created"`
	Model             string               `json:"model"`
	Choices           []ChunkChoice        `json:"choices"`
	Usage             *ChatCompletionUsage `json:"usage,omitempty"`
	SystemFingerprint string               `json:"system_fingerprint,omitempty"`
	ServiceTier       string               `json:"service_tier,omitempty"`
}

// ChunkChoice represents a single choice in a streaming chunk.
type ChunkChoice struct {
	Index        int        `json:"index"`
	Delta        ChunkDelta `json:"delta"`
	FinishReason *string    `json:"finish_reason"`
}

// ChunkDelta represents the incremental content in a streaming chunk.
type ChunkDelta struct {
	Role             string           `json:"role,omitempty"`
	Content          any              `json:"content,omitempty"`
	ReasoningContent any              `json:"reasoning_content,omitempty"`
	ToolCalls        []OpenAIToolCall `json:"tool_calls,omitempty"`
}

// ─── Translation: OpenAI request → service.Message (for OpenAI-compat backends) ───

// TranslateOpenAIMessages converts OpenAI-format messages to internal service.Message
// for providers that use the OpenAI-compatible format (openai, vertex).
// Since these providers serialize messages directly via json.Marshal, we need to
// preserve the full OpenAI message structure as map[string]any.
//
// thoughtSigLookup, when non-nil, is called for tool calls that are missing a
// thought_signature. It returns the cached signature (if any) for the given
// tool call ID.  This is needed because many OpenAI-compatible clients strip
// unknown fields like thought_signature when echoing back assistant messages.
func TranslateOpenAIMessages(msgs []OpenAIMessage, thoughtSigLookup func(string) string) []service.Message {
	result := make([]service.Message, 0, len(msgs))
	for _, msg := range msgs {
		// Rebuild each message as a map to preserve the full OpenAI structure
		// when the provider serializes it in the request body.
		m := map[string]any{
			"role": msg.Role,
		}

		// If the content contains non-text blocks (images, audio, files, video),
		// pass the full content array through as-is. OpenAI and Vertex both
		// natively accept the multi-part content format.
		if hasMultiPartContent(msg.Content) {
			m["content"] = parseContentParts(msg.Content)
		} else {
			content := extractContentString(msg.Content)
			if content != "" {
				m["content"] = content
			} else if msg.Role != "assistant" {
				// For non-assistant roles, always include content even if empty
				m["content"] = ""
			}
		}

		if msg.ToolCallID != "" {
			m["tool_call_id"] = msg.ToolCallID
		}

		if len(msg.ToolCalls) > 0 {
			// Convert []OpenAIToolCall to []any so that downstream providers
			// (e.g. Gemini) can type-assert with .([]any) on the stored value.
			// Go does not allow asserting []ConcreteType to []any directly.
			tcs := make([]any, len(msg.ToolCalls))
			for i, tc := range msg.ToolCalls {
				tcMap := map[string]any{
					"id":   tc.ID,
					"type": tc.Type,
					"function": map[string]any{
						"name":      tc.Function.Name,
						"arguments": tc.Function.Arguments,
					},
				}
				sig := tc.ThoughtSignature
				// If the client omitted thought_signature, try to restore it
				// from the server-side cache.
				if sig == "" && thoughtSigLookup != nil {
					sig = thoughtSigLookup(tc.ID)
				}
				if sig != "" {
					tcMap["thought_signature"] = sig
				}
				tcs[i] = tcMap
			}
			m["tool_calls"] = tcs
		}

		if msg.Name != "" {
			m["name"] = msg.Name
		}

		result = append(result, service.Message{
			Role:    msg.Role,
			Content: m,
		})
	}
	return result
}

// ─── Translation: OpenAI request → service.Message (for Anthropic backend) ───

// TranslateOpenAIToAnthropic converts OpenAI-format messages to Anthropic-compatible
// service.Message format. This handles the structural differences:
//   - OpenAI role="tool" → Anthropic role="user" with tool_result content block
//   - OpenAI tool_calls → Anthropic tool_use content blocks
//   - OpenAI role="system" → extracted separately (Anthropic uses system parameter)
func TranslateOpenAIToAnthropic(msgs []OpenAIMessage) (systemPrompt string, messages []service.Message) {
	messages = make([]service.Message, 0, len(msgs))

	for _, msg := range msgs {
		switch msg.Role {
		case "system", "developer":
			// Preserve every instruction in order. Clients commonly send base
			// instructions and project context in separate messages.
			if text := extractContentString(msg.Content); text != "" {
				if systemPrompt != "" {
					systemPrompt += "\n\n"
				}
				systemPrompt += text
			}

		case "user":
			if hasMultiPartContent(msg.Content) {
				// Convert OpenAI multi-part content blocks to Anthropic format
				blocks := ConvertOpenAIContentToAnthropic(msg.Content)
				messages = append(messages, service.Message{
					Role:    "user",
					Content: blocks,
				})
			} else {
				messages = append(messages, service.Message{
					Role:    "user",
					Content: extractContentString(msg.Content),
				})
			}

		case "assistant":
			if len(msg.ToolCalls) > 0 {
				// Convert to Anthropic tool_use content blocks
				var blocks []service.ContentBlock
				content := extractContentString(msg.Content)
				if content != "" {
					blocks = append(blocks, service.ContentBlock{
						Type: "text",
						Text: content,
					})
				}
				for _, tc := range msg.ToolCalls {
					var args map[string]any
					if tc.Function.Arguments != "" {
						_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
					}
					// Anthropic requires "input" to be a valid JSON object.
					// If arguments were empty or failed to parse, default to {}
					// to avoid a 400 "invalid function arguments json string".
					if args == nil {
						args = map[string]any{}
					}
					blocks = append(blocks, service.ContentBlock{
						Type:  "tool_use",
						ID:    tc.ID,
						Name:  tc.Function.Name,
						Input: args,
					})
				}
				messages = append(messages, service.Message{
					Role:    "assistant",
					Content: blocks,
				})
			} else {
				messages = append(messages, service.Message{
					Role:    "assistant",
					Content: extractContentString(msg.Content),
				})
			}

		case "tool":
			// OpenAI tool results → Anthropic tool_result content blocks.
			// In Anthropic format, tool results are sent as role="user" with
			// content blocks of type "tool_result".
			// A tool result may be an array containing non-text parts — an image
			// returned by a browser tool is the ordinary case. Flattening it to
			// text discarded them silently, so structured content is preserved
			// when there is any; a plain string result is unchanged.
			block := service.ContentBlock{
				Type:      "tool_result",
				ToolUseID: msg.ToolCallID,
				Content:   extractToolResultContent(msg.Content),
			}
			// Check if the last message is already a user message with tool results
			// (Anthropic expects all tool results for a single turn in one message).
			if len(messages) > 0 {
				last := &messages[len(messages)-1]
				if last.Role == "user" {
					if blocks, ok := last.Content.([]service.ContentBlock); ok {
						last.Content = append(blocks, block)
						continue
					}
				}
			}
			messages = append(messages, service.Message{
				Role:    "user",
				Content: []service.ContentBlock{block},
			})
		}
	}

	return systemPrompt, messages
}

// ─── Translation: OpenAI tools → service.Tool ───

func TranslateOpenAITools(tools []OpenAITool) []service.Tool {
	result := make([]service.Tool, 0, len(tools))
	for _, t := range tools {
		if t.Type != "function" {
			continue
		}
		result = append(result, service.Tool{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			InputSchema: t.Function.Parameters,
			Strict:      t.Function.Strict,
		})
	}
	return result
}

// ─── Translation: ChatCompletionRequest → service.ChatOptions ───

// BuildChatOptions converts the parsed OpenAI-compatible request into the
// internal ChatOptions struct that providers consume. Returns nil if no
// generation parameters were set (i.e. all defaults).
func BuildChatOptions(req *ChatCompletionRequest) *service.ChatOptions {
	opts := &service.ChatOptions{}
	any := false

	if req.MaxTokens != nil {
		opts.MaxTokens = req.MaxTokens
		any = true
	}
	if req.MaxCompletionTokens != nil {
		opts.MaxCompletionTokens = req.MaxCompletionTokens
		any = true
	}
	if req.Temperature != nil {
		opts.Temperature = req.Temperature
		any = true
	}
	if req.TopP != nil {
		opts.TopP = req.TopP
		any = true
	}
	if req.Seed != nil {
		opts.Seed = req.Seed
		any = true
	}
	if len(req.ResponseFormat) > 0 {
		opts.ResponseFormat = req.ResponseFormat
		any = true
	}
	if req.ReasoningEffort != "" {
		opts.ReasoningEffort = req.ReasoningEffort
		any = true
	}
	if req.Thinking != nil {
		opts.Thinking = &service.ThinkingConfig{
			Type:         req.Thinking.Type,
			BudgetTokens: req.Thinking.BudgetTokens,
			Display:      req.Thinking.Display,
		}
		any = true
	}

	// Parse "stop" — can be a single string or an array of strings.
	if len(req.Stop) > 0 {
		var stopStr string
		if json.Unmarshal(req.Stop, &stopStr) == nil {
			opts.Stop = []string{stopStr}
			any = true
		} else {
			var stopArr []string
			if json.Unmarshal(req.Stop, &stopArr) == nil && len(stopArr) > 0 {
				opts.Stop = stopArr
				any = true
			}
		}
	}

	if len(req.WebSearchOptions) > 0 {
		opts.WebSearchOptions = req.WebSearchOptions
		any = true
	}

	if tc := ParseToolChoice(req.ToolChoice); tc != nil {
		opts.ToolChoice = tc
		any = true
	}

	if req.ParallelToolCalls != nil {
		opts.ParallelToolCalls = req.ParallelToolCalls
		any = true
	}

	if req.N != nil {
		opts.N = req.N
		any = true
	}
	if req.PresencePenalty != nil {
		opts.PresencePenalty = req.PresencePenalty
		any = true
	}
	if req.FrequencyPenalty != nil {
		opts.FrequencyPenalty = req.FrequencyPenalty
		any = true
	}
	if len(req.LogitBias) > 0 {
		opts.LogitBias = req.LogitBias
		any = true
	}
	if req.User != "" {
		opts.User = req.User
		any = true
	}
	if req.Logprobs != nil {
		opts.Logprobs = req.Logprobs
		any = true
	}
	if req.TopLogprobs != nil {
		opts.TopLogprobs = req.TopLogprobs
		any = true
	}
	if req.Store != nil {
		opts.Store = req.Store
		any = true
	}
	if len(req.Metadata) > 0 {
		opts.Metadata = req.Metadata
		any = true
	}
	if req.ServiceTier != "" {
		opts.ServiceTier = req.ServiceTier
		any = true
	}
	if req.Verbosity != "" {
		opts.Verbosity = req.Verbosity
		any = true
	}
	if req.PromptCacheKey != "" {
		opts.PromptCacheKey = req.PromptCacheKey
		any = true
	}
	if req.SafetyIdentifier != "" {
		opts.SafetyIdentifier = req.SafetyIdentifier
		any = true
	}
	if len(req.ExtraBody) > 0 {
		opts.ExtraBody = req.ExtraBody
		any = true
	}

	if !any {
		return nil
	}
	return opts
}

// ParseToolChoice accepts the OpenAI tool_choice shape: either a string
// ("none" | "auto" | "required") or a {"type":"function","function":{"name":...}}
// object. Returns nil when unset.
func ParseToolChoice(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		return s
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil && len(obj) > 0 {
		return obj
	}
	return nil
}

// ─── Translation: service.LLMResponse → OpenAI response ───

func BuildOpenAIResponse(id, model string, resp *service.LLMResponse) *ChatCompletionResponse {
	msg := ChatCompletionMessage{
		Role: "assistant",
	}

	if resp.Content != "" {
		content := resp.Content
		msg.Content = &content
	}

	if resp.ReasoningContent != "" {
		reasoning := resp.ReasoningContent
		msg.ReasoningContent = &reasoning
	}

	if resp.Refusal != "" {
		refusal := resp.Refusal
		msg.Refusal = &refusal
	}

	for i, tc := range resp.ToolCalls {
		idx := i
		argsJSON, _ := json.Marshal(tc.Arguments)
		msg.ToolCalls = append(msg.ToolCalls, OpenAIToolCall{
			Index:            &idx,
			ID:               tc.ID,
			Type:             "function",
			ThoughtSignature: tc.ThoughtSignature,
			Function: OpenAIFunctionCall{
				Name:      tc.Name,
				Arguments: string(argsJSON),
			},
		})
	}

	return &ChatCompletionResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []ChatCompletionChoice{
			{
				Index:        0,
				Message:      msg,
				FinishReason: NormalizeFinishReason(resp),
				Logprobs:     resp.Logprobs,
			},
		},
		Usage:             ChatCompletionUsageFromService(resp.Usage),
		SystemFingerprint: resp.SystemFingerprint,
	}
}

// MapStreamFinishReason maps an upstream stream-chunk finish reason onto
// OpenAI's vocabulary, falling back to "tool_calls" when tool calls are
// present and the reason is empty/unknown.
func MapStreamFinishReason(raw string, hasToolCalls bool) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "stop", "end_turn", "stop_sequence", "endofturn":
		// See NormalizeFinishReason: a terminator delivered together with
		// tool calls is "tool_calls", whatever the upstream called it.
		if hasToolCalls {
			return "tool_calls"
		}
		return "stop"
	case "length", "max_tokens", "max_output_tokens":
		return "length"
	case "content_filter", "safety", "blocklist", "prohibited_content", "spii", "recitation", "guardrail_intervened", "error_toxic", "refusal":
		return "content_filter"
	case "tool_calls", "tool_use", "tool_call":
		return "tool_calls"
	case "function_call":
		return "function_call"
	case "":
		if hasToolCalls {
			return "tool_calls"
		}
		return "stop"
	default:
		if hasToolCalls {
			return "tool_calls"
		}
		return "stop"
	}
}

// NormalizeFinishReason maps an upstream finish reason onto OpenAI's
// vocabulary. Falls back to deriving from resp.Finished + tool calls when
// the provider didn't report one.
func NormalizeFinishReason(resp *service.LLMResponse) string {
	if resp == nil {
		return "stop"
	}
	switch strings.ToLower(strings.TrimSpace(resp.FinishReason)) {
	case "stop", "end_turn", "stop_sequence", "endofturn":
		// A choice that carries tool_calls is "tool_calls" in the OpenAI
		// vocabulary regardless of what the upstream reported; several
		// OpenAI-compatible servers report a plain stop here and clients that
		// branch on finish_reason would never run the tools.
		if len(resp.ToolCalls) > 0 {
			return "tool_calls"
		}
		return "stop"
	case "length", "max_tokens", "max_output_tokens":
		return "length"
	case "content_filter", "safety", "blocklist", "prohibited_content", "spii", "recitation", "guardrail_intervened", "error_toxic", "refusal":
		return "content_filter"
	case "tool_calls", "tool_use", "tool_call":
		return "tool_calls"
	case "function_call":
		return "function_call"
	case "":
		// Fall through to derivation below.
	default:
		// Unknown upstream value — best-effort: if tool calls are present,
		// treat as tool_calls; otherwise stop.
		if len(resp.ToolCalls) > 0 {
			return "tool_calls"
		}
		return "stop"
	}

	// Derivation when the provider did not surface a reason.
	if len(resp.ToolCalls) > 0 || !resp.Finished {
		return "tool_calls"
	}
	return "stop"
}

func ChatCompletionUsageFromService(usage service.Usage) ChatCompletionUsage {
	out := ChatCompletionUsage{
		PromptTokens:     usage.TotalInputTokens(),
		CompletionTokens: usage.CompletionTokens,
		TotalTokens:      usage.TotalTokenCount(),
	}
	if usage.CacheReadTokens > 0 || usage.CacheWriteTokens > 0 || usage.AudioPromptTokens > 0 {
		out.PromptTokensDetails = &ChatCompletionPromptTokensDetails{
			CachedTokens:     usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens,
			AudioTokens:      usage.AudioPromptTokens,
		}
	}
	if usage.ReasoningTokens > 0 || usage.AudioCompletionTokens > 0 {
		out.CompletionTokensDetails = &ChatCompletionCompletionTokensDetails{
			ReasoningTokens: usage.ReasoningTokens,
			AudioTokens:     usage.AudioCompletionTokens,
		}
	}
	return out
}

func ChatCompletionUsagePtrFromService(usage service.Usage) *ChatCompletionUsage {
	out := ChatCompletionUsageFromService(usage)
	return &out
}

// ─── Helpers ───

// parseDataURL splits a data URI (e.g. "data:image/png;base64,iVBOR...") into
// its MIME type and base64-encoded data. Returns empty strings if not a data URI.
func parseDataURL(url string) (mimeType, data string) {
	if !strings.HasPrefix(url, "data:") {
		return "", ""
	}
	rest := strings.TrimPrefix(url, "data:")
	parts := strings.SplitN(rest, ",", 2)
	if len(parts) != 2 {
		return "", ""
	}
	meta := strings.TrimSuffix(parts[0], ";base64")
	return meta, parts[1]
}

// hasMultiPartContent checks whether a raw OpenAI message content contains any
// non-text content blocks (image_url, input_audio, file, video_url, etc.).
func hasMultiPartContent(raw json.RawMessage) bool {
	if len(raw) == 0 || raw[0] != '[' {
		return false
	}
	var parts []struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return false
	}
	for _, p := range parts {
		if p.Type != "" && p.Type != "text" {
			return true
		}
	}
	return false
}

// parseContentParts parses a raw OpenAI content array into []any, preserving
// all content part types (text, image_url, input_audio, file, video_url, etc.) as maps.
func parseContentParts(raw json.RawMessage) []any {
	var parts []any
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil
	}
	return parts
}

// ConvertOpenAIContentToAnthropic converts an OpenAI content array (containing
// text, image_url, input_audio, file, and video_url blocks) to Anthropic-format
// content blocks.
//
// Supported conversions:
//
//	OpenAI image_url  → Anthropic image    (base64 source)
//	OpenAI file       → Anthropic document (base64 source)
//	OpenAI input_audio → passed through as-is (let Anthropic decide)
//	OpenAI video_url   → passed through as-is (let Anthropic decide)
func ConvertOpenAIContentToAnthropic(raw json.RawMessage) []service.ContentBlock {
	var parts []map[string]any
	if err := json.Unmarshal(raw, &parts); err != nil {
		return []service.ContentBlock{{Type: "text", Text: string(raw)}}
	}

	var blocks []service.ContentBlock
	for _, p := range parts {
		partType, _ := p["type"].(string)
		switch partType {
		case "text":
			text, _ := p["text"].(string)
			blocks = append(blocks, service.ContentBlock{
				Type: "text",
				Text: text,
			})

		case "image_url":
			// OpenAI: {type:"image_url", image_url:{url:"data:image/png;base64,..."}}
			// Anthropic: {type:"image", source:{type:"base64", media_type:"image/png", data:"..."}}
			imageURL, _ := p["image_url"].(map[string]any)
			if imageURL == nil {
				continue
			}
			url, _ := imageURL["url"].(string)
			mimeType, data := parseDataURL(url)
			if data == "" {
				// Non-data URI (e.g. https:// URL) — pass through via url source type
				if url != "" {
					blocks = append(blocks, service.ContentBlock{
						Type: "image",
						Source: &service.MediaSource{
							Type: "url",
							URL:  url,
						},
					})
				}
				continue
			}
			blocks = append(blocks, service.ContentBlock{
				Type: "image",
				Source: &service.MediaSource{
					Type:      "base64",
					MediaType: mimeType,
					Data:      data,
				},
			})

		case "input_audio":
			// OpenAI: {type:"input_audio", input_audio:{data:"<base64>", format:"wav"|"mp3"}}
			// Anthropic: pass through as content block — let the provider decide.
			audio, _ := p["input_audio"].(map[string]any)
			if audio == nil {
				continue
			}
			data, _ := audio["data"].(string)
			format, _ := audio["format"].(string)
			if data == "" {
				continue
			}
			mimeType := "audio/" + format
			if format == "" {
				mimeType = "audio/wav"
			}
			blocks = append(blocks, service.ContentBlock{
				Type: "audio",
				Source: &service.MediaSource{
					Type:      "base64",
					MediaType: mimeType,
					Data:      data,
				},
			})

		case "file":
			// OpenAI: {type:"file", file:{filename:"doc.pdf", file_data:{mime_type:"application/pdf", data:"<base64>"}}}
			// Anthropic: {type:"document", source:{type:"base64", media_type:"application/pdf", data:"..."}}
			file, _ := p["file"].(map[string]any)
			if file == nil {
				continue
			}
			if dataURL, ok := file["file_data"].(string); ok {
				if mime, data := parseDataURL(dataURL); data != "" {
					blocks = append(blocks, service.ContentBlock{Type: "document", Source: &service.MediaSource{Type: "base64", MediaType: mime, Data: data}})
				}
				continue
			}
			fileData, _ := file["file_data"].(map[string]any)
			if fileData == nil {
				continue
			}
			mimeType, _ := fileData["mime_type"].(string)
			data, _ := fileData["data"].(string)
			if data == "" {
				continue
			}
			blocks = append(blocks, service.ContentBlock{
				Type: "document",
				Source: &service.MediaSource{
					Type:      "base64",
					MediaType: mimeType,
					Data:      data,
				},
			})

		case "video_url":
			// OpenAI: {type:"video_url", video_url:{url:"data:video/mp4;base64,..."}}
			// Pass through as video content block — let the provider decide.
			videoURL, _ := p["video_url"].(map[string]any)
			if videoURL == nil {
				continue
			}
			url, _ := videoURL["url"].(string)
			mimeType, data := parseDataURL(url)
			if data == "" {
				continue
			}
			blocks = append(blocks, service.ContentBlock{
				Type: "video",
				Source: &service.MediaSource{
					Type:      "base64",
					MediaType: mimeType,
					Data:      data,
				},
			})
		}
	}

	if len(blocks) == 0 {
		return []service.ContentBlock{{Type: "text", Text: string(raw)}}
	}
	return blocks
}

// extractToolResultContent turns an OpenAI tool message's content into either a
// string or a []service.ContentBlock.
//
// extractContentString, which this replaces on the tool path, concatenated only
// `type: "text"` parts and dropped everything else without a trace. That is a
// real loss: OpenAI-shape clients send tool results containing images, and the
// discarded part never reached a provider that could have used it.
//
// A string stays a string, and an array of text-only parts collapses to the same
// concatenation as before, so nothing about existing traffic changes shape. Only
// a genuinely multimodal result becomes structured.
func extractToolResultContent(raw json.RawMessage) any {
	if len(raw) == 0 {
		return ""
	}

	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}

	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
		Source *service.MediaSource `json:"source"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return string(raw)
	}

	blocks := make([]service.ContentBlock, 0, len(parts))
	multimodal := false
	for _, p := range parts {
		switch {
		case p.Type == "text" || p.Type == "":
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: p.Text})
		case p.Source != nil:
			// Already in Anthropic block form.
			blocks = append(blocks, service.ContentBlock{Type: p.Type, Source: p.Source})
			multimodal = true
		case p.ImageURL != nil && p.ImageURL.URL != "":
			if source := MediaSourceFromURL(p.ImageURL.URL); source != nil {
				blocks = append(blocks, service.ContentBlock{Type: "image", Source: source})
				multimodal = true
			}
		}
	}

	if !multimodal {
		// Preserve the historical shape exactly for text-only results.
		var text string
		for _, b := range blocks {
			text += b.Text
		}

		return text
	}

	return blocks
}

// MediaSourceFromURL converts an OpenAI image_url to an Anthropic media source.
// A data URL becomes inline base64; anything else is passed through as a URL
// reference for the providers that accept one.
func MediaSourceFromURL(url string) *service.MediaSource {
	if strings.HasPrefix(url, "data:") {
		meta, data, found := strings.Cut(strings.TrimPrefix(url, "data:"), ",")
		if !found {
			return nil
		}
		mediaType, encoding, _ := strings.Cut(meta, ";")
		if encoding != "base64" || data == "" {
			return nil
		}

		return &service.MediaSource{Type: "base64", MediaType: mediaType, Data: data}
	}

	return &service.MediaSource{Type: "url", URL: url}
}

// extractContentString extracts a plain string from OpenAI message content.
// Content can be a JSON string or an array of content parts.
func extractContentString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}

	// Try as string first
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}

	// Try as array of content parts
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var result string
		for _, p := range parts {
			if p.Type == "text" {
				result += p.Text
			}
		}
		return result
	}

	// Fallback: return raw string
	return string(raw)
}

// GenerateChatID creates a simple unique ID for chat completion responses.
func GenerateChatID() string {
	return fmt.Sprintf("chatcmpl-%s", ulid.Make().String())
}
