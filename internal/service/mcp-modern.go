package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
)

// MCP protocol revision 2026-07-28 ("modern"): there is no initialize
// handshake and no session. Every request carries its protocol version,
// client identity and client capabilities in params._meta; servers
// describe themselves through server/discover; server-to-client questions
// (elicitation) come back as an InputRequiredResult that the client answers
// by retrying the request with inputResponses (Multi Round-Trip Requests).
//
// AT's clients are dual-era. They open with the legacy initialize, which
// every server that predates this revision (nearly all of them) answers
// with no extra round trip, and move to the modern protocol only when the
// server refuses initialize and answers server/discover with a modern
// version.
const (
	MCPModernProtocolVersion = "2026-07-28"

	MCPMetaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	MCPMetaClientInfo         = "io.modelcontextprotocol/clientInfo"
	MCPMetaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	MCPMetaServerInfo         = "io.modelcontextprotocol/serverInfo"
	MCPMetaSubscriptionID     = "io.modelcontextprotocol/subscriptionId"
	MCPMetaLogLevel           = "io.modelcontextprotocol/logLevel"

	// Error codes reserved by the 2026-07-28 specification.
	MCPErrHeaderMismatch                  = -32020
	MCPErrMissingRequiredClientCapability = -32021
	MCPErrUnsupportedProtocolVersion      = -32022

	mcpMaxInputRounds = 8
)

// IsModernMCPVersion reports whether v is a per-request-metadata revision.
func IsModernMCPVersion(v string) bool {
	return v >= MCPModernProtocolVersion
}

func mcpClientInfo() map[string]string {
	return map[string]string{"name": "at-mcp-client", "version": "1.0.0"}
}

// withModernMeta returns params as an object with the request metadata a
// modern server requires added to its _meta (existing _meta keys kept).
func withModernMeta(params any) (map[string]any, error) {
	out := map[string]any{}
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		if s := strings.TrimSpace(string(raw)); s != "null" {
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, fmt.Errorf("modern MCP params must be an object: %w", err)
			}
		}
	}
	meta, _ := out["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta[MCPMetaProtocolVersion] = MCPModernProtocolVersion
	meta[MCPMetaClientInfo] = mcpClientInfo()
	meta[MCPMetaClientCapabilities] = mcpClientCapabilities()
	out["_meta"] = meta
	return out, nil
}

// mcpDiscoverResult is the part of a server/discover result AT acts on.
type mcpDiscoverResult struct {
	SupportedVersions []string `json:"supportedVersions"`
	Instructions      string   `json:"instructions"`
	Capabilities      struct {
		Resources  json.RawMessage            `json:"resources"`
		Prompts    json.RawMessage            `json:"prompts"`
		Extensions map[string]json.RawMessage `json:"extensions"`
	} `json:"capabilities"`
	Meta map[string]json.RawMessage `json:"_meta"`
}

// asInit maps a discover result onto the initialize result the clients
// already understand.
func (d mcpDiscoverResult) asInit() mcpInitResult {
	var r mcpInitResult
	r.ProtocolVersion = MCPModernProtocolVersion
	r.Instructions = d.Instructions
	r.Capabilities.Resources = d.Capabilities.Resources
	r.Capabilities.Prompts = d.Capabilities.Prompts
	r.Capabilities.Extensions = d.Capabilities.Extensions
	if raw, ok := d.Meta[MCPMetaServerInfo]; ok {
		_ = json.Unmarshal(raw, &r.ServerInfo)
	}
	return r
}

// discoverModern asks server/discover in the modern shape. ok is false when
// the server is not modern (or does not speak a modern version AT does), in
// which case the caller keeps the legacy error it already had.
func discoverModern(ctx context.Context, send func(ctx context.Context, method string, params any) (json.RawMessage, error)) (mcpInitResult, bool) {
	params, _ := withModernMeta(nil)
	raw, err := send(ctx, "server/discover", params)
	if err != nil {
		// Includes -32022: a modern server that does not speak the one
		// modern revision AT implements.
		return mcpInitResult{}, false
	}
	var result mcpDiscoverResult
	if json.Unmarshal(raw, &result) != nil || !slices.Contains(result.SupportedVersions, MCPModernProtocolVersion) {
		return mcpInitResult{}, false
	}
	return result.asInit(), true
}

