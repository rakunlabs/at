package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

func normalizeScopedTrigger(t service.Trigger) (service.Trigger, error) {
	if t.TargetType == "" {
		t.TargetType = service.TriggerTargetWorkflow
	}
	if t.TargetType == service.TriggerTargetOrganization {
		// Organization targets open a task on a schedule; there is no
		// workflow, webhook surface or entry node.
		if t.Type != "cron" || t.TargetID == "" || t.WorkflowID != "" || t.EntryNodeID != "" {
			return t, service.ErrAccessResourceNotFound
		}
		return t, nil
	}
	if t.TargetType != service.TriggerTargetWorkflow {
		return t, service.ErrAccessDenied
	}
	if t.TargetID == "" {
		t.TargetID = t.WorkflowID
	}
	if t.TargetID == "" || t.WorkflowID != "" && t.WorkflowID != t.TargetID {
		return t, service.ErrAccessResourceNotFound
	}
	t.WorkflowID = t.TargetID
	return t, nil
}
func (p *Postgres) triggerReferences(ctx context.Context, w *businessWrite, t service.Trigger) error {
	if t.WorkspaceID != "" && t.WorkspaceID != w.actor.WorkspaceID {
		return service.ErrAccessDenied
	}
	if t.TargetType == service.TriggerTargetOrganization {
		if !w.actor.Allows("workflows.write", service.AccessResource{WorkspaceID: w.actor.WorkspaceID, ID: t.TargetID}) ||
			!w.actor.Allows("organizations.write", service.AccessResource{WorkspaceID: w.actor.WorkspaceID, ID: t.TargetID}) {
			return service.ErrAccessDenied
		}
		return p.businessReference(ctx, w, p.tableOrganizations, "id", t.TargetID)
	}
	if !p.mayWriteWorkflowTrigger(ctx, w, t.WorkflowID) {
		return service.ErrAccessDenied
	}
	if err := p.workflowOwnedReference(ctx, w, t.WorkflowID, true); err != nil {
		return err
	}
	if t.EntryNodeID != "" {
		var raw string
		_, err := w.tx.From(p.tableWorkflows).Select("graph").Where(w.predicate, goqu.C("id").Eq(t.WorkflowID)).ScanValContext(ctx, &raw)
		if err != nil {
			return fmt.Errorf("read trigger entry graph: %w", err)
		}
		var graph service.WorkflowGraph
		if json.Unmarshal([]byte(raw), &graph) != nil {
			return service.ErrWorkspaceConflict
		}
		found := false
		for _, node := range graph.Nodes {
			if node.ID == t.EntryNodeID && node.Type == "input" {
				found = true
			}
		}
		if !found {
			return service.ErrAccessResourceNotFound
		}
	}
	return nil
}
func (p *Postgres) beginTriggerWrite(ctx context.Context, id string) (*businessWrite, error) {
	w, err := p.beginBusinessWrite(ctx, p.tableTriggers, "workspace.read", "")
	if err != nil {
		return nil, err
	}
	var target string
	found, err := w.tx.From(p.tableTriggers).Select("target_id").Where(w.predicate, goqu.C("id").Eq(id)).ForUpdate(goqu.Wait).ScanValContext(ctx, &target)
	if err != nil {
		_ = w.tx.Rollback()
		return nil, fmt.Errorf("lock trigger: %w", err)
	}
	if !found {
		_ = w.tx.Rollback()
		return nil, service.ErrAccessResourceNotFound
	}
	if !p.mayWriteWorkflowTrigger(ctx, w, target) {
		_ = w.tx.Rollback()
		return nil, service.ErrAccessDenied
	}
	return w, nil
}

// mayWriteWorkflowTrigger admits trigger management for a target the writer
// may change: any target with workflows.write, or the writer's own personal
// workflow. Another account's personal workflow is never a target.
func (p *Postgres) mayWriteWorkflowTrigger(ctx context.Context, w *businessWrite, target string) bool {
	var owner string
	found, err := w.tx.From(p.tableWorkflows).Select("owner_user_id").
		Where(goqu.C("workspace_id").Eq(w.actor.WorkspaceID), goqu.C("id").Eq(target)).
		ScanValContext(ctx, &owner)
	if err == nil && found && owner != "" {
		return owner == w.actor.UserID
	}
	return w.actor.Allows("workflows.write", service.AccessResource{WorkspaceID: w.actor.WorkspaceID, ID: target})
}

