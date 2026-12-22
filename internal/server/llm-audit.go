package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/gateway/wire"

	"github.com/oklog/ulid/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	oteltrace "go.opentelemetry.io/otel/trace"

	"github.com/rakunlabs/at/internal/service"
)

// auditTraceInfo extracts the client-supplied trace and session correlation
// IDs from request headers. Both are optional: an empty trace ID causes the
// recorder to mint a fresh ULID, grouping only the fallback attempts of this
// one request. Clients that want to stitch a multi-turn conversation set
// x-at-session-id (or the standard OpenAI-ecosystem headers) to a stable value.
func auditTraceInfo(r *http.Request, metadata ...map[string]any) (traceID, sessionID string) {
	traceID = auditCorrelationID(
		r.Header.Get("x-at-trace-id"),
		r.Header.Get("x-trace-id"),
	)
	sessionID = auditCorrelationID(
		r.Header.Get("x-at-session-id"),
		r.Header.Get("x-session-id"),
		r.Header.Get("x-opencode-session"),
		r.Header.Get("x-claude-code-session-id"),
	)
	if sessionID == "" && len(metadata) > 0 {
		for _, key := range []string{"session_id", "conversation_id"} {
			if id, ok := metadata[0][key].(string); ok && auditCorrelationID(id) != "" {
				sessionID = auditCorrelationID(id)
				break
			}
		}
	}
	return traceID, sessionID
}

// withUpstreamSession forwards the client's conversation identity to
// providers that need one (OpenCode Go's x-opencode-session).
func withUpstreamSession(r *http.Request, traceID, sessionID string) *http.Request {
	id := sessionID
	if id == "" {
		id = traceID
	}
	if id == "" {
		return r
	}
	return r.WithContext(service.ContextWithUpstreamSession(r.Context(), id))
}

// gatewayTurnTrace returns the client's trace ID, or, when the client sent
// only a session ID, one derived from the conversational turn so that every
// model call of an agentic turn lands in one trace.
func gatewayTurnTrace(traceID, sessionID string, auth *authResult, body []byte) string {
	if traceID != "" {
		return traceID
	}
	return conversationTurnTraceID(gatewayTraceScope(auth), sessionID, body)
}

func auditCorrelationID(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && len(value) <= 256 && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0 {
			return value
		}
	}
	return ""
}

// llmAuditDumpDir is the sub-directory (under the loop-governor workspace
// root) where full request/response payloads are spilled when they exceed
// the inline cap. Swept by the workspace janitor under LLMCallRetention.
const llmAuditDumpDir = ".at-llm-audit"

// llmAuditSpanBodyCap bounds how many bytes of the request/response body we
// attach to an OTEL span (Langfuse input/output). Spans are not the system
// of record — the DB row is — so we keep the span attribute small.
const llmAuditSpanBodyCap = 16384

// llmAuditCache caches the llm_audit feature toggle so the per-call hot path
// doesn't hit the DB on every request. Refreshed at most once per TTL.
type llmAuditCache struct {
	enabled   atomic.Bool
	checkedAt atomic.Int64 // unix nanos of last DB refresh
	inited    atomic.Bool
}

const llmAuditCacheTTL = 30 * time.Second