// shouldTryModern reports whether a failed initialize could mean a
// modern-only server: a JSON-RPC error, or an HTTP 400/404/405. Auth
// failures and transport errors are returned as they are.
func shouldTryModern(err error) bool {
	var mcpErr *MCPError
	if errors.As(err, &mcpErr) {
		return true
	}
	var httpErr *MCPHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case 400, 404, 405:
			return true
		}
	}
	return false
}

// mcpInputRequired is an InputRequiredResult.
type mcpInputRequired struct {
	ResultType    string                     `json:"resultType"`
	InputRequests map[string]json.RawMessage `json:"inputRequests"`
	RequestState  *string                    `json:"requestState"`
}

func parseInputRequired(raw json.RawMessage) (*mcpInputRequired, bool) {
	var probe struct {
		ResultType string `json:"resultType"`
	}
	if json.Unmarshal(raw, &probe) != nil || probe.ResultType != "input_required" {
		return nil, false
	}
	var out mcpInputRequired
	if json.Unmarshal(raw, &out) != nil {
		return nil, false
	}
	return &out, true
}

// answerInputRequests fulfils the inputRequests of an InputRequiredResult.
// AT declares only elicitation, so a sampling or roots request (which a
// server must not send) is answered with nothing; an elicitation goes to
// the person through the installed elicitor (cancel when there is none).
func answerInputRequests(ctx context.Context, server string, requests map[string]json.RawMessage) map[string]any {
	out := make(map[string]any, len(requests))
	for key, raw := range requests {
		var req struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(raw, &req) != nil || req.Method != "elicitation/create" {
			slog.Warn("mcp: server asked for input AT does not provide", "server", server, "method", req.Method)
			continue
		}
		result, err := elicitModern(ctx, server, req.Params)
		if err != nil {
			result = ElicitResult{Action: ElicitCancel}
		}
		out[key] = result
	}
	return out
}

// elicitModern is elicit for the 2026-07-28 shape, where URL mode carries
// no elicitationId (the server correlates through requestState).
func elicitModern(ctx context.Context, server string, raw json.RawMessage) (ElicitResult, error) {
	var params map[string]any
	if err := json.Unmarshal(raw, &params); err != nil {
		return ElicitResult{}, err
	}
	if mode, _ := params["mode"].(string); mode == ElicitModeURL {
		if _, ok := params["elicitationId"]; !ok {
			params["elicitationId"] = "mrtr"
		}
		raw, _ = json.Marshal(params)
	}
	return elicit(ctx, server, raw)
}

// callModern sends one modern request and runs the MRTR loop: each
// input_required result is answered and the request retried with a new
// id, inputResponses and the echoed requestState.
func callModern(ctx context.Context, server, method string, params any, send func(ctx context.Context, method string, params any) (json.RawMessage, error)) (json.RawMessage, error) {
	base, err := withModernMeta(params)
	if err != nil {
		return nil, err
	}
	current := base
	for round := 0; ; round++ {
		raw, err := send(ctx, method, current)
		if err != nil {
			return nil, err
		}
		input, ok := parseInputRequired(raw)
		if !ok {
			return raw, nil
		}
		if round >= mcpMaxInputRounds {
			return nil, fmt.Errorf("%s: server asked for input more than %d times", method, mcpMaxInputRounds)
		}
		retry := make(map[string]any, len(base)+2)
		for k, v := range base {
			retry[k] = v
		}
		if len(input.InputRequests) > 0 {
			retry["inputResponses"] = answerInputRequests(ctx, server, input.InputRequests)
		}
		if input.RequestState != nil {
			retry["requestState"] = *input.RequestState
		}
		current = retry
	}
}

