package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func TestDeveloperCommandGrants(t *testing.T) {
	tests := []struct {
		command, grant string
	}{
		{"go test ./...", "go *"},
		{"  npm run build ", "npm *"},
		{"$(rm -rf /)", "$(rm -rf /)"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := developerApprovalFor(tt.command); got != tt.grant {
			t.Errorf("developerApprovalFor(%q) = %q, want %q", tt.command, got, tt.grant)
		}
	}
	grants := []string{"go *", "make lint"}
	allowed := map[string]bool{
		"go test ./...":          true,
		"go":                     true,
		"gofmt -l .":             false, // a prefix grant is a whole word
		"go test && rm -rf /":    false, // never covers chaining
		"go test | tee out":      false,
		"go test > out":          false,
		"go test\nrm -rf /":      false,
		"make lint":              true,
		"make lint && make test": false,
		"make test":              false,
	}
	for command, want := range allowed {
		if got := developerCommandApproved(grants, command); got != want {
			t.Errorf("developerCommandApproved(%q) = %v, want %v", command, got, want)
		}
	}
	d := &channelDeveloper{grants: grants}
	if d.needsApproval("dev_read_file", nil) || !d.needsApproval("dev_bash_kill", map[string]any{"job_id": "x"}) {
		t.Fatal("only shell tools ask")
	}
	if d.needsApproval("dev_bash", map[string]any{"command": "go vet ./..."}) || !d.needsApproval("dev_bash", map[string]any{"command": "rm -rf /"}) {
		t.Fatal("grants decide dev_bash")
	}
	if d.grantFor("dev_bash_kill", nil) != "" {
		t.Fatal("stopping a job never offers a standing grant")
	}
}

// fakeDeveloperSpace records the dev_* calls a channel run made.
type fakeDeveloperSpace struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeDeveloperSpace) exec(_ context.Context, name string, args map[string]any, project string) (developerToolResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := name + "@" + project
	if command, ok := args["command"].(string); ok {
		call += ":" + command
	}
	f.calls = append(f.calls, call)
	switch name {
	case "dev_clone":
		return developerToolResult{Project: "shop", Output: "Cloned into project \"shop\"."}, nil
	case "dev_git_commit":
		return developerToolResult{Project: project, Output: "Committed abc123."}, nil
	}
	return developerToolResult{Project: project, Output: "ok"}, nil
}

