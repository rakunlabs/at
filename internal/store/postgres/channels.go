package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

var (
	_ service.ChannelStorer    = (*Postgres)(nil)
	_ service.ChannelRunStorer = (*Postgres)(nil)
)

var channelColumns = []any{
	"c.id", "c.workspace_id", "c.kind", "c.name", "c.topic", "c.created_by",
	"c.created_at", "c.updated_at", "c.archived_at",
}

type channelRow struct {
	ID          string       `db:"id"`
	WorkspaceID string       `db:"workspace_id"`
	Kind        string       `db:"kind"`
	Name        string       `db:"name"`
	Topic       string       `db:"topic"`
	CreatedBy   string       `db:"created_by"`
	CreatedAt   time.Time    `db:"created_at"`
	UpdatedAt   time.Time    `db:"updated_at"`
	ArchivedAt  sql.NullTime `db:"archived_at"`
}

type channelListRow struct {
	channelRow
	Role        sql.NullString `db:"role"`
	LastReadID  sql.NullString `db:"last_read_message_id"`
	Unread      int            `db:"unread"`
	MemberCount int            `db:"member_count"`
}

type channelMemberRow struct {
	ChannelID  string    `db:"channel_id"`
	Kind       string    `db:"member_kind"`
	ID         string    `db:"member_id"`
	Role       string    `db:"role"`
	LastReadID string    `db:"last_read_message_id"`
	AddedBy    string    `db:"added_by"`
	JoinedAt   time.Time `db:"joined_at"`
	AutoReply  bool      `db:"auto_reply"`
}

var channelMemberColumns = []any{"channel_id", "member_kind", "member_id", "role", "last_read_message_id", "added_by", "joined_at", "auto_reply"}

var channelMessageColumns = []any{
	"id", "channel_id", "workspace_id", "thread_root_id", "author_kind", "author_id",
	"content", "mentions", "referenced", "routing", "hop", "approval", "attachments", "reactions", "status", "error", "run_by_user_id", "trace_id",
	"reply_count", "last_reply_at", "created_at", "edited_at", "deleted_at",
}

type channelMessageRow struct {
	ID           string         `db:"id"`
	ChannelID    string         `db:"channel_id"`
	WorkspaceID  string         `db:"workspace_id"`
	ThreadRootID sql.NullString `db:"thread_root_id"`
	AuthorKind   string         `db:"author_kind"`
	AuthorID     string         `db:"author_id"`
	Content      string         `db:"content"`
	Mentions     string         `db:"mentions"`
	Referenced   string         `db:"referenced"`
	Routing      string         `db:"routing"`
	Hop          int            `db:"hop"`
	Approval     sql.NullString `db:"approval"`
	Attachments  string         `db:"attachments"`
	Reactions    string         `db:"reactions"`
	Status       string         `db:"status"`
	Error        string         `db:"error"`
	RunByUserID  string         `db:"run_by_user_id"`
	TraceID      string         `db:"trace_id"`
	ReplyCount   int            `db:"reply_count"`
	LastReplyAt  sql.NullTime   `db:"last_reply_at"`
	CreatedAt    time.Time      `db:"created_at"`
	EditedAt     sql.NullTime   `db:"edited_at"`
	DeletedAt    sql.NullTime   `db:"deleted_at"`
}

func formatNullTime(t sql.NullTime) string {
	if !t.Valid {
		return ""
	}
	return t.Time.UTC().Format(time.RFC3339Nano)
}

func channelRecord(row channelRow) service.Channel {
	return service.Channel{
		ID: row.ID, WorkspaceID: row.WorkspaceID, Kind: row.Kind, Name: row.Name, Topic: row.Topic,
		CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339Nano), ArchivedAt: formatNullTime(row.ArchivedAt),
		LastActivity: row.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func channelMemberRecord(row channelMemberRow) service.ChannelMember {
	return service.ChannelMember{
		ChannelID: row.ChannelID, Kind: row.Kind, ID: row.ID, Role: row.Role, LastReadID: row.LastReadID,
		AddedBy: row.AddedBy, JoinedAt: row.JoinedAt.UTC().Format(time.RFC3339Nano), AutoReply: row.AutoReply,
	}
}

func channelMessageRecord(row channelMessageRow) service.ChannelMessage {
	msg := service.ChannelMessage{
		ID: row.ID, ChannelID: row.ChannelID, WorkspaceID: row.WorkspaceID, ThreadRootID: row.ThreadRootID.String,
		AuthorKind: row.AuthorKind, AuthorID: row.AuthorID, Content: row.Content, Status: row.Status,
		Error: row.Error, RunByUserID: row.RunByUserID, TraceID: row.TraceID, ReplyCount: row.ReplyCount,
		LastReplyAt: formatNullTime(row.LastReplyAt), CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano),
		EditedAt: formatNullTime(row.EditedAt), DeletedAt: formatNullTime(row.DeletedAt),
		Mentions: []service.ChannelRef{}, Referenced: []service.ChannelRef{}, Hop: row.Hop,
	}
	if row.Mentions != "" {
		_ = json.Unmarshal([]byte(row.Mentions), &msg.Mentions)
	}
	if row.Referenced != "" {
		_ = json.Unmarshal([]byte(row.Referenced), &msg.Referenced)
	}
	if msg.Mentions == nil {
		msg.Mentions = []service.ChannelRef{}
	}
	if msg.Referenced == nil {
		msg.Referenced = []service.ChannelRef{}
	}
	if row.Attachments != "" {
		_ = json.Unmarshal([]byte(row.Attachments), &msg.Attachments)
	}
	if msg.Attachments == nil {
		msg.Attachments = []service.ChannelAttachment{}
	}
	if row.Reactions != "" {
		_ = json.Unmarshal([]byte(row.Reactions), &msg.Reactions)
	}
	if msg.Reactions == nil {
		msg.Reactions = []service.ChannelReaction{}
	}
	if row.Approval.Valid && row.Approval.String != "" && row.Approval.String != "null" {
		var card service.ChannelApprovalCard
		if json.Unmarshal([]byte(row.Approval.String), &card) == nil && card.ID != "" {
			msg.Approval = &card
		}
	}
	if row.Routing != "" && row.Routing != "{}" {
		var routing service.ChannelRouting
		if json.Unmarshal([]byte(row.Routing), &routing) == nil && routing.By != "" {
			msg.Routing = &routing
		}
	}
	return msg
}