// mcpHeaderValue encodes a value for Mcp-Name / Mcp-Param-* headers: plain
// visible ASCII as is, anything else (or the sentinel pattern) as
// =?base64?…?=.
func mcpHeaderValue(v string) string {
	safe := v != "" && strings.TrimSpace(v) == v && (!strings.HasPrefix(v, "=?base64?") || !strings.HasSuffix(v, "?="))
	for i := 0; safe && i < len(v); i++ {
		if c := v[i]; c < 0x20 || c > 0x7e {
			safe = false
		}
	}
	if safe {
		return v
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

// DecodeMCPHeaderValue reverses mcpHeaderValue.
func DecodeMCPHeaderValue(v string) (string, error) {
	inner, ok := strings.CutPrefix(v, "=?base64?")
	if !ok {
		return v, nil
	}
	inner, ok = strings.CutSuffix(inner, "?=")
	if !ok {
		return v, nil
	}
	data, err := base64.StdEncoding.DecodeString(inner)
	if err != nil {
		return "", fmt.Errorf("invalid base64 header value")
	}
	return string(data), nil
}

// mcpHeaderParam is one x-mcp-header annotation: the header name part and
// the property path to read the value from.
type mcpHeaderParam struct {
	Name string
	Path []string
}

func isHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// MCPToolHeaderParams collects the x-mcp-header annotations of a tool's
// inputSchema. Annotations are valid only on primitive (string, integer,
// boolean) properties reachable through properties keys alone, with
// token-syntax names that are unique case-insensitively; anything else
// makes the tool invalid.
func MCPToolHeaderParams(schema map[string]any) ([]mcpHeaderParam, error) {
	var out []mcpHeaderParam
	seen := map[string]bool{}
	var walk func(node map[string]any, path []string) error
	walk = func(node map[string]any, path []string) error {
		if name, ok := node["x-mcp-header"]; ok {
			s, _ := name.(string)
			if !isHTTPToken(s) {
				return fmt.Errorf("x-mcp-header %v is not a valid header name", name)
			}
			if len(path) == 0 {
				return fmt.Errorf("x-mcp-header on the schema root")
			}
			switch t, _ := node["type"].(string); t {
			case "string", "integer", "boolean":
			default:
				return fmt.Errorf("x-mcp-header %q is on a %q property", s, t)
			}
			key := strings.ToLower(s)
			if seen[key] {
				return fmt.Errorf("x-mcp-header %q is used twice", s)
			}
			seen[key] = true
			out = append(out, mcpHeaderParam{Name: s, Path: append([]string(nil), path...)})
		}
		props, _ := node["properties"].(map[string]any)
		for key, child := range props {
			if m, ok := child.(map[string]any); ok {
				if err := walk(m, append(path, key)); err != nil {
					return err
				}
			}
		}
		// Annotations anywhere else (items, composition, $ref) are invalid.
		for _, kw := range []string{"items", "prefixItems", "additionalProperties", "oneOf", "anyOf", "allOf", "not", "if", "then", "else", "$defs", "definitions"} {
			if v, ok := node[kw]; ok && containsHeaderAnnotation(v) {
				return fmt.Errorf("x-mcp-header under %q is not statically reachable", kw)
			}
		}
		return nil
	}
	if schema == nil {
		return nil, nil
	}
	if err := walk(schema, nil); err != nil {
		return nil, err
	}
	return out, nil
}

// ContainsMCPHeaderAnnotation reports whether a schema has any
// x-mcp-header annotation.
func ContainsMCPHeaderAnnotation(schema map[string]any) bool {
	return schema != nil && containsHeaderAnnotation(schema)
}

func containsHeaderAnnotation(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		if _, ok := t["x-mcp-header"]; ok {
			return true
		}
		for _, child := range t {
			if containsHeaderAnnotation(child) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if containsHeaderAnnotation(child) {
				return true
			}
		}
	}
	return false
}

// MCPHeaderParamValue reads an annotated value from call arguments; ok is
// false when it is absent or null.
func MCPHeaderParamValue(args map[string]any, path []string) (string, bool) {
	var cur any = args
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		cur, ok = m[key]
		if !ok {
			return "", false
		}
	}
	switch v := cur.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case json.Number:
		return v.String(), true
	}
	return "", false
}
