package server

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

const testSummary = "## Objective\n- ship it"

func TestChatCompactionMatchesThePage(t *testing.T) {
	raw, err := os.ReadFile("testdata/chat-compaction.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Windows    [][3]int `json:"windows"`
		Checkpoint string   `json:"checkpoint"`
		Cases      []struct {
			Name     string              `json:"name"`
			Messages []compactionMessage `json:"messages"`
			Keep     int                 `json:"keep"`
			Target   int                 `json:"target"`
			Tail     struct {
				Start int    `json:"start"`
				Text  string `json:"text"`
			} `json:"tail"`
			Transcript string `json:"transcript"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, w := range v.Windows {
		if chatCompactionCeiling(w[0]) != w[1] || chatSummaryRoom(w[0]) != w[2] {
			t.Errorf("window %d: %d %d, want %v", w[0], chatCompactionCeiling(w[0]), chatSummaryRoom(w[0]), w)
		}
	}
	if got := chatCheckpoint("## Objective\n- ship", "[User]: earlier"); got != v.Checkpoint {
		t.Errorf("checkpoint = %q", got)
	}
	for _, c := range v.Cases {
		t.Run(c.Name, func(t *testing.T) {
			if start, text := compactionTail(c.Messages, c.Keep); start != c.Tail.Start || text != c.Tail.Text {
				t.Errorf("tail = %d %.300q, want %d %.300q", start, text, c.Tail.Start, c.Tail.Text)
			}
			if got := compactionTranscript(c.Messages, c.Target); got != c.Transcript {
				t.Errorf("transcript = %.500q, want %.500q", got, c.Transcript)
			}
		})
	}
}

func compactionRun(t *testing.T, window int, seed string, responses ...*service.LLMResponse) (*chatRunProvider, string) {
	t.Helper()
	p := &chatRunProvider{responses: responses}
	s, tokens, c := chatRunFixture(t, p)
	s.providerMu.Lock()
	info := s.providers["runprov"]
	info.modelLimits = map[string]config.ModelLimit{"model": {Context: window}}
	s.providers["runprov"] = info
	s.providerMu.Unlock()
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", seed); w.Code != 201 {
		t.Fatalf("seed: %d %s", w.Code, w.Body)
	}
	return p, chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, nil).Body.String()
}

func answer(text string) *service.LLMResponse {
	return &service.LLMResponse{Content: text, FinishReason: "stop", Finished: true}
}

// compactionSeed is an answer that filled prompt tokens, and a new question.
func compactionSeed(t *testing.T, prompt int) string {
	return fmt.Sprintf(`{"messages":[{"role":"assistant","data":{"content":%s,"at_usage":{"prompt":%d,"completion":500}}},{"role":"user","data":{"content":"and the exact question"}}]}`, longHistoryJSON(t, strings.Repeat("word ", prompt/4)), prompt)
}

func TestChatCompactionKeepsRecentAndRemindsOnce(t *testing.T) {
	p, out := compactionRun(t, 200_000, compactionSeed(t, 175_000), answer("no headings"), answer(testSummary), answer("Done"))
	if len(p.requests) != 3 || !strings.Contains(out, "Done") {
		t.Fatalf("%d requests: %.500s", len(p.requests), out)
	}
	ask, _ := json.Marshal(p.requests[0])
	if !strings.Contains(string(ask), "what time is it?") || !strings.Contains(string(ask), "## Work State") || len(p.tools[0]) == 0 {
		t.Fatalf("the summary request is not the conversation with its tools: %.300s", ask)
	}
	final, _ := json.Marshal(p.requests[2])
	for _, want := range []string{"ship it", "and the exact question", "recent-context"} {
		if !strings.Contains(string(final), want) {
			t.Fatalf("missing %q: %s", want, final)
		}
	}
	if strings.Contains(string(final), "word word") {
		t.Fatal("old text was sent again")
	}
}

func TestChatCompactionUpdatesThePreviousSummary(t *testing.T) {
	seed := `{"messages":[{"role":"assistant","data":{"compaction":true,"content":` + longHistoryJSON(t, chatCheckpoint("## Objective\n- the first goal", "")) + `}},` + strings.TrimPrefix(compactionSeed(t, 175_000), `{"messages":[`)
	p, out := compactionRun(t, 200_000, seed, answer(testSummary), answer("Done"))
	if len(p.requests) != 2 {
		t.Fatalf("%d requests: %.500s", len(p.requests), out)
	}
	ask, _ := json.Marshal(p.requests[0])
	if !strings.Contains(string(ask), "the first goal") || !strings.Contains(string(ask), "Update the existing checkpoint") || strings.Contains(string(ask), "what time is it?") {
		t.Fatalf("request: %.600s", ask)
	}
}

func TestChatCompactionFailsWithoutASummary(t *testing.T) {
	// Compacting ahead may fail: the conversation still fits and goes on.
	p, out := compactionRun(t, 200_000, compactionSeed(t, 175_000), answer("no"), answer("still no"), answer("Done"))
	if len(p.requests) != 3 || strings.Contains(out, `"compaction":true`) || !strings.Contains(out, "Done") {
		t.Fatalf("%d requests: %.500s", len(p.requests), out)
	}
}

// Past the room a summary needs, the conversation goes as a shortened text.
func TestChatCompactionSendsTextWhenItDoesNotFit(t *testing.T) {
	p, out := compactionRun(t, 200_000, compactionSeed(t, 198_000), answer(testSummary), answer("Done"))
	if len(p.requests) != 2 || !strings.Contains(out, "Done") || len(p.tools[0]) != 0 {
		t.Fatalf("%d requests: %.500s", len(p.requests), out)
	}
	if ask, _ := json.Marshal(p.requests[0]); !strings.Contains(string(ask), "[User]: what time is it?") {
		t.Fatalf("request: %.600s", ask)
	}
}