// channelActor is the live caller. Talking in a channel is workspace
// participation, not model use, so it rides workspace.read; running an agent
// is admitted separately by the execution checks of the run itself.
func (p *Postgres) channelActor(ctx context.Context) (service.AccessPrincipal, error) {
	a, err := p.businessPrincipal(ctx)
	if err != nil {
		return service.AccessPrincipal{}, err
	}
	if a.UserID == "" || a.WorkspaceID == "" {
		return service.AccessPrincipal{}, service.ErrAccessDenied
	}
	if !a.PlatformAdmin && !a.Allows("workspace.read", service.AccessResource{WorkspaceID: a.WorkspaceID}) {
		return service.AccessPrincipal{}, service.ErrAccessDenied
	}
	return a, nil
}

func (p *Postgres) tableChannels() exp.IdentifierExpression { return p.workspaceTable("channels") }
func (p *Postgres) tableChannelMembers() exp.IdentifierExpression {
	return p.workspaceTable("channel_members")
}
func (p *Postgres) tableChannelMessages() exp.IdentifierExpression {
	return p.workspaceTable("channel_messages")
}

// channelMemberExists is a correlated predicate on alias "c".
func (p *Postgres) channelMemberExists(userID string) exp.Expression {
	return goqu.L("EXISTS ?", p.goqu.From(p.tableChannelMembers().As("m")).Select(goqu.L("1")).Where(
		goqu.I("m.channel_id").Eq(goqu.I("c.id")),
		goqu.I("m.member_kind").Eq(service.ChannelMemberUser),
		goqu.I("m.member_id").Eq(userID),
	))
}

// channelVisible is the read predicate: the caller's workspace, and either a
// public channel or one the caller belongs to. Installation administrators
// get no exception: private conversations stay private.
func (p *Postgres) channelVisible(a service.AccessPrincipal) exp.Expression {
	return goqu.And(
		goqu.I("c.workspace_id").Eq(a.WorkspaceID),
		goqu.Or(goqu.I("c.kind").Eq(service.ChannelPublic), p.channelMemberExists(a.UserID)),
	)
}

type channelState struct {
	row    channelRow
	member bool
	role   string
}

// lockChannel reads a visible channel for a write, locking its row so
// membership and message writes in one channel serialize.
func (p *Postgres) lockChannel(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, id string) (*channelState, error) {
	var row channelRow
	found, err := tx.From(p.tableChannels().As("c")).Select(channelColumns...).
		Where(goqu.I("c.id").Eq(id), p.channelVisible(a)).ForUpdate(exp.Wait).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("lock channel: %w", err)
	}
	if !found {
		return nil, service.ErrChannelNotFound
	}
	state := &channelState{row: row}
	var role string
	ok, err := tx.From(p.tableChannelMembers()).Select("role").Where(goqu.Ex{
		"channel_id": id, "member_kind": service.ChannelMemberUser, "member_id": a.UserID,
	}).ScanValContext(ctx, &role)
	if err != nil {
		return nil, fmt.Errorf("read channel membership: %w", err)
	}
	state.member, state.role = ok, role
	return state, nil
}

func channelManager(a service.AccessPrincipal, state *channelState) bool {
	return state.role == service.ChannelRoleOwner || a.PlatformAdmin || a.Role == "owner" || a.Role == "admin"
}

func (p *Postgres) notifyChannel(ctx context.Context, tx *goqu.TxDatabase, ev service.ChannelEvent) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_notify($1, $2)", service.ChannelNotifyChannelName, string(payload)); err != nil {
		return fmt.Errorf("notify channel event: %w", err)
	}
	return nil
}

func channelStoreError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return service.ErrChannelNameConflict
	}
	return err
}

// validateChannelMembers checks that every new member may join: accounts
// must be active members of the workspace (or installation administrators),
// agents must be visible to the caller, and personal agents may join only a
// DM that includes their owner, who must be the caller.
func (p *Postgres) validateChannelMembers(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, agentScope exp.Expression, kind string, refs, existing []service.ChannelRef) error {
	all := append(append([]service.ChannelRef{}, existing...), refs...)
	hasUser := func(id string) bool {
		for _, ref := range all {
			if ref.Kind == service.ChannelMemberUser && ref.ID == id {
				return true
			}
		}
		return false
	}
	for _, ref := range refs {
		switch ref.Kind {
		case service.ChannelMemberUser:
			n, err := tx.From(p.workspaceTable("workspace_memberships")).Where(goqu.Ex{
				"workspace_id": a.WorkspaceID, "user_id": ref.ID, "status": "active",
			}).CountContext(ctx)
			if err != nil {
				return fmt.Errorf("check channel member: %w", err)
			}
			if n == 0 {
				admins, err := tx.From(p.tableAuthUsers).Where(goqu.Ex{"id": ref.ID, "admin": true, "disabled": false}).CountContext(ctx)
				if err != nil {
					return fmt.Errorf("check channel member: %w", err)
				}
				if admins == 0 {
					return service.ChannelInvalid("account %s is not a member of this workspace", ref.ID)
				}
			}
		case service.ChannelMemberAgent:
			if agentScope == nil {
				return service.ChannelInvalid("agents are not visible to you")
			}
			var owner string
			found, err := tx.From(p.tableAgents).Select("owner_user_id").Where(agentScope, goqu.C("id").Eq(ref.ID)).ScanValContext(ctx, &owner)
			if err != nil {
				return fmt.Errorf("check channel agent: %w", err)
			}
			if !found {
				return service.ChannelInvalid("agent %s is not available", ref.ID)
			}
			if owner != "" && (kind != service.ChannelDM || owner != a.UserID || !hasUser(owner)) {
				return service.ChannelInvalid("a personal agent can only join its owner's direct messages")
			}
		}
	}
	return nil
}

