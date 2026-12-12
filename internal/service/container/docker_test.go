package container

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDockerCreateRejectsFlagImages(t *testing.T) {
	d := newDockerDriver()
	for _, image := range []string{"--privileged", "debian 13", "debian\nx"} {
		if _, err := d.Create(context.Background(), "scope", Config{Enabled: true, Image: image}); err == nil || !strings.Contains(err.Error(), "invalid image") {
			t.Fatalf("image %q must be refused before docker runs, got %v", image, err)
		}
	}
}

func TestDockerCreateRejectsInvalidCapabilities(t *testing.T) {
	d := newDockerDriver()
	for _, capability := range []string{"ALL", "all", "", "SYS_ADMIN --privileged", "--privileged", "cap_chown"} {
		_, err := d.Create(context.Background(), "scope", Config{Enabled: true, Image: "debian:13.8-slim", CapAdd: []string{capability}})
		if err == nil || !strings.Contains(err.Error(), "invalid capability") {
			t.Fatalf("capability %q must be refused before docker runs, got %v", capability, err)
		}
	}
}

func TestDockerCreateRejectsDockerInsideWithoutVM(t *testing.T) {
	d := newDockerDriver()
	for _, cfg := range []Config{
		{Enabled: true, Image: "debian:13.8-slim", DockerInside: true},
		{Enabled: true, Image: "debian:13.8-slim", DockerInside: true, Runtime: "runc"},
		{Enabled: true, Image: "debian:13.8-slim", Runtime: "sysbox-runc --privileged"},
	} {
		if _, err := d.Create(context.Background(), "scope", cfg); err == nil {
			t.Fatalf("%+v must be refused before docker runs", cfg)
		}
	}
	if _, err := d.Create(context.Background(), "scope", Config{Enabled: true, Image: "debian:13.8-slim", Runtime: MissingVMRuntime}); err == nil || !strings.Contains(err.Error(), "Kata") {
		t.Fatalf("a missing VM runtime must name Kata, got %v", err)
	}
	if _, err := d.Create(context.Background(), "scope", Config{Enabled: true, Image: "debian:13.8-slim", Runtime: MissingSysboxRuntime}); err == nil || !strings.Contains(err.Error(), "Sysbox") {
		t.Fatalf("a missing Sysbox runtime must name Sysbox, got %v", err)
	}
}

func TestDockerInsideArgsKeepTheirVolume(t *testing.T) {
	kata := strings.Join(dockerInsideArgs("s", "io.containerd.kata.v2"), " ")
	for _, want := range []string{dockerEngineVolumeName("s") + ":/var/lib/docker", "--cgroupns private", "--cap-add SYS_ADMIN"} {
		if !strings.Contains(kata, want) {
			t.Fatalf("missing %q in %s", want, kata)
		}
	}
	// Sysbox scopes root to its user namespace itself; the Kata widening
	// (capabilities, unconfined profiles) must not be passed to it.
	sysbox := strings.Join(dockerInsideArgs("s", SysboxRuntime), " ")
	if !strings.Contains(sysbox, dockerEngineVolumeName("s")+":/var/lib/docker") || strings.Contains(sysbox, "--cap-add") || strings.Contains(sysbox, "unconfined") {
		t.Fatalf("sysbox docker-inside args: %s", sysbox)
	}
	for _, args := range []string{kata, sysbox} {
		if strings.Contains(args, "--privileged") {
			t.Fatal("docker inside must never use --privileged")
		}
	}
	if !IsIsolatingRuntime(SysboxRuntime) || !IsIsolatingRuntime("kata") || IsIsolatingRuntime("runc") || IsIsolatingRuntime(MissingSysboxRuntime) {
		t.Fatal("isolating runtime classification")
	}
}

func TestDockerConfigLabelTracksConfiguration(t *testing.T) {
	base := Config{Enabled: true, Image: "debian:13.8-slim", KeepAlive: true}
	changed := base
	changed.Memory = "8g"
	if first, again := dockerConfigLabel(base), dockerConfigLabel(base); first != again || first == dockerConfigLabel(changed) {
		t.Fatal("the config label must be stable and change with the configuration")
	}
}

func dockerTestShell(t *testing.T, m *Manager, scope string, cfg Config, script string) string {
	t.Helper()
	stdout, stderr, code, err := m.ExecArgs(context.Background(), scope, cfg, "", nil, "sh", "-c", script)
	if err != nil || code != 0 {
		t.Fatalf("%q failed: code=%d err=%v stderr=%s", script, code, err, stderr)
	}
	return stdout
}

// TestDockerStockImageSandbox runs against the host's Docker daemon with the
// network: a stock image must stay up, the user must be able to install
// packages with every capability dropped, and what they installed must
// survive a stop until the configuration changes. Skipped without Docker.
func TestDockerStockImageSandbox(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	if err := exec.Command("docker", "image", "inspect", "debian:13.8-slim").Run(); err != nil {
		t.Skip("docker or debian:13.8-slim not available")
	}
	ctx := context.Background()
	m := New()
	scope := "test-stock-image-sandbox"
	cfg := Config{Enabled: true, Image: "debian:13.8-slim", Network: true, KeepAlive: true, RetainWhenIdle: true, PersistentVolume: true, PidsLimit: 128, CapAdd: PackageManagerCapabilities}
	t.Cleanup(func() { _ = m.RemoveScope(context.Background(), scope) })

	// Nothing is installed by AT: the stock image has no git.
	if out := dockerTestShell(t, m, scope, cfg, "command -v git || echo absent"); !strings.Contains(out, "absent") {
		t.Fatalf("AT must not provision tools, found: %s", out)
	}
	dockerTestShell(t, m, scope, cfg, "echo kept > /workspace/file")
	// openssh-client's postinst runs `groupadd _ssh`, which needs the package
	// manager capabilities; git pulls it in as a recommendation.
	dockerTestShell(t, m, scope, cfg, "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends git openssh-client >/dev/null")

	term, err := m.AttachShell(ctx, scope, cfg, "/workspace", 80, 24)
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	if err := term.Resize(100, 30); err != nil {
		t.Fatalf("resize: %v", err)
	}
	if _, err := term.Write([]byte("echo at-$((40+2))\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	var seen strings.Builder
	buf := make([]byte, 4096)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(seen.String(), "at-42") {
		if time.Now().After(deadline) {
			t.Fatalf("shell output never arrived: %q", seen.String())
		}
		n, err := term.Read(buf)
		seen.Write(buf[:n])
		if err != nil {
			t.Fatalf("read: %v (output %q)", err, seen.String())
		}
	}
	_ = term.Close()

	// Stopping keeps the container, so the install survives.
	if err := m.StopContainer(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if out := dockerTestShell(t, m, scope, cfg, "command -v git; cat /workspace/file"); !strings.Contains(out, "/usr/bin/git") || !strings.Contains(out, "kept") {
		t.Fatalf("a stopped sandbox must resume with its installs and files: %s", out)
	}

	// A configuration change replaces the container; only /workspace remains.
	changed := cfg
	changed.PidsLimit = 129
	if out := dockerTestShell(t, m, scope, changed, "command -v git || echo absent; cat /workspace/file"); !strings.Contains(out, "absent") || !strings.Contains(out, "kept") {
		t.Fatalf("a reconfigured sandbox must start fresh but keep /workspace: %s", out)
	}
}
