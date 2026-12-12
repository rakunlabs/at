package devfs

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLSPPositionUsesSymbolsAndUTF16(t *testing.T) {
	lines := []string{"package main", "", `var ğx = "😀"; var name = ğx`}
	pos, err := lspPosition(lines, lspRequest{Path: "a.go", Line: 3, Symbol: "name"})
	if err != nil {
		t.Fatal(err)
	}
	// `var ğx = "😀"; var ` is 18 runes; the emoji takes two UTF-16 units.
	if pos["line"] != 2 || pos["character"] != 19 {
		t.Fatalf("got %v", pos)
	}
	// A whole-word match wins over an earlier substring ("x" inside "max").
	if col := findIdentifier("max(x, x2) + x", "x"); col != 4 {
		t.Fatalf("whole-word x at %d, want 4", col)
	}
	if col := findIdentifier("foobar", "bar"); col != 3 {
		t.Fatalf("substring fallback at %d, want 3", col)
	}
	if _, err := lspPosition(lines, lspRequest{Path: "a.go", Line: 3, Symbol: "missing"}); err == nil || !strings.Contains(err.Error(), "is not on line 3") {
		t.Fatalf("missing symbol: %v", err)
	}
	if _, err := lspPosition(lines, lspRequest{Path: "a.go", Line: 9, Symbol: "x"}); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("line out of range: %v", err)
	}
	if got := utf16ToRune(lines[2], 19); got != 18 {
		t.Fatalf("utf16ToRune = %d, want 18", got)
	}
}

func TestLSPRefusesClearly(t *testing.T) {
	workspace, _ := fixture(t)
	for _, tc := range []struct {
		req  string
		want string
	}{
		{`{"op":"rename","path":"src/main.go"}`, "unknown lsp operation"},
		{`{"op":"hover"}`, "path is required"},
		{`{"op":"hover","path":"../other/secret.txt"}`, "path escapes the project"},
		{`{"op":"hover","path":"src"}`, "not a file"},
		{`{"op":"diagnostics","path":"README.md"}`, "no language server is known for .md files"},
		{`{"op":"workspace_symbols"}`, "query is required"},
		{`not json`, "invalid lsp request"},
	} {
		code, out := runGo(t, workspace, tc.req, "lsp", "proj")
		if code != 3 || !strings.Contains(out["error"].(string), tc.want) {
			t.Errorf("%s: code %d, %v; want refusal containing %q", tc.req, code, out, tc.want)
		}
	}
}

