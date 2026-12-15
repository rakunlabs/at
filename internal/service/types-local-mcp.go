package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// A local MCP server is one running on the account holder's own computer,
// dialled by their browser rather than by AT. Every other MCP path in the
// product dials from the server process, so "localhost" there means the
// server's loopback; here it means the user's.
//
// The server stores these records and never opens a connection to one: a
// server-side dial to an address any account chose would be a request from AT
// into AT's own network.

// LocalMCPServer is one personal endpoint. It is deliberately not convertible
// into an MCPUpstream — an upstream is something the server dials.
type LocalMCPServer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
	// Headers are secret. They are stored encrypted, redacted on ordinary
	// reads and returned in full only through an explicit per-record reveal.
	Headers map[string]string `json:"headers,omitempty"`
	// Auth, when set, signs in with OAuth (the MCP authorization spec) in the
	// browser instead of a static Authorization header. It holds no secret:
	// tokens are per account (LocalMCPOAuthCredential), even for a shared server.
	Auth *LocalMCPAuth `json:"auth,omitempty"`

	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// LocalMCPAuth configures OAuth sign-in for a local MCP server. Every step
// (discovery, registration, authorization, token exchange and refresh) runs
// in the browser, like every other request to a local MCP server.
type LocalMCPAuth struct {
	// Type is "oauth2".
	Type string `json:"type"`
	// Scopes to request; empty uses what the server advertises.
	Scopes []string `json:"scopes,omitempty"`
	// ClientID of a pre-registered public client; empty registers one
	// dynamically. Confidential clients are not supported: the browser
	// cannot keep a client secret.
	ClientID string `json:"client_id,omitempty"`
	// AuthorizationServer overrides discovery with an explicit issuer.
	AuthorizationServer string `json:"authorization_server,omitempty"`
}

const LocalMCPAuthOAuth2 = "oauth2"

// LocalMCPOAuthCredential is one account's sign-in to one local MCP server.
// The browser obtains and refreshes it; the server only stores it encrypted
// in the account's preferences and never sends a request with it.
type LocalMCPOAuthCredential struct {
	AccessToken   string   `json:"access_token,omitempty"`
	RefreshToken  string   `json:"refresh_token,omitempty"`
	ExpiresAt     string   `json:"expires_at,omitempty"`
	ClientID      string   `json:"client_id"`
	Issuer        string   `json:"issuer"`
	TokenEndpoint string   `json:"token_endpoint"`
	RedirectURI   string   `json:"redirect_uri,omitempty"`
	Resource      string   `json:"resource,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	// MCPURL is the server URL the token was issued for. A server whose URL
	// changed afterwards must sign in again: tokens are audience-bound.
	MCPURL      string `json:"mcp_url"`
	NeedsReauth bool   `json:"needs_reauth,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// Bounds for a stored credential.
const (
	LocalMCPOAuthMaxToken  = 16 << 10
	LocalMCPOAuthMaxField  = 2048
	LocalMCPOAuthMaxScopes = 32
)

// ValidateLocalMCPOAuthCredential checks the shape of a credential the
// browser submits after signing in or refreshing.
func ValidateLocalMCPOAuthCredential(c *LocalMCPOAuthCredential) error {
	if c == nil {
		return fmt.Errorf("credential is required")
	}
	if !c.NeedsReauth && strings.TrimSpace(c.AccessToken) == "" {
		return fmt.Errorf("access_token is required")
	}
	if len(c.AccessToken) > LocalMCPOAuthMaxToken || len(c.RefreshToken) > LocalMCPOAuthMaxToken {
		return fmt.Errorf("token is too long")
	}
	for name, v := range map[string]string{"client_id": c.ClientID, "issuer": c.Issuer, "token_endpoint": c.TokenEndpoint, "redirect_uri": c.RedirectURI, "resource": c.Resource, "mcp_url": c.MCPURL, "expires_at": c.ExpiresAt} {
		if len(v) > LocalMCPOAuthMaxField {
			return fmt.Errorf("%s is too long", name)
		}
	}
	if strings.TrimSpace(c.ClientID) == "" {
		return fmt.Errorf("client_id is required")
	}
	if err := validateLocalMCPEndpoint(c.TokenEndpoint, "token_endpoint"); err != nil {
		return err
	}
	if c.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, c.ExpiresAt); err != nil {
			return fmt.Errorf("expires_at must be RFC 3339")
		}
	}
	if len(c.Scopes) > LocalMCPOAuthMaxScopes {
		return fmt.Errorf("at most %d scopes are supported", LocalMCPOAuthMaxScopes)
	}
	return nil
}

