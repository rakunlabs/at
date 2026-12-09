package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

const playgroundBranchPreviewRunes = 160

var playgroundMessageCopyColumns = []any{"id", "sequence", "role", "provider_key", "model", "data", "client_id", "created_at"}

// archivePlaygroundTail moves the active messages at or after from into a new
// branch, and the branches that started inside that tail under it. It runs in
// the caller's transaction, which holds the conversation lock.
func (p *Postgres) archivePlaygroundTail(ctx context.Context, tx *goqu.TxDatabase, conversationID string, from int64) error {
	var first struct {
		Count     int          `db:"count"`
		StartedAt sql.NullTime `db:"started_at"`
	}
	if _, err := tx.From(p.tablePlaygroundMessages).
		Select(
			goqu.COUNT("*").As("count"),
			goqu.L("(ARRAY_AGG(created_at ORDER BY sequence))[1]").As("started_at"),
		).
		Where(goqu.Ex{"conversation_id": conversationID}, goqu.I("sequence").Gte(from)).
		ScanStructContext(ctx, &first); err != nil {
		return fmt.Errorf("read playground tail: %w", err)
	}
	if first.Count == 0 {
		return nil
	}

	branchID := ulid.Make().String()
	if _, err := tx.Insert(p.tablePlaygroundBranches).Rows(goqu.Record{
		"id":              branchID,
		"conversation_id": conversationID,
		"from_sequence":   from,
		"message_count":   first.Count,
		"started_at":      first.StartedAt.Time,
	}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("create playground branch: %w", err)
	}
	selectCols := append([]any{goqu.V(branchID)}, playgroundMessageCopyColumns...)
	if _, err := tx.Insert(p.tablePlaygroundBranchMessages).
		Cols(append([]any{"branch_id"}, playgroundMessageCopyColumns...)...).
		FromQuery(goqu.From(p.tablePlaygroundMessages).Select(selectCols...).
			Where(goqu.Ex{"conversation_id": conversationID}, goqu.I("sequence").Gte(from))).
		Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("archive playground messages: %w", err)
	}
	if _, err := tx.Delete(p.tablePlaygroundMessages).
		Where(goqu.Ex{"conversation_id": conversationID}, goqu.I("sequence").Gte(from)).
		Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("remove archived playground messages: %w", err)
	}
	// Branches that started inside the tail belong to it now. Branches at
	// `from` itself are its siblings and stay on the active path.
	if _, err := tx.Update(p.tablePlaygroundBranches).Set(goqu.Record{"parent_branch_id": branchID}).
		Where(goqu.Ex{"conversation_id": conversationID, "parent_branch_id": nil}, goqu.I("from_sequence").Gt(from), goqu.I("id").Neq(branchID)).
		Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("re-parent playground branches: %w", err)
	}

	var total int
	if _, err := tx.From(p.tablePlaygroundBranches).Select(goqu.COUNT("*")).Where(goqu.Ex{"conversation_id": conversationID}).ScanValContext(ctx, &total); err != nil {
		return fmt.Errorf("count playground branches: %w", err)
	}
	if excess := total - service.PlaygroundBranchesMax; excess > 0 {
		oldest := goqu.From(p.tablePlaygroundBranches).Select("id").
			Where(goqu.Ex{"conversation_id": conversationID}, goqu.I("id").Neq(branchID)).
			Order(goqu.I("created_at").Asc(), goqu.I("id").Asc()).Limit(uint(excess))
		if _, err := tx.Delete(p.tablePlaygroundBranches).Where(goqu.I("id").In(oldest)).Executor().ExecContext(ctx); err != nil {
			return fmt.Errorf("drop old playground branches: %w", err)
		}
	}
	return nil
}

func (p *Postgres) touchPlaygroundConversation(ctx context.Context, tx *goqu.TxDatabase, owner, id string) error {
	if _, err := tx.Update(p.tablePlaygroundChats).Set(goqu.Record{"updated_at": goqu.L("clock_timestamp()")}).Where(goqu.Ex{"id": id, "owner_user_id": owner}).Executor().ExecContext(ctx); err != nil {
		return fmt.Errorf("touch playground conversation: %w", err)
	}
	return nil
}

func (p *Postgres) ArchivePlaygroundMessages(ctx context.Context, owner, id string, fromSequence int64) error {
	if fromSequence < 1 {
		return fmt.Errorf("from_sequence must be positive: %w", service.ErrPlaygroundConflict)
	}
	return p.playgroundLocked(ctx, owner, id, func(tx *goqu.TxDatabase, _ *playgroundConversationRow) error {
		if err := p.checkPlaygroundRunWrite(ctx, tx, id); err != nil {
			return err
		}
		if err := p.archivePlaygroundTail(ctx, tx, id, fromSequence); err != nil {
			return err
		}
		return p.touchPlaygroundConversation(ctx, tx, owner, id)
	})
}

