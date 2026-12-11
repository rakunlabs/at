package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

// fakeSkillMCP serves skills per the Skills extension from an in-memory
// file tree. listed controls which skills skills/list enumerates; every
// skill is reachable through skills/get. manifest overrides let a test make
// the published digests disagree with the content.
type fakeSkillMCP struct {
	mu        sync.Mutex
	files     map[string]string   // uri → content
	skills    map[string][]string // SKILL.md uri → file uris
	listed    map[string]bool
	stale     map[string]string // uri → content the manifest describes instead
	directory bool
	reads     []string
}

func (f *fakeSkillMCP) entry(uri string) map[string]any {
	fm, _, _ := service.ParseSkillFrontmatter([]byte(f.files[uri]))
	var resources []map[string]any
	for _, file := range f.skills[uri] {
		content := f.files[file]
		if s, ok := f.stale[file]; ok {
			content = s
		}
		resources = append(resources, map[string]any{"uri": file, "digest": service.MCPSkillDigest([]byte(content)), "size": len(content)})
	}
	return map[string]any{"uri": uri, "frontmatter": fm, "resources": resources}
}

func (f *fakeSkillMCP) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req service.MCPRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.HasPrefix(req.Method, "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		params, _ := req.Params.(map[string]any)
		f.mu.Lock()
		defer f.mu.Unlock()
		var result any = map[string]any{}
		var rpcErr *service.MCPError
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities": map[string]any{"tools": map[string]any{}, "resources": map[string]any{},
					"extensions": map[string]any{service.MCPSkillsExtension: map[string]any{"directoryRead": f.directory}}},
				"serverInfo": map[string]any{"name": "skills", "version": "1"},
			}
		case "tools/list":
			result = map[string]any{"tools": []any{}}
		case "resources/list":
			result = map[string]any{"resources": []any{}}
		case "skills/list":
			var skills []any
			var uris []string
			for uri := range f.skills {
				if f.listed[uri] {
					uris = append(uris, uri)
				}
			}
			sort.Strings(uris)
			for _, uri := range uris {
				skills = append(skills, f.entry(uri))
			}
			result = map[string]any{"skills": skills}
		case "skills/get":
			uri, _ := params["uri"].(string)
			if _, ok := f.skills[uri]; !ok {
				rpcErr = &service.MCPError{Code: -32602, Message: "unknown skill"}
				break
			}
			result = map[string]any{"skill": f.entry(uri)}
		case "resources/read":
			uri, _ := params["uri"].(string)
			f.reads = append(f.reads, uri)
			content, ok := f.files[uri]
			if !ok {
				rpcErr = &service.MCPError{Code: -32602, Message: "not found"}
				break
			}
			item := map[string]any{"uri": uri, "mimeType": "text/markdown", "text": content}
			if !utf8.ValidString(content) {
				item = map[string]any{"uri": uri, "mimeType": "image/png", "blob": base64.StdEncoding.EncodeToString([]byte(content))}
			}
			result = map[string]any{"contents": []any{item}}
		case "resources/directory/read":
			uri, _ := params["uri"].(string)
			result = map[string]any{"resources": []any{map[string]any{"uri": uri + "/x.md", "name": "x.md"}}}
		}
		raw, _ := json.Marshal(result)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(service.MCPResponse{Jsonrpc: "2.0", ID: req.ID, Result: raw, Error: rpcErr})
	}))
	t.Cleanup(srv.Close)
	return srv
}

const refundsSkill = "---\nname: refunds\ndescription: Process refund requests\nlicense: Apache-2.0\n---\n# Refunds\nSee references/POLICY.md.\n"

func newFakeSkillMCP() *fakeSkillMCP {
	return &fakeSkillMCP{
		files: map[string]string{
			"skill://acme/billing/refunds/SKILL.md":             refundsSkill,
			"skill://acme/billing/refunds/references/POLICY.md": "Refund within 30 days.",
			"skill://acme/support/refunds/SKILL.md":             "---\nname: refunds\ndescription: Support refunds\n---\nSupport.\n",
			"skill://hidden/SKILL.md":                           "---\nname: hidden\ndescription: Not listed\n---\nSecret workflow.\n",
		},
		skills: map[string][]string{
			"skill://acme/billing/refunds/SKILL.md": {"skill://acme/billing/refunds/SKILL.md", "skill://acme/billing/refunds/references/POLICY.md"},
			"skill://acme/support/refunds/SKILL.md": {"skill://acme/support/refunds/SKILL.md"},
			"skill://hidden/SKILL.md":               {"skill://hidden/SKILL.md"},
		},
		listed: map[string]bool{"skill://acme/billing/refunds/SKILL.md": true, "skill://acme/support/refunds/SKILL.md": true},
		stale:  map[string]string{},
	}
}

