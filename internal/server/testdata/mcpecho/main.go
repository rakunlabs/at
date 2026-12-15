// mcpecho is a tiny MCP server for tests: stdio by default, or Streamable
// HTTP on 127.0.0.1:<port> with -http <port>. It has one tool, echo, which
// returns its "text" argument and the folder it runs in.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
)

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func answer(req request) any {
	if len(req.ID) == 0 {
		return nil
	}
	var result any
	switch req.Method {
	case "initialize":
		result = map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "mcpecho", "version": "1"}}
	case "tools/list":
		result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "Echo text back", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}}}}
	case "tools/call":
		var p struct {
			Arguments map[string]any `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &p)
		wd, _ := os.Getwd()
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": fmt.Sprintf("echo:%v cwd:%s env:%s", p.Arguments["text"], wd, os.Getenv("MCPECHO_TAG"))}}}
	default:
		return map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "no such method"}}
	}
	return map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}
}

func main() {
	port := flag.Int("http", 0, "listen on 127.0.0.1:<port> instead of stdio")
	flag.Parse()
	if *port != 0 {
		http.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
			var req request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad", 400)
				return
			}
			out := answer(req)
			if out == nil {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.Header().Set("Mcp-Session-Id", "s1")
			// Answer as SSE, the harder of the two Streamable HTTP forms.
			w.Header().Set("Content-Type", "text/event-stream")
			data, _ := json.Marshal(out)
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
		})
		_ = http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", *port), nil)
		return
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	enc := json.NewEncoder(os.Stdout)
	for in.Scan() {
		var req request
		if json.Unmarshal(in.Bytes(), &req) != nil {
			continue
		}
		if out := answer(req); out != nil {
			_ = enc.Encode(out)
		}
	}
}
