package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// MCP servers inside a Developer Space.
//
// A space lists them in config.mcp_servers. "stdio" servers are started by
// AT inside the space (container exec or the computer's agent) and spoken to
// over that command's stdin/stdout; "http" servers already listen on the
// space's own 127.0.0.1 and are reached by an HTTP relay that runs inside the
// space (devfs "http"); "remote" servers are any http(s) URL, requested from
// inside the space (devfs "http-url"), so they use the space's network — a
// computer's LAN, VPN or proxy — never the AT server's. Either way the
// network path is the space's own exec channel: no port is published, and it
// works the same for Docker, Kubernetes and connected computers.
//
// Chats offers their tools as dev_mcp_<server>_<tool> when the Developer
// Space source is on. Clients are pooled per space and server, so a stdio
// server is started once and reused by later calls and conversations.

const (
	developerMCPToolPrefix = "dev_mcp_"
	// developerMCPAttachedPrefix starts the tools of a server in another
	// space attached to the conversation: dev_mcpx_<space tag>_<server>__<tool>.
	developerMCPAttachedPrefix = "dev_mcpx_"
	developerMCPInitTime       = 60 * time.Second
	developerMCPIdle           = 15 * time.Minute
	developerMCPCallTime       = 5 * time.Minute
)

// developerMCPToolName is the Chats name of a server's tool:
// dev_mcp_<server>__<tool>. The double underscore separates them, since
// server names cannot contain it, so a call always finds its server. Names
// providers reject (over 64 characters, odd characters) are shortened with a
// hash so two tools never share a name.
func developerMCPToolName(server, tool string) string {
	return developerMCPToolNameIn("", server, tool)
}

// developerSpaceTag is a short, stable tag of a space ID used in the tool
// names of its MCP servers when the space is attached rather than the
// conversation's own.
func developerSpaceTag(spaceID string) string {
	sum := sha256.Sum256([]byte(spaceID))
	return hex.EncodeToString(sum[:3])
}

// developerMCPToolNameIn names a server's tool; tag is "" for the
// conversation's own space and developerSpaceTag for an attached one.
func developerMCPToolNameIn(tag, server, tool string) string {
	clean := func(v string) string {
		var b strings.Builder
		for _, r := range v {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
				b.WriteRune(r)
			} else {
				b.WriteByte('_')
			}
		}
		return b.String()
	}
	prefix := developerMCPToolPrefix
	if tag != "" {
		prefix = developerMCPAttachedPrefix + tag + "_"
	}
	name := prefix + server + "__" + clean(tool)
	if len(name) <= 64 && clean(tool) == tool {
		return name
	}
	sum := sha256.Sum256([]byte(tag + "\x00" + server + "\x00" + tool))
	suffix := "_" + hex.EncodeToString(sum[:4])
	if len(name)+len(suffix) > 64 {
		name = name[:64-len(suffix)]
	}
	return name + suffix
}

// developerMCPServerOf names the server a tool name belongs to.
func developerMCPServerOf(name string) string {
	_, server := developerMCPRoute(name)
	return server
}

// developerMCPRoute splits a tool name into the space tag ("" for the
// conversation's own space) and the server name.
func developerMCPRoute(name string) (string, string) {
	tag := ""
	rest, ok := strings.CutPrefix(name, developerMCPToolPrefix)
	if !ok {
		rest, ok = strings.CutPrefix(name, developerMCPAttachedPrefix)
		if !ok || len(rest) < 8 || rest[6] != '_' {
			return "", ""
		}
		tag, rest = rest[:6], rest[7:]
	}
	server, _, found := strings.Cut(rest, "__")
	if !found {
		return "", ""
	}
	return tag, server
}

func isDeveloperMCPTool(name string) bool {
	return strings.HasPrefix(name, developerMCPToolPrefix) || strings.HasPrefix(name, developerMCPAttachedPrefix) || strings.HasPrefix(name, sharedSpacePrefix)
}