// channelAgentScope is resolved before a write transaction opens, because it
// reads the live principal on its own connection.
func (p *Postgres) channelAgentScope(ctx context.Context, refs []service.ChannelRef) exp.Expression {
	for _, ref := range refs {
		if ref.Kind == service.ChannelMemberAgent {
			scope, err := p.agentVisibilityScope(ctx)
			if err != nil {
				return nil
			}
			return scope
		}
	}
	return nil
}

func (p *Postgres) insertChannelMembers(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, channelID string, refs []service.ChannelRef, ownerID string) error {
	if len(refs) == 0 {
		return nil
	}
	rows := make([]any, 0, len(refs))
	for _, ref := range refs {
		role := service.ChannelRoleMember
		if ref.Kind == service.ChannelMemberUser && ref.ID == ownerID {
			role = service.ChannelRoleOwner
		}
		rows = append(rows, goqu.Record{
			"channel_id": channelID, "workspace_id": a.WorkspaceID, "member_kind": ref.Kind,
			"member_id": ref.ID, "role": role, "added_by": a.UserID,
		})
	}
	if _, err := tx.Insert(p.tableChannelMembers()).Rows(rows...).OnConflict(goqu.DoNothing()).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("add channel members: %w", err)
	}
	return nil
}

func (p *Postgres) channelMemberRefs(ctx context.Context, q interface {
	From(...interface{}) *goqu.SelectDataset
}, channelID string) ([]service.ChannelRef, error) {
	var rows []channelMemberRow
	if err := q.From(p.tableChannelMembers()).Select(channelMemberColumns...).
		Where(goqu.Ex{"channel_id": channelID}).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channel members: %w", err)
	}
	out := make([]service.ChannelRef, 0, len(rows))
	for _, row := range rows {
		out = append(out, service.ChannelRef{Kind: row.Kind, ID: row.ID})
	}
	return out, nil
}

// ─── Channels ───

func (p *Postgres) channelListDataset(a service.AccessPrincipal) *goqu.SelectDataset {
	mine := p.tableChannelMembers().As("me")
	unread := p.goqu.From(p.tableChannelMessages().As("msg")).Select(goqu.COUNT("*")).Where(
		goqu.I("msg.channel_id").Eq(goqu.I("c.id")),
		goqu.I("msg.thread_root_id").IsNull(),
		goqu.I("msg.deleted_at").IsNull(),
		goqu.I("msg.status").Neq(service.ChannelMessagePassed),
		goqu.L("NOT (msg.author_kind = 'user' AND msg.author_id = ?)", a.UserID),
		goqu.I("msg.id").Gt(goqu.I("me.last_read_message_id")),
	)
	members := p.goqu.From(p.tableChannelMembers().As("cm")).Select(goqu.COUNT("*")).Where(goqu.I("cm.channel_id").Eq(goqu.I("c.id")))
	return p.goqu.From(p.tableChannels().As("c")).
		LeftJoin(mine, goqu.On(
			goqu.I("me.channel_id").Eq(goqu.I("c.id")),
			goqu.I("me.member_kind").Eq(service.ChannelMemberUser),
			goqu.I("me.member_id").Eq(a.UserID),
		)).
		Select(append(append([]any{}, channelColumns...),
			goqu.I("me.role").As("role"), goqu.I("me.last_read_message_id").As("last_read_message_id"),
			goqu.L("CASE WHEN me.member_id IS NULL THEN 0 ELSE (?) END", unread).As("unread"),
			goqu.L("(?)", members).As("member_count"),
		)...)
}

func channelListRecord(row channelListRow) service.Channel {
	ch := channelRecord(row.channelRow)
	ch.IsMember = row.Role.Valid
	ch.Role = row.Role.String
	ch.LastReadID = row.LastReadID.String
	ch.Unread = row.Unread
	ch.MemberCount = row.MemberCount
	return ch
}