func (p *Postgres) orgAgentReadScope(ctx context.Context) (exp.Expression, error) {
	a, err := p.businessReadScope(ctx, p.tableOrganizationAgents)
	if err != nil {
		return nil, err
	}
	o, err := p.businessReadScope(ctx, p.tableOrganizations)
	if err != nil {
		return nil, err
	}
	return goqu.And(a, goqu.C("organization_id").In(p.goqu.From(p.tableOrganizations).Select("id").Where(o))), nil
}
func (p *Postgres) beginOrgAgentWrite(ctx context.Context, id string) (*businessWrite, error) {
	w, err := p.beginBusinessWrite(ctx, p.tableOrganizationAgents, "workspace.read", "")
	if err != nil {
		return nil, err
	}
	var row struct {
		OrganizationID string `db:"organization_id"`
	}
	found, err := w.tx.From(p.tableOrganizationAgents).Where(w.predicate, goqu.C("id").Eq(id)).ForUpdate(goqu.Wait).ScanStructContext(ctx, &row)
	if err != nil {
		_ = w.tx.Rollback()
		return nil, fmt.Errorf("lock organization agent: %w", err)
	}
	if !found {
		_ = w.tx.Rollback()
		return nil, service.ErrAccessResourceNotFound
	}
	if !w.actor.Allows("organizations.write", service.AccessResource{WorkspaceID: w.actor.WorkspaceID, ID: row.OrganizationID}) {
		_ = w.tx.Rollback()
		return nil, service.ErrAccessDenied
	}
	return w, nil
}
func (p *Postgres) orgAgentReferences(ctx context.Context, w *businessWrite, v service.OrganizationAgent) error {
	if v.OrganizationID == "" || v.AgentID == "" {
		return service.ErrAccessResourceNotFound
	}
	if err := p.businessReference(ctx, w, p.tableOrganizations, "id", v.OrganizationID); err != nil {
		return err
	}
	if err := p.businessReference(ctx, w, p.tableAgents, "id", v.AgentID); err != nil {
		return err
	}
	return p.businessReference(ctx, w, p.tableAgents, "id", v.ParentAgentID)
}

func (p *Postgres) businessNamedReference(ctx context.Context, w *businessWrite, table interface{}, column, value string) error {
	if value == "" {
		return nil
	}
	var ids []string
	err := w.tx.From(table).Select("id").Where(goqu.C("workspace_id").Eq(w.actor.WorkspaceID), goqu.Or(goqu.C("id").Eq(value), goqu.C(column).Eq(value))).ForKeyShare(goqu.Wait).Limit(2).ScanValsContext(ctx, &ids)
	if err != nil {
		return fmt.Errorf("validate named workspace reference: %w", err)
	}
	if len(ids) != 1 {
		return service.ErrAccessResourceNotFound
	}
	return nil
}

func (p *Postgres) ownedBusinessNamedReference(ctx context.Context, w *businessWrite, table interface{}, column, value string) error {
	if value == "" {
		return nil
	}
	visibility := goqu.Or(goqu.C("owner_user_id").Eq(""), goqu.C("owner_user_id").Eq(w.actor.UserID))
	var id string
	found, err := w.tx.From(table).Select("id").Where(
		goqu.C("workspace_id").Eq(w.actor.WorkspaceID), visibility,
		goqu.Or(goqu.C("id").Eq(value), goqu.C(column).Eq(value)),
	).Order(goqu.L("CASE WHEN owner_user_id = ? THEN 0 ELSE 1 END", w.actor.UserID).Asc()).Limit(1).ForKeyShare(goqu.Wait).ScanValContext(ctx, &id)
	if err != nil {
		return fmt.Errorf("validate named owned reference: %w", err)
	}
	if !found {
		return service.ErrAccessResourceNotFound
	}
	return nil
}

func (p *Postgres) workspaceBusinessNamedReference(ctx context.Context, w *businessWrite, table interface{}, column, value string) error {
	if value == "" {
		return nil
	}
	var id string
	found, err := w.tx.From(table).Select("id").Where(
		goqu.C("workspace_id").Eq(w.actor.WorkspaceID),
		goqu.C("owner_user_id").Eq(""),
		goqu.Or(goqu.C("id").Eq(value), goqu.C(column).Eq(value)),
	).ForKeyShare(goqu.Wait).Limit(1).ScanValContext(ctx, &id)
	if err != nil {
		return fmt.Errorf("validate named workspace-owned reference: %w", err)
	}
	if !found {
		return service.ErrAccessResourceNotFound
	}
	return nil
}

