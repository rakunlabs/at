package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/gateway/wire"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// ─── OpenAI Responses API (stateless compatibility layer) ───
//
// POST /v1/responses is translated onto the same provider adapters as
// chat.completions, sync and streaming.
//
// Supported:
//   - string or item-array `input`: messages (text, image, file, audio parts),
//     function_call / custom_tool_call and their outputs (string or content
//     array), encrypted reasoning items
//   - `instructions`, `tools` (function and custom; custom tools are exposed
//     to providers as one-string-argument functions and returned as
//     custom_tool_call items), `tool_choice` including allowed_tools
//   - `temperature`, `top_p`, `max_output_tokens`, `parallel_tool_calls`,
//     `seed`, `metadata`, `user`, `reasoning.{effort,summary}`,
//     `text.{format,verbosity}`, `service_tier`, `prompt_cache_key`,
//     `safety_identifier`, `max_tool_calls` (forwarded where the provider
//     takes them)
//   - streaming with sequence numbers, content parts, reasoning summary
//     deltas and response.incomplete
//
// Not supported (no server-side state): `previous_response_id`,
// `conversation`, `background`, `item_reference` inputs and stored responses.
// OpenAI-hosted tools (web_search, file_search, code_interpreter, computer,
// shell, mcp, …) are not offered, and their call items in the input are
// skipped.

// responsesRequest is the OpenAI Responses API request body.
type responsesRequest struct {
	Model              string              `json:"model"`
	Input              json.RawMessage     `json:"input"` // string OR []InputItem
	Instructions       string              `json:"instructions,omitempty"`
	Tools              []responsesTool     `json:"tools,omitempty"`
	ToolChoice         json.RawMessage     `json:"tool_choice,omitempty"`
	Temperature        *float64            `json:"temperature,omitempty"`
	TopP               *float64            `json:"top_p,omitempty"`
	MaxOutputTokens    *int                `json:"max_output_tokens,omitempty"`
	ParallelToolCalls  *bool               `json:"parallel_tool_calls,omitempty"`
	Seed               *int                `json:"seed,omitempty"`
	Metadata           map[string]any      `json:"metadata,omitempty"`
	User               string              `json:"user,omitempty"`
	Stream             bool                `json:"stream,omitempty"`
	Store              *bool               `json:"store,omitempty"`
	PreviousResponseID string              `json:"previous_response_id,omitempty"`
	Conversation       json.RawMessage     `json:"conversation,omitempty"`
	Background         *bool               `json:"background,omitempty"`
	Reasoning          *responsesReasoning `json:"reasoning,omitempty"`
	Text               *responsesText      `json:"text,omitempty"`
	ServiceTier        string              `json:"service_tier,omitempty"`
	PromptCacheKey     string              `json:"prompt_cache_key,omitempty"`
	SafetyIdentifier   string              `json:"safety_identifier,omitempty"`
	MaxToolCalls       *int                `json:"max_tool_calls,omitempty"`

	// AT extensions
	AtFallbacks  []string       `json:"at_fallbacks,omitempty"`
	ExtraBody    map[string]any `json:"extra_body,omitempty"`
	MockResponse string         `json:"mock_response,omitempty"`
	TimeoutMs    int            `json:"timeout_ms,omitempty"`
}

type responsesReasoning struct {
	Effort  string `json:"effort,omitempty"`  // "none" … "max"
	Summary string `json:"summary,omitempty"` // "auto" | "concise" | "detailed"
}

// Responses function tools are flat, unlike Chat Completions' nested function
// envelope. Accept the old AT nested shape as a backwards-compatible fallback.
type responsesTool struct {
	Type        string              `json:"type"`
	Name        string              `json:"name,omitempty"`
	Description string              `json:"description,omitempty"`
	Parameters  map[string]any      `json:"parameters,omitempty"`
	Strict      *bool               `json:"strict,omitempty"`
	Function    wire.OpenAIFunction `json:"function,omitempty"`
	// Format belongs to custom tools: {type:"text"} or
	// {type:"grammar", syntax:"lark"|"regex", definition:"..."}.
	Format map[string]any `json:"format,omitempty"`
}

// customToolInputKey is the single argument a custom (freeform) tool is
// exposed with. Providers only take JSON-schema tools, so the model writes the
// freeform text into this string and the gateway unwraps it again.
const customToolInputKey = "input"

// translateResponsesTools converts Responses tools into provider tools. It
// also reports the names of custom (freeform) tools, whose calls must go back
// to the client as custom_tool_call items carrying a raw string.
//
// Hosted tools (web_search, file_search, code_interpreter, computer, shell,
// mcp, …) run on OpenAI's servers and have no equivalent here; they are left
// out rather than offered as functions nobody can execute.
func translateResponsesTools(tools []responsesTool) ([]service.Tool, map[string]bool) {
	var chatTools []wire.OpenAITool
	custom := map[string]bool{}
	var customTools []service.Tool
	for _, tool := range tools {
		if tool.Type == "custom" {
			if tool.Name == "" {
				continue
			}
			custom[tool.Name] = true
			customTools = append(customTools, service.Tool{
				Name:        tool.Name,
				Description: customToolDescription(tool),
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						customToolInputKey: map[string]any{
							"type":        "string",
							"description": "The complete raw input for this tool, exactly as the tool expects it.",
						},
					},
					"required":             []any{customToolInputKey},
					"additionalProperties": false,
				},
			})
			continue
		}
		fn := tool.Function
		if tool.Name != "" {
			fn = wire.OpenAIFunction{Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters, Strict: tool.Strict}
		}
		chatTools = append(chatTools, wire.OpenAITool{Type: tool.Type, Function: fn})
	}
	return append(wire.TranslateOpenAITools(chatTools), customTools...), custom
}

// customToolDescription keeps a custom tool's grammar visible to the model,
// since the provider cannot enforce it.
func customToolDescription(tool responsesTool) string {
	description := tool.Description
	if kind, _ := tool.Format["type"].(string); kind == "grammar" {
		syntax, _ := tool.Format["syntax"].(string)
		definition, _ := tool.Format["definition"].(string)
		if definition != "" {
			if description != "" {
				description += "\n\n"
			}
			description += fmt.Sprintf("The %q argument must conform to this %s grammar:\n%s", customToolInputKey, syntax, definition)
		}
	}
	return description
}

