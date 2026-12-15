package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

// Providers inside a Developer Space.
//
// A personal "openai" provider may name one of its owner's spaces
// (config.developer_space). Its base_url is then a model server listening on
// that space's own 127.0.0.1 — Ollama, vLLM, llama.cpp, LM Studio, a proxy —
// and every request travels over the space's exec channel with the devfs
// "http-stream" operation, which passes the answer on as it arrives. No port
// is published, and it works the same for Docker, Kubernetes and connected
// computers. Unlike the browser-only local providers, this is an ordinary
// server-side provider: background runs, channels, agents and the gateway
// use it, and usage is recorded as for any other provider.

const developerProviderType = "openai"

// developerProviderHost reports whether host names the space's own loopback.
func developerProviderHost(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	return false
}

// validateDeveloperProviderURL checks a base URL for a space provider: plain
// http to the space's loopback, with a port.
func validateDeveloperProviderURL(raw string) (int, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return 0, errors.New("base_url must be http://127.0.0.1:<port>/… — the model server's address inside the space")
	}
	if !developerProviderHost(u.Hostname()) {
		return 0, errors.New("base_url must point at 127.0.0.1 or localhost: the request is made from inside the space")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return 0, errors.New("base_url must name the port the model server listens on, e.g. http://127.0.0.1:11434/v1/chat/completions")
	}
	return port, nil
}

// prepareDeveloperProvider checks a personal provider that names a space and
// stamps the workspace the space lives in. The space must be one of the
// caller's own, in the selected workspace. A config without a space is left
// alone.
func (s *Server) prepareDeveloperProvider(ctx context.Context, cfg *config.LLMConfig, scope string) error {
	route := cfg.DeveloperSpace
	if route == nil {
		return nil
	}
	route.SpaceID = strings.TrimSpace(route.SpaceID)
	if route.SpaceID == "" {
		cfg.DeveloperSpace = nil
		return nil
	}
	if cfg.Type != developerProviderType || cfg.AuthType != "" {
		return errors.New("only OpenAI-compatible providers with an API key (or none) can run inside a Developer Space")
	}
	if scope != "" && scope != service.ProviderScopePersonal {
		return errors.New("a provider inside your Developer Space stays personal: it cannot be shared with a workspace or every workspace")
	}
	if _, err := validateDeveloperProviderURL(cfg.BaseURL); err != nil {
		return err
	}
	if enabled, err := s.isFeatureEnabled(ctx, "developer_spaces"); err != nil || !enabled {
		return errors.New("Developer Spaces are turned off")
	}
	actor, ok := service.AccessPrincipalFromContext(ctx)
	if !ok || actor.UserID == "" || actor.WorkspaceID == "" {
		return service.ErrAccessDenied
	}
	store, ok := s.store.(service.DeveloperSpaceStorer)
	if !ok {
		return errors.New("developer spaces unavailable")
	}
	// Scoped to the caller: another account's space is not found.
	space, err := store.GetDeveloperSpace(ctx, route.SpaceID)
	if err != nil {
		if errors.Is(err, service.ErrDeveloperSpaceNotFound) {
			return errors.New("that Developer Space was not found among your spaces in this workspace")
		}
		return err
	}
	route.WorkspaceID = space.WorkspaceID
	// The relay is the whole network path.
	cfg.Proxy, cfg.InsecureSkipVerify = "", false
	return nil
}

// providerFactoryConfig returns the config a stored provider is built from:
// a provider inside a Developer Space gets the relay as its transport.
func (s *Server) providerFactoryConfig(record *service.ProviderRecord) config.LLMConfig {
	cfg := record.Config
	if route := cfg.DeveloperSpace; route != nil && route.SpaceID != "" {
		cfg.HTTPTransport = &developerProviderTransport{server: s, owner: record.OwnerUserID, personal: record.WorkspaceID == "", route: *route}
	}
	return cfg
}

// developerProviderTransport is the http.RoundTripper of a provider inside a
// Developer Space. Each request is admitted again: the owner must still be a
// member of the space's workspace, the space must exist and run.
type developerProviderTransport struct {
	server *Server
	// owner is the provider record's owner, never taken from the config.
	owner    string
	personal bool
	route    config.DeveloperSpaceRoute
}

