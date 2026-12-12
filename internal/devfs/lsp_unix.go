//go:build unix

package devfs

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts the language server in its own process group, so
// the children it spawns (gopls' go list, tsserver) can be stopped with it.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
