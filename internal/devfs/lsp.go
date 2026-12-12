package devfs

// The lsp operation: ask a language server installed in the space about one
// file or the project. It exists only in the Go helper (the python3 fallback
// answers "unknown operation"), because a language server is a long-lived
// child process speaking JSON-RPC, which the fallback has no reason to carry.
//
// Each call is self-contained: the helper finds the server for the file's
// language, starts it in the project root, initializes it, opens the file,
// asks one question, shuts it down and prints the answer as text a model can
// read. Nothing keeps running afterwards. Starting a server per call costs a
// few seconds for large projects; in return there is no state to leak, no
// process to supervise and nothing to restart when the space does.
//
// stdin carries one JSON request (lspRequest). Positions are what the model
// sees in dev_read_file: 1-based lines, and an identifier named on that line
// (or a 1-based column), converted here to the protocol's 0-based UTF-16
// offsets. Problems the model can act on (no server installed, symbol not on
// the line, server still loading) are refusals and reach it verbatim.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	lspDefaultTimeout = 60 * time.Second
	lspMaxTimeout     = 5 * time.Minute
	// lspQuiet is how long diagnostics must stay unchanged before they count
	// as final: servers often publish a quick pass and then a full one.
	lspQuiet       = time.Second
	lspMaxResults  = 200
	lspMaxSymbols  = 500
	lspMaxHover    = 8000
	lspMaxFileSize = 4 * 1024 * 1024
)