// llmAuditParams carries everything needed to record one observation
// (generation, tool, or event). Callers fill in what they have; empty
// fields are fine.
type llmAuditParams struct {
	auth      *authResult
	source    string // "gateway" | "gateway_stream" | "responses" | "agent" | "chat" | "workflow" | "developer"
	endpoint  string
	traceID   string
	sessionID string
	userField string

	// Observation fields. Empty obsType means "generation".
	obsType             string
	parentObservationID string
	name                string
	input               string // tool arguments / event input (full; clipped to preview inline)
	output              string // tool result / event output (full; clipped to preview inline)
	level               string // service.ObservationLevel*; empty = default
	metadata            map[string]any

	requestBody  []byte
	responseBody []byte

	requestedModel string // full "provider/model" the client asked for
	fullModel      string // full "provider/model" that served the call

	usage     service.Usage
	costCents float64 // when 0 and usage>0, recomputed from pricing
	// noCostEstimate keeps costCents at zero: the call was not paid through
	// AT (a browser-called local provider), so installation pricing must not
	// assign it a price.
	noCostEstimate bool
	latencyMs      int64
	ttftMs         int64
	streamed       bool
	status         string
	errCode        string
	errMsg         string
	finishReason   string

	// attribution overrides (agent/workflow callers set these; gateway
	// leaves them empty and attribution comes from the token).
	agentID string
	taskID  string
	runID   string
	orgID   string

	// id is a pre-minted observation ID (root spans mint theirs before
	// their children are recorded). Empty mints a fresh one.
	id string
	// startedAt is when the observed work began; zero derives it from
	// latency. endedAt defaults to the recording time.
	startedAt time.Time
	endedAt   time.Time
	// environment / release are optional client labels.
	environment string
	release     string
	// trace carries trace-level attributes (name, tags, input, output).
	// Input/output are kept only while body capture is on.
	trace *service.TraceUpdate
}

// llmAuditEnabled reports whether the LLM call audit feature is on, using a
// short-lived cache to avoid a DB read per gateway call.
func (s *Server) llmAuditEnabled(ctx context.Context) bool {
	if s.llmCallStore == nil {
		return false
	}
	now := time.Now().UnixNano()
	if s.llmAudit.inited.Load() && now-s.llmAudit.checkedAt.Load() < int64(llmAuditCacheTTL) {
		return s.llmAudit.enabled.Load()
	}
	enabled, err := s.isFeatureEnabled(ctx, service.FeatureLLMAudit)
	if err != nil {
		// On error, fall back to the last known state (or false if never
		// checked). Don't spam logs — this runs off the hot path anyway.
		if s.llmAudit.inited.Load() {
			return s.llmAudit.enabled.Load()
		}
		return false
	}
	s.llmAudit.enabled.Store(enabled)
	s.llmAudit.checkedAt.Store(now)
	s.llmAudit.inited.Store(true)
	return enabled
}

// recordLLMCallAsync persists one observation and emits an OTEL gen-ai
// span. Skeletons (tokens, cost, latency, hierarchy, IO previews) are
// recorded unconditionally; full request/response bodies are captured only
// when the llm_audit feature is enabled. Fire-and-forget: failures are
// logged, never surfaced to the caller. Returns the observation ID so
// callers can parent follow-up observations (e.g. tool calls under their
// generation); returns "" when no store is wired.
func (s *Server) recordLLMCallAsync(ctx context.Context, p llmAuditParams) string {
	if s.llmCallStore == nil {
		return ""
	}

	bodies := s.llmAuditEnabled(ctx)

	// Snapshot everything we need off the request goroutine.
	call := s.buildLLMCall(ctx, p)

	// Trace privacy runs before anything is written, spilled or exported.
	privacy := s.tracePrivacyDecision(ctx, call)
	if privacy == service.TracePrivacySkip {
		return call.ID
	}
	if privacy == service.TracePrivacyRedact {
		bodies = false
		p.input, p.output = "", ""
		redactLLMCall(&call)
	}

	var reqBody, respBody []byte
	if bodies {
		reqBody, respBody = p.requestBody, p.responseBody
	}

	if call.Trace != nil {
		trace := *call.Trace
		if !bodies {
			// Trace input/output are prompt content: captured only under
			// the same switch as request/response bodies.
			trace.Input, trace.Output = "", ""
		}
		call.Trace = &trace
	}

	go func() {
		bg := context.WithoutCancel(ctx)
		if bodies {
			s.spillLLMCallBodies(&call, reqBody, respBody, bg)
			s.spillObservationIO(&call, p.input, p.output, bg)
		}
		if err := s.llmCallStore.RecordLLMCall(bg, call); err != nil {
			slog.Error("failed to record llm call", "trace_id", call.TraceID, "model", call.Model, "error", err.Error())
		}
		s.enqueueTraceExport(call, bodies, reqBody, respBody)
		s.emitLLMSpan(call, reqBody, respBody)
	}()

	return call.ID
}

