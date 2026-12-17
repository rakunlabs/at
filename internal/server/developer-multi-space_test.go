package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/devmachine"
	"github.com/rakunlabs/at/internal/service"
)

// TestDeveloperToolsAcrossAttachedSpaces drives one Chats conversation that
// works in two spaces: its own and one it attached. The space argument moves
// a call there, the conversation's project is not applied to the other space,
// dev_spaces lists both, and an unattached space is refused.
func TestDeveloperToolsAcrossAttachedSpaces(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	s, _, tokens := playgroundFixture(t)
	if _, ok := s.store.(service.DeveloperMachineStorer); !ok {
		t.Skip("needs the postgres store")
	}
	srv := httptest.NewServer(s.server)
	t.Cleanup(srv.Close)
	token := tokens[0]

	w := developerAPIRequest(s, token, "POST", "/api/v1/developer-machines", `{"name":"Laptop"}`, nil)
	var pairing struct {
		Token   string                   `json:"token"`
		Machine service.DeveloperMachine `json:"machine"`
	}
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &pairing) != nil {
		t.Fatalf("create computer: %d %s", w.Code, w.Body)
	}
	w = developerAPIRequest(s, "", "POST", "/gateway/v1/developer-machines/pair", `{"token":"`+pairing.Token+`","info":{"os":"linux","arch":"amd64"}}`, nil)
	var paired struct {
		Credential string `json:"credential"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &paired) != nil {
		t.Fatalf("pair: %d %s", w.Code, w.Body)
	}
	shared := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	agent := &devmachine.Agent{Server: srv.URL + "/at", Credential: paired.Credential, Root: shared, Version: "test"}
	go func() { _ = agent.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for !s.developerMachines.Online(pairing.Machine.ID) {
		if time.Now().After(deadline) {
			t.Fatal("agent did not connect")
		}
		time.Sleep(20 * time.Millisecond)
	}

	create := func(name, root string) service.DeveloperSpace {
		t.Helper()
		w := developerAPIRequest(s, token, "POST", "/api/v1/developer-spaces", `{"name":"`+name+`","kind":"machine","machine_id":"`+pairing.Machine.ID+`","root_path":"`+root+`"}`, nil)
		var space service.DeveloperSpace
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &space) != nil {
			t.Fatalf("create space: %d %s", w.Code, w.Body)
		}
		return space
	}
	build, test, other := create("Build", "build"), create("Test", "test"), create("Other", "other")

	call := func(name, args, spaces string) developerToolResult {
		t.Helper()
		w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/tools/call",
			`{"name":"`+name+`","arguments":`+args+`,"project":"app","space":"`+build.ID+`","spaces":`+spaces+`,"session_id":"conv-1"}`, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		var r developerToolResult
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		return r
	}
	attached := `["` + test.ID + `"]`

	// The conversation's own space uses its project.
	if r := call("dev_write_file", `{"path":"a.txt","content":"build\n"}`, attached); r.Error != "" || r.Space != "" {
		t.Fatalf("write in own space: %+v", r)
	}
	if data, err := os.ReadFile(filepath.Join(shared, "build", "app", "a.txt")); err != nil || string(data) != "build\n" {
		t.Fatalf("own space file = %q %v", data, err)
	}
	// By name, the attached space; its root is not the conversation's project.
	if r := call("dev_write_file", `{"path":"b.txt","content":"test\n","space":"test"}`, attached); r.Error != "" || r.Space != test.ID || r.Project != "" {
		t.Fatalf("write in attached space: %+v", r)
	}
	if data, err := os.ReadFile(filepath.Join(shared, "test", "b.txt")); err != nil || string(data) != "test\n" {
		t.Fatalf("attached space file = %q %v", data, err)
	}
	if r := call("dev_bash", `{"command":"pwd","space":"`+test.ID+`"}`, attached); r.Error != "" || !strings.Contains(r.Output, filepath.Join(shared, "test")) {
		t.Fatalf("bash in attached space: %+v", r)
	}
	// dev_spaces lists the own space first, then the attached one only.
	r := call("dev_spaces", `{}`, attached)
	if !strings.HasPrefix(r.Output, "Build\t") || !strings.Contains(r.Output, "Test\t") || strings.Contains(r.Output, "Other") {
		t.Fatalf("dev_spaces: %q", r.Output)
	}
	// A space the conversation did not attach is refused, even the caller's own.
	if r := call("dev_read_file", `{"path":"x","space":"`+other.ID+`"}`, attached); !strings.Contains(r.Error, "is attached to this conversation") || r.Space != "" {
		t.Fatalf("unattached space: %+v", r)
	}
	if r := call("dev_read_file", `{"path":"b.txt","space":"test"}`, `[]`); !strings.Contains(r.Error, "is attached to this conversation") {
		t.Fatalf("no attachments: %+v", r)
	}
	// An MCP server inside the attached space is offered and called from the
	// conversation's own space under its own name.
	echo := buildMCPEcho(t)
	testHeader := map[string]string{"X-AT-Developer-Space": test.ID}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"echo","transport":"stdio","command":"`+echo+`"}`, testHeader); w.Code != http.StatusOK {
		t.Fatalf("add MCP server: %d %s", w.Code, w.Body)
	}
	attachedTool := developerMCPToolNameIn(developerSpaceTag(test.ID), "echo", "echo")
	if !strings.HasPrefix(attachedTool, "dev_mcpx_") {
		t.Fatalf("attached tool name = %q", attachedTool)
	}
	w = developerAPIRequest(s, token, "GET", "/api/v1/developer-space/tools?spaces="+test.ID, "", map[string]string{"X-AT-Developer-Space": build.ID})
	if !strings.Contains(w.Body.String(), `"`+attachedTool+`"`) || !strings.Contains(w.Body.String(), `"space_name":"Test"`) {
		t.Fatalf("tool list lacks the attached space's MCP server: %s", w.Body)
	}
	w = developerAPIRequest(s, token, "GET", "/api/v1/developer-space/tools", "", map[string]string{"X-AT-Developer-Space": build.ID})
	if strings.Contains(w.Body.String(), attachedTool) {
		t.Fatalf("an unattached space's MCP server was offered: %s", w.Body)
	}
	if r := call(attachedTool, `{"text":"hi"}`, attached); r.Error != "" || !strings.Contains(r.Output, "echo:hi") || !strings.Contains(r.Output, filepath.Join(shared, "test")) {
		t.Fatalf("attached MCP call: %+v", r)
	}
	if r := call(attachedTool, `{"text":"hi"}`, `[]`); !strings.Contains(r.Error, "no longer attached") {
		t.Fatalf("detached MCP call: %+v", r)
	}

	// The diff block carries the space so the page links into it.
	stored := developerResultStoredText(developerToolResult{Output: "x", Project: "p", Space: test.ID, Changed: []string{"f"}})
	if !strings.Contains(stored, `"space":"`+test.ID+`"`) {
		t.Fatalf("stored result lacks the space: %s", stored)
	}
}