func validateLocalMCPEndpoint(raw, name string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s must be an http(s) URL without credentials", name)
	}
	// Tokens travel to these endpoints: plain http only on the user's own
	// machine or network, where a local authorization server may run.
	if u.Scheme == "http" && !LocalMCPHostAllowed(u.Hostname()) {
		return fmt.Errorf("%s must use https unless it is on this machine or network", name)
	}
	return nil
}

// normalizeLocalMCPAuth validates an auth block. Static Authorization
// headers are refused beside it: two credentials would race at the server.
func normalizeLocalMCPAuth(name string, auth *LocalMCPAuth, headers map[string]string) (*LocalMCPAuth, error) {
	if auth == nil {
		return nil, nil
	}
	out := *auth
	out.Type = strings.ToLower(strings.TrimSpace(out.Type))
	if out.Type == "" {
		out.Type = LocalMCPAuthOAuth2
	}
	if out.Type != LocalMCPAuthOAuth2 {
		return nil, fmt.Errorf("server %q: auth type must be oauth2", name)
	}
	for key := range headers {
		if strings.EqualFold(strings.TrimSpace(key), "Authorization") {
			return nil, fmt.Errorf("server %q: remove the Authorization header to sign in with OAuth", name)
		}
	}
	out.ClientID = strings.TrimSpace(out.ClientID)
	if len(out.ClientID) > 256 {
		return nil, fmt.Errorf("server %q: client_id is too long", name)
	}
	out.AuthorizationServer = strings.TrimSpace(out.AuthorizationServer)
	if out.AuthorizationServer != "" {
		if len(out.AuthorizationServer) > LocalMCPMaxURLBytes {
			return nil, fmt.Errorf("server %q: authorization server URL is too long", name)
		}
		if err := validateLocalMCPEndpoint(out.AuthorizationServer, "authorization server"); err != nil {
			return nil, fmt.Errorf("server %q: %w", name, err)
		}
	}
	scopes := make([]string, 0, len(out.Scopes))
	seen := map[string]bool{}
	for _, s := range out.Scopes {
		for _, f := range strings.Fields(s) {
			if len(f) > 256 {
				return nil, fmt.Errorf("server %q: scope is too long", name)
			}
			if !seen[f] {
				seen[f] = true
				scopes = append(scopes, f)
			}
		}
	}
	if len(scopes) > LocalMCPOAuthMaxScopes {
		return nil, fmt.Errorf("server %q: at most %d scopes are supported", name, LocalMCPOAuthMaxScopes)
	}
	out.Scopes = nil
	if len(scopes) > 0 {
		out.Scopes = scopes
	}
	return &out, nil
}

// WorkspaceLocalMCPServer is a local MCP server shared with a workspace. Every
// Chats member sees it and enables it per device; only the creator edits it.
type WorkspaceLocalMCPServer struct {
	LocalMCPServer

	WorkspaceID string `json:"workspace_id"`
	OwnerUserID string `json:"owner_user_id"`
	CanEdit     bool   `json:"can_edit"`
}

// WorkspaceLocalMCPServerStorer persists workspace-shared local MCP servers.
// The actor and workspace come from the access principal on ctx. Get returns
// the record with header values; callers redact before ordinary responses.
type WorkspaceLocalMCPServerStorer interface {
	ListWorkspaceLocalMCPServers(ctx context.Context, workspaceID string) ([]WorkspaceLocalMCPServer, error)
	GetWorkspaceLocalMCPServer(ctx context.Context, id string) (*WorkspaceLocalMCPServer, error)
	CreateWorkspaceLocalMCPServer(ctx context.Context, server WorkspaceLocalMCPServer) (*WorkspaceLocalMCPServer, error)
	UpdateWorkspaceLocalMCPServer(ctx context.Context, id string, server WorkspaceLocalMCPServer) (*WorkspaceLocalMCPServer, error)
	DeleteWorkspaceLocalMCPServer(ctx context.Context, id string) error
}

var ErrLocalMCPNameConflict = errors.New("a workspace local MCP server already uses that name")

