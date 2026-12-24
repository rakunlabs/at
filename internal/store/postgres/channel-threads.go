package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelThreadStorer = (*Postgres)(nil)

func (p *Postgres) tableChannelThreadState() exp.IdentifierExpression {
	return p.workspaceTable("channel_thread_state")
}

type channelQuerier interface {
	From(...interface{}) *goqu.SelectDataset
}

// channelCountsUnread is what counts as unread for a person, on a message
// alias: shown, finished messages of others. What automation posted in the
// person's name is news to them, so it counts too.
func (p *Postgres) channelCountsUnread(alias, userID string) exp.Expression {
	return goqu.And(
		goqu.I(alias+".deleted_at").IsNull(),
		goqu.I(alias+".status").NotIn(service.ChannelMessagePassed, service.ChannelMessageRun),
		goqu.L("NOT (? = 'user' AND ? = ? AND ? = '{}'::jsonb)", goqu.I(alias+".author_kind"), goqu.I(alias+".author_id"), userID, goqu.I(alias+".via")),
	)
}

// channelReadPosition is the newest message of a timeline (rootID "") or
// thread a person has read when they have read up to upTo. It stops before
// an answer still being written: the answer keeps its early ID, so passing
// it would leave the finished answer read before anyone saw it. "" when
// nothing qualifies.
func (p *Postgres) channelReadPosition(ctx context.Context, q channelQuerier, channelID, rootID, upTo string, inclusive bool) (string, error) {
	place := goqu.And(goqu.C("channel_id").Eq(channelID), goqu.C("thread_root_id").IsNull())
	if rootID != "" {
		place = goqu.And(goqu.C("channel_id").Eq(channelID), goqu.C("thread_root_id").Eq(rootID))
	}
	var running sql.NullString
	if _, err := q.From(p.tableChannelMessages()).Select(goqu.MIN("id")).
		Where(place, goqu.C("status").Eq(service.ChannelMessageRun), goqu.C("deleted_at").IsNull()).ScanValContext(ctx, &running); err != nil {
		return "", fmt.Errorf("find running answer: %w", err)
	}
	ds := q.From(p.tableChannelMessages()).Select(goqu.MAX("id")).Where(place)
	if inclusive {
		ds = ds.Where(goqu.C("id").Lte(upTo))
	} else {
		ds = ds.Where(goqu.C("id").Lt(upTo))
	}
	if running.Valid {
		ds = ds.Where(goqu.C("id").Lt(running.String))
	}
	var position sql.NullString
	if _, err := ds.ScanValContext(ctx, &position); err != nil {
		return "", fmt.Errorf("find read position: %w", err)
	}
	if !position.Valid {
		return rootID, nil
	}
	return position.String, nil
}

// followThread records who follows a thread after a message in it. Its
// author and the people it mentions follow (again); the person who started
// the thread and the one an agent answers follow unless they opted out.
func (p *Postgres) followThread(ctx context.Context, tx *goqu.TxDatabase, root channelMessageRow, msg service.ChannelMessage) error {
	before, err := p.channelReadPosition(ctx, tx, msg.ChannelID, root.ID, msg.ID, false)
	if err != nil {
		return err
	}
	save := func(userID, position string, again bool) error {
		if userID == "" {
			return nil
		}
		insert := tx.Insert(p.tableChannelThreadState()).Rows(goqu.Record{
			"thread_root_id": root.ID, "user_id": userID, "channel_id": msg.ChannelID, "workspace_id": root.WorkspaceID,
			"last_read_message_id": position,
		})
		if again {
			state := p.tableChannelThreadState()
			insert = insert.OnConflict(goqu.DoUpdate("thread_root_id, user_id", goqu.Record{
				"following": true, "updated_at": goqu.L("clock_timestamp()"),
				"last_read_message_id": goqu.L("CASE WHEN ? THEN GREATEST(?.last_read_message_id, EXCLUDED.last_read_message_id) ELSE ?.last_read_message_id END",
					userID == msg.AuthorID, state, state),
			}))
		} else {
			insert = insert.OnConflict(goqu.DoNothing())
		}
		if _, err := insert.Executor().ExecContext(ctx); err != nil {
			return fmt.Errorf("follow thread: %w", err)
		}
		return nil
	}
	if msg.AuthorKind == service.ChannelMemberUser {
		if msg.Via == nil {
			own, err := p.channelReadPosition(ctx, tx, msg.ChannelID, root.ID, msg.ID, true)
			if err != nil {
				return err
			}
			if err := save(msg.AuthorID, own, true); err != nil {
				return err
			}
		} else if err := save(msg.AuthorID, before, false); err != nil {
			return err
		}
	}
	for _, m := range msg.Mentions {
		if m.Kind == service.ChannelMemberUser && (m.ID != msg.AuthorID || msg.AuthorKind != service.ChannelMemberUser) {
			if err := save(m.ID, before, true); err != nil {
				return err
			}
		}
	}
	if err := save(msg.RunByUserID, before, false); err != nil {
		return err
	}
	if root.AuthorKind == service.ChannelMemberUser {
		return save(root.AuthorID, before, false)
	}
	return nil
}

