package postgres

import (
	"context"
	"fmt"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelPinStorer = (*Postgres)(nil)

// SetChannelPin pins or unpins a timeline message. Members only, because a
// pin changes what everyone in the channel sees first.
func (p *Postgres) SetChannelPin(ctx context.Context, channelID, messageID string, on bool) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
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
		return nil, service.ChannelForbidden("only members can pin messages")
	}
	where := goqu.Ex{"id": messageID, "channel_id": channelID, "status": service.ChannelMessagePosted}
	if on {
		var count int
		if _, err := tx.From(p.tableChannelMessages()).Select(goqu.COUNT("*")).
			Where(goqu.Ex{"channel_id": channelID}, goqu.C("pinned_at").IsNotNull(), goqu.C("id").Neq(messageID)).ScanValContext(ctx, &count); err != nil {
			return nil, fmt.Errorf("count pins: %w", err)
		}
		if count >= service.ChannelPinsMax {
			return nil, service.ChannelInvalid("a channel can have at most %d pinned messages", service.ChannelPinsMax)
		}
	}
	record := goqu.Record{"pinned_at": nil, "pinned_by": ""}
	if on {
		record = goqu.Record{"pinned_at": goqu.L("COALESCE(pinned_at, clock_timestamp())"), "pinned_by": goqu.L("CASE WHEN pinned_at IS NULL THEN ? ELSE pinned_by END", a.UserID)}
	}
	var row channelMessageRow
	found, err := tx.Update(p.tableChannelMessages()).Set(record).
		Where(where, goqu.C("thread_root_id").IsNull(), goqu.C("deleted_at").IsNull()).
		Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("set channel pin: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{
		Type: service.ChannelEventMessageUpdated, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, Detail: "pin",
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	msg := channelMessageRecord(row)
	return &msg, nil
}

func (p *Postgres) ListChannelPins(ctx context.Context, channelID string) ([]service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	var rows []channelMessageRow
	if err := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).
		Where(goqu.Ex{"channel_id": channelID}, goqu.C("pinned_at").IsNotNull(), goqu.C("deleted_at").IsNull()).
		Order(goqu.C("pinned_at").Desc()).Limit(service.ChannelPinsMax).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channel pins: %w", err)
	}
	out := make([]service.ChannelMessage, 0, len(rows))
	for _, r := range rows {
		out = append(out, channelMessageRecord(r))
	}
	return out, nil
}