func (p *Postgres) ListPlaygroundBranches(ctx context.Context, owner, id string) ([]service.PlaygroundBranch, error) {
	if owner == "" || id == "" {
		return nil, service.ErrPlaygroundNotFound
	}
	if _, err := p.GetPlaygroundConversation(ctx, owner, id); err != nil {
		return nil, err
	}
	var rows []struct {
		ID           string    `db:"id"`
		FromSequence int64     `db:"from_sequence"`
		MessageCount int       `db:"message_count"`
		StartedAt    time.Time `db:"started_at"`
		Role         string    `db:"role"`
		Data         string    `db:"data"`
	}
	if err := p.goqu.From(p.tablePlaygroundBranches.As("b")).
		Join(p.tablePlaygroundBranchMessages.As("m"), goqu.On(goqu.I("m.branch_id").Eq(goqu.I("b.id")), goqu.I("m.sequence").Eq(goqu.I("b.from_sequence")))).
		Select("b.id", "b.from_sequence", "b.message_count", "b.started_at", "m.role", goqu.L("m.data::text").As("data")).
		Where(goqu.Ex{"b.conversation_id": id, "b.parent_branch_id": nil}).
		Order(goqu.I("b.from_sequence").Asc(), goqu.I("b.started_at").Asc(), goqu.I("b.id").Asc()).
		ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list playground branches: %w", err)
	}
	out := make([]service.PlaygroundBranch, 0, len(rows))
	for _, row := range rows {
		data, err := playgroundDecode(row.Data)
		if err != nil {
			return nil, fmt.Errorf("decode playground branch message: %w", err)
		}
		out = append(out, service.PlaygroundBranch{
			ID:           row.ID,
			FromSequence: row.FromSequence,
			MessageCount: row.MessageCount,
			StartedAt:    row.StartedAt.UTC().Format(time.RFC3339Nano),
			Role:         row.Role,
			Preview:      playgroundBranchPreview(data),
		})
	}
	return out, nil
}

func (p *Postgres) ActivatePlaygroundBranch(ctx context.Context, owner, id, branchID string) error {
	if branchID == "" {
		return service.ErrPlaygroundNotFound
	}
	return p.playgroundLocked(ctx, owner, id, func(tx *goqu.TxDatabase, _ *playgroundConversationRow) error {
		var branch struct {
			FromSequence int64 `db:"from_sequence"`
		}
		found, err := tx.From(p.tablePlaygroundBranches).Select("from_sequence").
			Where(goqu.Ex{"id": branchID, "conversation_id": id, "parent_branch_id": nil}).
			ScanStructContext(ctx, &branch)
		if err != nil {
			return fmt.Errorf("read playground branch: %w", err)
		}
		if !found {
			return service.ErrPlaygroundNotFound
		}
		if err := p.checkPlaygroundRunWrite(ctx, tx, id); err != nil {
			return err
		}
		if err := p.archivePlaygroundTail(ctx, tx, id, branch.FromSequence); err != nil {
			return err
		}
		// Restoring keeps sequences gapless only if the active path reaches
		// exactly to the branch point.
		var last int64
		if _, err := tx.From(p.tablePlaygroundMessages).Select(goqu.L("COALESCE(MAX(sequence), 0)")).Where(goqu.Ex{"conversation_id": id}).ScanValContext(ctx, &last); err != nil {
			return fmt.Errorf("read playground sequence: %w", err)
		}
		if last != branch.FromSequence-1 {
			return fmt.Errorf("branch starts at %d but the transcript ends at %d: %w", branch.FromSequence, last, service.ErrPlaygroundConflict)
		}
		if _, err := tx.Insert(p.tablePlaygroundMessages).
			Cols(append([]any{"conversation_id"}, playgroundMessageCopyColumns...)...).
			FromQuery(goqu.From(p.tablePlaygroundBranchMessages).Select(append([]any{goqu.V(id)}, playgroundMessageCopyColumns...)...).
				Where(goqu.Ex{"branch_id": branchID})).
			Executor().ExecContext(ctx); err != nil {
			return fmt.Errorf("restore playground branch: %w", err)
		}
		if _, err := tx.Update(p.tablePlaygroundBranches).Set(goqu.Record{"parent_branch_id": nil}).
			Where(goqu.Ex{"parent_branch_id": branchID}).Executor().ExecContext(ctx); err != nil {
			return fmt.Errorf("restore nested playground branches: %w", err)
		}
		if _, err := tx.Delete(p.tablePlaygroundBranches).Where(goqu.Ex{"id": branchID}).Executor().ExecContext(ctx); err != nil {
			return fmt.Errorf("remove restored playground branch: %w", err)
		}
		return p.touchPlaygroundConversation(ctx, tx, owner, id)
	})
}

// playgroundBranchPreview is the first text of a stored message, on one line.
func playgroundBranchPreview(data map[string]any) string {
	var text string
	switch content := data["content"].(type) {
	case string:
		text = content
	case []any:
		var parts []string
		for _, part := range content {
			if m, ok := part.(map[string]any); ok && m["type"] == "text" {
				if s, ok := m["text"].(string); ok {
					parts = append(parts, s)
				}
			}
		}
		text = strings.Join(parts, " ")
	}
	if text == "" {
		if calls, ok := data["tool_calls"].([]any); ok && len(calls) > 0 {
			text = fmt.Sprintf("[%d tool call(s)]", len(calls))
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > playgroundBranchPreviewRunes {
		text = string([]rune(text)[:playgroundBranchPreviewRunes-1]) + "…"
	}
	return text
}
