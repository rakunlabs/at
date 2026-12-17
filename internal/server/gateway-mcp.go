package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/render"
	"github.com/rakunlabs/at/internal/service"
)

// GatewayMCPSSEHandler handles GET requests to MCP endpoints using the SSE transport.
// It opens a Server-Sent Events stream, sends the POST endpoint URL, then keeps alive.
// MCP clients that use SSE transport (e.g. OpenCode) connect via GET first.
func (s *Server) GatewayMCPSSEHandler(w http.ResponseWriter, r *http.Request) {
	if s.mcpServerStore == nil {
		httpResponse(w, "mcp server store not configured", http.StatusServiceUnavailable)
		return
	}

	if _, ok := s.authorizeGatewayMCPServer(w, r); !ok {
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		httpResponse(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	// Build the POST endpoint URL (same path the client should POST JSON-RPC to).
	postURL := r.URL.Path

	// Set SSE headers.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	// Send the endpoint event — tells the client where to POST requests.
	_, _ = fmt.Fprintf(w, "event: endpoint\ndata: %s\n\n", postURL)
	flusher.Flush()

	// Keep the SSE connection alive until the client disconnects.
	// Send periodic pings to prevent timeouts.
	ctx := r.Context()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// GatewayMCPHandler handles MCP protocol requests at /gateway/v1/mcp/{name}.
// Each named endpoint can expose custom HTTP tools, builtins, upstreams, or workflows.
// Auth uses the same Bearer token mechanism as the gateway chat completions endpoint unless the named server is public.
func (s *Server) GatewayMCPHandler(w http.ResponseWriter, r *http.Request) {
	if s.mcpServerStore == nil {
		httpResponse(w, "mcp server store not configured", http.StatusServiceUnavailable)
		return
	}

	if r.Method != http.MethodPost {
		httpResponse(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	mcpSrv, ok := s.authorizeGatewayMCPServer(w, r)
	if !ok {
		return
	}

	// Parse the JSON-RPC request.
	raw, err := io.ReadAll(io.LimitReader(r.Body, 32<<20))
	if err != nil {
		httpResponse(w, fmt.Sprintf("invalid request: %v", err), http.StatusBadRequest)
		return
	}
	// A JSON-RPC response from the client answers a forwarded elicitation.
	if s.gatewayMCPClientResponse(w, r, mcpSrv, raw) {
		return
	}
	req, err := decodeGatewayMCPRequest(raw)
	if err != nil {
		httpResponse(w, fmt.Sprintf("invalid request: %v", err), http.StatusBadRequest)
		return
	}

	// A request carrying modern _meta is served statelessly (2026-07-28).
	modern, eraErr := admitModernMCP(r, req, gatewayMCPServerName(mcpSrv))
	if eraErr != nil {
		writeMCPEraError(w, rpcID(req), eraErr)
		return
	}
	if modern != nil {
		*r = *r.WithContext(context.WithValue(r.Context(), mcpModernKey{}, modern))
		switch req.Method {
		case "initialize", "ping", "logging/setLevel", "notifications/initialized":
			// Legacy-only methods do not exist in the modern revision.
			writeMCPEraError(w, rpcID(req), &mcpEraError{http.StatusNotFound, &service.MCPError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}})
			return
		case "subscriptions/listen":
			s.gwGenMCPListen(w, r, req)
			return
		}
	}

	// Route by method.
	switch req.Method {
	case "initialize":
		if s.gatewayMCP != nil {
			w.Header().Set("Mcp-Session-Id", s.gatewayMCP.open(mcpSrv.ID, gatewayMCPCredential(r), req.Params))
		}
		s.gwGenMCPInitialize(w, req, mcpSrv)
	case "server/discover":
		s.gwGenMCPDiscover(w, r, req, mcpSrv)
	case "notifications/initialized", "notifications/cancelled":
		// Per MCP Streamable HTTP, notifications are acknowledged with 202.
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		mcpResult(w, rpcID(req), map[string]any{})
	case "tools/list":
		s.gwGenMCPListTools(r.Context(), w, req, mcpSrv)
	case "tools/call":
		s.gwGenMCPCallTool(w, r, req, mcpSrv)
	default:
		if s.gwGenMCPSkillMethod(w, r, req, mcpSrv) {
			return
		}
		if modern != nil {
			writeMCPEraError(w, rpcID(req), &mcpEraError{http.StatusNotFound, &service.MCPError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}})
			return
		}
		mcpError(w, rpcID(req), -32601, fmt.Sprintf("method not found: %s", req.Method))
	}
}

func (s *Server) authorizeGatewayMCPServer(w http.ResponseWriter, r *http.Request) (*service.MCPServer, bool) {
	name := r.PathValue("name")
	if name == "" {
		httpResponse(w, "mcp server name is required", http.StatusBadRequest)
		return nil, false
	}

	// An access token AT issued as the MCP authorization server runs as the
	// account that signed in, not as the server's Run as identity.
	if token := bearerToken(r); strings.HasPrefix(token, mcpAuthAccessPrefix) {
		r.Header.Del("Authorization")
		return s.admitMCPAuthAccess(w, r, name, token)
	}

	auth, errMsg := s.authenticateRequest(r)
	if errMsg == tokenPausedMessage {
		httpResponse(w, errMsg, http.StatusUnauthorized)
		return nil, false
	}

	var mcpSrv *service.MCPServer
	var err error
	machineStore, machine := s.mcpServerStore.(service.GatewayMCPAdmissionStorer)
	if machine {
		workspace := ""
		if auth != nil && auth.token != nil {
			workspace = auth.token.WorkspaceID
			if workspace == "" {
				httpResponse(w, "gateway token has no workspace binding", http.StatusForbidden)
				return nil, false
			}
		}
		mcpSrv, err = machineStore.GetGatewayMCPRoute(r.Context(), name, workspace)
	} else {
		mcpSrv, err = s.mcpServerStore.GetMCPServerByName(r.Context(), name)
	}
	if err != nil {
		slog.Error("get mcp server failed", "name", name, "error", err)
		if errors.Is(err, service.ErrWorkspaceConflict) {
			httpResponse(w, "MCP name is ambiguous; use a gateway token bound to its workspace", http.StatusConflict)
			return nil, false
		}
		if errors.Is(err, service.ErrWorkspaceRequired) || errors.Is(err, service.ErrAccessDenied) {
			httpResponse(w, "MCP workspace access denied", http.StatusForbidden)
			return nil, false
		}
		httpResponse(w, "internal error looking up MCP server", http.StatusInternalServerError)
		return nil, false
	}

	if auth == nil {
		// A browser request carrying a rejected credential must not fall back
		// to public admission: gatewayMCPCORS opens these paths cross-origin
		// for any request presenting a credential header, so the fallback
		// would let any website read a public server with a junk token.
		if r.Header.Get("Origin") != "" && gatewayMCPCredentialPresented(r) {
			s.gatewayMCPUnauthorized(w, r, name, true, errMsg)
			return nil, false
		}
		if mcpSrv == nil || !mcpSrv.Public {
			s.gatewayMCPUnauthorized(w, r, name, gatewayMCPCredentialPresented(r), errMsg)
			return nil, false
		}
		return s.bindGatewayMCPServer(w, r, mcpSrv, machineStore)
	}
	if auth.token != nil {
		*r = *r.WithContext(contextWithGatewayToken(r.Context(), auth.token))
	}

	if mcpSrv == nil {
		httpResponse(w, fmt.Sprintf("MCP server %q not found", name), http.StatusNotFound)
		return nil, false
	}
	if mcpSrv.Public {
		return s.bindGatewayMCPServer(w, r, mcpSrv, machineStore)
	}

	if auth.token != nil {
		mcpMode := service.ResolveAccessMode(auth.token.AllowedMCPsMode, auth.token.AllowedMCPs)
		if mcpMode == service.AccessModeNone {
			httpResponse(w, "token does not have access to any MCP servers", http.StatusForbidden)
			return nil, false
		}
		if mcpMode == service.AccessModeList && !slices.Contains(auth.token.AllowedMCPs, name) {
			httpResponse(w, fmt.Sprintf("token does not have access to MCP server %q", name), http.StatusForbidden)
			return nil, false
		}
	}

	return s.bindGatewayMCPServer(w, r, mcpSrv, machineStore)
}

func (s *Server) bindGatewayMCPServer(w http.ResponseWriter, r *http.Request, srv *service.MCPServer, store service.GatewayMCPAdmissionStorer) (*service.MCPServer, bool) {
	if store == nil {
		return srv, true
	}
	ctx, err := s.ResumeRuntimeSubject(r.Context(), "mcp", srv.ID, nil)
	if err != nil {
		slog.Warn("gateway MCP execution binding unavailable", "mcp_id", srv.ID, "error", err)
		httpResponse(w, "MCP execution identity unavailable: choose a Run as account for this MCP server (MCP Servers page), or check that the account is still an active workspace member", http.StatusForbidden)
		return nil, false
	}
	p, _, ok := service.ExecutionFromContext(ctx)
	if !ok || p.WorkspaceID != srv.WorkspaceID {
		httpResponse(w, "MCP workspace access denied", http.StatusForbidden)
		return nil, false
	}
	full, err := store.GetExecutionMCPServer(ctx, srv.ID)
	if err != nil || full == nil {
		slog.Warn("gateway MCP execution access denied", "mcp_id", srv.ID, "error", err)
		httpResponse(w, "MCP execution access denied", http.StatusForbidden)
		return nil, false
	}
	if full.Public != srv.Public {
		httpResponse(w, "MCP access configuration changed; retry the request", http.StatusForbidden)
		return nil, false
	}
	// All JSON-RPC methods (including tools/list and tools/call) must retain
	// this context; authentication alone is not an execution identity.
	*r = *r.WithContext(ctx)
	return full, true
}

// ─── Initialize ───

// negotiateMCPProtocolVersion echoes the client's requested protocol
// version when it is a revision AT's tools-only servers can satisfy;
// otherwise it falls back to the 2024-11-05 baseline (per MCP version
// negotiation rules the server responds with a version it supports).
// initialize is legacy-only: the modern revision is never negotiated here.
func negotiateMCPProtocolVersion(params any) string {
	if m, ok := params.(map[string]any); ok {
		if v, ok := m["protocolVersion"].(string); ok && !service.IsModernMCPVersion(v) && slices.Contains(gatewayMCPVersions, v) {
			return v
		}
	}
	return "2024-11-05"
}

func (s *Server) gwGenMCPInitialize(w http.ResponseWriter, req service.MCPRequest, srv *service.MCPServer) {
	caps := map[string]any{"tools": map[string]any{}}
	gatewaySkillCapabilities(caps, srv)
	result := map[string]any{
		"protocolVersion": negotiateMCPProtocolVersion(req.Params),
		"capabilities":    caps,
		"serverInfo": map[string]string{
			"name":    gatewayMCPServerName(srv),
			"version": "1.0.0",
		},
	}
	if gatewayPublishesSkills(srv) {
		result["instructions"] = gatewaySkillInstructions
	}

	mcpResult(w, rpcID(req), result)
}

// ─── List Tools ───

func (s *Server) gwGenMCPListTools(ctx context.Context, w http.ResponseWriter, req service.MCPRequest, srv *service.MCPServer) {
	runtime, err := s.gatewayMCPRuntime(ctx, srv)
	if err != nil {
		mcpError(w, rpcID(req), -32000, err.Error())
		return
	}
	defer closeMCPRuntime(ctx, runtime)
	tools := stripHeaderAnnotations(runtime.ListTools(ctx))
	result := map[string]any{"tools": tools}
	if modernMCPFromContext(ctx) != nil {
		result["ttlMs"] = gatewayMCPCacheTTL.Milliseconds()
		result["cacheScope"] = "private"
	}
	mcpResult(w, rpcID(req), completeResult(ctx, result))
}

// ─── Call Tool ───

func (s *Server) gwGenMCPCallTool(w http.ResponseWriter, r *http.Request, req service.MCPRequest, srv *service.MCPServer) {
	paramsRaw, err := json.Marshal(req.Params)
	if err != nil {
		mcpError(w, rpcID(req), -32602, "invalid params")
		return
	}

	var params gatewayToolCallParams
	if err := json.Unmarshal(paramsRaw, &params); err != nil {
		mcpError(w, rpcID(req), -32602, fmt.Sprintf("invalid params: %v", err))
		return
	}

	if params.Name == "" {
		mcpError(w, rpcID(req), -32602, "tool name is required")
		return
	}

	if modern := modernMCPFromContext(r.Context()); modern != nil {
		s.gwModernCallTool(w, r, req, srv, params, modern)
		return
	}

	elicitCtx, events := s.gatewayMCPElicitationContext(r.Context(), r, srv)
	call := s.gatewayToolCall(r, srv, params, elicitCtx, events != nil)
	serveMCPCallEvents(w, r, rpcID(req), params.Meta.ProgressToken, events, call)
}

// gatewayToolCallParams are the tools/call params the gateway reads.
type gatewayToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Meta      struct {
		ProgressToken any `json:"progressToken"`
	} `json:"_meta"`
	// MRTR retry fields (2026-07-28).
	InputResponses map[string]json.RawMessage `json:"inputResponses"`
	RequestState   string                     `json:"requestState"`
}

// gatewayToolCall returns the function that runs one tools/call. elicitCtx
// carries the elicitation relay; relaying lets a -32042 error reach the
// client intact (legacy clients that declared URL elicitation retry it
// themselves).
func (s *Server) gatewayToolCall(r *http.Request, srv *service.MCPServer, params gatewayToolCallParams, elicitCtx context.Context, relaying bool) func(context.Context) (any, *service.MCPError) {
	baseURL := s.publicBaseURL(r)
	protocolVersion := r.Header.Get("MCP-Protocol-Version")
	return func(ctx context.Context) (any, *service.MCPError) {
		ctx = mergeElicitation(ctx, elicitCtx)
		runtime, err := s.gatewayMCPRuntime(ctx, srv)
		if err != nil {
			return nil, &service.MCPError{Code: -32000, Message: err.Error()}
		}
		defer closeMCPRuntime(ctx, runtime)
		ctx, collector := service.ContextWithToolContentCollector(ctx)
		ctx = contextWithGatewayBaseURL(ctx, baseURL)
		ctx = contextWithMCPProtocolVersion(ctx, protocolVersion)
		if err := s.gatewayMCPTokenLimit(ctx); err != nil {
			return nil, &service.MCPError{Code: -32000, Message: err.Error()}
		}
		var finishScript func(string, error)
		if params.Name == codeModeToolName {
			ctx, finishScript = s.gatewayCodeModeSpan(ctx, params.Arguments)
		}
		result, err := runtime.CallTool(ctx, params.Name, params.Arguments)
		if finishScript != nil {
			finishScript(result, err)
		}
		if err != nil {
			// The client opens the URLs and retries the call.
			if required := service.URLElicitationRequiredError(err); required != nil && relaying {
				return nil, required
			}
			var notFound *mcpToolNotFoundError
			if errors.As(err, &notFound) {
				return nil, &service.MCPError{Code: -32602, Message: err.Error()}
			}
			return nil, &service.MCPError{Code: -32000, Message: err.Error()}
		}
		content := []service.ToolContent{{Type: "text", Text: result}}
		content = append(content, collector.Content()...)
		return map[string]any{"content": content}, nil
	}
}

// mergeElicitation carries the relay values of from onto ctx (the call's
// context is r.Context(); from was derived from it before the call).
func mergeElicitation(ctx, from context.Context) context.Context {
	if e := service.ElicitorFromContext(from); e != nil {
		ctx = service.ContextWithElicitor(ctx, e)
		ctx = service.CopyElicitationContext(ctx, from)
	}
	return ctx
}

// mcpCallKeepAlive is how long a tools/call may run silently before the
// response switches to SSE. Image and video generation routinely take minutes,
// and a response that writes nothing until the end is cut by reverse proxies
// (nginx defaults to 60s, Cloudflare to 100s) and by MCP clients' own request
// timeouts, although AT itself sets no deadline on the call.
var mcpCallKeepAlive = 10 * time.Second

// serveMCPCall runs call and answers with plain JSON when it finishes within
// mcpCallKeepAlive. Otherwise, if the client accepts Streamable HTTP SSE, it
// commits an SSE response and keeps it alive with a comment per interval plus
// notifications/progress when the client supplied a progressToken (clients
// that reset their timeout on progress then wait indefinitely), and delivers
// the JSON-RPC response as the final event.
func serveMCPCall(w http.ResponseWriter, r *http.Request, id any, progressToken any, call func(context.Context) (any, *service.MCPError)) {
	serveMCPCallEvents(w, r, id, progressToken, nil, call)
}

// serveMCPCallEvents is serveMCPCall with server-to-client messages: each
// value received from events (an elicitation request, a completion
// notification) switches the response to SSE at once and is written to it.
// Callers only send events when the client accepts SSE.
func serveMCPCallEvents(w http.ResponseWriter, r *http.Request, id any, progressToken any, events <-chan any, call func(context.Context) (any, *service.MCPError)) {
	type reply struct {
		result any
		err    *service.MCPError
	}
	ctx := r.Context()
	done := make(chan reply, 1)
	go func() {
		result, err := call(ctx)
		done <- reply{result: result, err: err}
	}()
	writePlain := func(out reply) {
		if out.err != nil {
			mcpErrorFull(w, id, out.err)
			return
		}
		mcpResult(w, id, out.result)
	}

	flusher, canFlush := w.(http.Flusher)
	if !canFlush || !acceptsEventStream(r) {
		select {
		case out := <-done:
			writePlain(out)
		case <-ctx.Done():
		}
		return
	}

	ticker := time.NewTicker(mcpCallKeepAlive)
	defer ticker.Stop()
	started := time.Now()
	streaming := false
	startStream := func() {
		if !streaming {
			streaming = true
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-events:
			startStream()
			writeMCPEvent(w, event)
			flusher.Flush()
		case out := <-done:
			if !streaming {
				writePlain(out)
				return
			}
			resp := mcpWireResponse{Jsonrpc: "2.0", ID: id, Error: out.err}
			if out.err == nil {
				raw, err := json.Marshal(out.result)
				if err != nil {
					resp.Error = &service.MCPError{Code: -32603, Message: fmt.Sprintf("marshal result: %v", err)}
				} else {
					resp.Result = raw
				}
			}
			writeMCPEvent(w, resp)
			flusher.Flush()
			return
		case <-ticker.C:
			startStream()
			_, _ = fmt.Fprint(w, ": keep-alive\n\n")
			if progressToken != nil {
				elapsed := int(time.Since(started).Seconds())
				writeMCPEvent(w, map[string]any{
					"jsonrpc": "2.0",
					"method":  "notifications/progress",
					"params": map[string]any{
						"progressToken": progressToken,
						"progress":      elapsed,
						"message":       fmt.Sprintf("still running (%ds)", elapsed),
					},
				})
			}
			flusher.Flush()
		}
	}
}

func writeMCPEvent(w io.Writer, message any) {
	data, err := json.Marshal(message)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
}

func acceptsEventStream(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept"), ",") {
		mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(part))
		if err == nil && mediaType == "text/event-stream" {
			return true
		}
	}
	return false
}