type channelThreadStateRow struct {
	RootID     string `db:"thread_root_id"`
	Following  bool   `db:"following"`
	LastReadID string `db:"last_read_message_id"`
	Unread     int    `db:"unread"`
}

func (p *Postgres) threadUnreadCount(userID string) *goqu.SelectDataset {
	return p.goqu.From(p.tableChannelMessages().As("r")).Select(goqu.COUNT("*")).Where(
		goqu.I("r.thread_root_id").Eq(goqu.I("ts.thread_root_id")),
		goqu.I("r.id").Gt(goqu.I("ts.last_read_message_id")),
		p.channelCountsUnread("r", userID),
	)
}

// attachThreadState adds the caller's own thread state to root messages.
func (p *Postgres) attachThreadState(ctx context.Context, a service.AccessPrincipal, messages []service.ChannelMessage) error {
	index := map[string]int{}
	ids := []string{}
	for i, m := range messages {
		if m.ThreadRootID == "" && m.ReplyCount > 0 {
			index[m.ID] = i
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var rows []channelThreadStateRow
	if err := p.goqu.From(p.tableChannelThreadState().As("ts")).
		Select(goqu.I("ts.thread_root_id"), goqu.I("ts.following"), goqu.I("ts.last_read_message_id"), goqu.L("(?)", p.threadUnreadCount(a.UserID)).As("unread")).
		Where(goqu.I("ts.user_id").Eq(a.UserID), goqu.I("ts.thread_root_id").In(ids)).ScanStructsContext(ctx, &rows); err != nil {
		return fmt.Errorf("read thread state: %w", err)
	}
	for _, row := range rows {
		m := &messages[index[row.RootID]]
		m.ThreadFollowing, m.ThreadLastReadID = row.Following, row.LastReadID
		if row.Following {
			m.ThreadUnread = row.Unread
		}
	}
	return nil
}

type channelThreadRow struct {
	channelMessageRow
	ChannelKind string         `db:"channel_kind"`
	ChannelName string         `db:"channel_name"`
	LastReadID  string         `db:"thread_last_read"`
	Unread      int            `db:"unread"`
	LatestID    sql.NullString `db:"latest_id"`
}

func (p *Postgres) ListChannelThreads(ctx context.Context, limit int) ([]service.ChannelThread, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	latest := p.goqu.From(p.tableChannelMessages().As("l")).Select(goqu.MAX("l.id")).Where(
		goqu.I("l.thread_root_id").Eq(goqu.I("ts.thread_root_id")), goqu.I("l.deleted_at").IsNull(),
		goqu.I("l.status").NotIn(service.ChannelMessagePassed, service.ChannelMessageRun),
	)
	cols := append(prefixColumns("msg", channelMessageColumns),
		goqu.I("c.kind").As("channel_kind"), goqu.I("c.name").As("channel_name"),
		goqu.I("ts.last_read_message_id").As("thread_last_read"),
		goqu.L("(?)", p.threadUnreadCount(a.UserID)).As("unread"), goqu.L("(?)", latest).As("latest_id"))
	var rows []channelThreadRow
	if err := p.goqu.From(p.tableChannelThreadState().As("ts")).
		Join(p.tableChannelMessages().As("msg"), goqu.On(goqu.I("msg.id").Eq(goqu.I("ts.thread_root_id")))).
		Join(p.tableChannels().As("c"), goqu.On(goqu.I("c.id").Eq(goqu.I("ts.channel_id")))).
		// Only channels the person is still in.
		Join(p.tableChannelMembers().As("me"), goqu.On(
			goqu.I("me.channel_id").Eq(goqu.I("ts.channel_id")),
			goqu.I("me.member_kind").Eq(service.ChannelMemberUser), goqu.I("me.member_id").Eq(a.UserID),
		)).
		Select(cols...).
		Where(goqu.I("ts.workspace_id").Eq(a.WorkspaceID), goqu.I("ts.user_id").Eq(a.UserID), goqu.I("ts.following").IsTrue(),
			goqu.I("c.archived_at").IsNull(), goqu.I("msg.reply_count").Gt(0)).
		Order(goqu.I("msg.last_reply_at").Desc().NullsLast()).Limit(uint(limit)).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list followed threads: %w", err)
	}
	out := make([]service.ChannelThread, 0, len(rows))
	latestIDs := []string{}
	for _, row := range rows {
		root := channelMessageRecord(row.channelMessageRow)
		root.ThreadFollowing, root.ThreadLastReadID, root.ThreadUnread = true, row.LastReadID, row.Unread
		out = append(out, service.ChannelThread{
			Channel: service.ChannelInboxRef{ID: row.ChannelID, Kind: row.ChannelKind, Name: row.ChannelName},
			Root:    root, Unread: row.Unread,
		})
		if row.LatestID.Valid {
			latestIDs = append(latestIDs, row.LatestID.String)
		}
	}
	if len(latestIDs) == 0 {
		return out, nil
	}
	var replies []channelMessageRow
	if err := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).Where(goqu.C("id").In(latestIDs)).ScanStructsContext(ctx, &replies); err != nil {
		return nil, fmt.Errorf("read latest replies: %w", err)
	}
	byRoot := map[string]service.ChannelMessage{}
	for _, r := range replies {
		byRoot[r.ThreadRootID.String] = channelMessageRecord(r)
	}
	for i := range out {
		if m, ok := byRoot[out[i].Root.ID]; ok {
			out[i].Latest = &m
		}
	}
	return out, nil
}

