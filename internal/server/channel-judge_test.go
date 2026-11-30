package server

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/rakunlabs/at/internal/service/llm/systemone"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

// fakeChannelJudge answers each question by the first rule whose substring
// it contains; unmatched questions get def.
type fakeChannelJudge struct {
	mu    sync.Mutex
	rules map[string]float64
	def   float64
	err   error
	calls int
	// delay holds every answer, like a slow model.
	delay time.Duration
}

func (j *fakeChannelJudge) Noul(_ context.Context, _ string, questions map[string]string) (map[string]float64, error) {
	time.Sleep(j.delay)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.calls++
	if j.err != nil {
		return nil, j.err
	}
	out := map[string]float64{}
	for id, q := range questions {
		out[id] = j.def
		for needle, p := range j.rules {
			if strings.Contains(q, needle) {
				out[id] = p
				break
			}
		}
	}
	return out, nil
}

func TestNoulProbability(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want float64
		ok   bool
	}{
		{map[string]any{"noul": 0.83}, 0.83, true},
		{map[string]any{"probability": 0.2}, 0.2, true},
		{0.4, 0.4, true},
		{map[string]any{"choice": "x"}, 0, false},
		{map[string]any{"noul": 1.4}, 0, false},
	} {
		got, ok := noulProbability(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("noulProbability(%v) = %v %v", tc.in, got, ok)
		}
	}
}

func TestChannelAnswerMentions(t *testing.T) {
	a := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: "a"}
	b := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: "b"}
	u := service.ChannelRef{Kind: service.ChannelMemberUser, ID: "u"}
	names := map[service.ChannelRef]string{a: "QA Tester", b: "reviewer", u: "ayse"}
	got := channelAnswerMentions("Done. @QA-Tester please rerun; thanks @Reviewer. mail me at x@reviewer.com, `@reviewer` and @ayse.", []service.ChannelRef{a, b, u}, names)
	if len(got) != 3 || got[0] != a || got[1] != b || got[2] != u {
		t.Fatalf("mentions: %v", got)
	}
	if got := channelAnswerMentions("no handles here", []service.ChannelRef{a}, names); len(got) != 0 {
		t.Fatalf("unexpected: %v", got)
	}
}

func TestChannelRouteRules(t *testing.T) {
	s := &Server{}
	a := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: "a"}
	b := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: "b"}
	names := map[service.ChannelRef]string{a: "alpha", b: "beta", {Kind: "user", ID: "u"}: "ayse"}
	ch := &service.Channel{Kind: service.ChannelPublic, Members: []service.ChannelMember{
		{Kind: "user", ID: "u"}, {Kind: "agent", ID: "a", AutoReply: true}, {Kind: "agent", ID: "b", AutoReply: false},
	}}
	msg := &service.ChannelMessage{ID: "m2", AuthorKind: "user", AuthorID: "u", Content: "how is the deploy going?"}

	// Alone with one auto-reply agent, no judge: the rule picks it.
	if r := s.channelRoute(t.Context(), nil, names, ch, nil, msg); r.By != "rule:alone" || len(r.Picked) != 1 || r.Picked[0] != a {
		t.Fatalf("alone rule: %+v", r)
	}
	// A second person: no judge means nobody.
	ch.Members = append(ch.Members, service.ChannelMember{Kind: "user", ID: "v"})
	if r := s.channelRoute(t.Context(), nil, names, ch, nil, msg); r.By != "none" || len(r.Picked) != 0 {
		t.Fatalf("two people without judge: %+v", r)
	}
	// A reply in a thread where alpha answered continues with alpha.
	thread := &service.ChannelMessage{ID: "m3", ThreadRootID: "m1", AuthorKind: "user", AuthorID: "u", Content: "and the logs?"}
	history := []service.ChannelMessage{{ID: "m1", AuthorKind: "user", AuthorID: "u", Status: "posted"}, {ID: "m2", AuthorKind: "agent", AuthorID: "a", Status: "posted"}}
	if r := s.channelRoute(t.Context(), nil, names, ch, history, thread); r.By != "rule:reply" || r.Picked[0] != a {
		t.Fatalf("reply rule: %+v", r)
	}
	// Only auto-reply agents are candidates, even when the judge loves beta.
	ch.Members[2].AutoReply = true
	judge := &fakeChannelJudge{rules: map[string]float64{"needs an answer": 0.9, "@beta": 0.95, "@alpha": 0.2}}
	r := s.channelRoute(t.Context(), judge, names, ch, nil, msg)
	if r.By != "judge" || len(r.Picked) != 1 || r.Picked[0] != b {
		t.Fatalf("judge pick: %+v", r)
	}
	// Small talk needs no agent.
	judge.rules["needs an answer"] = 0.1
	if r := s.channelRoute(t.Context(), judge, names, ch, nil, msg); len(r.Picked) != 0 || r.Reason != "does not need an agent" {
		t.Fatalf("small talk: %+v", r)
	}
	// A failing judge falls back to the rules, which pick nobody with two people.
	judge.err = errors.New("upstream 503")
	if r := s.channelRoute(t.Context(), judge, names, ch, nil, msg); r.By != "none" || !strings.Contains(r.Reason, "judge failed") {
		t.Fatalf("judge failure: %+v", r)
	}
}