// developerMCPPool keeps one live client per space and server.
type developerMCPPool struct {
	mu      sync.Mutex
	entries map[string]*developerMCPEntry
}

type developerMCPEntry struct {
	key      string
	config   string // the server definition the client was started with
	client   service.MCPClient
	tools    []service.Tool
	lastUsed time.Time // under the pool's mu
	busy     int       // calls in flight, under the pool's mu
	// ready is closed when the client is connected (or failed): concurrent
	// callers wait for one start instead of starting a process each.
	ready chan struct{}
	err   error
}

func newDeveloperMCPPool() *developerMCPPool {
	return &developerMCPPool{entries: map[string]*developerMCPEntry{}}
}

func developerMCPKey(space *service.DeveloperSpace, name string) string {
	return space.ID + "\x00" + name
}

// get returns a connected client for the server, starting it when needed.
func (p *developerMCPPool) get(ctx context.Context, key, config string, start func(context.Context) (service.MCPClient, error)) (*developerMCPEntry, error) {
	p.mu.Lock()
	entry := p.entries[key]
	if entry != nil && entry.config != config {
		// The definition changed: the old process belongs to the old one.
		delete(p.entries, key)
		go closeDeveloperMCPEntry(entry)
		entry = nil
	}
	if entry != nil {
		select {
		case <-entry.ready:
			if entry.err != nil || !developerMCPAlive(entry.client) {
				delete(p.entries, key)
				go closeDeveloperMCPEntry(entry)
				entry = nil
			}
		default:
		}
	}
	if entry == nil {
		entry = &developerMCPEntry{key: key, config: config, ready: make(chan struct{})}
		p.entries[key] = entry
		go func() {
			// The start outlives the request that triggered it: the next call
			// reuses it.
			startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), developerMCPInitTime)
			defer cancel()
			client, err := start(startCtx)
			if err == nil {
				entry.client = client
				entry.tools, err = client.ListTools(startCtx)
				if err != nil {
					_ = client.Close()
					entry.client = nil
				}
			}
			entry.err = err
			close(entry.ready)
		}()
	}
	entry.lastUsed = time.Now()
	p.mu.Unlock()
	return p.await(ctx, key, entry)
}

