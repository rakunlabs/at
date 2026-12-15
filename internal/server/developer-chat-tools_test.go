package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
)

func TestDeveloperIgnoredList(t *testing.T) {
	raw := "dist/\x00internal/server/dist/index.html\x00bad\nname\x00../up\x00\x00at.db\x00"
	if got := developerIgnoredList(raw); got != "dist\ninternal/server/dist/index.html\nat.db\n" {
		t.Fatalf("list = %q", got)
	}
	big := strings.Repeat(strings.Repeat("x", 1000)+"\x00", 200)
	if got := developerIgnoredList(big); len(got) > developerIgnoredMaxBytes || !strings.HasSuffix(got, "x\n") {
		t.Fatalf("capped list: %d bytes", len(got))
	}
}

// TestDeveloperShellSession runs the session wrapper the way runDeveloperBash
// does: the working directory and exported variables carry over between
// calls with the same session, sessions are separate, and the command's exit
// code is kept.
func TestDeveloperShellSession(t *testing.T) {
	for _, shell := range []string{"bash", "sh"} {
		if _, err := exec.LookPath(shell); err != nil {
			continue
		}
		t.Run(shell, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "proj", "ui"), 0o755); err != nil {
				t.Fatal(err)
			}
			run := func(session, command string) (string, int) {
				cmd := exec.Command(shell, "-c", developerSessionScript)
				cmd.Dir = filepath.Join(root, "proj")
				cmd.Env = append(developerTestEnv(), "AT_USER_COMMAND="+command, "AT_SESSION="+session, "AT_SESSION_DIR="+filepath.Join(root, "shells"),
					// The real wrapper passes the whole script in a multi-line
					// AT_COMMAND; a line filter on `export -p` left its tail in
					// the saved file, and sourcing it made dash exit silently.
					"AT_COMMAND="+developerSessionScript)
				out, err := cmd.CombinedOutput()
				code := 0
				if exitErr, ok := err.(*exec.ExitError); ok {
					code = exitErr.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(out)), code
			}
			if _, code := run("a", "cd ui && export GREETING='hello world'"); code != 0 {
				t.Fatalf("first call: %d", code)
			}
			if out, _ := run("a", "pwd; echo \"$GREETING\""); !strings.HasSuffix(strings.Split(out, "\n")[0], "/proj/ui") || !strings.Contains(out, "hello world") {
				t.Fatalf("session did not keep cwd/env: %q", out)
			}
			if out, _ := run("b", "pwd; echo \"[$GREETING]\""); !strings.HasSuffix(strings.Split(out, "\n")[0], "/proj") || !strings.Contains(out, "[]") {
				t.Fatalf("sessions are not separate: %q", out)
			}
			if _, code := run("a", "cd .. && false"); code != 1 {
				t.Fatalf("exit code lost: %d", code)
			}
			if out, _ := run("a", "pwd"); !strings.HasSuffix(out, "/proj") {
				t.Fatalf("cwd after a failing command: %q", out)
			}
			// A multi-line value of the person's own survives too.
			run("a", "export MULTI='one\ntwo'")
			if out, code := run("a", "echo \"$MULTI\""); code != 0 || out != "one\ntwo" {
				t.Fatalf("multi-line variable: %q %d", out, code)
			}
		})
	}
	if !developerSessionNamePattern.MatchString("api") || developerSessionNamePattern.MatchString("../x") || developerSessionNamePattern.MatchString("") {
		t.Fatal("session name check")
	}
}