func TestChannelAddressees(t *testing.T) {
	s := &Server{}
	a := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: "a"}
	b := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: "b"}
	names := map[service.ChannelRef]string{a: "atlas", b: "ada", {Kind: "user", ID: "u"}: "ayse"}
	msg := &service.ChannelMessage{AuthorKind: "user", AuthorID: "u", Content: "@atlas when an error comes in, ask @ada to analyse it"}

	// One mention never asks the judge.
	judge := &fakeChannelJudge{def: 0}
	if addr, ref, routing := s.channelAddressees(t.Context(), judge, names, nil, msg, []service.ChannelRef{a}); len(addr) != 1 || ref != nil || routing != nil || judge.calls != 0 {
		t.Fatalf("single mention: %v %v %v calls=%d", addr, ref, routing, judge.calls)
	}
	// Two mentions: atlas is asked, ada only named.
	judge.rules = map[string]float64{"asks @atlas": 0.9, "asks @ada": 0.1}
	addr, ref, routing := s.channelAddressees(t.Context(), judge, names, nil, msg, []service.ChannelRef{a, b})
	if len(addr) != 1 || addr[0] != a || len(ref) != 1 || ref[0] != b || routing.By != "judge" {
		t.Fatalf("addressees: %v %v %+v", addr, ref, routing)
	}
	// No judge, a failing judge, or a judge reading nobody as asked: everyone runs.
	for _, j := range []channelJudge{nil, &fakeChannelJudge{err: errors.New("down")}, &fakeChannelJudge{def: 0.1}} {
		addr, ref, routing := s.channelAddressees(t.Context(), j, names, nil, msg, []service.ChannelRef{a, b})
		if len(addr) != 2 || len(ref) != 0 || routing.By != "fallback" {
			t.Fatalf("fail-open: %v %v %+v", addr, ref, routing)
		}
	}
}

// scriptedChannelProvider answers per agent (identified by a ROLE= marker in
// its system prompt) with scripted responses, in order.
type scriptedChannelProvider struct {
	mu      sync.Mutex
	scripts map[string][]*service.LLMResponse
	calls   map[string]int
	tools   map[string][]service.Tool
	last    map[string][]service.Message
}

