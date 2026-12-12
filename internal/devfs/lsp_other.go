//go:build !unix

package devfs

import "os/exec"

// The helper only runs in Linux containers; these keep other builds compiling.
func setProcessGroup(*exec.Cmd) {}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