func (p *Postgres) ListChannels(ctx context.Context, includeBrowsable bool) ([]service.Channel, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	ds := p.channelListDataset(a).Where(goqu.I("c.workspace_id").Eq(a.WorkspaceID))
	if includeBrowsable {
		ds = ds.Where(goqu.Or(goqu.I("me.member_id").IsNotNull(), goqu.And(goqu.I("c.kind").Eq(service.ChannelPublic), goqu.I("c.archived_at").IsNull())))
	} else {
		ds = ds.Where(goqu.I("me.member_id").IsNotNull())
	}
	var rows []channelListRow
	if err := ds.Order(goqu.I("c.updated_at").Desc(), goqu.I("c.id").Desc()).Limit(1000).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	out := make([]service.Channel, 0, len(rows))
	for _, row := range rows {
		out = append(out, channelListRecord(row))
	}
	if err := p.attachDMMembers(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// attachDMMembers includes the member list on DMs, whose name is derived from
// who is in them.
func (p *Postgres) attachDMMembers(ctx context.Context, channels []service.Channel) error {
	var ids []string
	index := map[string]int{}
	for i, ch := range channels {
		if ch.Kind == service.ChannelDM {
			ids = append(ids, ch.ID)
			index[ch.ID] = i
		}
	}
	if len(ids) == 0 {
		return nil
	}
	var rows []channelMemberRow
	if err := p.goqu.From(p.tableChannelMembers()).Select(channelMemberColumns...).
		Where(goqu.C("channel_id").In(ids)).Order(goqu.C("joined_at").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return fmt.Errorf("list direct message members: %w", err)
	}
	for _, row := range rows {
		i := index[row.ChannelID]
		channels[i].Members = append(channels[i].Members, channelMemberRecord(row))
	}
	return nil
}

func (p *Postgres) GetChannel(ctx context.Context, id string) (*service.Channel, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	var row channelListRow
	found, err := p.channelListDataset(a).Where(goqu.I("c.id").Eq(id), p.channelVisible(a)).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get channel: %w", err)
	}
	if !found {
		return nil, service.ErrChannelNotFound
	}
	ch := channelListRecord(row)
	members, err := p.listChannelMembers(ctx, id)
	if err != nil {
		return nil, err
	}
	ch.Members = members
	return &ch, nil
}

func (p *Postgres) CreateChannel(ctx context.Context, channel service.Channel, members []service.ChannelRef) (*service.Channel, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if !service.ValidChannelKind(channel.Kind) {
		return nil, service.ChannelInvalid("kind must be public or private")
	}
	name, err := service.ValidateChannelName(channel.Name)
	if err != nil {
		return nil, err
	}
	topic := strings.TrimSpace(channel.Topic)
	if len(topic) > service.ChannelTopicMaxBytes {
		return nil, service.ChannelInvalid("topic is too long")
	}
	refs, err := service.NormalizeChannelRefs(append([]service.ChannelRef{{Kind: service.ChannelMemberUser, ID: a.UserID}}, members...))
	if err != nil {
		return nil, err
	}
	if len(refs) > service.ChannelMaxMembers {
		return nil, service.ChannelInvalid("too many members")
	}
	agentScope := p.channelAgentScope(ctx, refs)
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin create channel: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if err := p.validateChannelMembers(ctx, tx, a, agentScope, channel.Kind, refs[1:], refs[:1]); err != nil {
		return nil, err
	}
	id := ulid.Make().String()
	if _, err := tx.Insert(p.tableChannels()).Rows(goqu.Record{
		"id": id, "workspace_id": a.WorkspaceID, "kind": channel.Kind, "name": name, "topic": topic, "created_by": a.UserID,
	}).Executor().ExecContext(ctx); err != nil {
		return nil, channelStoreError(fmt.Errorf("create channel: %w", err))
	}
	if err := p.insertChannelMembers(ctx, tx, a, id, refs, a.UserID); err != nil {
		return nil, err
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventChannelUpdated, WorkspaceID: a.WorkspaceID, ChannelID: id}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, channelStoreError(fmt.Errorf("commit create channel: %w", err))
	}
	return p.GetChannel(ctx, id)
}

// OpenDirectMessage returns the DM between the caller and members, creating
// it on first use. The unique dm_key index makes concurrent opens converge.
func (p *Postgres) OpenDirectMessage(ctx context.Context, members []service.ChannelRef) (*service.Channel, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	refs, err := service.NormalizeChannelRefs(append([]service.ChannelRef{{Kind: service.ChannelMemberUser, ID: a.UserID}}, members...))
	if err != nil {
		return nil, err
	}
	if len(refs) < 2 {
		return nil, service.ChannelInvalid("a direct message needs at least one other member")
	}
	if len(refs) > service.ChannelMaxDMMembers {
		return nil, service.ChannelInvalid("a direct message can have at most %d members", service.ChannelMaxDMMembers)
	}
	key := service.ChannelDMKey(refs)
	agentScope := p.channelAgentScope(ctx, refs)
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin open direct message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if err := p.validateChannelMembers(ctx, tx, a, agentScope, service.ChannelDM, refs[1:], refs[:1]); err != nil {
		return nil, err
	}
	id := ulid.Make().String()
	var stored string
	found, err := tx.Insert(p.tableChannels()).Rows(goqu.Record{
		"id": id, "workspace_id": a.WorkspaceID, "kind": service.ChannelDM, "dm_key": key, "created_by": a.UserID,
	}).OnConflict(goqu.DoNothing()).Returning("id").Executor().ScanValContext(ctx, &stored)
	if err != nil {
		return nil, fmt.Errorf("create direct message: %w", err)
	}
	if found {
		if err := p.insertChannelMembers(ctx, tx, a, id, refs, ""); err != nil {
			return nil, err
		}
		if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventChannelUpdated, WorkspaceID: a.WorkspaceID, ChannelID: id}); err != nil {
			return nil, err
		}
	} else {
		if _, err := tx.From(p.tableChannels()).Select("id").Where(goqu.Ex{"workspace_id": a.WorkspaceID, "kind": service.ChannelDM, "dm_key": key}).ScanValContext(ctx, &id); err != nil {
			return nil, fmt.Errorf("read direct message: %w", err)
		}
		// Somebody who left the conversation comes back by opening it again.
		if err := p.insertChannelMembers(ctx, tx, a, id, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: a.UserID}}, ""); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit open direct message: %w", err)
	}
	return p.GetChannel(ctx, id)
}

