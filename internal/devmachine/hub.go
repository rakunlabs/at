package devmachine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/rakunlabs/at/internal/service/container"
)

// ErrOffline is returned when a space's computer has no live connection.
var ErrOffline = errors.New("the computer is offline; start `at machine connect` on it")

// Session is one connected computer.
type Session struct {
	MachineID string
	Hello     Hello
	since     time.Time
	mux       *yamux.Session
	conn      net.Conn
	done      chan struct{}
}

func (s *Session) open(ctx context.Context) (net.Conn, error) {
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := s.mux.OpenStream()
		ch <- result{c, err}
	}()
	select {
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.c != nil {
				_ = r.c.Close()
			}
		}()
		return nil, ctx.Err()
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("computer connection: %w", r.err)
		}
		return r.c, nil
	}
}

// Hub tracks the computers connected to this AT process. A computer has at
// most one live session: a new connection replaces the old one (the agent
// reconnecting after a network change).
type Hub struct {
	mu       sync.RWMutex
	sessions map[string]*Session
	// managers keeps one container.Manager per computer, so the Manager's
	// bookkeeping (activity, busy scopes) works as for containers.
	managers map[string]*container.Manager
}

func NewHub() *Hub {
	return &Hub{sessions: map[string]*Session{}, managers: map[string]*container.Manager{}}
}

// Online reports whether a computer is connected.
func (h *Hub) Online(machineID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.sessions[machineID]
	return ok
}

// Session returns the live session of a computer.
func (h *Hub) Session(machineID string) (*Session, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	s, ok := h.sessions[machineID]
	return s, ok
}

// Manager returns the sandbox manager that runs work on a computer.
func (h *Hub) Manager(machineID string) *container.Manager {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m, ok := h.managers[machineID]; ok {
		return m
	}
	m := container.NewWithDriver(&Driver{hub: h, machineID: machineID})
	h.managers[machineID] = m
	return m
}

// Disconnect closes a computer's session, e.g. when it is removed.
func (h *Hub) Disconnect(machineID string) {
	h.mu.Lock()
	s := h.sessions[machineID]
	delete(h.sessions, machineID)
	h.mu.Unlock()
	if s != nil {
		_ = s.mux.Close()
	}
}

// Serve runs a connected agent until its connection ends. conn is the
// upgraded WebSocket wrapped by NewWSConn; hello was already read from it.
func (h *Hub) Serve(ctx context.Context, machineID string, hello Hello, conn net.Conn) error {
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = true
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.ConnectionWriteTimeout = 30 * time.Second
	cfg.LogOutput = io.Discard
	cfg.MaxStreamWindowSize = 1 << 20
	mux, err := yamux.Client(conn, cfg)
	if err != nil {
		return err
	}
	session := &Session{MachineID: machineID, Hello: hello, since: time.Now(), mux: mux, conn: conn, done: make(chan struct{})}
	h.mu.Lock()
	old := h.sessions[machineID]
	h.sessions[machineID] = session
	h.mu.Unlock()
	if old != nil {
		_ = old.mux.Close()
	}
	slog.Info("developer machine connected", "machine_id", machineID, "hostname", hello.Hostname, "os", hello.OS, "arch", hello.Arch, "agent", hello.AgentVersion)
	select {
	case <-mux.CloseChan():
	case <-ctx.Done():
		_ = mux.Close()
	}
	h.mu.Lock()
	if h.sessions[machineID] == session {
		delete(h.sessions, machineID)
	}
	h.mu.Unlock()
	close(session.done)
	slog.Info("developer machine disconnected", "machine_id", machineID)
	return nil
}

// Driver runs a space's work on a connected computer. It implements
// container.Driver, so the space code is the same for containers and
// computers. The handle is the space's root folder on the computer
// (relative to the shared folder), encoded by Create.
type Driver struct {
	hub       *Hub
	machineID string
}

var (
	_ container.Driver             = (*Driver)(nil)
	_ container.CapabilityProvider = (*Driver)(nil)
)

func (d *Driver) Name() string { return "machine" }

func (d *Driver) Capabilities() container.RuntimeCapabilities {
	return container.RuntimeCapabilities{Backend: "machine", PreservesRootOnStop: true, PersistentHome: true,
		Notice: "Commands run directly on your computer as the account that runs `at machine connect`."}
}

// handle encodes the root folder. A prefix keeps an empty root distinct from
// "no handle".
func handleFor(root string) string { return "root:" + root }

func rootOf(handle string) string { return strings.TrimPrefix(handle, "root:") }

func (d *Driver) session() (*Session, error) {
	s, ok := d.hub.Session(d.machineID)
	if !ok {
		return nil, ErrOffline
	}
	return s, nil
}

// Create checks the computer is connected and that the space's folder
// exists (it is created when missing).
func (d *Driver) Create(ctx context.Context, scope string, cfg container.Config) (string, error) {
	if _, err := d.session(); err != nil {
		return "", err
	}
	root := cfg.Image // the space's root folder travels in Image for machine spaces
	if root != "" {
		// "already exists" is a refusal (exit 3), which is fine here.
		if _, err := d.Exec(ctx, handleFor(""), container.ExecRequest{Argv: []string{HelperCommand, "create", "", "dir", root}, Stdout: io.Discard, Stderr: io.Discard}); err != nil {
			return "", err
		}
	}
	return handleFor(root), nil
}

