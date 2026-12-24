package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/store/postgres"
)

// chatRunProvider answers with a scripted sequence and can hold one call open
// until released, so a test can observe the run while it is live.
type chatRunProvider struct {
	mu        sync.Mutex
	responses []*service.LLMResponse
	requests  [][]service.Message
	tools     [][]service.Tool
	gate      chan struct{}
	entered   chan struct{}
}

func (p *chatRunProvider) Chat(ctx context.Context, _ string, messages []service.Message, tools []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
	p.mu.Lock()
	call := len(p.requests)
	p.requests = append(p.requests, messages)
	p.tools = append(p.tools, tools)
	gate, entered := p.gate, p.entered
	p.mu.Unlock()
	if call == 0 && gate != nil {
		close(entered)
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if call >= len(p.responses) {
		return &service.LLMResponse{Content: "out of script", Finished: true}, nil
	}
	return p.responses[call], nil
}

func (p *chatRunProvider) Proxy(http.ResponseWriter, *http.Request, string) error { return nil }

func chatRunRequest(s *Server, token, method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/at/api/v1/chats/conversations"+path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-AT-Workspace-ID", service.DefaultWorkspaceID)
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.server.ServeHTTP(w, r)
	return w
}

func chatRunFixture(t *testing.T, p *chatRunProvider) (*Server, []string, service.PlaygroundConversation) {
	t.Helper()
	s, _, tokens := playgroundFixture(t)
	s.providerMu.Lock()
	s.providers = map[string]ProviderInfo{"runprov": {provider: p, providerType: "openai", models: []string{"model"}}}
	s.providerMu.Unlock()
	// The workspace policy decides which tools a run may use; allow built-ins.
	policyRequest := func(method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/at/api/v1/workspaces/"+service.DefaultWorkspaceID+"/execution-policy", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+tokens[0])
		r.Header.Set("X-AT-Workspace-ID", service.DefaultWorkspaceID)
		w := httptest.NewRecorder()
		s.server.ServeHTTP(w, r)
		return w
	}
	var current struct {
		Policy service.ExecutionPolicy `json:"policy"`
	}
	if w := policyRequest(http.MethodGet, ""); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &current) != nil {
		t.Fatalf("read policy: %d %s", w.Code, w.Body)
	}
	if w := policyRequest(http.MethodPut, fmt.Sprintf(`{"mode":"trusted_host","version":%d,"allow_all_tools":true}`, current.Policy.Version)); w.Code != 200 {
		t.Fatalf("policy: %d %s", w.Code, w.Body)
	}
	w := playgroundRequest(s, tokens[0], "POST", "", `{"title":"Run","system_prompt":"be brief","provider_key":"runprov","model":"model","config":{"background":true,"builtin_tools":["current_time","todo_write"],"frontend_tools":["todo_write","todo_read","question"]}}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var c service.PlaygroundConversation
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"user","data":{"content":"what time is it?"}}]}`); w.Code != 201 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	return s, tokens, c
}

