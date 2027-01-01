package server

import (
	"context"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

func developerRunContext(t *testing.T, s *Server, change func(*service.ExecutionProvenance)) context.Context {
	t.Helper()
	p, _, ok := service.ExecutionFromContext(s.ctx)
	if !ok {
		t.Fatal("fixture has no execution")
	}
	change(&p)
	ctx, err := s.BindRuntimeExecution(t.Context(), p, func(context.Context, service.ExecutionProvenance, service.ExecutionAction) (service.ExecutionValidation, error) {
		return service.ExecutionValidation{
			Policy:            service.ExecutionPolicy{WorkspaceID: p.WorkspaceID, Version: p.PolicyVersion, Mode: service.ExecutionTrustedHost, GrantedBy: "test-platform-admin", AllowAllTools: true},
			MembershipVersion: p.MembershipVersion, Allowed: true,
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// The organization loop offers an agent's dev_* tools, keeps the project a
// clone selected, and refuses a command that needs approval.
func TestDeveloperToolsInOrganizationTask(t *testing.T) {
	call := func(id, name string, args map[string]any) *service.LLMResponse {
		return &service.LLMResponse{ToolCalls: []service.ToolCall{{ID: id, Name: name, Arguments: args}}}
	}
	provider := &fakeObsProvider{responses: []*service.LLMResponse{
		call("1", "dev_clone", map[string]any{"remote": "https://example.com/shop.git"}),
		call("2", "dev_bash", map[string]any{"command": "go test ./..."}),
		call("3", "dev_bash", map[string]any{"command": "git push origin main"}),
		{Content: "done", Finished: true},
	}}
	agent := &service.Agent{ID: "agent-a", Name: "Coder", Config: service.AgentConfig{Provider: "prov1", Model: "m1", MaxIterations: 6, DeveloperTools: true, DeveloperRuns: true}}
	s, tasks := newObsTestServer(t, provider, &fakeLLMCallStore{}, map[string]*service.Agent{"agent-a": agent}, nil)
	p, _, _ := service.ExecutionFromContext(s.ctx)
	agent.OwnerUserID = p.UserID
	space := &fakeDeveloperSpace{}
	s.channelDeveloperExec = space.exec
	task, _ := tasks.CreateTask(s.ctx, service.Task{OrganizationID: "org1", AssignedAgentID: "agent-a", Title: "fix"})
	if err := s.runOrgDelegation(s.ctx, &service.Organization{ID: "org1"}, task, "agent-a", 0); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(space.seen(), "|"); got != "dev_clone@|dev_bash@shop:go test ./..." {
		t.Fatalf("calls = %s", got)
	}

	// A shared agent's author is somebody else: every command needs approval.
	agent.OwnerUserID = ""
	tools := s.newAgentMCPTools("test", nil)
	tools.addDeveloperTools(s.ctx, agent)
	if _, err := tools.Call(s.ctx, "dev_bash", map[string]any{"command": "ls"}, 0); err == nil {
		t.Fatal("a shared agent ran a command without approval")
	}
	if _, err := tools.Call(contextWithDeveloperApproval(s.ctx), "dev_bash", map[string]any{"command": "ls"}, 0); err != nil {
		t.Fatal(err)
	}
}

func TestDeveloperRunAdmission(t *testing.T) {
	agent := &service.Agent{ID: "a", Config: service.AgentConfig{DeveloperTools: true, DeveloperRuns: true}}
	s, _ := newObsTestServer(t, &fakeObsProvider{}, &fakeLLMCallStore{}, nil, nil)
	if !s.developerRunAllowed(s.ctx, agent) {
		t.Fatal("a person's own run was refused")
	}
	if s.developerRunAllowed(s.ctx, &service.Agent{Config: service.AgentConfig{DeveloperTools: true}}) {
		t.Fatal("the channel switch alone must not widen other runs")
	}
	actor, _ := service.AccessPrincipalFromContext(s.ctx)
	for name, change := range map[string]func(*service.ExecutionProvenance){
		"bot or webhook": func(p *service.ExecutionProvenance) { p.ServiceID, p.ServiceVersion = "svc", 1 },
		"mcp sign-in":    func(p *service.ExecutionProvenance) { p.GrantID = "g" },
		"agent gateway":  func(p *service.ExecutionProvenance) { p.ActorTokenID = "t" },
	} {
		ctx := service.WithAccessPrincipal(developerRunContext(t, s, change), actor)
		if s.developerRunAllowed(ctx, agent) {
			t.Errorf("%s got Developer Space tools", name)
		}
	}
	scheduled := service.WithAccessPrincipal(developerRunContext(t, s, func(p *service.ExecutionProvenance) { p.ServiceID, p.ServiceVersion = "svc", 1 }), actor)
	if !s.developerRunAllowed(workflow.ContextWithCronRun(scheduled, &workflow.CronRun{ID: "cron"}), agent) {
		t.Error("a schedule was refused")
	}
}

// Workflow agents reach MCP skills through one held connection per run.
func TestWorkflowAgentExtrasLoadSkills(t *testing.T) {
	fake := newFakeSkillMCP()
	s, _ := newObsTestServer(t, &fakeObsProvider{}, &fakeLLMCallStore{}, nil, nil)
	extras := s.workflowAgentExtras(s.ctx, workflow.AgentExtrasRequest{MCPURLs: []string{fake.serve(t).URL}})
	defer extras.Close()
	if !strings.Contains(extras.Prompt, "## MCP skills") {
		t.Fatalf("prompt = %q", extras.Prompt)
	}
	out, err := extras.Toolset.Call(s.ctx, mcpReadSkillTool, map[string]any{"server": "skills", "uri": "skill://hidden/SKILL.md"})
	if err != nil || !strings.Contains(out, "Secret workflow.") {
		t.Fatalf("skill = %q %v", out, err)
	}
}