func (p *Postgres) UpdateChannel(ctx context.Context, id string, name, topic *string) (*service.Channel, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin update channel: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, id)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	if !state.member {
		return nil, service.ErrAccessDenied
	}
	set := goqu.Record{"updated_at": goqu.L("clock_timestamp()")}
	if name != nil {
		if state.row.Kind == service.ChannelDM {
			return nil, service.ChannelInvalid("direct messages have no name")
		}
		if !channelManager(a, state) {
			return nil, service.ErrAccessDenied
		}
		canonical, err := service.ValidateChannelName(*name)
		if err != nil {
			return nil, err
		}
		set["name"] = canonical
	}
	if topic != nil {
		t := strings.TrimSpace(*topic)
		if len(t) > service.ChannelTopicMaxBytes {
			return nil, service.ChannelInvalid("topic is too long")
		}
		set["topic"] = t
	}
	if _, err := tx.Update(p.tableChannels()).Set(set).Where(goqu.Ex{"id": id}).Executor().ExecContext(ctx); err != nil {
		return nil, channelStoreError(fmt.Errorf("update channel: %w", err))
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventChannelUpdated, WorkspaceID: a.WorkspaceID, ChannelID: id}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, channelStoreError(fmt.Errorf("commit update channel: %w", err))
	}
	return p.GetChannel(ctx, id)
}

func (p *Postgres) ArchiveChannel(ctx context.Context, id string, archived bool) (*service.Channel, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin archive channel: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, id)
	if err != nil {
		return nil, err
	}
	if !channelManager(a, state) || (state.row.Kind == service.ChannelDM && !state.member) {
		return nil, service.ErrAccessDenied
	}
	value := any(nil)
	if archived {
		value = goqu.L("clock_timestamp()")
	}
	if _, err := tx.Update(p.tableChannels()).Set(goqu.Record{"archived_at": value, "updated_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": id}).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("archive channel: %w", err)
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventChannelUpdated, WorkspaceID: a.WorkspaceID, ChannelID: id}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit archive channel: %w", err)
	}
	return p.GetChannel(ctx, id)
}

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
		return service.ErrAccessDenied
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
	if len(existing)+len(refs) > service.ChannelMaxMembers {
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
		return service.ErrAccessDenied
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

// ─── Messages ───

func (p *Postgres) visibleChannelForRead(ctx context.Context, a service.AccessPrincipal, channelID string) error {
	n, err := p.goqu.From(p.tableChannels().As("c")).Where(goqu.I("c.id").Eq(channelID), p.channelVisible(a)).CountContext(ctx)
	if err != nil {
		return fmt.Errorf("check channel: %w", err)
	}
	if n == 0 {
		return service.ErrChannelNotFound
	}
	return nil
}

func (p *Postgres) ListChannelMessages(ctx context.Context, channelID string, q service.ChannelMessageQuery) ([]service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 || limit > service.ChannelPageLimit {
		limit = 50
	}
	ds := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).Where(goqu.C("channel_id").Eq(channelID), goqu.C("status").Neq(service.ChannelMessagePassed))
	var root *service.ChannelMessage
	if q.ThreadRootID != "" {
		// Replies page like the timeline (newest page by default); the root
		// is always included, first, so a long thread still shows what it
		// answers.
		ds = ds.Where(goqu.C("thread_root_id").Eq(q.ThreadRootID))
		var r channelMessageRow
		found, err := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).
			Where(goqu.Ex{"id": q.ThreadRootID, "channel_id": channelID}, goqu.C("thread_root_id").IsNull()).ScanStructContext(ctx, &r)
		if err != nil {
			return nil, fmt.Errorf("read thread root: %w", err)
		}
		if found && q.Before == "" && q.After == "" {
			m := channelMessageRecord(r)
			root = &m
		}
	} else {
		ds = ds.Where(goqu.C("thread_root_id").IsNull())
	}
	if q.After != "" {
		ds = ds.Where(goqu.C("id").Gt(q.After))
	}
	if q.Before != "" {
		ds = ds.Where(goqu.C("id").Lt(q.Before))
	}
	// The newest page is the default; after= pages forward from a cursor.
	descending := q.After == ""
	if descending {
		ds = ds.Order(goqu.C("id").Desc())
	} else {
		ds = ds.Order(goqu.C("id").Asc())
	}
	var rows []channelMessageRow
	if err := ds.Limit(uint(limit)).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channel messages: %w", err)
	}
	out := make([]service.ChannelMessage, 0, len(rows))
	for _, row := range rows {
		out = append(out, channelMessageRecord(row))
	}
	if descending {
		for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
			out[i], out[j] = out[j], out[i]
		}
	}
	if root != nil {
		out = append([]service.ChannelMessage{*root}, out...)
	}
	return out, nil
}

func (p *Postgres) ListChannelAgentReplies(ctx context.Context, channelID string, rootIDs []string, perRoot int) (map[string][]service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	out := map[string][]service.ChannelMessage{}
	if len(rootIDs) == 0 || perRoot <= 0 {
		return out, nil
	}
	if len(rootIDs) > service.ChannelPageLimit {
		rootIDs = rootIDs[:service.ChannelPageLimit]
	}
	inner := p.goqu.From(p.tableChannelMessages()).
		Select(append(append([]any{}, channelMessageColumns...), goqu.L("ROW_NUMBER() OVER (PARTITION BY thread_root_id ORDER BY id DESC)").As("rn"))...).
		Where(
			goqu.C("channel_id").Eq(channelID), goqu.C("thread_root_id").In(rootIDs),
			goqu.C("author_kind").Eq(service.ChannelMemberAgent), goqu.C("status").Eq(service.ChannelMessagePosted),
			goqu.C("deleted_at").IsNull(),
		)
	var rows []channelMessageRow
	if err := p.goqu.From(inner.As("t")).Select(channelMessageColumns...).Where(goqu.C("rn").Lte(perRoot)).
		Order(goqu.C("id").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list channel agent replies: %w", err)
	}
	for _, row := range rows {
		m := channelMessageRecord(row)
		out[m.ThreadRootID] = append(out[m.ThreadRootID], m)
	}
	return out, nil
}

func (p *Postgres) GetChannelMessage(ctx context.Context, channelID, messageID string) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.visibleChannelForRead(ctx, a, channelID); err != nil {
		return nil, err
	}
	var row channelMessageRow
	found, err := p.goqu.From(p.tableChannelMessages()).Select(channelMessageColumns...).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get channel message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	msg := channelMessageRecord(row)
	return &msg, nil
}

