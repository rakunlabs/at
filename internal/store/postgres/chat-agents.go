package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChatAgentStorer = (*Postgres)(nil)

const (
	// chatAgentInboxLimit is how many undelivered messages one conversation
	// may hold; chatAgentSendLimit is how many one conversation may send in
	// chatAgentSendWindow. Together they stop two agents from talking to each
	// other forever without the person.
	chatAgentInboxLimit = 20
	chatAgentSendLimit  = 30
	chatAgentSendWindow = "10 minutes"
)

// GetPlaygroundActivity reports the owner's running and unread conversations
// and their agent inboxes. It reads only conversations with a run or a
// message, so it stays cheap for long histories.
func (p *Postgres) GetPlaygroundActivity(ctx context.Context, owner string) (*service.PlaygroundActivity, error) {
	out := &service.PlaygroundActivity{Running: []string{}, Unread: []string{}, Inbox: map[string]int{}}
	if owner == "" {
		return out, service.ErrPlaygroundNotFound
	}
	var rows []struct {
		ID      string `db:"id"`
		Running bool   `db:"running"`
		Unread  bool   `db:"unread"`
	}
	err := p.goqu.From(p.tablePlaygroundChats).Select(
		"id",
		goqu.L("(active_run_id <> '' AND active_run_heartbeat_at >= ?)", playgroundRunStale).As("running"),
		goqu.L("(last_run_finished_at IS NOT NULL AND (last_seen_at IS NULL OR last_seen_at < last_run_finished_at))").As("unread"),
	).Where(goqu.Ex{"owner_user_id": owner}, goqu.Or(
		goqu.L("active_run_id <> '' AND active_run_heartbeat_at >= ?", playgroundRunStale),
		goqu.L("last_run_finished_at IS NOT NULL AND (last_seen_at IS NULL OR last_seen_at < last_run_finished_at)"),
	)).Limit(500).ScanStructsContext(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("read playground activity: %w", err)
	}
	for _, row := range rows {
		if row.Running {
			out.Running = append(out.Running, row.ID)
		} else if row.Unread {
			out.Unread = append(out.Unread, row.ID)
		}
	}
	var inbox []struct {
		To    string `db:"to_conversation_id"`
		Count int    `db:"count"`
	}
	err = p.goqu.From(p.tableChatAgentMessages).Select("to_conversation_id", goqu.COUNT("*").As("count")).
		Where(goqu.Ex{"owner_user_id": owner, "delivered_at": nil}).GroupBy("to_conversation_id").ScanStructsContext(ctx, &inbox)
	if err != nil {
		return nil, fmt.Errorf("read agent inbox: %w", err)
	}
	for _, row := range inbox {
		out.Inbox[row.To] = row.Count
	}
	return out, nil
}

// MarkPlaygroundSeen records that the person opened the conversation. It
// does not touch updated_at: opening is not an edit.
func (p *Postgres) MarkPlaygroundSeen(ctx context.Context, owner, id string) error {
	if owner == "" || id == "" {
		return service.ErrPlaygroundNotFound
	}
	result, err := p.goqu.Update(p.tablePlaygroundChats).Set(goqu.Record{"last_seen_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": id, "owner_user_id": owner}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("mark playground seen: %w", err)
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		return service.ErrPlaygroundNotFound
	}
	return nil
}

// ListChatAgentPeers finds the owner's conversations with the Developer Space
// tools on and the given project selected.
func (p *Postgres) ListChatAgentPeers(ctx context.Context, owner, project string, limit uint) ([]service.ChatAgentPeer, error) {
	out := []service.ChatAgentPeer{}
	if owner == "" {
		return out, service.ErrPlaygroundNotFound
	}
	if limit == 0 || limit > 50 {
		limit = 50
	}
	var rows []struct {
		ID        string    `db:"id"`
		Title     string    `db:"title"`
		Running   bool      `db:"running"`
		UpdatedAt time.Time `db:"updated_at"`
	}
	err := p.goqu.From(p.tablePlaygroundChats).Select(
		"id", "title", "updated_at",
		goqu.L("(active_run_id <> '' AND active_run_heartbeat_at >= ?)", playgroundRunStale).As("running"),
	).Where(
		goqu.Ex{"owner_user_id": owner},
		goqu.L("config->>'developer_tools' = 'true'"),
		goqu.L("COALESCE(config->>'developer_project', '') = ?", project),
	).Order(goqu.I("updated_at").Desc(), goqu.I("id").Desc()).Limit(limit).ScanStructsContext(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("list agent peers: %w", err)
	}
	for _, row := range rows {
		out = append(out, service.ChatAgentPeer{ID: row.ID, Title: row.Title, Running: row.Running, UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339)})
	}
	return out, nil
}