// buildLLMCall assembles the service.LLMCall record (minus body spill, which
// happens in the goroutine because it touches disk).
func (s *Server) buildLLMCall(ctx context.Context, p llmAuditParams) service.LLMCall {
	// Copy caller metadata before the asynchronous writer retains it. Runtime
	// provenance is server-owned and cannot be overwritten by tool arguments.
	metadata := make(map[string]any, len(p.metadata)+1)
	for key, value := range p.metadata {
		metadata[key] = value
	}
	if principal, _, ok := service.ExecutionFromContext(ctx); ok {
		metadata["execution"] = map[string]any{"workspace_id": principal.WorkspaceID, "initiator_user_id": principal.UserID, "run_id": principal.RunID, "source": principal.Source, "service_id": principal.ServiceID, "service_version": principal.ServiceVersion}
	}
	provider, model := splitProviderModel(p.fullModel)

	status := p.status
	if status == "" {
		status = "ok"
	}

	tokenID := ""
	if p.auth != nil && p.auth.token != nil {
		tokenID = p.auth.token.ID
	}

	obsType := p.obsType
	if obsType == "" {
		obsType = service.ObservationGeneration
	}

	costCents := p.costCents
	if costCents == 0 && !p.noCostEstimate && (p.usage.PromptTokens > 0 || p.usage.CompletionTokens > 0) {
		startedAt := p.startedAt
		if startedAt.IsZero() {
			startedAt = callStartedAt(p.latencyMs)
		}
		costCents = s.estimateGatewayUsageCostCents(context.WithoutCancel(ctx), provider, model, p.fullModel, p.usage, startedAt)
	}

	traceID := p.traceID
	parentID := p.parentObservationID
	// Observations recorded under a run span (a workflow started by a tool,
	// an embedding node inside a workflow run) join the surrounding trace.
	if tp, ok := service.TraceParentFromContext(ctx); ok && (traceID == "" || traceID == tp.TraceID) {
		if traceID == "" {
			traceID = tp.TraceID
		}
		if parentID == "" && p.id != tp.ObservationID {
			parentID = tp.ObservationID
			tp.MarkUsed()
		}
		if p.sessionID == "" {
			p.sessionID = tp.SessionID
		}
	}
	if traceID == "" {
		traceID = ulid.Make().String()
	}
	id := p.id
	if id == "" {
		id = ulid.Make().String()
	}
	ended := p.endedAt
	if ended.IsZero() {
		ended = time.Now()
	}
	started := p.startedAt
	if started.IsZero() || started.After(ended) {
		started = ended.Add(-time.Duration(max(p.latencyMs, 0)) * time.Millisecond)
	}
	latencyMs := p.latencyMs
	if latencyMs == 0 && obsType != service.ObservationEvent {
		latencyMs = ended.Sub(started).Milliseconds()
	}

	level := p.level
	if level == "" {
		level = service.ObservationLevelDefault
	}
	labels := traceLabelsFromContext(ctx)
	environment := firstNonEmpty(p.environment, labels.environment)
	release := firstNonEmpty(p.release, labels.release)

	return service.LLMCall{
		ID:                  id,
		WorkspaceID:         traceExportWorkspace(ctx, p.auth),
		ObservationType:     obsType,
		ParentObservationID: parentID,
		Name:                p.name,
		Input:               service.TruncateObservationIO(p.input),
		Output:              service.TruncateObservationIO(p.output),
		Level:               level,
		Metadata:            metadata,

		TraceID:            traceID,
		SessionID:          p.sessionID,
		Source:             p.source,
		Endpoint:           p.endpoint,
		TokenID:            tokenID,
		AgentID:            p.agentID,
		TaskID:             p.taskID,
		RunID:              p.runID,
		OrganizationID:     p.orgID,
		Provider:           provider,
		Model:              model,
		RequestedModel:     p.requestedModel,
		RequestBytes:       int64(len(p.requestBody)),
		ResponseBytes:      int64(len(p.responseBody)),
		Streamed:           p.streamed,
		InputTokens:        int64(p.usage.PromptTokens),
		OutputTokens:       int64(p.usage.CompletionTokens),
		CacheReadTokens:    int64(p.usage.CacheReadTokens),
		CacheWriteTokens:   int64(p.usage.CacheWriteTokens),
		ReasoningTokens:    int64(p.usage.ReasoningTokens),
		CostCents:          costCents,
		LatencyMs:          latencyMs,
		TimeToFirstTokenMs: p.ttftMs,
		Status:             status,
		ErrorCode:          p.errCode,
		ErrorMessage:       p.errMsg,
		FinishReason:       p.finishReason,
		UserField:          p.userField,
		UserID:             observationUserID(ctx, p.auth),
		Environment:        environment,
		Release:            release,
		StartedAt:          started.UTC().Format(time.RFC3339Nano),
		EndedAt:            ended.UTC().Format(time.RFC3339Nano),
		Trace:              rootTraceUpdate(ctx, p, obsType, parentID),
		CreatedAt:          ended.UTC().Format(time.RFC3339),
	}
}