func (p *scriptedChannelProvider) Chat(_ context.Context, _ string, messages []service.Message, tools []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
	role := "unknown"
	for _, m := range messages {
		if text, _ := m.Content.(string); m.Role == "system" {
			if i := strings.Index(text, "ROLE="); i >= 0 {
				role = strings.Fields(text[i:])[0]
			}
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls == nil {
		p.calls, p.tools = map[string]int{}, map[string][]service.Tool{}
	}
	p.tools[role] = tools
	if p.last == nil {
		p.last = map[string][]service.Message{}
	}
	p.last[role] = messages
	n := p.calls[role]
	p.calls[role]++
	script := p.scripts[role]
	if n >= len(script) {
		return &service.LLMResponse{Content: "(" + role + " has nothing more)", Finished: true}, nil
	}
	return script[n], nil
}

func (p *scriptedChannelProvider) count(role string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[role]
}

func (p *scriptedChannelProvider) offered(role, tool string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, t := range p.tools[role] {
		if t.Name == tool {
			return true
		}
	}
	return false
}

type channelScenario struct {
	f       machineFixture
	browser context.Context
	llm     *scriptedChannelProvider
	agents  map[string]*service.Agent
	ch      *service.Channel
}

func newChannelScenario(t *testing.T, kind string, roles ...string) *channelScenario {
	t.Helper()
	f := newMachineFixture(t)
	if _, err := f.store.CreateProvider(f.ctx, service.ProviderRecord{Key: "test", Config: config.LLMConfig{Type: "openai", Model: "test", APIKey: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	llm := &scriptedChannelProvider{scripts: map[string][]*service.LLMResponse{}}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) { return llm, nil }
	f.s.channelHub = newChannelHub()
	admin, _ := service.AccessPrincipalFromContext(f.ctx)
	browser := service.WithAccessPrincipal(t.Context(), admin)
	sc := &channelScenario{f: f, browser: browser, llm: llm, agents: map[string]*service.Agent{}}
	refs := []service.ChannelRef{}
	for _, role := range roles {
		a, err := f.store.CreateAgent(f.ctx, service.Agent{Name: role, Config: service.AgentConfig{Provider: "test", Model: "test", SystemPrompt: "ROLE=" + role}})
		if err != nil {
			t.Fatal(err)
		}
		sc.agents[role] = a
		refs = append(refs, service.ChannelRef{Kind: service.ChannelMemberAgent, ID: a.ID})
	}
	ch, err := f.store.CreateChannel(browser, service.Channel{Kind: kind, Name: "team"}, refs)
	if err != nil {
		t.Fatal(err)
	}
	sc.ch = ch
	return sc
}

func (sc *channelScenario) post(t *testing.T, content, thread string, mention ...string) (service.ChannelMessage, []service.ChannelMessage) {
	t.Helper()
	refs := []map[string]string{}
	for _, role := range mention {
		refs = append(refs, map[string]string{"kind": "agent", "id": sc.agents[role].ID})
	}
	w := channelRequest(t, sc.browser, sc.f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{"content": content, "mentions": refs, "thread_root_id": thread}, map[string]string{"id": sc.ch.ID})
	if w.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Message service.ChannelMessage   `json:"message"`
		Runs    []service.ChannelMessage `json:"runs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out.Message, out.Runs
}

// settle waits until no agent message in the channel is running and the
// count of agent messages has stopped changing.
func (sc *channelScenario) settle(t *testing.T, thread string) []service.ChannelMessage {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	last := -1
	stable := 0
	for time.Now().Before(deadline) {
		q := service.ChannelMessageQuery{Limit: 100}
		if thread != "" {
			q.ThreadRootID = thread
		}
		list, err := sc.f.store.ListChannelMessages(sc.browser, sc.ch.ID, q)
		if err != nil {
			t.Fatal(err)
		}
		running := false
		for _, m := range list {
			running = running || m.Status == service.ChannelMessageRun
		}
		if !running && len(list) == last {
			stable++
			if stable >= 5 {
				return list
			}
		} else {
			stable = 0
		}
		last = len(list)
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("channel did not settle")
	return nil
}

func agentAnswers(list []service.ChannelMessage, id string) []service.ChannelMessage {
	var out []service.ChannelMessage
	for _, m := range list {
		if m.AuthorKind == service.ChannelMemberAgent && m.AuthorID == id {
			out = append(out, m)
		}
	}
	return out
}

// TestChannelOnlyAddressedAgentRuns: "@atlas … ask @ada" runs atlas only;
// ada is stored as referenced.
func TestChannelOnlyAddressedAgentRuns(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "atlas", "ada")
	sc.f.s.channelJudgeOverride = &fakeChannelJudge{rules: map[string]float64{"asks @atlas": 0.92, "asks @ada": 0.08}}
	msg, runs := sc.post(t, "@atlas when an error comes in, ask @ada to analyse it", "", "atlas", "ada")
	if len(runs) != 1 || runs[0].AuthorID != sc.agents["atlas"].ID {
		t.Fatalf("runs: %+v", runs)
	}
	sc.settle(t, msg.ID)
	stored, err := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Referenced) != 1 || stored.Referenced[0].ID != sc.agents["ada"].ID || stored.Routing == nil || stored.Routing.By != "judge" {
		t.Fatalf("stored decision: %+v %+v", stored.Referenced, stored.Routing)
	}
	if sc.llm.count("ROLE=ada") != 0 {
		t.Fatal("referenced agent ran")
	}
	// A run called by name by a person must answer: no pass tool.
	if sc.llm.offered("ROLE=atlas", channelPassToolName) {
		t.Fatal("pass offered to a mentioned agent")
	}
}

// TestChannelAgentsHandOffWithHopLimit: reviewer hands work to tester by
// mention, tester answers back, and the ping-pong stops at the hop limit
// without a person.
func TestChannelAgentsHandOffWithHopLimit(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "reviewer", "tester")
	ping := func(to string) *service.LLMResponse {
		return &service.LLMResponse{Content: "done, @" + to + " your turn", Finished: true}
	}
	sc.llm.scripts["ROLE=reviewer"] = []*service.LLMResponse{ping("tester"), ping("tester"), ping("tester"), ping("tester")}
	sc.llm.scripts["ROLE=tester"] = []*service.LLMResponse{ping("reviewer"), ping("reviewer"), ping("reviewer"), ping("reviewer")}
	msg, _ := sc.post(t, "@reviewer please review the diff", "", "reviewer")
	list := sc.settle(t, msg.ID)

	var hops []int
	for _, m := range list {
		if m.AuthorKind == service.ChannelMemberAgent {
			hops = append(hops, m.Hop)
			if m.Status != service.ChannelMessagePosted {
				t.Fatalf("agent message %+v", m)
			}
		}
	}
	// hop 1 reviewer → 2 tester → 3 reviewer → 4 tester, then nobody.
	if len(hops) != service.ChannelMaxHop || hops[len(hops)-1] != service.ChannelMaxHop {
		t.Fatalf("hops: %v", hops)
	}
	if got := len(agentAnswers(list, sc.agents["tester"].ID)); got != 2 {
		t.Fatalf("tester answered %d times", got)
	}
	// Agents woken by another agent may pass.
	if !sc.llm.offered("ROLE=tester", channelPassToolName) {
		t.Fatal("pass not offered to an agent woken by another agent")
	}
	// A person writing again starts a fresh count.
	sc.llm.scripts["ROLE=reviewer"] = append(sc.llm.scripts["ROLE=reviewer"], &service.LLMResponse{Content: "ok", Finished: true})
	again, runs := sc.post(t, "@reviewer one more thing", msg.ID, "reviewer")
	if len(runs) != 1 || runs[0].Hop != 1 || again.Hop != 0 {
		t.Fatalf("person resets hop: %+v %+v", again, runs)
	}
	sc.settle(t, msg.ID)
}

// TestChannelRouterAndPass: a message nobody mentioned goes to the
// auto-reply agent the judge picks; an agent with nothing to add passes and
// leaves no visible message.
func TestChannelRouterAndPass(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "billing", "infra")
	for _, role := range []string{"billing", "infra"} {
		if err := sc.f.store.SetChannelAgentAutoReply(sc.browser, sc.ch.ID, sc.agents[role].ID, true); err != nil {
			t.Fatal(err)
		}
	}
	sc.f.s.channelJudgeOverride = &fakeChannelJudge{rules: map[string]float64{"needs an answer": 0.9, "@billing": 0.8, "@infra": 0.7}}
	sc.llm.scripts["ROLE=billing"] = []*service.LLMResponse{{Content: "Invoice #12 was charged twice; refund issued.", Finished: true}}
	sc.llm.scripts["ROLE=infra"] = []*service.LLMResponse{{ToolCalls: []service.ToolCall{{ID: "p1", Name: channelPassToolName, Arguments: map[string]any{"reason": "billing question"}}}}}

	msg, runs := sc.post(t, "why was I charged twice?", "")
	if len(runs) != 2 {
		t.Fatalf("router runs: %+v", runs)
	}
	list := sc.settle(t, msg.ID)
	if got := agentAnswers(list, sc.agents["infra"].ID); len(got) != 0 {
		t.Fatalf("passed answer visible: %+v", got)
	}
	billing := agentAnswers(list, sc.agents["billing"].ID)
	if len(billing) != 1 || billing[0].Status != service.ChannelMessagePosted {
		t.Fatalf("billing answer: %+v", billing)
	}
	if !sc.llm.offered("ROLE=infra", channelPassToolName) {
		t.Fatal("router-picked agent was not offered pass")
	}
	root, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, msg.ID)
	if root.ReplyCount != 1 || root.Routing == nil || root.Routing.By != "judge" || len(root.Routing.Picked) != 2 {
		t.Fatalf("root after pass: replies=%d routing=%+v", root.ReplyCount, root.Routing)
	}

	// Small talk: nobody runs.
	sc.f.s.channelJudgeOverride = &fakeChannelJudge{rules: map[string]float64{"needs an answer": 0.05}, def: 0.9}
	_, runs = sc.post(t, "good morning everyone!", "")
	if len(runs) != 0 {
		t.Fatalf("small talk woke agents: %+v", runs)
	}
	// The router can be switched off for the workspace.
	if _, err := sc.f.store.SaveChannelSettings(sc.browser, service.ChannelSettings{RouterEnabled: false}); err != nil {
		t.Fatal(err)
	}
	sc.f.s.channelJudgeOverride = &fakeChannelJudge{def: 0.99}
	if _, runs = sc.post(t, "another question", ""); len(runs) != 0 {
		t.Fatalf("router off still routed: %+v", runs)
	}
}

// TestChannelPostDoesNotWaitForJudge: a slow judge does not hold the post
// response; the answer still starts once the decision is made.
func TestChannelPostDoesNotWaitForJudge(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "billing")
	if err := sc.f.store.SetChannelAgentAutoReply(sc.browser, sc.ch.ID, sc.agents["billing"].ID, true); err != nil {
		t.Fatal(err)
	}
	prev := channelPostDecisionWait
	channelPostDecisionWait = 50 * time.Millisecond
	t.Cleanup(func() { channelPostDecisionWait = prev })
	sc.f.s.channelJudgeOverride = &fakeChannelJudge{def: 0.9, delay: 600 * time.Millisecond}
	sc.llm.scripts["ROLE=billing"] = []*service.LLMResponse{{Content: "Refund issued.", Finished: true}}

	start := time.Now()
	msg, runs := sc.post(t, "why was I charged twice?", "")
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("post waited for the judge: %s", took)
	}
	if len(runs) != 0 {
		t.Fatalf("runs before the decision: %+v", runs)
	}
	var got []service.ChannelMessage
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(30 * time.Millisecond) {
		list, err := sc.f.store.ListChannelMessages(sc.browser, sc.ch.ID, service.ChannelMessageQuery{ThreadRootID: msg.ID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if got = agentAnswers(list, sc.agents["billing"].ID); len(got) == 1 && got[0].Status == service.ChannelMessagePosted {
			break
		}
	}
	if len(got) != 1 || got[0].Status != service.ChannelMessagePosted {
		t.Fatalf("answer after detached decision: %+v", got)
	}
	root, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, msg.ID)
	if root.Routing == nil || root.Routing.By != "judge" {
		t.Fatalf("routing not stored: %+v", root.Routing)
	}
}

// TestChannelSilenceByCalledness: an agent a person called by name may not
// stay silent (the loop asks again and records that no answer came), while
// one the router brought in passes when it says nothing.
func TestChannelSilenceByCalledness(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "quiet")
	sc.llm.scripts["ROLE=quiet"] = []*service.LLMResponse{{Content: "", Finished: true}, {Content: "", Finished: true}, {Content: "", Finished: true}}
	_, runs := sc.post(t, "@quiet status?", "", "quiet")
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	got := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if got.Status != service.ChannelMessagePosted || !strings.Contains(got.Content, "[No final reply]") || sc.llm.count("ROLE=quiet") != 2 {
		t.Fatalf("mentioned agent stayed silent: %+v calls=%d", got, sc.llm.count("ROLE=quiet"))
	}

	if err := sc.f.store.SetChannelAgentAutoReply(sc.browser, sc.ch.ID, sc.agents["quiet"].ID, true); err != nil {
		t.Fatal(err)
	}
	sc.f.s.channelJudgeOverride = &fakeChannelJudge{def: 0.9}
	_, runs = sc.post(t, "anyone?", "")
	if len(runs) != 1 {
		t.Fatalf("router runs: %+v", runs)
	}
	got = waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if got.Status != service.ChannelMessagePassed {
		t.Fatalf("router-picked silence: %+v", got)
	}
}

// TestChannelApprovalCard: an agent in a channel asks for a tool that needs
// confirmation; a card appears on its message, a channel member who is not
// the poster cannot decide, the poster approves and the tool runs; a second
// call is declined and the agent is told so.
func TestChannelApprovalCard(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic)
	agent, err := sc.f.store.CreateAgent(sc.f.ctx, service.Agent{Name: "ops", Config: service.AgentConfig{
		Provider: "test", Model: "test", SystemPrompt: "ROLE=ops",
		BuiltinTools: []string{"task_list"}, ConfirmationRequiredTools: []string{"task_list"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sc.agents["ops"] = agent
	// Decisions reach the waiting run through the database notification, as
	// they would from another replica.
	hubCtx, stopHub := context.WithCancel(t.Context())
	defer stopHub()
	sc.f.s.channelHub.start(hubCtx, sc.f.store)
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: agent.ID}, {Kind: service.ChannelMemberUser, ID: sc.f.member}}); err != nil {
		t.Fatal(err)
	}
	call := func(id string) *service.LLMResponse {
		return &service.LLMResponse{ToolCalls: []service.ToolCall{{ID: id, Name: "task_list", Arguments: map[string]any{"status": "open"}}}}
	}
	sc.llm.scripts["ROLE=ops"] = []*service.LLMResponse{call("c1"), call("c2"), {Content: "Listed the tasks; the second listing was declined.", Finished: true}}

	_, runs := sc.post(t, "@ops list open tasks", "", "ops")
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	waitCard := func(status string) *service.ChannelApprovalCard {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			msg, err := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, runs[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if msg.Approval != nil && msg.Approval.Status == status {
				return msg.Approval
			}
			time.Sleep(20 * time.Millisecond)
		}
		msg, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, runs[0].ID)
		t.Fatalf("no %s card: %+v", status, msg.Approval)
		return nil
	}
	decide := func(ctx context.Context, id string, approve bool) int {
		w := channelRequest(t, ctx, sc.f.s.DecideChannelApprovalAPI, http.MethodPost, "/", map[string]any{"approve": approve}, map[string]string{"id": id})
		return w.Code
	}

	card := waitCard(service.ChannelApprovalPending)
	if card.Tool != "task_list" || !strings.Contains(card.Arguments, "open") {
		t.Fatalf("card: %+v", card)
	}
	member, _, err := sc.f.store.ResolveWorkspaceAccess(t.Context(), sc.f.workspace, sc.f.member, "")
	if err != nil {
		t.Fatal(err)
	}
	if code := decide(service.WithAccessPrincipal(t.Context(), member), card.ID, true); code != http.StatusNotFound {
		t.Fatalf("another member decided: %d", code)
	}
	if code := decide(sc.browser, card.ID, true); code != http.StatusOK {
		t.Fatalf("approve: %d", code)
	}
	second := waitCard(service.ChannelApprovalPending)
	if second.ID == card.ID {
		t.Fatal("second call reused the first card")
	}
	if code := decide(sc.browser, second.ID, false); code != http.StatusOK {
		t.Fatalf("deny: %d", code)
	}
	if code := decide(sc.browser, second.ID, true); code != http.StatusConflict {
		t.Fatalf("decided twice: %d", code)
	}
	answer := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if answer.Status != service.ChannelMessagePosted || answer.Approval == nil || answer.Approval.Status != service.ChannelApprovalDenied {
		t.Fatalf("answer: %+v card %+v", answer, answer.Approval)
	}
	// The model saw the tool result of the approved call and the refusal of the declined one.
	sc.llm.mu.Lock()
	defer sc.llm.mu.Unlock()
	if sc.llm.calls["ROLE=ops"] != 3 {
		t.Fatalf("model calls: %d", sc.llm.calls["ROLE=ops"])
	}
}

// TestChannelJudgeProductionPath: with a real System 1 provider configured
// (no override), the judge is resolved under the poster's identity and
// decides who answers. Before the fix the request context carried no
// execution identity and the judge silently never ran.
func TestChannelJudgeProductionPath(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "atlas", "ada")
	var calls atomic.Int32
	laya := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Questions map[string]any `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		answers := map[string]any{}
		for id, q := range req.Questions {
			text, _ := q.(map[string]any)["instructions"].(string)
			p := 0.05
			if strings.Contains(text, "@atlas") {
				p = 0.95
			}
			answers[id] = map[string]any{"noul": p}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers})
	}))
	defer laya.Close()
	if _, err := sc.f.store.CreateProvider(sc.f.ctx, service.ProviderRecord{Key: "judge", Config: config.LLMConfig{Type: "systemone", BaseURL: laya.URL}}); err != nil {
		t.Fatal(err)
	}
	llm := sc.llm
	sc.f.s.providerFactory = func(cfg config.LLMConfig) (service.LLMProvider, error) {
		if cfg.Type == "systemone" {
			return systemone.New(cfg.APIKey, cfg.Model, cfg.BaseURL, "", false, nil)
		}
		return llm, nil
	}
	if _, err := sc.f.store.SaveChannelSettings(sc.browser, service.ChannelSettings{JudgeProvider: "judge", RouterEnabled: true}); err != nil {
		t.Fatal(err)
	}
	msg, runs := sc.post(t, "@atlas when an error comes in, ask @ada to analyse it", "", "atlas", "ada")
	if calls.Load() == 0 {
		t.Fatal("the configured judge was never called")
	}
	if len(runs) != 1 || runs[0].AuthorID != sc.agents["atlas"].ID {
		t.Fatalf("runs: %+v", runs)
	}
	sc.settle(t, msg.ID)
	stored, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, msg.ID)
	if stored.Routing == nil || stored.Routing.By != "judge" {
		t.Fatalf("routing: %+v", stored.Routing)
	}
}

