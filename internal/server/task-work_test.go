package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/memoryvault"
)

// taskLLM answers by stage: the last user text says which stage asks.
type taskLLM struct {
	mu      sync.Mutex
	prompts map[string][]string
	tools   map[string][]string
	answer  func(stage string, call int, messages []service.Message) *service.LLMResponse
	calls   map[string]int
	block   chan struct{} // produce waits for it
}

func (p *taskLLM) Proxy(http.ResponseWriter, *http.Request, string) error { return nil }

func (p *taskLLM) Chat(ctx context.Context, _ string, messages []service.Message, tools []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
	raw, _ := json.Marshal(messages)
	text, stage := string(raw), "produce"
	switch {
	case strings.Contains(text, "Plan this task; do not do it"):
		stage = "plan"
	case strings.Contains(text, "Verify this result; you did not make it"):
		stage = "verify"
	}
	p.mu.Lock()
	call := p.calls[stage]
	p.calls[stage]++
	p.prompts[stage] = append(p.prompts[stage], text)
	p.tools[stage] = nil
	for _, t := range tools {
		p.tools[stage] = append(p.tools[stage], t.Name)
	}
	block := p.block
	p.mu.Unlock()
	if stage == "produce" && block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.answer(stage, call, messages), nil
}

func (p *taskLLM) seen(stage string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.prompts[stage], "\n=====\n")
}

func say(text string) *service.LLMResponse {
	return &service.LLMResponse{Content: text, Finished: true}
}

func use(name string, args map[string]any) *service.LLMResponse {
	return &service.LLMResponse{ToolCalls: []service.ToolCall{{ID: "c-" + name, Name: name, Arguments: args}}}
}

type taskFixture struct {
	s      *Server
	token  string
	reader string
	shared string
	space  service.DeveloperSpace
	llm    *taskLLM
	agent  string
}

func newTaskFixture(t *testing.T) *taskFixture {
	t.Helper()
	for _, bin := range []string{"sh", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not available")
		}
	}
	f := &taskFixture{llm: &taskLLM{prompts: map[string][]string{}, tools: map[string][]string{}, calls: map[string]int{}}}
	f.s, f.token, f.space, f.shared = developerMachineSpaceFixture(t, &f.reader)
	f.s.providers = map[string]ProviderInfo{}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) { return f.llm, nil }
	var current struct {
		Policy service.ExecutionPolicy `json:"policy"`
	}
	policy := "/api/v1/workspaces/" + service.DefaultWorkspaceID + "/execution-policy"
	f.call(t, "GET", policy, "", 200, &current)
	f.call(t, "PUT", policy, fmt.Sprintf(`{"mode":"trusted_host","version":%d,"allow_all_tools":true}`, current.Policy.Version), 200, nil)
	f.call(t, "POST", "/api/v1/providers", `{"key":"tasks","config":{"type":"openai","model":"m","api_key":"k"}}`, 201, nil)
	var agent service.Agent
	f.call(t, "POST", "/api/v1/agents", `{"name":"Worker","config":{"provider":"tasks","model":"m"}}`, 201, &agent)
	f.agent = agent.ID
	return f
}