func (d *Driver) Running(ctx context.Context, handle string) bool {
	_, err := d.session()
	return err == nil
}

// Exec runs one command on the computer.
func (d *Driver) Exec(ctx context.Context, handle string, req container.ExecRequest) (int, error) {
	s, err := d.session()
	if err != nil {
		return -1, err
	}
	stream, err := s.open(ctx)
	if err != nil {
		return -1, err
	}
	defer stream.Close() //nolint:errcheck
	stop := context.AfterFunc(ctx, func() { _ = stream.Close() })
	defer stop()
	if err := WriteRequest(stream, Request{Op: OpExec, Argv: req.Argv, Env: req.Env, WorkDir: req.WorkDir, Root: rootOf(handle)}); err != nil {
		return -1, err
	}
	frames := NewFrameWriter(stream)
	if req.Stdin != nil {
		go func() {
			buf := make([]byte, 64<<10)
			for {
				n, err := req.Stdin.Read(buf)
				if n > 0 && frames.Write(FrameStdin, buf[:n]) != nil {
					return
				}
				if err != nil {
					_ = frames.Write(FrameStdinEOF, nil)
					return
				}
			}
		}()
	} else {
		_ = frames.Write(FrameStdinEOF, nil)
	}
	stdout, stderr := req.Stdout, req.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	for {
		kind, payload, err := ReadFrame(stream)
		if err != nil {
			if ctx.Err() != nil {
				return -1, ctx.Err()
			}
			return -1, fmt.Errorf("computer stream: %w", err)
		}
		switch kind {
		case FrameStdout:
			_, _ = stdout.Write(payload)
		case FrameStderr:
			_, _ = stderr.Write(payload)
		case FrameExit:
			// A command killed because AT gave up on it is reported as
			// that, not as an ordinary exit status.
			if err := ctx.Err(); err != nil {
				return -1, err
			}
			return ExitCode(payload), nil
		case FrameError:
			return -1, errors.New(string(payload))
		}
	}
}

// Attach opens an interactive shell on the computer.
func (d *Driver) Attach(ctx context.Context, handle string, workDir string, cols, rows uint16) (container.Terminal, error) {
	s, err := d.session()
	if err != nil {
		return nil, err
	}
	stream, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	if err := WriteRequest(stream, Request{Op: OpAttach, WorkDir: workDir, Root: rootOf(handle), Cols: cols, Rows: rows}); err != nil {
		_ = stream.Close()
		return nil, err
	}
	t := &remoteTerminal{stream: stream, frames: NewFrameWriter(stream)}
	pr, pw := io.Pipe()
	t.out = pr
	go func() {
		for {
			kind, payload, err := ReadFrame(stream)
			if err != nil {
				_ = pw.CloseWithError(io.EOF)
				return
			}
			switch kind {
			case FrameStdout, FrameStderr:
				if _, err := pw.Write(payload); err != nil {
					return
				}
			case FrameExit:
				_ = pw.CloseWithError(io.EOF)
				return
			case FrameError:
				_, _ = pw.Write([]byte("\r\n" + string(payload) + "\r\n"))
				_ = pw.CloseWithError(io.EOF)
				return
			}
		}
	}()
	return t, nil
}

type remoteTerminal struct {
	stream net.Conn
	frames *FrameWriter
	out    *io.PipeReader
	once   sync.Once
}

func (t *remoteTerminal) Read(p []byte) (int, error) { return t.out.Read(p) }
func (t *remoteTerminal) Write(p []byte) (int, error) {
	if err := t.frames.Write(FrameStdin, p); err != nil {
		return 0, err
	}
	return len(p), nil
}
func (t *remoteTerminal) Resize(cols, rows uint16) error { return t.frames.Resize(cols, rows) }
func (t *remoteTerminal) Close() error {
	t.once.Do(func() { _ = t.stream.Close(); _ = t.out.Close() })
	return nil
}

// Remove, Stop and Purge never delete anything on a computer: the person's
// files are theirs. They only end the space's bookkeeping.
func (d *Driver) Remove(context.Context, string) error { return nil }
func (d *Driver) Stop(context.Context, string) error   { return nil }
func (d *Driver) Purge(context.Context, string) error  { return nil }

// Info asks the agent to describe itself again (OS, shared folder).
func (d *Driver) Info(ctx context.Context) (Hello, error) {
	s, err := d.session()
	if err != nil {
		return Hello{}, err
	}
	stream, err := s.open(ctx)
	if err != nil {
		return Hello{}, err
	}
	defer stream.Close() //nolint:errcheck
	if err := WriteRequest(stream, Request{Op: OpInfo}); err != nil {
		return Hello{}, err
	}
	kind, payload, err := ReadFrame(stream)
	if err != nil {
		return Hello{}, err
	}
	if kind != FrameInfo {
		return Hello{}, errors.New("unexpected answer from the computer")
	}
	var hello Hello
	err = json.Unmarshal(payload, &hello)
	return hello, err
}