func (p *developerMCPPool) await(ctx context.Context, key string, entry *developerMCPEntry) (*developerMCPEntry, error) {
	select {
	case <-entry.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if entry.err != nil {
		p.drop(key, entry)
		return nil, entry.err
	}
	return entry, nil
}

// mark counts a call in flight, so idle reaping never closes a client that
// is answering.
func (p *developerMCPPool) mark(entry *developerMCPEntry, delta int) {
	p.mu.Lock()
	entry.busy += delta
	entry.lastUsed = time.Now()
	p.mu.Unlock()
}

// drop forgets an entry (after a failed call, the next call starts afresh).
func (p *developerMCPPool) drop(key string, entry *developerMCPEntry) {
	p.mu.Lock()
	if p.entries[key] == entry {
		delete(p.entries, key)
	}
	p.mu.Unlock()
	go closeDeveloperMCPEntry(entry)
}

// dropSpace closes every client of a space (its servers changed or it
// stopped).
func (p *developerMCPPool) dropSpace(spaceID string) {
	p.mu.Lock()
	var closing []*developerMCPEntry
	for key, entry := range p.entries {
		if strings.HasPrefix(key, spaceID+"\x00") {
			closing = append(closing, entry)
			delete(p.entries, key)
		}
	}
	p.mu.Unlock()
	for _, entry := range closing {
		go closeDeveloperMCPEntry(entry)
	}
}

// reap closes clients nobody used for a while, so a stdio server does not
// keep a container (or a computer) busy forever.
func (p *developerMCPPool) reap(idle time.Duration) {
	p.mu.Lock()
	var closing []*developerMCPEntry
	for key, entry := range p.entries {
		select {
		case <-entry.ready:
		default:
			continue
		}
		if time.Since(entry.lastUsed) > idle && entry.busy == 0 {
			closing = append(closing, entry)
			delete(p.entries, key)
		}
	}
	p.mu.Unlock()
	for _, entry := range closing {
		closeDeveloperMCPEntry(entry)
	}
}

func closeDeveloperMCPEntry(entry *developerMCPEntry) {
	<-entry.ready
	if entry.client != nil {
		_ = entry.client.Close()
	}
}

func developerMCPAlive(client service.MCPClient) bool {
	if alive, ok := client.(interface{ Alive() bool }); ok {
		return alive.Alive()
	}
	return true
}

// developerMCPDefinition is the stored definition, compared to detect edits.
func developerMCPDefinition(m service.DeveloperMCPServer) string {
	data, _ := json.Marshal(m)
	return string(data)
}

// startDeveloperMCP connects to one server of the space.
func (s *Server) startDeveloperMCP(h *developerRuntimeHandle, m service.DeveloperMCPServer) func(context.Context) (service.MCPClient, error) {
	return func(ctx context.Context) (service.MCPClient, error) {
		switch m.Transport {
		case "stdio":
			return s.startDeveloperStdioMCP(ctx, h, m)
		case "http":
			path := m.Path
			if path == "" {
				path = "/mcp"
			}
			relay := &developerHTTPRelay{server: s, handle: h, port: m.Port}
			client := &http.Client{Transport: relay}
			// The URL only names the path: the relay always targets the
			// space's own loopback port.
			return service.NewHTTPMCPClient(ctx, "http://space"+path, service.WithHeaders(m.Headers), service.WithMCPHTTPClient(client))
		case "remote":
			// The request leaves from inside the space, so the server is
			// reached over the space's network (a computer's LAN or VPN).
			relay := &developerHTTPRelay{server: s, handle: h, remote: true}
			client := &http.Client{Transport: relay}
			opts := []service.HTTPMCPClientOption{service.WithHeaders(m.Headers), service.WithMCPHTTPClient(client)}
			if m.Auth != nil {
				source, err := s.developerMCPTokenSource(ctx, h, m)
				if err != nil {
					return nil, err
				}
				// After WithMCPHTTPClient, so the token wraps the relay.
				opts = append(opts, service.WithMCPAccessToken(source))
			}
			return service.NewHTTPMCPClient(ctx, m.URL, opts...)
		}
		return nil, fmt.Errorf("unknown transport %q", m.Transport)
	}
}

func (s *Server) startDeveloperStdioMCP(ctx context.Context, h *developerRuntimeHandle, m service.DeveloperMCPServer) (service.MCPClient, error) {
	// The command runs through the shell with the usual tool folders on
	// PATH, so `npx …`, `uvx …` or `./server` work as typed in the terminal.
	script := developerShellPath + `exec "$@"`
	argv := append([]string{"sh", "-c", script, "mcp"}, m.Command)
	argv = append(argv, m.Args...)
	if h.space.IsMachine() && h.machineWindows() {
		argv = append([]string{m.Command}, m.Args...)
	}
	var stderr developerTail
	// The process lives as long as the pooled client, not the request.
	procCtx := context.WithoutCancel(ctx)
	proc, err := h.manager.StartProcess(procCtx, h.scope, h.cfg, service.DeveloperAbsolutePath(m.Project), m.Env, &stderr, argv...)
	if err != nil {
		return nil, err
	}
	client, err := service.NewStreamMCPClient(ctx, m.Name, proc.Stdin, proc.Stdout, proc.Done(), proc.Close)
	if err != nil {
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			return nil, fmt.Errorf("%w; the server wrote: %s", err, tail)
		}
		return nil, err
	}
	return client, nil
}

// developerTail keeps the end of a server's stderr for error messages.
type developerTail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *developerTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2048 {
		t.buf = t.buf[len(t.buf)-2048:]
	}
	return len(p), nil
}

