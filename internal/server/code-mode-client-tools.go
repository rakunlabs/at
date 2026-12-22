package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// Browser tools inside code_execute. Chats' local MCP servers and browser
// extensions are dialled by the page, never by this process, yet a
// code_execute script runs here. A script calling one of them parks the call
// in clientToolBroker; the page that sent the code_execute request long-polls
// GET /api/v1/mcp/client-tool-calls with its client ID, runs the tool in the
// browser and posts the result back. The server still never connects to a
// local server: the page does, exactly as for a direct call.
//
// Calls live in memory on the replica running the script, owned by account,
// workspace and the page's client ID. The code_execute request is the page's
// own HTTP request, so closing the page cancels the script and its waits.

const (
	clientToolMaxPending   = 32
	clientToolMaxTools     = 256
	clientToolMaxResult    = 256 << 10
	clientToolPickupWindow = 30 * time.Second
)

// codeModeClient is the page side of a code_execute call: the channel it
// polls and the browser tools it can run.
type codeModeClient struct {
	ID    string               `json:"id"`
	Tools []codeModeClientTool `json:"tools,omitempty"`
}

type codeModeClientTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

type clientToolCall struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	CreatedAt string         `json:"created_at"`

	workspaceID, userID, clientID string
	picked                        bool
	answer                        chan clientToolResult
}

type clientToolResult struct {
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
}

type clientToolBroker struct {
	mu      sync.Mutex
	pending map[string]*clientToolCall
	changed chan struct{}
}

func newClientToolBroker() *clientToolBroker {
	return &clientToolBroker{pending: map[string]*clientToolCall{}, changed: make(chan struct{})}
}

func (b *clientToolBroker) notifyLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *clientToolBroker) remove(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.pending[id]; ok {
		delete(b.pending, id)
		b.notifyLocked()
	}
}

// call parks a tool call for the page and waits for its answer. A page that
// does not pick the call up within clientToolPickupWindow is treated as gone.
func (b *clientToolBroker) call(ctx context.Context, workspaceID, userID, clientID, name string, args map[string]any) (string, error) {
	if args == nil {
		args = map[string]any{}
	}
	p := &clientToolCall{
		ID: ulid.Make().String(), Name: name, Arguments: args, CreatedAt: time.Now().UTC().Format(time.RFC3339),
		workspaceID: workspaceID, userID: userID, clientID: clientID, answer: make(chan clientToolResult, 1),
	}
	b.mu.Lock()
	count := 0
	for _, other := range b.pending {
		if other.userID == userID {
			count++
		}
	}
	if count >= clientToolMaxPending {
		b.mu.Unlock()
		return "", fmt.Errorf("too many browser tool calls waiting; try fewer at once")
	}
	b.pending[p.ID] = p
	b.notifyLocked()
	b.mu.Unlock()
	defer b.remove(p.ID)

	pickup := time.NewTimer(clientToolPickupWindow)
	defer pickup.Stop()
	for {
		select {
		case res := <-p.answer:
			if res.Error != "" {
				return "", errors.New(res.Error)
			}
			return res.Result, nil
		case <-ctx.Done():
			return "", ctx.Err()
		case <-pickup.C:
			b.mu.Lock()
			picked := p.picked
			b.mu.Unlock()
			if !picked {
				return "", fmt.Errorf("%s runs in the browser, and the page did not pick up the call; keep the Chats page open", name)
			}
		}
	}
}