func (p *Postgres) agentBusinessNamedReference(ctx context.Context, w *businessWrite, value string, personal bool) error {
	if value == "" {
		return nil
	}
	owners := exp.Expression(goqu.C("owner_user_id").Eq(""))
	if personal {
		owners = goqu.Or(owners, goqu.C("owner_user_id").Eq(w.actor.UserID))
	}
	local := goqu.And(goqu.C("workspace_id").Eq(w.actor.WorkspaceID), owners)
	var ids []string
	err := w.tx.From(p.tableAgents).Select("id").Where(
		goqu.Or(local, agentGlobalPredicate()),
		goqu.Or(goqu.C("id").Eq(value), goqu.C("name").Eq(value)),
	).ForKeyShare(goqu.Wait).Limit(2).ScanValsContext(ctx, &ids)
	if err != nil {
		return fmt.Errorf("validate agent reference: %w", err)
	}
	if len(ids) != 1 {
		return service.ErrAccessResourceNotFound
	}
	return nil
}

func (p *Postgres) agentReferences(ctx context.Context, w *businessWrite, c service.AgentConfig, personal bool) error {
	if err := p.spaceMCPReferences(ctx, w, c.DeveloperMCP, personal); err != nil {
		return err
	}
	if len(c.MCPs) > 0 && !w.actor.PlatformAdmin {
		return service.ErrAccessDenied
	}
	if err := p.businessProviderReference(ctx, w, c.Provider, personal); err != nil {
		return err
	}
	for _, skill := range c.Skills {
		var err error
		if personal {
			err = p.ownedBusinessNamedReference(ctx, w, p.tableSkills, "name", skill.ID)
		} else {
			err = p.workspaceBusinessNamedReference(ctx, w, p.tableSkills, "name", skill.ID)
		}
		if err != nil {
			return err
		}
		for _, id := range skill.Connections {
			if err := p.connectionReference(ctx, w, id, personal); err != nil {
				return err
			}
		}
	}
	for _, name := range c.MCPSets {
		var err error
		if personal {
			err = p.ownedBusinessNamedReference(ctx, w, p.tableMCPSets, "name", name)
		} else {
			err = p.workspaceBusinessNamedReference(ctx, w, p.tableMCPSets, "name", name)
		}
		if err != nil {
			return err
		}
	}
	for _, name := range c.Workflows {
		if err := p.workflowNamedReference(ctx, w, name, personal); err != nil {
			return err
		}
	}
	for _, id := range c.Connections {
		if err := p.connectionReference(ctx, w, id, personal); err != nil {
			return err
		}
	}
	for _, ref := range c.Subagents {
		if err := p.agentBusinessNamedReference(ctx, w, ref, personal); err != nil {
			return err
		}
	}
	return nil
}

func (p *Postgres) businessProviderReference(ctx context.Context, w *businessWrite, key string, ownerVisible bool) error {
	if key == "" {
		return nil
	}
	var id string
	personalID, personal := service.ParsePersonalProviderReference(key)
	var found bool
	var err error
	if personal {
		grants := p.workspaceTable("personal_provider_grants")
		visibility := exp.Expression(goqu.C("id").In(w.tx.From(grants).Select("provider_id").Where(goqu.Or(goqu.C("global").Eq(true), goqu.C("workspace_id").Eq(w.actor.WorkspaceID)))))
		if ownerVisible {
			visibility = goqu.Or(goqu.C("owner_user_id").Eq(w.actor.UserID), visibility)
		}
		found, err = w.tx.From(p.tableProviders).Select("id").Where(
			goqu.Ex{"id": personalID, "workspace_id": nil},
			visibility,
		).Limit(1).ForKeyShare(goqu.Wait).ScanValContext(ctx, &id)
	} else {
		found, err = w.tx.From(p.tableProviders).Select("id").Where(goqu.C("owner_user_id").Eq(""), goqu.C("key").Eq(key), goqu.Or(goqu.C("workspace_id").Eq(w.actor.WorkspaceID), goqu.And(goqu.C("workspace_id").Eq("legacy-default"), goqu.Or(goqu.L("config->>'shared_with_all_workspaces' = 'true'"), goqu.C("id").In(w.tx.From(p.workspaceTable("workspace_provider_grants")).Select("provider_id").Where(goqu.Ex{"workspace_id": w.actor.WorkspaceID})))))).Limit(1).ForKeyShare(goqu.Wait).ScanValContext(ctx, &id)
	}
	if err != nil {
		return fmt.Errorf("validate provider binding: %w", err)
	}
	if !found {
		return service.ErrAccessResourceNotFound
	}
	return nil
}