// channelMemberMessage reads a message of a channel the caller belongs to.
func (p *Postgres) channelMemberMessage(ctx context.Context, channelID, messageID string) (service.AccessPrincipal, *channelMessageRow, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return a, nil, err
	}
	n, err := p.goqu.From(p.tableChannelMembers()).Where(goqu.Ex{
		"channel_id": channelID, "workspace_id": a.WorkspaceID, "member_kind": service.ChannelMemberUser, "member_id": a.UserID,
	}).CountContext(ctx)
	if err != nil {
		return a, nil, fmt.Errorf("check channel membership: %w", err)
	}
	if n == 0 {
		return a, nil, service.ErrChannelNotFound
	}
	var row channelMessageRow
	found, err := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID}).ScanStructContext(ctx, &row)
	if err != nil {
		return a, nil, fmt.Errorf("read channel message: %w", err)
	}
	if !found {
		return a, nil, service.ErrChannelMessageGone
	}
	return a, &row, nil
}

func (p *Postgres) MarkChannelThreadRead(ctx context.Context, channelID, rootID, messageID string) (string, error) {
	a, row, err := p.channelMemberMessage(ctx, channelID, messageID)
	if err != nil {
		return "", err
	}
	if row.ID != rootID && row.ThreadRootID.String != rootID {
		return "", service.ErrChannelMessageGone
	}
	position, err := p.channelReadPosition(ctx, p.goqu, channelID, rootID, messageID, true)
	if err != nil {
		return "", err
	}
	mine := goqu.Ex{"thread_root_id": rootID, "user_id": a.UserID}
	if _, err := p.goqu.Update(p.tableChannelThreadState()).Set(goqu.Record{"last_read_message_id": position, "updated_at": goqu.L("clock_timestamp()")}).
		Where(mine, goqu.C("last_read_message_id").Lt(position)).Executor().ExecContext(ctx); err != nil {
		return "", fmt.Errorf("mark thread read: %w", err)
	}
	var stored string
	if _, err := p.goqu.From(p.tableChannelThreadState()).Select("last_read_message_id").Where(mine).ScanValContext(ctx, &stored); err != nil {
		return "", fmt.Errorf("read thread position: %w", err)
	}
	return stored, nil
}

