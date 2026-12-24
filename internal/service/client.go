package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// mcpProtocolVersion is the latest MCP protocol revision this client
// requests during initialize. Servers negotiate down to the version they
// support; the negotiated value is echoed back via the
// MCP-Protocol-Version header on subsequent requests (2025-06-18 spec).
const mcpProtocolVersion = "2025-11-25"

// MCPClient is the interface implemented by both HTTP and stdio MCP clients.
type MCPClient interface {
	ListTools(ctx context.Context) ([]Tool, error)
	CallTool(ctx context.Context, name string, arguments map[string]any) (string, error)
	Close() error
}

// MCPClientContextCloser is an optional extension used by runtimes that need
// cancellation-aware cleanup. MCPClient keeps Close for compatibility.
type MCPClientContextCloser interface {
	CloseContext(ctx context.Context) error
}

// MCP Protocol Types
type MCPRequest struct {
	Jsonrpc string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
	// RPCID is the raw id of a received request whose id is not an
	// integer (JSON-RPC allows strings); servers echo it instead of ID.
	RPCID json.RawMessage `json:"-"`
}

type MCPResponse struct {
	Jsonrpc string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *MCPError       `json:"error,omitempty"`
}

type MCPError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error makes a JSON-RPC error returned by an MCP server a Go error, so
// callers can inspect its code and data with errors.As.
func (e *MCPError) Error() string {
	return fmt.Sprintf("MCP error [%d]: %s", e.Code, e.Message)
}

type ListToolsResult struct {
	Tools []Tool `json:"tools"`
}

type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	// OutputSchema describes the tool's structuredContent (MCP 2025-06-18).
	// It is not sent to model providers; code_execute's searchTools shows it.
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	// Annotations are the MCP server's hints (readOnlyHint, …). They are
	// untrusted: use them for scheduling, never for authorization. Any type,
	// so a malformed value cannot fail the whole tool list.
	Annotations any    `json:"annotations,omitempty"`
	Strict      *bool  `json:"strict,omitempty"`
	Handler     string `json:"handler,omitempty"`      // function body for legacy imports or inline tools
	HandlerType string `json:"handler_type,omitempty"` // "js" (default) or "bash"
}

// ReadOnlyHint reports whether the MCP server declared the tool read-only.
func (t Tool) ReadOnlyHint() bool {
	hints, _ := t.Annotations.(map[string]any)
	readOnly, _ := hints["readOnlyHint"].(bool)
	return readOnly
}

type CallToolParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type CallToolResult struct {
	Content []ToolContent `json:"content"`
	// StructuredContent is the tool's JSON result (MCP 2025-06-18), matching
	// its outputSchema when it declares one.
	StructuredContent any  `json:"structuredContent,omitempty"`
	IsError           bool `json:"isError,omitempty"`
}