// workflowOwnedReference admits a workflow ID of this workspace that the
// writer may bind: a workspace workflow, or for a personal record also the
// writer's own personal workflow. Another account's personal workflow does not
// exist for the writer.
func (p *Postgres) workflowOwnedReference(ctx context.Context, w *businessWrite, id string, personal bool) error {
	if id == "" {
		return nil
	}
	owners := exp.Expression(goqu.C("owner_user_id").Eq(""))
	if personal {
		owners = goqu.Or(owners, goqu.C("owner_user_id").Eq(w.actor.UserID))
	}
	var found string
	ok, err := w.tx.From(p.tableWorkflows).Select("id").
		Where(goqu.C("workspace_id").Eq(w.actor.WorkspaceID), goqu.C("id").Eq(id), owners).
		ForKeyShare(goqu.Wait).ScanValContext(ctx, &found)
	if err != nil {
		return fmt.Errorf("validate workflow reference: %w", err)
	}
	if !ok {
		return service.ErrAccessResourceNotFound
	}
	return nil
}

// workflowNamedReference is workflowOwnedReference by name (or ID).
func (p *Postgres) workflowNamedReference(ctx context.Context, w *businessWrite, value string, personal bool) error {
	if personal {
		return p.ownedBusinessNamedReference(ctx, w, p.tableWorkflows, "name", value)
	}
	return p.workspaceBusinessNamedReference(ctx, w, p.tableWorkflows, "name", value)
}

// workflowReferences validates a graph's references. personal is true when the
// graph belongs to a personal workflow, which may also use the writer's own
// personal workflows, skills and MCP sets.
func (p *Postgres) workflowReferences(ctx context.Context, w *businessWrite, g service.WorkflowGraph, personal bool) error {
	nodes := map[string]bool{}
	for _, node := range g.Nodes {
		if node.ID == "" || nodes[node.ID] {
			return service.ErrWorkspaceConflict
		}
		nodes[node.ID] = true
	}
	for _, edge := range g.Edges {
		if !nodes[edge.Source] || !nodes[edge.Target] {
			return service.ErrWorkspaceConflict
		}
	}
	for _, node := range g.Nodes {
		if raw, ok := node.Data["developer_mcp"]; ok {
			refs, err := businessStringList(raw)
			if err != nil {
				return err
			}
			if err := p.spaceMCPReferences(ctx, w, refs, personal); err != nil {
				return err
			}
		}
		if node.ParentID != "" && !nodes[node.ParentID] {
			return service.ErrWorkspaceConflict
		}
		for _, ref := range []struct {
			key   string
			table interface{}
		}{{"agent_id", p.tableAgents}, {"workflow_id", p.tableWorkflows}, {"config_id", p.tableNodeConfigs}, {"connection_id", p.tableConnections}} {
			if raw, ok := node.Data[ref.key]; ok {
				id, ok := raw.(string)
				if !ok {
					return service.ErrAccessDenied
				}
				var err error
				if ref.key == "workflow_id" {
					err = p.workflowOwnedReference(ctx, w, id, personal)
				} else {
					err = p.businessReference(ctx, w, ref.table, "id", id)
				}
				if err != nil {
					return err
				}
			}
		}
		if raw, ok := node.Data["provider"]; ok {
			key, ok := raw.(string)
			if !ok {
				return service.ErrAccessDenied
			}
			if err := p.businessProviderReference(ctx, w, key, true); err != nil {
				return err
			}
		}
		for _, ref := range []struct {
			key            string
			table          interface{}
			workspaceOwned bool
		}{{"skills", p.tableSkills, true}, {"mcp_sets", p.tableMCPSets, true}, {"workflows", p.tableWorkflows, false}} {
			if raw, ok := node.Data[ref.key]; ok {
				values, err := businessStringList(raw)
				if err != nil {
					return err
				}
				for _, v := range values {
					switch {
					case ref.table == p.tableWorkflows:
						err = p.workflowNamedReference(ctx, w, v, personal)
					case ref.workspaceOwned && personal:
						err = p.ownedBusinessNamedReference(ctx, w, ref.table, "name", v)
					case ref.workspaceOwned:
						err = p.workspaceBusinessNamedReference(ctx, w, ref.table, "name", v)
					default:
						err = p.businessNamedReference(ctx, w, ref.table, "name", v)
					}
					if err != nil {
						return err
					}
				}
			}
		}
		if raw, ok := node.Data["mcp_urls"]; ok {
			values, err := businessStringList(raw)
			if err != nil {
				return err
			}
			if len(values) > 0 && !w.actor.PlatformAdmin {
				return service.ErrAccessDenied
			}
		}
	}
	return nil
}

