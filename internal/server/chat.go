package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/gateway/wire"

	"github.com/rakunlabs/at/internal/service"
)

// AdminChatCompletions handles browser model calls from /api/v1/chats/completions
// and the shared /api/v1/chat/completions used by embedded AI assistants.
// Both use authenticated workspace admission rather than gateway API tokens.
func (s *Server) AdminChatCompletions(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/chats/completions") && r.Header.Get("X-AT-Stream-ID") != "" {
		s.startChatStream(w, r, s.AdminChatCompletions)
		return
	}
	source := "assistant"
	if strings.HasSuffix(r.URL.Path, "/chats/completions") {
		source = "chats"
	}
	r = r.WithContext(withUserUsage(r.Context(), source))
	// Parse request (same format as gateway). Capture the raw bytes first
	// so the LLM audit log can persist the exact request.
	rawBody, _ := io.ReadAll(r.Body)
	var req wire.ChatCompletionRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("invalid request body: %v", err),
				"type":    "invalid_request_error",
			},
		}, http.StatusBadRequest)
		return
	}
	if source == "chats" && !s.resolveChatReferences(w, r, rawBody, &req) {
		return
	}
	traceID, sessionID := auditTraceInfo(r, req.Metadata)
	upstreamSession := sessionID
	if upstreamSession == "" && source == "chats" {
		var conv struct {
			ID string `json:"at_conversation_id"`
		}
		if json.Unmarshal(rawBody, &conv) == nil {
			upstreamSession = auditCorrelationID(conv.ID)
		}
	}
	r = withUpstreamSession(r, traceID, upstreamSession)

	// Parse model: "provider_key/actual_model"
	providerKey, actualModel, err := parseModelID(req.Model)
	if err != nil {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": err.Error(),
				"type":    "invalid_request_error",
				"code":    "model_not_found",
			},
		}, http.StatusBadRequest)
		return
	}

	// Look up provider
	info, err := s.chatProviderInfo(r.Context(), providerKey, actualModel)
	if err != nil {
		status, code := http.StatusBadGateway, "server_error"
		msg := fmt.Sprintf("provider resolution failed: %v", err)
		var unavailable *chatProviderUnavailableError
		switch {
		case errors.As(err, &unavailable):
			status, code = http.StatusNotFound, "model_not_found"
			msg = unavailable.message
		case errors.Is(err, service.ErrAccessDenied):
			status, code = http.StatusForbidden, "access_denied"
			msg = fmt.Sprintf("this workspace cannot use provider %q", providerKey)
		case errors.Is(err, service.ErrAccessResourceNotFound), errors.Is(err, service.ErrProviderDisabled):
			status, code = http.StatusNotFound, "model_not_found"
			msg = fmt.Sprintf("provider %q or model %q is not available in this workspace", providerKey, actualModel)
		}
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": msg,
				"type":    "invalid_request_error",
				"code":    code,
			},
		}, status)
		return
	}

	// Optional model validation
	if len(info.models) > 0 && !info.hasModel(actualModel) {
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("model %q is not available for provider %q; available models: %v", actualModel, providerKey, info.models),
				"type":    "invalid_request_error",
				"code":    "model_not_found",
			},
		}, http.StatusNotFound)
		return
	}

	provider := info.provider
	providerType := info.providerType

	slog.Debug("admin chat request",
		"provider", providerKey,
		"model", actualModel,
		"provider_type", providerType,
		"messages", len(req.Messages),
		"tools", len(req.Tools),
	)

	// Translate tools
	tools := wire.TranslateOpenAITools(req.Tools)

	// Translate messages based on provider type. buildProviderMessages is
	// the single source of truth (it also covers bedrock, which needs the
	// Anthropic-style content-block shape so system prompts survive).
	mediaKey := ""
	if source == "chats" {
		var conv struct {
			ID string `json:"at_conversation_id"`
		}
		if json.Unmarshal(rawBody, &conv) == nil && conv.ID != "" {
			mediaKey = conv.ID + "|" + req.Model
			req.Messages, _ = boundWireMedia(req.Messages, s.chatMedia.get(mediaKey))
		}
	}
	messages, _ := s.buildProviderMessages(providerType, req.Messages, nil)

	// Build per-request generation options from the client request.
	opts := wire.BuildChatOptions(&req)

	if req.Stream {
		audit := streamAuditCtx{
			endpoint: r.URL.Path, source: "chat",
			traceID: traceID, sessionID: sessionID, userField: req.User,
			requestBody: rawBody, requestedModel: req.Model,
		}
		committed, err := s.handleStreamingChat(w, r, nil, info.provider, info.RetryAfterCap(), providerKey, actualModel, req.Model, messages, tools, req.StreamOptions, opts, audit)
		// Rejected for its attachments: send fewer of them.
		for retry := 0; source == "chats" && err != nil && !committed && retry < chatMediaRetries && r.Context().Err() == nil; retry++ {
			trimmed, ok := s.recoverChatMedia(mediaKey, req.Messages, err)
			if !ok {
				break
			}
			clearStreamHeaders(w)
			req.Messages = trimmed
			messages, _ = s.buildProviderMessages(providerType, req.Messages, nil)
			committed, err = s.handleStreamingChat(w, r, nil, info.provider, info.RetryAfterCap(), providerKey, actualModel, req.Model, messages, tools, req.StreamOptions, opts, audit)
		}
		if err != nil && !committed {
			clearStreamHeaders(w)
			httpResponseJSON(w, map[string]any{"error": map[string]any{"message": err.Error(), "type": "server_error"}}, http.StatusBadGateway)
		}
		return
	}

	// Non-streaming
	started := time.Now()
	resp, err := provider.Chat(r.Context(), actualModel, messages, tools, opts)
	if err != nil {
		s.recordUsageAsync(r.Context(), nil, req.Model, service.Usage{}, time.Since(started).Milliseconds(), "error", classifyHTTPError(err), err.Error())
		slog.Error("admin chat provider failed", "provider", providerKey, "error", err)
		httpResponseJSON(w, map[string]any{
			"error": map[string]any{
				"message": fmt.Sprintf("provider error: %v", err),
				"type":    "server_error",
			},
		}, http.StatusBadGateway)
		return
	}

	// Forward provider headers
	s.recordUsageAsync(r.Context(), nil, req.Model, resp.Usage, time.Since(started).Milliseconds(), "ok", "", "")
	forwardProviderResponseHeaders(w.Header(), resp.Header)

	s.cacheThoughtSignatures(resp.ToolCalls)
	chatResp := wire.BuildOpenAIResponse(wire.GenerateChatID(), req.Model, resp)
	httpResponseJSON(w, chatResp, http.StatusOK)
}