// insertChannelMessage writes a message in a locked channel: it validates
// the thread root, bumps the root's reply counters and the channel's
// activity time, and notifies subscribers in the same transaction.
func (p *Postgres) insertChannelMessage(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	if len(msg.Content) > service.ChannelMessageMaxBytes {
		return nil, service.ChannelInvalid("message is too long")
	}
	var root any
	if msg.ThreadRootID != "" {
		var parent channelMessageRow
		found, err := tx.From(p.tableChannelMessages()).Select(channelMessageColumns...).
			Where(goqu.Ex{"id": msg.ThreadRootID, "channel_id": msg.ChannelID}).ForUpdate(exp.Wait).ScanStructContext(ctx, &parent)
		if err != nil {
			return nil, fmt.Errorf("read thread root: %w", err)
		}
		if !found {
			return nil, service.ErrChannelMessageGone
		}
		if parent.ThreadRootID.Valid {
			return nil, service.ChannelInvalid("replies are one level deep; reply to the thread's first message")
		}
		if parent.DeletedAt.Valid {
			return nil, service.ChannelInvalid("cannot reply to a deleted message")
		}
		root = msg.ThreadRootID
	}
	mentions := msg.Mentions
	if mentions == nil {
		mentions = []service.ChannelRef{}
	}
	encoded, err := json.Marshal(mentions)
	if err != nil {
		return nil, err
	}
	status := msg.Status
	if status == "" {
		status = service.ChannelMessagePosted
	}
	record := goqu.Record{
		"id": ulid.Make().String(), "channel_id": msg.ChannelID, "workspace_id": a.WorkspaceID,
		"thread_root_id": root, "author_kind": msg.AuthorKind, "author_id": msg.AuthorID,
		"content": msg.Content, "mentions": string(encoded), "status": status,
		"run_by_user_id": msg.RunByUserID, "trace_id": msg.TraceID, "hop": msg.Hop,
	}
	if status == service.ChannelMessageRun {
		record["run_heartbeat_at"] = goqu.L("clock_timestamp()")
	}
	var row channelMessageRow
	if _, err := tx.Insert(p.tableChannelMessages()).Rows(record).Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("post channel message: %w", err)
	}
	if root != nil {
		if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{
			"reply_count": goqu.L("reply_count + 1"), "last_reply_at": goqu.L("clock_timestamp()"),
		}).Where(goqu.Ex{"id": msg.ThreadRootID}).Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("update thread root: %w", err)
		}
	}
	if _, err := tx.Update(p.tableChannels()).Set(goqu.Record{"updated_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": msg.ChannelID}).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("touch channel: %w", err)
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{
		Type: service.ChannelEventMessageCreated, WorkspaceID: a.WorkspaceID, ChannelID: msg.ChannelID,
		MessageID: row.ID, ThreadID: msg.ThreadRootID,
	}); err != nil {
		return nil, err
	}
	out := channelMessageRecord(row)
	return &out, nil
}

// validMentions keeps only mentions of current members, so a stored message
// never claims to address somebody who could not read it.
func validMentions(mentions, members []service.ChannelRef) []service.ChannelRef {
	in := map[service.ChannelRef]bool{}
	for _, m := range members {
		in[m] = true
	}
	out := []service.ChannelRef{}
	seen := map[service.ChannelRef]bool{}
	for _, m := range mentions {
		if in[m] && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func (p *Postgres) PostChannelMessage(ctx context.Context, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	msg.Content = strings.TrimRight(msg.Content, " \t\r\n")
	files := msg.Attachments[:0:0]
	for _, f := range msg.Attachments {
		if f.ID != "" {
			files = append(files, f)
		}
	}
	msg.Attachments = files
	if strings.TrimSpace(msg.Content) == "" && len(msg.Attachments) == 0 {
		return nil, service.ChannelInvalid("message is empty")
	}
	if len(msg.Attachments) > service.ChannelFilesPerMessage {
		return nil, service.ChannelInvalid("attach at most %d files per message", service.ChannelFilesPerMessage)
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin post channel message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, msg.ChannelID)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	if !state.member {
		// Posting in a public channel joins it, as speaking in a room does.
		if state.row.Kind != service.ChannelPublic {
			return nil, service.ErrChannelNotFound
		}
		if err := p.insertChannelMembers(ctx, tx, a, msg.ChannelID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: a.UserID}}, ""); err != nil {
			return nil, err
		}
		if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: msg.ChannelID, MemberKind: service.ChannelMemberUser, MemberID: a.UserID}); err != nil {
			return nil, err
		}
	}
	members, err := p.channelMemberRefs(ctx, tx, msg.ChannelID)
	if err != nil {
		return nil, err
	}
	mentions := validMentions(msg.Mentions, members)
	// A direct message with exactly one agent is a conversation with it:
	// every message addresses the agent, so nobody has to type @name.
	if state.row.Kind == service.ChannelDM {
		var agents []service.ChannelRef
		for _, m := range members {
			if m.Kind == service.ChannelMemberAgent {
				agents = append(agents, m)
			}
		}
		if len(agents) == 1 && len(members) == 2 && len(mentions) == 0 {
			mentions = agents
		}
	}
	out, err := p.insertChannelMessage(ctx, tx, a, service.ChannelMessage{
		ChannelID: msg.ChannelID, ThreadRootID: msg.ThreadRootID,
		AuthorKind: service.ChannelMemberUser, AuthorID: a.UserID,
		Content: msg.Content, Mentions: mentions,
	})
	if err != nil {
		return nil, err
	}
	if len(msg.Attachments) > 0 {
		if out.Attachments, err = p.attachChannelFiles(ctx, tx, a, msg.ChannelID, out.ID, msg.Attachments); err != nil {
			return nil, err
		}
	}
	// The author has read their own message.
	if _, err := tx.Update(p.tableChannelMembers()).Set(goqu.Record{"last_read_message_id": out.ID}).Where(
		goqu.Ex{"channel_id": msg.ChannelID, "member_kind": service.ChannelMemberUser, "member_id": a.UserID},
	).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("advance read position: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit post channel message: %w", err)
	}
	return out, nil
}

