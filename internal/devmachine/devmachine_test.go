package devmachine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rakunlabs/at/internal/service/container"
)

// startPair runs a Hub behind an httptest server and connects a real Agent
// sharing a temporary folder. It returns the computer's manager.
func startPair(t *testing.T) (*Hub, string) {
	t.Helper()
	hub := NewHub()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		up := websocket.Upgrader{}
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var hello Hello
		_ = json.Unmarshal(data, &hello)
		_ = hub.Serve(context.Background(), "m1", hello, NewWSConn(ws))
	}))
	t.Cleanup(srv.Close)
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	agent := &Agent{Server: srv.URL, Credential: "secret", Root: root, Version: "test"}
	go func() { _ = agent.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !hub.Online("m1") {
		if time.Now().After(deadline) {
			t.Fatal("agent did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return hub, root
}

func TestAgentRunsCommandsInTheSpaceFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	hub, root := startPair(t)
	m := hub.Manager("m1")
	cfg := container.Config{Enabled: true, Image: "proj", KeepAlive: true}
	ctx := context.Background()

	// The space folder is created on first use, under the shared folder.
	out, _, code, err := m.ExecArgs(ctx, "space", cfg, "/workspace", nil, "pwd")
	if err != nil || code != 0 {
		t.Fatalf("pwd: %v %d", err, code)
	}
	if want := filepath.Join(root, "proj"); strings.TrimSpace(out) != want {
		t.Fatalf("pwd = %q, want %q", out, want)
	}
	// /workspace paths in arguments, work dirs and env map onto the folder.
	if err := os.MkdirAll(filepath.Join(root, "proj", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, _, err = m.ExecArgs(ctx, "space", cfg, "/workspace/sub", map[string]string{"FILE": "/workspace/sub/x"}, "sh", "-c", `pwd; echo "$FILE"; exit 3`)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[0] != filepath.Join(root, "proj", "sub") || lines[1] != filepath.Join(root, "proj", "sub", "x") {
		t.Fatalf("mapped output = %q", out)
	}
	_, _, code, _ = m.ExecArgs(ctx, "space", cfg, "/workspace", nil, "sh", "-c", "exit 3")
	if code != 3 {
		t.Fatalf("exit code = %d", code)
	}
	// stdin reaches the command.
	out, _, _, err = m.ExecArgsInput(ctx, "space", cfg, "/workspace", nil, strings.NewReader("hello\n"), "cat")
	if err != nil || out != "hello\n" {
		t.Fatalf("stdin: %q %v", out, err)
	}
	// stderr is kept apart.
	_, errOut, _, _ := m.ExecArgs(ctx, "space", cfg, "/workspace", nil, "sh", "-c", "echo oops >&2")
	if strings.TrimSpace(errOut) != "oops" {
		t.Fatalf("stderr = %q", errOut)
	}
}

func TestAgentFileHelperStaysInsideTheSpace(t *testing.T) {
	hub, root := startPair(t)
	m := hub.Manager("m1")
	cfg := container.Config{Enabled: true, Image: "notes", KeepAlive: true}
	ctx := context.Background()
	// write → read through the embedded helper, with content on stdin.
	if _, _, code, err := m.ExecArgsInput(ctx, "s", cfg, "/workspace", nil, strings.NewReader("# hi\n"), HelperCommand, "write", "", "a.md", ""); err != nil || code != 0 {
		t.Fatalf("write: %v %d", err, code)
	}
	data, err := os.ReadFile(filepath.Join(root, "notes", "a.md"))
	if err != nil || string(data) != "# hi\n" {
		t.Fatalf("file on disk = %q %v", data, err)
	}
	out, _, code, err := m.ExecArgs(ctx, "s", cfg, "/workspace", nil, HelperCommand, "read", "", "a.md")
	if err != nil || code != 0 || !strings.Contains(out, `"content":"# hi\n"`) {
		t.Fatalf("read: %q %d %v", out, code, err)
	}
	// Escapes are refused (exit 3, a refusal) and nothing outside is touched.
	if err := os.WriteFile(filepath.Join(root, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, code, _ = m.ExecArgs(ctx, "s", cfg, "/workspace", nil, HelperCommand, "read", "", "../secret")
	if code != 3 || !strings.Contains(out, "error") {
		t.Fatalf("escape not refused: %q %d", out, code)
	}
	// A space root that tries to leave the shared folder is refused.
	bad := container.Config{Enabled: true, Image: "../etc", KeepAlive: true}
	if _, _, _, err := m.ExecArgs(ctx, "bad", bad, "/workspace", nil, "pwd"); err == nil {
		t.Fatal("root outside the shared folder accepted")
	}
}

func TestAgentTerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a PTY")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	t.Setenv("SHELL", "/bin/sh")
	hub, _ := startPair(t)
	m := hub.Manager("m1")
	cfg := container.Config{Enabled: true, Image: "", KeepAlive: true}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	term, err := m.AttachShell(ctx, "t", cfg, "/workspace", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close() //nolint:errcheck
	if err := term.Resize(100, 30); err != nil {
		t.Fatal(err)
	}
	if _, err := term.Write([]byte("echo at-$((40+2))\n")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	chunk := make([]byte, 4096)
	for !strings.Contains(buf.String(), "at-42") {
		n, err := term.Read(chunk)
		buf.Write(chunk[:n])
		if err != nil {
			t.Fatalf("terminal output %q: %v", buf.String(), err)
		}
	}
}

func TestOfflineComputer(t *testing.T) {
	hub := NewHub()
	m := hub.Manager("nobody")
	_, _, _, err := m.ExecArgs(context.Background(), "s", container.Config{Enabled: true, KeepAlive: true}, "/workspace", nil, "true")
	if err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("err = %v", err)
	}
}

func TestMapPath(t *testing.T) {
	root := filepath.FromSlash("/home/me/at-workspace/p")
	for in, want := range map[string]string{
		"/workspace":       root,
		"/workspace/a/b":   filepath.Join(root, "a", "b"),
		"/workspacex":      "/workspacex",
		"/tmp/at-shells/x": "/tmp/at-shells/x",
		"relative":         "relative",
	} {
		if got := MapPath(root, in); got != want {
			t.Errorf("MapPath(%q) = %q, want %q", in, got, want)
		}
	}
	if u, err := ConnectURL("https://at.example.com/base/"); err != nil || u != "wss://at.example.com/base/gateway/v1/developer-machines/connect" {
		t.Fatalf("ConnectURL = %q %v", u, err)
	}
	if _, err := ConnectURL("ftp://x"); err == nil {
		t.Fatal("ftp accepted")
	}
}

// TestAgentKillsAbandonedCommands: when AT gives up on a command (its
// context ends, e.g. the dev_bash timeout), the process on the computer and
// its children end too instead of running on unseen.
func TestAgentKillsAbandonedCommands(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	hub, root := startPair(t)
	m := hub.Manager("m1")
	cfg := container.Config{Enabled: true, Image: "", KeepAlive: true}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	marker := filepath.Join(root, "still-running")
	_, _, _, err := m.ExecArgs(ctx, "k", cfg, "/workspace", nil, "sh", "-c", "(sleep 2; touch '"+marker+"') & sleep 30")
	if err == nil {
		t.Fatal("abandoned command reported success")
	}
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command's child kept running after AT gave up on it")
	}
	// A missing work folder is an error, not silently created.
	if _, _, _, err := m.ExecArgs(context.Background(), "k", cfg, "/workspace/nope", nil, "pwd"); err == nil {
		t.Fatal("missing work folder accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "nope")); err == nil {
		t.Fatal("missing work folder was created")
	}
}
