package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

// channelRequest calls a channel handler as the given principal context.
func channelRequest(t *testing.T, ctx context.Context, h http.HandlerFunc, method, path string, body any, params map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = strings.NewReader(string(raw))
	} else {
		reader = strings.NewReader("")
	}
	r := httptest.NewRequest(method, path, reader).WithContext(ctx)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range params {
		r.SetPathValue(k, v)
	}
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func waitChannelMessage(t *testing.T, store service.ChannelStorer, ctx context.Context, channelID, messageID string) *service.ChannelMessage {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		msg, err := store.GetChannelMessage(ctx, channelID, messageID)
		if err != nil {
			t.Fatal(err)
		}
		if msg.Status != service.ChannelMessageRun {
			return msg
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("agent message %s still running", messageID)
	return nil
}

// TestChannelMentionRunsAgentAsPoster drives a mention end to end against
// PostgreSQL: the agent's answer lands in the mention's thread, the model
// sees the earlier conversation labelled by author, and cost is attributed
// to the person who mentioned it with source "channels".
func TestChannelMentionRunsAgentAsPoster(t *testing.T) {
	f := newMachineFixture(t)
	if _, err := f.store.CreateProvider(f.ctx, service.ProviderRecord{Key: "test", Config: config.LLMConfig{Type: "openai", Model: "test", APIKey: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	llm := &fakeObsProvider{responses: []*service.LLMResponse{{Content: "Looks good to me.", Finished: true}}}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) { return llm, nil }
	agent, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "reviewer", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "You review code."}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.channelHub = newChannelHub()
	costs := &recordingCostStore{}
	f.s.costEventStore = costs

	// Browser requests carry the access principal, not an execution binding.
	admin, ok := service.AccessPrincipalFromContext(f.ctx)
	if !ok {
		t.Fatal("fixture has no principal")
	}
	browser := service.WithAccessPrincipal(t.Context(), admin)

	w := channelRequest(t, browser, f.s.CreateChannelAPI, http.MethodPost, "/api/v1/channels",
		map[string]any{"kind": "public", "name": "dev", "members": []map[string]string{{"kind": "agent", "id": agent.ID}}}, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var ch service.Channel
	_ = json.Unmarshal(w.Body.Bytes(), &ch)
	if len(ch.Members) != 2 {
		t.Fatalf("members: %+v", ch.Members)
	}
	names := map[string]string{}
	for _, m := range ch.Members {
		names[m.Kind] = m.Name
	}
	if names["agent"] != "reviewer" || names["user"] != "machine-admin" {
		t.Fatalf("member names: %v", names)
	}

	post := func(body map[string]any) map[string]json.RawMessage {
		t.Helper()
		w := channelRequest(t, browser, f.s.PostChannelMessageAPI, http.MethodPost, "/api/v1/channels/"+ch.ID+"/messages", body, map[string]string{"id": ch.ID})
		if w.Code != http.StatusCreated {
			t.Fatalf("post: %d %s", w.Code, w.Body.String())
		}
		var out map[string]json.RawMessage
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	if out := post(map[string]any{"content": "I pushed the fix for the login bug."}); string(out["runs"]) != "[]" {
		t.Fatalf("message without mentions started runs: %s", out["runs"])
	}
	out := post(map[string]any{"content": "@reviewer can you check it?", "mentions": []map[string]string{{"kind": "agent", "id": agent.ID}}})
	var trigger service.ChannelMessage
	var runs []service.ChannelMessage
	_ = json.Unmarshal(out["message"], &trigger)
	_ = json.Unmarshal(out["runs"], &runs)
	if len(runs) != 1 || runs[0].AuthorID != agent.ID || runs[0].ThreadRootID != trigger.ID || runs[0].Status != service.ChannelMessageRun {
		t.Fatalf("runs: %+v", runs)
	}

	answer := waitChannelMessage(t, f.store, browser, ch.ID, runs[0].ID)
	if answer.Status != service.ChannelMessagePosted || answer.Content != "Looks good to me." {
		t.Fatalf("answer: %+v", answer)
	}

	// The model saw the channel addendum, the earlier message as context and
	// the mention as the task.
	llm.mu.Lock()
	request := llm.requests[0]
	llm.mu.Unlock()
	var system, transcript string
	for _, m := range request {
		text, _ := m.Content.(string)
		if m.Role == "system" {
			system += text
		} else {
			transcript += m.Role + ": " + text + "\n"
		}
	}
	if !strings.Contains(system, "You review code.") || !strings.Contains(system, "#dev") || !strings.Contains(system, "You are reviewer, mentioned as @reviewer.") || !strings.Contains(system, "People: @machine-admin.") {
		t.Fatalf("system prompt: %s", system)
	}
	if !strings.Contains(transcript, "[machine-admin]: I pushed the fix") || !strings.Contains(transcript, "[machine-admin]: @reviewer can you check it?") {
		t.Fatalf("transcript: %s", transcript)
	}

	// Cost is the poster's, under the channels source.
	events := costs.snapshot()
	if len(events) == 0 {
		t.Fatal("no cost event recorded")
	}
	for _, e := range events {
		if e.UserID != admin.UserID || e.Source != "channels" || e.AgentID != agent.ID {
			t.Fatalf("cost attribution: %+v", e)
		}
	}
}

// TestChannelMentionFailsVisibly covers a run that cannot start: the agent
// has no provider, so the answer ends failed with a reason instead of
// staying "running".
func TestChannelMentionFailsVisibly(t *testing.T) {
	f := newMachineFixture(t)
	agent, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "broken"})
	if err != nil {
		t.Fatal(err)
	}
	f.s.channelHub = newChannelHub()
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	ch, err := f.store.OpenDirectMessage(browser, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	w := channelRequest(t, browser, f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{
		"content": "hello", "mentions": []map[string]string{{"kind": "agent", "id": agent.ID}},
	}, map[string]string{"id": ch.ID})
	var out struct {
		Runs []service.ChannelMessage `json:"runs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Runs) != 1 {
		t.Fatalf("runs: %s", w.Body.String())
	}
	got := waitChannelMessage(t, f.store, browser, ch.ID, out.Runs[0].ID)
	if got.Status != service.ChannelMessageFailed || !strings.Contains(got.Error, "provider") {
		t.Fatalf("failed run: %+v", got)
	}
}

func TestChannelHandlersHideForeignChannels(t *testing.T) {
	f := newMachineFixture(t)
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	private, err := f.store.CreateChannel(browser, service.Channel{Kind: service.ChannelPrivate, Name: "secret"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	member, _, err := f.store.ResolveWorkspaceAccess(t.Context(), f.workspace, f.member, "")
	if err != nil {
		t.Fatal(err)
	}
	other := service.WithAccessPrincipal(t.Context(), member)
	for _, tc := range []struct {
		h      http.HandlerFunc
		method string
		body   any
	}{
		{f.s.GetChannelAPI, http.MethodGet, nil},
		{f.s.ListChannelMessagesAPI, http.MethodGet, nil},
		{f.s.PostChannelMessageAPI, http.MethodPost, map[string]any{"content": "hi"}},
		{f.s.JoinChannelAPI, http.MethodPost, nil},
	} {
		w := channelRequest(t, other, tc.h, tc.method, "/", tc.body, map[string]string{"id": private.ID})
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s foreign private channel: %d %s", tc.method, w.Code, w.Body.String())
		}
	}
	if w := channelRequest(t, other, f.s.ListChannelMessagesAPI, http.MethodGet, "/?bogus=1", nil, map[string]string{"id": private.ID}); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown query parameter: %d", w.Code)
	}
}

func TestChannelHubDispatch(t *testing.T) {
	h := newChannelHub()
	a := h.add("ws-a")
	b := h.add("ws-b")
	a.set([]string{"c1"}, true)
	h.dispatch(service.ChannelEvent{Type: service.ChannelEventMessageCreated, WorkspaceID: "ws-a", ChannelID: "c1"})
	h.dispatch(service.ChannelEvent{Type: service.ChannelEventMessageCreated, WorkspaceID: "ws-a", ChannelID: "c2"})
	h.dispatch(service.ChannelEvent{Type: service.ChannelEventMessageCreated, WorkspaceID: "ws-b", ChannelID: "c1"})
	h.dispatch(service.ChannelEvent{Type: service.ChannelEventChannelUpdated, WorkspaceID: "ws-a", ChannelID: "c9"})
	h.dispatch(service.ChannelEvent{Type: channelEventResync})
	if len(a.events) != 3 || len(b.events) != 1 {
		t.Fatalf("delivered a=%d b=%d", len(a.events), len(b.events))
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := h.registerRun("m1", cancel)
	defer stop()
	h.dispatch(service.ChannelEvent{Type: service.ChannelEventRunCancel, MessageID: "m1"})
	if ctx.Err() == nil {
		t.Fatal("run cancel did not reach the run")
	}

	// A full queue drops events and asks for a resync instead of blocking.
	slow := h.add("ws-a")
	slow.set([]string{"c1"}, true)
	for i := 0; i < cap(slow.events)+10; i++ {
		h.dispatch(service.ChannelEvent{Type: service.ChannelEventMessageCreated, WorkspaceID: "ws-a", ChannelID: "c1"})
	}
	if !slow.takeOverflow() {
		t.Fatal("overflow not recorded")
	}
}

func TestMergeChannelTurns(t *testing.T) {
	got := mergeChannelTurns([]service.Message{
		{Role: "user", Content: "[a]: one"}, {Role: "user", Content: "[b]: two"},
		{Role: "assistant", Content: "x"}, {Role: "assistant", Content: "y"},
	})
	if len(got) != 2 || got[0].Content != "[a]: one\n\n[b]: two" || got[1].Content != "x\n\ny" {
		t.Fatalf("merged: %+v", got)
	}
}

// TestChannelHubAcrossReplicas runs two hubs against one database, as two
// replicas would: a message posted through either reaches a socket on the
// other through PostgreSQL NOTIFY.
func TestChannelHubAcrossReplicas(t *testing.T) {
	f := newMachineFixture(t)
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	ch, err := f.store.CreateChannel(browser, service.Channel{Kind: service.ChannelPublic, Name: "replicas"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a, b := newChannelHub(), newChannelHub()
	a.start(ctx, f.store)
	b.start(ctx, f.store)
	sub := b.add(f.workspace)
	sub.set([]string{ch.ID}, true)

	// The listeners connect asynchronously; post until one is delivered.
	deadline := time.After(10 * time.Second)
	for {
		msg, err := f.store.PostChannelMessage(browser, service.ChannelMessage{ChannelID: ch.ID, Content: "ping"})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case ev := <-sub.events:
			if ev.Type != service.ChannelEventMessageCreated || ev.MessageID != msg.ID || ev.ChannelID != ch.ID {
				t.Fatalf("event: %+v", ev)
			}
			return
		case <-time.After(200 * time.Millisecond):
		case <-deadline:
			t.Fatal("no event delivered across hubs")
		}
	}
}

// TestChannelMultiAgentContext: two agents in one channel. Each run is told
// which agent it is, the other agent's earlier answer is marked as an agent's
// (information, not instructions), and one message mentioning both starts two
// separate runs that each answer with their own reply.
func TestChannelMultiAgentContext(t *testing.T) {
	f := newMachineFixture(t)
	if _, err := f.store.CreateProvider(f.ctx, service.ProviderRecord{Key: "test", Config: config.LLMConfig{Type: "openai", Model: "test", APIKey: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	llm := &channelEchoProvider{}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) { return llm, nil }
	reviewer, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "reviewer", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=reviewer"}})
	if err != nil {
		t.Fatal(err)
	}
	tester, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "QA Tester", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=tester"}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.channelHub = newChannelHub()
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	ch, err := f.store.CreateChannel(browser, service.Channel{Kind: service.ChannelPublic, Name: "release"},
		[]service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: reviewer.ID}, {Kind: service.ChannelMemberAgent, ID: tester.ID}})
	if err != nil {
		t.Fatal(err)
	}
	post := func(content string, mentions ...*service.Agent) []service.ChannelMessage {
		t.Helper()
		refs := []map[string]string{}
		for _, a := range mentions {
			refs = append(refs, map[string]string{"kind": "agent", "id": a.ID})
		}
		w := channelRequest(t, browser, f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{"content": content, "mentions": refs}, map[string]string{"id": ch.ID})
		var out struct {
			Runs []service.ChannelMessage `json:"runs"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		for _, r := range out.Runs {
			waitChannelMessage(t, f.store, browser, ch.ID, r.ID)
		}
		return out.Runs
	}

	// The tester answers first, in a thread under the mention.
	first := post("@QA-Tester run the smoke tests", tester)
	if len(first) != 1 {
		t.Fatalf("tester run: %+v", first)
	}
	// Then one message for both; the tester's earlier answer is context.
	// Replying in the same thread keeps it in view.
	w := channelRequest(t, browser, f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{
		"content": "@reviewer review the diff, @QA-Tester rerun the failing test", "thread_root_id": first[0].ThreadRootID,
		"mentions": []map[string]string{{"kind": "agent", "id": reviewer.ID}, {"kind": "agent", "id": tester.ID}},
	}, map[string]string{"id": ch.ID})
	var both struct {
		Runs []service.ChannelMessage `json:"runs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &both)
	if len(both.Runs) != 2 {
		t.Fatalf("two agents mentioned, runs: %s", w.Body.String())
	}
	answers := map[string]string{}
	for _, r := range both.Runs {
		msg := waitChannelMessage(t, f.store, browser, ch.ID, r.ID)
		if msg.Status != service.ChannelMessagePosted {
			t.Fatalf("run failed: %+v", msg)
		}
		answers[msg.AuthorID] = msg.Content
	}
	// Each answer came from its own agent's run (its own system prompt).
	if answers[reviewer.ID] != "answer from ROLE=reviewer" || answers[tester.ID] != "answer from ROLE=tester" {
		t.Fatalf("answers mixed up: %v", answers)
	}

	reviewerSystem, reviewerTranscript := llm.requestFor("ROLE=reviewer")
	if !strings.Contains(reviewerSystem, "You are reviewer, mentioned as @reviewer.") ||
		!strings.Contains(reviewerSystem, "Other agents: @QA-Tester.") ||
		!strings.Contains(reviewerSystem, "do only the part meant for @reviewer") ||
		strings.Contains(reviewerSystem, "Other agents: @reviewer") {
		t.Fatalf("reviewer system prompt: %s", reviewerSystem)
	}
	// The tester's earlier answer is labelled as an agent's; people are not.
	if !strings.Contains(reviewerTranscript, "[QA Tester (agent)]: answer from ROLE=tester") ||
		!strings.Contains(reviewerTranscript, "[machine-admin]: @reviewer review the diff") ||
		strings.Contains(reviewerTranscript, "[machine-admin (agent)]") {
		t.Fatalf("reviewer transcript: %s", reviewerTranscript)
	}
	testerSystem, testerTranscript := llm.requestFor("ROLE=tester")
	if !strings.Contains(testerSystem, "You are QA Tester, mentioned as @QA-Tester.") || !strings.Contains(testerSystem, "Other agents: @reviewer.") {
		t.Fatalf("tester system prompt: %s", testerSystem)
	}
	// To the tester its own earlier answer is its own turn, not a quote.
	if !strings.Contains(testerTranscript, "assistant: answer from ROLE=tester") || strings.Contains(testerTranscript, "(agent)]: answer from ROLE=tester") {
		t.Fatalf("tester transcript: %s", testerTranscript)
	}
}

// channelEchoProvider answers with the role marker from the agent's system
// prompt and remembers the last request per role, so a test can tell which
// agent's run produced which answer.
type channelEchoProvider struct {
	mu   sync.Mutex
	last map[string][]service.Message
}

func (p *channelEchoProvider) Chat(_ context.Context, _ string, messages []service.Message, _ []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
	role := "unknown"
	for _, m := range messages {
		if text, _ := m.Content.(string); m.Role == "system" {
			if i := strings.Index(text, "ROLE="); i >= 0 {
				role = strings.Fields(text[i:])[0]
			}
		}
	}
	p.mu.Lock()
	if p.last == nil {
		p.last = map[string][]service.Message{}
	}
	p.last[role] = append([]service.Message(nil), messages...)
	p.mu.Unlock()
	return &service.LLMResponse{Content: "answer from " + role, Finished: true}, nil
}

func (p *channelEchoProvider) requestFor(role string) (system, transcript string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.last[role] {
		text, _ := m.Content.(string)
		if m.Role == "system" {
			system += text
		} else {
			transcript += m.Role + ": " + text + "\n"
		}
	}
	return system, transcript
}

// TestChannelHistoryIncludesThreadAnswers: a mention in a channel is answered
// in a thread, so the next mention from the timeline must still see that
// answer (as the agent's own turn), and a long newest message is shortened
// rather than leaving the agent with no history.
func TestChannelHistoryIncludesThreadAnswers(t *testing.T) {
	f := newMachineFixture(t)
	if _, err := f.store.CreateProvider(f.ctx, service.ProviderRecord{Key: "test", Config: config.LLMConfig{Type: "openai", Model: "test", APIKey: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	llm := &channelEchoProvider{}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) { return llm, nil }
	tester, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "tester", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=tester"}})
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "reviewer", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=reviewer"}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.channelHub = newChannelHub()
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	ch, err := f.store.CreateChannel(browser, service.Channel{Kind: service.ChannelPublic, Name: "memory"},
		[]service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: tester.ID}, {Kind: service.ChannelMemberAgent, ID: reviewer.ID}})
	if err != nil {
		t.Fatal(err)
	}
	post := func(content string, mentions ...*service.Agent) {
		t.Helper()
		refs := []map[string]string{}
		for _, a := range mentions {
			refs = append(refs, map[string]string{"kind": "agent", "id": a.ID})
		}
		w := channelRequest(t, browser, f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{"content": content, "mentions": refs}, map[string]string{"id": ch.ID})
		var out struct {
			Runs []service.ChannelMessage `json:"runs"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if len(out.Runs) != len(mentions) {
			t.Fatalf("runs: %s", w.Body.String())
		}
		for _, r := range out.Runs {
			if msg := waitChannelMessage(t, f.store, browser, ch.ID, r.ID); msg.Status != service.ChannelMessagePosted {
				t.Fatalf("run failed: %+v", msg)
			}
		}
	}

	post("@tester run the smoke tests", tester)
	post("@reviewer look at the diff", reviewer)
	post("@tester what did you find?", tester)
	_, transcript := llm.requestFor("ROLE=tester")
	if !strings.Contains(transcript, "[machine-admin]: @tester run the smoke tests\nassistant: answer from ROLE=tester") {
		t.Fatalf("own thread answer missing: %s", transcript)
	}
	if !strings.Contains(transcript, "[reviewer (agent)]: answer from ROLE=reviewer") {
		t.Fatalf("other agent's thread answer missing: %s", transcript)
	}

	post(strings.Repeat("x", channelHistoryBytes+4096))
	post("@tester summarise", tester)
	_, transcript = llm.requestFor("ROLE=tester")
	if !strings.Contains(transcript, strings.TrimPrefix(channelClippedNote, "\n")) {
		t.Fatalf("long newest message was not shortened: %.200s", transcript)
	}
	if len(transcript) > channelHistoryBytes+1024 {
		t.Fatalf("history exceeds budget: %d bytes", len(transcript))
	}
}

// TestChannelNotes: members edit the notes with a version check, every agent
// run gets them in its system prompt, and an agent can update them (written
// as the agent).
func TestChannelNotes(t *testing.T) {
	f := newMachineFixture(t)
	if _, err := f.store.CreateProvider(f.ctx, service.ProviderRecord{Key: "test", Config: config.LLMConfig{Type: "openai", Model: "test", APIKey: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	llm := &channelNotesProvider{}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) { return llm, nil }
	scribe, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "scribe", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=scribe"}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.channelHub = newChannelHub()
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	ch, err := f.store.CreateChannel(browser, service.Channel{Kind: service.ChannelPublic, Name: "notes"}, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: scribe.ID}})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{"id": ch.ID}

	w := channelRequest(t, browser, f.s.GetChannelNotesAPI, http.MethodGet, "/", nil, ids)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"version":0`) {
		t.Fatalf("empty notes: %d %s", w.Code, w.Body.String())
	}
	w = channelRequest(t, browser, f.s.SaveChannelNotesAPI, http.MethodPut, "/", map[string]any{"content": "Answer in Turkish.", "version": 0}, ids)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"version":1`) {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if w = channelRequest(t, browser, f.s.SaveChannelNotesAPI, http.MethodPut, "/", map[string]any{"content": "stale", "version": 0}, ids); w.Code != http.StatusConflict {
		t.Fatalf("stale save: %d", w.Code)
	}

	w = channelRequest(t, browser, f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{
		"content": "@scribe remember that releases are on Fridays", "mentions": []map[string]string{{"kind": "agent", "id": scribe.ID}},
	}, ids)
	var out struct {
		Runs []service.ChannelMessage `json:"runs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Runs) != 1 {
		t.Fatalf("runs: %s", w.Body.String())
	}
	if msg := waitChannelMessage(t, f.store, browser, ch.ID, out.Runs[0].ID); msg.Status != service.ChannelMessagePosted {
		t.Fatalf("run: %+v", msg)
	}
	if !strings.Contains(llm.system(), "<channel_notes>\nAnswer in Turkish.\n</channel_notes>") {
		t.Fatalf("notes not in system prompt: %s", llm.system())
	}
	notes, err := f.store.GetChannelNotes(browser, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if notes.Content != "Answer in Turkish.\n- Releases are on Fridays." || notes.UpdatedByKind != service.ChannelMemberAgent || notes.UpdatedByID != scribe.ID || notes.Version != 2 {
		t.Fatalf("agent update: %+v", notes)
	}
}

// channelNotesProvider calls channel_notes_update once, then answers.
type channelNotesProvider struct {
	mu   sync.Mutex
	sys  string
	done bool
}

func (p *channelNotesProvider) Chat(_ context.Context, _ string, messages []service.Message, tools []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range messages {
		if text, _ := m.Content.(string); m.Role == "system" {
			p.sys = text
		}
	}
	if !p.done {
		for _, tool := range tools {
			if tool.Name == channelNotesToolName {
				p.done = true
				return &service.LLMResponse{ToolCalls: []service.ToolCall{{ID: "c1", Name: channelNotesToolName, Arguments: map[string]any{"content": "Answer in Turkish.\n- Releases are on Fridays."}}}}, nil
			}
		}
	}
	return &service.LLMResponse{Content: "Noted.", Finished: true}, nil
}

func (p *channelNotesProvider) system() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sys
}

func TestChannelRecallTerms(t *testing.T) {
	got := channelRecallTerms("@ops-bot Kubernetes migration'ı ne zaman yapıyorduk? https://x.io/a bir de 2024")
	want := []string{"kuberne", "yapıyor", "migrati", "zaman"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("terms = %v, want %v", got, want)
	}
	if got := channelRecallTerms("tamam, teşekkürler!"); len(got) != 0 {
		t.Fatalf("stopwords only: %v", got)
	}
}

// TestChannelRecall: a subject discussed before the history window is
// brought back into the prompt when a new message returns to it, and an
// unrelated message brings nothing.
func TestChannelRecall(t *testing.T) {
	f := newMachineFixture(t)
	if _, err := f.store.CreateProvider(f.ctx, service.ProviderRecord{Key: "test", Config: config.LLMConfig{Type: "openai", Model: "test", APIKey: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	llm := &channelNotesProvider{done: true}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) { return llm, nil }
	ops, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "ops", Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=ops"}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.channelHub = newChannelHub()
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	ch, err := f.store.CreateChannel(browser, service.Channel{Kind: service.ChannelPublic, Name: "recall"}, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: ops.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PostChannelMessage(browser, service.ChannelMessage{ChannelID: ch.ID, Content: "We decided to run the postgres migration on the staging cluster every Friday."}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < channelHistoryMessages+5; i++ {
		if _, err := f.store.PostChannelMessage(browser, service.ChannelMessage{ChannelID: ch.ID, Content: fmt.Sprintf("lunch order number %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(content string) string {
		t.Helper()
		w := channelRequest(t, browser, f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{
			"content": content, "mentions": []map[string]string{{"kind": "agent", "id": ops.ID}},
		}, map[string]string{"id": ch.ID})
		var out struct {
			Runs []service.ChannelMessage `json:"runs"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if len(out.Runs) != 1 {
			t.Fatalf("runs: %s", w.Body.String())
		}
		waitChannelMessage(t, f.store, browser, ch.ID, out.Runs[0].ID)
		return llm.system()
	}
	sys := ask("@ops when does the staging migration happen?")
	if !strings.Contains(sys, "## Earlier in this channel") || !strings.Contains(sys, "postgres migration on the staging cluster every Friday") {
		t.Fatalf("recall missing: %s", sys)
	}
	if sys := ask("@ops what is the weather like?"); strings.Contains(sys, "## Earlier in this channel") {
		t.Fatalf("unrelated message recalled: %s", sys)
	}
}