type lspRequest struct {
	// Op is diagnostics, definition, references, implementation, hover,
	// symbols or workspace_symbols.
	Op     string `json:"op"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Symbol string `json:"symbol"`
	Query  string `json:"query"`
	// TimeoutMS bounds the whole call, including the server's start.
	TimeoutMS int `json:"timeout_ms"`
}

type lspSpec struct {
	name string
	// exts are matched against the file's lower-cased extension.
	exts []string
	// candidates are tried in order; the first whose program exists wins.
	candidates []lspCandidate
	install    string
	// markers pick the server for workspace_symbols when no path is given.
	markers []string
}

type lspCandidate struct {
	argv []string
	// usable, when set, rejects a program that exists but cannot serve, such
	// as a TypeScript 5 tsc that has no --lsp mode.
	usable func(path string) bool
}

func cands(argvs ...[]string) []lspCandidate {
	out := make([]lspCandidate, len(argvs))
	for i, a := range argvs {
		out[i] = lspCandidate{argv: a}
	}
	return out
}

// tscHasLSP reports whether a tsc is TypeScript 7 or later, whose native
// compiler serves LSP itself (`tsc --lsp --stdio`). Earlier versions are
// JavaScript tsc without that mode.
func tscHasLSP(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	for _, pkg := range []string{
		filepath.Join(filepath.Dir(real), "..", "package.json"),                                      // typescript/bin/tsc (also via node_modules/.bin)
		filepath.Join(filepath.Dir(path), "..", "typescript", "package.json"),                        // node_modules/.bin/tsc as a copy
		filepath.Join(filepath.Dir(path), "..", "lib", "node_modules", "typescript", "package.json"), // npm -g prefix/bin/tsc
	} {
		data, err := os.ReadFile(pkg)
		if err != nil {
			continue
		}
		var p struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &p) != nil || p.Name != "typescript" {
			continue
		}
		major, _, _ := strings.Cut(p.Version, ".")
		n, err := strconv.Atoi(major)
		return err == nil && n >= 7
	}
	return false
}

var lspSpecs = []lspSpec{
	{name: "gopls", exts: []string{".go"}, candidates: cands([]string{"gopls"}),
		install: "go install golang.org/x/tools/gopls@latest", markers: []string{"go.mod", "go.work"}},
	{name: "typescript", exts: []string{".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs"},
		// TypeScript 7's native tsc serves LSP itself; typescript-language-server
		// covers TypeScript 5 (it needs that version's tsserver.js).
		candidates: []lspCandidate{
			{argv: []string{"tsc", "--lsp", "--stdio"}, usable: tscHasLSP},
			{argv: []string{"typescript-language-server", "--stdio"}},
		},
		install: "npm install -g typescript@latest (TypeScript 7 serves LSP itself), or npm install -g typescript-language-server typescript@5", markers: []string{"tsconfig.json", "jsconfig.json", "package.json"}},
	{name: "svelte-language-server", exts: []string{".svelte"}, candidates: cands([]string{"svelteserver", "--stdio"}),
		install: "npm install -g svelte-language-server"},
	{name: "pyright", exts: []string{".py", ".pyi"},
		candidates: cands([]string{"pyright-langserver", "--stdio"}, []string{"basedpyright-langserver", "--stdio"}, []string{"pylsp"}),
		install:    "npm install -g pyright (or pip install python-lsp-server)", markers: []string{"pyproject.toml", "setup.py", "requirements.txt"}},
	{name: "rust-analyzer", exts: []string{".rs"}, candidates: cands([]string{"rust-analyzer"}),
		install: "rustup component add rust-analyzer", markers: []string{"Cargo.toml"}},
	{name: "clangd", exts: []string{".c", ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp", ".hxx"}, candidates: cands([]string{"clangd"}),
		install: "apt-get install clangd", markers: []string{"compile_commands.json", "CMakeLists.txt"}},
	{name: "bash-language-server", exts: []string{".sh", ".bash"}, candidates: cands([]string{"bash-language-server", "start"}),
		install: "npm install -g bash-language-server"},
}

var lspLanguageIDs = map[string]string{
	".go": "go", ".ts": "typescript", ".mts": "typescript", ".cts": "typescript", ".tsx": "typescriptreact",
	".js": "javascript", ".mjs": "javascript", ".cjs": "javascript", ".jsx": "javascriptreact",
	".svelte": "svelte", ".py": "python", ".pyi": "python", ".rs": "rust",
	".c": "c", ".h": "c", ".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp", ".hh": "cpp", ".hpp": "cpp", ".hxx": "cpp",
	".sh": "shellscript", ".bash": "shellscript",
}

func (o *fsOp) lsp(stdin io.Reader) (any, error) {
	var req lspRequest
	if err := json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&req); err != nil {
		return nil, refuse("invalid lsp request")
	}
	switch req.Op {
	case "diagnostics", "definition", "references", "implementation", "hover", "symbols", "workspace_symbols":
	default:
		return nil, refuse("unknown lsp operation " + strconv.Quote(req.Op) + "; use diagnostics, definition, references, implementation, hover, symbols or workspace_symbols")
	}
	file := ""
	if strings.TrimSpace(req.Path) != "" {
		var err error
		if file, err = o.resolve(req.Path, true, false); err != nil {
			return nil, err
		}
		if !isFile(file) {
			return nil, refuse("not a file: " + req.Path)
		}
	} else if req.Op != "workspace_symbols" {
		return nil, refuse("path is required for " + req.Op)
	}
	if req.Op == "workspace_symbols" && strings.TrimSpace(req.Query) == "" {
		return nil, refuse("query is required for workspace_symbols")
	}

	spec, argv, env, err := pickLSPServer(o.root, file)
	if err != nil {
		return nil, err
	}
	timeout := lspDefaultTimeout
	if req.TimeoutMS > 0 {
		timeout = min(time.Duration(req.TimeoutMS)*time.Millisecond, lspMaxTimeout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	c, err := startLSP(ctx, spec.name, argv, env, o.root)
	if err != nil {
		return nil, err
	}
	defer c.close()
	out, err := o.lspAsk(ctx, c, req, file)
	if err != nil {
		if ctx.Err() != nil && !isRefusal(err) {
			return nil, refuse(fmt.Sprintf("%s did not answer within %s; it may still be loading the project. Try again, or use the project's compiler or linter through dev_bash", spec.name, timeout))
		}
		return nil, err
	}
	return map[string]any{"server": spec.name, "output": out}, nil
}

func isRefusal(err error) bool {
	var r *refusal
	return errors.As(err, &r)
}

// ─── Finding a server ───

// lspSearchDirs are where language servers are commonly installed, beyond
// PATH: exec'd processes in a container often get a minimal PATH without
// ~/go/bin or the project's node_modules/.bin.
func lspSearchDirs(root string) []string {
	home := os.Getenv("HOME")
	if home == "" {
		home = "/root"
	}
	dirs := []string{filepath.Join(root, "node_modules", ".bin")}
	dirs = append(dirs, filepath.SplitList(os.Getenv("PATH"))...)
	if gopath := os.Getenv("GOPATH"); gopath != "" {
		dirs = append(dirs, filepath.Join(gopath, "bin"))
	}
	dirs = append(dirs, filepath.Join(home, "go", "bin"), "/usr/local/go/bin", "/root/go/bin",
		filepath.Join(home, ".local", "bin"), filepath.Join(home, ".cargo", "bin"), "/usr/local/bin", "/usr/bin", "/bin")
	seen := map[string]bool{}
	out := dirs[:0]
	for _, d := range dirs {
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func lspLookPath(name string, dirs []string) string {
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// pickLSPServer returns the server for file (or, without one, for the
// project's markers) with its resolved argv and environment.
func pickLSPServer(root, file string) (lspSpec, []string, []string, error) {
	var spec *lspSpec
	if file != "" {
		ext := strings.ToLower(filepath.Ext(file))
		for i := range lspSpecs {
			for _, e := range lspSpecs[i].exts {
				if e == ext {
					spec = &lspSpecs[i]
				}
			}
		}
		if spec == nil {
			return lspSpec{}, nil, nil, refuse(fmt.Sprintf("no language server is known for %s files; use the project's compiler or linter through dev_bash", ext))
		}
	} else {
		for i := range lspSpecs {
			for _, m := range lspSpecs[i].markers {
				if spec == nil && exists(filepath.Join(root, m)) {
					spec = &lspSpecs[i]
				}
			}
		}
		if spec == nil {
			return lspSpec{}, nil, nil, refuse("cannot tell the project's language; pass path of any source file to choose the language server")
		}
	}
	dirs := lspSearchDirs(root)
	for _, cand := range spec.candidates {
		if p := lspLookPath(cand.argv[0], dirs); p != "" && (cand.usable == nil || cand.usable(p)) {
			env := append(os.Environ(), "PATH="+strings.Join(dirs, string(os.PathListSeparator)))
			return *spec, append([]string{p}, cand.argv[1:]...), env, nil
		}
	}
	return lspSpec{}, nil, nil, refuse(fmt.Sprintf("%s is not installed in this Developer Space. Install it with `%s` (dev_bash), or use the project's compiler or linter instead", spec.name, spec.install))
}

// ─── JSON-RPC client ───

type lspMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type lspClient struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr *tailBuffer
	root   string

	wmu sync.Mutex

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan lspMessage
	// diags holds the latest published diagnostics per URI and when they came.
	diags   map[string]json.RawMessage
	diagsAt map[string]time.Time

	done    chan struct{}
	readErr error

	// pullDiagnostics is set when the server answers textDocument/diagnostic
	// (LSP 3.17 pull diagnostics) instead of, or besides, publishing them.
	pullDiagnostics bool
}

func startLSP(ctx context.Context, name string, argv, env []string, root string) (*lspClient, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = root
	cmd.Env = env
	setProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	c := &lspClient{
		name: name, cmd: cmd, stdin: stdin, stderr: &tailBuffer{max: 4096}, root: root,
		pending: map[int64]chan lspMessage{}, diags: map[string]json.RawMessage{}, diagsAt: map[string]time.Time{},
		done: make(chan struct{}),
	}
	cmd.Stderr = c.stderr
	if err := cmd.Start(); err != nil {
		return nil, refuse(fmt.Sprintf("could not start %s: %v", name, err))
	}
	go c.read(bufio.NewReaderSize(stdout, 64<<10))

	rootURI := pathURI(root)
	initResult, err := c.call(ctx, "initialize", map[string]any{
		"processId":        os.Getpid(),
		"rootUri":          rootURI,
		"rootPath":         root,
		"workspaceFolders": []map[string]any{{"uri": rootURI, "name": filepath.Base(root)}},
		"capabilities": map[string]any{
			"general": map[string]any{"positionEncodings": []string{"utf-16"}},
			"workspace": map[string]any{
				"workspaceFolders": true, "configuration": true, "symbol": map[string]any{},
			},
			"textDocument": map[string]any{
				"synchronization":    map[string]any{"didSave": true},
				"hover":              map[string]any{"contentFormat": []string{"markdown", "plaintext"}},
				"definition":         map[string]any{"linkSupport": true},
				"implementation":     map[string]any{"linkSupport": true},
				"references":         map[string]any{},
				"documentSymbol":     map[string]any{"hierarchicalDocumentSymbolSupport": true},
				"publishDiagnostics": map[string]any{"relatedInformation": false},
				"diagnostic":         map[string]any{"dynamicRegistration": false},
			},
		},
	})
	if err != nil {
		c.close()
		return nil, err
	}
	var init struct {
		Capabilities struct {
			DiagnosticProvider json.RawMessage `json:"diagnosticProvider"`
		} `json:"capabilities"`
	}
	if json.Unmarshal(initResult, &init) == nil {
		dp := strings.TrimSpace(string(init.Capabilities.DiagnosticProvider))
		c.pullDiagnostics = dp != "" && dp != "null" && dp != "false"
	}
	if err := c.notify("initialized", map[string]any{}); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *lspClient) read(r *bufio.Reader) {
	defer close(c.done)
	for {
		body, err := readLSPFrame(r)
		if err != nil {
			c.readErr = err
			return
		}
		var msg lspMessage
		if json.Unmarshal(body, &msg) != nil {
			continue
		}
		switch {
		case msg.Method != "" && len(msg.ID) > 0:
			c.answerServerRequest(msg)
		case msg.Method == "textDocument/publishDiagnostics":
			var p struct {
				URI         string          `json:"uri"`
				Diagnostics json.RawMessage `json:"diagnostics"`
			}
			if json.Unmarshal(msg.Params, &p) == nil {
				c.mu.Lock()
				c.diags[p.URI], c.diagsAt[p.URI] = p.Diagnostics, time.Now()
				c.mu.Unlock()
			}
		case msg.Method == "" && len(msg.ID) > 0:
			id, err := strconv.ParseInt(string(msg.ID), 10, 64)
			if err != nil {
				continue
			}
			c.mu.Lock()
			ch := c.pending[id]
			delete(c.pending, id)
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
		}
	}
}

// answerServerRequest replies to requests a server sends the client. Servers
// block on some of them (gopls waits for workspace/configuration), so each
// gets the neutral answer: defaults for configuration, null otherwise.
func (c *lspClient) answerServerRequest(msg lspMessage) {
	var result any
	switch msg.Method {
	case "workspace/configuration":
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(msg.Params, &p)
		result = make([]any, len(p.Items))
	case "workspace/workspaceFolders":
		result = []map[string]any{{"uri": pathURI(c.root), "name": filepath.Base(c.root)}}
	}
	_ = c.write(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
}

func readLSPFrame(r *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if length < 0 {
				continue // tolerate stray blank lines before a header
			}
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			if length, err = strconv.Atoi(strings.TrimSpace(value)); err != nil || length < 0 || length > 64<<20 {
				return nil, fmt.Errorf("invalid Content-Length %q", value)
			}
		}
	}
	body := make([]byte, length)
	_, err := io.ReadFull(r, body)
	return body, err
}

func (c *lspClient) write(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if _, err := fmt.Fprintf(c.stdin, "Content-Length: %d\r\n\r\n", len(data)); err != nil {
		return err
	}
	_, err = c.stdin.Write(data)
	return err
}

func (c *lspClient) notify(method string, params any) error {
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *lspClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan lspMessage, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return nil, c.died(err)
	}
	select {
	case msg := <-ch:
		if msg.Error != nil {
			return nil, refuse(fmt.Sprintf("%s: %s", c.name, msg.Error.Message))
		}
		return msg.Result, nil
	case <-c.done:
		return nil, c.died(c.readErr)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// died explains a server that exited, with the end of what it wrote.
func (c *lspClient) died(err error) error {
	msg := fmt.Sprintf("%s stopped unexpectedly", c.name)
	if tail := strings.TrimSpace(c.stderr.String()); tail != "" {
		msg += ": " + tail
	} else if err != nil && !errors.Is(err, io.EOF) {
		msg += ": " + err.Error()
	}
	return refuse(msg)
}

func (c *lspClient) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = c.call(ctx, "shutdown", nil)
	_ = c.notify("exit", nil)
	_ = c.stdin.Close()
	exited := make(chan struct{})
	go func() { _ = c.cmd.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		killProcessGroup(c.cmd)
		<-exited
	}
	// Anything the server left behind (gopls' go list, tsserver) goes too.
	killProcessGroup(c.cmd)
}

type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// ─── Asking ───

func (o *fsOp) lspAsk(ctx context.Context, c *lspClient, req lspRequest, file string) (string, error) {
	var lines []string
	uri := ""
	if file != "" {
		info, err := os.Stat(file)
		if err != nil {
			return "", err
		}
		if info.Size() > lspMaxFileSize {
			return "", refuse(fmt.Sprintf("%s is larger than %d bytes", req.Path, lspMaxFileSize))
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		if !utf8.Valid(data) {
			return "", refuse(req.Path + " is not UTF-8 text")
		}
		text := string(data)
		lines = strings.Split(text, "\n")
		uri = pathURI(file)
		lang := lspLanguageIDs[strings.ToLower(filepath.Ext(file))]
		if err := c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{"uri": uri, "languageId": lang, "version": 1, "text": text},
		}); err != nil {
			return "", c.died(err)
		}
	}
	doc := map[string]any{"uri": uri}

	switch req.Op {
	case "diagnostics":
		return o.lspDiagnostics(ctx, c, uri, req.Path)
	case "symbols":
		res, err := c.call(ctx, "textDocument/documentSymbol", map[string]any{"textDocument": doc})
		if err != nil {
			return "", err
		}
		return o.formatSymbols(res, req.Path), nil
	case "workspace_symbols":
		res, err := c.call(ctx, "workspace/symbol", map[string]any{"query": req.Query})
		if err != nil {
			return "", err
		}
		return o.formatWorkspaceSymbols(res, req.Query), nil
	}

	pos, err := lspPosition(lines, req)
	if err != nil {
		return "", err
	}
	params := map[string]any{"textDocument": doc, "position": pos}
	switch req.Op {
	case "hover":
		res, err := c.call(ctx, "textDocument/hover", params)
		if err != nil {
			return "", err
		}
		return formatHover(res), nil
	case "definition", "implementation", "references":
		method := map[string]string{"definition": "textDocument/definition", "implementation": "textDocument/implementation", "references": "textDocument/references"}[req.Op]
		if req.Op == "references" {
			params["context"] = map[string]any{"includeDeclaration": true}
		}
		res, err := c.call(ctx, method, params)
		if err != nil {
			return "", err
		}
		return o.formatLocations(res, req.Op), nil
	}
	return "", refuse("unknown lsp operation")
}

// lspPosition converts the model's 1-based line and symbol (or column) to an
// LSP position.
func lspPosition(lines []string, req lspRequest) (map[string]any, error) {
	if req.Line < 1 || req.Line > len(lines) {
		return nil, refuse(fmt.Sprintf("line %d is outside %s (%d lines); lines are 1-based as in dev_read_file", req.Line, req.Path, len(lines)))
	}
	text := strings.TrimSuffix(lines[req.Line-1], "\r")
	runeCol := -1
	switch {
	case strings.TrimSpace(req.Symbol) != "":
		runeCol = findIdentifier(text, strings.TrimSpace(req.Symbol))
		if runeCol < 0 {
			return nil, refuse(fmt.Sprintf("%q is not on line %d of %s, which reads: %s", req.Symbol, req.Line, req.Path, strings.TrimSpace(text)))
		}
	case req.Column >= 1:
		runeCol = min(req.Column-1, utf8.RuneCountInString(text))
	default:
		return nil, refuse("pass symbol (the identifier on that line) or a 1-based column")
	}
	return map[string]any{"line": req.Line - 1, "character": runeToUTF16(text, runeCol)}, nil
}

// findIdentifier returns the rune column of the first whole-word occurrence
// of symbol in line, falling back to any occurrence.
func findIdentifier(line, symbol string) int {
	isWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	first := -1
	for from := 0; from <= len(line); {
		i := strings.Index(line[from:], symbol)
		if i < 0 {
			break
		}
		at := from + i
		if first < 0 {
			first = at
		}
		before, _ := utf8.DecodeLastRuneInString(line[:at])
		after, _ := utf8.DecodeRuneInString(line[at+len(symbol):])
		if (at == 0 || !isWord(before)) && (at+len(symbol) == len(line) || !isWord(after)) {
			return utf8.RuneCountInString(line[:at])
		}
		from = at + max(1, len(symbol))
	}
	if first < 0 {
		return -1
	}
	return utf8.RuneCountInString(line[:first])
}

func runeToUTF16(line string, runeCol int) int {
	n := 0
	for i, r := range []rune(line) {
		if i >= runeCol {
			break
		}
		n += len(utf16.Encode([]rune{r}))
	}
	return n
}

func utf16ToRune(line string, u16 int) int {
	n, units := 0, 0
	for _, r := range line {
		if units >= u16 {
			break
		}
		units += len(utf16.Encode([]rune{r}))
		n++
	}
	return n
}

// ─── Diagnostics ───

type lspRange struct {
	Start struct {
		Line      int `json:"line"`
		Character int `json:"character"`
	} `json:"start"`
}

func (o *fsOp) lspDiagnostics(ctx context.Context, c *lspClient, uri, rel string) (string, error) {
	if c.pullDiagnostics {
		res, err := c.call(ctx, "textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": uri}})
		if err != nil {
			return "", err
		}
		var report struct {
			Kind  string          `json:"kind"`
			Items json.RawMessage `json:"items"`
		}
		if json.Unmarshal(res, &report) == nil && report.Kind == "full" {
			return o.formatDiagnostics(c.name, report.Items, rel), nil
		}
		// "unchanged" cannot happen without a previous result id; fall back
		// to whatever the server publishes.
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		c.mu.Lock()
		raw, at := c.diags[uri], c.diagsAt[uri]
		c.mu.Unlock()
		if !at.IsZero() && time.Since(at) >= lspQuiet {
			return o.formatDiagnostics(c.name, raw, rel), nil
		}
		select {
		case <-tick.C:
		case <-c.done:
			return "", c.died(c.readErr)
		case <-ctx.Done():
			if !at.IsZero() {
				return o.formatDiagnostics(c.name, raw, rel), nil
			}
			return "", refuse(fmt.Sprintf("%s reported no diagnostics for %s before the time limit; it may still be loading the project. Try again, or run the project's compiler or linter through dev_bash", c.name, rel))
		}
	}
}

func (o *fsOp) formatDiagnostics(server string, raw json.RawMessage, rel string) string {
	var diags []struct {
		Range    lspRange        `json:"range"`
		Severity int             `json:"severity"`
		Code     json.RawMessage `json:"code"`
		Source   string          `json:"source"`
		Message  string          `json:"message"`
	}
	_ = json.Unmarshal(raw, &diags)
	if len(diags) == 0 {
		return fmt.Sprintf("%s reports no problems in %s.", server, rel)
	}
	sort.SliceStable(diags, func(i, j int) bool {
		if diags[i].Severity != diags[j].Severity && diags[i].Severity != 0 && diags[j].Severity != 0 {
			return diags[i].Severity < diags[j].Severity
		}
		return diags[i].Range.Start.Line < diags[j].Range.Start.Line
	})
	lines := o.fileLines(filepath.Join(o.root, rel))
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d problem%s in %s\n", server, len(diags), plural(len(diags)), rel)
	for i, d := range diags {
		if i == lspMaxResults {
			fmt.Fprintf(&b, "… %d more\n", len(diags)-i)
			break
		}
		severity := map[int]string{1: "error", 2: "warning", 3: "info", 4: "hint"}[d.Severity]
		if severity == "" {
			severity = "error"
		}
		col := d.Range.Start.Character + 1
		if d.Range.Start.Line < len(lines) {
			col = utf16ToRune(lines[d.Range.Start.Line], d.Range.Start.Character) + 1
		}
		extra := d.Source
		if code := strings.Trim(string(d.Code), `"`); code != "" && code != "null" {
			extra = strings.TrimSpace(extra + " " + code)
		}
		fmt.Fprintf(&b, "%s:%d:%d: %s: %s", rel, d.Range.Start.Line+1, col, severity, strings.ReplaceAll(strings.TrimSpace(d.Message), "\n", "\n    "))
		if extra != "" {
			fmt.Fprintf(&b, " (%s)", extra)
		}
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// ─── Locations ───

