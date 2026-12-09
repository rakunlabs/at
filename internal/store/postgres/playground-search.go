package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

// playgroundTextExpr is the readable text of a stored message: the content
// string, or the text parts of a content array.
const playgroundTextExpr = `CASE jsonb_typeof(m.data->'content')
	WHEN 'string' THEN m.data->>'content'
	WHEN 'array' THEN COALESCE((SELECT string_agg(p->>'text', ' ') FROM jsonb_array_elements(m.data->'content') AS p WHERE p->>'type' = 'text'), '')
	ELSE '' END`

func playgroundLikePattern(term string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(term) + "%"
}

func (p *Postgres) SearchPlaygroundMessages(ctx context.Context, owner, exclude string, terms []string, limit int) ([]service.PlaygroundSearchHit, error) {
	if owner == "" || len(terms) == 0 {
		return []service.PlaygroundSearchHit{}, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	conditions := []goqu.Expression{
		goqu.I("c.owner_user_id").Eq(owner),
		goqu.I("m.role").In("user", "assistant"),
	}
	if exclude != "" {
		conditions = append(conditions, goqu.I("m.conversation_id").Neq(exclude))
	}
	for _, term := range terms {
		conditions = append(conditions, goqu.L("("+playgroundTextExpr+`) ILIKE ? ESCAPE '\'`, playgroundLikePattern(term)))
	}
	var rows []struct {
		ConversationID string    `db:"conversation_id"`
		Title          string    `db:"title"`
		Sequence       int64     `db:"sequence"`
		Role           string    `db:"role"`
		CreatedAt      time.Time `db:"created_at"`
		Text           string    `db:"text"`
	}
	if err := p.goqu.From(p.tablePlaygroundMessages.As("m")).
		Join(p.tablePlaygroundChats.As("c"), goqu.On(goqu.I("c.id").Eq(goqu.I("m.conversation_id")))).
		Select("m.conversation_id", "c.title", "m.sequence", "m.role", "m.created_at", goqu.L(playgroundTextExpr).As("text")).
		Where(conditions...).
		Order(goqu.I("m.created_at").Desc(), goqu.I("m.id").Desc()).
		Limit(uint(limit)).
		ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("search playground messages: %w", err)
	}
	out := make([]service.PlaygroundSearchHit, 0, len(rows))
	for _, row := range rows {
		out = append(out, service.PlaygroundSearchHit{
			ConversationID: row.ConversationID,
			Title:          row.Title,
			Sequence:       row.Sequence,
			Role:           row.Role,
			CreatedAt:      row.CreatedAt.UTC().Format(time.RFC3339),
			Text:           row.Text,
		})
	}
	return out, nil
}

func (p *Postgres) ReadPlaygroundMessages(ctx context.Context, owner, id string, fromSequence int64, limit int) ([]service.PlaygroundMessage, error) {
	if _, err := p.GetPlaygroundConversation(ctx, owner, id); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var rows []playgroundMessageRow
	if err := p.goqu.From(p.tablePlaygroundMessages).Select(playgroundMessageColumns...).
		Where(goqu.Ex{"conversation_id": id}, goqu.I("sequence").Gte(fromSequence)).
		Order(goqu.I("sequence").Asc()).Limit(uint(limit)).
		ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("read playground messages: %w", err)
	}
	out := make([]service.PlaygroundMessage, 0, len(rows))
	for _, row := range rows {
		m, err := playgroundMessageRowToRecord(row)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}