func (t *developerTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// developerHTTPRelay is an http.RoundTripper that performs each request
// inside the space with the devfs "http" operation (the space's loopback
// port) or, for remote servers, "http-url" (the request's own URL).
type developerHTTPRelay struct {
	server *Server
	handle *developerRuntimeHandle
	port   int
	remote bool
}

func (r *developerHTTPRelay) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(req.Body, 8<<20))
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	headers := map[string]string{}
	for k, v := range req.Header {
		headers[k] = strings.Join(v, ", ")
	}
	payload, _ := json.Marshal(map[string]any{"headers": headers, "body": string(body)})
	var raw json.RawMessage
	var err error
	if r.remote {
		raw, err = r.server.runDeveloperFS(req.Context(), r.handle, bytes.NewReader(payload), "http-url", "", req.Method, req.URL.String())
	} else {
		raw, err = r.server.runDeveloperFS(req.Context(), r.handle, bytes.NewReader(payload), "http", "", strconv.Itoa(r.port), req.Method, req.URL.RequestURI())
	}
	if err != nil {
		var refusal *developerFSError
		if errors.As(err, &refusal) && strings.Contains(refusal.message, "unknown operation") {
			return nil, errors.New("this space's file helper is too old for this MCP server; restart the space (or update `at` on the computer)")
		}
		return nil, err
	}
	var out struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("relay answer: %w", err)
	}
	resp := &http.Response{
		StatusCode: out.Status, Status: fmt.Sprintf("%d %s", out.Status, http.StatusText(out.Status)),
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Body: io.NopCloser(strings.NewReader(out.Body)),
		ContentLength: int64(len(out.Body)), Request: req,
	}
	for k, v := range out.Headers {
		resp.Header.Set(k, v)
	}
	return resp, nil
}

// developerMCPServers returns the space's servers with their tools, starting
// stdio servers as needed. A server that fails is reported, not fatal.
type developerMCPServerTools struct {
	Server service.DeveloperMCPServer
	Tools  []service.Tool
	Error  string
}

type developerMCPSelectionKey struct{}

func withDeveloperMCPSelection(ctx context.Context, refs []string) context.Context {
	if refs == nil {
		return ctx
	}
	return context.WithValue(ctx, developerMCPSelectionKey{}, refs)
}

// Apply extra spaces only inside MCP discovery/dispatch. An MCP selection
// must never make that space reachable by dev_bash or file tools.
func developerMCPContext(ctx context.Context) context.Context {
	refs, ok := ctx.Value(developerMCPSelectionKey{}).([]string)
	if !ok {
		return ctx
	}
	var ids []string
	for _, ref := range refs {
		if id, _, found := strings.Cut(ref, "/"); found {
			ids = append(ids, id)
		}
	}
	return context.WithValue(ctx, developerSpaceSetKey{}, ids)
}

func selectedDeveloperServers(ctx context.Context, space *service.DeveloperSpace) []service.DeveloperMCPServer {
	refs, ok := ctx.Value(developerMCPSelectionKey{}).([]string)
	if !ok {
		return space.Config.MCPServers
	}
	var out []service.DeveloperMCPServer
	for _, m := range space.Config.MCPServers {
		if slices.Contains(refs, space.ID+"/"+m.Name) {
			out = append(out, m)
		}
	}
	return out
}

func (s *Server) developerMCPTools(ctx context.Context, h *developerRuntimeHandle) []developerMCPServerTools {
	servers := selectedDeveloperServers(ctx, h.space)
	out := make([]developerMCPServerTools, len(servers))
	var wg sync.WaitGroup
	for i, m := range servers {
		out[i].Server = m
		wg.Add(1)
		go func(i int, m service.DeveloperMCPServer) {
			defer wg.Done()
			entry, err := s.developerMCP.get(ctx, developerMCPKey(h.space, m.Name), developerMCPDefinition(m), s.startDeveloperMCP(h, m))
			if err != nil {
				out[i].Error = err.Error()
				return
			}
			out[i].Tools = entry.tools
		}(i, m)
	}
	wg.Wait()
	return out
}

