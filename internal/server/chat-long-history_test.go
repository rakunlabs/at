package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

// Text that the JSON encoder escapes for HTML, and tool output with NUL
// bytes, must not stop a transcript from being saved.
func TestPlaygroundSavesEscapedAndBinaryText(t *testing.T) {
	s, _, tokens := playgroundFixture(t)
	c := playgroundNewConversation(t, s, tokens[0])
	for name, content := range map[string]string{"html": strings.Repeat("<", 700_000), "nul": "a\x00b"} {
		body := fmt.Sprintf(`{"messages":[{"role":"tool","data":{"content":%s}}]}`, longHistoryJSON(t, content))
		if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", body); w.Code != 201 {
			t.Fatalf("%s: %d %.200s", name, w.Code, w.Body)
		}
	}
	kept := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
	if len(kept) != 2 {
		t.Fatalf("%d messages kept", len(kept))
	}
}

func longHistoryJSON(t *testing.T, v string) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A run compacts when the model's window is nearly full, before the
// provider refuses, and keeps the pending request word for word.
func TestChatBackgroundRunCompactsByContextWindow(t *testing.T) {
	for name, window := range map[string]int{"nearly full": 40_000, "room left": 1_000_000, "unknown": 0} {
		t.Run(name, func(t *testing.T) {
			p := &chatRunProvider{responses: []*service.LLMResponse{
				{Content: testSummary, FinishReason: "stop", Finished: true},
				{Content: "second", FinishReason: "stop", Finished: true},
			}}
			s, tokens, c := chatRunFixture(t, p)
			s.providerMu.Lock()
			info := s.providers["runprov"]
			info.modelLimits = map[string]config.ModelLimit{"model": {Context: window}}
			s.providers["runprov"] = info
			s.providerMu.Unlock()
			body := fmt.Sprintf(`{"messages":[{"role":"assistant","data":{"content":%s,"at_usage":{"prompt":36000,"completion":500}}},{"role":"user","data":{"content":"and the exact question"}}]}`, longHistoryJSON(t, strings.Repeat("word ", 9000)))
			if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", body); w.Code != 201 {
				t.Fatalf("seed: %d %s", w.Code, w.Body)
			}
			out := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, nil).Body.String()
			compacted := strings.Contains(out, `"compaction":true`)
			if compacted != (name == "nearly full") {
				t.Fatalf("compacted = %v: %.500s", compacted, out)
			}
			if !compacted {
				return
			}
			last, _ := json.Marshal(p.requests[len(p.requests)-1])
			if len(p.requests) != 2 || !strings.Contains(string(last), "and the exact question") || strings.Contains(string(last), "word word") {
				t.Fatalf("%d requests, last %.800s", len(p.requests), last)
			}
		})
	}
}
