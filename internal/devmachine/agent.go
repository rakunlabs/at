package devmachine

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hashicorp/yamux"

	"github.com/rakunlabs/at/internal/devfs"
)

// Agent is the computer side of a connection: it shares one folder (Root)
// and runs what AT asks inside it, as the account that started the agent.
type Agent struct {
	// Server is AT's base URL, e.g. https://at.example.com.
	Server string
	// Credential authenticates the computer (from pairing).
	Credential string
	// Root is the absolute folder the computer shares. Spaces address
	// folders inside it; nothing outside it is reachable through the file
	// tools, and commands start inside it.
	Root    string
	Version string
	// InsecureSkipVerify accepts any TLS certificate from the server. Only
	// for self-signed test installations: the credential is then exposed to
	// anyone who can intercept the connection.
	InsecureSkipVerify bool
	// Logf reports connection state to the person running the agent.
	Logf func(format string, args ...any)
}

func (a *Agent) logf(format string, args ...any) {
	if a.Logf != nil {
		a.Logf(format, args...)
	}
}

// Hello describes this computer.
func (a *Agent) Hello() Hello {
	host, _ := os.Hostname()
	return Hello{Protocol: Protocol, OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host, AgentVersion: a.Version, DefaultRoot: a.Root}
}

// ConnectURL turns the server URL into the agent WebSocket endpoint.
func ConnectURL(server string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(server))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("server must be a URL such as https://at.example.com")
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("server URL must start with https:// or http://")
	}
	u.Path = strings.TrimSuffix(u.Path, "/") + "/gateway/v1/developer-machines/connect"
	u.RawQuery = ""
	return u.String(), nil
}

// ErrRevoked means the server no longer accepts this computer's credential.
var ErrRevoked = errors.New("this computer was removed or its credential replaced; pair it again from Developer Spaces → Computers")

// Run connects and serves until ctx ends, reconnecting with backoff after a
// network failure. It returns ErrRevoked when the server refuses the
// credential, since retrying cannot help then.
func (a *Agent) Run(ctx context.Context) error {
	backoff := time.Second
	for {
		started := time.Now()
		err := a.connectOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrRevoked) {
			return err
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		wait := backoff + time.Duration(rand.Int64N(int64(backoff/2)+1))
		a.logf("disconnected (%v); reconnecting in %s", err, wait.Round(time.Second))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

func (a *Agent) connectOnce(ctx context.Context) error {
	endpoint, err := ConnectURL(a.Server)
	if err != nil {
		return err
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+a.Credential)
	dialer := websocket.Dialer{HandshakeTimeout: 20 * time.Second, Proxy: http.ProxyFromEnvironment}
	if a.InsecureSkipVerify {
		dialer.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicit opt-in
	}
	ws, resp, err := dialer.DialContext(ctx, endpoint, header)
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return ErrRevoked
		}
		if resp != nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
		}
		return err
	}
	hello, _ := json.Marshal(a.Hello())
	if err := ws.WriteMessage(websocket.TextMessage, hello); err != nil {
		_ = ws.Close()
		return err
	}
	conn := NewWSConn(ws)
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.ConnectionWriteTimeout = 30 * time.Second
	cfg.LogOutput = io.Discard
	cfg.MaxStreamWindowSize = 1 << 20
	mux, err := yamux.Server(conn, cfg)
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer mux.Close() //nolint:errcheck
	a.logf("connected to %s; sharing %s", a.Server, a.Root)
	stop := context.AfterFunc(ctx, func() { _ = mux.Close() })
	defer stop()
	for {
		stream, err := mux.AcceptStream()
		if err != nil {
			return err
		}
		go a.serveStream(ctx, stream)
	}
}

func (a *Agent) serveStream(ctx context.Context, stream net.Conn) {
	defer stream.Close() //nolint:errcheck
	req, err := ReadRequest(stream)
	if err != nil {
		return
	}
	frames := NewFrameWriter(stream)
	switch req.Op {
	case OpInfo:
		data, _ := json.Marshal(a.Hello())
		_ = frames.Write(FrameInfo, data)
	case OpExec:
		a.serveExec(ctx, stream, frames, req)
	case OpAttach:
		a.serveAttach(ctx, stream, frames, req)
	default:
		_ = frames.Write(FrameError, []byte("unknown operation "+req.Op))
	}
}