func (p *Postgres) EditChannelMessage(ctx context.Context, channelID, messageID, content string) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	content = strings.TrimRight(content, " \t\r\n")
	if strings.TrimSpace(content) == "" {
		return nil, service.ChannelInvalid("message is empty")
	}
	if len(content) > service.ChannelMessageMaxBytes {
		return nil, service.ChannelInvalid("message is too long")
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin edit channel message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	var row channelMessageRow
	found, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"content": content, "edited_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID, "author_kind": service.ChannelMemberUser, "author_id": a.UserID}, goqu.C("deleted_at").IsNull()).
		Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("edit channel message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, ThreadID: row.ThreadRootID.String}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit edit channel message: %w", err)
	}
	msg := channelMessageRecord(row)
	return &msg, nil
}

// DeleteChannelMessage blanks a message but keeps its row, so thread
// structure and read positions stay valid. Authors delete their own; channel
// owners and workspace administrators may delete any.
func (p *Postgres) DeleteChannelMessage(ctx context.Context, channelID, messageID string) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete channel message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return err
	}
	// A passed answer is already hidden and already left its thread's count.
	where := []exp.Expression{goqu.Ex{"id": messageID, "channel_id": channelID}, goqu.C("deleted_at").IsNull(), goqu.C("status").Neq(service.ChannelMessagePassed)}
	if !state.member || !channelManager(a, state) {
		// Authors may also delete an agent answer they started.
		where = append(where, goqu.Or(
			goqu.Ex{"author_kind": service.ChannelMemberUser, "author_id": a.UserID},
			goqu.Ex{"author_kind": service.ChannelMemberAgent, "run_by_user_id": a.UserID},
		))
	}
	var thread sql.NullString
	// Everything the message carried goes; a running answer becomes failed so
	// its run cannot finish it back to life.
	found, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{
		"content": "", "mentions": "[]", "attachments": "[]", "reactions": "[]", "referenced": "[]",
		"routing": "{}", "approval": nil, "error": "",
		"status":     goqu.L("CASE WHEN status = ? THEN ? ELSE status END", service.ChannelMessageRun, service.ChannelMessageFailed),
		"deleted_at": goqu.L("clock_timestamp()"),
	}).Where(where...).Returning("thread_root_id").Executor().ScanValContext(ctx, &thread)
	if err != nil {
		return fmt.Errorf("delete channel message: %w", err)
	}
	if !found {
		return service.ErrChannelMessageGone
	}
	if _, err := tx.Delete(p.workspaceTable("channel_reactions")).Where(goqu.Ex{"message_id": messageID}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("delete message reactions: %w", err)
	}
	if _, err := tx.Update(p.workspaceTable("channel_approvals")).Set(goqu.Record{"status": service.ChannelApprovalCancelled}).
		Where(goqu.Ex{"message_id": messageID, "status": service.ChannelApprovalPending}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("cancel message approvals: %w", err)
	}
	if thread.Valid {
		if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"reply_count": goqu.L("GREATEST(reply_count - 1, 0)")}).
			Where(goqu.Ex{"id": thread.String}).Executor().ExecContext(ctx); err != nil {
			return fmt.Errorf("update thread root: %w", err)
		}
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageDeleted, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, ThreadID: thread.String}); err != nil {
		return err
	}
	return tx.Commit()
}

// ─── Agent runs ───

func (p *Postgres) StartChannelAgentMessage(ctx context.Context, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin channel agent message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, msg.ChannelID)
	if err != nil {
		return nil, err
	}
	if !state.member || state.row.ArchivedAt.Valid {
		return nil, service.ErrAccessDenied
	}
	n, err := tx.From(p.tableChannelMembers()).Where(goqu.Ex{"channel_id": msg.ChannelID, "member_kind": service.ChannelMemberAgent, "member_id": msg.AuthorID}).CountContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("check agent membership: %w", err)
	}
	if n == 0 {
		return nil, service.ChannelInvalid("agent is not a member of this channel")
	}
	return p.commitAgentMessage(ctx, tx, a, service.ChannelMessage{
		ChannelID: msg.ChannelID, ThreadRootID: msg.ThreadRootID,
		AuthorKind: service.ChannelMemberAgent, AuthorID: msg.AuthorID,
		Status: service.ChannelMessageRun, RunByUserID: a.UserID, TraceID: msg.TraceID, Hop: msg.Hop,
	})
}

func (p *Postgres) commitAgentMessage(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, msg service.ChannelMessage) (*service.ChannelMessage, error) {
	out, err := p.insertChannelMessage(ctx, tx, a, msg)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit channel agent message: %w", err)
	}
	return out, nil
}