// newMCPClient creates an MCPClient for the given upstream, dispatching to
// either the stdio process manager or the HTTP client based on config.
func (s *Server) newMCPClient(ctx context.Context, upstream service.MCPUpstream) (service.MCPClient, error) {
	lease, err := s.acquireMCPClient(ctx, upstream)
	return lease.client, err
}

func (s *Server) acquireMCPClient(ctx context.Context, upstream service.MCPUpstream) (mcpClientLease, error) {
	// Resolve {{var:key}} references in env values and args.
	if s.variableStore != nil {
		upstream = s.resolveUpstreamVarsContext(ctx, upstream)
	}

	if upstream.Command != "" {
		client, err := s.stdioManager.GetOrCreate(upstream)
		return mcpClientLease{client: client, owned: false}, err
	}
	if upstream.Auth != nil {
		// An OAuth upstream sends an account's credential, so it always takes
		// the scoped execution client (mcp.use, tool admission) when a run is
		// bound, even inside the legacy builder Chats uses for stdio pooling.
		if _, _, bound := service.ExecutionFromContext(ctx); bound {
			client, err := s.newExecutionMCPClient(ctx, upstream)
			return mcpClientLease{client: client, owned: true}, err
		}
	}
	opts, err := s.mcpUpstreamClientOptions(ctx, upstream)
	if err != nil {
		return mcpClientLease{}, err
	}
	client, err := service.NewHTTPMCPClient(ctx, upstream.URL, opts...)
	return mcpClientLease{client: client, owned: true}, err
}

