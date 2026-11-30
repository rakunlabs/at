package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelMessageEditor = (*Postgres)(nil)

// EditChannelMessageFiles changes the text and/or the files of the caller's
// own posted message. A removed file loses its row at once, so the channel's
// file route answers 404 for it; its catalog row becomes an orphan that
// SweepChannelFiles removes with the blob.
func (p *Postgres) EditChannelMessageFiles(ctx context.Context, channelID, messageID string, edit service.ChannelMessageEdit) (*service.ChannelMessage, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	var content string
	if edit.Content != nil {
		content = strings.TrimRight(*edit.Content, " \t\r\n")
		if len(content) > service.ChannelMessageMaxBytes {
			return nil, service.ChannelInvalid("message is too long")
		}
	}
	ids := make([]string, 0, len(edit.FileIDs))
	seen := map[string]bool{}
	for _, id := range edit.FileIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) > service.ChannelFilesPerMessage {
		return nil, service.ChannelInvalid("attach at most %d files per message", service.ChannelFilesPerMessage)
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
	var current channelMessageRow
	found, err := tx.From(p.tableChannelMessages()).Select(channelMessageColumns...).
		Where(goqu.Ex{"id": messageID, "channel_id": channelID, "author_kind": service.ChannelMemberUser, "author_id": a.UserID, "status": service.ChannelMessagePosted},
			goqu.C("deleted_at").IsNull()).
		ForUpdate(exp.Wait).ScanStructContext(ctx, &current)
	if err != nil {
		return nil, fmt.Errorf("read edited message: %w", err)
	}
	if !found {
		return nil, service.ErrChannelMessageGone
	}
	if edit.Content == nil {
		content = current.Content
	}
	set := goqu.Record{"content": content, "edited_at": goqu.L("clock_timestamp()")}
	attachments := current.Attachments
	if edit.FileIDs != nil {
		// Files already on this message, and the caller's own pending uploads.
		var rows []channelFileRow
		if len(ids) > 0 {
			if err := tx.From(p.tableChannelFiles()).Select(channelFileColumns...).Where(
				goqu.C("id").In(ids), goqu.Ex{"channel_id": channelID, "workspace_id": a.WorkspaceID},
				goqu.Or(goqu.C("message_id").Eq(messageID), goqu.And(goqu.C("message_id").IsNull(), goqu.C("uploaded_by").Eq(a.UserID))),
			).ForUpdate(exp.Wait).ScanStructsContext(ctx, &rows); err != nil {
				return nil, fmt.Errorf("read channel files: %w", err)
			}
		}
		if len(rows) != len(ids) {
			return nil, service.ChannelInvalid("an attached file is missing or was already sent; upload it again")
		}
		byID := map[string]channelFileRow{}
		for _, r := range rows {
			byID[r.ID] = r
		}
		out := make([]service.ChannelAttachment, 0, len(ids))
		for _, id := range ids {
			out = append(out, channelFileRecord(byID[id]).ChannelAttachment)
		}
		removed := tx.Delete(p.tableChannelFiles()).Where(goqu.Ex{"message_id": messageID})
		if len(ids) > 0 {
			removed = removed.Where(goqu.C("id").NotIn(ids))
		}
		if _, err := removed.Executor().ExecContext(ctx); err != nil {
			return nil, fmt.Errorf("detach channel files: %w", err)
		}
		if len(ids) > 0 {
			if _, err := tx.Update(p.tableChannelFiles()).Set(goqu.Record{"message_id": messageID}).Where(goqu.C("id").In(ids)).Executor().ExecContext(ctx); err != nil {
				return nil, fmt.Errorf("attach channel files: %w", err)
			}
		}
		encoded, _ := json.Marshal(out)
		attachments = string(encoded)
		set["attachments"] = attachments
	}
	if strings.TrimSpace(content) == "" && (attachments == "" || attachments == "[]" || attachments == "null") {
		return nil, service.ChannelInvalid("message is empty")
	}
	var row channelMessageRow
	if _, err := tx.Update(p.tableChannelMessages()).Set(set).Where(goqu.Ex{"id": messageID}).
		Returning(channelMessageColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("edit channel message: %w", err)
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
