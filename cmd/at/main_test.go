package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service/llm/openai"
)

func TestVersionRequested(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"-version"}, {"-v"}, {"version"}} {
		if !versionRequested(args) {
			t.Errorf("%v not taken as a version request", args)
		}
	}
	for _, args := range [][]string{nil, {}, {"auth", "recover"}, {"auth", "--version"}, {"--help"}} {
		if versionRequested(args) {
			t.Errorf("%v taken as a version request", args)
		}
	}
	if got := versionString(); !strings.HasPrefix(got, "at ") || !strings.Contains(got, "commit=") || !strings.Contains(got, "date=") {
		t.Fatalf("version line = %q", got)
	}
}

// TestVersionFlagDoesNotStartTheServer runs the real binary: --version
// prints one line and exits at once, without loading config or logging the
// "starting at" line.
func TestVersionFlagDoesNotStartTheServer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	bin := t.TempDir() + "/at"
	build := exec.Command("go", "build", "-ldflags", "-X main.version=9.9.9-test -X main.commit=abc1234 -X main.date=2026-01-01", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, "--version")
	// A config path that does not exist: a binary that tried to start would fail or log.
	cmd.Env = append(os.Environ(), "CONFIG_FILE=/nonexistent/at.yaml")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("--version failed: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "at 9.9.9-test commit=abc1234 date=2026-01-01" {
		t.Fatalf("--version printed %q", got)
	}
}

func TestNewProviderCreatesUnauthenticatedChatGPTCodexProvider(t *testing.T) {
	provider, err := newProvider(config.LLMConfig{
		Type:     "openai",
		AuthType: "chatgpt",
		Model:    "gpt-5.3-codex",
	})
	if err != nil {
		t.Fatalf("newProvider: %v", err)
	}
	if _, ok := provider.(*openai.CodexProvider); !ok {
		t.Fatalf("provider type = %T, want *openai.CodexProvider", provider)
	}
}