// observationUserID is the authenticated account an observation ran as: the
// execution identity, the browser principal, or a personal token's owner.
// Request fields (`user`, metadata) are never an identity.
func observationUserID(ctx context.Context, auth *authResult) string {
	if p, _, ok := service.ExecutionFromContext(ctx); ok && p.UserID != "" {
		return p.UserID
	}
	if a, ok := service.AccessPrincipalFromContext(ctx); ok && a.UserID != "" {
		return a.UserID
	}
	if actor, ok := ctx.Value(userUsageKey{}).(userUsageAttribution); ok && actor.userID != "" {
		return actor.userID
	}
	if auth != nil && auth.token != nil {
		return auth.token.OwnerUserID
	}
	return ""
}

// spillLLMCallBodies clips oversized bodies inline and writes the full
// payload to a spill file, recording its path on the call. Best-effort:
// a spill failure just means we keep the truncated body with no ref.
func (s *Server) spillLLMCallBodies(call *service.LLMCall, reqBody, respBody []byte, contexts ...context.Context) {
	call.RequestBody, call.RequestTruncated, call.RequestRef = s.clipOrSpill(call.ID, "request", reqBody, contexts...)
	call.ResponseBody, call.ResponseTruncated, call.ResponseRef = s.clipOrSpill(call.ID, "response", respBody, contexts...)
}

// spillObservationIO preserves oversized tool/event input and output when
// full-body capture is enabled: the inline columns keep the preview (set in
// buildLLMCall) and the full payloads are written to spill files referenced
// by RequestRef / ResponseRef (unused by non-generation observations).
func (s *Server) spillObservationIO(call *service.LLMCall, input, output string, contexts ...context.Context) {
	if call.ObservationType == service.ObservationGeneration {
		return
	}
	if len(input) > service.ObservationPreviewBytes {
		call.RequestRef = s.spillPayload(call.ID, "input", []byte(input), contexts...)
	}
	if len(output) > service.ObservationPreviewBytes {
		call.ResponseRef = s.spillPayload(call.ID, "output", []byte(output), contexts...)
	}
}

// spillPayload writes a full payload to
// <workspace>/.at-llm-audit/<yyyy-mm-dd>/<id>-<side>.json and returns its
// path, or "" when spilling is unavailable or fails. Best-effort.
func (s *Server) spillPayload(id, side string, body []byte, contexts ...context.Context) string {
	if len(contexts) > 0 {
		if _, base, ok := service.ExecutionFromContext(contexts[0]); ok {
			return s.spillExecutionPayload(base, id, side, body)
		}
	}
	root := s.llmAuditRoot()
	if root == "" {
		return ""
	}
	day := time.Now().UTC().Format("2006-01-02")
	dir := filepath.Join(root, day)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%s.json", id, side))
	if err := os.WriteFile(path, body, 0o644); err != nil {
		slog.Debug("llm audit: spill write failed", "path", path, "error", err.Error())
		return ""
	}
	return path
}

