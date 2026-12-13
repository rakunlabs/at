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

// Queued Chats messages: written while a background run answers the
// conversation, taken by the run at its next step or by the run the server
// starts for them when it ended first.

type chatQueuedRow struct {
	ID             string    `db:"id"`
	ConversationID string    `db:"conversation_id"`
	Content        string    `db:"content"`
	CreatedAt      time.Time `db:"created_at"`
}

func (r chatQueuedRow) record() service.ChatQueuedMessage {
	return service.ChatQueuedMessage{ID: r.ID, ConversationID: r.ConversationID, Content: r.Content, CreatedAt: r.CreatedAt.UTC().Format(time.RFC3339Nano)}
}

func (p *Postgres) QueueChatMessage(ctx context.Context, owner, conversationID, content string) (*service.ChatQueuedMessage, error) {
	content = strings.TrimSpace(content)
	if owner == "" || conversationID == "" {
		return nil, service.ErrPlaygroundNotFound
	}
	if content == "" || len(content) > service.ChatQueuedMessageMaxBytes {
		return nil, fmt.Errorf("message must be 1 to %d bytes: %w", service.ChatQueuedMessageMaxBytes, service.ErrPlaygroundConflict)
	}
	tx, err := p.goqu.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin queued message: %w", err)
	}
	var out *service.ChatQueuedMessage
	err = tx.Wrap(func() error {
		// The conversation row lock orders concurrent writers and proves ownership.
		var found string
		ok, err := tx.From(p.tablePlaygroundChats).Select("id").Where(goqu.Ex{"id": conversationID, "owner_user_id": owner}).ForUpdate(goqu.Wait).ScanValContext(ctx, &found)
		if err != nil {
			return fmt.Errorf("read conversation: %w", err)
		}
		if !ok {
			return service.ErrPlaygroundNotFound
		}
		var pending int
		if _, err := tx.From(p.tableChatQueuedMessages).Select(goqu.COUNT("*")).
			Where(goqu.Ex{"conversation_id": conversationID, "delivered_at": nil}).ScanValContext(ctx, &pending); err != nil {
			return fmt.Errorf("count queued messages: %w", err)
		}
		if pending >= service.ChatQueuedMessageLimit {
			return service.ErrChatAgentLimit
		}
		var row chatQueuedRow
		if _, err := tx.Insert(p.tableChatQueuedMessages).Rows(goqu.Record{
			"id": ulid.Make().String(), "owner_user_id": owner, "conversation_id": conversationID,
			"content": content, "created_at": goqu.L("clock_timestamp()"),
		}).Returning("id", "conversation_id", "content", "created_at").Executor().ScanStructContext(ctx, &row); err != nil {
			return fmt.Errorf("store queued message: %w", err)
		}
		record := row.record()
		out = &record
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (p *Postgres) ListChatQueuedMessages(ctx context.Context, owner, conversationID string) ([]service.ChatQueuedMessage, error) {
	out := []service.ChatQueuedMessage{}
	if owner == "" || conversationID == "" {
		return out, service.ErrPlaygroundNotFound
	}
	var rows []chatQueuedRow
	if err := p.goqu.From(p.tableChatQueuedMessages).Select("id", "conversation_id", "content", "created_at").
		Where(goqu.Ex{"owner_user_id": owner, "conversation_id": conversationID, "delivered_at": nil}).
		Order(goqu.I("created_at").Asc(), goqu.I("id").Asc()).Limit(service.ChatQueuedMessageLimit).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list queued messages: %w", err)
	}
	for _, row := range rows {
		out = append(out, row.record())
	}
	return out, nil
}

func (p *Postgres) DeleteChatQueuedMessage(ctx context.Context, owner, conversationID, id string) error {
	if owner == "" || conversationID == "" || id == "" {
		return service.ErrPlaygroundNotFound
	}
	result, err := p.goqu.Delete(p.tableChatQueuedMessages).
		Where(goqu.Ex{"id": id, "owner_user_id": owner, "conversation_id": conversationID, "delivered_at": nil}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("delete queued message: %w", err)
	}
	if n, err := result.RowsAffected(); err == nil && n == 0 {
		// Already taken by the run, or not this owner's.
		return service.ErrPlaygroundNotFound
	}
	return nil
}

func (p *Postgres) ClaimChatQueuedMessages(ctx context.Context, owner, conversationID string) ([]service.ChatQueuedMessage, error) {
	out := []service.ChatQueuedMessage{}
	if owner == "" || conversationID == "" {
		return out, service.ErrPlaygroundNotFound
	}
	pending := p.goqu.From(p.tableChatQueuedMessages).Select("id").
		Where(goqu.Ex{"owner_user_id": owner, "conversation_id": conversationID, "delivered_at": nil}).
		Order(goqu.I("created_at").Asc(), goqu.I("id").Asc()).Limit(service.ChatQueuedMessageLimit).ForUpdate(goqu.SkipLocked)
	var rows []chatQueuedRow
	if err := p.goqu.Update(p.tableChatQueuedMessages).Set(goqu.Record{"delivered_at": goqu.L("clock_timestamp()")}).
		Where(goqu.I("id").In(pending)).
		Returning("id", "conversation_id", "content", "created_at").Executor().ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("claim queued messages: %w", err)
	}
	for _, row := range rows {
		out = append(out, row.record())
	}
	// RETURNING has no order.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && (out[j].CreatedAt < out[j-1].CreatedAt || (out[j].CreatedAt == out[j-1].CreatedAt && out[j].ID < out[j-1].ID)); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out, nil
}
