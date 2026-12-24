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
	Role         sql.NullString `db:"role"`
	LastReadID   sql.NullString `db:"last_read_message_id"`
	Unread       int            `db:"unread"`
	ThreadUnread int            `db:"thread_unread"`
	Notify       sql.NullString `db:"notify"`
	MemberCount  int            `db:"member_count"`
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
	"reply_count", "last_reply_at", "created_at", "edited_at", "deleted_at", "pinned_at", "pinned_by", "steps", "via",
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
	PinnedAt     sql.NullTime   `db:"pinned_at"`
	PinnedBy     string         `db:"pinned_by"`
	Steps        string         `db:"steps"`
	Via          string         `db:"via"`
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
		PinnedAt: formatNullTime(row.PinnedAt), PinnedBy: row.PinnedBy,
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
	if row.Steps != "" && row.Steps != "[]" {
		_ = json.Unmarshal([]byte(row.Steps), &msg.Steps)
	}
	if row.Via != "" && row.Via != "{}" {
		var via service.ChannelVia
		if json.Unmarshal([]byte(row.Via), &via) == nil && via.Kind != "" {
			msg.Via = &via
		}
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
		p.channelCountsUnread("msg", a.UserID),
		goqu.I("msg.id").Gt(goqu.I("me.last_read_message_id")),
	)
	threads := p.goqu.From(p.tableChannelThreadState().As("ts")).Select(goqu.COUNT("*")).Where(
		goqu.I("ts.channel_id").Eq(goqu.I("c.id")), goqu.I("ts.user_id").Eq(a.UserID), goqu.I("ts.following").IsTrue(),
		goqu.L("(?) > 0", p.threadUnreadCount(a.UserID)),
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
			goqu.I("me.notify").As("notify"),
			goqu.L("CASE WHEN me.member_id IS NULL THEN 0 ELSE (?) END", unread).As("unread"),
			goqu.L("CASE WHEN me.member_id IS NULL THEN 0 ELSE (?) END", threads).As("thread_unread"),
			goqu.L("(?)", members).As("member_count"),
		)...)
}

func channelListRecord(row channelListRow) service.Channel {
	ch := channelRecord(row.channelRow)
	ch.IsMember = row.Role.Valid
	ch.Role = row.Role.String
	ch.LastReadID = row.LastReadID.String
	ch.Unread, ch.ThreadUnread, ch.Notify = row.Unread, row.ThreadUnread, row.Notify.String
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
		return nil, service.ChannelForbidden("only members can change this channel")
	}
	set := goqu.Record{"updated_at": goqu.L("clock_timestamp()")}
	if name != nil {
		if state.row.Kind == service.ChannelDM {
			return nil, service.ChannelInvalid("direct messages have no name")
		}
		if !channelManager(a, state) {
			return nil, service.ChannelForbidden("only channel owners can rename this channel")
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
		return nil, service.ChannelForbidden("only channel owners can archive this channel")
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