// clipOrSpill returns (inlineBody, truncated, spillRef). When body fits under
// LLMCallBodyMaxBytes it is returned verbatim. Otherwise the full body is
// written to <workspace>/.at-llm-audit/<yyyy-mm-dd>/<id>-<side>.json and the
// inline copy is truncated.
func (s *Server) clipOrSpill(id, side string, body []byte, contexts ...context.Context) (string, bool, string) {
	if len(body) <= service.LLMCallBodyMaxBytes {
		return string(body), false, ""
	}

	ref := s.spillPayload(id, side, body, contexts...)

	return string(body[:service.LLMCallBodyMaxBytes]) + "\n...[truncated, full payload in spill file]", true, ref
}

// llmAuditRoot returns the directory where oversized bodies are spilled, or
// "" when no workspace root is configured (bodies then truncate with no ref).
func (s *Server) llmAuditRoot() string {
	if s.loopGov == nil {
		return ""
	}
	root := s.loopGov.Config().WorkspaceRoot
	if root == "" {
		return ""
	}
	return filepath.Join(root, llmAuditDumpDir)
}

// emitLLMSpan emits a completed OTEL span following the gen-ai semantic
// conventions, plus Langfuse-compatible trace/session/input/output
// attributes. Tool observations become gen-ai tool spans; event
// observations are skipped (they carry no duration and the DB row is the
// system of record). When no tracer provider is configured (telemetry off)
// the global tracer is a no-op, so this is safe and cheap.
func (s *Server) emitLLMSpan(call service.LLMCall, reqBody, respBody []byte) {
	switch call.ObservationType {
	case service.ObservationEvent, service.ObservationSpan, service.ObservationAgent:
		// Structural rows: the database (and per-workspace trace export,
		// which carries the hierarchy) is the system of record.
		return
	}

	tracer := otel.Tracer("github.com/rakunlabs/at/gateway")

	end := parseObservationTime(call.EndedAt)
	if end.IsZero() {
		end = time.Now()
	}
	start := parseObservationTime(call.StartedAt)
	if start.IsZero() || start.After(end) {
		start = end.Add(-time.Duration(call.LatencyMs) * time.Millisecond)
	}

	if call.ObservationType == service.ObservationTool {
		_, span := tracer.Start(context.Background(), "tool "+call.Name,
			oteltrace.WithTimestamp(start),
			oteltrace.WithSpanKind(oteltrace.SpanKindInternal),
		)
		span.SetAttributes(
			attribute.String("gen_ai.operation.name", "execute_tool"),
			attribute.String("gen_ai.tool.name", call.Name),
			attribute.String("langfuse.trace.id", call.TraceID),
			attribute.String("langfuse.observation.type", "span"),
			attribute.String("gen_ai.tool.call.arguments", clipSpanBody([]byte(call.Input))),
			attribute.String("gen_ai.tool.call.result", clipSpanBody([]byte(call.Output))),
		)
		if call.SessionID != "" {
			span.SetAttributes(attribute.String("langfuse.session.id", call.SessionID))
		}
		if call.Level == service.ObservationLevelError || call.Status == "error" {
			span.SetStatus(codes.Error, call.ErrorMessage)
		}
		span.End(oteltrace.WithTimestamp(end))
		return
	}

	_, span := tracer.Start(context.Background(), "chat "+call.Model,
		oteltrace.WithTimestamp(start),
		oteltrace.WithSpanKind(oteltrace.SpanKindClient),
	)

	span.SetAttributes(
		attribute.String("gen_ai.operation.name", "chat"),
		attribute.String("gen_ai.system", call.Provider),
		attribute.String("gen_ai.request.model", firstNonEmpty(call.RequestedModel, call.Model)),
		attribute.String("gen_ai.response.model", call.Model),
		attribute.Int64("gen_ai.usage.input_tokens", call.InputTokens),
		attribute.Int64("gen_ai.usage.output_tokens", call.OutputTokens),
		attribute.Bool("gen_ai.request.stream", call.Streamed),
		// Langfuse dimensions.
		attribute.String("langfuse.trace.id", call.TraceID),
		attribute.String("langfuse.observation.type", "generation"),
		attribute.String("gen_ai.prompt", clipSpanBody(reqBody)),
		attribute.String("gen_ai.completion", clipSpanBody(respBody)),
	)
	if call.SessionID != "" {
		span.SetAttributes(attribute.String("langfuse.session.id", call.SessionID))
	}
	if call.UserField != "" {
		span.SetAttributes(attribute.String("langfuse.user.id", call.UserField))
	}
	if call.FinishReason != "" {
		span.SetAttributes(attribute.StringSlice("gen_ai.response.finish_reasons", []string{call.FinishReason}))
	}
	if call.TokenID != "" {
		span.SetAttributes(attribute.String("at.token_id", call.TokenID))
	}
	if call.Status == "error" {
		span.SetStatus(codes.Error, call.ErrorMessage)
		if call.ErrorCode != "" {
			span.SetAttributes(attribute.String("error.type", call.ErrorCode))
		}
	}

	span.End(oteltrace.WithTimestamp(end))
}