// TestChannelJudgeChatFallback: a judge provider that cannot take System 1
// decisions (ChatGPT sign-in, any chat-only provider) answers through its
// chat model instead of failing with "operation not supported by provider".
func TestChannelJudgeChatFallback(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "atlas", "ada")
	sc.llm.mu.Lock()
	sc.llm.scripts["unknown"] = []*service.LLMResponse{{Content: "```json\n{\"a0\": 0.92, \"a1\": \"10%\"}\n```", Finished: true}}
	sc.llm.mu.Unlock()
	if _, err := sc.f.store.SaveChannelSettings(sc.browser, service.ChannelSettings{JudgeProvider: "test", RouterEnabled: true}); err != nil {
		t.Fatal(err)
	}
	msg, runs := sc.post(t, "@atlas when an error comes in, ask @ada to analyse it", "", "atlas", "ada")
	sc.settle(t, msg.ID)
	stored, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, msg.ID)
	if stored.Routing == nil || stored.Routing.By != "judge" {
		t.Fatalf("routing: %+v", stored.Routing)
	}
	if len(runs) != 1 || runs[0].AuthorID != sc.agents["atlas"].ID {
		t.Fatalf("runs: %+v", runs)
	}
}

func TestParseChatJudgeScores(t *testing.T) {
	got, err := parseChatJudgeScores("Sure: {\"need\": 0.7, \"c0\": \"85%\", \"c1\": {\"noul\": 0.1}, \"bad\": \"x\"}")
	if err != nil || got["need"] != 0.7 || got["c0"] != 0.85 || got["c1"] != 0.1 || len(got) != 3 {
		t.Fatalf("scores = %v, %v", got, err)
	}
	if _, err := parseChatJudgeScores("no json here"); err == nil {
		t.Fatal("non-JSON accepted")
	}
}