func TestChatBackgroundRunAnswersSavedTranscript(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{{ID: "call-1", Name: "current_time", Arguments: map[string]any{}}}, FinishReason: "tool_calls", Usage: service.Usage{PromptTokens: 10, CompletionTokens: 2}},
		{Content: "It is now.", FinishReason: "stop", Finished: true, Usage: service.Usage{PromptTokens: 20, CompletionTokens: 3}},
	}}
	s, tokens, c := chatRunFixture(t, p)

	w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{"trace_id":"chats-turn-test"}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0001"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("run: %d %s", w.Code, w.Body)
	}
	for _, event := range []string{`"type":"status"`, `"type":"tool_start"`, `"type":"message"`, `"content":"It is now."`} {
		if !strings.Contains(w.Body.String(), event) {
			t.Fatalf("missing %s: %s", event, w.Body)
		}
	}

	// The model saw the system prompt and the saved question. The browser todo
	// list replaces the server todo built-in; the question prompt is offered.
	encoded, _ := json.Marshal(p.requests[0])
	for _, want := range []string{"be brief", "what time is it?"} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("request missing %q: %s", want, encoded)
		}
	}
	names := map[string]int{}
	for _, tool := range p.tools[0] {
		names[tool.Name]++
	}
	if names["current_time"] != 1 || names["todo_write"] != 1 || names["todo_read"] != 1 || names["question"] != 1 {
		t.Fatalf("offered tools: %v", names)
	}
	if second, _ := json.Marshal(p.requests[1]); !strings.Contains(string(second), "call-1") {
		t.Fatalf("tool result not sent back: %s", second)
	}

	stored := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
	roles := []string{}
	for _, m := range stored {
		roles = append(roles, m.Role)
	}
	if strings.Join(roles, ",") != "user,assistant,tool,assistant" {
		t.Fatalf("stored roles: %v", roles)
	}
	if stored[3].Data["content"] != "It is now." || stored[1].Data["at_usage"] == nil || stored[2].Data["tool_call_id"] != "call-1" {
		t.Fatalf("stored transcript: %+v", stored)
	}

	// The receipt is released once the run finishes.
	status := chatRunRequest(s, tokens[0], "GET", "/"+c.ID+"/run", "", nil)
	if status.Code != 200 || !strings.Contains(status.Body.String(), `"run":null`) {
		t.Fatalf("status after run: %d %s", status.Code, status.Body)
	}
	// Another account cannot start a run on the conversation.
	if w := chatRunRequest(s, tokens[1], "POST", "/"+c.ID+"/run", `{}`, nil); w.Code != 404 {
		t.Fatalf("foreign run: %d %s", w.Code, w.Body)
	}
}

// TestChatBackgroundRunQueuedMessages: messages written while a background
// run works are stored on the server. One queued during the run joins it at
// the next step; one queued after it ended starts the next run by itself,
// with no page attached.
func TestChatBackgroundRunQueuedMessages(t *testing.T) {
	p := &chatRunProvider{
		responses: []*service.LLMResponse{
			{Content: "first answer", FinishReason: "stop", Finished: true},
			{Content: "answered the queued message", FinishReason: "stop", Finished: true},
			{Content: "answered the late message", FinishReason: "stop", Finished: true},
		},
		gate: make(chan struct{}), entered: make(chan struct{}),
	}
	s, tokens, c := chatRunFixture(t, p)
	if _, ok := s.chatAgentStore(); !ok {
		t.Skip("queued messages need the postgres store")
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/queue", `{"content":"x"}`, nil); w.Code != 201 {
		t.Fatalf("queue before any run: %d %s", w.Code, w.Body)
	}
	// The message queued with no run started one; wait for it to finish.
	waitMessages := func(want int, last string) []service.PlaygroundMessage {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			stored := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
			if len(stored) >= want && stored[len(stored)-1].Data["content"] == last {
				return stored
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %d messages ending with %q: %+v", want, last, stored)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	<-p.entered
	// The page goes away; a message written now waits on the server.
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/queue", `{"content":"also do this"}`, nil); w.Code != 201 {
		t.Fatalf("queue during run: %d %s", w.Code, w.Body)
	}
	if w := chatRunRequest(s, tokens[1], "POST", "/"+c.ID+"/queue", `{"content":"not yours"}`, nil); w.Code != 404 {
		t.Fatalf("foreign queue: %d %s", w.Code, w.Body)
	}
	close(p.gate)
	// x → first answer, then the queued message joins the same run.
	stored := waitMessages(4, "answered the queued message")
	if stored[len(stored)-2].Data["content"] != "also do this" || stored[len(stored)-3].Data["content"] != "first answer" {
		t.Fatalf("queued message not delivered in order: %+v", stored)
	}
	// After the run ended: a new message starts the next run by itself.
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/queue", `{"content":"one more thing"}`, nil); w.Code != 201 {
		t.Fatalf("queue after run: %d %s", w.Code, w.Body)
	}
	stored = waitMessages(6, "answered the late message")
	if stored[len(stored)-2].Data["content"] != "one more thing" {
		t.Fatalf("late message not delivered: %+v", stored)
	}
	if list := chatRunRequest(s, tokens[0], "GET", "/"+c.ID+"/queue", "", nil); !strings.Contains(list.Body.String(), `"messages":[]`) {
		t.Fatalf("queue not emptied: %s", list.Body)
	}
}

