package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// Elicitation relay for modern (2026-07-28) gateway clients, through Multi
// Round-Trip Requests. A tools/call runs detached from the HTTP request.
// When an upstream asks a question, the call's request is answered with an
// InputRequiredResult carrying the question as an elicitation/create input
// request and an opaque requestState; the client retries tools/call with
// inputResponses and that requestState, the answer goes to the waiting
// upstream, and the retry waits for the next question or the result.
//
// requestState is a random 256-bit handle to in-memory state bound to the
// MCP server, the caller's credential and the tool name, with a TTL, so a
// state presented by another principal, on another tool or after expiry is
// refused (MRTR server requirements 4–5). State lives on the replica that
// started the call: multiple replicas need sticky routing, as the legacy
// relay already does.
const (
	mrtrStateTTL   = 15 * time.Minute
	mrtrMaxCalls   = 2000
	mrtrCallMaxRun = 30 * time.Minute
)

type mrtrQuestion struct {
	key    string
	params map[string]any
	answer chan service.ElicitResult
}

type mrtrReply struct {
	result any
	err    *service.MCPError
}

type mrtrCall struct {
	serverID   string
	credential string
	tool       string
	expires    time.Time
	cancel     context.CancelFunc

	questions chan *mrtrQuestion
	done      chan mrtrReply

	mu      sync.Mutex
	pending *mrtrQuestion // the question the client currently holds
	busy    bool          // a request is waiting on this call
}

type mrtrCalls struct {
	mu    sync.Mutex
	calls map[string]*mrtrCall
}

func newMRTRCalls() *mrtrCalls { return &mrtrCalls{calls: map[string]*mrtrCall{}} }

func (s *Server) mrtr() *mrtrCalls {
	s.mrtrOnce.Do(func() { s.mrtrState = newMRTRCalls() })
	return s.mrtrState
}

func newMRTRState() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (m *mrtrCalls) add(call *mrtrCall) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for key, c := range m.calls {
		// A call a request is waiting on is alive, however long it runs.
		c.mu.Lock()
		stale := !c.busy && now.After(c.expires)
		c.mu.Unlock()
		if stale {
			c.cancel()
			delete(m.calls, key)
		}
	}
	if len(m.calls) >= mrtrMaxCalls {
		return "", fmt.Errorf("too many tool calls are waiting for input")
	}
	state := newMRTRState()
	m.calls[state] = call
	return state, nil
}

// take claims the call behind state for one request.
func (m *mrtrCalls) take(state, serverID, credential, tool string) *mrtrCall {
	m.mu.Lock()
	call := m.calls[state]
	m.mu.Unlock()
	if call == nil || call.serverID != serverID || call.credential != credential || call.tool != tool {
		return nil
	}
	call.mu.Lock()
	defer call.mu.Unlock()
	if call.busy || time.Now().After(call.expires) {
		return nil
	}
	call.busy = true
	return call
}

func (m *mrtrCalls) remove(state string) {
	m.mu.Lock()
	call := m.calls[state]
	delete(m.calls, state)
	m.mu.Unlock()
	if call != nil {
		call.cancel()
	}
}

// mrtrElicitor turns upstream questions into input requests of call.
func mrtrElicitor(call *mrtrCall, form, url bool) service.Elicitor {
	return func(ctx context.Context, req service.ElicitRequest) (service.ElicitResult, error) {
		if (req.Mode == service.ElicitModeURL && !url) || (req.Mode != service.ElicitModeURL && !form) {
			return service.ElicitResult{Action: service.ElicitCancel}, nil
		}
		params := map[string]any{"mode": req.Mode, "message": req.Message}
		if req.Mode == service.ElicitModeURL {
			params["url"] = req.URL
		} else {
			params["requestedSchema"] = req.RequestedSchema
		}
		q := &mrtrQuestion{key: "elicit-" + ulid.Make().String(), params: params, answer: make(chan service.ElicitResult, 1)}
		select {
		case call.questions <- q:
		case <-ctx.Done():
			return service.ElicitResult{}, ctx.Err()
		}
		select {
		case res := <-q.answer:
			return res, nil
		case <-ctx.Done():
			return service.ElicitResult{}, ctx.Err()
		}
	}
}

func clientElicitationModes(caps map[string]any) (form, url bool) {
	e, ok := caps["elicitation"].(map[string]any)
	if !ok {
		return false, false
	}
	_, hasForm := e["form"]
	_, url = e["url"]
	return hasForm || len(e) == 0, url
}