func TestLSPReportsMissingServerWithInstallHint(t *testing.T) {
	workspace, _ := fixture(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GOPATH", t.TempDir())
	// rust-analyzer stands in for "a server nobody installed": gopls may sit
	// in one of the fixed directories (/root/go/bin) on a developer machine.
	if err := os.WriteFile(filepath.Join(workspace, "proj", "src", "lib.rs"), []byte("fn main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if lspLookPath("rust-analyzer", lspSearchDirs(filepath.Join(workspace, "proj"))) != "" {
		t.Skip("rust-analyzer is installed in a fixed location")
	}
	code, out := runGo(t, workspace, `{"op":"diagnostics","path":"src/lib.rs"}`, "lsp", "proj")
	if code != 3 || !strings.Contains(out["error"].(string), "rust-analyzer is not installed") || !strings.Contains(out["error"].(string), "rustup component add rust-analyzer") {
		t.Fatalf("code %d, %v", code, out)
	}
}

func TestLSPFormatsResults(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\nfunc Hello() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := &fsOp{root: root}
	uri := pathURI(filepath.Join(root, "a.go"))
	locs := json.RawMessage(`[{"targetUri":"` + uri + `","targetRange":{"start":{"line":2,"character":0}},"targetSelectionRange":{"start":{"line":2,"character":5}}},{"uri":"file:///usr/lib/go/src/fmt/print.go","range":{"start":{"line":9,"character":1}}}]`)
	got := o.formatLocations(locs, "references")
	if !strings.Contains(got, "2 references:") || !strings.Contains(got, "a.go:3:6: func Hello() {}") || !strings.Contains(got, "/usr/lib/go/src/fmt/print.go:10:2") {
		t.Fatalf("locations:\n%s", got)
	}
	if o.formatLocations(json.RawMessage(`null`), "definition") != "No definition found." {
		t.Fatal("empty definition")
	}
	diags := json.RawMessage(`[{"range":{"start":{"line":2,"character":5}},"severity":2,"message":"unused","source":"vet"},{"range":{"start":{"line":0,"character":0}},"severity":1,"code":"E1","message":"broken\nsecond line"}]`)
	got = o.formatDiagnostics("gopls", diags, "a.go")
	want := "gopls: 2 problems in a.go\na.go:1:1: error: broken\n    second line (E1)\na.go:3:6: warning: unused (vet)"
	if got != want {
		t.Fatalf("diagnostics:\n%s\nwant:\n%s", got, want)
	}
	if o.formatDiagnostics("gopls", json.RawMessage(`[]`), "a.go") != "gopls reports no problems in a.go." {
		t.Fatal("clean file")
	}
	hover := formatHover(json.RawMessage(`{"contents":{"kind":"markdown","value":"func Hello()"}}`))
	if hover != "func Hello()" || formatHover(json.RawMessage(`null`)) != "No hover information." {
		t.Fatalf("hover %q", hover)
	}
	if got := markedText(json.RawMessage(`[{"language":"go","value":"var x int"},"doc"]`)); got != "```go\nvar x int\n```\n\ndoc" {
		t.Fatalf("marked %q", got)
	}
	syms := json.RawMessage(`[{"name":"T","kind":23,"selectionRange":{"start":{"line":4}},"children":[{"name":"F","kind":8,"detail":"int","selectionRange":{"start":{"line":5}}}]}]`)
	if got := o.formatSymbols(syms, "a.go"); got != "struct T  (line 5)\n  field F int  (line 6)" {
		t.Fatalf("symbols %q", got)
	}
}

// TestLSPWithGopls runs the whole operation against a real gopls when one is
// installed: diagnostics, hover, definition, references and symbols.
func TestLSPWithGopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		if _, err := exec.LookPath(filepath.Join(os.Getenv("HOME"), "go", "bin", "gopls")); err != nil {
			t.Skip("gopls not installed")
		}
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go not on PATH")
	}
	workspace := t.TempDir()
	proj := filepath.Join(workspace, "demo")
	files := map[string]string{
		"go.mod":  "module demo\n\ngo 1.21\n",
		"main.go": "package main\n\nimport \"fmt\"\n\n// Greet says hello.\nfunc Greet(name string) string { return \"hi \" + name }\n\nfunc main() {\n\tfmt.Println(Greet(\"x\"))\n\tvar unused int\n}\n",
	}
	for name, content := range files {
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proj, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	call := func(req string) string {
		t.Helper()
		var stdout, stderr strings.Builder
		code := Run(workspace, []string{"lsp", "demo"}, strings.NewReader(req), &stdout, &stderr)
		var out map[string]any
		_ = json.Unmarshal([]byte(stdout.String()), &out)
		if code != 0 {
			t.Fatalf("%s: exit %d %v %s", req, code, out, stderr.String())
		}
		if out["server"] != "gopls" {
			t.Fatalf("server %v", out["server"])
		}
		return out["output"].(string)
	}
	if got := call(`{"op":"diagnostics","path":"main.go"}`); !strings.Contains(got, "main.go:10:6: error:") || !strings.Contains(got, "unused") {
		t.Fatalf("diagnostics:\n%s", got)
	}
	if got := call(`{"op":"hover","path":"main.go","line":9,"symbol":"Greet"}`); !strings.Contains(got, "func Greet(name string) string") || !strings.Contains(got, "Greet says hello") {
		t.Fatalf("hover:\n%s", got)
	}
	if got := call(`{"op":"definition","path":"main.go","line":9,"symbol":"Greet"}`); !strings.HasPrefix(got, "main.go:6:6: func Greet") {
		t.Fatalf("definition:\n%s", got)
	}
	if got := call(`{"op":"references","path":"main.go","line":6,"symbol":"Greet"}`); !strings.Contains(got, "2 references:") || !strings.Contains(got, "main.go:9:14:") {
		t.Fatalf("references:\n%s", got)
	}
	if got := call(`{"op":"symbols","path":"main.go"}`); !strings.Contains(got, "function Greet") || !strings.Contains(got, "function main") {
		t.Fatalf("symbols:\n%s", got)
	}
	if got := call(`{"op":"workspace_symbols","query":"Greet"}`); !strings.Contains(got, "main.go:6") {
		t.Fatalf("workspace symbols:\n%s", got)
	}
}