// spaceRoot is the space's folder on this computer: Root joined with the
// request's relative root, which may not leave Root.
func (a *Agent) spaceRoot(rel string) (string, error) {
	// The server sends a cleaned relative path; refuse anything else rather
	// than resolving it (absolute paths, drive letters, parent segments).
	if strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\\:\x00") {
		return "", errors.New("space folder must stay inside the shared folder")
	}
	for _, part := range strings.Split(rel, "/") {
		if part == ".." {
			return "", errors.New("space folder must stay inside the shared folder")
		}
	}
	return filepath.Join(a.Root, filepath.FromSlash(rel)), nil
}

// MapPath turns a virtual /workspace path into a path on this computer.
// Anything else is returned unchanged.
func MapPath(spaceRoot, p string) string {
	if p == VirtualRoot {
		return spaceRoot
	}
	if rest, ok := strings.CutPrefix(p, VirtualRoot+"/"); ok {
		return filepath.Join(spaceRoot, filepath.FromSlash(rest))
	}
	return p
}

// mapArgs rewrites /workspace paths in argv and env values (git clone
// targets, FILE= for formatters, cd targets inside scripts).
func mapValue(spaceRoot, v string) string {
	// The dev_bash terminal state and background job logs live under /tmp
	// in a container; on a computer they go to its own temp folder (which
	// is also the right place on Windows and macOS).
	for _, dir := range []string{"/tmp/at-shells", "/tmp/at-jobs"} {
		if v == dir || strings.HasPrefix(v, dir+"/") {
			return filepath.Join(os.TempDir(), filepath.FromSlash(strings.TrimPrefix(v, "/tmp/")))
		}
	}
	if !strings.Contains(v, VirtualRoot) {
		return v
	}
	if v == VirtualRoot || strings.HasPrefix(v, VirtualRoot+"/") {
		return MapPath(spaceRoot, v)
	}
	return v
}

// stdinReader forwards stdin frames to a process and handles resize frames.
func readInput(stream io.Reader, stdin io.WriteCloser, resize func(cols, rows uint16)) {
	defer func() {
		if stdin != nil {
			_ = stdin.Close()
		}
	}()
	for {
		kind, payload, err := ReadFrame(stream)
		if err != nil {
			return
		}
		switch kind {
		case FrameStdin:
			if stdin != nil {
				if _, err := stdin.Write(payload); err != nil {
					return
				}
			}
		case FrameStdinEOF:
			if stdin != nil {
				_ = stdin.Close()
				stdin = nil
			}
		case FrameResize:
			if cols, rows, ok := ResizeSize(payload); ok && resize != nil {
				resize(cols, rows)
			}
		}
	}
}

func (a *Agent) serveExec(ctx context.Context, stream net.Conn, frames *FrameWriter, req Request) {
	if len(req.Argv) == 0 {
		_ = frames.Write(FrameError, []byte("command is required"))
		return
	}
	root, err := a.spaceRoot(req.Root)
	if err != nil {
		_ = frames.Write(FrameError, []byte(err.Error()))
		return
	}
	workDir := root
	if req.WorkDir != "" {
		workDir = MapPath(root, req.WorkDir)
	}
	stdout := StreamWriter{F: frames, Kind: FrameStdout}
	stderr := StreamWriter{F: frames, Kind: FrameStderr}

	// The file helper runs inside this process: no python3 or extra binary
	// is needed on the computer, and its containment check uses the space
	// folder as the workspace.
	if req.Argv[0] == HelperCommand || req.Argv[0] == "/usr/local/bin/at-devfs" {
		pr, pw := io.Pipe()
		go readInput(stream, pw, nil)
		code := devfs.Run(root, req.Argv[1:], pr, stdout, stderr)
		_ = pr.Close()
		_ = frames.Exit(code)
		return
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	argv := make([]string, len(req.Argv))
	for i, v := range req.Argv {
		argv[i] = mapValue(root, v)
	}
	// dev_bash and Git hooks speak POSIX sh. On Windows that needs Git for
	// Windows (sh.exe on PATH); say so instead of a bare "not found".
	if _, err := exec.LookPath(argv[0]); err != nil && runtime.GOOS == "windows" && (argv[0] == "sh" || argv[0] == "bash") {
		_ = frames.Write(FrameError, []byte("this Windows computer has no sh: install Git for Windows (it brings sh.exe and bash) and make sure it is on PATH, then restart `at machine connect`"))
		return
	}
	// The space folder itself is created on first use (a computer has no
	// volume that exists beforehand); a missing subfolder stays an error.
	if err := os.MkdirAll(root, 0o755); err != nil {
		_ = frames.Write(FrameError, []byte(err.Error()))
		return
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = workDir
	cmd.Env = a.environment(root, req.Env)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	prepareCommand(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = frames.Write(FrameError, []byte(err.Error()))
		return
	}
	if err := cmd.Start(); err != nil {
		_ = frames.Write(FrameError, []byte(err.Error()))
		return
	}
	go func() {
		readInput(stream, stdin, nil)
		// The stream closed: AT gave up on the command (timeout, cancelled
		// tool call, lost connection), so the command and everything it
		// started end too. After a normal exit this cancels nothing.
		cancel()
	}()
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			killCommand(cmd)
		}
	}()
	err = cmd.Wait()
	close(done)
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			if code < 0 {
				code = 137
			}
		} else {
			_ = frames.Write(FrameError, []byte(err.Error()))
			return
		}
	}
	_ = frames.Exit(code)
}

