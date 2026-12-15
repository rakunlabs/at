//go:build !windows

package devmachine

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"
)

// prepareCommand puts a command in its own process group, so a timeout or a
// cancelled tool call ends everything it started (a build, a dev server).
func prepareCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { killCommand(cmd); return nil }
}

func killCommand(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if pgid, err := syscall.Getpgid(cmd.Process.Pid); err == nil {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return
	}
	_ = cmd.Process.Kill()
}

type ptyTerminal struct {
	f    *os.File
	cmd  *exec.Cmd
	once sync.Once
}

func (t *ptyTerminal) Read(p []byte) (int, error)  { return t.f.Read(p) }
func (t *ptyTerminal) Write(p []byte) (int, error) { return t.f.Write(p) }
func (t *ptyTerminal) Resize(cols, rows uint16) error {
	return pty.Setsize(t.f, &pty.Winsize{Cols: cols, Rows: rows})
}
func (t *ptyTerminal) Close() error {
	t.once.Do(func() {
		_ = t.f.Close()
		if t.cmd.Process != nil {
			_ = t.cmd.Process.Kill()
		}
		_ = t.cmd.Wait()
	})
	return nil
}

// startShell opens the person's login shell in a PTY.
func startShell(ctx context.Context, dir string, env []string, cols, rows uint16) (terminal, error) {
	shell := os.Getenv("SHELL")
	if shell == "" {
		if _, err := exec.LookPath("bash"); err == nil {
			shell = "bash"
		} else {
			shell = "sh"
		}
	}
	if cols < 2 || rows < 2 {
		cols, rows = 120, 30
	}
	cmd := exec.Command(shell, "-l")
	cmd.Dir = dir
	cmd.Env = append(env, "TERM=xterm-256color")
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		return startPipeShell(ctx, []string{shell, "-i"}, dir, env)
	}
	return &ptyTerminal{f: f, cmd: cmd}, nil
}