// Publishing a personal graph or agent cannot grant access to its author's
// machine. Shared configurations can reference only live publications.
func (p *Postgres) spaceMCPReferences(ctx context.Context, w *businessWrite, refs []string, personal bool) error {
	if len(refs) > 128 {
		return service.ErrAccessDenied
	}
	for _, ref := range refs {
		var found bool
		var err error
		if id, shared := strings.CutPrefix(ref, "shared:"); shared {
			found, err = w.tx.From(p.workspaceTable("developer_mcp_publications")).Where(goqu.Ex{"workspace_id": w.actor.WorkspaceID, "kind": "live", "id": id}).Select(goqu.L("TRUE")).ScanValContext(ctx, &found)
		} else {
			id, name, ok := strings.Cut(ref, "/")
			if !personal || !ok || name == "" {
				return service.ErrAccessDenied
			}
			found, err = w.tx.From(p.tableDeveloperSpaces).Where(goqu.Ex{"workspace_id": w.actor.WorkspaceID, "owner_user_id": w.actor.UserID, "id": id}, goqu.L("EXISTS (SELECT 1 FROM jsonb_array_elements(config->'mcp_servers') srv WHERE srv->>'name' = ?)", name)).Select(goqu.L("TRUE")).ScanValContext(ctx, &found)
		}
		if err != nil {
			return fmt.Errorf("validate space MCP reference: %w", err)
		}
		if !found {
			return service.ErrAccessResourceNotFound
		}
	}
	return nil
}

func businessStringList(value any) ([]string, error) {
	switch values := value.(type) {
	case []string:
		return values, nil
	case []any:
		out := make([]string, 0, len(values))
		for _, v := range values {
			str, ok := v.(string)
			if !ok {
				return nil, service.ErrAccessDenied
			}
			out = append(out, str)
		}
		return out, nil
	case nil:
		return nil, nil
	default:
		return nil, service.ErrAccessDenied
	}
}

func (p *Postgres) goalReferences(ctx context.Context, w *businessWrite, g service.Goal) error {
	if err := p.businessReference(ctx, w, p.tableOrganizations, "id", g.OrganizationID); err != nil {
		return err
	}
	return p.businessReference(ctx, w, p.tableGoals, "id", g.ParentGoalID)
}

func (p *Postgres) projectReferences(ctx context.Context, w *businessWrite, v service.Project) error {
	if err := p.businessReference(ctx, w, p.tableOrganizations, "id", v.OrganizationID); err != nil {
		return err
	}
	if err := p.businessReference(ctx, w, p.tableGoals, "id", v.GoalID); err != nil {
		return err
	}
	return p.businessReference(ctx, w, p.tableAgents, "id", v.LeadAgentID)
}

func (p *Postgres) taskReferences(ctx context.Context, w *businessWrite, v service.Task) error {
	for _, ref := range []struct {
		table interface{}
		id    string
	}{{p.tableOrganizations, v.OrganizationID}, {p.tableProjects, v.ProjectID}, {p.tableGoals, v.GoalID}, {p.tableTasks, v.ParentID}, {p.tableAgents, v.AssignedAgentID}} {
		if err := p.businessReference(ctx, w, ref.table, "id", ref.id); err != nil {
			return err
		}
	}
	return nil
}