type ToolContent struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// Data and MimeType carry MCP image/audio blocks (base64 payload).
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	// URI, Name, Description and Size carry an MCP resource_link block
	// (protocol 2025-06-18): a file the client can fetch instead of inlining.
	URI         string `json:"uri,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// HTTPMCPClient handles communication with an MCP server over Streamable
// HTTP (single endpoint, JSON or SSE responses). It also tolerates plain
// JSON-mode servers (including older AT instances).
type HTTPMCPClient struct {
	baseURL              string
	endpointURL          string
	httpClient           *http.Client
	closeIdleConnections func()
	sessionID            string
	protocolVersion      string // negotiated during initialize
	serverName           string
	serverVersion        string
	instructions         string
	capabilities         MCPServerCapabilities
	responseMode         string
	nextID               int32
	headers              map[string]string

	// modern is set when the server speaks protocol 2026-07-28 (no
	// initialize, no session, per-request _meta, MRTR).
	modern      bool
	headerMu    sync.Mutex
	toolHeaders map[string][]mcpHeaderParam
}

// MCPConnectionInfo describes the transport negotiated by an MCP client.
// Streamable HTTP always uses one configured endpoint; ResponseMode reports
// whether the most recent request was answered as JSON or SSE.
type MCPConnectionInfo struct {
	Transport       string `json:"transport"`
	ResponseMode    string `json:"response_mode,omitempty"`
	ProtocolVersion string `json:"protocol_version,omitempty"`
	ServerName      string `json:"server_name,omitempty"`
	ServerVersion   string `json:"server_version,omitempty"`
}

// ConnectionInfo returns diagnostic metadata without exposing credentials or
// the configured endpoint URL.
func (c *HTTPMCPClient) ConnectionInfo() MCPConnectionInfo {
	return MCPConnectionInfo{
		Transport:       "streamable_http",
		ResponseMode:    c.responseMode,
		ProtocolVersion: c.protocolVersion,
		ServerName:      c.serverName,
		ServerVersion:   c.serverVersion,
	}
}

func NewHTTPMCPClient(ctx context.Context, baseURL string, opts ...HTTPMCPClientOption) (*HTTPMCPClient, error) {
	client := &HTTPMCPClient{
		baseURL:     baseURL,
		endpointURL: mcpEndpointURL(baseURL),
		httpClient:  &http.Client{},
		nextID:      1,
	}

	for _, opt := range opts {
		opt(client)
	}

	if err := client.initialize(ctx); err != nil {
		if client.closeIdleConnections != nil {
			client.closeIdleConnections()
		}
		return nil, err
	}

	return client, nil
}

// HTTPMCPClientOption configures an HTTPMCPClient.
type HTTPMCPClientOption func(*HTTPMCPClient)

// WithHeaders sets extra headers sent with every request.
func WithHeaders(headers map[string]string) HTTPMCPClientOption {
	return func(c *HTTPMCPClient) {
		c.headers = headers
	}
}

// WithMCPHTTPClient supplies the transport for all requests, including session
// initialization, streaming responses and session deletion.
func WithMCPHTTPClient(client *http.Client) HTTPMCPClientOption {
	return func(c *HTTPMCPClient) {
		c.httpClient = client
		// Capture the supplied client before an OAuth option wraps it. Only
		// this owned transport is closed, never the shared DefaultTransport.
		c.closeIdleConnections = client.CloseIdleConnections
	}
}

func (c *HTTPMCPClient) getNextID() int {
	return int(atomic.AddInt32(&c.nextID, 1) - 1)
}

// mcpEndpointURL is the configured URL, used verbatim.
//
// AT used to accept a base URL and append /mcp, which meant an explicitly
// configured endpoint was rewritten: /mcp/api became /mcp/api/mcp and /sse
// became /sse/mcp. A server whose path does not happen to end in /mcp could
// therefore not be addressed at all, and the rewrite was invisible until the
// upstream answered 404. The URL a person typed is now the URL that is
// dialled; only surrounding whitespace is removed.
func mcpEndpointURL(raw string) string {
	return strings.TrimSpace(raw)
}

func (c *HTTPMCPClient) sendRequest(ctx context.Context, req MCPRequest) (*MCPResponse, error) {
	return c.sendRequestHeaders(ctx, req, nil)
}

func (c *HTTPMCPClient) sendRequestHeaders(ctx context.Context, req MCPRequest, extra map[string]string) (*MCPResponse, error) {
	jsonData, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", c.endpointURL, bytes.NewBuffer(jsonData))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	// Streamable HTTP requires clients to accept both JSON and SSE responses.
	httpReq.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		httpReq.Header.Set(k, v)
	}
	if c.sessionID != "" {
		// Spec header plus the legacy header for older AT servers.
		httpReq.Header.Set("Mcp-Session-Id", c.sessionID)
		httpReq.Header.Set("X-Session-ID", c.sessionID)
	}
	if c.protocolVersion != "" {
		httpReq.Header.Set("MCP-Protocol-Version", c.protocolVersion)
	}
	for k, v := range extra {
		httpReq.Header.Set(k, v)
	}

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	// Save session ID if provided (spec header first, then legacy). Modern
	// servers have no sessions.
	if !c.modern {
		if sessionID := resp.Header.Get("Mcp-Session-Id"); sessionID != "" {
			c.sessionID = sessionID
		} else if sessionID := resp.Header.Get("X-Session-ID"); sessionID != "" {
			c.sessionID = sessionID
		}
	}

	// 202 Accepted (and bodyless 204) are valid for notifications.
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, &MCPHTTPError{StatusCode: resp.StatusCode, WWWAuthenticate: resp.Header.Get("WWW-Authenticate"), Body: string(body)}
	}

	mediaType := resp.Header.Get("Content-Type")
	if mt, _, parseErr := mime.ParseMediaType(mediaType); parseErr == nil {
		mediaType = mt
	}
	if mediaType == "text/event-stream" {
		c.responseMode = "sse"
	} else {
		c.responseMode = "json"
	}

	mcpResp, err := decodeMCPResponseBody(resp, req.ID, func(msg mcpServerMessage) {
		if msg.isNotification() {
			handleServerNotification(ctx, msg)
			return
		}
		// A request from the server on this stream (elicitation, ping): the
		// answer is POSTed back while the stream stays open.
		c.postServerResponse(ctx, answerServerRequest(ctx, c.serverName, msg))
	})
	if err != nil {
		return nil, err
	}
	if mcpResp == nil {
		// Empty 200 body — treat like an accepted notification.
		return nil, nil
	}

	if mcpResp.Error != nil {
		return nil, mcpResp.Error
	}

	return mcpResp, nil
}

// decodeMCPResponseBody decodes a Streamable HTTP response body, which may
// be a plain JSON-RPC message or an SSE stream carrying one.
func decodeMCPResponseBody(resp *http.Response, wantID int, onRequest func(mcpServerMessage)) (*MCPResponse, error) {
	mediaType := resp.Header.Get("Content-Type")
	if mt, _, err := mime.ParseMediaType(mediaType); err == nil {
		mediaType = mt
	}

	if mediaType == "text/event-stream" {
		return decodeMCPResponseSSE(resp.Body, wantID, onRequest)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}

	var mcpResp MCPResponse
	if err := json.Unmarshal(body, &mcpResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &mcpResp, nil
}

// decodeMCPResponseSSE scans an SSE stream for the JSON-RPC response that
// answers request wantID. Server-initiated notifications and unrelated
// messages on the stream are skipped.
func decodeMCPResponseSSE(r io.Reader, wantID int, onRequest func(mcpServerMessage)) (*MCPResponse, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	var data strings.Builder
	flush := func() (*MCPResponse, bool) {
		if data.Len() == 0 {
			return nil, false
		}
		payload := data.String()
		data.Reset()

		var msg mcpServerMessage
		if json.Unmarshal([]byte(payload), &msg) == nil && (msg.isRequest() || msg.isNotification()) {
			if onRequest != nil {
				onRequest(msg)
			}
			return nil, false
		}

		var mcpResp MCPResponse
		if err := json.Unmarshal([]byte(payload), &mcpResp); err != nil {
			return nil, false
		}
		// A response carries result or error; match the request ID when set.
		if mcpResp.Result == nil && mcpResp.Error == nil {
			return nil, false
		}
		if mcpResp.ID != wantID {
			return nil, false
		}
		return &mcpResp, true
	}

	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			// Event boundary.
			if resp, ok := flush(); ok {
				return resp, nil
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		default:
			// Ignore other SSE fields (event:, id:, retry:, comments).
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("failed to read SSE response: %w", err)
	}
	// Flush a trailing event without a final blank line.
	if resp, ok := flush(); ok {
		return resp, nil
	}

	return nil, fmt.Errorf("SSE stream ended without a response for request %d", wantID)
}

func (c *HTTPMCPClient) initialize(ctx context.Context) error {
	req := MCPRequest{
		Jsonrpc: "2.0",
		ID:      c.getNextID(),
		Method:  "initialize",
		Params: map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    mcpClientCapabilities(),
			"clientInfo": map[string]string{
				"name":    "at-mcp-client",
				"version": "1.0.0",
			},
		},
	}

	resp, err := c.sendRequest(ctx, req)
	if err != nil {
		// A server that speaks only the 2026-07-28 revision rejects
		// initialize; it is reached through server/discover instead.
		if shouldTryModern(err) {
			c.sessionID = ""
			c.modern = true
			c.protocolVersion = MCPModernProtocolVersion
			if result, ok := discoverModern(ctx, c.sendModern); ok {
				c.applyInit(result)
				slog.Info("MCP connected (stateless)", "server_name", c.serverName, "server_version", c.serverVersion, "protocol_version", c.protocolVersion)
				return nil
			}
			c.modern, c.protocolVersion = false, ""
		}
		return fmt.Errorf("initialization failed: %w", err)
	}
	if resp == nil {
		return fmt.Errorf("initialization failed: empty response")
	}

	// Parse initialization response
	var initResult mcpInitResult
	if err := json.Unmarshal(resp.Result, &initResult); err != nil {
		return fmt.Errorf("failed to parse init response: %w", err)
	}

	// Remember the negotiated protocol version; it is echoed on every
	// subsequent request via the MCP-Protocol-Version header.
	c.applyInit(initResult)

	slog.Info("MCP initialized", "server_name", initResult.ServerInfo.Name, "server_version", initResult.ServerInfo.Version, "protocol_version", c.protocolVersion)

	// Send initialized notification
	notifReq := MCPRequest{
		Jsonrpc: "2.0",
		Method:  "notifications/initialized",
	}
	_, _ = c.sendRequest(ctx, notifReq)

	return nil
}

func (c *HTTPMCPClient) applyInit(r mcpInitResult) {
	if r.ProtocolVersion != "" {
		c.protocolVersion = r.ProtocolVersion
	}
	c.serverName = r.ServerInfo.Name
	c.serverVersion = r.ServerInfo.Version
	c.instructions = r.Instructions
	c.capabilities = r.capabilities()
}

// sendModern sends one modern request: params already carry _meta, and
// the standard headers (Mcp-Method, Mcp-Name, Mcp-Param-*) mirror the body.
func (c *HTTPMCPClient) sendModern(ctx context.Context, method string, params any) (json.RawMessage, error) {
	headers := map[string]string{"MCP-Protocol-Version": MCPModernProtocolVersion, "Mcp-Method": method}
	if m, ok := params.(map[string]any); ok {
		switch method {
		case "tools/call", "prompts/get":
			if name, _ := m["name"].(string); name != "" {
				headers["Mcp-Name"] = mcpHeaderValue(name)
			}
		case "resources/read":
			if uri, _ := m["uri"].(string); uri != "" {
				headers["Mcp-Name"] = mcpHeaderValue(uri)
			}
		}
		if method == "tools/call" {
			name, _ := m["name"].(string)
			args, _ := m["arguments"].(map[string]any)
			c.headerMu.Lock()
			params := c.toolHeaders[name]
			c.headerMu.Unlock()
			for _, p := range params {
				if v, ok := MCPHeaderParamValue(args, p.Path); ok {
					headers["Mcp-Param-"+p.Name] = mcpHeaderValue(v)
				}
			}
		}
	}
	resp, err := c.sendRequestHeaders(ctx, MCPRequest{Jsonrpc: "2.0", ID: c.getNextID(), Method: method, Params: params}, headers)
	if err != nil {
		var httpErr *MCPHTTPError
		// Modern servers put JSON-RPC errors in 4xx bodies.
		if errors.As(err, &httpErr) {
			var body MCPResponse
			if json.Unmarshal([]byte(httpErr.Body), &body) == nil && body.Error != nil {
				return nil, body.Error
			}
		}
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("%s returned no response", method)
	}
	return resp.Result, nil
}

// rpc sends one request in whichever era the server speaks.
func (c *HTTPMCPClient) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.modern {
		return callModern(ctx, c.serverName, method, params, c.sendModern)
	}
	resp, err := c.sendRequest(ctx, MCPRequest{Jsonrpc: "2.0", ID: c.getNextID(), Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("%s returned no response", method)
	}
	return resp.Result, nil
}

func (c *HTTPMCPClient) ListTools(ctx context.Context) ([]Tool, error) {
	raw, err := c.rpc(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}

	var result ListToolsResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("failed to parse tools: %w", err)
	}
	if c.modern {
		result.Tools = c.recordToolHeaders(result.Tools)
	}
	return result.Tools, nil
}

// recordToolHeaders keeps the x-mcp-header annotations of each tool for
// tools/call, and drops tools whose annotations are invalid (the spec
// requires excluding them rather than failing the listing).
func (c *HTTPMCPClient) recordToolHeaders(tools []Tool) []Tool {
	out := tools[:0]
	headers := map[string][]mcpHeaderParam{}
	for _, tool := range tools {
		params, err := MCPToolHeaderParams(tool.InputSchema)
		if err != nil {
			slog.Warn("mcp: tool rejected for an invalid x-mcp-header", "server", c.serverName, "tool", tool.Name, "error", err)
			continue
		}
		if len(params) > 0 {
			headers[tool.Name] = params
		}
		out = append(out, tool)
	}
	c.headerMu.Lock()
	c.toolHeaders = headers
	c.headerMu.Unlock()
	return out
}

func (c *HTTPMCPClient) CallTool(ctx context.Context, name string, arguments map[string]any) (string, error) {
	return callToolWithURLElicitation(ctx, c.serverName, func() (string, error) { return c.callTool(ctx, name, arguments) })
}

func (c *HTTPMCPClient) callTool(ctx context.Context, name string, arguments map[string]any) (string, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	raw, err := c.rpc(ctx, "tools/call", CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return "", err
	}

	var result CallToolResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("failed to parse tool result: %w", err)
	}

	return toolCallResult(ctx, result)
}

// postServerResponse sends the answer to a server-initiated request. Per
// Streamable HTTP it is a POST carrying only the response, answered 202.
func (c *HTTPMCPClient) postServerResponse(ctx context.Context, body []byte) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpointURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	if c.protocolVersion != "" {
		req.Header.Set("MCP-Protocol-Version", c.protocolVersion)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		slog.Warn("mcp: answering server request failed", "error", err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}

const httpMCPClientCloseTimeout = time.Second

func (c *HTTPMCPClient) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), httpMCPClientCloseTimeout)
	defer cancel()
	return c.CloseContext(ctx)
}

func (c *HTTPMCPClient) CloseContext(ctx context.Context) error {
	if c.closeIdleConnections != nil {
		defer c.closeIdleConnections()
	}
	if c.modern {
		// No sessions and no client notifications over modern HTTP.
		return nil
	}
	// Optional: send shutdown notification
	req := MCPRequest{
		Jsonrpc: "2.0",
		Method:  "notifications/cancelled",
	}
	_, err := c.sendRequest(ctx, req)
	return err
}