// ─── HTTP Tool Execution ───

func (s *Server) callGatewayMCPHTTPTool(ctx context.Context, tool service.MCPHTTPTool, args map[string]any) (string, error) {
	if args == nil {
		args = make(map[string]any)
	}

	// Resolve variable values for headers (support {{var:key}} syntax).
	resolvedHeaders := make(map[string]string, len(tool.Headers))
	for k, v := range tool.Headers {
		resolved, err := s.resolveTemplateContext(ctx, v, args)
		if err != nil {
			return "", fmt.Errorf("failed to resolve header %q: %w", k, err)
		}
		resolvedHeaders[k] = resolved
	}

	// Resolve URL template.
	resolvedURL, err := s.resolveTemplateContext(ctx, tool.URL, args)
	if err != nil {
		return "", fmt.Errorf("failed to resolve URL template: %w", err)
	}

	// Resolve body template.
	var bodyReader io.Reader
	if tool.BodyTemplate != "" {
		resolvedBody, err := s.resolveTemplateContext(ctx, tool.BodyTemplate, args)
		if err != nil {
			return "", fmt.Errorf("failed to resolve body template: %w", err)
		}
		bodyReader = strings.NewReader(resolvedBody)
	} else if tool.Method == "POST" || tool.Method == "PUT" || tool.Method == "PATCH" {
		// If no body template but method expects a body, send args as JSON.
		data, _ := json.Marshal(args)
		bodyReader = bytes.NewReader(data)
	}

	method := strings.ToUpper(tool.Method)
	if method == "" {
		method = "GET"
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, resolvedURL, bodyReader)
	if err != nil {
		return "", fmt.Errorf("failed to create HTTP request: %w", err)
	}

	for k, v := range resolvedHeaders {
		httpReq.Header.Set(k, v)
	}

	// Default Content-Type for POST/PUT/PATCH if not set.
	if (method == "POST" || method == "PUT" || method == "PATCH") && httpReq.Header.Get("Content-Type") == "" {
		httpReq.Header.Set("Content-Type", "application/json")
	}

	// No client deadline: the caller's context bounds the call, so a slow
	// upstream (media generation) is not cut at an arbitrary limit.
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("HTTP request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	// Read response body with 1MB limit.
	const maxBody = 1048576
	limitReader := io.LimitReader(resp.Body, int64(maxBody+1))
	body, err := io.ReadAll(limitReader)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	truncated := false
	if len(body) > maxBody {
		body = body[:maxBody]
		truncated = true
	}

	// Build result.
	result := map[string]any{
		"status":      resp.StatusCode,
		"status_text": resp.Status,
		"body":        string(body),
	}
	if truncated {
		result["truncated"] = true
	}

	resultJSON, _ := json.Marshal(result)
	return string(resultJSON), nil
}

// resolveVarRefs resolves {{var:key}} references in val against the
// variable store. Unresolvable references are left in place (with a
// warning) so misconfiguration is visible rather than silently empty.
func (s *Server) resolveVarRefs(val string) string {
	return s.resolveVarRefsContext(context.Background(), val)
}

func (s *Server) resolveVarRefsContext(ctx context.Context, val string) string {
	if !strings.Contains(val, "{{var:") {
		return val
	}
	if s.variableStore == nil {
		return val
	}
	resolved := val
	for {
		idx := strings.Index(resolved, "{{var:")
		if idx == -1 {
			break
		}
		end := strings.Index(resolved[idx:], "}}")
		if end == -1 {
			break
		}
		key := resolved[idx+len("{{var:") : idx+end]
		v, err := s.variableStore.GetVariableByKey(ctx, key)
		if err != nil || v == nil {
			slog.Warn("failed to resolve variable reference", "key", key, "error", err)
			break
		}
		resolved = resolved[:idx] + v.Value + resolved[idx+end+2:]
	}
	return resolved
}

func (s *Server) resolveUpstreamVarsContext(ctx context.Context, upstream service.MCPUpstream) service.MCPUpstream {
	resolve := func(value string) string { return s.resolveVarRefsContext(ctx, value) }

	if len(upstream.Env) > 0 {
		resolved := make(map[string]string, len(upstream.Env))
		for k, v := range upstream.Env {
			resolved[k] = resolve(v)
		}
		upstream.Env = resolved
	}

	if len(upstream.Args) > 0 {
		resolved := make([]string, len(upstream.Args))
		for i, v := range upstream.Args {
			resolved[i] = resolve(v)
		}
		upstream.Args = resolved
	}

	if upstream.URL != "" {
		upstream.URL = resolve(upstream.URL)
	}

	return upstream
}

func (s *Server) resolveTemplateContext(ctx context.Context, tmplStr string, args map[string]any) (string, error) {
	// First resolve {{var:key}} references.
	resolved := tmplStr
	if s.variableStore != nil && strings.Contains(resolved, "{{var:") {
		for {
			idx := strings.Index(resolved, "{{var:")
			if idx == -1 {
				break
			}
			end := strings.Index(resolved[idx:], "}}")
			if end == -1 {
				break
			}
			key := resolved[idx+len("{{var:") : idx+end]
			v, err := s.variableStore.GetVariableByKey(ctx, key)
			if err != nil {
				return "", fmt.Errorf("variable %q lookup failed: %w", key, err)
			}
			val := ""
			if v != nil {
				val = v.Value
			}
			resolved = resolved[:idx] + val + resolved[idx+end+2:]
		}
	}

	// Then resolve Go template placeholders via mugo (internal/render), which
	// brings the full sprig/mugo function set — strings, math, crypto, json,
	// yaml, regex, time, etc. See https://rytsh.io/mugo/functions/reference.html
	if !strings.Contains(resolved, "{{") {
		return resolved, nil
	}

	out, err := render.ExecuteWithData(resolved, args)
	if err != nil {
		return "", fmt.Errorf("execute template: %w", err)
	}

	return string(out), nil
}

// ─── MCP Response Helpers ───

// mcpWireResponse is a JSON-RPC response with any id (numbers, strings or
// a raw id echoed verbatim).
type mcpWireResponse struct {
	Jsonrpc string            `json:"jsonrpc"`
	ID      any               `json:"id"`
	Result  json.RawMessage   `json:"result,omitempty"`
	Error   *service.MCPError `json:"error,omitempty"`
}

func mcpResult(w http.ResponseWriter, id any, result any) {
	resultJSON, err := json.Marshal(result)
	if err != nil {
		mcpError(w, id, -32603, fmt.Sprintf("marshal result: %v", err))
		return
	}

	resp := mcpWireResponse{
		Jsonrpc: "2.0",
		ID:      id,
		Result:  resultJSON,
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// mcpErrorFull writes an error including its data (e.g. the elicitations of
// a -32042 URLElicitationRequiredError).
func mcpErrorFull(w http.ResponseWriter, id any, e *service.MCPError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(mcpWireResponse{Jsonrpc: "2.0", ID: id, Error: e})
}

func mcpError(w http.ResponseWriter, id any, code int, message string) {
	resp := mcpWireResponse{
		Jsonrpc: "2.0",
		ID:      id,
		Error: &service.MCPError{
			Code:    code,
			Message: message,
		},
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// gatewayMCPTokenLimit refuses a gateway MCP tool call (and every call a
// code_execute script makes) once the calling API token has used up its
// token or spend budget, like the gateway's model endpoints. Tools that call
// models (generate_image, agent_run, decide) are charged to the token, so a
// script could otherwise keep spending past the limit. A failed usage read
// is logged and lets the call through, as on the other endpoints.
func (s *Server) gatewayMCPTokenLimit(ctx context.Context) error {
	token := gatewayTokenFromContext(ctx)
	if token == nil {
		return nil
	}
	message, err := s.checkTokenLimits(ctx, &authResult{token: token})
	if err != nil {
		slog.Warn("gateway MCP: token limit check failed", "token_id", token.ID, "error", err)
		return nil
	}
	if message != "" {
		return errors.New(message)
	}
	return nil
}
