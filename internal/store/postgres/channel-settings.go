package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

type channelSettingsRow struct {
	WorkspaceID   string    `db:"workspace_id"`
	JudgeProvider string    `db:"judge_provider"`
	RouterEnabled bool      `db:"router_enabled"`
	UpdatedBy     string    `db:"updated_by"`
	UpdatedAt     time.Time `db:"updated_at"`
}

func (p *Postgres) GetChannelSettings(ctx context.Context) (*service.ChannelSettings, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	var row channelSettingsRow
	found, err := p.goqu.From(p.workspaceTable("channel_settings")).Select("workspace_id", "judge_provider", "router_enabled", "updated_by", "updated_at").
		Where(goqu.Ex{"workspace_id": a.WorkspaceID}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get channel settings: %w", err)
	}
	if !found {
		return &service.ChannelSettings{WorkspaceID: a.WorkspaceID, RouterEnabled: true}, nil
	}
	return &service.ChannelSettings{
		WorkspaceID: row.WorkspaceID, JudgeProvider: row.JudgeProvider, RouterEnabled: row.RouterEnabled,
		UpdatedBy: row.UpdatedBy, UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339),
	}, nil
}

func (p *Postgres) SaveChannelSettings(ctx context.Context, settings service.ChannelSettings) (*service.ChannelSettings, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if !a.PlatformAdmin && !a.Allows("workspace.write", service.AccessResource{WorkspaceID: a.WorkspaceID}) {
		return nil, service.ErrAccessDenied
	}
	judge := strings.TrimSpace(settings.JudgeProvider)
	if len(judge) > 200 {
		return nil, service.ChannelInvalid("judge provider is too long")
	}
	if _, err := p.goqu.Insert(p.workspaceTable("channel_settings")).Rows(goqu.Record{
		"workspace_id": a.WorkspaceID, "judge_provider": judge, "router_enabled": settings.RouterEnabled, "updated_by": a.UserID,
	}).OnConflict(goqu.DoUpdate("workspace_id", goqu.Record{
		"judge_provider": judge, "router_enabled": settings.RouterEnabled, "updated_by": a.UserID, "updated_at": goqu.L("clock_timestamp()"),
	})).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("save channel settings: %w", err)
	}
	return p.GetChannelSettings(ctx)
}
