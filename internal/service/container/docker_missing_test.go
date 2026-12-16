package container

import (
	"context"
	"errors"
	"testing"
)

func TestDockerDriverWithoutDockerCLI(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	d := newDockerDriver()

	caps := d.Capabilities()
	if !caps.Unavailable || caps.Notice == "" {
		t.Fatalf("capabilities = %+v, want unavailable with a notice", caps)
	}
	if _, err := d.Create(context.Background(), "scope", DefaultConfig()); !errors.Is(err, errDockerMissing) {
		t.Fatalf("create error = %v, want errDockerMissing", err)
	}
	if _, err := d.Exec(context.Background(), "handle", ExecRequest{Argv: []string{"true"}}); !errors.Is(err, errDockerMissing) {
		t.Fatalf("exec error = %v, want errDockerMissing", err)
	}
	if err := d.Purge(context.Background(), "scope"); err != nil {
		t.Fatalf("purge without docker = %v, want nil", err)
	}
}
