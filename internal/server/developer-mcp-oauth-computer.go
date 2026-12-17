package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
)

// Sign-in opened on the computer (RFC 8252 loopback).
//
// For a space on a connected computer, the person may choose to open the
// sign-in page in that computer's browser instead of this page. The helper
// (devfs "oauth-loopback") listens on the computer's 127.0.0.1, opens the
// browser and returns the authorization code; AT exchanges it through the
// space. Nothing reaches AT's own callback, so this works when neither this
// page nor AT can reach the authorization server — only the computer can.
//
// The ceremony state (verifier, client) stays in this process for the few
// minutes the sign-in takes: the helper's stream ends on this replica too,
// so there is nothing for another replica to complete.

const developerOAuthLoopbackTimeout = 10 * time.Minute

// developerOAuthLoopback is one running helper on the computer.
type developerOAuthLoopback struct {
	proc   *container.Process
	port   int
	lines  chan json.RawMessage
	mu     sync.Mutex
	closed bool
}

func (l *developerOAuthLoopback) redirectURI() string {
	return "http://127.0.0.1:" + strconv.Itoa(l.port) + "/callback"
}

func (l *developerOAuthLoopback) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return errors.New("sign-in ended")
	}
	_, err = l.proc.Stdin.Write(append(data, '\n'))
	return err
}

func (l *developerOAuthLoopback) close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	_ = l.proc.Close()
}

// startDeveloperOAuthLoopback starts the helper on the computer and waits
// for the port it listens on.
func (s *Server) startDeveloperOAuthLoopback(ctx context.Context, h *developerRuntimeHandle) (*developerOAuthLoopback, error) {
	command, argv, err := s.developerFSCommand(ctx, h, "oauth-loopback", "")
	if err != nil {
		return nil, err
	}
	var stderr developerTail
	// The helper outlives this request: it waits for the person.
	proc, err := h.manager.StartProcess(context.WithoutCancel(ctx), h.scope, h.cfg, "", nil, &stderr, append([]string{command}, argv...)...)
	if err != nil {
		return nil, fmt.Errorf("start the sign-in helper on the computer: %w", err)
	}
	l := &developerOAuthLoopback{proc: proc, lines: make(chan json.RawMessage, 8)}
	go func() {
		defer close(l.lines)
		scanner := bufio.NewScanner(proc.Stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 64<<10)
		for scanner.Scan() {
			l.lines <- json.RawMessage(append([]byte(nil), scanner.Bytes()...))
		}
		_, _ = io.Copy(io.Discard, proc.Stdout)
	}()
	// The setup line carries only the timeout; the state is sent with the
	// URL, once it exists (the helper checks it on the redirect).
	if err := l.send(map[string]any{"timeout_seconds": int(developerOAuthLoopbackTimeout.Seconds())}); err != nil {
		l.close()
		return nil, err
	}
	select {
	case line, ok := <-l.lines:
		var head struct {
			Port  int    `json:"port"`
			Error string `json:"error"`
		}
		if !ok || json.Unmarshal(line, &head) != nil || head.Port == 0 {
			l.close()
			message := head.Error
			if message == "" {
				message = strings.TrimSpace(stderr.String())
			}
			if strings.Contains(message, "unknown operation") || message == "" {
				message = "this computer's `at` is too old to open sign-ins; update it and run `at machine connect` again"
			}
			return nil, errors.New("the computer could not start the sign-in: " + message)
		}
		l.port = head.Port
		return l, nil
	case <-time.After(30 * time.Second):
		l.close()
		return nil, errors.New("the computer did not start the sign-in helper in time")
	case <-ctx.Done():
		l.close()
		return nil, ctx.Err()
	}
}

// open tells the helper which state to expect and asks the computer to open
// the authorization URL. It reports whether a browser was started.
func (l *developerOAuthLoopback) open(state, authorizeURL string) (bool, string) {
	if err := l.send(map[string]string{"state": state, "open": authorizeURL}); err != nil {
		return false, err.Error()
	}
	select {
	case line, ok := <-l.lines:
		if !ok {
			return false, "the sign-in helper ended"
		}
		var out struct {
			Opened bool   `json:"opened"`
			Error  string `json:"error"`
		}
		_ = json.Unmarshal(line, &out)
		return out.Opened, out.Error
	case <-time.After(15 * time.Second):
		return false, "the computer did not answer"
	}
}

// developerSignIn is a sign-in waiting on a computer, owned by one account.
type developerSignIn struct {
	id, userID, workspaceID string
	space, server           string
	loopback                *developerOAuthLoopback
	created                 time.Time

	mu      sync.Mutex
	status  string // waiting | signed_in | failed | cancelled
	message string
}