func TestChatBackgroundRunOutlivesThePage(t *testing.T) {
	p := &chatRunProvider{
		responses: []*service.LLMResponse{{Content: "finished without you", FinishReason: "stop", Finished: true}},
		gate:      make(chan struct{}), entered: make(chan struct{}),
	}
	s, tokens, c := chatRunFixture(t, p)

	// The page posts the run and then goes away.
	pageCtx, leave := context.WithCancel(t.Context())
	r := httptest.NewRequest("POST", "/at/api/v1/chats/conversations/"+c.ID+"/run", strings.NewReader(`{}`)).WithContext(pageCtx)
	r.Header.Set("Authorization", "Bearer "+tokens[0])
	r.Header.Set("X-AT-Workspace-ID", service.DefaultWorkspaceID)
	r.Header.Set("X-AT-Stream-ID", "chat-run-stream-0002")
	done := make(chan struct{})
	go func() { s.server.ServeHTTP(httptest.NewRecorder(), r); close(done) }()
	<-p.entered
	leave()
	<-done

	// While it runs the transcript belongs to it and the page can find it.
	status := chatRunRequest(s, tokens[0], "GET", "/"+c.ID+"/run", "", nil)
	if !strings.Contains(status.Body.String(), `"stream_id":"chat-run-stream-0002"`) {
		t.Fatalf("live run not discoverable: %s", status.Body)
	}
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"user","data":{"content":"interleaved"}}]}`); w.Code != 409 {
		t.Fatalf("browser append during run: %d %s", w.Code, w.Body)
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0003"}); w.Code != 409 {
		t.Fatalf("second run: %d %s", w.Code, w.Body)
	}

	close(p.gate)
	deadline := time.Now().Add(10 * time.Second)
	for {
		stored := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
		if len(stored) == 2 && stored[1].Data["content"] == "finished without you" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run did not finish after the page left: %+v", stored)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Replay of the finished run is still available to the owner.
	replay := chatRunRequest(s, tokens[0], "GET", "/"+c.ID+"/streams/chat-run-stream-0002?offset=0", "", nil)
	if replay.Code != 200 || !strings.Contains(replay.Body.String(), `"type":"done"`) {
		t.Fatalf("replay: %d %s", replay.Code, replay.Body)
	}
	if foreign := chatRunRequest(s, tokens[1], "GET", "/"+c.ID+"/streams/chat-run-stream-0002?offset=0", "", nil); foreign.Code != 404 {
		t.Fatalf("foreign replay: %d %s", foreign.Code, foreign.Body)
	}
}

func TestChatBackgroundRunStop(t *testing.T) {
	p := &chatRunProvider{gate: make(chan struct{}), entered: make(chan struct{})}
	s, tokens, c := chatRunFixture(t, p)
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0004"})
	}()
	<-p.entered
	// A Stop aimed at an earlier run leaves this one going.
	if w := chatRunRequest(s, tokens[0], "DELETE", "/"+c.ID+"/run?run_id=an-earlier-run", "", nil); w.Code != 204 {
		t.Fatalf("stale stop: %d %s", w.Code, w.Body)
	}
	if status := chatRunRequest(s, tokens[0], "GET", "/"+c.ID+"/run", "", nil); !strings.Contains(status.Body.String(), `"cancel_requested":false`) {
		t.Fatalf("stale stop reached the live run: %s", status.Body)
	}
	if w := chatRunRequest(s, tokens[0], "DELETE", "/"+c.ID+"/run", "", nil); w.Code != 204 {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	w := <-result
	if !strings.Contains(w.Body.String(), `"cancelled":true`) {
		t.Fatalf("stopped run: %s", w.Body)
	}
	if status := chatRunRequest(s, tokens[0], "GET", "/"+c.ID+"/run", "", nil); !strings.Contains(status.Body.String(), `"run":null`) {
		t.Fatalf("receipt kept after stop: %s", status.Body)
	}
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"user","data":{"content":"again"}}]}`); w.Code != 201 {
		t.Fatalf("append after stop: %d %s", w.Code, w.Body)
	}
}

// TestChatBackgroundRunCeiling: a background run has no time limit (it may
// be meant to work through the night); a browser completion keeps 30 minutes.
func TestChatBackgroundRunCeiling(t *testing.T) {
	if got := replayStreamCeiling(replayChatRun); got != 0 {
		t.Fatalf("background run ceiling = %s", got)
	}
	if got := replayStreamCeiling(replayChat); got != 30*time.Minute {
		t.Fatalf("browser completion ceiling = %s", got)
	}
}

