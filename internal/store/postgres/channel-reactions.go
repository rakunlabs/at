package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelReactionStorer = (*Postgres)(nil)

// validReaction accepts a short emoji sequence: pictographs (U+1F000 and
// up, which includes regional indicators and skin tones), symbols, and the
// joiners and selectors emoji sequences use. Letters, digits, spaces and
// ASCII punctuation are refused, so a reaction cannot carry text.
func validReaction(emoji string) bool {
	if emoji == "" || len(emoji) > 64 || !utf8.ValidString(emoji) || utf8.RuneCountInString(emoji) > 16 {
		return false
	}
	pictograph := false
	for _, r := range emoji {
		switch {
		case r == '\u200d' || r == '\ufe0f' || r == '\u20e3' || (r >= 0xE0020 && r <= 0xE007F):
		case r >= 0x1F000 && r <= 0x1FAFF:
			pictograph = true
		case r >= 0x2000 && r < 0x3000 && unicode.IsSymbol(r):
			pictograph = true
		default:
			return false
		}
	}
	return pictograph
}

func (p *Postgres) SetChannelReaction(ctx context.Context, channelID, messageID, emoji string, on bool) ([]service.ChannelReaction, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	emoji = strings.TrimSpace(emoji)
	if !validReaction(emoji) {
		return nil, service.ChannelInvalid("reactions are emoji")
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, channelID)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	if !state.member {
		// Reacting is speaking: public channels admit it by joining, as posting does.
		if state.row.Kind != service.ChannelPublic {
			return nil, service.ErrChannelNotFound
		}
		if err := p.insertChannelMembers(ctx, tx, a, channelID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: a.UserID}}, ""); err != nil {
			return nil, err
		}
		if err := p.notifyChannel(ctx, tx, service.ChannelEvent{Type: service.ChannelEventMemberChanged, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MemberKind: service.ChannelMemberUser, MemberID: a.UserID}); err != nil {
			return nil, err
		}
	}
	var thread sql.NullString
	found, err := tx.From(p.tableChannelMessages()).Select("thread_root_id").
		Where(goqu.Ex{"id": messageID, "channel_id": channelID, "status": service.ChannelMessagePosted}, goqu.C("deleted_at").IsNull()).
		ForUpdate(exp.Wait).ScanValContext(ctx, &thread)
	if err != nil {
		return nil, fmt.Errorf("read reacted message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	table := p.workspaceTable("channel_reactions")
	if on {
		var distinct int
		if _, err := tx.From(table).Select(goqu.L("count(DISTINCT emoji)")).Where(goqu.Ex{"message_id": messageID}, goqu.C("emoji").Neq(emoji)).ScanValContext(ctx, &distinct); err != nil {
			return nil, err
		}
		if distinct >= service.ChannelReactionsPerMessage {
			return nil, service.ChannelInvalid("this message has as many different reactions as it can hold")
		}
		if _, err := tx.Insert(table).Rows(goqu.Record{"message_id": messageID, "workspace_id": a.WorkspaceID, "user_id": a.UserID, "emoji": emoji}).
			OnConflict(goqu.DoNothing()).Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("add reaction: %w", err)
		}
	} else if _, err := tx.Delete(table).Where(goqu.Ex{"message_id": messageID, "user_id": a.UserID, "emoji": emoji}).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("remove reaction: %w", err)
	}
	var rows []struct {
		Emoji string `db:"emoji"`
		Users string `db:"users"`
	}
	if err := tx.From(table).Select("emoji", goqu.L("json_agg(user_id ORDER BY created_at)::text").As("users")).
		Where(goqu.Ex{"message_id": messageID}).GroupBy("emoji").
		Order(goqu.L("count(*)").Desc(), goqu.L("min(created_at)").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("aggregate reactions: %w", err)
	}
	out := make([]service.ChannelReaction, 0, len(rows))
	for _, r := range rows {
		var users []string
		_ = json.Unmarshal([]byte(r.Users), &users)
		out = append(out, service.ChannelReaction{Emoji: r.Emoji, Count: len(users), Users: users})
	}
	encoded, _ := json.Marshal(out)
	if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"reactions": string(encoded)}).Where(goqu.Ex{"id": messageID}).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("write reactions: %w", err)
	}
	if err := p.notifyChannel(ctx, tx, service.ChannelEvent{
		Type: service.ChannelEventMessageUpdated, WorkspaceID: a.WorkspaceID, ChannelID: channelID, MessageID: messageID, ThreadID: thread.String,
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}
