package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// Gateway MCP endpoints are dual-era. A request whose params._meta carries
// io.modelcontextprotocol/protocolVersion is served statelessly under the
// 2026-07-28 revision: headers are validated against the body, results
// carry resultType (and ttlMs/cacheScope on cacheable results), unknown
// methods answer HTTP 404, and elicitation from upstreams reaches the client
// through Multi Round-Trip Requests (gateway-mcp-mrtr.go). Anything else is
// the legacy protocol, unchanged: initialize, Mcp-Session-Id and
// server-initiated elicitation on the call's SSE stream.

// gatewayMCPVersions are the revisions the gateway serves, newest first.
var gatewayMCPVersions = []string{service.MCPModernProtocolVersion, "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// gatewayMCPCacheTTL is the freshness hint on cacheable modern results.
// Lists can change whenever someone edits the server, so it is short.
const gatewayMCPCacheTTL = 60 * time.Second

type mcpModernKey struct{}

// mcpModernRequest is the per-request state of a modern call.
type mcpModernRequest struct {
	serverName string
	// capabilities are the client's io.modelcontextprotocol/clientCapabilities.
	capabilities map[string]any
}

func modernMCPFromContext(ctx context.Context) *mcpModernRequest {
	m, _ := ctx.Value(mcpModernKey{}).(*mcpModernRequest)
	return m
}

// rpcID is the id to echo: the raw id when the request used one (string
// ids included), else the numeric one.
func rpcID(req service.MCPRequest) any {
	if len(req.RPCID) > 0 {
		return req.RPCID
	}
	return req.ID
}

// decodeGatewayMCPRequest parses a JSON-RPC request, accepting string ids.
func decodeGatewayMCPRequest(raw []byte) (service.MCPRequest, error) {
	var wire struct {
		Jsonrpc string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  any             `json:"params"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return service.MCPRequest{}, err
	}
	req := service.MCPRequest{Jsonrpc: wire.Jsonrpc, Method: wire.Method, Params: wire.Params}
	if id := strings.TrimSpace(string(wire.ID)); id != "" && id != "null" {
		var n int
		if json.Unmarshal(wire.ID, &n) == nil && fmt.Sprint(n) == id {
			req.ID = n
		} else {
			req.RPCID = wire.ID
		}
	}
	return req, nil
}

func requestMeta(params any) map[string]any {
	m, _ := params.(map[string]any)
	meta, _ := m["_meta"].(map[string]any)
	return meta
}

// mcpEraError is a modern-protocol rejection with its HTTP status.
type mcpEraError struct {
	status int
	err    *service.MCPError
}

// admitModernMCP decides the era of req. It returns a modern request state
// (nil for legacy) or the error to answer with.
func admitModernMCP(r *http.Request, req service.MCPRequest, serverName string) (*mcpModernRequest, *mcpEraError) {
	meta := requestMeta(req.Params)
	version, hasVersion := meta[service.MCPMetaProtocolVersion].(string)
	header := r.Header.Get("MCP-Protocol-Version")
	if !hasVersion {
		if service.IsModernMCPVersion(header) && req.Method != "initialize" {
			return nil, &mcpEraError{http.StatusBadRequest, &service.MCPError{Code: service.MCPErrHeaderMismatch, Message: "Header mismatch: MCP-Protocol-Version " + header + " requires params._meta." + service.MCPMetaProtocolVersion}}
		}
		return nil, nil
	}
	if !service.IsModernMCPVersion(version) || !slices.Contains(gatewayMCPVersions, version) {
		data, _ := json.Marshal(map[string]any{"supported": gatewayMCPVersions, "requested": version})
		return nil, &mcpEraError{http.StatusBadRequest, &service.MCPError{Code: service.MCPErrUnsupportedProtocolVersion, Message: "Unsupported protocol version", Data: data}}
	}
	mismatch := func(format string, args ...any) *mcpEraError {
		return &mcpEraError{http.StatusBadRequest, &service.MCPError{Code: service.MCPErrHeaderMismatch, Message: "Header mismatch: " + fmt.Sprintf(format, args...)}}
	}
	if header != version {
		return nil, mismatch("MCP-Protocol-Version header %q does not match body %q", header, version)
	}
	if got := r.Header.Get("Mcp-Method"); got != req.Method {
		return nil, mismatch("Mcp-Method header %q does not match body %q", got, req.Method)
	}
	var bodyName string
	nameRequired := false
	if m, ok := req.Params.(map[string]any); ok {
		switch req.Method {
		case "tools/call", "prompts/get":
			bodyName, _ = m["name"].(string)
			nameRequired = true
		case "resources/read":
			bodyName, _ = m["uri"].(string)
			nameRequired = true
		}
	}
	if nameRequired {
		raw := r.Header.Get("Mcp-Name")
		if raw == "" {
			return nil, mismatch("Mcp-Name header is required for %s", req.Method)
		}
		got, err := service.DecodeMCPHeaderValue(raw)
		if err != nil || got != bodyName {
			return nil, mismatch("Mcp-Name header does not match the request body")
		}
	}
	caps, _ := meta[service.MCPMetaClientCapabilities].(map[string]any)
	return &mcpModernRequest{serverName: serverName, capabilities: caps}, nil
}

// writeMCPEraError answers with a JSON-RPC error and an HTTP status.
func writeMCPEraError(w http.ResponseWriter, id any, e *mcpEraError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	_ = json.NewEncoder(w).Encode(mcpWireResponse{Jsonrpc: "2.0", ID: id, Error: e.err})
}

// completeResult adds the fields every modern result carries: resultType
// and the server's identity in _meta. Legacy results are returned as is.
func completeResult(ctx context.Context, result any) any {
	modern := modernMCPFromContext(ctx)
	if modern == nil {
		return result
	}
	m := resultMap(result)
	if _, ok := m["resultType"]; !ok {
		m["resultType"] = "complete"
	}
	meta, _ := m["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta[service.MCPMetaServerInfo] = map[string]string{"name": modern.serverName, "version": "1.0.0"}
	m["_meta"] = meta
	return m
}

func resultMap(result any) map[string]any {
	if m, ok := result.(map[string]any); ok {
		out := make(map[string]any, len(m)+2)
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	out := map[string]any{}
	if raw, err := json.Marshal(result); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

// cacheable adds ttlMs and cacheScope to a cacheable modern result. Every
// gateway answer depends on the caller's credential, so the scope is
// private.
func cacheable(r *http.Request, result map[string]any) map[string]any {
	if modernMCPFromContext(r.Context()) == nil {
		return result
	}
	result["ttlMs"] = gatewayMCPCacheTTL.Milliseconds()
	result["cacheScope"] = "private"
	return result
}

// mcpResultFor writes result, completed for modern requests.
func mcpResultFor(w http.ResponseWriter, r *http.Request, id any, result any) {
	mcpResult(w, id, completeResult(r.Context(), result))
}

// gwGenMCPDiscover answers server/discover.
func (s *Server) gwGenMCPDiscover(w http.ResponseWriter, r *http.Request, req service.MCPRequest, srv *service.MCPServer) {
	caps := map[string]any{"tools": map[string]any{}}
	gatewaySkillCapabilities(caps, srv)
	result := map[string]any{
		"supportedVersions": gatewayMCPVersions,
		"capabilities":      caps,
		"_meta":             map[string]any{service.MCPMetaServerInfo: map[string]string{"name": gatewayMCPServerName(srv), "version": "1.0.0"}},
	}
	if gatewayPublishesSkills(srv) {
		result["instructions"] = gatewaySkillInstructions
	}
	result["ttlMs"] = gatewayMCPCacheTTL.Milliseconds()
	result["cacheScope"] = "private"
	result["resultType"] = "complete"
	mcpResult(w, rpcID(req), result)
}

const gatewaySkillInstructions = "This server publishes skills (io.modelcontextprotocol/skills): call skills/list, then read a skill's SKILL.md before using the tools it describes."

func gatewayMCPServerName(srv *service.MCPServer) string {
	return fmt.Sprintf("at-mcp-%s", srv.Name)
}

// gwGenMCPListen answers subscriptions/listen. The gateway emits no
// change notifications (lists are recomputed per request and carry a short
// ttlMs), so it acknowledges an empty filter and keeps the stream open
// until the client closes it, ending it gracefully on shutdown.
func (s *Server) gwGenMCPListen(w http.ResponseWriter, r *http.Request, req service.MCPRequest) {
	flusher, ok := w.(http.Flusher)
	if !ok || !acceptsEventStream(r) {
		mcpErrorFull(w, rpcID(req), &service.MCPError{Code: -32600, Message: "subscriptions/listen needs an SSE (text/event-stream) response"})
		return
	}
	id := rpcID(req)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	writeMCPEvent(w, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/subscriptions/acknowledged",
		"params":  map[string]any{"_meta": map[string]any{service.MCPMetaSubscriptionID: id}, "notifications": map[string]any{}},
	})
	flusher.Flush()
	ticker := time.NewTicker(mcpCallKeepAlive)
	defer ticker.Stop()
	shutdown := s.ctx
	if shutdown == nil {
		shutdown = context.Background()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-shutdown.Done():
			writeMCPEvent(w, mcpWireResponse{Jsonrpc: "2.0", ID: id, Result: rawJSON(map[string]any{
				"resultType": "complete",
				"_meta":      map[string]any{service.MCPMetaSubscriptionID: id},
			})})
			flusher.Flush()
			return
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ":\n\n")
			flusher.Flush()
		}
	}
}

func rawJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// stripHeaderAnnotations removes x-mcp-header from tool schemas the gateway
// re-advertises. Those annotations describe headers for the upstream, which
// AT's own client already sends; a gateway client mirroring them to AT
// would only add headers AT would have to validate and drop.
func stripHeaderAnnotations(tools []service.Tool) []service.Tool {
	out := make([]service.Tool, len(tools))
	for i, tool := range tools {
		out[i] = tool
		// The gateway answers tools/call with text content only, and a
		// server that declares an outputSchema must return structuredContent.
		out[i].OutputSchema = nil
		if service.ContainsMCPHeaderAnnotation(tool.InputSchema) {
			stripped, _ := stripHeaderKeys(tool.InputSchema).(map[string]any)
			out[i].InputSchema = stripped
		}
	}
	return out
}

func stripHeaderKeys(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, child := range t {
			if k == "x-mcp-header" {
				continue
			}
			out[k] = stripHeaderKeys(child)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = stripHeaderKeys(child)
		}
		return out
	}
	return v
}