// TestChatBackgroundRunServerShutdown reports a run cut short by a deploy as
// a restart, not as the reader's Stop.
func TestChatBackgroundRunServerShutdown(t *testing.T) {
	p := &chatRunProvider{gate: make(chan struct{}), entered: make(chan struct{})}
	s, tokens, c := chatRunFixture(t, p)
	shutdown, stop := context.WithCancel(context.Background())
	s.ctx = shutdown
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0099"})
	}()
	<-p.entered
	stop()
	w := <-result
	if body := w.Body.String(); !strings.Contains(body, "server restarted") || strings.Contains(body, `"cancelled":true`) {
		t.Fatalf("shutdown reported as: %s", body)
	}
}

// TestChatBackgroundRunResumesAfterRestart: a run a shutdown cut short
// continues by itself when the server starts again, as the same person,
// from the saved transcript.
func TestChatBackgroundRunResumesAfterRestart(t *testing.T) {
	p := &chatRunProvider{
		responses: []*service.LLMResponse{
			{Content: "cut off", FinishReason: "stop", Finished: true},
			{Content: "continued after the restart", FinishReason: "stop", Finished: true},
		},
		gate: make(chan struct{}), entered: make(chan struct{}),
	}
	s, tokens, c := chatRunFixture(t, p)
	agents, ok := s.chatAgentStore()
	if !ok || s.authSettings == nil {
		t.Skip("resume needs the postgres store and native auth settings")
	}
	shutdown, stop := context.WithCancel(context.Background())
	s.ctx = shutdown
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0098"})
	}()
	<-p.entered
	stop() // the deploy
	if w := <-result; !strings.Contains(w.Body.String(), "continues by itself") {
		t.Fatalf("shutdown reported as: %s", w.Body)
	}

	// The next process starts.
	s.ctx = context.Background()
	resumes, err := agents.TakePlaygroundRunResumes(t.Context(), time.Hour, 0)
	if err != nil || len(resumes) != 1 || resumes[0].ConversationID != c.ID {
		t.Fatalf("resume request: %+v %v", resumes, err)
	}
	if err := s.resumeChatRun(t.Context(), resumes[0]); err != nil {
		t.Fatalf("resume: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		stored := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
		last := stored[len(stored)-1]
		if last.Data["content"] == "continued after the restart" {
			if note := stored[len(stored)-2].Data["content"]; note != chatRunResumeNote {
				t.Fatalf("resume note missing: %+v", stored)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run did not resume: %+v", stored)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// A run that ended on its own leaves nothing to resume.
	if again, _ := agents.TakePlaygroundRunResumes(t.Context(), time.Hour, 0); len(again) != 0 {
		t.Fatalf("finished run left a resume request: %+v", again)
	}
}

// TestChatBackgroundRunResumesMidToolCall: the restart cut the run off while
// a tool call was open (the very command that deployed). The resumed run
// must not take that open call for a question waiting for the person: it
// closes it as interrupted by the restart and continues.
func TestChatBackgroundRunResumesMidToolCall(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{Content: "deploy done, all checks passed", FinishReason: "stop", Finished: true},
	}}
	s, tokens, c := chatRunFixture(t, p)
	agents, ok := s.chatAgentStore()
	if !ok || s.authSettings == nil {
		t.Skip("resume needs the postgres store and native auth settings")
	}
	// What the cut-off run had saved: a tool call with no result.
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"assistant","data":{"content":"Swapping now.","tool_calls":[{"id":"swap-1","type":"function","function":{"name":"current_time","arguments":"{}"}}]}}]}`); w.Code != 201 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	// A real run would have recorded this when it started.
	runID := startedRunProvenance(t, s, tokens[0], c.ID)
	if err := agents.MarkPlaygroundRunResume(t.Context(), c.OwnerUserID, c.ID, runID); err != nil {
		t.Fatal(err)
	}
	resumes, _ := agents.TakePlaygroundRunResumes(t.Context(), time.Hour, 0)
	if len(resumes) != 1 {
		t.Fatalf("resume request: %+v", resumes)
	}
	if err := s.resumeChatRun(t.Context(), resumes[0]); err != nil {
		t.Fatalf("resume: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		stored := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
		if stored[len(stored)-1].Data["content"] == "deploy done, all checks passed" {
			var closed bool
			for _, m := range stored {
				if m.Role == "tool" && m.Data["tool_call_id"] == "swap-1" && strings.Contains(fmt.Sprint(m.Data["content"]), "server restarted") {
					closed = true
				}
			}
			if !closed {
				t.Fatalf("cut-off call not closed as a restart interruption: %+v", stored)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("resumed run did not continue past the open call: %+v", stored)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestChatBackgroundRunResumeWaitsForReceipt: the previous process had not
// released the conversation when the new one took the resume request (its
// store closed before the run could release, or it was killed). The resume
// used to be refused as busy, logged as "resumed" and silently lost; it
// must wait for the receipt to be released (or go stale) and then continue.
func TestChatBackgroundRunResumeWaitsForReceipt(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{Content: "continued once the old receipt was gone", FinishReason: "stop", Finished: true},
	}}
	s, tokens, c := chatRunFixture(t, p)
	agents, ok := s.chatAgentStore()
	runs, ok2 := s.store.(service.PlaygroundRunStorer)
	if !ok || !ok2 || s.authSettings == nil {
		t.Skip("resume needs the postgres store and native auth settings")
	}
	oldPoll := chatRunResumePoll
	chatRunResumePoll = 50 * time.Millisecond
	t.Cleanup(func() { chatRunResumePoll = oldPoll })

	runID := startedRunProvenance(t, s, tokens[0], c.ID)
	// The old process's run still holds a fresh receipt.
	if err := runs.AcquirePlaygroundRun(t.Context(), c.OwnerUserID, c.ID, "old-process-run", ""); err != nil {
		t.Fatal(err)
	}
	if err := agents.MarkPlaygroundRunResume(t.Context(), c.OwnerUserID, c.ID, runID); err != nil {
		t.Fatal(err)
	}
	resumes, _ := agents.TakePlaygroundRunResumes(t.Context(), time.Hour, 0)
	if len(resumes) != 1 {
		t.Fatalf("resume request: %+v", resumes)
	}
	resumed := make(chan error, 1)
	go func() { resumed <- s.resumeChatRun(t.Context(), resumes[0]) }()
	time.Sleep(300 * time.Millisecond)
	// The old process finally releases it.
	if err := runs.ReleasePlaygroundRun(t.Context(), c.OwnerUserID, c.ID, "old-process-run"); err != nil {
		t.Fatal(err)
	}
	if err := <-resumed; err != nil {
		t.Fatalf("resume: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		stored := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
		if stored[len(stored)-1].Data["content"] == "continued once the old receipt was gone" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("resume was lost while the old receipt was held: %+v", stored)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// resumeRecordingStore keeps the run ID of the last resume request. The
// stored request is cleared when the run ends, which for a run with nothing
// to do is milliseconds later, so polling the table for it can miss it.
type resumeRecordingStore struct {
	*postgres.Postgres
	runID atomic.Value
}

func (r *resumeRecordingStore) MarkPlaygroundRunResume(ctx context.Context, owner, conversationID, runID string) error {
	r.runID.Store(runID)
	return r.Postgres.MarkPlaygroundRunResume(ctx, owner, conversationID, runID)
}

// startedRunProvenance runs the conversation once so a real execution
// provenance (with the person's session) exists, and returns its run ID.
func startedRunProvenance(t *testing.T, s *Server, token, conversationID string) string {
	t.Helper()
	db, ok := s.store.(*postgres.Postgres)
	if !ok {
		t.Fatalf("unexpected store %T", s.store)
	}
	store := &resumeRecordingStore{Postgres: db}
	s.store = store
	w := chatRunRequest(s, token, "POST", "/"+conversationID+"/run", `{"trigger":"queued"}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0096"})
	runID, _ := store.runID.Load().(string)
	if runID == "" {
		t.Fatalf("no provenance recorded: %d %s", w.Code, w.Body)
	}
	return runID
}

