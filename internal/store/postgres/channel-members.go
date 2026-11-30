package postgres

import (
	"context"
	"fmt"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

// ─── Members ───

func (p *Postgres) listChannelMembers(ctx context.Context, channelID string) ([]service.ChannelMember, error) {
	var rows []channelMemberRow
	if err := p.goqu.From(p.tableChannelMembers()).Select(channelMemberColumns...).
		Where(goqu.Ex{"channel_id": channelID}).Order(goqu.C("joined_at").Asc(), goqu.C("member_id").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channel members: %w", err)
	}
	out := make([]service.ChannelMember, 0, len(rows))
	for _, row := range rows {
		out = append(out, channelMemberRecord(row))
	}
	return out, nil
}

func (p *Postgres) ListChannelMembers(ctx context.Context, channelID string) ([]service.ChannelMember, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	n, err := p.goqu.From(p.tableChannels().As("c")).Where(goqu.I("c.id").Eq(channelID), p.channelVisible(a)).CountContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("check channel: %w", err)
	}
	if n == 0 {
		return nil, service.ErrChannelNotFound
	}
	return p.listChannelMembers(ctx, channelID)
}

func (p *Postgres) JoinChannel(ctx context.Context, channelID string) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin join channel: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return err
	}
	if state.member {
		return nil
	}
	if state.row.Kind != service.ChannelPublic {
		return service.ErrChannelNotFound
	}
	if state.row.ArchivedAt.Valid {
		return service.ErrChannelArchived
	}
	if err := p.insertChannelMembers(ctx, tx, a, channelID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: a.UserID}}, ""); err != nil {
		return err
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MemberKind: service.ChannelMemberUser, MemberID: a.UserID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *Postgres) AddChannelMembers(ctx context.Context, channelID string, members []service.ChannelRef) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	refs, err := service.NormalizeChannelRefs(members)
	if err != nil {
		return err
	}
	if len(refs) == 0 {
		return nil
	}
	agentScope := p.channelAgentScope(ctx, refs)
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin add channel members: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return err
	}
	if !state.member {
		return service.ChannelForbidden("only members can add people to this channel")
	}
	if state.row.ArchivedAt.Valid {
		return service.ErrChannelArchived
	}
	if state.row.Kind == service.ChannelDM {
		return service.ChannelInvalid("direct message members are fixed; open a new direct message instead")
	}
	existing, err := p.channelMemberRefs(ctx, tx, channelID)
	if err != nil {
		return err
	}
	// Re-adding someone already here inserts nothing and must not count.
	have := make(map[service.ChannelRef]bool, len(existing))
	for _, m := range existing {
		have[m] = true
	}
	added := 0
	for _, r := range refs {
		if !have[r] {
			have[r] = true
			added++
		}
	}
	if len(existing)+added > service.ChannelMaxMembers {
		return service.ChannelInvalid("too many members")
	}
	if err := p.validateChannelMembers(ctx, tx, a, agentScope, state.row.Kind, refs, existing); err != nil {
		return err
	}
	if err := p.insertChannelMembers(ctx, tx, a, channelID, refs, ""); err != nil {
		return err
	}
	for _, ref := range refs {
		if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MemberKind: ref.Kind, MemberID: ref.ID}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (p *Postgres) RemoveChannelMember(ctx context.Context, channelID string, member service.ChannelRef) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin remove channel member: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return err
	}
	self := member.Kind == service.ChannelMemberUser && member.ID == a.UserID
	if !state.member || (!self && !channelManager(a, state)) {
		return service.ChannelForbidden("only channel owners can remove other members")
	}
	if state.row.Kind == service.ChannelDM && !self {
		return service.ChannelInvalid("direct message members are fixed")
	}
	result, err := tx.Delete(p.tableChannelMembers()).Where(goqu.Ex{"channel_id": channelID, "member_kind": member.Kind, "member_id": member.ID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("remove channel member: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return service.ErrChannelNotFound
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MemberKind: member.Kind, MemberID: member.ID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *Postgres) MarkChannelRead(ctx context.Context, channelID, messageID string) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	// Read positions only move forward, so a stale tab cannot undo a read.
	result, err := p.goqu.Update(p.tableChannelMembers()).Set(goqu.Record{"last_read_message_id": messageID}).Where(
		goqu.Ex{"channel_id": channelID, "member_kind": service.ChannelMemberUser, "member_id": a.UserID, "workspace_id": a.WorkspaceID},
		goqu.C("last_read_message_id").Lt(messageID),
		// Only a real message of this channel: an arbitrary string sorting
		// after every ULID would hide all future unread messages.
		goqu.L("EXISTS (SELECT 1 FROM ? m WHERE m.id = ? AND m.channel_id = ?)", p.tableChannelMessages(), messageID, channelID),
	).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("mark channel read: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		member, err := p.goqu.From(p.tableChannelMembers()).Where(goqu.Ex{"channel_id": channelID, "member_kind": service.ChannelMemberUser, "member_id": a.UserID, "workspace_id": a.WorkspaceID}).CountContext(ctx)
		if err != nil {
			return fmt.Errorf("check channel membership: %w", err)
		}
		if member == 0 {
			return service.ErrChannelNotFound
		}
	}
	return nil
}

func (p *Postgres) FilterSubscribableChannels(ctx context.Context, ids []string) ([]string, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []string{}, nil
	}
	var out []string
	if err := p.goqu.From(p.tableChannels().As("c")).Select("c.id").Where(goqu.I("c.id").In(ids), p.channelVisible(a)).ScanValsContext(ctx, &out); err != nil {
		return nil, fmt.Errorf("check channel subscriptions: %w", err)
	}
	return out, nil
}