// environment is the agent's own environment plus the request's values,
// with /workspace paths mapped.
func (a *Agent) environment(root string, extra map[string]string) []string {
	// The agent's own AT_* variables never leak into commands; the request
	// sets the ones a command needs.
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AT_") {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		env = append(env, k+"="+mapValue(root, v))
	}
	env = append(env, "AT_SPACE_ROOT="+root)
	return env
}

func (a *Agent) serveAttach(ctx context.Context, stream net.Conn, frames *FrameWriter, req Request) {
	root, err := a.spaceRoot(req.Root)
	if err != nil {
		_ = frames.Write(FrameError, []byte(err.Error()))
		return
	}
	workDir := root
	if req.WorkDir != "" {
		workDir = MapPath(root, req.WorkDir)
	}
	if st, err := os.Stat(workDir); err != nil || !st.IsDir() {
		workDir = root
	}
	term, err := startShell(ctx, workDir, a.environment(root, nil), req.Cols, req.Rows)
	if err != nil {
		_ = frames.Write(FrameError, []byte("could not start a shell: "+err.Error()))
		return
	}
	defer term.Close() //nolint:errcheck
	var once sync.Once
	finish := func() { once.Do(func() { _ = term.Close() }) }
	go func() {
		readInput(stream, nopWriteCloser{term}, func(cols, rows uint16) { _ = term.Resize(cols, rows) })
		finish()
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := term.Read(buf)
		if n > 0 {
			if werr := frames.Write(FrameStdout, buf[:n]); werr != nil {
				finish()
				return
			}
		}
		if err != nil {
			_ = frames.Exit(0)
			return
		}
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// terminal is a local interactive shell.
type terminal interface {
	io.ReadWriteCloser
	Resize(cols, rows uint16) error
}

// pipeTerminal is the fallback for systems without a PTY: line based, but
// enough to run commands.
type pipeTerminal struct {
	cmd *exec.Cmd
	in  io.WriteCloser
	out io.Reader
}

func (p *pipeTerminal) Read(b []byte) (int, error) { return p.out.Read(b) }
func (p *pipeTerminal) Write(b []byte) (int, error) {
	return p.in.Write(bytes.ReplaceAll(b, []byte("\r"), []byte("\n")))
}
func (p *pipeTerminal) Resize(uint16, uint16) error { return nil }
func (p *pipeTerminal) Close() error {
	_ = p.in.Close()
	killCommand(p.cmd)
	_ = p.cmd.Wait()
	return nil
}

func startPipeShell(ctx context.Context, argv []string, dir string, env []string) (terminal, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	prepareCommand(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = cmd.Wait(); _ = pw.Close() }()
	return &pipeTerminal{cmd: cmd, in: in, out: pr}, nil
}

// LogToSlog adapts Logf to slog for tests and servers.
func LogToSlog(format string, args ...any) { slog.Info(fmt.Sprintf(format, args...)) }
