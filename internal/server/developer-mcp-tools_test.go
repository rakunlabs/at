package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// TestDeveloperMCPManageTools adds, updates, lists and removes a server with
// the dev_* tools on a real connected computer.
func TestDeveloperMCPManageTools(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	echo := buildMCPEcho(t)
	s, token, space, _ := developerMachineSpaceFixture(t)
	call := func(name string, args map[string]any, mcp []string) developerToolResult {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"name": name, "arguments": args, "project": "", "space": space.ID, "mcp": mcp})
		w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/tools/call", string(body), nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		var r developerToolResult
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		return r
	}
	ref := space.ID + "/echo"
	stdio := func(extra map[string]any) map[string]any {
		args := map[string]any{"name": "echo", "transport": "stdio", "command": echo}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}

	// An explicit empty selection does not hide the check of the new server.
	r := call(developerAddMCPTool, stdio(nil), []string{})
	if r.Error != "" || r.MCPAdded != ref || !strings.Contains(r.Output, "dev_mcp_echo__echo") {
		t.Fatalf("add: %+v", r)
	}
	if r := call("dev_mcp_echo__echo", map[string]any{"text": "hi"}, []string{ref}); r.Error != "" || !strings.Contains(r.Output, "echo:hi") {
		t.Fatalf("call: %+v", r)
	}
	if r := call(developerListMCPTool, map[string]any{}, []string{}); !strings.Contains(r.Output, "not enabled in this conversation") || !strings.Contains(r.Output, "dev_mcp_echo__echo") {
		t.Fatalf("list: %+v", r)
	}

	// A secret is asked for by name, and the value the person enters survives
	// a repeated call without ever reaching the model.
	secret := stdio(map[string]any{"secret_env": []string{"MCPECHO_TAG"}})
	if r := call(developerAddMCPTool, secret, nil); r.Error != "" || !strings.Contains(r.Output, "not started") || !strings.Contains(r.Output, "MCPECHO_TAG") {
		t.Fatalf("missing secret: %+v", r)
	}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"echo","transport":"stdio","command":"`+echo+`","env":{"MCPECHO_TAG":"s3cret"}}`, map[string]string{"X-AT-Developer-Space": space.ID}); w.Code != http.StatusOK {
		t.Fatalf("enter secret: %d %s", w.Code, w.Body)
	}
	if r := call(developerAddMCPTool, secret, nil); r.Error != "" || !strings.Contains(r.Output, "answers with 1 tools") || strings.Contains(r.Output, "s3cret") {
		t.Fatalf("kept secret: %+v", r)
	}
	if r := call(developerListMCPTool, map[string]any{}, nil); strings.Contains(r.Output, "s3cret") {
		t.Fatalf("list shows the secret: %+v", r)
	}
	// Another program does not inherit it.
	other := stdio(map[string]any{"args": []string{"-x"}, "secret_env": []string{"MCPECHO_TAG"}})
	if r := call(developerAddMCPTool, other, nil); !strings.Contains(r.Output, "were dropped") || !strings.Contains(r.Output, "not started") {
		t.Fatalf("secret moved to another command: %+v", r)
	}

	// Values in arguments the tool does not have are refused, not dropped.
	if r := call(developerAddMCPTool, map[string]any{"name": "api", "transport": "remote", "url": "https://x.example/mcp", "headers": map[string]any{"Authorization": "x"}}, nil); r.Error == "" || r.MCPAdded != "" {
		t.Fatalf("headers accepted: %+v", r)
	}
	if r := call(developerAddMCPTool, map[string]any{"name": "api", "transport": "remote", "url": "https://x.example/mcp", "oauth": true}, nil); r.Error != "" || !strings.Contains(r.Output, "sign in") {
		t.Fatalf("oauth: %+v", r)
	}
	if r := call(developerAddMCPTool, map[string]any{"name": "dead", "transport": "http", "port": mcpFreePort(t)}, nil); r.Error != "" || !strings.Contains(r.Output, "did not answer") {
		t.Fatalf("dead server: %+v", r)
	}

	if r := call(developerRemoveMCPTool, map[string]any{"name": "echo"}, nil); r.Error != "" || r.MCPRemoved != ref {
		t.Fatalf("remove: %+v", r)
	}
	if r := call(developerRemoveMCPTool, map[string]any{"name": "echo"}, nil); r.Error == "" {
		t.Fatalf("second remove: %+v", r)
	}
}

func TestDeveloperMCPManageAdmission(t *testing.T) {
	for _, name := range []string{developerAddMCPTool, developerRemoveMCPTool, developerListMCPTool} {
		if isDeveloperMCPTool(name) || !isDeveloperTool(name) {
			t.Errorf("%s must not be routed to an MCP server", name)
		}
	}
	for _, name := range []string{developerAddMCPTool, developerRemoveMCPTool} {
		if !developerCallNeedsApproval(name, nil, []string{"add *"}, developerModeAsk) || !developerCallNeedsApproval(name, nil, nil, developerModeAuto) || developerCallNeedsApproval(name, nil, nil, developerModeAll) {
			t.Errorf("%s approval", name)
		}
		if slices.ContainsFunc(channelDeveloperTools(), func(tool service.Tool) bool { return tool.Name == name }) {
			t.Errorf("%s offered in channels", name)
		}
	}
	exec := func(context.Context, string, map[string]any, string) (developerToolResult, error) {
		t.Fatal("ran from a script")
		return developerToolResult{}, nil
	}
	inner := func(context.Context) (*service.CodeModeToolset, func(), error) { return nil, nil, nil }
	set, _, err := withDeveloperCodeMode(inner, &codeModeDeveloper{Mode: developerModeAll}, exec)(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Call(t.Context(), developerAddMCPTool, nil); err == nil || !strings.Contains(err.Error(), "directly") {
		t.Fatalf("script call: %v", err)
	}
	if got := updateDeveloperMCPSelection(nil, developerToolResult{MCPAdded: "s/a"}); got != nil {
		t.Fatalf("nil follows every server: %v", got)
	}
	if got := updateDeveloperMCPSelection([]string{}, developerToolResult{MCPAdded: "s/a"}); !slices.Equal(got, []string{"s/a"}) {
		t.Fatalf("added: %v", got)
	}
	if got := updateDeveloperMCPSelection([]string{"s/a"}, developerToolResult{MCPRemoved: "s/a"}); got == nil || len(got) != 0 {
		t.Fatalf("removed: %v", got)
	}
}

// TestChatBackgroundRunAddsMCPServer: the call waits for approval, then the
// same run's next model call has the new server's tools and the selection is
// stored on the conversation.
func TestChatBackgroundRunAddsMCPServer(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	echo := buildMCPEcho(t)
	s, token, space, _ := developerMachineSpaceFixture(t)
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{{ID: "m1", Name: developerAddMCPTool, Arguments: map[string]any{"name": "echo", "transport": "stdio", "command": echo}}}, FinishReason: "tool_calls"},
		{ToolCalls: []service.ToolCall{{ID: "m2", Name: "dev_mcp_echo__echo", Arguments: map[string]any{"text": "now"}}}, FinishReason: "tool_calls"},
		{Content: "Added.", FinishReason: "stop", Finished: true},
	}}
	s.providerMu.Lock()
	s.providers = map[string]ProviderInfo{"runprov": {provider: p, providerType: "openai", models: []string{"model"}}}
	s.providerMu.Unlock()
	c := chatRunConversation(t, s, token, `{"background":true,"developer_tools":true,"developer_mode":"auto","developer_mcp":[],"developer_space":"`+space.ID+`"}`, "add it")
	w := chatRunRequest(s, token, "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-run-mcp-0001"})
	if !strings.Contains(w.Body.String(), `"type":"approval"`) {
		t.Fatalf("did not wait: %s", w.Body)
	}
	w = chatRunRequest(s, token, "POST", "/"+c.ID+"/run", `{"approvals":{"m1":"once"}}`, map[string]string{"X-AT-Stream-ID": "chat-run-mcp-0002"})
	if !strings.Contains(w.Body.String(), `"content":"Added."`) || !strings.Contains(w.Body.String(), "echo:now") {
		t.Fatalf("continuation: %s", w.Body)
	}
	if !slices.ContainsFunc(p.tools[1], func(tool service.Tool) bool { return tool.Name == "dev_mcp_echo__echo" }) {
		t.Fatal("the new tool was not offered in the same run")
	}
	if got := playgroundRequest(s, token, "GET", "/"+c.ID, "").Body.String(); !strings.Contains(got, `"developer_mcp":["`+space.ID+`/echo"]`) {
		t.Fatalf("selection not stored: %s", got)
	}
}