func (p *Postgres) SendChatAgentMessage(ctx context.Context, owner, from, to, body string) (*service.ChatAgentMessage, error) {
	body = strings.TrimSpace(body)
	if owner == "" || from == "" || to == "" {
		return nil, service.ErrPlaygroundNotFound
	}
	if from == to {
		return nil, fmt.Errorf("a conversation cannot message itself: %w", service.ErrPlaygroundConflict)
	}
	if body == "" || len(body) > service.ChatAgentMessageMaxBytes {
		return nil, fmt.Errorf("message must be 1 to %d bytes: %w", service.ChatAgentMessageMaxBytes, service.ErrPlaygroundConflict)
	}
	tx, err := p.goqu.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin agent message: %w", err)
	}
	var out *service.ChatAgentMessage
	err = tx.Wrap(func() error {
		// Lock the recipient so concurrent senders see each other's counts.
		var titles []struct {
			ID    string `db:"id"`
			Title string `db:"title"`
		}
		if err := tx.From(p.tablePlaygroundChats).Select("id", "title").
			Where(goqu.Ex{"owner_user_id": owner, "id": []string{from, to}}).
			Order(goqu.I("id").Asc()).ForUpdate(goqu.Wait).ScanStructsContext(ctx, &titles); err != nil {
			return fmt.Errorf("read agent conversations: %w", err)
		}
		fromTitle, found := "", 0
		for _, t := range titles {
			found++
			if t.ID == from {
				fromTitle = t.Title
			}
		}
		if found != 2 {
			return service.ErrPlaygroundNotFound
		}
		var pending int
		if _, err := tx.From(p.tableChatAgentMessages).Select(goqu.COUNT("*")).
			Where(goqu.Ex{"to_conversation_id": to, "delivered_at": nil}).ScanValContext(ctx, &pending); err != nil {
			return fmt.Errorf("count agent inbox: %w", err)
		}
		var recent int
		if _, err := tx.From(p.tableChatAgentMessages).Select(goqu.COUNT("*")).
			Where(goqu.Ex{"from_conversation_id": from}, goqu.L("created_at > clock_timestamp() - interval '"+chatAgentSendWindow+"'")).ScanValContext(ctx, &recent); err != nil {
			return fmt.Errorf("count sent agent messages: %w", err)
		}
		if pending >= chatAgentInboxLimit || recent >= chatAgentSendLimit {
			return service.ErrChatAgentLimit
		}
		var created time.Time
		id := ulid.Make().String()
		if _, err := tx.Insert(p.tableChatAgentMessages).Rows(goqu.Record{
			"id": id, "owner_user_id": owner, "from_conversation_id": from, "from_title": fromTitle,
			"to_conversation_id": to, "body": body, "created_at": goqu.L("clock_timestamp()"),
		}).Returning("created_at").Executor().ScanValContext(ctx, &created); err != nil {
			return fmt.Errorf("store agent message: %w", err)
		}
		out = &service.ChatAgentMessage{ID: id, FromConversationID: from, FromTitle: fromTitle, ToConversationID: to, Body: body, CreatedAt: created.UTC().Format(time.RFC3339)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Postgres) ClaimChatAgentMessages(ctx context.Context, owner, to string, limit uint) ([]service.ChatAgentMessage, error) {
	out := []service.ChatAgentMessage{}
	if owner == "" || to == "" {
		return out, service.ErrPlaygroundNotFound
	}
	if limit == 0 || limit > chatAgentInboxLimit {
		limit = chatAgentInboxLimit
	}
	// One statement: a message is delivered to exactly one claimer even when
	// the page and a background run look at the same time.
	var rows []struct {
		ID        string         `db:"id"`
		From      sql.NullString `db:"from_conversation_id"`
		FromTitle string         `db:"from_title"`
		To        string         `db:"to_conversation_id"`
		Body      string         `db:"body"`
		CreatedAt time.Time      `db:"created_at"`
	}
	pending := p.goqu.From(p.tableChatAgentMessages).Select("id").
		Where(goqu.Ex{"owner_user_id": owner, "to_conversation_id": to, "delivered_at": nil}).
		Order(goqu.I("created_at").Asc(), goqu.I("id").Asc()).Limit(limit).ForUpdate(goqu.SkipLocked)
	err := p.goqu.Update(p.tableChatAgentMessages).Set(goqu.Record{"delivered_at": goqu.L("clock_timestamp()")}).
		Where(goqu.I("id").In(pending)).
		Returning("id", "from_conversation_id", "from_title", "to_conversation_id", "body", "created_at").
		Executor().ScanStructsContext(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("claim agent messages: %w", err)
	}
	for _, row := range rows {
		out = append(out, service.ChatAgentMessage{ID: row.ID, FromConversationID: row.From.String, FromTitle: row.FromTitle, ToConversationID: row.To, Body: row.Body, CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339)})
	}
	sortAgentMessages(out)
	return out, nil
}

// sortAgentMessages orders by creation, then ID: RETURNING has no order.
func sortAgentMessages(items []service.ChatAgentMessage) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && (items[j].CreatedAt < items[j-1].CreatedAt || (items[j].CreatedAt == items[j-1].CreatedAt && items[j].ID < items[j-1].ID)); j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}