// chatProviderInfo resolves the provider for the admin chat endpoint. An
// installation administrator keeps the global gateway registry, which is what
// the endpoint has always served. A scoped workspace member resolves through
// the workspace catalog instead, so the Playground cannot reach a provider or
// credential the member's workspace is not allowed to use.
func (s *Server) chatProviderInfo(ctx context.Context, key, model string) (ProviderInfo, error) {
	if a, ok := service.AccessPrincipalFromContext(ctx); ok && !a.PlatformAdmin {
		return s.workspaceProviderInfo(ctx, key, model)
	}
	info, ok := s.getProviderInfo(key)
	if !ok {
		// The registry holds only Default-workspace providers by bare key, so a
		// personal reference (provider:<id>) or a provider of the selected
		// non-default workspace is never in it. Those resolve through the
		// workspace catalog exactly as they do for a member.
		if _, scoped := service.AccessPrincipalFromContext(ctx); scoped && !s.providerDisabled(key) {
			if scopedInfo, err := s.workspaceProviderInfo(ctx, key, model); err == nil {
				return scopedInfo, nil
			}
		}
		available := s.availableProviderKeys()
		return ProviderInfo{}, &chatProviderUnavailableError{message: s.providerUnavailableMessage(key, fmt.Sprintf("provider %q not found; available: %v", key, available))}
	}
	if info.providerID != "" {
		route := &service.ProviderRoute{Record: service.ProviderRecord{ID: info.providerID, Key: key, WorkspaceID: service.DefaultWorkspaceID}, ActualModel: model}
		info.provider = s.providerForRoute(route, info.provider, "")
	}
	return info, nil
}

// chatProviderUnavailableError keeps the legacy registry's richer 404 message
// (provider availability) distinct from the workspace-catalog errors, which
// deliberately do not enumerate providers the caller may not list.
type chatProviderUnavailableError struct{ message string }

func (e *chatProviderUnavailableError) Error() string { return e.message }
