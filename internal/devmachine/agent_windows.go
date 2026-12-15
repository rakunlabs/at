//go:build windows

package devmachine

import (
	"context"
	"os"
	"os/exec"
)

// prepareCommand: Windows has no process groups in os/exec; killing the
// process is the best effort.
func prepareCommand(cmd *exec.Cmd) {
	cmd.Cancel = func() error { killCommand(cmd); return nil }
}

func killCommand(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// startShell runs PowerShell (or cmd) without a PTY. Interactive programs
// that need a console do not work here yet; plain commands do.
func startShell(ctx context.Context, dir string, env []string, cols, rows uint16) (terminal, error) {
	if path, err := exec.LookPath("powershell.exe"); err == nil {
		return startPipeShell(ctx, []string{path, "-NoLogo", "-NoProfile"}, dir, env)
	}
	comspec := os.Getenv("ComSpec")
	if comspec == "" {
		comspec = "cmd.exe"
	}
	return startPipeShell(ctx, []string{comspec}, dir, env)
}