// customToolInput recovers the freeform text of a custom tool call.
func customToolInput(arguments map[string]any) string {
	if input, ok := arguments[customToolInputKey].(string); ok {
		return input
	}
	if len(arguments) == 0 {
		return ""
	}
	raw, _ := json.Marshal(arguments)
	return string(raw)
}

// filterAllowedTools applies tool_choice {type:"allowed_tools"}: only the
// listed tools are offered and the mode becomes the plain tool choice.
func filterAllowedTools(tools []service.Tool, choice json.RawMessage) ([]service.Tool, json.RawMessage) {
	var allowed struct {
		Type  string           `json:"type"`
		Mode  string           `json:"mode"`
		Tools []map[string]any `json:"tools"`
	}
	if json.Unmarshal(choice, &allowed) != nil || allowed.Type != "allowed_tools" {
		return tools, choice
	}
	names := map[string]bool{}
	for _, t := range allowed.Tools {
		if name, _ := t["name"].(string); name != "" {
			names[name] = true
		}
	}
	filtered := slices.DeleteFunc(slices.Clone(tools), func(t service.Tool) bool { return !names[t.Name] })
	mode := allowed.Mode
	if mode == "" {
		mode = "auto"
	}
	return filtered, json.RawMessage(mustJSONString(mode))
}

type responsesText struct {
	Format    *responsesTextFormat `json:"format,omitempty"`
	Verbosity string               `json:"verbosity,omitempty"`
}

type responsesTextFormat struct {
	Type   string         `json:"type"` // "text" | "json_object" | "json_schema"
	Name   string         `json:"name,omitempty"`
	Schema map[string]any `json:"schema,omitempty"`
	Strict *bool          `json:"strict,omitempty"`
}

// responsesResponse is the OpenAI Responses API response body.
type responsesResponse struct {
	ID                string             `json:"id"`
	Object            string             `json:"object"` // "response"
	CreatedAt         int64              `json:"created_at"`
	Status            string             `json:"status"` // "completed" | "incomplete" | "failed"
	Model             string             `json:"model"`
	Output            []responsesOutItem `json:"output"`
	Usage             responsesUsage     `json:"usage"`
	Metadata          map[string]any     `json:"metadata,omitempty"`
	ParallelToolCalls *bool              `json:"parallel_tool_calls,omitempty"`
	IncompleteDetails map[string]any     `json:"incomplete_details,omitempty"`
}

// responsesOutItem is a single element of the response.output[] array.
// We emit three kinds: "message" (assistant content), "reasoning"
// (thinking summary), and "function_call" (tool invocation).
type responsesOutItem struct {
	ID      string                `json:"id"`
	Type    string                `json:"type"`
	Status  string                `json:"status,omitempty"`
	Role    string                `json:"role,omitempty"`
	Content []responsesOutContent `json:"content,omitempty"`

	// function_call fields
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	// Input is a custom_tool_call's raw text.
	Input string `json:"input,omitempty"`

	// reasoning fields
	Summary          []responsesReasoningSummary `json:"summary,omitempty"`
	EncryptedContent string                      `json:"encrypted_content,omitempty"`
}

type responsesOutContent struct {
	Type        string                `json:"type"` // "output_text" | "refusal"
	Text        string                `json:"text,omitempty"`
	Annotations []responsesAnnotation `json:"annotations,omitempty"`
}

type responsesAnnotation struct{}

type responsesReasoningSummary struct {
	Type string `json:"type"` // "summary_text"
	Text string `json:"text"`
}

type responsesUsage struct {
	InputTokens         int                          `json:"input_tokens"`
	InputTokensDetails  responsesInputTokensDetails  `json:"input_tokens_details"`
	OutputTokens        int                          `json:"output_tokens"`
	OutputTokensDetails responsesOutputTokensDetails `json:"output_tokens_details"`
	TotalTokens         int                          `json:"total_tokens"`
}

type responsesInputTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"`
}

type responsesOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`
}

// Responses handles POST /gateway/v1/responses.
func (s *Server) Responses(w http.ResponseWriter, r *http.Request) {
	auth, authErr := s.authenticateRequest(r)
	if authErr != "" {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": authErr,
				"type":    "invalid_request_error",
				"code":    "invalid_api_key",
			},
		}, http.StatusUnauthorized)
		return
	}

	rawBody, _ := io.ReadAll(r.Body)
	var req responsesRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("invalid request body: %v", err),
				"type":    "invalid_request_error",
			},
		}, http.StatusBadRequest)
		return
	}
	traceID, sessionID := auditTraceInfo(r, req.Metadata)
	traceID = gatewayTurnTrace(traceID, sessionID, auth, rawBody)
	r = withUpstreamSession(r, traceID, sessionID)
	r = r.WithContext(contextWithGuardrailToken(r.Context(), auth))

	if param, message := responsesStatefulParam(&req); param != "" {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": message,
				"type":    "invalid_request_error",
				"param":   param,
			},
		}, http.StatusBadRequest)
		return
	}

	// Mock-response short-circuit.
	if req.MockResponse != "" {
		mockResp := buildMockResponsesResponse(req.Model, req.Metadata, req.ParallelToolCalls, req.MockResponse)
		w.Header().Set("x-at-mock-response", "true")
		httpResponseJSON(w, mockResp, http.StatusOK)
		return
	}

	// A bare model name may be a routing profile. Expansion happens before
	// validation so the rest of this handler sees a concrete provider/model.
	routingProfile, routingStrategy, effectiveModel, effectiveFallbacks, profileUsable := s.expandRoutingProfileTargets(withRoutingAffinity(r.Context(), sessionID), auth, req.Model, req.AtFallbacks)
	if routingProfile != "" {
		w.Header().Set("x-at-routing-profile", routingProfile)
	}
	if !profileUsable {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("routing profile %q has no usable target for this token", routingProfile),
				"type":    "invalid_request_error",
				"param":   "model",
				"code":    "model_not_found",
			},
		}, http.StatusForbidden)
		return
	}

	providerKey, actualModel, err := parseModelID(effectiveModel)
	if err != nil {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": err.Error(),
				"type":    "invalid_request_error",
				"param":   "model",
				"code":    "model_not_found",
			},
		}, http.StatusBadRequest)
		return
	}

	if !auth.isModelAllowed(providerKey, effectiveModel) {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("token does not have access to model %q", req.Model),
				"type":    "invalid_request_error",
				"param":   "model",
				"code":    "model_not_found",
			},
		}, http.StatusForbidden)
		return
	}

	if limitMessage, resetErr := s.checkTokenLimits(r.Context(), auth); resetErr != nil {
		slog.Error("token limit check failed", "error", resetErr)
	} else if limitMessage != "" {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": limitMessage,
				"type":    "tokens",
				"code":    "rate_limit_exceeded",
			},
		}, http.StatusTooManyRequests)
		return
	}

	_, _, info, resolveErr := s.resolveModel(r.Context(), auth, effectiveModel)
	if resolveErr != nil {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": resolveErr.Error(),
				"type":    "invalid_request_error",
				"param":   "model",
				"code":    "model_not_found",
			},
		}, http.StatusNotFound)
		return
	}

	// Translate Responses input → chat.completions messages.
	chatMsgs, err := responsesInputToOpenAIMessages(req.Input, req.Instructions)
	if err != nil {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": err.Error(),
				"type":    "invalid_request_error",
				"param":   "input",
			},
		}, http.StatusBadRequest)
		return
	}

	tools, customTools := translateResponsesTools(req.Tools)
	tools, req.ToolChoice = filterAllowedTools(tools, req.ToolChoice)

	baseOpts := responsesRequestToChatOptions(&req)

	// Per-call timeout.
	callCtx, cancel := withRequestTimeout(r.Context(), req.TimeoutMs)
	defer cancel()

	// Build fallback chain. Primary is implied by req.Model (validated above
	// — info is the primary). For fallbacks we go through the chain
	// resolver and skip invalid entries.
	chain := []chatCallTarget{{
		fullModel:   effectiveModel,
		providerKey: providerKey,
		actualModel: actualModel,
		info:        info,
		strategy:    routingStrategy,
	}}
	for _, m := range effectiveFallbacks {
		pKey, actual, fInfo, ferr := s.resolveModel(r.Context(), auth, m)
		if ferr != nil {
			slog.Warn("responses fallback skipping invalid entry", "model", m, "error", ferr.Error())
			continue
		}
		chain = append(chain, chatCallTarget{
			fullModel: m, providerKey: pKey, actualModel: actual, info: fInfo, strategy: routingStrategy,
		})
	}
	var inputErr error
	if chain, inputErr = admitChainInputs(chain, wire.RequestInputModalities(chatMsgs)); inputErr != nil {
		httpResponseJSON(w, unsupportedInputBody(inputErr), http.StatusBadRequest)
		return
	}
	// This loop has no per-target error slot of its own; drop the targets
	// that cannot read the input rather than attempting them.
	chain = slices.DeleteFunc(chain, func(t chatCallTarget) bool { return t.err != nil })
	chain = s.partitionCooledTargets(chain)

	if req.Stream {
		// Streaming falls back the same way chat streaming does: response.created
		// is emitted lazily, so an upstream open failure leaves the response
		// completely unwritten and the next target can serve it invisibly.
		var streamErr error
		for i, target := range chain {
			sMessages, _ := s.buildProviderMessages(target.info.providerType, chatMsgs, nil)
			setRouteDecision(w.Header(), routingProfile, chain, target.fullModel)

			committed, err := s.handleStreamingResponses(w, r.WithContext(callCtx), auth, target.info,
				target.providerKey, target.actualModel, req.Model, req.Metadata, req.ParallelToolCalls,
				sMessages, tools, customTools, cloneChatOptions(baseOpts))
			if err == nil {
				return
			}
			streamErr = err

			if committed || callCtx.Err() != nil || !shouldFallback(err) || i == len(chain)-1 {
				break
			}
			clearStreamHeaders(w)
			slog.Warn("responses: streaming fallback advancing",
				"failed_provider", target.providerKey, "error", err)
		}

		status, body := classifyGatewayError(streamErr)
		addGatewayRateLimitHeaders(w, streamErr)
		httpResponseJSON(w, body, status)

		return
	}

	var (
		lastErr      error
		used         chatCallTarget
		resp         *service.LLMResponse
		totalLatency int64
	)
	for i, target := range chain {
		// Re-translate messages for each target because the provider type
		// can change (e.g. fallback from openai → anthropic).
		tMessages, _ := s.buildProviderMessages(target.info.providerType, chatMsgs, nil)
		opts := cloneChatOptions(baseOpts)

		callStart := time.Now()
		r2, err := callWithGatewayRetry(callCtx, target.providerKey, target.actualModel,
			target.info.RetryAfterCap(),
			func(ctx context.Context) (*service.LLMResponse, error) {
				return target.info.provider.Chat(ctx, target.actualModel, tMessages, tools, opts)
			})
		totalLatency += time.Since(callStart).Milliseconds()
		if err == nil {
			resp = r2
			used = target
			break
		}
		lastErr = err
		s.noteProviderError(target.providerKey, err)
		slog.Warn("responses provider call failed",
			"attempt", i, "provider", target.providerKey, "model", target.actualModel, "error", err)
		s.recordUsageAsync(r.Context(), auth, target.fullModel, service.Usage{}, totalLatency, "error", classifyHTTPError(err), err.Error())
		s.recordLLMCallAsync(r.Context(), llmAuditParams{
			auth: auth, source: "responses", endpoint: r.URL.Path,
			traceID: traceID, sessionID: sessionID, userField: req.User,
			requestBody: rawBody, requestedModel: req.Model, fullModel: target.fullModel,
			latencyMs: totalLatency, status: "error",
			errCode: classifyHTTPError(err), errMsg: err.Error(),
		})
		if callCtx.Err() != nil || !shouldFallback(err) {
			break
		}
	}

	if resp == nil {
		status, body := classifyGatewayError(lastErr)
		addGatewayRateLimitHeaders(w, lastErr)
		httpResponseJSON(w, body, status)
		return
	}

	s.noteProviderResponse(used.providerKey, resp.Header)
	if used.fullModel != req.Model {
		w.Header().Set("x-at-model-used", used.fullModel)
	}
	setRouteDecision(w.Header(), routingProfile, chain, used.fullModel)
	s.cacheThoughtSignatures(resp.ToolCalls)
	out := buildResponsesResponse(used.fullModel, req.Metadata, req.ParallelToolCalls, resp, customTools)
	s.recordUsageAsync(r.Context(), auth, used.fullModel, resp.Usage, totalLatency, "ok", "", "")
	if respBody, mErr := json.Marshal(out); mErr == nil {
		s.recordLLMCallAsync(r.Context(), llmAuditParams{
			auth: auth, source: "responses", endpoint: r.URL.Path,
			traceID: traceID, sessionID: sessionID, userField: req.User,
			requestBody: rawBody, responseBody: respBody,
			requestedModel: req.Model, fullModel: used.fullModel,
			usage: resp.Usage, latencyMs: totalLatency, status: "ok",
			finishReason: wire.NormalizeFinishReason(resp),
		})
	}
	httpResponseJSON(w, out, http.StatusOK)
}

// responsesStreamWriter emits the OpenAI Responses streaming protocol:
// every event carries a monotonically increasing sequence_number, output
// items get stable output_index values in the order they appear, message
// text is framed by content_part.added/done, reasoning summaries stream as
// reasoning_summary_text deltas, and custom tools stream
// custom_tool_call_input deltas instead of function arguments.
type responsesStreamWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	seq     int

	respID    string
	createdAt int64
	model     string
	metadata  map[string]any
	parallel  *bool
	committed bool

	output []responsesOutItem

	messageIndex int // -1 until the message item is opened
	messageText  strings.Builder

	reasoningIndex int // -1 until a reasoning summary item is opened
	reasoningText  strings.Builder
}

func newResponsesStreamWriter(w http.ResponseWriter, flusher http.Flusher, model string, metadata map[string]any, parallel *bool) *responsesStreamWriter {
	return &responsesStreamWriter{
		w: w, flusher: flusher,
		respID: "resp_" + wire.GenerateChatID(), createdAt: time.Now().Unix(),
		model: model, metadata: metadata, parallel: parallel,
		messageIndex: -1, reasoningIndex: -1,
	}
}

func (sw *responsesStreamWriter) envelope(status string, output []responsesOutItem) map[string]any {
	if output == nil {
		output = []responsesOutItem{}
	}
	return map[string]any{
		"id":                  sw.respID,
		"object":              "response",
		"created_at":          sw.createdAt,
		"status":              status,
		"model":               sw.model,
		"output":              output,
		"metadata":            sw.metadata,
		"parallel_tool_calls": sw.parallel,
	}
}

func (sw *responsesStreamWriter) raw(eventType string, data map[string]any) {
	data["type"] = eventType
	data["sequence_number"] = sw.seq
	sw.seq++
	buf, _ := json.Marshal(data)
	_, _ = fmt.Fprintf(sw.w, "event: %s\ndata: %s\n\n", eventType, buf)
	sw.flusher.Flush()
}

// emit writes an event, opening the response first. response.created is
// emitted lazily so an upstream open failure leaves the response unwritten
// and the fallback chain can advance.
func (sw *responsesStreamWriter) emit(eventType string, data map[string]any) {
	if !sw.committed {
		sw.committed = true
		sw.raw("response.created", map[string]any{"response": sw.envelope("in_progress", nil)})
		sw.raw("response.in_progress", map[string]any{"response": sw.envelope("in_progress", nil)})
	}
	sw.raw(eventType, data)
}

func (sw *responsesStreamWriter) addItem(item responsesOutItem) int {
	sw.output = append(sw.output, item)
	index := len(sw.output) - 1
	sw.emit("response.output_item.added", map[string]any{"output_index": index, "item": item})
	return index
}

func (sw *responsesStreamWriter) doneItem(index int) {
	sw.output[index].Status = "completed"
	sw.emit("response.output_item.done", map[string]any{"output_index": index, "item": sw.output[index]})
}

func (sw *responsesStreamWriter) reasoningDelta(text string) {
	if text == "" {
		return
	}
	if sw.reasoningIndex < 0 {
		sw.reasoningIndex = sw.addItem(responsesOutItem{
			ID: "rs_" + wire.GenerateChatID(), Type: "reasoning", Summary: []responsesReasoningSummary{},
		})
		sw.emit("response.reasoning_summary_part.added", map[string]any{
			"item_id": sw.output[sw.reasoningIndex].ID, "output_index": sw.reasoningIndex, "summary_index": 0,
			"part": responsesReasoningSummary{Type: "summary_text", Text: ""},
		})
	}
	sw.reasoningText.WriteString(text)
	sw.emit("response.reasoning_summary_text.delta", map[string]any{
		"item_id": sw.output[sw.reasoningIndex].ID, "output_index": sw.reasoningIndex, "summary_index": 0, "delta": text,
	})
}

func (sw *responsesStreamWriter) closeReasoning() {
	if sw.reasoningIndex < 0 {
		return
	}
	index := sw.reasoningIndex
	sw.reasoningIndex = -1
	item := &sw.output[index]
	part := responsesReasoningSummary{Type: "summary_text", Text: sw.reasoningText.String()}
	sw.emit("response.reasoning_summary_text.done", map[string]any{
		"item_id": item.ID, "output_index": index, "summary_index": 0, "text": part.Text,
	})
	sw.emit("response.reasoning_summary_part.done", map[string]any{
		"item_id": item.ID, "output_index": index, "summary_index": 0, "part": part,
	})
	item.Summary = []responsesReasoningSummary{part}
	sw.doneItem(index)
}

func (sw *responsesStreamWriter) textDelta(text string) {
	if text == "" {
		return
	}
	sw.closeReasoning()
	if sw.messageIndex < 0 {
		sw.messageIndex = sw.addItem(responsesOutItem{
			ID: "msg_" + wire.GenerateChatID(), Type: "message", Status: "in_progress", Role: "assistant",
			Content: []responsesOutContent{},
		})
		sw.emit("response.content_part.added", map[string]any{
			"item_id": sw.output[sw.messageIndex].ID, "output_index": sw.messageIndex, "content_index": 0,
			"part": responsesOutContent{Type: "output_text", Text: "", Annotations: []responsesAnnotation{}},
		})
	}
	sw.messageText.WriteString(text)
	sw.emit("response.output_text.delta", map[string]any{
		"item_id": sw.output[sw.messageIndex].ID, "output_index": sw.messageIndex, "content_index": 0,
		"delta": text, "logprobs": []any{},
	})
}

func (sw *responsesStreamWriter) closeMessage() {
	if sw.messageIndex < 0 {
		return
	}
	index := sw.messageIndex
	sw.messageIndex = -1
	item := &sw.output[index]
	part := responsesOutContent{Type: "output_text", Text: sw.messageText.String(), Annotations: []responsesAnnotation{}}
	sw.emit("response.output_text.done", map[string]any{
		"item_id": item.ID, "output_index": index, "content_index": 0, "text": part.Text, "logprobs": []any{},
	})
	sw.emit("response.content_part.done", map[string]any{
		"item_id": item.ID, "output_index": index, "content_index": 0, "part": part,
	})
	item.Content = []responsesOutContent{part}
	sw.doneItem(index)
}

// toolCall emits one complete tool call (providers deliver tool calls whole),
// preceded by its encrypted reasoning item when the call carries one.
func (sw *responsesStreamWriter) toolCall(tc service.ToolCall, customTools map[string]bool) {
	sw.closeReasoning()
	sw.closeMessage()
	if reasoning, ok := responsesReasoningItemFromSignature(tc.ThoughtSignature); ok {
		index := sw.addItem(reasoning)
		sw.doneItem(index)
	}
	item := responsesToolCallItem(tc, "in_progress", customTools)
	if item.Type == "custom_tool_call" {
		input := item.Input
		item.Input = ""
		index := sw.addItem(item)
		sw.emit("response.custom_tool_call_input.delta", map[string]any{
			"item_id": item.ID, "output_index": index, "delta": input,
		})
		sw.emit("response.custom_tool_call_input.done", map[string]any{
			"item_id": item.ID, "output_index": index, "input": input,
		})
		sw.output[index].Input = input
		sw.doneItem(index)
		return
	}
	arguments := item.Arguments
	item.Arguments = ""
	index := sw.addItem(item)
	sw.emit("response.function_call_arguments.delta", map[string]any{
		"item_id": item.ID, "output_index": index, "delta": arguments,
	})
	sw.emit("response.function_call_arguments.done", map[string]any{
		"item_id": item.ID, "output_index": index, "name": item.Name, "arguments": arguments,
	})
	sw.output[index].Arguments = arguments
	sw.doneItem(index)
}

// finish closes open items and emits the terminal event: response.completed,
// or response.incomplete with incomplete_details when the model stopped at
// the output limit or a content filter.
func (sw *responsesStreamWriter) finish(finishReason string, usage *service.Usage) {
	sw.closeReasoning()
	sw.closeMessage()
	status, event := "completed", "response.completed"
	var incomplete map[string]any
	switch finishReason {
	case "length":
		status, event = "incomplete", "response.incomplete"
		incomplete = map[string]any{"reason": "max_output_tokens"}
	case "content_filter":
		status, event = "incomplete", "response.incomplete"
		incomplete = map[string]any{"reason": "content_filter"}
	}
	final := sw.envelope(status, sw.output)
	if incomplete != nil {
		final["incomplete_details"] = incomplete
	}
	if usage != nil {
		final["usage"] = responsesUsageFrom(*usage)
	}
	sw.emit(event, map[string]any{"response": final})
}

// fail reports an error on a committed stream.
func (sw *responsesStreamWriter) fail(err error) {
	final := sw.envelope("failed", sw.output)
	final["error"] = map[string]any{"code": "server_error", "message": err.Error()}
	sw.emit("response.failed", map[string]any{"response": final})
}

func responsesUsageFrom(usage service.Usage) responsesUsage {
	return responsesUsage{
		InputTokens:  usage.TotalInputTokens(),
		OutputTokens: usage.CompletionTokens,
		TotalTokens:  usage.TotalTokenCount(),
		InputTokensDetails: responsesInputTokensDetails{
			CachedTokens: usage.CacheReadTokens,
		},
		OutputTokensDetails: responsesOutputTokensDetails{
			ReasoningTokens: usage.ReasoningTokens,
		},
	}
}

// handleStreamingResponses streams one upstream call as Responses SSE events
// (see responsesStreamWriter). A provider without streaming is called once
// and its result is replayed as events.
func (s *Server) handleStreamingResponses(
	w http.ResponseWriter,
	r *http.Request,
	auth *authResult,
	info ProviderInfo,
	providerKey, actualModel, fullModel string,
	metadata map[string]any,
	parallelToolCalls *bool,
	messages []service.Message,
	tools []service.Tool,
	customTools map[string]bool,
	opts *service.ChatOptions,
) (committed bool, streamErr error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": "streaming not supported by this server",
				"type":    "server_error",
			},
		}, http.StatusInternalServerError)
		return true, nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	sw := newResponsesStreamWriter(w, flusher, fullModel, metadata, parallelToolCalls)
	callStart := time.Now()
	var (
		usage        *service.Usage
		finishReason string
		sawToolCalls bool
	)

	if sp, ok := info.provider.(service.LLMStreamProvider); ok {
		chunks, streamHeaders, err := sp.ChatStream(r.Context(), actualModel, messages, tools, opts)
		if err != nil {
			s.noteProviderError(providerKey, err)
			s.recordUsageAsync(r.Context(), auth, fullModel, service.Usage{}, time.Since(callStart).Milliseconds(), "error", classifyHTTPError(err), err.Error())

			// Nothing emitted yet: the caller may advance the fallback chain.
			return false, err
		}
		s.noteProviderResponse(providerKey, streamHeaders)
		for chunk := range chunks {
			if chunk.Error != nil {
				sw.fail(chunk.Error)

				// Reported on the committed stream; the chain cannot advance.
				return true, nil
			}
			if chunk.Usage != nil {
				u := *chunk.Usage
				usage = &u
			}
			sw.reasoningDelta(chunk.ReasoningContent)
			sw.textDelta(chunk.Content)
			for _, tc := range chunk.ToolCalls {
				s.cacheThoughtSignatures([]service.ToolCall{tc})
				sw.toolCall(tc, customTools)
				sawToolCalls = true
			}
			if chunk.FinishReason != "" {
				finishReason = wire.MapStreamFinishReason(chunk.FinishReason, sawToolCalls)
			}
		}
	} else {
		resp, err := info.provider.Chat(r.Context(), actualModel, messages, tools, opts)
		if err != nil {
			s.noteProviderError(providerKey, err)
			s.recordUsageAsync(r.Context(), auth, fullModel, service.Usage{}, time.Since(callStart).Milliseconds(), "error", classifyHTTPError(err), err.Error())

			// Uncommitted for the same reason as the true-streaming open.
			return false, err
		}
		s.noteProviderResponse(providerKey, resp.Header)
		s.cacheThoughtSignatures(resp.ToolCalls)
		sw.reasoningDelta(resp.ReasoningContent)
		sw.textDelta(resp.Content)
		for _, tc := range resp.ToolCalls {
			sw.toolCall(tc, customTools)
		}
		finishReason = wire.NormalizeFinishReason(resp)
		u := resp.Usage
		usage = &u
	}

	sw.finish(finishReason, usage)
	if usage != nil {
		s.recordUsageAsync(r.Context(), auth, fullModel, *usage, time.Since(callStart).Milliseconds(), "ok", "", "")
	}
	return true, nil
}

func responsesReasoningItemFromSignature(signature string) (responsesOutItem, bool) {
	if signature == "" {
		return responsesOutItem{}, false
	}
	var item responsesOutItem
	if json.Unmarshal([]byte(signature), &item) != nil || item.Type != "reasoning" || item.EncryptedContent == "" {
		return responsesOutItem{}, false
	}
	if item.ID == "" {
		item.ID = "rs_" + wire.GenerateChatID()
	}
	return item, true
}

// buildMockResponsesResponse mirrors buildMockChatResponse for the Responses API shape.
func buildMockResponsesResponse(model string, metadata map[string]any, parallelToolCalls *bool, content string) *responsesResponse {
	return &responsesResponse{
		ID:                "resp_mock_" + wire.GenerateChatID(),
		Object:            "response",
		CreatedAt:         time.Now().Unix(),
		Status:            "completed",
		Model:             model,
		Metadata:          metadata,
		ParallelToolCalls: parallelToolCalls,
		Output: []responsesOutItem{{
			ID:     "msg_mock_" + wire.GenerateChatID(),
			Type:   "message",
			Status: "completed",
			Role:   "assistant",
			Content: []responsesOutContent{{
				Type: "output_text",
				Text: content,
			}},
		}},
		Usage: responsesUsage{
			OutputTokens: len(content) / 4,
			TotalTokens:  len(content) / 4,
		},
	}
}

// responsesInputToOpenAIMessages translates the Responses API input + instructions
// into the chat.completions messages array our existing translators understand.
//
// input may be:
//   - a JSON string (single user message)
//   - an array of items, where each item is either:
//   - {type:"message", role:"user"|"assistant"|"system", content: string | content_parts}
//   - {type:"function_call", call_id, name, arguments}
//   - {type:"function_call_output", call_id, output}
func responsesInputToOpenAIMessages(raw json.RawMessage, instructions string) ([]wire.OpenAIMessage, error) {
	var msgs []wire.OpenAIMessage
	if instructions != "" {
		msgs = append(msgs, wire.OpenAIMessage{
			Role:    "system",
			Content: json.RawMessage(mustJSONString(instructions)),
		})
	}

	if len(raw) == 0 {
		return msgs, nil
	}

	// Single string input.
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		msgs = append(msgs, wire.OpenAIMessage{
			Role:    "user",
			Content: json.RawMessage(mustJSONString(s)),
		})
		return msgs, nil
	}

	// Array of items.
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("input must be a string or an array of input items: %v", err)
	}

	var pendingReasoning string
	for _, item := range items {
		itype, _ := item["type"].(string)
		if itype == "" {
			// Legacy / shorthand: a bare {role, content} object.
			if role, ok := item["role"].(string); ok && role != "" {
				m, err := responsesMessageItemToOpenAI(item)
				if err != nil {
					return nil, err
				}
				msgs = append(msgs, m)
			}
			continue
		}

		switch itype {
		case "message":
			m, err := responsesMessageItemToOpenAI(item)
			if err != nil {
				return nil, err
			}
			msgs = append(msgs, m)
		case "function_call", "custom_tool_call":
			callID, _ := item["call_id"].(string)
			if callID == "" {
				callID, _ = item["id"].(string)
			}
			name, _ := item["name"].(string)
			args, _ := item["arguments"].(string)
			if itype == "custom_tool_call" {
				input, _ := item["input"].(string)
				args = mustJSONObject(map[string]any{customToolInputKey: input})
			}
			msgs = append(msgs, wire.OpenAIMessage{
				Role:    "assistant",
				Content: json.RawMessage(`""`),
				ToolCalls: []wire.OpenAIToolCall{{
					ID:               callID,
					Type:             "function",
					ThoughtSignature: pendingReasoning,
					Function: wire.OpenAIFunctionCall{
						Name:      name,
						Arguments: args,
					},
				}},
			})
			pendingReasoning = ""
		case "function_call_output", "custom_tool_call_output":
			callID, _ := item["call_id"].(string)
			if callID == "" {
				callID, _ = item["id"].(string)
			}
			content, err := responsesToolOutputContent(item["output"])
			if err != nil {
				return nil, err
			}
			msgs = append(msgs, wire.OpenAIMessage{
				Role:       "tool",
				ToolCallID: callID,
				Content:    content,
			})
		case "reasoning":
			if encrypted, _ := item["encrypted_content"].(string); encrypted != "" {
				encoded, err := json.Marshal(item)
				if err != nil {
					return nil, fmt.Errorf("marshal reasoning input item: %w", err)
				}
				pendingReasoning = string(encoded)
			}
		case "item_reference":
			return nil, fmt.Errorf("input item type %q refers to state stored by OpenAI, which this gateway does not keep; send the referenced items themselves", itype)
		default:
			if responsesHostedToolItem(itype) {
				// Calls of OpenAI-hosted tools ran on OpenAI's servers; no
				// provider here can replay them, and tools that produce them
				// are not offered by this gateway.
				continue
			}
			return nil, fmt.Errorf("unsupported input item type %q", itype)
		}
	}
	return msgs, nil
}

// responsesHostedToolItem reports input items produced by OpenAI-hosted tools
// (and server-side compaction), which a stateless gateway cannot replay.
func responsesHostedToolItem(itype string) bool {
	switch itype {
	case "web_search_call", "file_search_call", "code_interpreter_call", "computer_call", "computer_call_output",
		"image_generation_call", "local_shell_call", "local_shell_call_output", "shell_call", "shell_call_output",
		"apply_patch_call", "apply_patch_call_output", "mcp_call", "mcp_list_tools", "mcp_approval_request",
		"mcp_approval_response", "tool_search_call", "tool_search_output", "compaction":
		return true
	}
	return false
}

// responsesToolOutputContent converts a tool output — a string, or an array
// of input_text / input_image / input_file / input_audio parts — into a chat
// tool message content. It used to accept only a string, so a tool returning
// a screenshot reached the model as an empty result.
func responsesToolOutputContent(output any) (json.RawMessage, error) {
	switch o := output.(type) {
	case nil:
		return json.RawMessage(`""`), nil
	case string:
		return json.RawMessage(mustJSONString(o)), nil
	case []any:
		buf, err := json.Marshal(responsesContentPartsToChat(o))
		if err != nil {
			return nil, err
		}
		return buf, nil
	default:
		buf, err := json.Marshal(o)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(mustJSONString(string(buf))), nil
	}
}

func mustJSONObject(v map[string]any) string {
	buf, _ := json.Marshal(v)
	return string(buf)
}

func responsesMessageItemToOpenAI(item map[string]any) (wire.OpenAIMessage, error) {
	role, _ := item["role"].(string)
	if role == "" {
		return wire.OpenAIMessage{}, fmt.Errorf("message item missing role")
	}
	contentRaw, hasContent := item["content"]
	if !hasContent {
		return wire.OpenAIMessage{Role: role, Content: json.RawMessage(`""`)}, nil
	}
	switch c := contentRaw.(type) {
	case string:
		return wire.OpenAIMessage{
			Role:    role,
			Content: json.RawMessage(mustJSONString(c)),
		}, nil
	case []any:
		buf, err := json.Marshal(responsesContentPartsToChat(c))
		if err != nil {
			return wire.OpenAIMessage{}, err
		}
		return wire.OpenAIMessage{Role: role, Content: buf}, nil
	default:
		buf, err := json.Marshal(c)
		if err != nil {
			return wire.OpenAIMessage{}, err
		}
		return wire.OpenAIMessage{Role: role, Content: buf}, nil
	}
}

// responsesContentPartsToChat translates Responses content parts to
// chat.completions content parts: input_text/output_text → text,
// input_image → image_url, input_file → file, input_audio → input_audio.
// Anything else passes through.
func responsesContentPartsToChat(c []any) []map[string]any {
	parts := make([]map[string]any, 0, len(c))
	for _, raw := range c {
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		t, _ := p["type"].(string)
		switch t {
		case "input_text", "output_text", "text":
			text, _ := p["text"].(string)
			parts = append(parts, map[string]any{"type": "text", "text": text})
		case "input_image":
			url, _ := p["image_url"].(string)
			if url == "" {
				// Some clients nest image_url like {image_url:{url:"..."}}
				if inner, ok := p["image_url"].(map[string]any); ok {
					url, _ = inner["url"].(string)
				}
			}
			if url == "" {
				continue
			}
			image := map[string]any{"url": url}
			if detail, ok := p["detail"]; ok {
				image["detail"] = detail
			}
			parts = append(parts, map[string]any{
				"type":      "image_url",
				"image_url": image,
			})
		case "input_file":
			file := map[string]any{}
			for _, key := range []string{"filename", "file_id", "file_data", "file_url"} {
				if value, ok := p[key]; ok {
					file[key] = value
				}
			}
			parts = append(parts, map[string]any{"type": "file", "file": file})
		case "input_audio":
			parts = append(parts, responsesAudioPart(p))
		default:
			parts = append(parts, p)
		}
	}
	return parts
}

// responsesAudioPart converts a Responses input_audio part ({audio_url:
// "data:audio/wav;base64,…"}, or the chat shape {input_audio:{data, format}})
// into the chat.completions input_audio part.
func responsesAudioPart(p map[string]any) map[string]any {
	if _, ok := p["input_audio"].(map[string]any); ok {
		return p
	}
	url, _ := p["audio_url"].(string)
	header, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,")
	if !ok || !strings.HasPrefix(url, "data:") {
		return p
	}
	format := strings.TrimPrefix(header, "audio/")
	switch format {
	case "mpeg":
		format = "mp3"
	case "x-wav", "wave":
		format = "wav"
	}
	return map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": data, "format": format}}
}

// responsesRequestToChatOptions builds ChatOptions from the Responses API
// request shape (different field names from chat.completions).
func responsesRequestToChatOptions(req *responsesRequest) *service.ChatOptions {
	opts := &service.ChatOptions{}
	hasAny := false

	if req.MaxOutputTokens != nil {
		opts.MaxCompletionTokens = req.MaxOutputTokens
		hasAny = true
	}
	if req.Temperature != nil {
		opts.Temperature = req.Temperature
		hasAny = true
	}
	if req.TopP != nil {
		opts.TopP = req.TopP
		hasAny = true
	}
	if req.Seed != nil {
		opts.Seed = req.Seed
		hasAny = true
	}
	if req.ParallelToolCalls != nil {
		opts.ParallelToolCalls = req.ParallelToolCalls
		hasAny = true
	}
	if tc := wire.ParseToolChoice(req.ToolChoice); tc != nil {
		if object, ok := tc.(map[string]any); ok && (object["type"] == "function" || object["type"] == "custom") {
			if name, ok := object["name"].(string); ok && name != "" {
				tc = map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
		}
		opts.ToolChoice = tc
		hasAny = true
	}
	if req.User != "" {
		opts.User = req.User
		hasAny = true
	}
	if len(req.Metadata) > 0 {
		opts.Metadata = req.Metadata
		hasAny = true
	}
	if req.Reasoning != nil && req.Reasoning.Effort != "" {
		opts.ReasoningEffort = req.Reasoning.Effort
		hasAny = true
	}
	if req.Reasoning != nil && req.Reasoning.Summary != "" {
		opts.ReasoningSummary = req.Reasoning.Summary
		hasAny = true
	}
	if req.ServiceTier != "" {
		opts.ServiceTier = req.ServiceTier
		hasAny = true
	}
	if req.PromptCacheKey != "" {
		opts.PromptCacheKey = req.PromptCacheKey
		hasAny = true
	}
	if req.SafetyIdentifier != "" {
		opts.SafetyIdentifier = req.SafetyIdentifier
		hasAny = true
	}
	if req.MaxToolCalls != nil {
		opts.MaxToolCalls = req.MaxToolCalls
		hasAny = true
	}
	if req.Text != nil && req.Text.Verbosity != "" {
		opts.Verbosity = req.Text.Verbosity
		hasAny = true
	}
	if len(req.ExtraBody) > 0 {
		opts.ExtraBody = req.ExtraBody
		hasAny = true
	}
	if req.Text != nil && req.Text.Format != nil {
		// Translate the Responses "text.format" object back into the
		// chat.completions "response_format" object for our providers.
		rf := map[string]any{"type": req.Text.Format.Type}
		if req.Text.Format.Type == "json_schema" {
			inner := map[string]any{}
			if req.Text.Format.Name != "" {
				inner["name"] = req.Text.Format.Name
			}
			if req.Text.Format.Strict != nil {
				inner["strict"] = *req.Text.Format.Strict
			}
			if len(req.Text.Format.Schema) > 0 {
				inner["schema"] = req.Text.Format.Schema
			}
			rf["json_schema"] = inner
		}
		opts.ResponseFormat = rf
		hasAny = true
	}

	if !hasAny {
		return nil
	}
	return opts
}

// buildResponsesResponse maps an internal LLMResponse to the OpenAI
// Responses API output shape.
func buildResponsesResponse(model string, metadata map[string]any, parallelToolCalls *bool, resp *service.LLMResponse, customTools map[string]bool) *responsesResponse {
	out := &responsesResponse{
		ID:                "resp_" + ulid.Make().String(),
		Object:            "response",
		CreatedAt:         time.Now().Unix(),
		Model:             model,
		Metadata:          metadata,
		ParallelToolCalls: parallelToolCalls,
	}

	// Status: incomplete when stopped for "length"; failed not derivable here.
	switch wire.NormalizeFinishReason(resp) {
	case "length":
		out.Status = "incomplete"
		out.IncompleteDetails = map[string]any{"reason": "max_output_tokens"}
	case "content_filter":
		out.Status = "incomplete"
		out.IncompleteDetails = map[string]any{"reason": "content_filter"}
	default:
		out.Status = "completed"
	}

	// Reasoning summary (when the provider returned thinking text).
	hasEncryptedReasoning := false
	for _, tc := range resp.ToolCalls {
		if _, ok := responsesReasoningItemFromSignature(tc.ThoughtSignature); ok {
			hasEncryptedReasoning = true
			break
		}
	}
	if strings.TrimSpace(resp.ReasoningContent) != "" && !hasEncryptedReasoning {
		out.Output = append(out.Output, responsesOutItem{
			ID:   "rs_" + ulid.Make().String(),
			Type: "reasoning",
			Summary: []responsesReasoningSummary{{
				Type: "summary_text",
				Text: resp.ReasoningContent,
			}},
		})
	}

	// Assistant message (when content is non-empty).
	if strings.TrimSpace(resp.Content) != "" {
		out.Output = append(out.Output, responsesOutItem{
			ID:     "msg_" + ulid.Make().String(),
			Type:   "message",
			Status: "completed",
			Role:   "assistant",
			Content: []responsesOutContent{{
				Type: "output_text",
				Text: resp.Content,
			}},
		})
	}

	// Tool calls become function_call output items.
	reasoningSummaryAttached := false
	for _, tc := range resp.ToolCalls {
		if item, ok := responsesReasoningItemFromSignature(tc.ThoughtSignature); ok {
			if !reasoningSummaryAttached && strings.TrimSpace(resp.ReasoningContent) != "" && len(item.Summary) == 0 {
				item.Summary = []responsesReasoningSummary{{Type: "summary_text", Text: resp.ReasoningContent}}
			}
			reasoningSummaryAttached = true
			out.Output = append(out.Output, item)
		}
		out.Output = append(out.Output, responsesToolCallItem(tc, "completed", customTools))
	}

	out.Usage = responsesUsageFrom(resp.Usage)

	return out
}

// responsesToolCallItem renders a tool call as a function_call item, or as a
// custom_tool_call item carrying raw text when it calls a custom tool.
func responsesToolCallItem(tc service.ToolCall, status string, customTools map[string]bool) responsesOutItem {
	if customTools[tc.Name] {
		return responsesOutItem{
			ID:     "ctc_" + wire.GenerateChatID(),
			Type:   "custom_tool_call",
			Status: status,
			CallID: tc.ID,
			Name:   tc.Name,
			Input:  customToolInput(tc.Arguments),
		}
	}
	argsJSON, _ := json.Marshal(tc.Arguments)
	return responsesOutItem{
		ID:        "fc_" + wire.GenerateChatID(),
		Type:      "function_call",
		Status:    status,
		CallID:    tc.ID,
		Name:      tc.Name,
		Arguments: string(argsJSON),
	}
}

// responsesStatefulParam names a request field that needs server-side state
// this gateway does not keep. Ignoring one would silently drop the
// conversation the caller expects the model to see.
func responsesStatefulParam(req *responsesRequest) (string, string) {
	switch {
	case req.PreviousResponseID != "":
		return "previous_response_id", "previous_response_id is not supported by this gateway; include the full conversation in the input"
	case len(req.Conversation) > 0 && string(req.Conversation) != "null":
		return "conversation", "conversation is not supported by this gateway; include the full conversation in the input"
	case req.Background != nil && *req.Background:
		return "background", "background responses are not supported by this gateway; use stream: true for long responses"
	}
	return "", ""
}

// mustJSONString JSON-encodes a string and returns the encoded form.
func mustJSONString(s string) string {
	buf, _ := json.Marshal(s)
	return string(buf)
}
