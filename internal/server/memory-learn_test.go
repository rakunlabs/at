package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/memoryvault"
)

func memoryProposals(t *testing.T, s *Server, token string) []memoryProposal {
	t.Helper()
	w := developerAPIRequest(s, token, "GET", "/api/v1/memory/proposals", "", nil)
	var out struct {
		Proposals []memoryProposal `json:"proposals"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("proposals: %d %s", w.Code, w.Body)
	}
	return out.Proposals
}

// Reflect adds to the person's own notes at once, and only proposes shared
// notes and rewrites. Secrets are dropped, proposals are private, and a
// proposal for a note that changed since is refused but kept.
func TestMemoryReflectAndDecide(t *testing.T) {
	provider := &chatRunProvider{responses: []*service.LLMResponse{{Finished: true, Content: "```json\n" + `{"changes":[
		{"scope":"me","action":"create","note":"Preferences/Style","content":"# Style\nShort answers."},
		{"scope":"shared","action":"create","note":"Team/Deploy","content":"# Deploy\nFridays are frozen.","reason":"team rule"},
		{"scope":"me","action":"replace","note":"Old","content":"# Old\nNew truth."},
		{"scope":"me","action":"create","note":"Keys","content":"sk-proj-` + `abcdefghijklmnopqrstuvwxyz0123456789ABCD"},
		{"scope":"me","action":"delete","note":"Old"},
		{"scope":"me","action":"create","note":"../../escape","content":"x"}]}` + "\n```"}}}
	s, tokens, conversation := chatRunFixture(t, provider)
	withMemoryAssets(t)
	base, _ := memoryVaultBase(service.DefaultWorkspaceID)
	vault := memoryvault.Vault{Base: base}
	me := memoryvault.Scope{Name: "me", Dir: "users/" + conversation.OwnerUserID}
	shared := memoryvault.Scope{Name: "shared", Dir: "shared"}
	if _, _, err := vault.Write(me, "Old", "# Old\nOld truth.", memoryvault.WriteOptions{}); err != nil {
		t.Fatal(err)
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+conversation.ID+"/messages", `{"messages":[{"role":"user","data":{"content":"keep answers short, and we freeze deploys on Fridays"}},{"role":"assistant","data":{"content":"Noted."}},{"role":"tool","data":{"content":"OUTSIDE TEXT","tool_call_id":"x"}}]}`, nil); w.Code >= 300 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}

	w := developerAPIRequest(s, tokens[0], "POST", "/api/v1/memory/reflect", `{"conversation_id":"`+conversation.ID+`"}`, nil)
	var result memoryLearnResult
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("reflect: %d %s", w.Code, w.Body)
	}
	if strings.Join(result.Saved, ",") != "Preferences/Style" || result.Proposed != 2 || result.Skipped != 3 {
		t.Fatalf("result = %+v", result)
	}
	prompt, _ := json.Marshal(provider.requests[0])
	if !strings.Contains(string(prompt), "freeze deploys") || strings.Contains(string(prompt), "OUTSIDE TEXT") {
		t.Fatalf("model read: %s", prompt)
	}
	if _, err := vault.Read(shared, "Team/Deploy"); err == nil {
		t.Fatal("a shared note was written without approval")
	}
	if len(memoryProposals(t, s, tokens[1])) != 0 {
		t.Fatal("another account sees the proposals")
	}

	decide := func(token, id, approve string) int {
		return developerAPIRequest(s, token, "POST", "/api/v1/memory/proposals/"+id, `{"approve":`+approve+`}`, nil).Code
	}
	for _, p := range memoryProposals(t, s, tokens[0]) {
		if decide(tokens[1], p.ID, "true") != http.StatusNotFound {
			t.Fatal("another account decided a proposal")
		}
		if p.Note == "Old" {
			if _, _, err := vault.Write(me, "Old", "Edited since.", memoryvault.WriteOptions{Mode: memoryvault.ModeAppend}); err != nil {
				t.Fatal(err)
			}
			if code := decide(tokens[0], p.ID, "true"); code != http.StatusConflict {
				t.Fatalf("stale proposal = %d", code)
			}
			continue
		}
		if code := decide(tokens[0], p.ID, "true"); code != http.StatusOK {
			t.Fatalf("approve = %d", code)
		}
		if code := decide(tokens[0], p.ID, "true"); code != http.StatusNotFound {
			t.Fatalf("second approve = %d", code)
		}
	}
	if note, err := vault.Read(shared, "Team/Deploy"); err != nil || !strings.Contains(note.Body, "frozen") {
		t.Fatalf("approved note: %v %v", note, err)
	}
	left := memoryProposals(t, s, tokens[0])
	if len(left) != 1 || left[0].Note != "Old" || decide(tokens[0], left[0].ID, "false") != http.StatusOK || len(memoryProposals(t, s, tokens[0])) != 0 {
		t.Fatalf("left = %+v", left)
	}

	w = developerAPIRequest(s, tokens[0], "GET", "/api/v1/memory/index", "", nil)
	if !strings.Contains(w.Body.String(), "Preferences/Style") || !strings.Contains(w.Body.String(), "[shared] Team/Deploy") {
		t.Fatalf("index: %s", w.Body)
	}
}

