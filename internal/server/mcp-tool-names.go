package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// Server-side labels for the shared tool naming (service.PlanMCPToolNames).
type mcpNameGroup = service.MCPNameGroup

var (
	mcpToolPrefix        = service.MCPToolPrefix
	mcpQualifiedToolName = service.MCPQualifiedToolName
	planMCPToolNames     = service.PlanMCPToolNames
)

// mcpUpstreamLabel names an upstream for its tool prefix: the marketplace
// server name, else the URL host, else the package or script a command runs.
func mcpUpstreamLabel(upstream service.MCPUpstream) string {
	if upstream.Origin != nil && strings.TrimSpace(upstream.Origin.Server) != "" {
		return upstream.Origin.Server
	}
	if upstream.URL != "" {
		return mcpServerLabel(upstream.URL)
	}
	for i := len(upstream.Args) - 1; i >= 0; i-- {
		if arg := strings.TrimSpace(upstream.Args[i]); arg != "" && !strings.HasPrefix(arg, "-") {
			return path.Base(strings.TrimSuffix(arg, "/"))
		}
	}
	return mcpServerLabel(upstream.Command)
}

// mcpSourceLabel is the fallback label of a runtime source registered
// without one: the quoted name in `MCP upstream "…"`, a URL's host.
func mcpSourceLabel(source string) string {
	if i := strings.IndexByte(source, '"'); i >= 0 {
		source = strings.Trim(source[i:], `"`)
	}
	if strings.Contains(source, "://") {
		return mcpServerLabel(source)
	}
	return source
}

// mcpUpstreamIdentity tells upstreams apart: the same configuration is one
// server (its routes fail over to each other), anything else — another URL,
// other args or env for the same command — is a distinct server.
func mcpUpstreamIdentity(upstream service.MCPUpstream) string {
	data, _ := json.Marshal(upstream)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}