func (p *Postgres) approvalReferences(ctx context.Context, w *businessWrite, v service.Approval) error {
	if err := p.businessReference(ctx, w, p.tableOrganizations, "id", v.OrganizationID); err != nil {
		return err
	}
	if v.RequestedByType == "agent" {
		if err := p.businessReference(ctx, w, p.tableAgents, "id", v.RequestedByID); err != nil {
			return err
		}
	}
	for _, ref := range []struct {
		key   string
		table interface{}
	}{{"organization_id", p.tableOrganizations}, {"agent_id", p.tableAgents}, {"parent_agent_id", p.tableAgents}} {
		if raw, ok := v.RequestDetails[ref.key]; ok {
			value, ok := raw.(string)
			if !ok {
				return service.ErrAccessDenied
			}
			if err := p.businessReference(ctx, w, ref.table, "id", value); err != nil {
				return err
			}
		}
	}
	return nil
}

// mcpUpstreamAuthReferences validates OAuth upstream configuration on every
// MCP set/server write, whichever surface submits it. A shared account must
// be a workspace connection of this workspace: naming a personal one would
// let a set writer spend another account's credential for everyone.
func (p *Postgres) mcpUpstreamAuthReferences(ctx context.Context, w *businessWrite, c service.MCPServerConfig) error {
	if err := service.NormalizeMCPUpstreamAuth(c.MCPUpstreams); err != nil {
		return fmt.Errorf("%w: %w", service.ErrInvalidMCPConfig, err)
	}
	for _, u := range c.MCPUpstreams {
		if u.Auth == nil || u.Auth.SharedConnectionID == "" {
			continue
		}
		var id string
		found, err := w.tx.From(p.tableConnections).Select("id").Where(goqu.Ex{
			"workspace_id": w.actor.WorkspaceID, "id": u.Auth.SharedConnectionID, "owner_user_id": "",
		}).ForKeyShare(goqu.Wait).ScanValContext(ctx, &id)
		if err != nil {
			return fmt.Errorf("validate shared MCP connection: %w", err)
		}
		if !found {
			return fmt.Errorf("%w: shared connection %q is not a workspace connection", service.ErrInvalidMCPConfig, u.Auth.SharedConnectionID)
		}
	}
	return nil
}

// connectionReference admits a binding to a workspace connection, or, for a
// personal agent, to the writer's own personal connection. A workspace agent
// runs for everyone, so it may not carry one person's credential; another
// account's personal connection does not exist for the writer at all.
func (p *Postgres) connectionReference(ctx context.Context, w *businessWrite, id string, personal bool) error {
	if id == "" {
		return nil
	}
	var found string
	ok, err := w.tx.From(p.tableConnections).Select("id").
		Where(goqu.C("workspace_id").Eq(w.actor.WorkspaceID), goqu.C("id").Eq(id), connectionBindingPredicate(w.actor, personal)).
		ForKeyShare(goqu.Wait).ScanValContext(ctx, &found)
	if err != nil {
		return fmt.Errorf("validate connection reference: %w", err)
	}
	if !ok {
		return service.ErrAccessResourceNotFound
	}
	return nil
}

func connectionBindingPredicate(a service.AccessPrincipal, personal bool) exp.Expression {
	if personal {
		return connectionUsePredicate(a)
	}
	return goqu.C("owner_user_id").Eq("")
}

func (p *Postgres) mcpReferences(ctx context.Context, w *businessWrite, c service.MCPServerConfig, sets []string) error {
	if err := service.NormalizeMCPServerOAuth(c.OAuth); err != nil {
		return err
	}
	if err := p.mcpUpstreamAuthReferences(ctx, w, c); err != nil {
		return err
	}
	for _, id := range c.WorkflowIDs {
		if err := p.workflowOwnedReference(ctx, w, id, false); err != nil {
			return err
		}
	}
	for _, name := range sets {
		if err := p.workspaceBusinessNamedReference(ctx, w, p.tableMCPSets, "name", name); err != nil {
			return err
		}
	}
	return nil
}

func (p *Postgres) mcpSetReferences(ctx context.Context, w *businessWrite, c service.MCPServerConfig, sets []string, personal bool) error {
	if !personal {
		return p.mcpReferences(ctx, w, c, sets)
	}
	if err := p.mcpUpstreamAuthReferences(ctx, w, c); err != nil {
		return err
	}
	for _, id := range c.WorkflowIDs {
		if err := p.workflowOwnedReference(ctx, w, id, true); err != nil {
			return err
		}
	}
	for _, name := range sets {
		if err := p.ownedBusinessNamedReference(ctx, w, p.tableMCPSets, "name", name); err != nil {
			return err
		}
	}
	return nil
}

