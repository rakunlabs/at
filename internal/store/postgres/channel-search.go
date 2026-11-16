package postgres

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelSearchStorer = (*Postgres)(nil)

// channelSearchTerms splits text into words for a prefix tsquery. Only
// letters and digits survive, so no query syntax reaches to_tsquery.
func channelSearchTerms(text string) []string {
	var terms []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(terms) == 8 {
			break
		}
		terms = append(terms, w)
	}
	return terms
}

type channelSearchRow struct {
	channelInboxRow
	Snippet string `db:"snippet"`
}

func (p *Postgres) SearchChannelMessages(ctx context.Context, q service.ChannelSearchQuery) ([]service.ChannelSearchHit, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	terms := channelSearchTerms(q.Text)
	if len(terms) == 0 && q.AuthorID == "" && !q.HasFile {
		return []service.ChannelSearchHit{}, nil
	}
	limit := q.Limit
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	// Search covers channels the caller can read: members of any kind, plus
	// public channels they have not joined. A LEFT JOIN on membership keeps
	// the inbox projection (last read) available.
	ds := p.goqu.From(p.tableChannelMessages().As("msg")).
		Join(p.tableChannels().As("c"), goqu.On(goqu.I("c.id").Eq(goqu.I("msg.channel_id")))).
		LeftJoin(p.tableChannelMembers().As("me"), goqu.On(
			goqu.I("me.channel_id").Eq(goqu.I("msg.channel_id")),
			goqu.I("me.member_kind").Eq(service.ChannelMemberUser),
			goqu.I("me.member_id").Eq(a.UserID),
		))
	cols := make([]any, 0, len(channelMessageColumns)+4)
	for _, c := range channelMessageColumns {
		cols = append(cols, goqu.I("msg."+c.(string)))
	}
	cols = append(cols, goqu.I("c.kind").As("channel_kind"), goqu.I("c.name").As("channel_name"),
		goqu.L("coalesce(me.last_read_message_id, '')").As("last_read_message_id"))
	where := []exp.Expression{
		goqu.I("msg.workspace_id").Eq(a.WorkspaceID), goqu.I("c.workspace_id").Eq(a.WorkspaceID),
		goqu.I("msg.deleted_at").IsNull(), goqu.I("msg.status").Eq(service.ChannelMessagePosted),
		goqu.Or(goqu.I("c.kind").Eq(service.ChannelPublic), goqu.I("me.member_id").IsNotNull()),
	}
	if len(terms) > 0 {
		parts := make([]string, len(terms))
		for i, t := range terms {
			parts[i] = strings.ReplaceAll(t, "'", "") + ":*"
		}
		tsq := strings.Join(parts, " & ")
		where = append(where, goqu.L("msg.search @@ to_tsquery('simple', ?)", tsq))
		cols = append(cols, goqu.L("ts_headline('simple', msg.content, to_tsquery('simple', ?), 'StartSel=«, StopSel=», MaxWords=30, MinWords=10, MaxFragments=2')", tsq).As("snippet"))
	} else {
		cols = append(cols, goqu.L("left(msg.content, 200)").As("snippet"))
	}
	if q.ChannelID != "" {
		where = append(where, goqu.I("msg.channel_id").Eq(q.ChannelID))
	}
	if q.AuthorID != "" {
		where = append(where, goqu.I("msg.author_kind").Eq(q.AuthorKind), goqu.I("msg.author_id").Eq(q.AuthorID))
	}
	if q.HasFile {
		where = append(where, goqu.L("jsonb_array_length(msg.attachments) > 0"))
	}
	if q.Before != "" {
		where = append(where, goqu.I("msg.id").Lt(q.Before))
	}
	var rows []channelSearchRow
	if err := ds.Select(cols...).Where(where...).Order(goqu.I("msg.id").Desc()).Limit(uint(limit)).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("search channel messages: %w", err)
	}
	out := make([]service.ChannelSearchHit, 0, len(rows))
	for _, row := range rows {
		out = append(out, service.ChannelSearchHit{
			Channel: service.ChannelInboxRef{ID: row.ChannelID, Kind: row.ChannelKind, Name: row.ChannelName},
			Message: channelMessageRecord(row.channelMessageRow),
			Snippet: row.Snippet,
		})
	}
	return out, nil
}
