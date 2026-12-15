package container

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// localExecDriver runs commands on this machine, so StartProcess can be
// tested with real streams.
type localExecDriver struct{ *fakeDriver }

func (d *localExecDriver) Exec(ctx context.Context, _ string, req ExecRequest) (int, error) {
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = req.Stdin, req.Stdout, req.Stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return 0, err
}

func TestStartProcessStreamsAndCounts(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	m := NewWithDriver(&localExecDriver{newFakeDriver()})
	cfg := Config{Enabled: true, Image: "x"}
	proc, err := m.StartProcess(context.Background(), "s", cfg, "", nil, nil, "sh", "-c", "while read line; do echo got:$line; done")
	if err != nil {
		t.Fatal(err)
	}
	if m.ListContainers()["s"]["active"] != 1 {
		t.Fatalf("a running process must count as activity: %v", m.ListContainers())
	}
	if _, err := io.WriteString(proc.Stdin, "hello\n"); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(proc.Stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "got:hello" {
		t.Fatalf("line = %q %v", line, err)
	}
	done := make(chan struct{})
	go func() { _ = proc.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end the process")
	}
	if m.ListContainers()["s"]["active"] != 0 {
		t.Fatalf("activity not released: %v", m.ListContainers())
	}
	if _, err := m.StartProcess(context.Background(), "s", cfg, "/etc", nil, nil, "true"); err == nil {
		t.Fatal("work dir outside /workspace accepted")
	}
}