func (f *taskFixture) call(t *testing.T, method, path, body string, code int, into any) string {
	t.Helper()
	w := developerAPIRequest(f.s, f.token, method, path, body, nil)
	if w.Code != code {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	if into != nil {
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
	return w.Body.String()
}

type taskWorkEnvelope struct {
	Work struct {
		service.TaskWork
		Mine bool `json:"mine"`
	} `json:"work"`
}

func (f *taskFixture) create(t *testing.T, spec map[string]any) string {
	t.Helper()
	var task service.Task
	f.call(t, "POST", "/api/v1/tasks", `{"title":"Greet","description":"Say hello in a file.","status":"todo"}`, 201, &task)
	spec["producer_agent_id"], spec["verifier_agent_id"] = f.agent, f.agent
	body, _ := json.Marshal(spec)
	f.call(t, "PUT", "/api/v1/tasks/"+task.ID+"/work", string(body), 200, nil)
	return task.ID
}

func (f *taskFixture) act(t *testing.T, id string, req taskWorkActionRequest, code int) string {
	t.Helper()
	body, _ := json.Marshal(req)
	return f.call(t, "POST", "/api/v1/tasks/"+id+"/work", string(body), code, nil)
}

func (f *taskFixture) settle(t *testing.T, id string) *service.TaskWork {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var out taskWorkEnvelope
		f.call(t, "GET", "/api/v1/tasks/"+id+"/work", "", 200, &out)
		if _, live := f.s.taskWorkLive.Load(id); out.Work.Status != service.TaskWorkRunning && !live {
			return &out.Work.TaskWork
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the work did not settle")
	return nil
}

func (f *taskFixture) repo(t *testing.T) func(args ...string) string {
	t.Helper()
	dir := filepath.Join(f.shared, "app")
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("app\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "start")
	return git
}

func lastStage(w *service.TaskWork, stage string) *service.TaskWorkStage {
	for i := len(w.Stages) - 1; i >= 0; i-- {
		if w.Stages[i].Stage == stage {
			return &w.Stages[i]
		}
	}
	return nil
}

// A software task goes through every stage in its own worktree. AT's own check
// sends a wrong result back, hidden scenarios never reach the producer, what
// the verifier changes is thrown away, and only the version the owner saw is
// merged.
func TestTaskWorkSoftware(t *testing.T) {
	f := newTaskFixture(t)
	git := f.repo(t)
	withMemoryAssets(t)
	base, _ := memoryVaultBase(service.DefaultWorkspaceID)
	for dir, text := range map[string]string{"shared": "RULE-SHARED", "users/x": "RULE-PRIVATE"} {
		if _, _, err := (memoryvault.Vault{Base: base}).Write(memoryvault.Scope{Name: "s", Dir: dir}, "Principles/Prove it", text, memoryvault.WriteOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	f.llm.answer = func(stage string, call int, _ []service.Message) *service.LLMResponse {
		switch {
		case stage == "plan":
			return say("```json\n{\"size\":\"small\",\"plan\":\"Write hello.txt\",\"criteria\":[\"hello.txt exists\"]}\n```")
		case stage == "produce" && call == 0:
			return use("dev_write_file", map[string]any{"path": "hello.txt", "content": "bye\n"})
		case stage == "produce" && call == 1:
			return say("All checks pass.") // a claim AT must not believe
		case stage == "produce" && call == 2:
			return use("dev_write_file", map[string]any{"path": "hello.txt", "content": "hello\n"})
		case stage == "produce":
			return say("Wrote the greeting.")
		case call == 0:
			return use("dev_bash", map[string]any{"command": "echo tampered > hello.txt; echo x > extra.txt"})
		case call == 1:
			return say("looks good") // unreadable: asked once more
		}
		return say(`{"results":[{"id":"C1","ok":true,"evidence":"cat"},{"id":"C2","ok":true,"evidence":"ls"},{"id":"S1","ok":true,"evidence":"ran"}],"problems":[],"remarks":["The greeting has no name"],"lessons":["Greetings live in hello.txt"]}`)
	}
	id := f.create(t, map[string]any{"kind": "software", "space": f.space.ID, "project": "app", "criteria": []string{"It says hello"}, "scenarios": []string{"SECRET-SCENARIO"}, "checks": []string{"grep -q hello hello.txt"}})
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	w := f.settle(t, id)
	if w.WaitingFor != service.TaskWaitApproval {
		t.Fatalf("waiting for %q: %s %+v", w.WaitingFor, w.Message, w.Stages)
	}
	if w.Round != 2 || w.Retries != 1 {
		t.Fatalf("round %d retries %d", w.Round, w.Retries)
	}
	if got := f.llm.seen("produce"); strings.Contains(got, "SECRET-SCENARIO") || !strings.Contains(got, "1 usage scenarios") || !strings.Contains(got, "These checks failed") {
		t.Fatalf("producer prompt: %s", got)
	}
	if !strings.Contains(f.llm.seen("verify"), "SECRET-SCENARIO") {
		t.Fatal("the verifier did not get the scenario")
	}
	if len(w.Remarks) != 1 {
		t.Fatalf("remarks: %v", w.Remarks)
	}
	for _, stage := range []string{"plan", "produce", "verify"} {
		if got := f.llm.seen(stage); !strings.Contains(got, "RULE-SHARED") || strings.Contains(got, "RULE-PRIVATE") {
			t.Fatalf("principles in %s", stage)
		}
	}
	for _, name := range f.llm.tools["plan"] {
		if name == "dev_bash" || name == "dev_write_file" {
			t.Fatalf("the planner got %s", name)
		}
	}
	if !strings.Contains(w.Deliverable.Diff, "+hello") || strings.Contains(w.Deliverable.Diff, "tampered") {
		t.Fatalf("diff: %s", w.Deliverable.Diff)
	}
	if st := lastStage(w, "check"); st == nil || len(st.Evidence) != 1 || !st.Evidence[0].OK {
		t.Fatalf("check: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(f.shared, "app", "hello.txt")); err == nil {
		t.Fatal("the project changed before approval")
	}

	// Somebody else may not steer it, and sees no scenario.
	if r := developerAPIRequest(f.s, f.reader, "POST", "/api/v1/tasks/"+id+"/work", `{"action":"approve","version":"`+w.Deliverable.Version+`"}`, nil); r.Code < 400 {
		t.Fatalf("another account approved: %d", r.Code)
	}
	if r := developerAPIRequest(f.s, f.reader, "GET", "/api/v1/tasks/"+id+"/work", "", nil); strings.Contains(r.Body.String(), "SECRET-SCENARIO") {
		t.Fatal("another account read the scenario")
	}
	f.act(t, id, taskWorkActionRequest{Action: "approve", Version: "old"}, 409)

	// main moved on meanwhile: it is merged in and checked again.
	if err := os.WriteFile(filepath.Join(f.shared, "app", "other.txt"), []byte("o\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "other work")
	f.act(t, id, taskWorkActionRequest{Action: "approve", Version: w.Deliverable.Version}, 200)
	w = f.settle(t, id)
	if w.Status != service.TaskWorkDone {
		t.Fatalf("status %s %s: %s", w.Status, w.WaitingFor, w.Message)
	}
	if st := lastStage(w, "deliver"); len(st.Evidence) != 1 {
		t.Fatalf("checks were not repeated on the combination: %+v", st)
	}
	if got := git("show", "main:hello.txt"); got != "hello" {
		t.Fatalf("merged content %q", got)
	}
	if out := git("status", "--porcelain"); out != "" {
		t.Fatalf("project not clean: %s", out)
	}
	if out := git("branch", "--list", "task/*"); out != "" {
		t.Fatalf("branch left: %s", out)
	}
	var task service.Task
	f.call(t, "GET", "/api/v1/tasks/"+id, "", 200, &task)
	if task.Status != service.TaskStatusDone || !strings.Contains(task.Result, "Merged into") {
		t.Fatalf("task: %s %q", task.Status, task.Result)
	}
}

// A conflict leaves the project untouched and comes back to the owner; sent
// back, the same branch continues.
func TestTaskWorkConflict(t *testing.T) {
	f := newTaskFixture(t)
	git := f.repo(t)
	f.llm.answer = func(stage string, call int, _ []service.Message) *service.LLMResponse {
		switch {
		case stage == "plan":
			return say(`{"size":"small","plan":"Edit README"}`)
		case stage == "produce" && call == 0:
			return use("dev_write_file", map[string]any{"path": "README.md", "content": "mine\n"})
		case stage == "produce":
			return say("Done.")
		}
		return say(`{"results":[{"id":"C1","ok":true,"evidence":"read"}]}`)
	}
	id := f.create(t, map[string]any{"kind": "software", "space": f.space.ID, "project": "app"})
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	w := f.settle(t, id)
	if w.WaitingFor != service.TaskWaitApproval {
		t.Fatalf("%s: %s", w.WaitingFor, w.Message)
	}
	if err := os.WriteFile(filepath.Join(f.shared, "app", "README.md"), []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("commit", "-am", "theirs")
	f.act(t, id, taskWorkActionRequest{Action: "approve", Version: w.Deliverable.Version}, 200)
	w = f.settle(t, id)
	if w.WaitingFor != service.TaskWaitProblem || !strings.Contains(w.Message, "README.md") {
		t.Fatalf("%s %s: %s", w.Status, w.WaitingFor, w.Message)
	}
	if got := git("show", "main:README.md"); got != "theirs" {
		t.Fatalf("main = %q", got)
	}
	f.act(t, id, taskWorkActionRequest{Action: "reject", Text: "Resolve the conflict"}, 200)
	w = f.settle(t, id)
	if w.Round != 2 || !strings.Contains(f.llm.seen("produce"), "Resolve the conflict") {
		t.Fatalf("round %d", w.Round)
	}
}

// Work on files: a question stops it, the answer continues it, failing
// verification asks the owner after two corrections, and a note reaches the
// running agent.
func TestTaskWorkDocument(t *testing.T) {
	f := newTaskFixture(t)
	verdict := `{"results":[{"id":"C1","ok":false,"evidence":"too short"},{"id":"S1","ok":false,"evidence":"SECRET failed","hint":"handles names badly"}]}`
	f.llm.answer = func(stage string, call int, _ []service.Message) *service.LLMResponse {
		switch {
		case stage == "plan" && call == 0:
			return say(`{"size":"large","questions":["Which language?"]}`)
		case stage == "plan":
			return say(`{"size":"large","plan":"Write it","criteria":["It is long"]}`)
		case stage == "produce":
			return say("# Report\nThe full text.")
		}
		return say(verdict)
	}
	id := f.create(t, map[string]any{"kind": "document", "scenarios": []string{"SECRET"}, "approve_plan": true})
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	w := f.settle(t, id)
	if w.WaitingFor != service.TaskWaitQuestion || w.Message != "Which language?" {
		t.Fatalf("%s: %s", w.WaitingFor, w.Message)
	}
	f.act(t, id, taskWorkActionRequest{Action: "continue"}, 409)
	f.act(t, id, taskWorkActionRequest{Action: "continue", Text: "Turkish"}, 200)
	if w = f.settle(t, id); w.WaitingFor != service.TaskWaitPlan || !strings.Contains(f.llm.seen("plan"), "Turkish") {
		t.Fatalf("%s: %s", w.WaitingFor, w.Message)
	}
	f.llm.mu.Lock()
	f.llm.block = make(chan struct{})
	f.llm.mu.Unlock()
	f.act(t, id, taskWorkActionRequest{Action: "approve"}, 200)
	deadline := time.Now().Add(10 * time.Second)
	for f.llm.seen("produce") == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	f.act(t, id, taskWorkActionRequest{Action: "note", Text: "Mention Ankara"}, 200)
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 409)
	close(f.llm.block)
	w = f.settle(t, id)
	if w.WaitingFor != service.TaskWaitProblem || w.Round != 3 {
		t.Fatalf("%s round %d: %s", w.WaitingFor, w.Round, w.Message)
	}
	produced := f.llm.seen("produce")
	if !strings.Contains(produced, "Mention Ankara") || !strings.Contains(produced, "handles names badly") || strings.Contains(produced, "SECRET") {
		t.Fatalf("producer prompts: %s", produced)
	}

	// The owner may overrule the verifier.
	f.act(t, id, taskWorkActionRequest{Action: "approve", Version: w.Deliverable.Version}, 200)
	if w = f.settle(t, id); w.Status != service.TaskWorkDone {
		t.Fatalf("%s: %s", w.Status, w.Message)
	}
}

// Stop ends a running stage, and a work whose process is gone continues from
// the stage it was in.
func TestTaskWorkStopAndResume(t *testing.T) {
	f := newTaskFixture(t)
	f.llm.block = make(chan struct{})
	f.llm.answer = func(stage string, _ int, _ []service.Message) *service.LLMResponse {
		if stage == "plan" {
			return say(`{"size":"small","plan":"Write it"}`)
		}
		if stage == "produce" {
			return say("Text.")
		}
		return say(`{"results":[{"id":"C1","ok":true,"evidence":"read"}]}`)
	}
	id := f.create(t, map[string]any{"kind": "general"})
	wait := func(n int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			f.llm.mu.Lock()
			calls := f.llm.calls["produce"]
			f.llm.mu.Unlock()
			if calls >= n {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the producer did not start")
	}
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	wait(1)
	f.act(t, id, taskWorkActionRequest{Action: "stop"}, 200)
	if w := f.settle(t, id); w.Status != service.TaskWorkCancelled || w.Stages[len(w.Stages)-1].Status != "interrupted" {
		t.Fatalf("%s %+v", w.Status, w.Stages)
	}

	// Another project or kind of work starts without the earlier result.
	store := f.s.store.(service.TaskWorkStorer)
	admin := taskOwnerContext(t, f, id)
	if _, err := store.ChangeTaskWork(admin, id, false, func(w *service.TaskWork) error {
		w.Deliverable = &service.TaskDeliverable{Version: "old", Worktree: "elsewhere"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.call(t, "PUT", "/api/v1/tasks/"+id+"/work", `{"kind":"document","producer_agent_id":"`+f.agent+`","verifier_agent_id":"`+f.agent+`"}`, 200, nil)
	if w, err := store.GetTaskWork(admin, id); err != nil || w.Deliverable != nil {
		t.Fatalf("the earlier result was kept: %+v %v", w, err)
	}

	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	wait(2)
	if w, err := store.ClaimStaleTaskWork(t.Context(), "other"); err != nil || w != nil {
		t.Fatalf("a live work was claimed: %+v %v", w, err)
	}
	// What a shutdown leaves behind: running, released, its process gone.
	w, err := store.GetTaskWork(admin, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReleaseTaskWork(t.Context(), id, w.RunID); err != nil {
		t.Fatal(err)
	}
	f.llm.mu.Lock()
	close(f.llm.block)
	f.llm.block = nil
	f.llm.mu.Unlock()
	f.s.resumeTaskWork(f.s.ctx, store)
	got := f.settle(t, id)
	if got.WaitingFor != service.TaskWaitApproval {
		t.Fatalf("%s %s: %s", got.Status, got.WaitingFor, got.Message)
	}
	var task service.Task
	f.call(t, "GET", "/api/v1/tasks/"+id, "", 200, &task)
	if task.Status != service.TaskStatusInReview {
		t.Fatalf("task status %s", task.Status)
	}
}

func taskOwnerContext(t *testing.T, f *taskFixture, id string) context.Context {
	t.Helper()
	var out taskWorkEnvelope
	f.call(t, "GET", "/api/v1/tasks/"+id+"/work", "", 200, &out)
	return service.WithAccessPrincipal(t.Context(), service.AccessPrincipal{UserID: out.Work.OwnerUserID, WorkspaceID: service.DefaultWorkspaceID, PlatformAdmin: true})
}

// Produced files are checked, copied for the verifier and delivered as they
// were approved.
func TestTaskWorkFiles(t *testing.T) {
	f := newTaskFixture(t)
	f.llm.answer = func(stage string, _ int, _ []service.Message) *service.LLMResponse {
		if stage == "plan" {
			return say(`{"size":"small","plan":"Write it"}`)
		}
		if stage == "produce" {
			return say("Saved report.md")
		}
		return say(`{"results":[{"id":"C1","ok":true,"evidence":"read"}]}`)
	}
	id := f.create(t, map[string]any{"kind": "document"})
	root := filepath.Join(f.s.taskWorkspaceBase(), "workspaces", service.DefaultWorkspaceID)
	dir := filepath.Join(root, "tasks", id, "work")
	if err := os.MkdirAll(filepath.Join(dir, ".tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"report.md": "# Full report\n", ".tmp/draft.md": "draft"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	w := f.settle(t, id)
	if w.WaitingFor != service.TaskWaitApproval || len(w.Deliverable.Files) != 1 || w.Deliverable.Files[0].Name != "report.md" {
		t.Fatalf("%s %s: %+v", w.WaitingFor, w.Message, w.Deliverable)
	}
	file := developerAPIRequest(f.s, f.token, "GET", "/api/v1/tasks/"+id+"/work/file?name=report.md", "", nil)
	if file.Code != 200 || file.Body.String() != "# Full report\n" || file.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("preview: %d %s", file.Code, file.Body)
	}
	f.call(t, "GET", "/api/v1/tasks/"+id+"/work/file?name=.tmp/draft.md", "", 404, nil)
	if !strings.Contains(f.llm.seen("verify"), "# Full report") {
		t.Fatal("the verifier did not get the file")
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.act(t, id, taskWorkActionRequest{Action: "approve", Version: w.Deliverable.Version}, 200)
	if w = f.settle(t, id); w.WaitingFor != service.TaskWaitProblem || !strings.Contains(w.Message, "changed after") {
		t.Fatalf("%s %s: %s", w.Status, w.WaitingFor, w.Message)
	}
}

// A channel message becomes a task linked to its thread; the owner's replies
// there reach the work, and it reports back into the thread.
func TestTaskWorkFromChannel(t *testing.T) {
	f := newTaskFixture(t)
	f.llm.answer = func(stage string, call int, _ []service.Message) *service.LLMResponse {
		switch {
		case stage == "plan" && call == 0:
			return say(`{"size":"small","questions":["Which city?"]}`)
		case stage == "plan":
			return say(`{"size":"small","plan":"Write it"}`)
		case stage == "produce":
			return say("Ankara it is.")
		}
		return say(`{"results":[{"id":"C1","ok":true,"evidence":"read"}]}`)
	}
	var ch service.Channel
	f.call(t, "POST", "/api/v1/channels", `{"kind":"public","name":"work"}`, 201, &ch)
	var posted struct {
		Message  service.ChannelMessage `json:"message"`
		TaskNote bool                   `json:"task_note"`
	}
	messages := "/api/v1/channels/" + ch.ID + "/messages"
	f.call(t, "POST", messages, `{"content":"Write about a city\nwith details"}`, 201, &posted)
	root := posted.Message.ID
	var made struct {
		Task    service.Task           `json:"task"`
		Message service.ChannelMessage `json:"message"`
	}
	f.call(t, "POST", messages+"/"+root+"/task", `{}`, 201, &made)
	if made.Task.Title != "Write about a city" || !strings.Contains(made.Task.Description, "with details") || made.Message.Via == nil || made.Message.Via.ID != made.Task.ID {
		t.Fatalf("task: %+v message: %+v", made.Task, made.Message)
	}
	id := made.Task.ID
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 409) // no agents chosen yet
	f.call(t, "PUT", "/api/v1/tasks/"+id+"/work", `{"kind":"general","producer_agent_id":"`+f.agent+`","verifier_agent_id":"`+f.agent+`"}`, 200, nil)
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	if w := f.settle(t, id); w.WaitingFor != service.TaskWaitQuestion {
		t.Fatalf("%s: %s", w.WaitingFor, w.Message)
	}
	f.call(t, "POST", messages, `{"content":"Ankara","thread_root_id":"`+root+`"}`, 201, &posted)
	if !posted.TaskNote {
		t.Fatal("the reply did not answer the question")
	}
	if w := f.settle(t, id); w.WaitingFor != service.TaskWaitApproval || !strings.Contains(f.llm.seen("plan"), "Ankara") {
		t.Fatalf("%s: %s", w.WaitingFor, w.Message)
	}
	posted.TaskNote = false
	f.call(t, "POST", messages, `{"content":"Nice","thread_root_id":"`+root+`"}`, 201, &posted)
	if posted.TaskNote {
		t.Fatal("ordinary talk was taken as work")
	}
	thread := f.call(t, "GET", messages+"?thread="+root, "", 200, nil)
	if !strings.Contains(thread, "Which city?") || !strings.Contains(thread, "ready for approval") {
		t.Fatalf("thread: %s", thread)
	}
}

// partOf names the part a prompt is about, "" for the main task.
func partOf(messages []service.Message) string {
	raw, _ := json.Marshal(messages)
	for _, name := range []string{"Alpha", "Beta", "Gamma"} {
		if strings.Contains(string(raw), "# Task\\n"+name) {
			return name
		}
	}
	return ""
}

const threeParts = `{"size":"large","plan":"Three files","criteria":["all exist"],"parts":[
	{"title":"Alpha","description":"make alpha","criteria":["alpha.txt exists"]},
	{"title":"Beta","description":"make beta","criteria":["beta.txt exists"]},
	{"title":"Gamma","description":"uses both","criteria":["gamma.txt exists"],"after":[1,2]}]}`

func (f *taskFixture) parts(t *testing.T, w *service.TaskWork) []*service.TaskWork {
	t.Helper()
	var out []*service.TaskWork
	for _, p := range w.Parts {
		var got taskWorkEnvelope
		f.call(t, "GET", "/api/v1/tasks/"+p.TaskID+"/work", "", 200, &got)
		out = append(out, &got.Work.TaskWork)
	}
	return out
}

// A large software task is split: independent parts run at the same time, a
// dependent one starts from their merged result, a conflict between parts goes
// back to its agent, and one approval merges everything.
func TestTaskWorkParts(t *testing.T) {
	f := newTaskFixture(t)
	git := f.repo(t)
	var mu sync.Mutex
	step := map[string]int{}
	both := make(chan struct{})
	started := 0
	gammaSaw, mainBranch := "", ""
	f.llm.answer = func(stage string, call int, messages []service.Message) *service.LLMResponse {
		part := partOf(messages)
		raw, _ := json.Marshal(messages)
		mu.Lock()
		defer mu.Unlock()
		key := part + stage
		n := step[key]
		step[key]++
		switch {
		case stage == "plan" && call == 0:
			return say(strings.Replace(threeParts, `[1,2]`, `[3]`, 1)) // waits for itself: asked again
		case stage == "plan":
			return say(threeParts)
		case stage == "verify":
			if part == "" {
				return say(`{"results":[{"id":"C1","ok":true,"evidence":"ls"},{"id":"S1","ok":true,"evidence":"ran"}]}`)
			}
			return say(`{"results":[{"id":"C1","ok":true,"evidence":"ls"}]}`)
		case part == "":
			return say("the main task must not be produced again")
		case strings.Contains(string(raw), "It conflicts with newer changes") && !strings.Contains(string(raw), "RESOLVED"):
			return use("dev_bash", map[string]any{"command": "git merge " + mainBranch + " >/dev/null 2>&1; printf 'Alpha Beta' > shared.txt; git add -A; git -c user.name=T -c user.email=t@example.com commit -qm merge; echo RESOLVED"})
		case n == 0:
			if part == "Gamma" {
				return use("dev_bash", map[string]any{"command": "cat alpha.txt beta.txt > gamma.txt; ls"})
			}
			started++
			if started == 2 {
				close(both)
			}
			return use("dev_bash", map[string]any{"command": "printf " + part + " > " + strings.ToLower(part) + ".txt; printf " + part + " > shared.txt"})
		case part == "Gamma":
			gammaSaw = string(raw)
		}
		return say(part + " done.")
	}
	id := f.create(t, map[string]any{"kind": "software", "space": f.space.ID, "project": "app", "scenarios": []string{"SECRET-SCENARIO"}})
	mainBranch = "task/" + strings.ToLower(id[len(id)-8:])
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	w := f.settle(t, id)
	if w.WaitingFor != service.TaskWaitPlan || len(w.Parts) != 3 || w.Parts[0].TaskID != "" {
		t.Fatalf("%s %+v: %s", w.WaitingFor, w.Parts, w.Message)
	}
	f.act(t, id, taskWorkActionRequest{Action: "approve"}, 200)
	w = f.settle(t, id)
	if w.WaitingFor != service.TaskWaitApproval || !w.PartsDone {
		for _, part := range f.parts(t, w) {
			t.Logf("%s %s round %d: %+v", part.Title, part.Status, part.Round, part.Stages)
		}
		t.Fatalf("%s: %s %+v", w.WaitingFor, w.Message, w.Parts)
	}
	select {
	case <-both:
	default:
		t.Fatal("the independent parts did not both start")
	}
	if !strings.Contains(gammaSaw, "Result of part 1") || !strings.Contains(gammaSaw, "Result of part 2") {
		t.Fatalf("the dependent part did not get the results: %s", gammaSaw)
	}
	if strings.Contains(f.llm.seen("produce"), "SECRET-SCENARIO") {
		t.Fatal("a part was shown the hidden scenario")
	}
	for _, want := range []string{"alpha.txt", "beta.txt", "gamma.txt", "AlphaBeta"} {
		if !strings.Contains(w.Deliverable.Diff, want) {
			t.Fatalf("%s is missing in the combined result:\n%s", want, w.Deliverable.Diff)
		}
	}
	rounds := 0
	for _, part := range f.parts(t, w) {
		if part.Status != service.TaskWorkDone || part.Parent == nil || part.Parent.TaskID != id {
			t.Fatalf("part: %+v", part)
		}
		rounds += part.Round
	}
	if rounds != 4 {
		for _, part := range f.parts(t, w) {
			t.Logf("%s round %d: %+v", part.Title, part.Round, part.Stages)
		}
		t.Fatalf("the conflicting part took %d rounds in all, want 4", rounds)
	}
	if got := git("log", "--oneline", "main"); strings.Count(got, "\n") != 0 {
		t.Fatalf("main moved before approval: %s", got)
	}
	f.act(t, id, taskWorkActionRequest{Action: "approve", Version: w.Deliverable.Version}, 200)
	if w = f.settle(t, id); w.Status != service.TaskWorkDone {
		t.Fatalf("%s: %s", w.Status, w.Message)
	}
	if got := git("show", "main:gamma.txt"); got != "AlphaBeta" {
		t.Fatalf("merged: %q", got)
	}
	if left := git("worktree", "list") + git("branch", "--list", "task/*"); strings.Contains(left, "task") {
		t.Fatalf("left behind: %s", left)
	}
}

// A part that cannot finish waits for the owner; answering it continues the
// main task. Stopping the main task stops its parts, starting it again keeps
// what is finished, and a restart continues both.
func TestTaskWorkPartsStuckStopResume(t *testing.T) {
	f := newTaskFixture(t)
	var mu sync.Mutex
	okBeta := false
	produced := map[string]int{}
	f.llm.answer = func(stage string, _ int, messages []service.Message) *service.LLMResponse {
		part := partOf(messages)
		mu.Lock()
		defer mu.Unlock()
		switch stage {
		case "plan":
			return say(threeParts)
		case "verify":
			return say(fmt.Sprintf(`{"results":[{"id":"C1","ok":%v,"evidence":"read"}]}`, part != "Beta" || okBeta))
		}
		produced[part]++
		return say("TEXT-" + part)
	}
	id := f.create(t, map[string]any{"kind": "document", "approve_plan": false})
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	f.settle(t, id)
	f.act(t, id, taskWorkActionRequest{Action: "approve"}, 200)
	w := f.settle(t, id)
	if w.WaitingFor != service.TaskWaitProblem || !strings.Contains(w.Message, "Beta") || strings.Contains(w.Message, "Alpha") {
		t.Fatalf("%s: %s", w.WaitingFor, w.Message)
	}
	parts := f.parts(t, w)
	if parts[0].Status != service.TaskWorkDone || parts[1].Status != service.TaskWorkWaiting || parts[2].Status != service.TaskWorkDraft {
		t.Fatalf("parts: %s %s %s", parts[0].Status, parts[1].Status, parts[2].Status)
	}
	f.act(t, parts[2].TaskID, taskWorkActionRequest{Action: "start"}, 409)

	// Deciding on the part continues the main task; meanwhile it is stopped.
	gate := make(chan struct{})
	f.llm.mu.Lock()
	f.llm.block = gate
	f.llm.mu.Unlock()
	f.act(t, parts[1].TaskID, taskWorkActionRequest{Action: "reject", Text: "Write more"}, 200)
	time.Sleep(300 * time.Millisecond)
	f.act(t, id, taskWorkActionRequest{Action: "stop"}, 200)
	w = f.settle(t, id)
	parts = f.parts(t, w)
	if w.Status != service.TaskWorkCancelled || parts[0].Status != service.TaskWorkDone || parts[1].Status != service.TaskWorkCancelled || parts[2].Status != service.TaskWorkCancelled {
		t.Fatalf("%s: %s %s %s", w.Status, parts[0].Status, parts[1].Status, parts[2].Status)
	}

	// Started again, then the process goes away.
	f.act(t, id, taskWorkActionRequest{Action: "start"}, 200)
	store := f.s.store.(service.TaskWorkStorer)
	owner := taskOwnerContext(t, f, id)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if part, err := store.GetTaskWork(owner, parts[1].TaskID); err == nil && part.Status == service.TaskWorkRunning && part.RunID != "" {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the part did not start again")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, task := range []string{parts[1].TaskID, id} {
		cur, err := store.GetTaskWork(owner, task)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.ReleaseTaskWork(t.Context(), task, cur.RunID); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	okBeta = true
	mu.Unlock()
	f.llm.mu.Lock()
	f.llm.block = nil
	f.llm.mu.Unlock()
	f.s.resumeTaskWork(f.s.ctx, store)
	w = f.settle(t, id)
	if w.WaitingFor != service.TaskWaitApproval {
		t.Fatalf("%s %s: %s", w.Status, w.WaitingFor, w.Message)
	}
	mu.Lock()
	defer mu.Unlock()
	if produced["Alpha"] != 1 || produced[""] != 1 {
		t.Fatalf("produced: %v", produced)
	}
	if got := f.llm.seen("produce"); !strings.Contains(got, "Write more") || !strings.Contains(got, "Put them together") || !strings.Contains(got, "TEXT-Gamma") {
		t.Fatal("the parts did not reach the final step")
	}
}
