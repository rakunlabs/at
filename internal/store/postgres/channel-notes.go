package postgres

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelNotesStorer = (*Postgres)(nil)

func (p *Postgres) tableChannelNotes() exp.IdentifierExpression {
	return p.workspaceTable("channel_notes")
}

func (p *Postgres) GetChannelNotes(ctx context.Context, channelID string) (*service.ChannelNotes, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	out := &service.ChannelNotes{ChannelID: channelID}
	var row struct {
		Content string    `db:"content"`
		Version int64     `db:"version"`
		Kind    string    `db:"updated_by_kind"`
		ID      string    `db:"updated_by_id"`
		At      time.Time `db:"updated_at"`
	}
	found, err := p.goqu.From(p.tableChannelNotes()).Select("content", "version", "updated_by_kind", "updated_by_id", "updated_at").
		Where(goqu.Ex{"channel_id": channelID, "workspace_id": a.WorkspaceID}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get channel notes: %w", err)
	}
	if found {
		out.Content, out.Version, out.UpdatedByKind, out.UpdatedByID = row.Content, row.Version, row.Kind, row.ID
		out.UpdatedAt = row.At.UTC().Format(time.RFC3339Nano)
	}
	return out, nil
}

func (p *Postgres) SaveChannelNotes(ctx context.Context, channelID, content string, expectVersion *int64, byAgentID string) (*service.ChannelNotes, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if len(content) > service.ChannelNotesMaxBytes {
		return nil, service.ChannelInvalid("channel notes are limited to %d KiB", service.ChannelNotesMaxBytes>>10)
	}
	if !utf8.ValidString(content) {
		return nil, service.ChannelInvalid("channel notes must be UTF-8 text")
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin channel notes: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	if !state.member {
		return nil, service.ChannelForbidden("only members can edit the channel notes")
	}
	kind, by := service.ChannelMemberUser, a.UserID
	if byAgentID != "" {
		n, err := tx.From(p.tableChannelMembers()).Where(goqu.Ex{
			"channel_id": channelID, "member_kind": service.ChannelMemberAgent, "member_id": byAgentID,
		}).CountContext(ctx)
		if err != nil {
			return nil, fmt.Errorf("check agent membership: %w", err)
		}
		if n == 0 {
			return nil, service.ChannelForbidden("the agent is not a member of this channel")
		}
		kind, by = service.ChannelMemberAgent, byAgentID
	}
	var current int64
	if _, err := tx.From(p.tableChannelNotes()).Select("version").Where(goqu.Ex{"channel_id": channelID}).ForUpdate(exp.Wait).
		ScanValContext(ctx, &current); err != nil {
		return nil, fmt.Errorf("read channel notes: %w", err)
	}
	if expectVersion != nil && *expectVersion != current {
		return nil, service.ErrChannelNotesConflict
	}
	record := goqu.Record{
		"channel_id": channelID, "workspace_id": a.WorkspaceID, "content": content, "version": current + 1,
		"updated_by_kind": kind, "updated_by_id": by, "updated_at": goqu.L("clock_timestamp()"),
	}
	if _, err := tx.Insert(p.tableChannelNotes()).Rows(record).OnConflict(goqu.DoUpdate("channel_id", goqu.Record{
		"content": content, "version": current + 1, "updated_by_kind": kind, "updated_by_id": by, "updated_at": goqu.L("clock_timestamp()"),
	})).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("save channel notes: %w", err)
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventChannelUpdated, WorkspaceID: a.WorkspaceID, ChannelID: channelID, Detail: "notes"}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit channel notes: %w", err)
	}
	return p.GetChannelNotes(ctx, channelID)
}
