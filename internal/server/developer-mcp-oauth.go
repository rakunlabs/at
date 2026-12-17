package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/mcpauth"
)

// OAuth sign-in for remote MCP servers of a Developer Space.
//
// It is the MCP authorization flow AT already runs for MCP set upstreams
// (mcp-oauth-flow.go), with one difference: every request AT makes —
// discovery, dynamic registration, the code exchange and each refresh —
// travels through the space (devfs "http-url"), exactly like the MCP
// requests. A server only reachable on a computer's LAN or VPN can
// therefore be signed in to, and the AT host never contacts it. Only the
// person's browser talks to the authorization server's sign-in page.
//
// The tokens are a personal connection of the space's owner (encrypted,
// row-locked refresh, Connections lists it). Its provider key names the
// space and server (developerMCPProvider), so each space keeps its own
// account even when two computers reach different servers at one URL.

// developerMCPProviderPrefix marks connections that belong to a space's MCP
// server. They are renewed from the space, never from the AT host.
const developerMCPProviderPrefix = service.DeveloperMCPProviderPrefix

func developerMCPProvider(spaceID, server string) string {
	return developerMCPProviderPrefix + developerSpaceTag(spaceID) + "-" + server
}

func isDeveloperMCPProvider(provider string) bool {
	return strings.HasPrefix(provider, developerMCPProviderPrefix)
}