type lspLocation struct {
	URI   string
	Range lspRange
}

func parseLocations(raw json.RawMessage) []lspLocation {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var items []json.RawMessage
	if raw[0] == '[' {
		_ = json.Unmarshal(raw, &items)
	} else {
		items = []json.RawMessage{raw}
	}
	var out []lspLocation
	for _, item := range items {
		var l struct {
			URI                  string    `json:"uri"`
			Range                lspRange  `json:"range"`
			TargetURI            string    `json:"targetUri"`
			TargetSelectionRange *lspRange `json:"targetSelectionRange"`
		}
		if json.Unmarshal(item, &l) != nil {
			continue
		}
		if l.TargetURI != "" && l.TargetSelectionRange != nil {
			out = append(out, lspLocation{URI: l.TargetURI, Range: *l.TargetSelectionRange})
		} else if l.URI != "" {
			out = append(out, lspLocation{URI: l.URI, Range: l.Range})
		}
	}
	return out
}

func (o *fsOp) formatLocations(raw json.RawMessage, op string) string {
	locs := parseLocations(raw)
	if len(locs) == 0 {
		return map[string]string{"definition": "No definition found.", "implementation": "No implementations found.", "references": "No references found."}[op]
	}
	sort.SliceStable(locs, func(i, j int) bool {
		if locs[i].URI != locs[j].URI {
			return locs[i].URI < locs[j].URI
		}
		return locs[i].Range.Start.Line < locs[j].Range.Start.Line
	})
	var b strings.Builder
	if len(locs) > 1 {
		fmt.Fprintf(&b, "%d %s:\n", len(locs), map[string]string{"definition": "definitions", "implementation": "implementations", "references": "references"}[op])
	}
	for i, l := range locs {
		if i == lspMaxResults {
			fmt.Fprintf(&b, "… %d more\n", len(locs)-i)
			break
		}
		b.WriteString(o.locationLine(l.URI, l.Range))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// locationLine renders path:line:col: text, with the path relative to the
// project when inside it (absolute otherwise, e.g. the Go standard library).
func (o *fsOp) locationLine(uri string, r lspRange) string {
	p := uriPath(uri)
	lines := o.fileLines(p)
	col, text := r.Start.Character+1, ""
	if r.Start.Line < len(lines) {
		line := strings.TrimSuffix(lines[r.Start.Line], "\r")
		col = utf16ToRune(line, r.Start.Character) + 1
		text = truncateRunes(strings.TrimSpace(line), 200)
	}
	shown := p
	if within(p, o.root) {
		shown = o.relpath(p)
	}
	if text == "" {
		return fmt.Sprintf("%s:%d:%d", shown, r.Start.Line+1, col)
	}
	return fmt.Sprintf("%s:%d:%d: %s", shown, r.Start.Line+1, col, text)
}

var lspFileCache sync.Map

func (o *fsOp) fileLines(p string) []string {
	if cached, ok := lspFileCache.Load(p); ok {
		return cached.([]string)
	}
	var lines []string
	if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Size() <= lspMaxFileSize {
		if data, err := os.ReadFile(p); err == nil && utf8.Valid(data) {
			lines = strings.Split(string(data), "\n")
		}
	}
	lspFileCache.Store(p, lines)
	return lines
}

// ─── Hover ───

func formatHover(raw json.RawMessage) string {
	var h struct {
		Contents json.RawMessage `json:"contents"`
	}
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" || json.Unmarshal(raw, &h) != nil {
		return "No hover information."
	}
	text := strings.TrimSpace(markedText(h.Contents))
	if text == "" {
		return "No hover information."
	}
	return truncateRunes(text, lspMaxHover)
}

// markedText flattens MarkupContent, MarkedString and arrays of them.
func markedText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	case '[':
		var items []json.RawMessage
		_ = json.Unmarshal(raw, &items)
		parts := make([]string, 0, len(items))
		for _, item := range items {
			if t := strings.TrimSpace(markedText(item)); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "\n\n")
	case '{':
		var m struct {
			Kind     string `json:"kind"`
			Language string `json:"language"`
			Value    string `json:"value"`
		}
		_ = json.Unmarshal(raw, &m)
		if m.Language != "" {
			return "```" + m.Language + "\n" + m.Value + "\n```"
		}
		return m.Value
	}
	return ""
}

