package server

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestChatToolBatchMatchesThePage(t *testing.T) {
	raw, err := os.ReadFile("testdata/chat-tool-batches.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name  string `json:"name"`
		Calls []struct {
			Kind     string         `json:"kind"`
			Name     string         `json:"name"`
			ReadOnly bool           `json:"read_only"`
			Args     map[string]any `json:"args"`
		} `json:"calls"`
		Batches []int `json:"batches"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			sources := map[string]chatRunTool{}
			var calls []service.ToolCall
			for _, c := range v.Calls {
				sources[c.Name] = chatRunTool{kind: c.Kind, readOnly: c.ReadOnly}
				calls = append(calls, service.ToolCall{Name: c.Name, Arguments: c.Args})
			}
			var got []int
			for i := 0; i < len(calls); {
				size := chatToolBatchSize(calls[i:], sources, func(service.ToolCall) bool { return false })
				got = append(got, size)
				i += size
			}
			a, _ := json.Marshal(got)
			b, _ := json.Marshal(v.Batches)
			if string(a) != string(b) {
				t.Fatalf("batches = %s, want %s", a, b)
			}
		})
	}
}

// Two named dev_bash sessions of one step overlap: each waits for the other
// to start. Results are stored in call order.
func TestChatBackgroundRunParallelTools(t *testing.T) {
	bash := func(id, session string) service.ToolCall {
		return service.ToolCall{ID: id, Name: "dev_bash", Arguments: map[string]any{"command": "make", "session": session}}
	}
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{bash("call-a", "a"), bash("call-b", "b")}, FinishReason: "tool_calls"},
		{Content: "Both done.", FinishReason: "stop", Finished: true},
	}}
	s, tokens, c := chatRunFixture(t, p)
	started := map[string]chan struct{}{"a": make(chan struct{}), "b": make(chan struct{})}
	other := map[string]string{"a": "b", "b": "a"}
	s.channelDeveloperExec = func(ctx context.Context, _ string, args map[string]any, _ string) (developerToolResult, error) {
		session := stringArg(args, "session")
		close(started[session])
		select {
		case <-started[other[session]]:
			return developerToolResult{Output: "ran " + session}, nil
		case <-ctx.Done():
			return developerToolResult{}, ctx.Err()
		}
	}
	if w := playgroundRequest(s, tokens[0], "PATCH", "/"+c.ID, `{"config":{"background":true,"developer_tools":true,"developer_mode":"all"}}`); w.Code != 200 {
		t.Fatalf("config: %d %s", w.Code, w.Body)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30e9)
	defer cancel()
	done := make(chan string, 1)
	go func() {
		done <- chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, nil).Body.String()
	}()
	var body string
	select {
	case body = <-done:
	case <-ctx.Done():
		t.Fatal("the two commands did not run at the same time")
	}
	a, b := strings.Index(body, "ran a"), strings.Index(body, "ran b")
	if a < 0 || b < a || !strings.Contains(body, "Both done.") {
		t.Fatalf("run: %s", body)
	}
}

func TestChatBackgroundRunRetriesEmptyAnswerOnce(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{FinishReason: "stop", Finished: true},
		{Content: "Here it is.", FinishReason: "stop", Finished: true},
	}}
	s, tokens, c := chatRunFixture(t, p)
	w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, nil)
	if len(p.requests) != 2 || !strings.Contains(w.Body.String(), "Here it is.") {
		t.Fatalf("%d calls: %s", len(p.requests), w.Body)
	}
}
