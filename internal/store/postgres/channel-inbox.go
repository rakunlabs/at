package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"sort"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelInboxStorer = (*Postgres)(nil)

type channelInboxRow struct {
	channelMessageRow
	ChannelKind  string         `db:"channel_kind"`
	ChannelName  string         `db:"channel_name"`
	LastReadID   string         `db:"last_read_message_id"`
	ThreadReadID sql.NullString `db:"thread_last_read"`
}

// unread compares the message with the position of where it stands: its
// thread's, or the timeline's.
func (r channelInboxRow) unread() bool {
	if r.ThreadRootID.Valid && r.ThreadReadID.Valid {
		return r.ID > r.ThreadReadID.String
	}
	return r.ID > r.LastReadID
}

func (p *Postgres) inboxSelect() []any {
	cols := make([]any, 0, len(channelMessageColumns)+3)
	for _, c := range channelMessageColumns {
		cols = append(cols, goqu.I("msg."+c.(string)))
	}
	return append(cols, goqu.I("c.kind").As("channel_kind"), goqu.I("c.name").As("channel_name"), goqu.I("me.last_read_message_id").As("last_read_message_id"),
		goqu.I("ts.last_read_message_id").As("thread_last_read"))
}

// inboxBase joins messages to channels the caller is a member of, so the
// inbox can never reveal a channel the caller cannot read.
func (p *Postgres) inboxBase(a service.AccessPrincipal) *goqu.SelectDataset {
	return p.goqu.From(p.tableChannelMessages().As("msg")).
		Join(p.tableChannels().As("c"), goqu.On(goqu.I("c.id").Eq(goqu.I("msg.channel_id")))).
		Join(p.tableChannelMembers().As("me"), goqu.On(
			goqu.I("me.channel_id").Eq(goqu.I("msg.channel_id")),
			goqu.I("me.member_kind").Eq(service.ChannelMemberUser),
			goqu.I("me.member_id").Eq(a.UserID),
		)).
		LeftJoin(p.tableChannelThreadState().As("ts"), goqu.On(
			goqu.I("ts.thread_root_id").Eq(goqu.I("msg.thread_root_id")), goqu.I("ts.user_id").Eq(a.UserID),
		)).
		Select(p.inboxSelect()...).
		Where(goqu.I("msg.workspace_id").Eq(a.WorkspaceID), goqu.I("msg.deleted_at").IsNull(), goqu.I("c.archived_at").IsNull())
}

func (p *Postgres) ListChannelInbox(ctx context.Context, limit int) ([]service.ChannelInboxItem, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var items []service.ChannelInboxItem
	add := func(kind string, rows []channelInboxRow) {
		for _, row := range rows {
			items = append(items, service.ChannelInboxItem{
				Kind:    kind,
				Channel: service.ChannelInboxRef{ID: row.ChannelID, Kind: row.ChannelKind, Name: row.ChannelName},
				Message: channelMessageRecord(row.channelMessageRow),
				Unread:  row.unread(),
			})
		}
	}

	var approvals []channelInboxRow
	if err := p.inboxBase(a).Where(
		goqu.I("msg.run_by_user_id").Eq(a.UserID),
		goqu.I("msg.status").Eq(service.ChannelMessageRun),
		goqu.L("msg.approval->>'status' = ?", service.ChannelApprovalPending),
	).Order(goqu.I("msg.id").Desc()).Limit(uint(limit)).ScanStructsContext(ctx, &approvals); err != nil {
		return nil, fmt.Errorf("list inbox approvals: %w", err)
	}
	add("approval", approvals)

	var mentions []channelInboxRow
	if err := p.inboxBase(a).Where(
		goqu.L("msg.mentions @> ?::jsonb", fmt.Sprintf(`[{"kind":"user","id":%q}]`, a.UserID)),
		p.channelCountsUnread("msg", a.UserID),
	).Order(goqu.I("msg.id").Desc()).Limit(uint(limit)).ScanStructsContext(ctx, &mentions); err != nil {
		return nil, fmt.Errorf("list inbox mentions: %w", err)
	}
	add("mention", mentions)

	// The newest unread message of each direct message.
	var dms []channelInboxRow
	if err := p.inboxBase(a).Where(
		goqu.I("c.kind").Eq(service.ChannelDM),
		goqu.L("msg.id > CASE WHEN msg.thread_root_id IS NULL THEN me.last_read_message_id ELSE COALESCE(ts.last_read_message_id, me.last_read_message_id) END"),
		goqu.L("NOT (msg.author_kind = 'user' AND msg.author_id = ?)", a.UserID),
		goqu.I("msg.status").Eq(service.ChannelMessagePosted),
		goqu.L("msg.id = (SELECT max(m2.id) FROM ? m2 WHERE m2.channel_id = msg.channel_id AND m2.status = 'posted' AND m2.deleted_at IS NULL AND NOT (m2.author_kind = 'user' AND m2.author_id = ?))", p.tableChannelMessages(), a.UserID),
	).Order(goqu.I("msg.id").Desc()).Limit(uint(limit)).ScanStructsContext(ctx, &dms); err != nil {
		return nil, fmt.Errorf("list inbox direct messages: %w", err)
	}
	add("dm", dms)

	// Approvals first (they block work), then everything by recency.
	sort.SliceStable(items, func(i, j int) bool {
		if (items[i].Kind == "approval") != (items[j].Kind == "approval") {
			return items[i].Kind == "approval"
		}
		return items[i].Message.ID > items[j].Message.ID
	})
	if len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []service.ChannelInboxItem{}
	}
	return items, nil
}