func (t *developerProviderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close() //nolint:errcheck
	}
	ctx := req.Context()
	h, err := t.open(ctx)
	if err != nil {
		return nil, err
	}
	if req.URL.Scheme != "http" || !developerProviderHost(req.URL.Hostname()) {
		return nil, fmt.Errorf("a provider inside a Developer Space only reaches the space's own 127.0.0.1, not %s", req.URL.Host)
	}
	port := req.URL.Port()
	if port == "" {
		port = "80"
	}
	var body []byte
	if req.Body != nil {
		if body, err = io.ReadAll(io.LimitReader(req.Body, 32<<20+1)); err != nil {
			return nil, err
		}
		if len(body) > 32<<20 {
			return nil, errors.New("request too large for the Developer Space relay (32 MiB)")
		}
	}
	headers := map[string]string{}
	for k, v := range req.Header {
		headers[k] = strings.Join(v, ", ")
	}
	payload, _ := json.Marshal(map[string]any{"headers": headers, "body": string(body)})

	command, argv, err := t.server.developerFSCommand(ctx, h, "http-stream", "", port, req.Method, req.URL.RequestURI())
	if err != nil {
		return nil, err
	}
	var stderr developerTail
	proc, err := h.manager.StartProcess(ctx, h.scope, h.cfg, service.DeveloperWorkspaceRoot, nil, &stderr, append([]string{command}, argv...)...)
	if err != nil {
		return nil, fmt.Errorf("developer space: %w", err)
	}
	go func() {
		_, _ = proc.Stdin.Write(payload)
		_ = proc.Stdin.Close()
	}()
	reader := bufio.NewReaderSize(proc.Stdout, 64<<10)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		_ = proc.Close()
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			return nil, fmt.Errorf("developer space relay: %s", tail)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("developer space relay ended without an answer: %w", err)
	}
	var head struct {
		Error   string            `json:"error"`
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &head); err != nil {
		_ = proc.Close()
		return nil, fmt.Errorf("developer space relay answer: %w", err)
	}
	if head.Error != "" {
		_ = proc.Close()
		if strings.Contains(head.Error, "unknown operation") {
			return nil, errors.New("this space's file helper is too old for providers; restart the space (or update `at` on the computer)")
		}
		return nil, fmt.Errorf("developer space: %s", head.Error)
	}
	resp := &http.Response{
		StatusCode: head.Status, Status: fmt.Sprintf("%d %s", head.Status, http.StatusText(head.Status)),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, ContentLength: -1, Request: req,
		Body: &developerProviderBody{reader: reader, proc: proc},
	}
	for k, v := range head.Headers {
		switch strings.ToLower(k) {
		case "content-length", "transfer-encoding", "connection":
			continue
		}
		resp.Header.Set(k, v)
	}
	return resp, nil
}

// open admits the call and returns the space handle. The space is looked up
// under the provider's owner, whoever makes the call.
func (t *developerProviderTransport) open(ctx context.Context) (*developerRuntimeHandle, error) {
	s := t.server
	if !t.personal || t.owner == "" || t.route.WorkspaceID == "" {
		return nil, errors.New("only a personal provider can run inside a Developer Space")
	}
	// A caller other than the owner never reaches the owner's space.
	if p, ok := service.AccessPrincipalFromContext(ctx); ok && p.UserID != "" && p.UserID != t.owner {
		return nil, service.ErrAccessDenied
	}
	if p, _, ok := service.ExecutionFromContext(ctx); ok && p.UserID != "" && p.UserID != t.owner {
		return nil, service.ErrAccessDenied
	}
	if enabled, err := s.isFeatureEnabled(ctx, "developer_spaces"); err != nil || !enabled {
		return nil, errors.New("Developer Spaces are turned off")
	}
	workspaces, ok := s.store.(service.WorkspaceStorer)
	if !ok {
		return nil, service.ErrAccessDenied
	}
	store, ok := s.store.(service.DeveloperSpaceStorer)
	if !ok {
		return nil, errors.New("developer spaces unavailable")
	}
	owner, _, err := workspaces.ResolveWorkspaceAccess(ctx, t.route.WorkspaceID, t.owner, "")
	if err != nil {
		return nil, fmt.Errorf("developer space provider: the owner can no longer use that workspace: %w", err)
	}
	if owner.ExecutionDisabled {
		return nil, service.ErrExecutionDenied
	}
	ownerCtx := service.WithAccessPrincipal(ctx, owner)
	space, err := store.GetDeveloperSpace(ownerCtx, t.route.SpaceID)
	if err != nil {
		if errors.Is(err, service.ErrDeveloperSpaceNotFound) {
			return nil, errors.New("the Developer Space this provider runs in was deleted")
		}
		return nil, err
	}
	if space.ExecutionSuspended {
		return nil, errors.New("the Developer Space this provider runs in is stopped; start it first")
	}
	manager, err := s.developerManagerFor(space)
	if err != nil {
		return nil, err
	}
	return s.developerHandleFor(ownerCtx, store, space, manager)
}

// developerProviderBody streams the model server's answer; closing it ends
// the relay inside the space.
type developerProviderBody struct {
	reader *bufio.Reader
	proc   interface{ Close() error }
}

func (b *developerProviderBody) Read(p []byte) (int, error) { return b.reader.Read(p) }

func (b *developerProviderBody) Close() error { return b.proc.Close() }

// developerProviderDiscoveryConfig attaches the relay for model discovery of
// a personal provider that is not saved yet (or is being edited): the caller
// is the owner.
func (s *Server) developerProviderDiscoveryConfig(ctx context.Context, cfg *config.LLMConfig) error {
	if cfg.DeveloperSpace == nil || cfg.DeveloperSpace.SpaceID == "" {
		cfg.DeveloperSpace = nil
		return nil
	}
	if err := s.prepareDeveloperProvider(ctx, cfg, service.ProviderScopePersonal); err != nil {
		return err
	}
	actor, _ := service.AccessPrincipalFromContext(ctx)
	cfg.HTTPTransport = &developerProviderTransport{server: s, owner: actor.UserID, personal: true, route: *cfg.DeveloperSpace}
	return nil
}