func (f *fakeDeveloperSpace) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// TestChannelDeveloperTools: an agent with Developer Space tools clones a
// repository, asks before a command, is allowed "go *" for the thread, runs
// the next go command without asking, commits, and a follow-up in the same
// thread starts on the cloned project. Agents without the switch get no
// dev_* tools.
func TestChannelDeveloperTools(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "plain")
	agent, err := sc.f.store.CreateAgent(sc.f.ctx, service.Agent{Name: "coder", Config: service.AgentConfig{
		Provider: "test", Model: "test", SystemPrompt: "ROLE=coder", DeveloperTools: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	sc.agents["coder"] = agent
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: agent.ID}}); err != nil {
		t.Fatal(err)
	}
	space := &fakeDeveloperSpace{}
	sc.f.s.channelDeveloperExec = space.exec
	hubCtx, stopHub := context.WithCancel(t.Context())
	defer stopHub()
	sc.f.s.channelHub.start(hubCtx, sc.f.store)

	call := func(id, name string, args map[string]any) *service.LLMResponse {
		return &service.LLMResponse{ToolCalls: []service.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	sc.llm.scripts["ROLE=coder"] = []*service.LLMResponse{
		call("c1", "dev_clone", map[string]any{"remote": "git@github.com:acme/shop.git"}),
		call("c2", "dev_bash", map[string]any{"command": "go test ./..."}),
		call("c3", "dev_bash", map[string]any{"command": "go vet ./..."}),
		call("c4", "dev_git_commit", map[string]any{"message": "fix: tests", "all": true}),
		{Content: "Committed on main in shop; please push it from Developer Spaces.", Finished: true},
		// Follow-up in the thread.
		call("c5", "dev_git_status", map[string]any{}),
		{Content: "Clean.", Finished: true},
	}

	msg, runs := sc.post(t, "@coder clone acme/shop and fix the tests", "", "coder")
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}

	var card *service.ChannelApprovalCard
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && card == nil {
		m, err := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, runs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if m.Approval != nil && m.Approval.Status == service.ChannelApprovalPending {
			card = m.Approval
		}
		time.Sleep(20 * time.Millisecond)
	}
	if card == nil {
		t.Fatal("no approval card for dev_bash")
	}
	if card.Tool != "dev_bash" || !strings.Contains(card.Arguments, "go test") || card.AllowGrant != "go *" {
		t.Fatalf("card: %+v", card)
	}
	if got := space.seen(); len(got) != 1 || got[0] != "dev_clone@:" && got[0] != "dev_clone@" {
		t.Fatalf("command ran before approval: %v", got)
	}
	w := channelRequest(t, sc.browser, sc.f.s.DecideChannelApprovalAPI, http.MethodPost, "/", map[string]any{"approve": true, "remember": true}, map[string]string{"id": card.ID})
	if w.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", w.Code, w.Body.String())
	}

	answer := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if answer.Status != service.ChannelMessagePosted || !strings.Contains(answer.Content, "push it") {
		t.Fatalf("answer: %+v", answer)
	}
	if !sc.llm.offered("ROLE=coder", "dev_bash") || !sc.llm.offered("ROLE=coder", "dev_git_commit") {
		t.Fatal("developer tools not offered")
	}
	want := []string{"dev_clone@", "dev_bash@shop:go test ./...", "dev_bash@shop:go vet ./...", "dev_git_commit@shop"}
	if got := space.seen(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	// Only one card: go vet was covered by the grant.
	final, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, runs[0].ID)
	if final.Approval == nil || final.Approval.ID != card.ID || !final.Approval.Remember {
		t.Fatalf("card after run: %+v", final.Approval)
	}
	state, err := sc.f.store.GetChannelDeveloperState(sc.browser, sc.ch.ID, msg.ID)
	if err != nil || state.Project != "shop" || len(state.Approvals) != 1 || state.Approvals[0] != "go *" {
		t.Fatalf("thread state: %+v %v", state, err)
	}

	// A follow-up in the thread continues on the cloned project.
	_, runs = sc.post(t, "@coder is it clean now?", msg.ID, "coder")
	if len(runs) != 1 {
		t.Fatalf("follow-up runs: %+v", runs)
	}
	waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if got := space.seen(); got[len(got)-1] != "dev_git_status@shop" {
		t.Fatalf("follow-up project: %v", got)
	}
	sc.llm.mu.Lock()
	var system string
	for _, m := range sc.llm.last["ROLE=coder"] {
		if m.Role == "system" {
			system, _ = m.Content.(string)
		}
	}
	sc.llm.mu.Unlock()
	if !strings.Contains(system, `project "shop"`) || !strings.Contains(system, "go *") {
		t.Fatalf("follow-up prompt lacks the thread state: %s", system)
	}

	// Another member's state for the same thread is separate.
	member, _, err := sc.f.store.ResolveWorkspaceAccess(t.Context(), sc.f.workspace, sc.f.member, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: sc.f.member}}); err != nil {
		t.Fatal(err)
	}
	other, err := sc.f.store.GetChannelDeveloperState(service.WithAccessPrincipal(t.Context(), member), sc.ch.ID, msg.ID)
	if err != nil || other.Project != "" || len(other.Approvals) != 0 {
		t.Fatalf("another member sees the grants: %+v %v", other, err)
	}

	// An agent without the switch gets no developer tools.
	sc.llm.scripts["ROLE=plain"] = []*service.LLMResponse{{Content: "hi", Finished: true}}
	_, runs = sc.post(t, "@plain hello", "", "plain")
	waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if sc.llm.offered("ROLE=plain", "dev_bash") {
		t.Fatal("developer tools offered without the agent switch")
	}
}

