package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelDeveloperStorer = (*Postgres)(nil)

func (p *Postgres) tableChannelDeveloperState() exp.IdentifierExpression {
	return p.workspaceTable("channel_developer_state")
}

// channelDeveloperActor admits the caller to a channel it can read. The
// state is per person, so reading another member's grants is impossible by
// construction: every query is keyed on the caller's own user ID.
func (p *Postgres) channelDeveloperActor(ctx context.Context, channelID string) (service.AccessPrincipal, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return a, err
	}
	if a.UserID == "" {
		return a, service.ErrChannelNotFound
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return a, err
	}
	return a, nil
}

func (p *Postgres) GetChannelDeveloperState(ctx context.Context, channelID, threadRootID string) (*service.ChannelDeveloperState, error) {
	a, err := p.channelDeveloperActor(ctx, channelID)
	if err != nil {
		return nil, err
	}
	out := &service.ChannelDeveloperState{ChannelID: channelID, ThreadRootID: threadRootID, Approvals: []string{}, Spaces: []string{}}
	var spaces struct {
		Space  string `db:"space"`
		Spaces string `db:"spaces"`
		MCP    string `db:"developer_mcp"`
		Sets   string `db:"mcp_sets"`
	}
	found, err := p.goqu.From(p.tableChannelDeveloperState()).Select("space", "spaces", "developer_mcp", "mcp_sets").Where(goqu.Ex{
		"workspace_id": a.WorkspaceID, "channel_id": channelID, "thread_root_id": "", "user_id": a.UserID,
	}).ScanStructContext(ctx, &spaces)
	if err != nil {
		return nil, fmt.Errorf("get channel developer spaces: %w", err)
	}
	if found {
		out.Space = spaces.Space
		if err := json.Unmarshal([]byte(spaces.Sets), &out.MCPSets); err != nil {
			return nil, fmt.Errorf("read channel MCP sets: %w", err)
		}
		if err := json.Unmarshal([]byte(spaces.MCP), &out.DeveloperMCP); err != nil {
			return nil, fmt.Errorf("read channel MCP selection: %w", err)
		}
		_ = json.Unmarshal([]byte(spaces.Spaces), &out.Spaces)
		if out.Spaces == nil {
			out.Spaces = []string{}
		}
	}
	var row struct {
		Project   string `db:"project"`
		Approvals string `db:"approvals"`
	}
	found, err = p.goqu.From(p.tableChannelDeveloperState()).Select("project", "approvals").Where(goqu.Ex{
		"workspace_id": a.WorkspaceID, "channel_id": channelID, "thread_root_id": threadRootID, "user_id": a.UserID,
	}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get channel developer state: %w", err)
	}
	if found {
		out.Project = row.Project
		_ = json.Unmarshal([]byte(row.Approvals), &out.Approvals)
		if out.Approvals == nil {
			out.Approvals = []string{}
		}
	}
	return out, nil
}

// upsertChannelDeveloperState reads the row under lock, applies change and
// writes it back, creating it on first use.
func (p *Postgres) upsertChannelDeveloperState(ctx context.Context, channelID, threadRootID string, change func(*service.ChannelDeveloperState)) error {
	a, err := p.channelDeveloperActor(ctx, channelID)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin channel developer state: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	key := goqu.Ex{"workspace_id": a.WorkspaceID, "channel_id": channelID, "thread_root_id": threadRootID, "user_id": a.UserID}
	if _, err := tx.Insert(p.tableChannelDeveloperState()).Rows(goqu.Record{
		"workspace_id": a.WorkspaceID, "channel_id": channelID, "thread_root_id": threadRootID, "user_id": a.UserID,
	}).OnConflict(goqu.DoNothing()).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("create channel developer state: %w", err)
	}
	var row struct {
		Project   string `db:"project"`
		Approvals string `db:"approvals"`
	}
	if _, err := tx.From(p.tableChannelDeveloperState()).Select("project", "approvals").Where(key).
		ForUpdate(exp.Wait).ScanStructContext(ctx, &row); err != nil {
		return fmt.Errorf("lock channel developer state: %w", err)
	}
	state := service.ChannelDeveloperState{Project: row.Project}
	_ = json.Unmarshal([]byte(row.Approvals), &state.Approvals)
	change(&state)
	encoded, err := json.Marshal(state.Approvals)
	if err != nil {
		return err
	}
	if state.Approvals == nil {
		encoded = []byte("[]")
	}
	if _, err := tx.Update(p.tableChannelDeveloperState()).Set(goqu.Record{
		"project": state.Project, "approvals": string(encoded), "updated_at": goqu.L("clock_timestamp()"),
	}).Where(key).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("save channel developer state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit channel developer state: %w", err)
	}
	return nil
}

func (p *Postgres) SetChannelDeveloperProject(ctx context.Context, channelID, threadRootID, project string) error {
	if len(project) > 255 {
		return service.ChannelInvalid("project name is too long")
	}
	return p.upsertChannelDeveloperState(ctx, channelID, threadRootID, func(s *service.ChannelDeveloperState) {
		s.Project = project
	})
}

func (p *Postgres) AddChannelDeveloperApproval(ctx context.Context, channelID, threadRootID, grant string) error {
	if grant == "" || len(grant) > 512 {
		return service.ChannelInvalid("invalid command grant")
	}
	return p.upsertChannelDeveloperState(ctx, channelID, threadRootID, func(s *service.ChannelDeveloperState) {
		if slices.Contains(s.Approvals, grant) {
			return
		}
		s.Approvals = append(s.Approvals, grant)
		if over := len(s.Approvals) - service.ChannelDeveloperMaxApprovals; over > 0 {
			s.Approvals = s.Approvals[over:]
		}
	})
}

func (p *Postgres) SetChannelDeveloperSpaces(ctx context.Context, channelID, space string, spaces, mcp, sets []string) error {
	if len(space) > 64 || len(spaces) > service.ChannelDeveloperMaxSpaces {
		return service.ChannelInvalid("too many Developer Spaces")
	}
	clean := []string{}
	for _, id := range spaces {
		if id == "" || len(id) > 64 || id == space || slices.Contains(clean, id) {
			continue
		}
		clean = append(clean, id)
	}
	encoded, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	a, err := p.channelDeveloperActor(ctx, channelID)
	if err != nil {
		return err
	}
	data, err := json.Marshal(mcp)
	if err != nil {
		return fmt.Errorf("encode channel MCP selection: %w", err)
	}
	setData, err := json.Marshal(sets)
	if err != nil {
		return fmt.Errorf("encode channel MCP sets: %w", err)
	}
	record := goqu.Record{
		"mcp_sets":     string(setData),
		"workspace_id": a.WorkspaceID, "channel_id": channelID, "thread_root_id": "", "user_id": a.UserID,
		"space": space, "spaces": string(encoded), "developer_mcp": string(data),
	}
	if _, err := p.goqu.Insert(p.tableChannelDeveloperState()).Rows(record).OnConflict(goqu.DoUpdate(
		"channel_id, thread_root_id, user_id",
		goqu.Record{"space": space, "spaces": string(encoded), "developer_mcp": string(data), "mcp_sets": string(setData), "updated_at": goqu.L("clock_timestamp()")},
	)).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("save channel developer spaces: %w", err)
	}
	return nil
}