func (p *Postgres) setThreadState(ctx context.Context, a service.AccessPrincipal, channelID, rootID, position string, set goqu.Record) error {
	record := goqu.Record{"thread_root_id": rootID, "user_id": a.UserID, "channel_id": channelID, "workspace_id": a.WorkspaceID, "last_read_message_id": position}
	for k, v := range set {
		record[k] = v
	}
	update := goqu.Record{"updated_at": goqu.L("clock_timestamp()")}
	for k, v := range set {
		update[k] = v
	}
	if _, err := p.goqu.Insert(p.tableChannelThreadState()).Rows(record).
		OnConflict(goqu.DoUpdate("thread_root_id, user_id", update)).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("save thread state: %w", err)
	}
	return nil
}

func (p *Postgres) FollowChannelThread(ctx context.Context, channelID, rootID string, on bool) error {
	a, row, err := p.channelMemberMessage(ctx, channelID, rootID)
	if err != nil {
		return err
	}
	if row.ThreadRootID.Valid {
		return service.ChannelInvalid("follow the thread's first message")
	}
	// Someone who starts following has seen what is there now.
	var newest sql.NullString
	if _, err := p.goqu.From(p.tableChannelMessages()).Select(goqu.MAX("id")).Where(goqu.C("thread_root_id").Eq(rootID)).ScanValContext(ctx, &newest); err != nil {
		return fmt.Errorf("read thread: %w", err)
	}
	position := rootID
	if newest.Valid {
		if position, err = p.channelReadPosition(ctx, p.goqu, channelID, rootID, newest.String, true); err != nil {
			return err
		}
	}
	set := goqu.Record{"following": on}
	if on {
		set["last_read_message_id"] = position
	}
	return p.setThreadState(ctx, a, channelID, rootID, position, set)
}

func (p *Postgres) MarkChannelUnread(ctx context.Context, channelID, messageID string) error {
	a, row, err := p.channelMemberMessage(ctx, channelID, messageID)
	if err != nil {
		return err
	}
	root := row.ThreadRootID.String
	position, err := p.channelReadPosition(ctx, p.goqu, channelID, root, messageID, false)
	if err != nil {
		return err
	}
	if root != "" {
		return p.setThreadState(ctx, a, channelID, root, position, goqu.Record{"following": true, "last_read_message_id": position})
	}
	if _, err := p.goqu.Update(p.tableChannelMembers()).Set(goqu.Record{"last_read_message_id": position}).
		Where(goqu.Ex{"channel_id": channelID, "member_kind": service.ChannelMemberUser, "member_id": a.UserID}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("mark channel unread: %w", err)
	}
	return nil
}

func (p *Postgres) SetChannelNotify(ctx context.Context, channelID, mode string) error {
	switch mode {
	case service.ChannelNotifyAll, service.ChannelNotifyMentions, service.ChannelNotifyMute:
	default:
		return service.ChannelInvalid("notifications must be all, mentions or mute")
	}
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	result, err := p.goqu.Update(p.tableChannelMembers()).Set(goqu.Record{"notify": mode}).
		Where(goqu.Ex{"channel_id": channelID, "workspace_id": a.WorkspaceID, "member_kind": service.ChannelMemberUser, "member_id": a.UserID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("set channel notifications: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return service.ErrChannelNotFound
	}
	return nil
}
