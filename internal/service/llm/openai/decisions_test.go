package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestDecideTranslatesToDecisionsAPI(t *testing.T) {
	var got map[string]any
	var path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"model":"gpt-6-luna","answers":[
			{"type":"choice","name":"dept","choice":"billing","confidence":0.93},
			{"type":"predicate","name":"refund","probability":0.95},
			{"type":"score","name":"severity","score":1.1,"confidence":0.55},
			{"type":"refusal","name":"zzz"}
		],"usage":{"input_tokens":162,"input_tokens_details":{"cached_tokens":100,"cache_write_tokens":2},"output_tokens":0,"total_tokens":162}}`))
	}))
	defer srv.Close()

	p, err := New("sk-test", "gpt-6-sol", srv.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.Decide(context.Background(), service.DecisionRequest{
		// The provider's default chat model must not reach /v1/decisions.
		Model: "gpt-6-sol",
		State: "I was charged twice.",
		Questions: map[string]any{
			"dept":     map[string]any{"type": "choice", "instructions": "Which team?", "criteria": map[string]any{"billing": "refunds", "tech": "bugs"}},
			"refund":   map[string]any{"type": "noul", "instructions": "Is this a refund request?"},
			"severity": map[string]any{"type": "score", "instructions": "How severe?", "criteria": []any{"low", "high"}},
			"zzz":      map[string]any{"type": "predicate", "instructions": "?"},
		},
		Options: map[string]any{"max_len": 8192, "prompt_cache_key": "k"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/decisions" || auth != "Bearer sk-test" {
		t.Fatalf("path=%q auth=%q", path, auth)
	}
	if got["model"] != "gpt-6-luna" || got["input"] != "I was charged twice." || got["prompt_cache_key"] != "k" {
		t.Fatalf("body = %v", got)
	}
	if _, ok := got["max_len"]; ok {
		t.Fatal("System 1 controls must not be forwarded")
	}
	qs := got["questions"].([]any)
	if len(qs) != 4 {
		t.Fatalf("questions = %v", qs)
	}
	dept := qs[0].(map[string]any)
	if dept["name"] != "dept" || dept["criteria"] != nil {
		t.Fatalf("dept = %v", dept)
	}
	if choices := dept["choices"].([]any); choices[0].(map[string]any)["value"] != "billing" || choices[0].(map[string]any)["description"] != "refunds" {
		t.Fatalf("choices = %v", choices)
	}
	if qs[1].(map[string]any)["type"] != "predicate" {
		t.Fatalf("noul not mapped: %v", qs[1])
	}
	if levels := qs[2].(map[string]any)["levels"].([]any); levels[1].(map[string]any)["label"] != "high" {
		t.Fatalf("levels = %v", levels)
	}

	if resp.Answers["dept"].(map[string]any)["choice"] != "billing" {
		t.Fatalf("answers = %v", resp.Answers)
	}
	if resp.Answers["refund"].(map[string]any)["noul"] != 0.95 {
		t.Fatalf("predicate answer lacks noul: %v", resp.Answers["refund"])
	}
	if low := service.DecisionLowConfidence(resp.Answers, 0); len(low) != 1 || low[0] != "zzz" {
		t.Fatalf("refusal must be low confidence: %v", low)
	}
	if resp.Usage.PromptTokens != 60 || resp.Usage.CacheReadTokens != 100 || resp.Usage.CacheWriteTokens != 2 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	if _, ok := resp.Raw["answers_list"]; !ok {
		t.Fatal("upstream answers array must be preserved")
	}
}

func TestDecideJSONStateUsesInputJSON(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"answers":[{"type":"predicate","probability":0.2}]}`))
	}))
	defer srv.Close()

	p, _ := New("k", "", srv.URL+"/v1/chat/completions", "", false, nil)
	resp, err := p.Decide(context.Background(), service.DecisionRequest{
		State:     map[string]any{"charges": []any{49, 49}},
		Questions: map[string]any{"dup": map[string]any{"type": "predicate", "instructions": "Duplicate?"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	msg := got["input"].([]any)[0].(map[string]any)
	part := msg["content"].([]any)[0].(map[string]any)
	if msg["role"] != "user" || part["type"] != "input_json" {
		t.Fatalf("input = %v", got["input"])
	}
	// An answer without a name is matched by position.
	if resp.Answers["dup"].(map[string]any)["noul"] != 0.2 {
		t.Fatalf("answers = %v", resp.Answers)
	}
}

func TestDecideRequiresInstructions(t *testing.T) {
	p, _ := New("k", "", "http://127.0.0.1:1/v1/chat/completions", "", false, nil)
	_, err := p.Decide(context.Background(), service.DecisionRequest{
		State:     "x",
		Questions: map[string]any{"q": map[string]any{"type": "noul"}},
	})
	if err == nil {
		t.Fatal("want error: OpenAI requires instructions")
	}
}