// developerMCPToolDefsIn turns the servers' tools into Chats tool
// definitions; space is nil for the conversation's own space.
func developerMCPToolDefsIn(space *service.DeveloperSpace, servers []developerMCPServerTools) []service.Tool {
	tag, where := "", "the Developer Space"
	if space != nil {
		tag, where = developerSpaceTag(space.ID), fmt.Sprintf("the attached Developer Space %q", space.Name)
	}
	var defs []service.Tool
	seen := map[string]bool{}
	for _, srv := range servers {
		for _, tool := range srv.Tools {
			name := developerMCPToolNameIn(tag, srv.Server.Name, tool.Name)
			if seen[name] {
				continue
			}
			seen[name] = true
			description := fmt.Sprintf("[MCP server %q in %s] %s", srv.Server.Name, where, tool.Description)
			schema := tool.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			defs = append(defs, service.Tool{Name: name, Description: description, InputSchema: schema})
		}
	}
	return defs
}

// callDeveloperMCPTool runs dev_mcp_<server>_<tool> in the context's space.
func (s *Server) callDeveloperMCPTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if enabled, err := s.isFeatureEnabled(ctx, service.FeatureDeveloperSpaces); err != nil {
		return "", err
	} else if !enabled {
		return "", errors.New("the Developer Spaces feature is disabled in this installation")
	}
	if strings.HasPrefix(name, sharedSpacePrefix) {
		return s.callSharedSpaceTool(ctx, name, args)
	}
	tag, serverName := developerMCPRoute(name)
	var out string
	err := s.withDeveloperMCPClient(ctx, tag, serverName, func(callCtx context.Context, entry *developerMCPEntry) error {
		for _, tool := range entry.tools {
			if developerMCPToolNameIn(tag, serverName, tool.Name) == name {
				var err error
				out, err = entry.client.CallTool(callCtx, tool.Name, args)
				return err
			}
		}
		return fmt.Errorf("MCP server %q has no tool behind %q; it may have changed, ask the user to refresh the tools", serverName, name)
	})
	return out, err
}

// withDeveloperMCPClient runs fn with the live client of one selected server.
// The space, its owner and the selection are admitted again on every call.
// tag names an attached space; "" is the context's own space.
func (s *Server) withDeveloperMCPClient(ctx context.Context, tag, serverName string, fn func(context.Context, *developerMCPEntry) error) error {
	ctx = developerMCPContext(ctx)
	if tag != "" {
		// A server of an attached space: find which one carries the tag.
		attached, _, err := s.developerAttachedSpaces(ctx)
		if err != nil {
			return err
		}
		found := false
		for _, space := range attached[1:] {
			if developerSpaceTag(space.ID) == tag {
				ctx, found = contextWithDeveloperSpace(ctx, space.ID), true
				break
			}
		}
		if !found {
			return fmt.Errorf("the Developer Space behind MCP server %q is no longer attached to this conversation", serverName)
		}
	}
	h, ctx, err := s.openDeveloperRuntime(ctx, false)
	if err != nil {
		return err
	}
	if h.space.IsMachine() && (s.developerMachines == nil || !s.developerMachines.Online(h.space.MachineID)) {
		return fmt.Errorf("the computer behind the Developer Space %q is offline", h.space.Name)
	}
	if !h.space.IsMachine() && h.space.Status != service.DeveloperSpaceReady {
		return errors.New("the Developer Space is not running; ask the user to start it")
	}
	for _, m := range selectedDeveloperServers(ctx, h.space) {
		if m.Name != serverName {
			continue
		}
		key := developerMCPKey(h.space, m.Name)
		entry, err := s.developerMCP.get(ctx, key, developerMCPDefinition(m), s.startDeveloperMCP(h, m))
		if err != nil {
			return fmt.Errorf("MCP server %q: %w", m.Name, err)
		}
		s.developerMCP.mark(entry, 1)
		defer s.developerMCP.mark(entry, -1)
		callCtx, cancel := context.WithTimeout(ctx, developerMCPCallTime)
		defer cancel()
		err = fn(callCtx, entry)
		if err != nil && (callCtx.Err() != nil || !developerMCPAlive(entry.client)) {
			// The process ended (or was ended to stop a hung call);
			// the next call starts a fresh one.
			s.developerMCP.drop(key, entry)
		}
		return err
	}
	return fmt.Errorf("no MCP server %q in this Developer Space; its servers may have changed", serverName)
}