// ─── Symbols ───

var lspSymbolKinds = []string{"", "file", "module", "namespace", "package", "class", "method", "property", "field", "constructor",
	"enum", "interface", "function", "variable", "constant", "string", "number", "boolean", "array", "object",
	"key", "null", "enum member", "struct", "event", "operator", "type parameter"}

func symbolKind(k int) string {
	if k > 0 && k < len(lspSymbolKinds) {
		return lspSymbolKinds[k]
	}
	return "symbol"
}

type lspDocumentSymbol struct {
	Name           string    `json:"name"`
	Detail         string    `json:"detail"`
	Kind           int       `json:"kind"`
	SelectionRange *lspRange `json:"selectionRange"`
	Location       *struct {
		URI   string   `json:"uri"`
		Range lspRange `json:"range"`
	} `json:"location"`
	ContainerName string              `json:"containerName"`
	Children      []lspDocumentSymbol `json:"children"`
}

func (o *fsOp) formatSymbols(raw json.RawMessage, rel string) string {
	var syms []lspDocumentSymbol
	_ = json.Unmarshal(raw, &syms)
	if len(syms) == 0 {
		return "No symbols in " + rel + "."
	}
	var b strings.Builder
	count := 0
	var walk func(list []lspDocumentSymbol, depth int)
	walk = func(list []lspDocumentSymbol, depth int) {
		for _, s := range list {
			if count == lspMaxSymbols {
				return
			}
			count++
			line := 0
			switch {
			case s.SelectionRange != nil:
				line = s.SelectionRange.Start.Line + 1
			case s.Location != nil:
				line = s.Location.Range.Start.Line + 1
			}
			fmt.Fprintf(&b, "%s%s %s", strings.Repeat("  ", depth), symbolKind(s.Kind), s.Name)
			if d := strings.TrimSpace(s.Detail); d != "" && !strings.Contains(d, "\n") {
				fmt.Fprintf(&b, " %s", truncateRunes(d, 120))
			}
			fmt.Fprintf(&b, "  (line %d)\n", line)
			walk(s.Children, depth+1)
		}
	}
	walk(syms, 0)
	if count == lspMaxSymbols {
		b.WriteString("… more symbols not shown\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (o *fsOp) formatWorkspaceSymbols(raw json.RawMessage, query string) string {
	var syms []lspDocumentSymbol
	_ = json.Unmarshal(raw, &syms)
	if len(syms) == 0 {
		return fmt.Sprintf("No symbols match %q.", query)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d symbol%s match %q:\n", len(syms), plural(len(syms)), query)
	for i, s := range syms {
		if i == lspMaxResults {
			fmt.Fprintf(&b, "… %d more\n", len(syms)-i)
			break
		}
		where := ""
		if s.Location != nil {
			p := uriPath(s.Location.URI)
			if within(p, o.root) {
				p = o.relpath(p)
			}
			where = fmt.Sprintf("%s:%d", p, s.Location.Range.Start.Line+1)
		}
		name := s.Name
		if s.ContainerName != "" {
			name = s.ContainerName + "." + name
		}
		fmt.Fprintf(&b, "%s %s  %s\n", symbolKind(s.Kind), name, where)
	}
	return strings.TrimRight(b.String(), "\n")
}

// ─── Small helpers ───

func pathURI(p string) string {
	return (&url.URL{Scheme: "file", Path: p}).String()
}

func uriPath(uri string) string {
	if u, err := url.Parse(uri); err == nil && u.Scheme == "file" {
		return u.Path
	}
	return strings.TrimPrefix(uri, "file://")
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