// gwModernCallTool runs (or continues) a modern tools/call.
func (s *Server) gwModernCallTool(w http.ResponseWriter, r *http.Request, req service.MCPRequest, srv *service.MCPServer, params gatewayToolCallParams, modern *mcpModernRequest) {
	id := rpcID(req)
	credential := gatewayMCPCredential(r)
	var call *mrtrCall
	state := params.RequestState
	if state != "" {
		call = s.mrtr().take(state, srv.ID, credential, params.Name)
		if call == nil {
			mcpErrorFull(w, id, &service.MCPError{Code: -32602, Message: "requestState is unknown, expired or belongs to another request; call the tool again without it"})
			return
		}
		call.mu.Lock()
		q := call.pending
		call.mu.Unlock()
		if q != nil {
			raw, answered := params.InputResponses[q.key]
			if !answered {
				// Ask again rather than failing (MRTR error handling).
				s.writeMRTRInputRequired(w, r, id, state, call, q)
				return
			}
			var res service.ElicitResult
			if json.Unmarshal(raw, &res) != nil {
				res = service.ElicitResult{Action: service.ElicitCancel}
			}
			call.mu.Lock()
			call.pending = nil
			call.mu.Unlock()
			q.answer <- res
		}
	} else {
		form, url := clientElicitationModes(modern.capabilities)
		// The call outlives this HTTP request (it may wait for a retry),
		// so it runs on a context detached from it and bounded on its own.
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), mrtrCallMaxRun)
		call = &mrtrCall{
			serverID: srv.ID, credential: credential, tool: params.Name,
			expires: time.Now().Add(mrtrStateTTL), cancel: cancel,
			questions: make(chan *mrtrQuestion), done: make(chan mrtrReply, 1), busy: true,
		}
		var err error
		state, err = s.mrtr().add(call)
		if err != nil {
			cancel()
			mcpErrorFull(w, id, &service.MCPError{Code: -32000, Message: err.Error()})
			return
		}
		elicitCtx := runCtx
		if form || url {
			elicitCtx = service.ContextWithElicitor(runCtx, mrtrElicitor(call, form, url))
		}
		run := s.gatewayToolCall(r, srv, params, elicitCtx, false)
		go func() {
			result, mcpErr := run(runCtx)
			call.done <- mrtrReply{result: result, err: mcpErr}
		}()
	}
	s.awaitMRTRCall(w, r, id, state, call, params.Meta.ProgressToken)
}

// awaitMRTRCall waits on call for this request: the result, the next
// question, or the client going away (which cancels the call). Long waits
// switch to SSE with keep-alives and progress, like legacy calls.
func (s *Server) awaitMRTRCall(w http.ResponseWriter, r *http.Request, id any, state string, call *mrtrCall, progressToken any) {
	release := func() {
		call.mu.Lock()
		call.busy = false
		call.expires = time.Now().Add(mrtrStateTTL)
		call.mu.Unlock()
	}
	flusher, canFlush := w.(http.Flusher)
	stream := canFlush && acceptsEventStream(r)
	ticker := time.NewTicker(mcpCallKeepAlive)
	defer ticker.Stop()
	started := time.Now()
	streaming := false
	finish := func(result any, mcpErr *service.MCPError) {
		if !streaming {
			if mcpErr != nil {
				mcpErrorFull(w, id, mcpErr)
			} else {
				mcpResult(w, id, result)
			}
			return
		}
		resp := mcpWireResponse{Jsonrpc: "2.0", ID: id, Error: mcpErr}
		if mcpErr == nil {
			resp.Result = rawJSON(result)
		}
		writeMCPEvent(w, resp)
		flusher.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			// Closing the response is cancellation in the modern revision.
			s.mrtr().remove(state)
			return
		case out := <-call.done:
			s.mrtr().remove(state)
			if out.err != nil {
				finish(nil, out.err)
				return
			}
			finish(completeResult(r.Context(), out.result), nil)
			return
		case q := <-call.questions:
			call.mu.Lock()
			call.pending = q
			call.mu.Unlock()
			release()
			finish(s.mrtrInputRequired(r, state, q), nil)
			return
		case <-ticker.C:
			if !stream {
				continue
			}
			if !streaming {
				streaming = true
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("X-Accel-Buffering", "no")
				w.WriteHeader(http.StatusOK)
			}
			_, _ = fmt.Fprint(w, ": keep-alive\n\n")
			if progressToken != nil {
				elapsed := int(time.Since(started).Seconds())
				writeMCPEvent(w, map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": map[string]any{
					"progressToken": progressToken, "progress": elapsed, "message": fmt.Sprintf("still running (%ds)", elapsed),
				}})
			}
			flusher.Flush()
		}
	}
}

func (s *Server) mrtrInputRequired(r *http.Request, state string, q *mrtrQuestion) any {
	return completeResult(r.Context(), map[string]any{
		"resultType": "input_required",
		"inputRequests": map[string]any{
			q.key: map[string]any{"method": "elicitation/create", "params": q.params},
		},
		"requestState": state,
	})
}

func (s *Server) writeMRTRInputRequired(w http.ResponseWriter, r *http.Request, id any, state string, call *mrtrCall, q *mrtrQuestion) {
	call.mu.Lock()
	call.busy = false
	call.expires = time.Now().Add(mrtrStateTTL)
	call.mu.Unlock()
	mcpResult(w, id, s.mrtrInputRequired(r, state, q))
}