// TestDeveloperDefaultTerminal: without a session name every call of a
// conversation shares one terminal per project, the final directory is
// reported when it is not the project folder, reset starts over, and two
// conversations never share a terminal.
func TestDeveloperDefaultTerminal(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "proj", "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(root, "proj")
	run := func(ctx context.Context, args map[string]any) string {
		session, err := developerShellSession(args, "proj")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", developerSessionScript)
		cmd.Dir = projectDir
		env := append(developerTestEnv(), "AT_USER_COMMAND="+stringArg(args, "command"), "AT_SESSION="+session,
			"AT_SESSION_DIR="+filepath.Join(root, "shells", developerShellScope(ctx)), "AT_CWD_MARK="+developerCwdMark)
		if boolArg(args, "reset") {
			env = append(env, "AT_SESSION_RESET=1")
		}
		cmd.Env = env
		out, _ := cmd.CombinedOutput()
		text, cwd := developerSplitCwd(string(out))
		if cwd != "" && cwd != projectDir {
			text += "[cwd: " + cwd + "]"
		}
		return strings.TrimSpace(text)
	}
	one := contextWithSessionID(context.Background(), "conv-1")
	two := contextWithSessionID(context.Background(), "conv-2")
	if out := run(one, map[string]any{"command": "cd ui"}); !strings.HasSuffix(out, "/proj/ui]") {
		t.Fatalf("cwd note missing: %q", out)
	}
	if out := run(one, map[string]any{"command": "pwd"}); !strings.HasPrefix(out, filepath.Join(projectDir, "ui")) {
		t.Fatalf("default terminal did not keep cwd: %q", out)
	}
	if out := run(two, map[string]any{"command": "pwd"}); out != projectDir {
		t.Fatalf("conversations share a terminal: %q", out)
	}
	if out := run(one, map[string]any{"command": "pwd", "reset": true}); out != projectDir {
		t.Fatalf("reset did not start over: %q", out)
	}
	if developerShellScope(one) == developerShellScope(two) || developerShellScope(context.Background()) != "shared" {
		t.Fatal("shell scopes")
	}
	if a, _ := developerShellSession(map[string]any{}, "a"); a == "_default" {
		t.Fatal("project terminal")
	}
	if _, err := developerShellSession(map[string]any{"session": "../x"}, ""); err == nil {
		t.Fatal("invalid session accepted")
	}
}

// TestDeveloperShellPath runs the PATH prefix through sh: the per-user tool
// folders come first and the inherited PATH is kept.
func TestDeveloperShellPath(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	cmd := exec.Command("sh", "-c", developerShellPath+`printf %s "$PATH"`)
	cmd.Env = []string{"HOME=/home/dev", "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if want := "/home/dev/.local/bin:/home/dev/go/bin:/usr/local/go/bin:/home/dev/.cargo/bin:/usr/bin:/bin"; string(out) != want {
		t.Fatalf("PATH = %q, want %q", out, want)
	}
}