func mcpReadDTO(a service.AccessPrincipal, id, workspace string, c *service.MCPServerConfig, urls *[]string) {
	mcpReadOwnedDTO(a, id, workspace, "", c, urls)
}

func mcpReadOwnedDTO(a service.AccessPrincipal, id, workspace, owner string, c *service.MCPServerConfig, urls *[]string) {
	resource := service.AccessResource{WorkspaceID: workspace, ID: id}
	// A caller who can rewrite the complete MCP record must be able to load the
	// current value first. Otherwise the editor receives an empty/redacted
	// upstream list and a routine save silently deletes the existing endpoints.
	// Read-only callers still get the safe DTO unless they separately hold the
	// credentials capability.
	if owner != "" && owner == a.UserID || a.Allows("credentials.manage", resource) || a.Allows("mcp.write", resource) {
		return
	}
	for i := range c.HTTPTools {
		c.HTTPTools[i].URL = ""
		c.HTTPTools[i].Headers = nil
		c.HTTPTools[i].BodyTemplate = ""
	}
	c.MCPUpstreams = nil
	c.WSUpstream = nil
	*urls = nil
}

// changedBotReferences retains only newly assigned references for validation.
// The actual record is unchanged: old selections remain visible and removable,
// and execution still resolves/authorizes their targets at use time.
func changedBotReferences(current, previous service.BotConfig) service.BotConfig {
	changes := current
	if current.DefaultAgentID == previous.DefaultAgentID {
		changes.DefaultAgentID = ""
	}
	changes.ChannelAgents = make(map[string]string)
	for channel, id := range current.ChannelAgents {
		if id != previous.ChannelAgents[channel] {
			changes.ChannelAgents[channel] = id
		}
	}
	changes.AllowedAgentIDs = slices.Clone(current.AllowedAgentIDs)
	for i, id := range changes.AllowedAgentIDs {
		if slices.Contains(previous.AllowedAgentIDs, id) {
			changes.AllowedAgentIDs[i] = ""
		}
	}
	changes.CustomCommands = slices.Clone(current.CustomCommands)
	for i, command := range current.CustomCommands {
		for _, old := range previous.CustomCommands {
			if command.Command != old.Command {
				continue
			}
			if command.AgentID == old.AgentID {
				changes.CustomCommands[i].AgentID = ""
			}
			if command.OrganizationID == old.OrganizationID {
				changes.CustomCommands[i].OrganizationID = ""
			}
		}
	}
	return changes
}

func (p *Postgres) botReferences(ctx context.Context, w *businessWrite, c service.BotConfig) error {
	if c.UserContainers && !w.actor.PlatformAdmin {
		return service.ErrAccessDenied
	}
	if err := p.businessReference(ctx, w, p.tableAgents, "id", c.DefaultAgentID); err != nil {
		return fmt.Errorf("bot default_agent_id %q must reference an agent in the bot's workspace: %w", c.DefaultAgentID, err)
	}
	for channel, id := range c.ChannelAgents {
		if err := p.businessReference(ctx, w, p.tableAgents, "id", id); err != nil {
			return fmt.Errorf("bot channel_agents[%q] %q must reference an agent in the bot's workspace: %w", channel, id, err)
		}
	}
	for i, id := range c.AllowedAgentIDs {
		if err := p.businessReference(ctx, w, p.tableAgents, "id", id); err != nil {
			return fmt.Errorf("bot allowed_agent_ids[%d] %q must reference an agent in the bot's workspace: %w", i, id, err)
		}
	}
	for i, cmd := range c.CustomCommands {
		if err := p.businessReference(ctx, w, p.tableAgents, "id", cmd.AgentID); err != nil {
			return fmt.Errorf("bot custom_commands[%d] (%q) agent_id %q must reference an agent in the bot's workspace: %w", i, cmd.Command, cmd.AgentID, err)
		}
		if err := p.businessReference(ctx, w, p.tableOrganizations, "id", cmd.OrganizationID); err != nil {
			return fmt.Errorf("bot custom_commands[%d] (%q) organization_id %q must reference an organization in the bot's workspace: %w", i, cmd.Command, cmd.OrganizationID, err)
		}
	}
	return nil
}