func clipSpanBody(b []byte) string {
	if len(b) <= llmAuditSpanBodyCap {
		return string(b)
	}
	return string(b[:llmAuditSpanBodyCap]) + "...[truncated]"
}

// chatRespFinishReason returns the finish reason of the first choice, or ""
// when the response has no choices.
func chatRespFinishReason(resp *wire.ChatCompletionResponse) string {
	if resp == nil || len(resp.Choices) == 0 {
		return ""
	}
	return resp.Choices[0].FinishReason
}

// streamAuditCtx carries the audit correlation and the original request
// bytes into the streaming handler so it can record the reconstructed call
// once the stream completes.
type streamAuditCtx struct {
	auth           *authResult
	source         string
	endpoint       string
	traceID        string
	sessionID      string
	userField      string
	requestBody    []byte
	requestedModel string
}

// resolveSource returns the audit source, defaulting to "gateway_stream"
// for the gateway path that leaves it empty.
func (c streamAuditCtx) resolveSource() string {
	if c.source != "" {
		return c.source
	}
	return "gateway_stream"
}

// usageOrZero dereferences a possibly-nil usage pointer.
func usageOrZero(u *service.Usage) service.Usage {
	if u == nil {
		return service.Usage{}
	}
	return *u
}

// streamAuditResponseBody reconstructs an OpenAI-shape non-streaming
// response JSON from the accumulated streaming deltas, so the audit log
// stores a single coherent response body instead of raw SSE frames.
func streamAuditResponseBody(id, model, content, reasoning string, toolCalls []service.ToolCall, finishReason string, usage *service.Usage) []byte {
	msg := wire.ChatCompletionMessage{Role: "assistant"}
	if content != "" {
		msg.Content = &content
	}
	if reasoning != "" {
		msg.ReasoningContent = &reasoning
	}
	for i, tc := range toolCalls {
		idx := i
		argsJSON, _ := json.Marshal(tc.Arguments)
		msg.ToolCalls = append(msg.ToolCalls, wire.OpenAIToolCall{
			Index: &idx,
			ID:    tc.ID,
			Type:  "function",
			Function: wire.OpenAIFunctionCall{
				Name:      tc.Name,
				Arguments: string(argsJSON),
			},
		})
	}

	resp := wire.ChatCompletionResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []wire.ChatCompletionChoice{{
			Index:        0,
			Message:      msg,
			FinishReason: finishReason,
		}},
	}
	if usage != nil {
		resp.Usage = wire.ChatCompletionUsageFromService(*usage)
	}

	b, _ := json.Marshal(resp)
	return b
}