func (si *developerSignIn) set(status, message string) {
	si.mu.Lock()
	defer si.mu.Unlock()
	if si.status != "waiting" {
		return
	}
	si.status, si.message = status, message
}

func (si *developerSignIn) state() (string, string) {
	si.mu.Lock()
	defer si.mu.Unlock()
	return si.status, si.message
}

type developerSignIns struct {
	mu    sync.Mutex
	items map[string]*developerSignIn
}

func newDeveloperSignIns() *developerSignIns {
	return &developerSignIns{items: map[string]*developerSignIn{}}
}

func (d *developerSignIns) add(p service.AccessPrincipal, space, server string, l *developerOAuthLoopback) *developerSignIn {
	si := &developerSignIn{id: ulid.Make().String(), userID: p.UserID, workspaceID: p.WorkspaceID, space: space, server: server, loopback: l, created: time.Now(), status: "waiting"}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, old := range d.items {
		if time.Since(old.created) > developerOAuthLoopbackTimeout+5*time.Minute {
			delete(d.items, id)
		}
		// One waiting sign-in per account, space and server: a new one
		// replaces it.
		if old.userID == si.userID && old.space == space && old.server == server {
			old.set("cancelled", "replaced by a newer sign-in")
			old.loopback.close()
			delete(d.items, id)
		}
	}
	d.items[si.id] = si
	return si
}

func (d *developerSignIns) get(p service.AccessPrincipal, id string) *developerSignIn {
	d.mu.Lock()
	defer d.mu.Unlock()
	si := d.items[id]
	if si == nil || si.userID != p.UserID || si.workspaceID != p.WorkspaceID {
		return nil
	}
	return si
}

// finishDeveloperOAuthLoopback waits for the computer's redirect, exchanges
// the code through the space and saves the account.
func (s *Server) finishDeveloperOAuthLoopback(ctx context.Context, r *http.Request, si *developerSignIn, pending mcpOAuthPending, state string) {
	defer si.loopback.close()
	var result struct {
		Code  string `json:"code"`
		State string `json:"state"`
		Error string `json:"error"`
	}
	for line := range si.loopback.lines {
		if json.Unmarshal(line, &result) == nil && (result.Code != "" || result.Error != "") {
			break
		}
	}
	if result.Code == "" {
		message := "The sign-in on the computer was not completed"
		switch result.Error {
		case "":
		case "timeout":
			message = "The sign-in on the computer timed out"
		case "cancelled":
			message = "The sign-in was cancelled"
		default:
			message += " (" + mcpOAuthErrorCode(result.Error) + ")"
		}
		si.set("failed", message+".")
		return
	}
	if result.State != state {
		si.set("failed", "The sign-in returned an unexpected state.")
		return
	}
	req := r.Clone(ctx)
	tok, err := s.developerMCPExchange(req, pending, result.Code)
	if err != nil {
		slog.Warn("MCP OAuth code exchange on a computer failed", "provider", pending.Provider, "error", err)
		si.set("failed", "The authorization server did not accept the code.")
		return
	}
	scopes := pending.Scopes
	if tok.Scope != "" {
		scopes = strings.Fields(tok.Scope)
	}
	cred := &service.MCPOAuthCredential{
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresAt: tok.ExpiresAt(time.Now()),
		ClientID: pending.ClientID, ClientSecret: pending.ClientSecret, Issuer: pending.Issuer,
		TokenEndpoint: pending.TokenEndpoint, Resource: pending.Resource, Scopes: scopes, MCPURL: pending.MCPURL,
	}
	if _, err := s.saveMCPOAuthConnection(req, pending, cred); err != nil {
		slog.Warn("MCP OAuth connection save failed", "provider", pending.Provider, "error", err)
		si.set("failed", "The account was authorized but could not be saved.")
		return
	}
	s.developerMCP.closeOne(pending.DeveloperSpace + "\x00" + pending.DeveloperServer)
	si.set("signed_in", "Signed in.")
}

// DeveloperMCPSignInAPI handles GET (status) and DELETE (cancel)
// /api/v1/developer-space/mcp-servers/oauth/sign-ins/{id}.
func (s *Server) DeveloperMCPSignInAPI(w http.ResponseWriter, r *http.Request) {
	principal, ok := service.AccessPrincipalFromContext(r.Context())
	if !ok {
		httpResponse(w, "not signed in", http.StatusForbidden)
		return
	}
	si := s.developerSignIns.get(principal, r.PathValue("id"))
	if si == nil {
		httpResponse(w, "no such sign-in", http.StatusNotFound)
		return
	}
	if r.Method == http.MethodDelete {
		si.set("cancelled", "Cancelled.")
		si.loopback.close()
	}
	status, message := si.state()
	httpResponseJSON(w, map[string]string{"status": status, "message": message, "server": si.server}, http.StatusOK)
}