// Bounds. A personal registry is a handful of entries; these exist so a
// client cannot store an unbounded blob in a preference row.
const (
	LocalMCPMaxServers     = 20
	LocalMCPMaxNameRunes   = 64
	LocalMCPMaxURLBytes    = 2048
	LocalMCPMaxHeaders     = 16
	LocalMCPMaxHeaderKey   = 128
	LocalMCPMaxHeaderValue = 4096
)

// ValidateLocalMCPURL checks the shape of an endpoint the browser will dial.
//
// Any http(s) host is accepted: the browser makes the request, so the address
// is the user's choice, and the chat_local_mcp feature switch is the control
// for whether the surface exists at all. The URL is dialled verbatim.
func ValidateLocalMCPURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("URL is required")
	}
	if len(trimmed) > LocalMCPMaxURLBytes {
		return fmt.Errorf("URL is too long")
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("URL must use http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("URL must include a host")
	}
	// Credentials in the URL would be stored in a field that is shown in
	// clear; headers are the encrypted place for them.
	if u.User != nil {
		return fmt.Errorf("put credentials in a header, not in the URL")
	}

	return nil
}

// LocalMCPHostAllowed reports whether a host names the user's own machine or
// local network (local providers accept plain http only for such hosts).
func LocalMCPHostAllowed(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.Trim(h, "[]")
	if h == "" {
		return false
	}
	// RFC 6761 reserves localhost (and anything under it) for the loopback.
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	// mDNS names on the local link.
	if strings.HasSuffix(h, ".local") {
		return true
	}

	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		// Carrier-grade NAT, which net.IP.IsPrivate does not cover and which
		// Tailscale and similar overlays hand out.
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return true
		}
	}

	return ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}

// NormalizeLocalMCPServers validates and canonicalizes a submitted registry.
// Returns the first problem found, naming the offending entry, because the
// caller is a person editing a form.
func NormalizeLocalMCPServers(servers []LocalMCPServer) ([]LocalMCPServer, error) {
	if len(servers) > LocalMCPMaxServers {
		return nil, fmt.Errorf("at most %d local MCP servers are supported", LocalMCPMaxServers)
	}

	out := make([]LocalMCPServer, 0, len(servers))
	seenID := make(map[string]bool, len(servers))
	seenName := make(map[string]bool, len(servers))

	for i := range servers {
		s := servers[i]
		s.Name = strings.TrimSpace(s.Name)
		s.URL = strings.TrimSpace(s.URL)

		if s.Name == "" {
			return nil, fmt.Errorf("server %d: name is required", i+1)
		}
		if len([]rune(s.Name)) > LocalMCPMaxNameRunes {
			return nil, fmt.Errorf("server %q: name is too long", s.Name)
		}
		// The name qualifies tool names on collision, so it has to be
		// unambiguous and usable inside an identifier.
		lower := strings.ToLower(s.Name)
		if seenName[lower] {
			return nil, fmt.Errorf("server %q: name is already used", s.Name)
		}
		seenName[lower] = true

		if err := ValidateLocalMCPURL(s.URL); err != nil {
			return nil, fmt.Errorf("server %q: %w", s.Name, err)
		}
		if s.ID != "" {
			if seenID[s.ID] {
				return nil, fmt.Errorf("server %q: duplicate id", s.Name)
			}
			seenID[s.ID] = true
		}

		if len(s.Headers) > LocalMCPMaxHeaders {
			return nil, fmt.Errorf("server %q: at most %d headers are supported", s.Name, LocalMCPMaxHeaders)
		}
		if len(s.Headers) > 0 {
			headers := make(map[string]string, len(s.Headers))
			for k, v := range s.Headers {
				key := strings.TrimSpace(k)
				if key == "" {
					return nil, fmt.Errorf("server %q: header name is required", s.Name)
				}
				if len(key) > LocalMCPMaxHeaderKey {
					return nil, fmt.Errorf("server %q: header name is too long", s.Name)
				}
				if len(v) > LocalMCPMaxHeaderValue {
					return nil, fmt.Errorf("server %q: header %q value is too long", s.Name, key)
				}
				headers[key] = v
			}
			s.Headers = headers
		} else {
			s.Headers = nil
		}
		auth, err := normalizeLocalMCPAuth(s.Name, s.Auth, s.Headers)
		if err != nil {
			return nil, err
		}
		s.Auth = auth

		out = append(out, s)
	}

	return out, nil
}
