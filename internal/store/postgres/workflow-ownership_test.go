package postgres

import (
	"errors"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// Personal workflows follow the skills/agents model: visible and writable only
// by their owner, published to the workspace as an independent copy, and
// duplicated under "<name> N".
func TestWorkflowOwnershipPostgres(t *testing.T) {
	p, ctx, w, _ := workspaceFixture(t)
	alice := workspaceUser(t, p, "wf-alice")
	workspaceMember(t, p, ctx, w.ID, alice, "member")
	bob := workspaceUser(t, p, "wf-bob")
	workspaceMember(t, p, ctx, w.ID, bob, "member")
	principal := func(id string) service.AccessPrincipal {
		a, _, err := p.ResolveWorkspaceAccess(t.Context(), w.ID, id, "")
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	aliceCtx := service.WithAccessPrincipal(t.Context(), principal(alice.ID))
	bobCtx := service.WithAccessPrincipal(t.Context(), principal(bob.ID))
	graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{{ID: "n1", Type: "input", Data: map[string]any{"trigger_id": "old", "alias": "hook"}}}}

	mine, err := p.CreateWorkflow(aliceCtx, service.Workflow{Name: "report", OwnerUserID: alice.ID, Graph: graph})
	if err != nil {
		t.Fatal(err)
	}
	if mine.Scope != "personal" {
		t.Fatalf("scope = %q", mine.Scope)
	}
	// Another account's personal workflow does not exist for Bob.
	if got, err := p.GetWorkflow(bobCtx, mine.ID); err != nil || got != nil {
		t.Fatalf("bob read alice's workflow: %+v %v", got, err)
	}
	if got, err := p.GetWorkflowByName(bobCtx, "report"); err != nil || got != nil {
		t.Fatalf("bob resolved alice's workflow by name: %+v %v", got, err)
	}
	if list, err := p.ListWorkflows(bobCtx, nil); err != nil || len(list.Data) != 0 {
		t.Fatalf("bob listed alice's workflow: %+v %v", list, err)
	}
	if got, err := p.UpdateWorkflow(bobCtx, mine.ID, service.Workflow{Name: "x"}); err != nil || got != nil {
		t.Fatalf("bob updated alice's workflow: %+v %v", got, err)
	}
	if _, err := p.CreateWorkflow(bobCtx, service.Workflow{Name: "spoof", OwnerUserID: alice.ID}); !errors.Is(err, service.ErrAccessDenied) {
		t.Fatalf("bob created a workflow for alice: %v", err)
	}
	// The owner may edit it with workflows.read only (members hold write here,
	// so this also covers the owner path).
	if got, err := p.UpdateWorkflow(aliceCtx, mine.ID, service.Workflow{Name: "report", Graph: graph}); err != nil || got == nil {
		t.Fatalf("alice updated her workflow: %+v %v", got, err)
	}

	// Publishing copies it into the workspace under the same name.
	published, err := p.PublishWorkflowToWorkspace(aliceCtx, mine.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if published.Scope != "workspace" || published.Name != "report" || published.ID == mine.ID {
		t.Fatalf("published: %+v", published)
	}
	if _, ok := published.Graph.Nodes[0].Data["trigger_id"]; ok {
		t.Fatal("a copy kept the source's trigger reference")
	}
	if got, err := p.GetWorkflowByName(bobCtx, "report"); err != nil || got == nil || got.ID != published.ID {
		t.Fatalf("bob resolves the workspace copy: %+v %v", got, err)
	}
	// Alice's own personal one wins by name for her.
	if got, err := p.GetWorkflowByName(aliceCtx, "report"); err != nil || got == nil || got.ID != mine.ID {
		t.Fatalf("alice resolves her own first: %+v %v", got, err)
	}
	if _, err := p.PublishWorkflowToWorkspace(aliceCtx, mine.ID, "alice"); !errors.Is(err, service.ErrWorkspaceConflict) {
		t.Fatalf("second publish under a taken name: %v", err)
	}

	// Duplicates count up within the same scope.
	for _, want := range []string{"report 2", "report 3"} {
		dup, err := p.DuplicateWorkflow(bobCtx, published.ID, "bob")
		if err != nil {
			t.Fatal(err)
		}
		if dup.Name != want || dup.Scope != "workspace" {
			t.Fatalf("duplicate = %q %q, want %q", dup.Name, dup.Scope, want)
		}
	}
	if _, err := p.DuplicateWorkflow(bobCtx, mine.ID, "bob"); !errors.Is(err, service.ErrAccessResourceNotFound) {
		t.Fatalf("bob duplicated alice's personal workflow: %v", err)
	}
	dup, err := p.DuplicateWorkflow(aliceCtx, mine.ID, "alice")
	if err != nil || dup.Name != "report 2" || dup.OwnerUserID != alice.ID {
		t.Fatalf("personal duplicate: %+v %v", dup, err)
	}
	_ = ctx
}

func TestNextWorkflowCopyName(t *testing.T) {
	tests := []struct {
		name     string
		existing []string
		want     string
	}{
		{"report", []string{"report"}, "report 2"},
		{"report", []string{"report", "report 2", "report 7", "reports 9"}, "report 8"},
		{"report 3", []string{"report", "report 3"}, "report 4"},
		{"v 1.0", nil, "v 1.0 2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := service.NextWorkflowCopyName(tt.name, tt.existing); got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}
