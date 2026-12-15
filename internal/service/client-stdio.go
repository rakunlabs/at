package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"
)

// StdioMCPClient communicates with an MCP server over stdin/stdout of a subprocess.
type StdioMCPClient struct {
	cmd    *exec.Cmd
	stdin  interface{ Write([]byte) (int, error) }
	dec    *json.Decoder
	mu     sync.Mutex
	nextID int32

	// Process metadata for status reporting (StdioProcessManager).
	command   string
	args      []string
	env       map[string]string // configured env snapshot (resolved values)
	startedAt time.Time
	pid       int

	serverName   string
	instructions string
	capabilities MCPServerCapabilities
	// modern is set when the server speaks protocol 2026-07-28.
	modern bool

	// done is closed by the reaper goroutine once the subprocess has exited
	// and been waited on. This is what makes Alive() detect crashes: the
	// previous ProcessState check only flipped after an explicit Close(),
	// so a subprocess that died on its own kept being handed out.
	done    chan struct{}
	waitErr error
	// closer ends a process the client did not start (NewStreamMCPClient).
	closer func() error
}

// NewStdioMCPClient starts a subprocess and performs the MCP initialize handshake.
func NewStdioMCPClient(ctx context.Context, command string, args []string, env map[string]string) (*StdioMCPClient, error) {
	cmd := exec.CommandContext(ctx, command, args...)

	// Inherit parent env, then overlay custom env vars.
	if len(env) > 0 {
		cmd.Env = cmd.Environ()
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	// Discard stderr so the subprocess doesn't block.
	cmd.Stderr = nil

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start process %q: %w", command, err)
	}

	envCopy := make(map[string]string, len(env))
	for k, v := range env {
		envCopy[k] = v
	}
	c := &StdioMCPClient{
		cmd:       cmd,
		stdin:     stdinPipe,
		dec:       json.NewDecoder(stdoutPipe),
		nextID:    1,
		command:   command,
		args:      append([]string(nil), args...),
		env:       envCopy,
		startedAt: time.Now(),
		pid:       cmd.Process.Pid,
		done:      make(chan struct{}),
	}

	// Reap the subprocess as soon as it exits, whether or not anyone calls
	// Close(). Without this a self-crashed child stays a zombie and the
	// manager keeps handing out a dead client.
	go func() {
		c.waitErr = cmd.Wait()
		close(c.done)
	}()

	if err := c.initialize(ctx); err != nil {
		// Kill the process on init failure.
		_ = cmd.Process.Kill()
		<-c.done
		return nil, err
	}

	return c, nil
}

// NewStreamMCPClient speaks MCP stdio framing over streams that belong to a
// process started elsewhere — a command inside a Developer Space container or
// on a connected computer. done is closed when that process has ended, and
// closer ends it. The initialize handshake runs before it returns; on failure
// the process is closed.
func NewStreamMCPClient(ctx context.Context, name string, stdin io.Writer, stdout io.Reader, done <-chan struct{}, closer func() error) (*StdioMCPClient, error) {
	c := &StdioMCPClient{
		stdin:     stdin,
		dec:       json.NewDecoder(stdout),
		nextID:    1,
		command:   name,
		startedAt: time.Now(),
		done:      make(chan struct{}),
		closer:    closer,
	}
	go func() {
		<-done
		close(c.done)
	}()
	// A server that never answers must not hold the caller forever: the
	// decoder blocks on stdout, which only the process ending unblocks.
	initCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(initCtx, func() {
		if ctx.Err() != nil {
			_ = closer()
		}
	})
	err := c.initialize(initCtx)
	stop()
	cancel()
	if err != nil {
		_ = closer()
		return nil, err
	}
	return c, nil
}

func (c *StdioMCPClient) getNextID() int {
	return int(atomic.AddInt32(&c.nextID, 1) - 1)
}

// sendRequest writes a JSON-RPC request to stdin and reads one response from stdout.
func (c *StdioMCPClient) sendRequest(ctx context.Context, req MCPRequest) (*MCPResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A stream client cannot be interrupted mid-read except by ending its
	// process: a cancelled call (timeout, stopped turn) closes it, and the
	// next use starts a fresh one.
	if c.closer != nil {
		stop := context.AfterFunc(ctx, func() { _ = c.closer() })
		defer stop()
	}

	data, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	// JSON-RPC over stdio uses newline-delimited JSON.
	data = append(data, '\n')
	if _, err := c.stdin.Write(data); err != nil {
		return nil, fmt.Errorf("write to stdin: %w", err)
	}

	// Notifications don't expect a response.
	if req.ID == 0 {
		return &MCPResponse{}, nil
	}

	// Read responses, skipping any that don't match our request ID
	// (server notifications, log messages, or stale replies).
	for {
		var raw json.RawMessage
		if err := c.dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("read from stdout: %w", err)
		}
		var msg mcpServerMessage
		if json.Unmarshal(raw, &msg) == nil && msg.isNotification() {
			handleServerNotification(ctx, msg)
			continue
		}
		if json.Unmarshal(raw, &msg) == nil && msg.isRequest() {
			// The server asks us something (elicitation, ping) before it
			// answers; reply on stdin and keep waiting.
			reply := append(answerServerRequest(ctx, c.serverName, msg), '\n')
			if _, err := c.stdin.Write(reply); err != nil {
				return nil, fmt.Errorf("write to stdin: %w", err)
			}
			continue
		}
		var resp MCPResponse
		if json.Unmarshal(raw, &resp) != nil || resp.ID != req.ID {
			continue
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return &resp, nil
	}
}