// machineWindows reports whether a machine space runs on Windows.
func (h *developerRuntimeHandle) machineWindows() bool {
	return h.machineOS == "windows"
}

// reapDeveloperMCP closes idle space MCP clients until ctx ends.
func (s *Server) reapDeveloperMCP(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.developerMCP.mu.Lock()
			entries := s.developerMCP.entries
			s.developerMCP.entries = map[string]*developerMCPEntry{}
			s.developerMCP.mu.Unlock()
			for _, entry := range entries {
				go closeDeveloperMCPEntry(entry)
			}
			return
		case <-ticker.C:
			s.developerMCP.reap(developerMCPIdle)
		}
	}
}

// developerMCPServerInfo is what the page shows for one server.
type developerMCPServerInfo struct {
	service.DeveloperMCPServer
	Tools []string `json:"tools"`
	Error string   `json:"error,omitempty"`
	// Space and SpaceName are set for a server of an attached space.
	Space     string `json:"space,omitempty"`
	SpaceName string `json:"space_name,omitempty"`
	// Auth reports the caller's sign-in to an OAuth server (never tokens).
	Auth *developerMCPAuthStatus `json:"auth_status,omitempty"`
}

func developerMCPInfo(servers []developerMCPServerTools) []developerMCPServerInfo {
	out := make([]developerMCPServerInfo, 0, len(servers))
	for _, srv := range servers {
		info := developerMCPServerInfo{DeveloperMCPServer: srv.Server, Tools: []string{}, Error: srv.Error}
		// Header values may be secrets: the page sees only their names.
		if len(info.Headers) > 0 {
			redacted := make(map[string]string, len(info.Headers))
			for k := range info.Headers {
				redacted[k] = ""
			}
			info.Headers = redacted
		}
		for _, tool := range srv.Tools {
			info.Tools = append(info.Tools, tool.Name)
		}
		out = append(out, info)
	}
	return out
}

