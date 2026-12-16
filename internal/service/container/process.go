package container

import (
	"context"
	"fmt"
	"io"
	"sync"
)

// Process is a long-lived command inside a sandbox with its standard streams
// attached: a stdio MCP server, for example. Closing it ends the command;
// the sandbox keeps running.
type Process struct {
	Stdin  io.WriteCloser
	Stdout io.Reader
	done   chan struct{}
	cancel context.CancelFunc
	once   sync.Once
	err    error
	code   int
}

// Done is closed when the command has ended.
func (p *Process) Done() <-chan struct{} { return p.done }

// Wait returns the exit code once the command has ended.
func (p *Process) Wait() (int, error) {
	<-p.done
	return p.code, p.err
}

// Close ends the command and waits for it.
func (p *Process) Close() error {
	p.once.Do(func() {
		_ = p.Stdin.Close()
		p.cancel()
	})
	<-p.done
	return nil
}

// StartProcess starts argv in the scope's sandbox and returns its streams.
// stderr is written to stderr (which may be nil). The command counts as
// activity, so idle cleanup does not stop the sandbox under it, and it ends
// with ctx or Close. Stdout must be read, or the command blocks.
func (m *Manager) StartProcess(ctx context.Context, scopeID string, cfg Config, workDir string, env map[string]string, stderr io.Writer, argv ...string) (*Process, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, fmt.Errorf("command is required")
	}
	if workDir != "" && !insideWorkspace(workDir) {
		return nil, fmt.Errorf("work directory must stay inside /workspace")
	}
	useCtx, handle, finish, err := m.beginUse(ctx, scopeID, cfg)
	if err != nil {
		return nil, err
	}
	if handle == "" {
		finish()
		return nil, fmt.Errorf("container not enabled for scope %s", scopeID)
	}
	runCtx, cancel := context.WithCancel(useCtx)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	if stderr == nil {
		stderr = io.Discard
	}
	p := &Process{Stdin: inW, Stdout: outR, done: make(chan struct{}), cancel: cancel}
	go func() {
		// Closing the reader on cancel lets a driver's stdin copy end even
		// when the driver itself cannot interrupt it.
		go func() { <-runCtx.Done(); _ = inR.Close() }()
		code, err := m.Driver().Exec(runCtx, handle, ExecRequest{Argv: argv, Env: env, WorkDir: workDir, Stdin: inR, Stdout: outW, Stderr: stderr})
		p.code, p.err = code, err
		_ = outW.CloseWithError(io.EOF)
		_ = inR.Close()
		cancel()
		finish()
		close(p.done)
	}()
	return p, nil
}