// FinishChannelAgentMessage completes a running answer. It is reachable only
// for messages the caller started and that are still running, so a stopped
// or swept run cannot be overwritten by a late result.
func (p *Postgres) FinishChannelAgentMessage(ctx context.Context, messageID, content, status, errText, traceID string, mentions, consulted []service.ChannelRef) (*service.ChannelMessage, error) {
	if status != service.ChannelMessagePosted && status != service.ChannelMessageFailed && status != service.ChannelMessagePassed {
		return nil, service.ChannelInvalid("invalid status")
	}
	content = truncateUTF8(content, service.ChannelMessageMaxBytes-3)
	errText = truncateUTF8(errText, 2000)
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin finish channel agent message: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var current channelMessageRow
	found, err := tx.From(p.tableChannelMessages()).Select(channelMessageColumns...).
		Where(goqu.Ex{"id": messageID, "status": service.ChannelMessageRun}, goqu.C("deleted_at").IsNull()).ForUpdate(exp.Wait).ScanStructContext(ctx, &current)
	if err != nil {
		return nil, fmt.Errorf("read channel agent message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	// An answer may only address current members, and never its own author.
	members, err := p.channelMemberRefs(ctx, tx, current.ChannelID)
	if err != nil {
		return nil, err
	}
	kept := validMentions(mentions, members)
	out := kept[:0]
	for _, m := range kept {
		if m.Kind != service.ChannelMemberAgent || m.ID != current.AuthorID {
			out = append(out, m)
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	asked := validMentions(consulted, members)
	if asked == nil {
		asked = []service.ChannelRef{}
	}
	askedJSON, err := json.Marshal(asked)
	if err != nil {
		return nil, err
	}
	set := goqu.Record{
		"content": content, "status": status, "error": errText, "trace_id": traceID, "run_heartbeat_at": nil, "mentions": string(encoded),
		"referenced": string(askedJSON),
	}
	var row channelMessageRow
	if _, err := tx.Update(p.tableChannelMessages()).Set(set).Where(goqu.Ex{"id": messageID}).
		Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("finish channel agent message: %w", err)
	}
	// A passed answer leaves no reply in its thread.
	if status == service.ChannelMessagePassed && row.ThreadRootID.Valid {
		if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"reply_count": goqu.L("GREATEST(reply_count - 1, 0)")}).
			Where(goqu.Ex{"id": row.ThreadRootID.String}).Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("update thread root: %w", err)
		}
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: row.WorkspaceID, ChannelID: row.ChannelID, MessageID: row.ID, ThreadID: row.ThreadRootID.String}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit finish channel agent message: %w", err)
	}
	msg := channelMessageRecord(row)
	return &msg, nil
}

func (p *Postgres) HeartbeatChannelAgentMessages(ctx context.Context, messageIDs []string) error {
	if len(messageIDs) == 0 {
		return nil
	}
	if _, err := p.goqu.Update(p.tableChannelMessages()).Set(goqu.Record{"run_heartbeat_at": goqu.L("clock_timestamp()")}).
		Where(goqu.C("id").In(messageIDs), goqu.C("status").Eq(service.ChannelMessageRun)).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("heartbeat channel runs: %w", err)
	}
	return nil
}

func (p *Postgres) FailStaleChannelRuns(ctx context.Context, olderThanSeconds int) (int, error) {
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin channel run sweep: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var rows []channelMessageRow
	if err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{
		"status": service.ChannelMessageFailed, "error": "The run was interrupted (server restart or lost worker).", "run_heartbeat_at": nil,
	}).Where(
		goqu.C("status").Eq(service.ChannelMessageRun),
		goqu.L("run_heartbeat_at < clock_timestamp() - make_interval(secs => ?)", olderThanSeconds),
	).Returning(channelMessageColumns...).Executor().ScanStructsContext(ctx, &rows); err != nil {
		return 0, fmt.Errorf("sweep channel runs: %w", err)
	}
	for _, row := range rows {
		if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: row.WorkspaceID, ChannelID: row.ChannelID, MessageID: row.ID, ThreadID: row.ThreadRootID.String}); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit channel run sweep: %w", err)
	}
	return len(rows), nil
}

func (p *Postgres) NotifyChannelEvent(ctx context.Context, ev service.ChannelEvent) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if _, err := p.db.ExecContext(ctx, "SELECT pg_notify($1, $2)", service.ChannelNotifyChannelName, string(payload)); err != nil {
		return fmt.Errorf("notify channel event: %w", err)
	}
	return nil
}

// SetChannelAgentAutoReply turns routing to an agent member on or off.
func (p *Postgres) SetChannelAgentAutoReply(ctx context.Context, channelID, agentID string, on bool) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set auto reply: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return err
	}
	if !state.member || !channelManager(a, state) {
		return service.ErrAccessDenied
	}
	result, err := tx.Update(p.tableChannelMembers()).Set(goqu.Record{"auto_reply": on}).
		Where(goqu.Ex{"channel_id": channelID, "member_kind": service.ChannelMemberAgent, "member_id": agentID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("set auto reply: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return service.ErrChannelNotFound
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MemberKind: service.ChannelMemberAgent, MemberID: agentID}); err != nil {
		return err
	}
	return tx.Commit()
}

// SetChannelMessageRouting records who answers the caller's own message.
func (p *Postgres) SetChannelMessageRouting(ctx context.Context, channelID, messageID string, routing service.ChannelRouting, referenced []service.ChannelRef) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	if routing.Picked == nil {
		routing.Picked = []service.ChannelRef{}
	}
	if referenced == nil {
		referenced = []service.ChannelRef{}
	}
	routing.Reason = truncateUTF8(routing.Reason, 500)
	encodedRouting, err := json.Marshal(routing)
	if err != nil {
		return err
	}
	encodedRefs, err := json.Marshal(referenced)
	if err != nil {
		return err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin set message routing: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var thread sql.NullString
	found, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"routing": string(encodedRouting), "referenced": string(encodedRefs)}).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID, "workspace_id": a.WorkspaceID, "author_kind": service.ChannelMemberUser, "author_id": a.UserID}).
		Returning("thread_root_id").Executor().ScanValContext(ctx, &thread)
	if err != nil {
		return fmt.Errorf("set message routing: %w", err)
	}
	if !found {
		return service.ErrChannelMessageGone
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMessageUpdated, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, ThreadID: thread.String}); err != nil {
		return err
	}
	return tx.Commit()
}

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