// DeveloperMCPServersAPI handles GET /api/v1/developer-space/mcp-servers:
// the space's servers, each connected (or started) to report its tools.
func (s *Server) DeveloperMCPServersAPI(w http.ResponseWriter, r *http.Request) {
	h, ok := s.developerRuntime(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("check") != "true" {
		httpResponseJSON(w, map[string]any{"servers": s.developerMCPInfoFor(r.Context(), h.space, developerMCPPlain(h.space.Config.MCPServers))}, http.StatusOK)
		return
	}
	if err := s.developerMCPUsable(h); err != nil {
		httpResponse(w, err.Error(), http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), developerMCPInitTime+5*time.Second)
	defer cancel()
	httpResponseJSON(w, map[string]any{"servers": s.developerMCPInfoFor(r.Context(), h.space, s.developerMCPTools(ctx, h))}, http.StatusOK)
}

func developerMCPPlain(servers []service.DeveloperMCPServer) []developerMCPServerTools {
	out := make([]developerMCPServerTools, len(servers))
	for i, m := range servers {
		out[i].Server = m
	}
	return out
}

// developerMCPUsable explains why the space cannot run its servers now.
func (s *Server) developerMCPUsable(h *developerRuntimeHandle) error {
	if h.space.IsMachine() {
		if s.developerMachines == nil || !s.developerMachines.Online(h.space.MachineID) {
			return fmt.Errorf("the computer behind %q is offline; run `at machine connect` on it", h.space.Name)
		}
		return nil
	}
	if h.space.Status != service.DeveloperSpaceReady {
		return errors.New("start the space first")
	}
	return nil
}

// SaveDeveloperMCPServerAPI handles PUT /api/v1/developer-space/mcp-servers:
// adds the server, or replaces the one with the same name. Header values
// left empty keep the stored ones (the page never sees them). With
// ?check=true the server is started and its tools are returned.
func (s *Server) SaveDeveloperMCPServerAPI(w http.ResponseWriter, r *http.Request) {
	h, ok := s.developerRuntimeAdmission(w, r, true)
	if !ok {
		return
	}
	var req service.DeveloperMCPServer
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := normalizeDeveloperMCPServer(&req); err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	if m := findDeveloperMCPServer(h.space, req.Name); m != nil {
		for k, v := range req.Headers {
			if v == "" {
				req.Headers[k] = m.Headers[k]
			}
		}
	}
	if err := s.storeDeveloperMCPServer(r.Context(), h, req); err != nil {
		developerSpaceError(w, err)
		return
	}
	updated := h.space
	out := map[string]any{"servers": s.developerMCPInfoFor(r.Context(), updated, developerMCPPlain(updated.Config.MCPServers))}
	if r.URL.Query().Get("check") == "true" && s.developerMCPUsable(h) == nil {
		ctx, cancel := context.WithTimeout(r.Context(), developerMCPInitTime+5*time.Second)
		defer cancel()
		out["servers"] = s.developerMCPInfoFor(r.Context(), updated, s.developerMCPTools(ctx, h))
	}
	httpResponseJSON(w, out, http.StatusOK)
}

// normalizeDeveloperMCPServer trims and validates a definition in place.
func normalizeDeveloperMCPServer(m *service.DeveloperMCPServer) error {
	m.Name = strings.TrimSpace(m.Name)
	m.Command = strings.TrimSpace(m.Command)
	m.Project = strings.TrimSpace(m.Project)
	m.URL = strings.TrimSpace(m.URL)
	if err := service.NormalizeDeveloperMCPAuth(m); err != nil {
		return err
	}
	return m.Validate()
}

func findDeveloperMCPServer(space *service.DeveloperSpace, name string) *service.DeveloperMCPServer {
	for i := range space.Config.MCPServers {
		if space.Config.MCPServers[i].Name == name {
			return &space.Config.MCPServers[i]
		}
	}
	return nil
}

// storeDeveloperMCPServer adds the server to the handle's space, or replaces
// the one with the same name.
func (s *Server) storeDeveloperMCPServer(ctx context.Context, h *developerRuntimeHandle, m service.DeveloperMCPServer) error {
	space := *h.space
	servers := slices.Clone(space.Config.MCPServers)
	if i := slices.IndexFunc(servers, func(v service.DeveloperMCPServer) bool { return v.Name == m.Name }); i >= 0 {
		servers[i] = m
	} else {
		servers = append(servers, m)
	}
	space.Config.MCPServers = servers
	updated, err := h.store.UpdateDeveloperSpace(ctx, space)
	if err != nil {
		return err
	}
	h.space = updated
	return nil
}

// removeDeveloperMCPServer deletes a server with the account signed in for
// it and ends its client. It reports false when the space has no such server.
func (s *Server) removeDeveloperMCPServer(ctx context.Context, h *developerRuntimeHandle, name string) (bool, error) {
	removed := findDeveloperMCPServer(h.space, name)
	if removed == nil {
		return false, nil
	}
	if removed.Auth != nil {
		if conn, err := s.developerMCPAccount(ctx, h.space, *removed); err == nil && conn != nil {
			_ = s.connectionStore.DeleteConnection(ctx, conn.ID)
		}
	}
	space := *h.space
	space.Config.MCPServers = slices.DeleteFunc(slices.Clone(space.Config.MCPServers), func(v service.DeveloperMCPServer) bool { return v.Name == name })
	updated, err := h.store.UpdateDeveloperSpace(ctx, space)
	if err != nil {
		return true, err
	}
	h.space = updated
	s.developerMCP.closeOne(developerMCPKey(updated, name))
	return true, nil
}

// DeleteDeveloperMCPServerAPI handles DELETE /api/v1/developer-space/mcp-servers?name=.
func (s *Server) DeleteDeveloperMCPServerAPI(w http.ResponseWriter, r *http.Request) {
	h, ok := s.developerRuntimeAdmission(w, r, true)
	if !ok {
		return
	}
	found, err := s.removeDeveloperMCPServer(r.Context(), h, strings.TrimSpace(r.URL.Query().Get("name")))
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	if !found {
		httpResponse(w, "no MCP server with that name", http.StatusNotFound)
		return
	}
	updated := h.space
	httpResponseJSON(w, map[string]any{"servers": s.developerMCPInfoFor(r.Context(), updated, developerMCPPlain(updated.Config.MCPServers))}, http.StatusOK)
}

// closeOne ends one server's client (it was removed).
func (p *developerMCPPool) closeOne(key string) {
	p.mu.Lock()
	entry := p.entries[key]
	delete(p.entries, key)
	p.mu.Unlock()
	if entry != nil {
		go closeDeveloperMCPEntry(entry)
	}
}

// developerMCPToolsFor lists the tools of the context's space's MCP servers
// for a Chats turn. A space that is not running, or a server that fails,
// yields no tools and a reason rather than an error: the other dev_* tools
// still work.
func (s *Server) developerMCPToolsFor(ctx context.Context) ([]service.Tool, []developerMCPServerInfo) {
	ctx = developerMCPContext(ctx)
	tools, info := s.developerMCPToolsOf(ctx, nil)
	tools = append(tools, s.sharedSpaceTools(ctx)...)
	if len(developerSpaceSetFromContext(ctx)) == 0 {
		return tools, info
	}
	// The servers of the other attached spaces, each under its own names.
	attached, _, err := s.developerAttachedSpaces(ctx)
	if err != nil || len(attached) < 2 {
		return tools, info
	}
	others := attached[1:]
	results := make([]struct {
		tools []service.Tool
		info  []developerMCPServerInfo
	}, len(others))
	var wg sync.WaitGroup
	for i := range others {
		if len(others[i].Config.MCPServers) == 0 {
			continue
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			space := others[i]
			results[i].tools, results[i].info = s.developerMCPToolsOf(contextWithDeveloperSpace(ctx, space.ID), &space)
		}(i)
	}
	wg.Wait()
	for _, r := range results {
		tools = append(tools, r.tools...)
		info = append(info, r.info...)
	}
	return tools, info
}

// developerMCPToolsOf lists one space's server tools: the context's space,
// named as an attached space when attached is set.
func (s *Server) developerMCPToolsOf(ctx context.Context, attached *service.DeveloperSpace) ([]service.Tool, []developerMCPServerInfo) {
	label := func(info []developerMCPServerInfo) []developerMCPServerInfo {
		if attached != nil {
			for i := range info {
				info[i].Space, info[i].SpaceName = attached.ID, attached.Name
			}
		}
		return info
	}
	h, ctx, err := s.openDeveloperRuntime(ctx, false)
	if err != nil || len(h.space.Config.MCPServers) == 0 {
		return nil, nil
	}
	if err := s.developerMCPUsable(h); err != nil {
		plain := developerMCPPlain(selectedDeveloperServers(ctx, h.space))
		for i := range plain {
			plain[i].Error = err.Error()
		}
		return nil, label(s.developerMCPInfoFor(ctx, h.space, plain))
	}
	ctx, cancel := context.WithTimeout(ctx, developerMCPInitTime+5*time.Second)
	defer cancel()
	servers := s.developerMCPTools(ctx, h)
	return developerMCPToolDefsIn(attached, servers), label(s.developerMCPInfoFor(ctx, h.space, servers))
}

// developerMCPToolList is developerMCPToolsFor without the server report.
func (s *Server) developerMCPToolList(ctx context.Context) []service.Tool {
	tools, _ := s.developerMCPToolsFor(ctx)
	return tools
}