// developerRelayClient is an http.Client whose requests leave from inside
// the space. Authorization endpoints are fetched there, so they are reached
// with the space's network and the AT host's network is never exposed.
func (s *Server) developerRelayClient(h *developerRuntimeHandle) *http.Client {
	return &http.Client{
		Transport: &developerHTTPRelay{server: s, handle: h, remote: true},
		Timeout:   2 * time.Minute,
		// The relay already follows redirects inside the space.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// developerMCPAccount returns the owner's connection for a server, or nil.
func (s *Server) developerMCPAccount(ctx context.Context, space *service.DeveloperSpace, m service.DeveloperMCPServer) (*service.Connection, error) {
	if s.connectionStore == nil {
		return nil, errors.New("connections are not available")
	}
	principal, _ := service.AccessPrincipalFromContext(ctx)
	if principal.UserID == "" {
		return nil, service.ErrAccessDenied
	}
	list, err := s.connectionStore.ListConnectionsByProvider(ctx, developerMCPProvider(space.ID, m.Name))
	if err != nil {
		return nil, err
	}
	var found *service.Connection
	for i := range list {
		c := &list[i]
		if c.OwnerUserID != principal.UserID || c.Credentials.MCPOAuth == nil || !service.SameMCPResource(c.Credentials.MCPOAuth.MCPURL, m.URL) {
			continue
		}
		if found == nil || c.UpdatedAt > found.UpdatedAt {
			found = c
		}
	}
	return found, nil
}

// developerMCPAuthStatus is what the page shows for a server with OAuth.
type developerMCPAuthStatus struct {
	State        string `json:"state"` // signed_in | sign_in_required | reauth_required
	Account      string `json:"account,omitempty"`
	ConnectionID string `json:"connection_id,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
}

func (s *Server) developerMCPAuthState(ctx context.Context, space *service.DeveloperSpace, m service.DeveloperMCPServer) *developerMCPAuthStatus {
	if m.Auth == nil {
		return nil
	}
	conn, err := s.developerMCPAccount(ctx, space, m)
	if err != nil || conn == nil {
		return &developerMCPAuthStatus{State: "sign_in_required"}
	}
	out := &developerMCPAuthStatus{State: "signed_in", Account: conn.AccountLabel, ConnectionID: conn.ID}
	if conn.Credentials.MCPOAuth.NeedsReauth {
		out.State = "reauth_required"
	}
	if !conn.Credentials.MCPOAuth.ExpiresAt.IsZero() {
		out.ExpiresAt = conn.Credentials.MCPOAuth.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return out
}

// developerMCPTokenSource authenticates a remote server's requests with the
// owner's connection. Each request re-reads the credential under its row
// lock; an expired token is refreshed through the space.
func (s *Server) developerMCPTokenSource(base context.Context, h *developerRuntimeHandle, m service.DeveloperMCPServer) (service.MCPAccessTokenSource, error) {
	runtime, ok := s.store.(service.MCPOAuthConnectionStorer)
	if !ok {
		return nil, errors.New("MCP OAuth requires the connection store")
	}
	conn, err := s.developerMCPAccount(base, h.space, m)
	if err != nil {
		return nil, err
	}
	if conn == nil {
		return nil, fmt.Errorf("%w: sign in to %q from the MCP servers of the Developer Space %q", service.ErrMCPAccountMissing, m.Name, h.space.Name)
	}
	if conn.Credentials.MCPOAuth.NeedsReauth {
		return nil, fmt.Errorf("%w: sign in to %q again from the MCP servers of the Developer Space %q", service.ErrMCPOAuthReauthRequired, m.Name, h.space.Name)
	}
	connectionID, serverURL := conn.ID, m.URL
	return func(reqCtx context.Context, rejected string) (string, error) {
		// Identity from the context that started the server, cancellation
		// from the request being authorized.
		ctx := mcpIdentityContext{Context: reqCtx, values: base}
		cred, err := runtime.WithMCPOAuthTokens(ctx, connectionID, func(c *service.MCPOAuthCredential) error {
			if !service.SameMCPResource(c.MCPURL, serverURL) {
				return fmt.Errorf("the %q account is authorized for a different MCP server", m.Name)
			}
			if c.NeedsReauth {
				return service.ErrMCPOAuthReauthRequired
			}
			now := time.Now()
			if c.Fresh(now) && (rejected == "" || c.AccessToken != rejected) {
				return nil
			}
			if c.RefreshToken == "" {
				return service.ErrMCPOAuthReauthRequired
			}
			client := s.developerRelayClient(h)
			tok, err := mcpauth.Refresh(reqCtx, client, c.TokenEndpoint, c.ClientID, c.ClientSecret, c.RefreshToken, c.Resource)
			if err != nil {
				if mcpauth.IsInvalidGrant(err) {
					return service.ErrMCPOAuthReauthRequired
				}
				return fmt.Errorf("refresh the %q token: %w", m.Name, err)
			}
			c.AccessToken = tok.AccessToken
			if tok.RefreshToken != "" {
				c.RefreshToken = tok.RefreshToken
			}
			c.ExpiresAt = tok.ExpiresAt(now)
			return nil
		})
		if err != nil {
			if errors.Is(err, service.ErrMCPOAuthReauthRequired) {
				return "", fmt.Errorf("%w: sign in to %q again from the MCP servers of the Developer Space %q", service.ErrMCPOAuthReauthRequired, m.Name, h.space.Name)
			}
			return "", err
		}
		return cred.AccessToken, nil
	}, nil
}

// DeveloperMCPOAuthStartAPI handles POST
// /api/v1/developer-space/mcp-servers/oauth/start {name, mode}.
//
// mode "browser" (default): discovery and client registration run through
// the space; the answer is the URL this page opens in a popup, and the
// callback is the ordinary MCP OAuth callback.
//
// mode "computer" (spaces on a connected computer): the sign-in page opens
// in that computer's own browser and the redirect is received on its
// 127.0.0.1 (RFC 8252 loopback), so it works where this page cannot reach
// the authorization server. The answer is a sign-in ID to poll.
func (s *Server) DeveloperMCPOAuthStartAPI(w http.ResponseWriter, r *http.Request) {
	pendingStore, ok := s.store.(service.MCPOAuthPendingStorer)
	if !ok {
		httpResponse(w, "MCP OAuth is not supported by this store", http.StatusServiceUnavailable)
		return
	}
	principal, ok := service.AccessPrincipalFromContext(r.Context())
	if !ok || principal.UserID == "" || principal.SessionID == "" {
		httpResponse(w, "signing in requires a signed-in browser session", http.StatusForbidden)
		return
	}
	var req struct {
		Name string `json:"name"`
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	switch req.Mode {
	case "", "browser", "computer":
	default:
		httpResponse(w, `mode must be "browser" or "computer"`, http.StatusBadRequest)
		return
	}
	h, ok := s.developerRuntime(w, r)
	if !ok {
		return
	}
	if req.Mode == "computer" && !h.space.IsMachine() {
		httpResponse(w, "opening the sign-in on the computer needs a space on a connected computer", http.StatusBadRequest)
		return
	}
	var server *service.DeveloperMCPServer
	for i := range h.space.Config.MCPServers {
		if h.space.Config.MCPServers[i].Name == strings.TrimSpace(req.Name) {
			server = &h.space.Config.MCPServers[i]
		}
	}
	if server == nil {
		httpResponse(w, "no MCP server with that name in this space", http.StatusNotFound)
		return
	}
	if server.Transport != "remote" || server.Auth == nil {
		httpResponse(w, "this server does not use OAuth sign-in; turn it on in the server's settings", http.StatusBadRequest)
		return
	}
	if err := s.developerMCPUsable(h); err != nil {
		httpResponse(w, err.Error(), http.StatusConflict)
		return
	}
	redirectURI := s.mcpOAuthRedirectURI(r)
	var loopback *developerOAuthLoopback
	if req.Mode == "computer" {
		var err error
		loopback, err = s.startDeveloperOAuthLoopback(r.Context(), h)
		if err != nil {
			httpResponse(w, err.Error(), http.StatusBadGateway)
			return
		}
		redirectURI = loopback.redirectURI()
	}
	fail := func(message string, status int) {
		if loopback != nil {
			loopback.close()
		}
		httpResponse(w, message, status)
	}
	pending, meta, verifier, err := s.prepareDeveloperMCPOAuth(r.Context(), h, *server, redirectURI, loopback == nil)
	if err != nil {
		var status developerOAuthStatusError
		if errors.As(err, &status) {
			fail(status.message, status.status)
		} else {
			fail(err.Error(), http.StatusBadGateway)
		}
		return
	}
	pkce := mcpauth.PKCE{Verifier: verifier, Challenge: mcpauth.ChallengeFor(verifier)}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		fail("generate state failed", http.StatusInternalServerError)
		return
	}
	state := principal.WorkspaceID + "." + base64.RawURLEncoding.EncodeToString(nonce[:])
	authorizeURL, err := mcpauth.AuthorizeURL(meta, pending.ClientID, pending.RedirectURI, pending.Scopes, state, pkce.Challenge)
	if err != nil {
		fail(err.Error(), http.StatusBadGateway)
		return
	}

	if loopback != nil {
		// The code arrives on the computer; nothing is stored until then.
		signIn := s.developerSignIns.add(principal, h.space.ID, server.Name, loopback)
		opened, openErr := loopback.open(state, authorizeURL)
		go s.finishDeveloperOAuthLoopback(context.WithoutCancel(r.Context()), r, signIn, *pending, state)
		out := map[string]any{"sign_in_id": signIn.id, "mode": "computer", "authorize_url": authorizeURL, "opened": opened, "redirect_uri": pending.RedirectURI}
		if openErr != "" {
			out["open_error"] = openErr
		}
		httpResponseJSON(w, out, http.StatusOK)
		return
	}

	payload, err := json.Marshal(pending)
	if err != nil {
		fail(err.Error(), http.StatusInternalServerError)
		return
	}
	if err := pendingStore.SaveMCPOAuthPending(r.Context(), mcpOAuthStateHash(state), payload); err != nil {
		if workspaceBusinessError(w, err) {
			return
		}
		httpResponse(w, err.Error(), http.StatusConflict)
		return
	}
	httpResponseJSON(w, map[string]any{"authorize_url": authorizeURL, "mode": "browser", "provider": pending.Provider, "redirect_uri": pending.RedirectURI}, http.StatusOK)
}

type developerOAuthStatusError struct {
	status  int
	message string
}

func (e developerOAuthStatusError) Error() string { return e.message }

// prepareDeveloperMCPOAuth discovers the authorization server through the
// space and picks or registers the client for redirectURI. reuse allows the
// client registered by an earlier sign-in (only for the fixed AT callback;
// a loopback port differs every time).
func (s *Server) prepareDeveloperMCPOAuth(ctx context.Context, h *developerRuntimeHandle, server service.DeveloperMCPServer, redirectURI string, reuse bool) (*mcpOAuthPending, *mcpauth.Metadata, string, error) {
	pending := &mcpOAuthPending{
		Provider: developerMCPProvider(h.space.ID, server.Name), MCPURL: server.URL,
		Target: service.ConnectionScopePersonal, Name: "Developer Space " + h.space.Name + " · " + server.Name,
		RedirectURI: redirectURI, DeveloperSpace: h.space.ID, DeveloperServer: server.Name,
	}
	// A renewal keeps the connection (and, for the AT callback, its client).
	if existing, err := s.developerMCPAccount(ctx, h.space, server); err == nil && existing != nil {
		pending.ConnectionID = existing.ID
		if reuse {
			pending.ClientID, pending.ClientSecret, pending.Issuer = existing.Credentials.MCPOAuth.ClientID, existing.Credentials.MCPOAuth.ClientSecret, existing.Credentials.MCPOAuth.Issuer
		}
	}
	client := s.developerRelayClient(h)
	meta, err := mcpauth.Discover(ctx, client, server.URL, server.Auth.AuthorizationServer)
	if err != nil {
		return nil, nil, "", fmt.Errorf("MCP authorization discovery from the space failed: %w", err)
	}
	switch {
	case server.Auth.ClientID != "":
		pending.ClientID, pending.ClientSecret = server.Auth.ClientID, ""
	case reuse && pending.ClientID != "" && pending.Issuer == meta.Issuer:
	default:
		pending.ClientID, pending.ClientSecret, err = mcpauth.Register(ctx, client, meta, pending.RedirectURI, "AT")
		if err != nil {
			if errors.Is(err, mcpauth.ErrRegistrationUnsupported) {
				return nil, nil, "", developerOAuthStatusError{status: http.StatusBadRequest, message: "this server does not support dynamic client registration; enter a pre-registered client ID in the server's OAuth settings"}
			}
			return nil, nil, "", err
		}
	}
	pending.Issuer, pending.TokenEndpoint, pending.Resource = meta.Issuer, meta.TokenEndpoint, meta.Resource
	pending.Scopes = server.Auth.Scopes
	if len(pending.Scopes) == 0 {
		pending.Scopes = meta.DefaultScopes()
	}
	pkce, err := mcpauth.NewPKCE()
	if err != nil {
		return nil, nil, "", err
	}
	pending.Verifier = pkce.Verifier
	return pending, meta, pkce.Verifier, nil
}

// developerMCPExchange completes a space server's sign-in: the code is
// exchanged through the same space the ceremony started in.
func (s *Server) developerMCPExchange(r *http.Request, pending mcpOAuthPending, code string) (*mcpauth.Token, error) {
	h, _, err := s.openDeveloperRuntime(contextWithDeveloperSpace(r.Context(), pending.DeveloperSpace), false)
	if err != nil {
		return nil, err
	}
	if h.space.ID != pending.DeveloperSpace {
		return nil, service.ErrAccessDenied
	}
	if err := s.developerMCPUsable(h); err != nil {
		return nil, err
	}
	return mcpauth.Exchange(r.Context(), s.developerRelayClient(h), pending.TokenEndpoint, pending.ClientID, pending.ClientSecret, code, pending.RedirectURI, pending.Verifier, pending.Resource)
}

// DeveloperMCPOAuthSignOutAPI handles DELETE
// /api/v1/developer-space/mcp-servers/oauth?name=: forgets the owner's
// account for that server (the connection is deleted).
func (s *Server) DeveloperMCPOAuthSignOutAPI(w http.ResponseWriter, r *http.Request) {
	h, ok := s.developerRuntimeAdmission(w, r, true)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	for _, m := range h.space.Config.MCPServers {
		if m.Name != name {
			continue
		}
		conn, err := s.developerMCPAccount(r.Context(), h.space, m)
		if err != nil {
			httpResponse(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if conn != nil {
			if err := s.connectionStore.DeleteConnection(r.Context(), conn.ID); err != nil {
				developerSpaceError(w, err)
				return
			}
		}
		s.developerMCP.closeOne(developerMCPKey(h.space, m.Name))
		httpResponseJSON(w, map[string]any{"servers": s.developerMCPInfoFor(r.Context(), h.space, developerMCPPlain(h.space.Config.MCPServers))}, http.StatusOK)
		return
	}
	httpResponse(w, "no MCP server with that name", http.StatusNotFound)
}

// developerMCPInfoFor is developerMCPInfo plus the owner's sign-in state.
func (s *Server) developerMCPInfoFor(ctx context.Context, space *service.DeveloperSpace, servers []developerMCPServerTools) []developerMCPServerInfo {
	info := developerMCPInfo(servers)
	for i := range info {
		info[i].Auth = s.developerMCPAuthState(ctx, space, servers[i].Server)
	}
	return info
}
