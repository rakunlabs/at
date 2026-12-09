package postgres

import (
	"testing"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

func insertCostEvent(t *testing.T, p *Postgres, workspace, user, provider string, cents int) {
	t.Helper()
	if _, err := p.goqu.Insert(p.tableCostEvents).Rows(goqu.Record{
		"id":       ulid.Make().String(),
		"agent_id": "", "workspace_id": workspace, "user_id": user, "provider": provider, "model": "m1",
		"input_tokens": 10, "output_tokens": 5, "cost_cents": cents,
		"status": "ok", "latency_ms": 12, "created_at": "2026-09-01T00:00:00Z",
	}).Executor().ExecContext(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func insertLLMCall(t *testing.T, p *Postgres, workspace, user, traceID string) string {
	t.Helper()
	id := ulid.Make().String()
	if _, err := p.goqu.Insert(p.tableLLMCalls).Rows(goqu.Record{
		"id": id, "workspace_id": workspace, "user_id": user, "observation_type": "generation",
		"trace_id": traceID, "session_id": "s-" + traceID, "source": "gateway", "level": "default", "status": "ok",
		"input_tokens": 10, "output_tokens": 5, "created_at": "2026-09-01T00:00:00Z",
	}).Executor().ExecContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return id
}

// Usage and Traces are bounded twice: by workspace, and — below workspace
// admin — to the caller's own records, even when a bundle grants usage.read /
// traces.read. Workspace admins and the installation administrator keep the
// full view.
func TestWorkspacePostgresAnalyticsScope(t *testing.T) {
	p, ctx, w, admin := workspaceFixture(t)
	other, err := p.CreateWorkspace(ctx, "Beta", admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	member := workspaceUser(t, p, "analytics-member")
	workspaceMember(t, p, ctx, w.ID, member, "viewer")
	peer := workspaceUser(t, p, "analytics-peer")
	workspaceMember(t, p, ctx, w.ID, peer, "admin")
	bundle, err := p.SavePermission(ctx, service.PermissionBundle{Key: "analytics", Keys: []string{"usage.read", "traces.read"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = p.SetUserPermissions(ctx, member.ID, []string{bundle.ID}); err != nil {
		t.Fatal(err)
	}
	memberPrincipal, _, err := p.ResolveWorkspaceAccess(t.Context(), w.ID, member.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	memberCtx := service.WithAccessPrincipal(t.Context(), memberPrincipal)
	peerPrincipal, _, err := p.ResolveWorkspaceAccess(t.Context(), w.ID, peer.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	peerCtx := service.WithAccessPrincipal(t.Context(), peerPrincipal)

	insertCostEvent(t, p, w.ID, member.ID, "alpha-provider", 100)
	insertCostEvent(t, p, w.ID, member.ID, "alpha-provider", 25)
	insertCostEvent(t, p, w.ID, peer.ID, "alpha-provider", 40)
	insertCostEvent(t, p, w.ID, "", "alpha-provider", 5)
	insertCostEvent(t, p, other.ID, member.ID, "beta-provider", 700)
	ownTrace := insertLLMCall(t, p, w.ID, member.ID, "tr-own")
	peerTrace := insertLLMCall(t, p, w.ID, peer.ID, "tr-peer")
	insertLLMCall(t, p, w.ID, "", "tr-unowned")
	betaTrace := insertLLMCall(t, p, other.ID, member.ID, "tr-beta")

	// A restricted member sees only their own spend in their workspace.
	sum, err := p.GetUsageSummary(memberCtx, service.UsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.RequestCount != 2 || sum.CostCents != 125 {
		t.Fatalf("member usage summary leaked other users or workspaces: %+v", sum)
	}
	// A workspace admin sees the whole workspace, unattributed rows included.
	peerSum, err := p.GetUsageSummary(peerCtx, service.UsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if peerSum.RequestCount != 4 || peerSum.CostCents != 170 {
		t.Fatalf("workspace admin usage summary: %+v", peerSum)
	}
	// The installation administrator keeps the installation-wide dashboard.
	adminCtx := service.WithAccessPrincipal(t.Context(), service.AccessPrincipal{UserID: admin.ID, WorkspaceID: "legacy-default", PlatformAdmin: true})
	adminSum, err := p.GetUsageSummary(adminCtx, service.UsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if adminSum.RequestCount != 5 || adminSum.CostCents != 870 {
		t.Fatalf("admin usage summary lost rows: %+v", adminSum)
	}

	// Traces follow the same rule on every read path.
	if got, err := p.GetLLMCall(memberCtx, ownTrace); err != nil || got == nil {
		t.Fatalf("member own observation: %+v %v", got, err)
	}
	for _, id := range []string{peerTrace, betaTrace} {
		if got, err := p.GetLLMCall(memberCtx, id); err != nil || got != nil {
			t.Fatalf("member observation leaked: %+v %v", got, err)
		}
	}
	calls, err := p.ListLLMCalls(memberCtx, nil)
	if err != nil || len(calls.Data) != 1 || calls.Data[0].ID != ownTrace {
		t.Fatalf("member observation list: %+v %v", calls, err)
	}
	traces, err := p.ListLLMCallTraces(memberCtx, nil)
	if err != nil || len(traces.Data) != 1 || traces.Data[0].TraceID != "tr-own" {
		t.Fatalf("member trace aggregates: %+v %v", traces, err)
	}
	conv, err := p.ListLLMCallConversations(memberCtx, nil)
	if err != nil || conv.Meta.Total != 1 {
		t.Fatalf("member conversations: %+v %v", conv, err)
	}
	list, err := p.ListTraces(memberCtx, service.TraceQuery{})
	if err != nil || len(list.Data) != 1 || list.Data[0].TraceID != "tr-own" {
		t.Fatalf("member trace explorer: %+v %v", list, err)
	}
	if d, err := p.GetTrace(memberCtx, "tr-peer"); err != nil || d != nil {
		t.Fatalf("member opened another user's trace: %+v %v", d, err)
	}
	sessions, err := p.ListTraceSessions(memberCtx, service.TraceSessionQuery{})
	if err != nil || len(sessions.Data) != 1 {
		t.Fatalf("member trace sessions: %+v %v", sessions, err)
	}
	facets, err := p.GetTraceFacets(memberCtx, time.Time{})
	if err != nil || len(facets.UserIDs) != 1 || facets.UserIDs[0] != member.ID {
		t.Fatalf("member facets: %+v %v", facets, err)
	}
	one := 1.0
	if _, err := p.CreateTraceScore(memberCtx, service.TraceScore{TraceID: "tr-peer", Name: "q", DataType: service.ScoreNumeric, Value: &one}); err == nil {
		t.Fatal("member annotated another user's trace")
	}
	if err := p.SetTraceBookmark(memberCtx, "tr-peer", true); err == nil {
		t.Fatal("member bookmarked another user's trace")
	}

	peerList, err := p.ListTraces(peerCtx, service.TraceQuery{})
	if err != nil || len(peerList.Data) != 3 {
		t.Fatalf("workspace admin trace explorer: %+v %v", peerList, err)
	}
}

// The analytics capabilities ride the role ladder at admin rank: a member or
// viewer does not inherit them, while a workspace admin does.
func TestWorkspaceAnalyticsCapabilityRank(t *testing.T) {
	for _, role := range []string{"viewer", "member"} {
		for _, g := range service.WorkspaceRoleGrants(role) {
			if g.Capability == "usage.read" || g.Capability == "traces.read" {
				t.Fatalf("%s inherits the analytics capability %s", role, g.Capability)
			}
		}
	}
	for _, want := range []string{"usage.read", "traces.read"} {
		found := false
		for _, g := range service.WorkspaceRoleGrants("admin") {
			if g.Capability == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("admin role lacks %s", want)
		}
	}
}