func TestDeveloperToolProject(t *testing.T) {
	tests := []struct {
		name     string
		args     map[string]any
		fallback string
		want     string
		bad      bool
	}{
		{name: "conversation project", args: map[string]any{}, fallback: "vault", want: "vault"},
		{name: "explicit wins", args: map[string]any{"project": "notes"}, fallback: "vault", want: "notes"},
		{name: "explicit empty is the space root", args: map[string]any{"project": ""}, fallback: "vault", want: ""},
		{name: "nested folder refused", args: map[string]any{"project": "a/b"}, bad: true},
		{name: "escape refused", args: map[string]any{"project": "../etc"}, bad: true},
		{name: "absolute refused", args: map[string]any{}, fallback: "/etc", bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := developerToolProject(tt.args, tt.fallback)
			if tt.bad {
				if err == nil {
					t.Fatalf("accepted %q", got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got %q %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestDeveloperToolDefinitions(t *testing.T) {
	seen := map[string]bool{}
	for _, tool := range developerToolDefs {
		if !strings.HasPrefix(tool.Name, "dev_") {
			t.Errorf("%s: Developer Space tools carry the dev_ prefix so they never shadow host built-ins", tool.Name)
		}
		if isKnownBuiltinTool(tool.Name) {
			t.Errorf("%s collides with a built-in tool", tool.Name)
		}
		if seen[tool.Name] {
			t.Errorf("duplicate %s", tool.Name)
		}
		seen[tool.Name] = true
		if tool.Description == "" || tool.InputSchema == nil {
			t.Errorf("%s has no description or schema", tool.Name)
		}
	}
	for name := range developerToolShell {
		if !seen[name] {
			t.Errorf("confirmation list names unknown tool %s", name)
		}
	}
	for name := range developerToolEdits {
		if !seen[name] {
			t.Errorf("edit list names unknown tool %s", name)
		}
	}
	if seen["dev_git_push"] {
		t.Error("pushing must stay a confirmed action on the Developer Spaces page")
	}
}

func TestDeveloperLSPTool(t *testing.T) {
	var lsp *service.Tool
	for i := range developerToolDefs {
		if developerToolDefs[i].Name == "dev_lsp" {
			lsp = &developerToolDefs[i]
		}
	}
	if lsp == nil {
		t.Fatal("dev_lsp is not offered")
	}
	// It only reads, so it runs without approval and in background runs.
	if developerToolShell["dev_lsp"] || developerToolEdits["dev_lsp"] {
		t.Fatal("dev_lsp must not ask for approval or count as an edit")
	}
	props, _ := lsp.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"op", "path", "line", "symbol", "query", "project"} {
		if props[key] == nil {
			t.Errorf("dev_lsp schema lacks %s", key)
		}
	}
	if req, _ := lsp.InputSchema["required"].([]string); len(req) != 1 || req[0] != "op" {
		t.Fatalf("required = %v", lsp.InputSchema["required"])
	}
	if !strings.Contains(developerToolsPrompt("x", true), "dev_lsp") {
		t.Fatal("the prompt should tell the model to check changes with dev_lsp")
	}
}

func TestDeveloperToolResultText(t *testing.T) {
	if got := developerToolResultText(developerToolResult{Error: "boom", Output: "partial"}); got != "Error: boom\npartial" {
		t.Fatalf("error text = %q", got)
	}
	if got := developerToolResultText(developerToolResult{}); got != "(no output)" {
		t.Fatalf("empty text = %q", got)
	}
}

func TestDeveloperToolCallRequiresAccount(t *testing.T) {
	s := &Server{}
	body := strings.NewReader(`{"name":"dev_projects","arguments":{}}`)
	w := httptest.NewRecorder()
	s.DeveloperToolCallAPI(w, httptest.NewRequest(http.MethodPost, "/api/v1/developer-space/tools/call", body))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no store: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	s.DeveloperToolCallAPI(w, httptest.NewRequest(http.MethodPost, "/api/v1/developer-space/tools/call", strings.NewReader(`{"name":"bash_execute"}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("host built-in accepted: %d %s", w.Code, w.Body.String())
	}
}

// TestDeveloperCommitUsesAccountIdentityInDocker exercises the knowledge-base
// flow against a real container: edit a file with the tools, see its diff, and
// commit it as the run's account when the repository names nobody.
func TestDeveloperCommitUsesAccountIdentityInDocker(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	const image = "alpine:3.22"
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skip("docker or " + image + " not available")
	}
	ctx := context.Background()
	s := &Server{containerManager: container.New()}
	h := &developerRuntimeHandle{
		manager: s.containerManager,
		space:   &service.DeveloperSpace{},
		scope:   "test-developer-commit",
		cfg:     container.Config{Enabled: true, Image: image, Network: true, KeepAlive: true, PersistentVolume: true, PidsLimit: 128, CapAdd: container.PackageManagerCapabilities},
	}
	t.Cleanup(func() { _ = s.containerManager.RemoveScope(context.Background(), h.scope) })
	if _, _, code, err := s.containerManager.ExecArgs(ctx, h.scope, h.cfg, "/workspace", nil, "sh", "-c",
		"apk add --no-cache -q git && mkdir -p /workspace/vault && cd /workspace/vault && git init -q && printf '# Notes\\n' > a.md && git add . && git -c user.name=seed -c user.email=seed@x commit -qm init"); err != nil || code != 0 {
		t.Skipf("cannot prepare the container (network?): code %d %v", code, err)
	}

	if _, err := s.developerEdit(ctx, h, "vault", map[string]any{"path": "a.md", "old_text": "# Notes", "new_text": "# Notes\n\nDecided: ship it."}); err != nil {
		t.Fatal(err)
	}
	diff, truncated := s.developerChangedDiff(ctx, h, "vault", []string{"a.md"})
	if truncated || !strings.Contains(diff, "+Decided: ship it.") {
		t.Fatalf("diff = %q", diff)
	}

	// The account identity is what developerCommitIdentity would return for a
	// bound run; it is injected only when the repository names nobody.
	env := map[string]string{"GIT_AUTHOR_NAME": "Ada Lovelace", "GIT_AUTHOR_EMAIL": "ada@example.com", "GIT_COMMITTER_NAME": "Ada Lovelace", "GIT_COMMITTER_EMAIL": "ada@example.com"}
	if out, stderr, code, err := s.containerManager.ExecArgs(ctx, h.scope, h.cfg, "/workspace/vault", env, "sh", "-c", "git add a.md && git commit -qm update && git log -1 --format='%an <%ae>'"); err != nil || code != 0 || strings.TrimSpace(out) != "Ada Lovelace <ada@example.com>" {
		t.Fatalf("commit author = %q %s %v", out, stderr, err)
	}
	if got := s.developerCommitIdentity(ctx, h, "/workspace/vault"); got != nil {
		// No account is bound in this test, so nothing can be claimed.
		t.Fatalf("identity without a bound account: %v", got)
	}
	raw, _ := json.Marshal(developerToolResult{Project: "vault", Changed: []string{"a.md"}, Diff: diff})
	if !strings.Contains(string(raw), `"changed":["a.md"]`) {
		t.Fatalf("result json = %s", raw)
	}
}

// dev_bash takes the model's own timeout with no ceiling: a 30-minute build
// must not be cut at an old 10-minute limit.
func TestDeveloperBashTimeoutHasNoCeiling(t *testing.T) {
	for _, tc := range []struct {
		arg  any
		want time.Duration
	}{
		{nil, developerBashDefaultTimeout},
		{float64(0), developerBashDefaultTimeout},
		{float64(-5), developerBashDefaultTimeout},
		{float64(30 * 60 * 1000), 30 * time.Minute},
		{float64(3 * 60 * 60 * 1000), 3 * time.Hour},
	} {
		if got := developerBashTimeout(map[string]any{"timeout": tc.arg}); got != tc.want {
			t.Errorf("timeout %v: got %s, want %s", tc.arg, got, tc.want)
		}
	}
	if got := developerBashTimeout(map[string]any{"timeout": float64(1e30)}); got < 24*time.Hour {
		t.Fatalf("a huge timeout must mean no practical limit, got %s", got)
	}
}

func TestDeveloperSplitCwd(t *testing.T) {
	m := developerCwdMark
	for _, tc := range []struct{ in, out, cwd string }{
		{"hello\n\n" + m + "/workspace/p/ui\n" + m + "root=\n", "hello\n", "/workspace/p/ui"},
		{"no newline\n" + m + "/workspace\n" + m + "root=\n", "no newline", "/workspace"},
		{"\n" + m + "/home/me/at-workspace/code/app\n" + m + "root=/home/me/at-workspace/code\n", "", "/workspace/app"},
		{"\n" + m + "/home/me/at-workspace/code\n" + m + "root=/home/me/at-workspace/code\n", "", "/workspace"},
		{"no report", "no report", ""},
		{m + "/fake printed by the command\nreal output\n\n" + m + "/workspace\n", m + "/fake printed by the command\nreal output\n", "/workspace"},
	} {
		out, cwd := developerSplitCwd(tc.in)
		if out != tc.out || cwd != tc.cwd {
			t.Errorf("developerSplitCwd(%q) = %q, %q; want %q, %q", tc.in, out, cwd, tc.out, tc.cwd)
		}
	}
}

// developerTestEnv is the test process's environment without AT_* values: a
// test run from inside a Developer Space inherits the dev_bash wrapper's own
// variables, which would otherwise leak into the scripts under test.
func developerTestEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AT_") {
			env = append(env, kv)
		}
	}
	return env
}
