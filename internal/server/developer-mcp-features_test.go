package server

import (
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// An agent loads a skill published by an MCP server inside a Developer Space,
// and loses it when the server is removed from the space.
func TestSpaceMCPSkillsReachAgents(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	s, token, space, _ := developerMachineSpaceFixture(t)
	header := map[string]string{"X-AT-Developer-Space": space.ID}
	u, _ := url.Parse(newFakeSkillMCP().serve(t).URL)
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", fmt.Sprintf(`{"name":"kit","transport":"http","port":%s,"path":"/"}`, u.Port()), header); w.Code != 200 {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	actor, _, err := s.store.(service.WorkspaceStorer).ResolveWorkspaceAccess(t.Context(), space.WorkspaceID, space.OwnerUserID, "admin-a")
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := s.bindRuntimePrincipal(service.WithAccessPrincipal(t.Context(), actor), "sessions")
	if err != nil {
		t.Fatal(err)
	}
	tools := s.newAgentMCPTools("test", nil)
	defer tools.Close()
	tools.addSpaceTools(ctx, []string{space.ID + "/kit"})
	if !tools.Owns(mcpReadSkillTool) || !strings.Contains(tools.InstructionsPrompt(), `"kit"`) {
		t.Fatalf("skill tools missing: %v", tools.Tools())
	}
	read := func(uri string) (string, error) {
		return tools.Call(ctx, mcpReadSkillTool, map[string]any{"server": "kit", "uri": uri}, 0)
	}
	if out, err := read("skill://acme/billing/refunds/SKILL.md"); err != nil || !strings.Contains(out, "# Refunds") {
		t.Fatalf("skill = %q %v", out, err)
	}
	none := s.newAgentMCPTools("test", nil)
	none.addSpaceTools(ctx, []string{space.ID + "/other"})
	if none.Owns(mcpReadSkillTool) {
		t.Fatal("an unselected server's skills were offered")
	}
	if w := developerAPIRequest(s, token, "DELETE", "/api/v1/developer-space/mcp-servers?name=kit", "", header); w.Code != 200 {
		t.Fatalf("delete: %d", w.Code)
	}
	if _, err := read("skill://hidden/SKILL.md"); err == nil {
		t.Fatal("a removed server still served a skill")
	}
}
