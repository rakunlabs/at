package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// OAuth sign-in for local MCP servers.
//
// A local MCP server is dialled by the browser, so its OAuth ceremony runs
// there too: discovery, dynamic registration, the authorization popup, the
// code exchange and every refresh. The server only keeps each account's
// tokens, encrypted in that account's preferences, so a sign-in survives a
// reload and follows the person to another device. It never sends a request
// with them, exactly like the header values of a local MCP server.
//
// Tokens are per account even for a workspace server: the shared record says
// "sign in with OAuth", and every member signs in as themselves.

const (
	localMCPOAuthKey        = "local_mcp_oauth"
	localMCPOAuthMaxEntries = 64
	localMCPOAuthMaxBytes   = 512 << 10
)

type localMCPOAuthStore struct {
	Credentials map[string]service.LocalMCPOAuthCredential `json:"credentials"`
}

// localMCPOAuthStatus is what an ordinary read returns: whether the account is
// signed in, never a token. client_id and issuer are not secret and let the
// browser reuse its registered client when signing in again.
type localMCPOAuthStatus struct {
	SignedIn    bool     `json:"signed_in"`
	NeedsReauth bool     `json:"needs_reauth,omitempty"`
	ExpiresAt   string   `json:"expires_at,omitempty"`
	Issuer      string   `json:"issuer,omitempty"`
	ClientID    string   `json:"client_id,omitempty"`
	RedirectURI string   `json:"redirect_uri,omitempty"`
	MCPURL      string   `json:"mcp_url,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
	CanRefresh  bool     `json:"can_refresh,omitempty"`
	UpdatedAt   string   `json:"updated_at,omitempty"`
}

func localMCPOAuthStatusOf(c service.LocalMCPOAuthCredential) localMCPOAuthStatus {
	return localMCPOAuthStatus{
		SignedIn: c.AccessToken != "" && !c.NeedsReauth, NeedsReauth: c.NeedsReauth,
		ExpiresAt: c.ExpiresAt, Issuer: c.Issuer, ClientID: c.ClientID, RedirectURI: c.RedirectURI,
		MCPURL: c.MCPURL, Scopes: c.Scopes, CanRefresh: c.RefreshToken != "", UpdatedAt: c.UpdatedAt,
	}
}

func (s *Server) loadLocalMCPOAuth(ctx context.Context, owner string) (map[string]service.LocalMCPOAuthCredential, error) {
	pref, err := s.userPrefStore.GetUserPreference(ctx, owner, localMCPOAuthKey)
	if err != nil {
		return nil, err
	}
	out := map[string]service.LocalMCPOAuthCredential{}
	if pref == nil || len(pref.Value) == 0 {
		return out, nil
	}
	var stored localMCPOAuthStore
	if err := json.Unmarshal(pref.Value, &stored); err != nil || stored.Credentials == nil {
		return out, nil //nolint:nilerr // an unreadable blob is a signed-out account, not a broken page
	}
	return stored.Credentials, nil
}

func (s *Server) saveLocalMCPOAuth(ctx context.Context, owner string, creds map[string]service.LocalMCPOAuthCredential) error {
	// Bound the blob: drop the least recently updated sign-ins first.
	if len(creds) > localMCPOAuthMaxEntries {
		ids := make([]string, 0, len(creds))
		for id := range creds {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return creds[ids[i]].UpdatedAt < creds[ids[j]].UpdatedAt })
		for _, id := range ids[:len(creds)-localMCPOAuthMaxEntries] {
			delete(creds, id)
		}
	}
	encoded, err := json.Marshal(localMCPOAuthStore{Credentials: creds})
	if err != nil {
		return err
	}
	if len(encoded) > localMCPOAuthMaxBytes {
		return errLocalMCPOAuthTooLarge
	}
	return s.userPrefStore.SetUserPreference(ctx, service.UserPreference{
		UserID: owner, Key: localMCPOAuthKey, Value: json.RawMessage(encoded), Secret: true,
	})
}

var errLocalMCPOAuthTooLarge = errors.New("local MCP sign-ins are too large")

// forgetRemovedLocalMCPOAuth drops the sign-ins of personal servers that were
// removed from the registry, or whose sign-in configuration was turned off.
// Best effort: a leftover token is unusable without its record.
func (s *Server) forgetRemovedLocalMCPOAuth(ctx context.Context, owner string, before, after []service.LocalMCPServer) {
	keep := make(map[string]bool, len(after))
	for _, srv := range after {
		if srv.Auth != nil {
			keep[srv.ID] = true
		}
	}
	var gone []string
	for _, srv := range before {
		if !keep[srv.ID] {
			gone = append(gone, srv.ID)
		}
	}
	if len(gone) == 0 {
		return
	}
	creds, err := s.loadLocalMCPOAuth(ctx, owner)
	if err != nil {
		return
	}
	changed := false
	for _, id := range gone {
		if _, ok := creds[id]; ok {
			delete(creds, id)
			changed = true
		}
	}
	if changed {
		_ = s.saveLocalMCPOAuth(ctx, owner, creds)
	}
}

// localMCPServerForOAuth finds a server the caller can use: their own
// personal entry, or a workspace entry of the selected workspace. Nil means
// not found (or not visible), which callers report as 404.
func (s *Server) localMCPServerForOAuth(ctx context.Context, owner, id string) (*service.LocalMCPServer, error) {
	personal, err := s.loadLocalMCPServers(ctx, owner)
	if err != nil {
		return nil, err
	}
	for i := range personal {
		if personal[i].ID == id {
			return &personal[i], nil
		}
	}
	store, ok := s.store.(service.WorkspaceLocalMCPServerStorer)
	if !ok {
		return nil, nil
	}
	if actor, ok := service.AccessPrincipalFromContext(ctx); !ok || actor.WorkspaceID == "" {
		return nil, nil
	}
	shared, err := store.GetWorkspaceLocalMCPServer(ctx, id)
	if err != nil {
		if errors.Is(err, service.ErrAccessDenied) {
			return nil, nil
		}
		return nil, err
	}
	if shared == nil {
		return nil, nil
	}
	return &shared.LocalMCPServer, nil
}

// LocalMCPOAuthStatusAPI handles GET /api/v1/chats/local-mcp-oauth: the
// caller's sign-in state per server id, without tokens.
func (s *Server) LocalMCPOAuthStatusAPI(w http.ResponseWriter, r *http.Request) {
	_, owner := s.playgroundAccess(w, r)
	if owner == "" {
		return
	}
	if s.userPrefStore == nil {
		nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
		return
	}
	creds, err := s.loadLocalMCPOAuth(r.Context(), owner)
	if err != nil {
		nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
		return
	}
	out := make(map[string]localMCPOAuthStatus, len(creds))
	for id, c := range creds {
		out[id] = localMCPOAuthStatusOf(c)
	}
	httpResponseJSON(w, map[string]any{"servers": out}, http.StatusOK)
}

// LocalMCPOAuthAPI handles PUT, DELETE and POST .../reveal on
// /api/v1/chats/local-mcp-oauth/{id}.
//
// PUT stores what the browser obtained (sign-in or refresh). The server must
// be one the caller can use, must be configured for OAuth, and the credential
// must be for its current URL: a token is audience-bound, and a record whose
// URL changed has to be signed in to again.
func (s *Server) LocalMCPOAuthAPI(w http.ResponseWriter, r *http.Request) {
	_, owner := s.playgroundAccess(w, r)
	if owner == "" {
		return
	}
	if s.userPrefStore == nil {
		nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
		return
	}
	id := r.PathValue("id")
	if id == "" {
		nativeError(w, http.StatusBadRequest, "server id is required")
		return
	}
	ctx := r.Context()
	creds, err := s.loadLocalMCPOAuth(ctx, owner)
	if err != nil {
		nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
		return
	}

	switch {
	case r.Method == http.MethodPost: // reveal
		c, ok := creds[id]
		if !ok {
			nativeError(w, http.StatusNotFound, "not signed in to this server")
			return
		}
		httpResponseJSON(w, c, http.StatusOK)
	case r.Method == http.MethodDelete:
		if _, ok := creds[id]; !ok {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		delete(creds, id)
		if err := s.saveLocalMCPOAuth(ctx, owner, creds); err != nil {
			nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut:
		var c service.LocalMCPOAuthCredential
		if !decodePlaygroundBody(w, r, &c) {
			return
		}
		if err := service.ValidateLocalMCPOAuthCredential(&c); err != nil {
			nativeError(w, http.StatusBadRequest, err.Error())
			return
		}
		srv, err := s.localMCPServerForOAuth(ctx, owner, id)
		if err != nil {
			nativeError(w, http.StatusServiceUnavailable, "local MCP storage unavailable")
			return
		}
		if srv == nil {
			nativeError(w, http.StatusNotFound, "local MCP server not found")
			return
		}
		if srv.Auth == nil {
			nativeError(w, http.StatusBadRequest, "this server does not use OAuth sign-in")
			return
		}
		if !service.SameMCPResource(c.MCPURL, srv.URL) {
			nativeError(w, http.StatusBadRequest, "the sign-in is for a different URL than this server; sign in again")
			return
		}
		c.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		creds[id] = c
		if err := s.saveLocalMCPOAuth(ctx, owner, creds); err != nil {
			if errors.Is(err, errLocalMCPOAuthTooLarge) {
				nativeError(w, http.StatusRequestEntityTooLarge, err.Error())
				return
			}
			nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
			return
		}
		httpResponseJSON(w, localMCPOAuthStatusOf(c), http.StatusOK)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