// list returns the open calls for one page, oldest first, marking them
// picked up, and a channel closed on the next change.
func (b *clientToolBroker) list(workspaceID, userID, clientID string) ([]*clientToolCall, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := []*clientToolCall{}
	for _, p := range b.pending {
		if p.userID == userID && p.workspaceID == workspaceID && p.clientID == clientID {
			p.picked = true
			out = append(out, p)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ID < out[j-1].ID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, b.changed
}

// answer delivers a result to a call the caller owns; foreign or unknown
// calls read as not found.
func (b *clientToolBroker) answer(workspaceID, userID, id string, result clientToolResult) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.pending[id]
	if p == nil || p.userID != userID || p.workspaceID != workspaceID {
		return false
	}
	delete(b.pending, id)
	b.notifyLocked()
	p.answer <- result
	return true
}

// runIdentity is the account a call runs as: the bound execution identity,
// else the signed-in principal.
func runIdentity(ctx context.Context) (string, string) {
	if provenance, _, ok := service.ExecutionFromContext(ctx); ok && provenance.UserID != "" {
		return provenance.WorkspaceID, provenance.UserID
	}
	if principal, ok := service.AccessPrincipalFromContext(ctx); ok {
		return principal.WorkspaceID, principal.UserID
	}
	return "", ""
}

func validClientID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// withClientCodeModeTools adds the page's browser tools to a code-mode
// provider. Tools of the inner toolset keep their names; a browser tool
// never takes over one of them.
func withClientCodeModeTools(inner service.CodeModeProvider, client *codeModeClient, broker *clientToolBroker) service.CodeModeProvider {
	if client == nil || broker == nil || len(client.Tools) == 0 || !validClientID(client.ID) {
		return inner
	}
	tools := client.Tools
	if len(tools) > clientToolMaxTools {
		tools = tools[:clientToolMaxTools]
	}
	return func(ctx context.Context) (*service.CodeModeToolset, func(), error) {
		toolset, cleanup, err := inner(ctx)
		if err != nil {
			return toolset, cleanup, err
		}
		if toolset == nil {
			toolset = &service.CodeModeToolset{}
		}
		workspaceID, userID := runIdentity(ctx)
		if userID == "" {
			return toolset, cleanup, nil
		}
		seen := map[string]bool{}
		for _, tool := range toolset.Tools {
			seen[tool.Name] = true
		}
		out := &service.CodeModeToolset{Tools: append([]service.Tool(nil), toolset.Tools...)}
		browser := map[string]bool{}
		for _, tool := range tools {
			if tool.Name == "" || seen[tool.Name] || browser[tool.Name] {
				continue
			}
			browser[tool.Name] = true
			schema := tool.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			out.Tools = append(out.Tools, service.Tool{Name: tool.Name, Description: tool.Description, InputSchema: schema})
		}
		next := toolset.Call
		out.Call = func(ctx context.Context, name string, args map[string]any) (string, error) {
			if browser[name] {
				return broker.call(ctx, workspaceID, userID, client.ID, name, args)
			}
			if next == nil {
				return "", fmt.Errorf("unknown tool %q", name)
			}
			return next(ctx, name, args)
		}
		return out, cleanup, nil
	}
}

func clientToolTooLarge(size string) string {
	return fmt.Sprintf("the tool returned %s bytes, over the %d-byte limit for scripts; ask for less, e.g. a smaller max_rows/max_bytes or the next_cursor page", size, clientToolMaxResult)
}

// ListClientToolCallsAPI handles GET /api/v1/mcp/client-tool-calls?client=&wait=:
// the browser tool calls a running code_execute script left for this page.
func (s *Server) ListClientToolCallsAPI(w http.ResponseWriter, r *http.Request) {
	clientID := r.URL.Query().Get("client")
	if !validClientID(clientID) {
		httpResponse(w, "client is required", http.StatusBadRequest)
		return
	}
	workspaceID, userID, ok := elicitationCaller(r)
	if !ok || s.clientTools == nil {
		httpResponseJSON(w, map[string]any{"calls": []any{}}, http.StatusOK)
		return
	}
	items, changed := s.clientTools.list(workspaceID, userID, clientID)
	if wait, _ := strconv.Atoi(r.URL.Query().Get("wait")); wait > 0 && len(items) == 0 {
		timer := time.NewTimer(time.Duration(min(wait, 25)) * time.Second)
		defer timer.Stop()
		select {
		case <-changed:
			items, _ = s.clientTools.list(workspaceID, userID, clientID)
		case <-timer.C:
		case <-r.Context().Done():
			return
		}
	}
	httpResponseJSON(w, map[string]any{"calls": items}, http.StatusOK)
}

// AnswerClientToolCallAPI handles POST /api/v1/mcp/client-tool-calls/{id}
// with {result} or {error}.
func (s *Server) AnswerClientToolCallAPI(w http.ResponseWriter, r *http.Request) {
	workspaceID, userID, ok := elicitationCaller(r)
	if !ok || s.clientTools == nil {
		httpResponse(w, "call not found", http.StatusNotFound)
		return
	}
	// Refused, not clipped: a script parses what it gets, and a result cut
	// mid-document would reach it as a broken string with no error. The body
	// may exceed the limit by JSON escaping (worst case 6x).
	var req clientToolResult
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 6*clientToolMaxResult+4096)).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) {
			httpResponse(w, "invalid request body", http.StatusBadRequest)
			return
		}
		// Still answered, so the script fails now instead of waiting out its deadline.
		req = clientToolResult{Error: clientToolTooLarge("more than " + strconv.Itoa(6*clientToolMaxResult))}
	} else if len(req.Result) > clientToolMaxResult {
		req = clientToolResult{Error: clientToolTooLarge(strconv.Itoa(len(req.Result)))}
	}
	if !s.clientTools.answer(workspaceID, userID, r.PathValue("id"), req) {
		httpResponse(w, "call not found or already answered (calls live on the server running the script)", http.StatusNotFound)
		return
	}
	httpResponseJSON(w, map[string]any{"status": "ok"}, http.StatusOK)
}