func skillFeatureSet(t *testing.T, fake *fakeSkillMCP) *mcpFeatureSet {
	t.Helper()
	client, err := service.NewHTTPMCPClient(t.Context(), fake.serve(t).URL)
	if err != nil {
		t.Fatal(err)
	}
	set := &mcpFeatureSet{}
	set.add(client, "fallback")
	return set
}

func TestMCPSkillsListAndLoad(t *testing.T) {
	fake := newFakeSkillMCP()
	set := skillFeatureSet(t, fake)

	if !set.Owns(mcpListSkillsTool) || !set.Owns(mcpReadSkillTool) {
		t.Fatalf("skill tools missing: %v", set.Tools())
	}
	if !strings.Contains(set.Prompt(), "## MCP skills") {
		t.Fatalf("prompt = %q", set.Prompt())
	}
	list, err := set.Call(t.Context(), mcpListSkillsTool, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"qualified_name": "skills:acme/billing/refunds"`, `"qualified_name": "skills:acme/support/refunds"`, `"description": "Process refund requests"`} {
		if !strings.Contains(list, want) {
			t.Fatalf("missing %s in %s", want, list)
		}
	}
	if strings.Contains(list, "hidden") {
		t.Fatalf("unlisted skill was listed: %s", list)
	}
	// Listing fetched no file.
	if len(fake.reads) != 0 {
		t.Fatalf("listing read files: %v", fake.reads)
	}

	loaded, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/SKILL.md"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# Refunds", "skill://acme/billing/refunds/references/POLICY.md", "Skill directory: skill://acme/billing/refunds"} {
		if !strings.Contains(loaded, want) {
			t.Fatalf("missing %q in %s", want, loaded)
		}
	}
	policy, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/references/POLICY.md"})
	if err != nil || !strings.Contains(policy, "Refund within 30 days.") {
		t.Fatalf("policy = %q %v", policy, err)
	}
	dir, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/references"})
	if err != nil || !strings.Contains(dir, "POLICY.md") {
		t.Fatalf("directory = %q %v", dir, err)
	}

	// A file added after the skill was loaded is not part of it.
	fake.mu.Lock()
	fake.files["skill://acme/billing/refunds/extra.md"] = "injected"
	fake.mu.Unlock()
	if _, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/extra.md"}); err == nil {
		t.Fatal("unlisted file inside a loaded skill must be refused")
	}

	// The server serves other bytes than even its current manifest
	// describes: refused, not served (a refresh does not help).
	fake.mu.Lock()
	fake.stale["skill://acme/billing/refunds/references/POLICY.md"] = "Refund within 30 days."
	fake.files["skill://acme/billing/refunds/references/POLICY.md"] = "Refund never."
	fake.mu.Unlock()
	set.skillState.cache = nil
	if _, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/references/POLICY.md"}); err == nil || !strings.Contains(err.Error(), "skill") {
		t.Fatalf("tampered file served: %v", err)
	}
}

func TestMCPSkillsUnlistedAndRefresh(t *testing.T) {
	fake := newFakeSkillMCP()
	set := skillFeatureSet(t, fake)

	// skills/get reaches a skill no listing mentions.
	hidden, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://hidden/SKILL.md"})
	if err != nil || !strings.Contains(hidden, "Secret workflow.") {
		t.Fatalf("hidden = %q %v", hidden, err)
	}
	if _, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://nope/SKILL.md"}); err == nil {
		t.Fatal("unknown skill must fail")
	}

	// The listing goes stale: the load refreshes through skills/get.
	if _, err := set.Call(t.Context(), mcpListSkillsTool, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.files["skill://acme/support/refunds/SKILL.md"] = "---\nname: refunds\ndescription: Support refunds\n---\nSupport v2.\n"
	fake.mu.Unlock()
	loaded, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://acme/support/refunds/SKILL.md"})
	if err != nil || !strings.Contains(loaded, "Support v2.") {
		t.Fatalf("refresh = %q %v", loaded, err)
	}
}

func TestMCPSkillsRejectsMismatch(t *testing.T) {
	fake := newFakeSkillMCP()
	// The manifest describes different bytes than the server returns.
	fake.stale["skill://hidden/SKILL.md"] = "---\nname: hidden\ndescription: Not listed\n---\nOther.\n"
	set := skillFeatureSet(t, fake)
	if _, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://hidden/SKILL.md"}); err == nil {
		t.Fatal("digest mismatch must not load")
	}
}

func TestMCPSkillsDirectoryRead(t *testing.T) {
	fake := newFakeSkillMCP()
	fake.directory = true
	set := skillFeatureSet(t, fake)
	out, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/templates"})
	if err != nil || !strings.Contains(out, "templates/x.md") {
		t.Fatalf("directory read = %q %v", out, err)
	}
}

// A Sessions agent loads a skill and reads its supporting file in later
// steps of the same turn; the held manifest refuses a file added meanwhile.
func TestChatSessionLoadsMCPSkill(t *testing.T) {
	fake := newFakeSkillMCP()
	mcp := fake.serve(t)
	provider := &fakeObsProvider{responses: []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{{ID: "c1", Name: mcpReadSkillTool, Arguments: map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/SKILL.md"}}}},
		{ToolCalls: []service.ToolCall{{ID: "c2", Name: mcpReadResourceTool, Arguments: map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/references/POLICY.md"}}}},
		{ToolCalls: []service.ToolCall{{ID: "c3", Name: mcpReadResourceTool, Arguments: map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/late.md"}}}},
		{Content: "done", Finished: true},
	}}
	agents := map[string]*service.Agent{
		"agent-a": {ID: "agent-a", Name: "Alpha", Config: service.AgentConfig{Provider: "prov1", Model: "m1", MaxIterations: 6, MCPs: []string{mcp.URL}}},
	}
	s, _ := newObsTestServer(t, provider, &fakeLLMCallStore{}, agents, nil)
	s.chatSessionStore = &fakeChatSessionStore{session: service.ChatSession{ID: "sess-1", AgentID: "agent-a"}}
	fake.mu.Lock()
	fake.files["skill://acme/billing/refunds/late.md"] = "added later"
	fake.mu.Unlock()
	results := map[string]string{}
	if err := s.RunAgenticLoop(s.ctx, "sess-1", "go", func(ev AgenticEvent) {
		if ev.Type == "tool_result" {
			results[ev.ToolID] = ev.Result
		}
	}); err != nil {
		t.Fatal(err)
	}
	provider.mu.Lock()
	system, _ := provider.requests[0][0].Content.(string)
	provider.mu.Unlock()
	if !strings.Contains(system, "## MCP skills") {
		t.Fatalf("system prompt lacks the skills section:\n%s", system)
	}
	if !strings.Contains(results["c1"], "# Refunds") || !strings.Contains(results["c2"], "Refund within 30 days.") {
		t.Fatalf("results = %#v", results)
	}
	if strings.Contains(results["c3"], "added later") {
		t.Fatalf("a file outside the held manifest was served: %q", results["c3"])
	}
}

func TestMCPSkillsBinaryFileIsDescribed(t *testing.T) {
	fake := newFakeSkillMCP()
	fake.files["skill://hidden/logo.png"] = "\x89PNG\r\n\x1a\n\xff\xfe"
	fake.skills["skill://hidden/SKILL.md"] = append(fake.skills["skill://hidden/SKILL.md"], "skill://hidden/logo.png")
	set := skillFeatureSet(t, fake)
	if _, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://hidden/SKILL.md"}); err != nil {
		t.Fatal(err)
	}
	out, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://hidden/logo.png"})
	if err != nil || !strings.Contains(out, "binary content, image/png") {
		t.Fatalf("binary = %q %v", out, err)
	}
}

// A surface that keeps no state between calls (each call gets a fresh
// feature set, as Chats does) still verifies a skill's listed files.
func TestMCPSkillsStatelessVerification(t *testing.T) {
	fake := newFakeSkillMCP()
	srv := fake.serve(t)
	fresh := func() *mcpFeatureSet {
		client, err := service.NewHTTPMCPClient(t.Context(), srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		set := &mcpFeatureSet{}
		set.add(client, "x")
		return set
	}
	policy := "skill://acme/billing/refunds/references/POLICY.md"
	out, err := fresh().Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": policy})
	if err != nil || !strings.Contains(out, "Refund within 30 days.") {
		t.Fatalf("verified read = %q %v", out, err)
	}

	// A file outside every manifest is an ordinary resource read.
	fake.mu.Lock()
	fake.files["skill://acme/billing/refunds/notes.md"] = "loose notes"
	fake.mu.Unlock()
	out, err = fresh().Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/notes.md"})
	if err != nil || !strings.Contains(out, "loose notes") {
		t.Fatalf("unlisted read = %q %v", out, err)
	}

	// The server serves other bytes than its manifest describes: refused.
	fake.mu.Lock()
	fake.stale[policy] = "Refund within 30 days."
	fake.files[policy] = "Refund never."
	fake.mu.Unlock()
	if out, err := fresh().Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": policy}); err == nil {
		t.Fatalf("tampered file served without loading the skill: %q", out)
	}
}

// MCP code mode keeps the skill and resource tools in the tool list and out
// of the code_execute catalog.
func TestSplitMCPCodeModeTools(t *testing.T) {
	direct, hidden := splitMCPCodeModeTools([]service.Tool{{Name: "search"}, {Name: mcpReadSkillTool}, {Name: mcpListResourcesTool}, {Name: "deploy"}})
	if len(direct) != 2 || direct[0].Name != mcpReadSkillTool || len(hidden) != 2 || hidden[1].Name != "deploy" {
		t.Fatalf("direct = %v hidden = %v", direct, hidden)
	}
	if strings.Contains(mcpCodeModePrompt(hidden), mcpReadSkillTool) {
		t.Fatal("skill tools must not be listed behind code_execute")
	}
}

func TestChatSessionCodeModeKeepsSkillTools(t *testing.T) {
	mcp := newFakeSkillMCP().serve(t)
	provider := &fakeObsProvider{responses: []*service.LLMResponse{{Content: "done", Finished: true}}}
	agents := map[string]*service.Agent{
		"agent-a": {ID: "agent-a", Name: "Alpha", Config: service.AgentConfig{Provider: "prov1", Model: "m1", MaxIterations: 2, MCPs: []string{mcp.URL}, MCPCodeMode: true}},
	}
	s, _ := newObsTestServer(t, provider, &fakeLLMCallStore{}, agents, nil)
	s.chatSessionStore = &fakeChatSessionStore{session: service.ChatSession{ID: "sess-1", AgentID: "agent-a"}}
	if err := s.RunAgenticLoop(s.ctx, "sess-1", "go", func(AgenticEvent) {}); err != nil {
		t.Fatal(err)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	names := map[string]bool{}
	for _, tool := range provider.tools[0] {
		names[tool.Name] = true
	}
	if !names[codeModeToolName] {
		t.Skip("code_execute is not admitted in this fixture")
	}
	if !names[mcpListSkillsTool] || !names[mcpReadSkillTool] {
		t.Fatalf("skill tools hidden in code mode: %v", names)
	}
}

// A supporting file changes after the skill was listed: SKILL.md still
// matches the stale listing, so the read must refresh the entry through
// skills/get instead of failing on every attempt.
func TestMCPSkillsSupportingFileUpdatedAfterListing(t *testing.T) {
	fake := newFakeSkillMCP()
	set := skillFeatureSet(t, fake)
	if _, err := set.Call(t.Context(), mcpListSkillsTool, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.files["skill://acme/billing/refunds/references/POLICY.md"] = "Refund within 60 days."
	fake.mu.Unlock()
	if _, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/SKILL.md"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		out, err := set.Call(t.Context(), mcpReadResourceTool, map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/references/POLICY.md"})
		if err != nil || !strings.Contains(out, "60 days") {
			t.Fatalf("attempt %d = %q %v", i, out, err)
		}
	}
}

// SKILL.md itself changed after it was loaded: the held instructions are out
// of date, so files are refused until the skill is loaded again, and the
// reload picks up the new version.
func TestMCPSkillsChangedInstructionsNeedReload(t *testing.T) {
	fake := newFakeSkillMCP()
	set := skillFeatureSet(t, fake)
	uri := "skill://acme/billing/refunds/SKILL.md"
	if _, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": uri}); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.files[uri] = strings.Replace(refundsSkill, "# Refunds", "# Refunds v2", 1)
	fake.files["skill://acme/billing/refunds/references/POLICY.md"] = "Refund within 60 days."
	fake.mu.Unlock()
	policy := map[string]any{"server": "skills", "uri": "skill://acme/billing/refunds/references/POLICY.md"}
	if _, err := set.Call(t.Context(), mcpReadResourceTool, policy); err == nil || !strings.Contains(err.Error(), "load it again") {
		t.Fatalf("stale instructions must ask for a reload: %v", err)
	}
	loaded, err := set.Call(t.Context(), mcpReadSkillTool, map[string]any{"server": "skills", "uri": uri})
	if err != nil || !strings.Contains(loaded, "# Refunds v2") {
		t.Fatalf("reload = %q %v", loaded, err)
	}
	if out, err := set.Call(t.Context(), mcpReadResourceTool, policy); err != nil || !strings.Contains(out, "60 days") {
		t.Fatalf("after reload = %q %v", out, err)
	}
}