// TestChatBackgroundRunStopIsNotResumed: Stop is the person's decision.
func TestChatBackgroundRunStopIsNotResumed(t *testing.T) {
	p := &chatRunProvider{gate: make(chan struct{}), entered: make(chan struct{})}
	s, tokens, c := chatRunFixture(t, p)
	agents, ok := s.chatAgentStore()
	if !ok {
		t.Skip("resume needs the postgres store")
	}
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		result <- chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0097"})
	}()
	<-p.entered
	if w := chatRunRequest(s, tokens[0], "DELETE", "/"+c.ID+"/run", "", nil); w.Code != 204 {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	<-result
	if got, _ := agents.TakePlaygroundRunResumes(t.Context(), time.Hour, 0); len(got) != 0 {
		t.Fatalf("a stopped run would resume: %+v", got)
	}
}

func TestChatBackgroundRunFeatureRoute(t *testing.T) {
	for _, path := range []string{"/at/api/v1/chats/conversations/c1/run", "/at/api/v1/chats/conversations/c1/streams/s1"} {
		if got := featureKeyForRoute(path, "GET", "/at"); got != service.FeatureChatBackgroundRuns {
			t.Errorf("%s feature = %q", path, got)
		}
	}
	if got := featureKeyForRoute("/at/api/v1/chats/conversations/c1/messages", "GET", "/at"); got != service.FeaturePlayground {
		t.Errorf("messages feature = %q", got)
	}
}