// Tidying changes nothing by itself.
func TestMemoryMeditateOnlyProposes(t *testing.T) {
	provider := &chatRunProvider{responses: []*service.LLMResponse{{Finished: true, Content: `{"changes":[{"action":"delete","note":"B","reason":"same as A"},{"action":"delete","note":"Ghost"}]}`}}}
	s, tokens, conversation := chatRunFixture(t, provider)
	withMemoryAssets(t)
	base, _ := memoryVaultBase(service.DefaultWorkspaceID)
	vault, me := memoryvault.Vault{Base: base}, memoryvault.Scope{Name: "me", Dir: "users/" + conversation.OwnerUserID}
	for _, name := range []string{"A", "B"} {
		if _, _, err := vault.Write(me, name, "Same fact.", memoryvault.WriteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	w := developerAPIRequest(s, tokens[0], "POST", "/api/v1/memory/meditate", `{"vault":"me","model":"runprov/model"}`, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"proposed":1`) {
		t.Fatalf("meditate: %d %s", w.Code, w.Body)
	}
	if _, err := vault.Read(me, "B"); err != nil {
		t.Fatal("a note was deleted without approval")
	}
	p := memoryProposals(t, s, tokens[0])
	if w := developerAPIRequest(s, tokens[0], "POST", "/api/v1/memory/proposals/"+p[0].ID, `{"approve":true}`, nil); w.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	if _, err := vault.Read(me, "B"); err == nil {
		t.Fatal("approved deletion did not happen")
	}
}

// Personal notes stay out of runs other people read, and the index lists what
// a run can open.
func TestMemoryPersonalScopeAndIndex(t *testing.T) {
	assets := withMemoryAssets(t)
	s := &Server{agentStore: memoryAgentStore{agents: map[string]*service.Agent{"a1": {ID: "a1", Name: "helper"}}}}
	ctx := contextWithAgentID(nonHostToolContext(t, "u1", "w1", "r1", "s1", "memory_write", "memory_read", "memory_propose"), "a1")
	memoryCall(t, s, ctx, "memory_write", map[string]any{"note": "Likes", "content": "Tea", "scope": "me"})
	memoryCall(t, s, ctx, "memory_write", map[string]any{"note": "Role", "content": "Helps"})
	if _, err := os.Stat(filepath.Join(assets, "memory", "w1", "users", "u1", "Likes.md")); err != nil {
		t.Fatal(err)
	}
	all := func(string) bool { return true }
	index := s.memoryIndexPrompt(ctx, all)
	if !strings.Contains(index, "[me] Likes") || !strings.Contains(index, "[self] Role") {
		t.Fatalf("index = %q", index)
	}
	if s.memoryIndexPrompt(ctx, func(string) bool { return false }) != "" {
		t.Fatal("index given to a run without memory_read")
	}
	channel := contextWithChannelRun(ctx, channelRunInfo{channelID: "c"})
	if strings.Contains(s.memoryIndexPrompt(channel, all), "Likes") {
		t.Fatal("personal notes listed in a channel")
	}
	if _, err := s.dispatchBuiltinTool(channel, "memory_read", map[string]any{"note": "Likes", "scope": "me"}); err == nil {
		t.Fatal("personal note read in a channel")
	}
	memoryCall(t, s, ctx, "memory_propose", map[string]any{"action": "delete", "note": "Role", "reason": "done"})
	base, _ := memoryVaultBase("w1")
	list, err := listMemoryProposals(base, "u1")
	if err != nil || len(list) != 1 || list[0].Vault != "agent:a1" {
		t.Fatalf("proposals = %+v %v", list, err)
	}
	s.removeUserMemory("u1")
	if list, _ := listMemoryProposals(base, "u1"); len(list) != 0 {
		t.Fatal("proposals outlived the account")
	}
}

// Past chats only lead to proposals for the person's own notes, whatever
// scope the model names, and only the person's chats are read.
func TestMemoryRuminate(t *testing.T) {
	provider := &chatRunProvider{responses: []*service.LLMResponse{{Finished: true, Content: `{"changes":[
		{"scope":"shared","action":"create","note":"Style","content":"Short answers.","reason":"2 chats: keep it short"},
		{"action":"delete","note":"Style"}]}`}}}
	s, tokens, conversation := chatRunFixture(t, provider)
	withMemoryAssets(t)
	if w := chatRunRequest(s, tokens[0], "POST", "/"+conversation.ID+"/messages", `{"messages":[{"role":"assistant","data":{"content":"LONG ANSWER"}},{"role":"tool","data":{"content":"OUTSIDE TEXT","tool_call_id":"x"}},{"role":"user","data":{"content":"keep it short"}},{"role":"user","data":{"content":"<goal-reminder>go on</goal-reminder>"}}]}`, nil); w.Code >= 300 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	ruminate := func(token, body string) (int, memoryLearnResult) {
		w := developerAPIRequest(s, token, "POST", "/api/v1/memory/ruminate", body, nil)
		var out memoryLearnResult
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if code, _ := ruminate(tokens[1], `{"model":"runprov/model"}`); code != http.StatusBadRequest || len(provider.requests) != 0 {
		t.Fatalf("an account without chats: %d, %d calls", code, len(provider.requests))
	}
	code, result := ruminate(tokens[0], `{"model":"runprov/model"}`)
	if code != http.StatusOK || result.Proposed != 1 || result.Skipped != 1 || result.Read != 1 || result.Before != "" || len(result.Saved) != 0 {
		t.Fatalf("ruminate: %d %+v", code, result)
	}
	prompt, _ := json.Marshal(provider.requests[0])
	if text := string(prompt); !strings.Contains(text, "keep it short") || !strings.Contains(text, "LONG ANSWER") || strings.Contains(text, "OUTSIDE TEXT") || strings.Contains(text, "goal-reminder") {
		t.Fatalf("model read: %s", text)
	}
	if p := memoryProposals(t, s, tokens[0]); len(p) != 1 || p[0].Vault != memoryVaultMe {
		t.Fatalf("proposals: %+v", p)
	}
	// Reading on from the oldest chat finds nothing more.
	if code, _ := ruminate(tokens[0], `{"model":"runprov/model","before":"`+conversation.ID+`"}`); code != http.StatusBadRequest {
		t.Fatalf("older chats: %d", code)
	}
}