func (c *StdioMCPClient) initialize(ctx context.Context) error {
	req := MCPRequest{
		Jsonrpc: "2.0",
		ID:      c.getNextID(),
		Method:  "initialize",
		Params: map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    mcpClientCapabilities(),
			"clientInfo": map[string]string{
				"name":    "go-stdio-mcp-client",
				"version": "1.0.0",
			},
		},
	}

	resp, err := c.sendRequest(ctx, req)
	if err != nil {
		// A modern-only server rejects initialize; it answers
		// server/discover instead.
		if shouldTryModern(err) {
			if result, ok := discoverModern(ctx, c.sendModern); ok {
				c.modern = true
				c.serverName = result.ServerInfo.Name
				c.instructions = result.Instructions
				c.capabilities = result.capabilities()
				slog.Info("MCP stdio connected (stateless)", "server_name", result.ServerInfo.Name, "server_version", result.ServerInfo.Version)
				return nil
			}
		}
		return fmt.Errorf("initialization failed: %w", err)
	}

	var initResult mcpInitResult
	if err := json.Unmarshal(resp.Result, &initResult); err != nil {
		return fmt.Errorf("parse init response: %w", err)
	}
	c.serverName = initResult.ServerInfo.Name
	c.instructions = initResult.Instructions
	c.capabilities = initResult.capabilities()

	slog.Info("MCP stdio initialized", "server_name", initResult.ServerInfo.Name, "server_version", initResult.ServerInfo.Version)

	// Send initialized notification (no id field per JSON-RPC 2.0 spec).
	notif, _ := json.Marshal(struct {
		Jsonrpc string `json:"jsonrpc"`
		Method  string `json:"method"`
	}{"2.0", "notifications/initialized"})
	notif = append(notif, '\n')
	_, _ = c.stdin.Write(notif)

	return nil
}

func (c *StdioMCPClient) sendModern(ctx context.Context, method string, params any) (json.RawMessage, error) {
	resp, err := c.sendRequest(ctx, MCPRequest{Jsonrpc: "2.0", ID: c.getNextID(), Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	return resp.Result, nil
}

// rpc sends one request in whichever era the server speaks.
func (c *StdioMCPClient) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.modern {
		return callModern(ctx, c.serverName, method, params, c.sendModern)
	}
	return c.sendModern(ctx, method, params)
}

func (c *StdioMCPClient) ListTools(ctx context.Context) ([]Tool, error) {
	raw, err := c.rpc(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}

	var result ListToolsResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("parse tools: %w", err)
	}

	return result.Tools, nil
}

func (c *StdioMCPClient) CallTool(ctx context.Context, name string, arguments map[string]any) (string, error) {
	return callToolWithURLElicitation(ctx, c.serverName, func() (string, error) { return c.callTool(ctx, name, arguments) })
}

func (c *StdioMCPClient) callTool(ctx context.Context, name string, arguments map[string]any) (string, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	raw, err := c.rpc(ctx, "tools/call", CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return "", err
	}

	var result CallToolResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("parse tool result: %w", err)
	}

	return toolResultText(ctx, result), nil
}

func (c *StdioMCPClient) Close() error {
	if c.closer != nil {
		// Not under mu: a request blocked on the stream holds it, and
		// closing the process is what unblocks that request.
		err := c.closer()
		<-c.done
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
		// The reaper goroutine owns cmd.Wait(); wait for it to finish so the
		// process is fully reaped before Close returns.
		<-c.done
	}
	return nil
}

// Alive returns true if the subprocess is still running. The reaper goroutine
// closes done as soon as the process exits, so this detects crashes too — not
// only processes that were explicitly Close()d.
func (c *StdioMCPClient) Alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// PID returns the subprocess PID.
func (c *StdioMCPClient) PID() int { return c.pid }

// StartedAt returns when the subprocess was started.
func (c *StdioMCPClient) StartedAt() time.Time { return c.startedAt }

// ExitError returns the wait error after the process exited, or nil while it
// is still running.
func (c *StdioMCPClient) ExitError() error {
	select {
	case <-c.done:
		return c.waitErr
	default:
		return nil
	}
}