func TestChatBackgroundRunClosesInterruptedCalls(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{{Content: "ok", FinishReason: "stop", Finished: true}}}
	s, tokens, c := chatRunFixture(t, p)
	// An interrupted browser turn: two calls, one answered, then the reader
	// wrote again before anything closed the other call.
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"assistant","data":{"content":"","tool_calls":[{"id":"a","type":"function","function":{"name":"current_time","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"current_time","arguments":"{}"}}]}},{"role":"tool","data":{"content":"done","tool_call_id":"a"}},{"role":"user","data":{"content":"continue"}}]}`); w.Code != 201 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0005"}); !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("run: %s", w.Body)
	}
	// Every call is answered before the next user message.
	encoded, _ := json.Marshal(p.requests[0])
	if !strings.Contains(string(encoded), "Interrupted by the user") || strings.Index(string(encoded), `"b"`) > strings.Index(string(encoded), "continue") {
		t.Fatalf("interrupted call not closed before the next message: %s", encoded)
	}
}

func TestChatBackgroundRunWaitsForAnswer(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{
			{ID: "t1", Name: "current_time", Arguments: map[string]any{}},
			{ID: "q1", Name: "question", Arguments: map[string]any{"question": "Which zone?", "options": []any{map[string]any{"label": "UTC"}}}},
		}, FinishReason: "tool_calls"},
		{Content: "UTC it is.", FinishReason: "stop", Finished: true},
	}}
	s, tokens, c := chatRunFixture(t, p)

	w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0006"})
	if !strings.Contains(w.Body.String(), `"type":"question"`) || !strings.Contains(w.Body.String(), `"waiting":true`) {
		t.Fatalf("run did not stop at the question: %s", w.Body)
	}
	if len(p.requests) != 1 {
		t.Fatalf("model called again before the answer: %d", len(p.requests))
	}
	// The other call of the step ran; the question is the open call.
	stored := playgroundMessages(t, playgroundRequest(s, tokens[0], "GET", "/"+c.ID+"/messages", ""))
	if len(stored) != 3 || stored[2].Data["tool_call_id"] != "t1" {
		t.Fatalf("transcript while waiting: %+v", stored)
	}
	// Nothing holds the conversation while it waits: any device can answer.
	if status := chatRunRequest(s, tokens[0], "GET", "/"+c.ID+"/run", "", nil); !strings.Contains(status.Body.String(), `"run":null`) {
		t.Fatalf("receipt held while waiting: %s", status.Body)
	}
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"tool","data":{"content":"{\"answer\":\"UTC\"}","tool_call_id":"q1"}}]}`); w.Code != 201 {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	w = chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0007"})
	if !strings.Contains(w.Body.String(), `"content":"UTC it is."`) || strings.Contains(w.Body.String(), `"waiting":true`) {
		t.Fatalf("continuation: %s", w.Body)
	}
	if second, _ := json.Marshal(p.requests[1]); !strings.Contains(string(second), `{\"answer\":\"UTC\"}`) || strings.Contains(string(second), "Interrupted by the user") {
		t.Fatalf("answer not delivered as the question's result: %s", second)
	}
}

