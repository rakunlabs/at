package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// TestClientCodeModeTools runs a script that calls a server tool and a
// browser tool; a fake page polls for the browser call and answers it.
func TestClientCodeModeTools(t *testing.T) {
	broker := newClientToolBroker()
	s := &Server{clientTools: broker}
	principal := service.AccessPrincipal{WorkspaceID: "ws1", UserID: "u1"}
	ctx := service.WithAccessPrincipal(context.Background(), principal)

	inner := func(context.Context) (*service.CodeModeToolset, func(), error) {
		return &service.CodeModeToolset{
			Tools: []service.Tool{{Name: "echo"}},
			Call: func(_ context.Context, name string, args map[string]any) (string, error) {
				return "server:" + args["text"].(string), nil
			},
		}, nil, nil
	}
	client := &codeModeClient{ID: "page-1", Tools: []codeModeClientTool{{Name: "laptop__read"}, {Name: "echo"}}}
	toolset, _, err := withClientCodeModeTools(inner, client, broker)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(toolset.Tools) != 2 {
		t.Fatalf("a browser tool must not shadow a server tool: %+v", toolset.Tools)
	}

	// The fake page: long-poll, run the tool, answer.
	pageCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		for pageCtx.Err() == nil {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/client-tool-calls?client=page-1&wait=1", nil).WithContext(pageCtx)
			rec := httptest.NewRecorder()
			s.ListClientToolCallsAPI(rec, req)
			var body struct {
				Calls []clientToolCall `json:"calls"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			for _, call := range body.Calls {
				payload, _ := json.Marshal(clientToolResult{Result: "browser:" + call.Arguments["path"].(string)})
				post := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/client-tool-calls/"+call.ID, strings.NewReader(string(payload))).WithContext(ctx)
				post.SetPathValue("id", call.ID)
				s.AnswerClientToolCallAPI(httptest.NewRecorder(), post)
			}
		}
	}()

	got, err := runCodeMode(ctx, `const [a, b] = await Promise.all([tools.echo({text: "x"}), tools["laptop__read"]({path: "/a"})]); return a + "|" + b;`, toolset, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "server:x|browser:/a") {
		t.Fatalf("result = %q", got)
	}

	t.Run("another account cannot see or answer the call", func(t *testing.T) {
		callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		errc := make(chan error, 1)
		go func() {
			_, err := broker.call(callCtx, "ws1", "u1", "page-2", "laptop__read", nil)
			errc <- err
		}()
		var id string
		for i := 0; i < 100 && id == ""; i++ {
			if items, _ := broker.list("ws1", "u1", "page-2"); len(items) > 0 {
				id = items[0].ID
			}
			time.Sleep(10 * time.Millisecond)
		}
		if items, _ := broker.list("ws1", "u2", "page-2"); len(items) != 0 {
			t.Fatal("foreign account listed the call")
		}
		if broker.answer("ws1", "u2", id, clientToolResult{Result: "x"}) {
			t.Fatal("foreign account answered the call")
		}
		if !broker.answer("ws1", "u1", id, clientToolResult{Error: "boom"}) {
			t.Fatal("owner could not answer")
		}
		if err := <-errc; err == nil || err.Error() != "boom" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("invalid client id is ignored", func(t *testing.T) {
		toolset, _, _ := withClientCodeModeTools(inner, &codeModeClient{ID: "bad id!", Tools: client.Tools}, broker)(ctx)
		if len(toolset.Tools) != 1 {
			t.Fatalf("tools = %+v", toolset.Tools)
		}
	})

	t.Run("an oversized result fails the call instead of being clipped", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			size int
		}{{"over the limit", clientToolMaxResult + 1}, {"over the body limit", 6*clientToolMaxResult + 8192}} {
			t.Run(tc.name, func(t *testing.T) {
				callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				errc := make(chan error, 1)
				go func() {
					_, err := broker.call(callCtx, "ws1", "u1", "page-3", "laptop__read", nil)
					errc <- err
				}()
				var id string
				for i := 0; i < 100 && id == ""; i++ {
					if items, _ := broker.list("ws1", "u1", "page-3"); len(items) > 0 {
						id = items[0].ID
					}
					time.Sleep(10 * time.Millisecond)
				}
				payload, _ := json.Marshal(clientToolResult{Result: strings.Repeat("x", tc.size)})
				post := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/client-tool-calls/"+id, strings.NewReader(string(payload))).WithContext(ctx)
				post.SetPathValue("id", id)
				rec := httptest.NewRecorder()
				s.AnswerClientToolCallAPI(rec, post)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
				}
				if err := <-errc; err == nil || !strings.Contains(err.Error(), "limit for scripts") {
					t.Fatalf("err = %v", err)
				}
			})
		}
	})
}