// TestChannelDeveloperSpaces: a person picks their own Developer Spaces for
// a channel; agent runs answering them use those spaces (main space and the
// attached set ride the context), the prompt mentions the attached spaces,
// and nobody can choose a space that is not theirs.
func TestChannelDeveloperSpaces(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "plain")
	agent, err := sc.f.store.CreateAgent(sc.f.ctx, service.Agent{Name: "coder", Config: service.AgentConfig{
		Provider: "test", Model: "test", SystemPrompt: "ROLE=coder", DeveloperTools: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	sc.agents["coder"] = agent
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: agent.ID}}); err != nil {
		t.Fatal(err)
	}
	build, err := sc.f.store.CreateDeveloperSpace(sc.browser, service.DeveloperSpace{Name: "Build"})
	if err != nil {
		t.Fatal(err)
	}
	laptop, err := sc.f.store.CreateDeveloperSpace(sc.browser, service.DeveloperSpace{Name: "Laptop"})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seen []string
	sc.f.s.channelDeveloperExec = func(ctx context.Context, name string, args map[string]any, project string) (developerToolResult, error) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, name+"@"+developerSpaceFromContext(ctx)+"+"+strings.Join(developerSpaceSetFromContext(ctx), ","))
		return developerToolResult{Output: "ok"}, nil
	}

	put := func(body map[string]any) *httptest.ResponseRecorder {
		return channelRequest(t, sc.browser, sc.f.s.ChannelDeveloperSpacesAPI, http.MethodPut, "/", body, map[string]string{"id": sc.ch.ID})
	}
	if w := put(map[string]any{"space": "nope", "spaces": []string{}}); w.Code != http.StatusBadRequest {
		t.Fatalf("foreign main space accepted: %d %s", w.Code, w.Body)
	}
	if w := put(map[string]any{"developer_mcp": []string{"foreign/echo"}}); w.Code != 400 {
		t.Fatalf("foreign MCP accepted: %s", w.Body)
	}
	if w := put(map[string]any{"developer_mcp": []string{}}); w.Code != 200 || !strings.Contains(w.Body.String(), `"developer_mcp":[]`) {
		t.Fatalf("empty selection lost: %s", w.Body)
	}
	plain := sc.f.s.newChannelDeveloper(sc.browser, sc.agents["plain"], sc.ch.ID, "")
	if plain == nil || plain.mcp == nil {
		t.Fatal("MCP-only selection reverted to inheritance")
	}
	if w := put(map[string]any{"space": build.ID, "spaces": []string{"nope"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("foreign attached space accepted: %d %s", w.Code, w.Body)
	}
	if w := put(map[string]any{"space": build.ID, "spaces": []string{laptop.ID, build.ID, laptop.ID}}); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	w := channelRequest(t, sc.browser, sc.f.s.ChannelDeveloperSpacesAPI, http.MethodGet, "/", nil, map[string]string{"id": sc.ch.ID})
	if !strings.Contains(w.Body.String(), `"space":"`+build.ID+`"`) || !strings.Contains(w.Body.String(), `"spaces":["`+laptop.ID+`"]`) {
		t.Fatalf("stored spaces: %s", w.Body)
	}

	sc.llm.scripts["ROLE=coder"] = []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{{ID: "c1", Name: "dev_git_status", Arguments: map[string]any{"space": "Laptop"}}}},
		{Content: "Clean.", Finished: true},
	}
	_, runs := sc.post(t, "@coder status on my laptop", "", "coder")
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	mu.Lock()
	got := strings.Join(seen, "|")
	mu.Unlock()
	if got != "dev_git_status@"+build.ID+"+"+laptop.ID {
		t.Fatalf("calls = %q", got)
	}
	// A space deleted since it was chosen is dropped; a deleted main space
	// falls back to the default one.
	if err := sc.f.store.DeleteDeveloperSpace(sc.browser, laptop.ID); err != nil {
		t.Fatal(err)
	}
	if space, spaces := sc.f.s.liveDeveloperSpaces(sc.browser, build.ID, []string{laptop.ID}); space != build.ID || len(spaces) != 0 {
		t.Fatalf("live spaces = %q %v", space, spaces)
	}
	if space, _ := sc.f.s.liveDeveloperSpaces(sc.browser, laptop.ID, nil); space != "" {
		t.Fatalf("deleted main space kept: %q", space)
	}
	if !sc.llm.offered("ROLE=coder", "dev_spaces") {
		t.Fatal("dev_spaces not offered")
	}
	sc.llm.mu.Lock()
	var system string
	for _, m := range sc.llm.last["ROLE=coder"] {
		if m.Role == "system" {
			system, _ = m.Content.(string)
		}
	}
	sc.llm.mu.Unlock()
	if !strings.Contains(system, "dev_spaces lists them") {
		t.Fatalf("prompt does not mention the attached spaces: %s", system)
	}
}
