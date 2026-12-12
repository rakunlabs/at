package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// dev_lsp asks a language server installed in the person's Developer Space:
// diagnostics after an edit, or definition / references / implementation /
// hover / symbols while reading code. It runs through the at-devfs helper's
// lsp operation inside the container (see internal/devfs/lsp.go), never on
// the AT host, unlike the older lsp_query built-in. Each call starts the
// server, asks once and stops it, so nothing keeps running in the space.
//
// It reads only, so it never needs the person's approval; it is offered
// wherever the other dev_* reading tools are (Chats, background runs and
// channel threads).

const developerLSPDescription = "Ask the project's language server (gopls, TypeScript, pyright, rust-analyzer, clangd, svelte, bash) about code, inside your Developer Space. " +
	"op `diagnostics` lists compile and type errors of a file: run it after editing to check your change before running the full build. " +
	"`definition`, `references`, `implementation` and `hover` take a path, a 1-based line as shown by dev_read_file, and the symbol (identifier) on that line. " +
	"`symbols` outlines a file; `workspace_symbols` finds declarations by name across the project (query). " +
	"The server starts for each call, so the first answer in a big project can take a while; if it is not installed the error says how to install it with dev_bash."

func developerLSPSchema() map[string]any {
	return developerToolSchema(map[string]any{
		"op":      map[string]any{"type": "string", "enum": []string{"diagnostics", "definition", "references", "implementation", "hover", "symbols", "workspace_symbols"}},
		"path":    map[string]any{"type": "string", "description": "File relative to the project (not needed for workspace_symbols)"},
		"line":    map[string]any{"type": "integer", "description": "1-based line, for definition, references, implementation and hover"},
		"symbol":  map[string]any{"type": "string", "description": "The identifier on that line to ask about"},
		"column":  map[string]any{"type": "integer", "description": "1-based column instead of symbol"},
		"query":   map[string]any{"type": "string", "description": "Name to search for, for workspace_symbols"},
		"timeout": map[string]any{"type": "integer", "description": "Optional timeout in milliseconds (default 60000, max 300000)"},
	}, "op")
}

// developerLSPMaxTimeout matches the helper's own ceiling; the exec deadline
// sits a little above it so the helper reports the timeout itself.
const developerLSPMaxTimeout = 5 * time.Minute

func (s *Server) developerLSP(ctx context.Context, h *developerRuntimeHandle, project string, args map[string]any) (string, error) {
	req := map[string]any{"op": strings.TrimSpace(stringArg(args, "op"))}
	if path := stringArg(args, "path"); path != "" {
		clean, err := developerProjectFilePath(path)
		if err != nil {
			return "", err
		}
		req["path"] = clean
	}
	for _, key := range []string{"line", "column"} {
		if n := intArg(args[key], 0); n > 0 {
			req[key] = n
		}
	}
	for _, key := range []string{"symbol", "query"} {
		if v := strings.TrimSpace(stringArg(args, key)); v != "" {
			req[key] = v
		}
	}
	timeout := 60 * time.Second
	if ms := intArg(args["timeout"], 0); ms > 0 {
		timeout = min(time.Duration(ms)*time.Millisecond, developerLSPMaxTimeout)
	}
	req["timeout_ms"] = timeout.Milliseconds()
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+15*time.Second)
	defer cancel()
	raw, err := s.runDeveloperFS(ctx, h, bytes.NewReader(body), "lsp", project)
	if err != nil {
		var fsErr *developerFSError
		if errors.As(err, &fsErr) && fsErr.message == "unknown operation" {
			// The python3 fallback (no helper for this platform) has no lsp.
			return "", errors.New("language servers are not available in this Developer Space (its platform has no at-devfs helper); run the project's compiler or linter with dev_bash instead")
		}
		return "", err
	}
	var out struct {
		Server string `json:"server"`
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	return out.Output, nil
}