func TestChatBackgroundRunUnansweredQuestionIsClosed(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{{Content: "ok", FinishReason: "stop", Finished: true}}}
	s, tokens, c := chatRunFixture(t, p)
	// The run stopped at a question and the reader wrote something else.
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"assistant","data":{"content":"","tool_calls":[{"id":"q1","type":"function","function":{"name":"question","arguments":"{}"}}]}},{"role":"user","data":{"content":"never mind"}}]}`); w.Code != 201 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0008"}); !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("run: %s", w.Body)
	}
	if encoded, _ := json.Marshal(p.requests[0]); !strings.Contains(string(encoded), "did not answer this question") {
		t.Fatalf("unanswered question not closed: %s", encoded)
	}
}

func TestChatBackgroundRunTrailingQuestionsAndHistoryLimit(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{{Content: "ok", FinishReason: "stop", Finished: true}}}
	s, tokens, c := chatRunFixture(t, p)
	// Two questions in one step; only the first was answered.
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"assistant","data":{"content":"","tool_calls":[{"id":"q1","type":"function","function":{"name":"question","arguments":"{}"}},{"id":"q2","type":"function","function":{"name":"question","arguments":"{}"}}]}},{"role":"tool","data":{"content":"{\"answer\":\"A\"}","tool_call_id":"q1"}}]}`); w.Code != 201 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0009"}); !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("run: %s", w.Body)
	}
	if encoded, _ := json.Marshal(p.requests[0]); !strings.Contains(string(encoded), "did not answer this question") || strings.Contains(string(encoded), "Interrupted by the user") {
		t.Fatalf("second question closed with the wrong result: %s", encoded)
	}

	// The number of messages does not matter: all 2001 short ones are sent.
	big := service.PlaygroundConversation{}
	w := playgroundRequest(s, tokens[0], "POST", "", `{"title":"Big","provider_key":"runprov","model":"model","config":{"background":true}}`)
	if err := json.Unmarshal(w.Body.Bytes(), &big); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for i := 0; i < 200; i++ {
		rows = append(rows, `{"role":"user","data":{"content":"m"}}`)
	}
	batch := `{"messages":[` + strings.Join(rows, ",") + `]}`
	for i := 0; i < 10; i++ {
		if w := playgroundRequest(s, tokens[0], "POST", "/"+big.ID+"/messages", batch); w.Code != 201 {
			t.Fatalf("seed: %d %s", w.Code, w.Body)
		}
	}
	if w := playgroundRequest(s, tokens[0], "POST", "/"+big.ID+"/messages", `{"messages":[{"role":"user","data":{"content":"one more"}}]}`); w.Code != 201 {
		t.Fatalf("seed: %d", w.Code)
	}
	w = chatRunRequest(s, tokens[0], "POST", "/"+big.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-stream-0010"})
	if strings.Contains(w.Body.String(), `"compaction":true`) || !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("2001 rows: %s", w.Body)
	}
	if last := p.requests[len(p.requests)-1]; len(last) < 2001 {
		t.Fatalf("%d messages sent", len(last))
	}
}

func TestChatBackgroundRunsArePerOwnerBounded(t *testing.T) {
	s := &Server{}
	s.chatStreams.streams = map[string]*chatStream{}
	for i := 0; i < chatRunMaxPerOwner; i++ {
		s.chatStreams.streams[fmt.Sprint("live-", i)] = &chatStream{kind: replayChatRun, owner: "a", workspace: "w"}
	}
	s.chatStreams.streams["done"] = &chatStream{kind: replayChatRun, owner: "a", workspace: "w", done: true}
	s.chatStreams.streams["other"] = &chatStream{kind: replayChatRun, owner: "b", workspace: "w"}
	s.chatStreams.streams["chat"] = &chatStream{kind: replayChat, owner: "a", workspace: "w"}
	if got := s.liveChatRuns("a", "w"); got != chatRunMaxPerOwner {
		t.Fatalf("live runs = %d", got)
	}
	if got := s.liveChatRuns("b", "w"); got != 1 {
		t.Fatalf("other owner = %d", got)
	}
}
