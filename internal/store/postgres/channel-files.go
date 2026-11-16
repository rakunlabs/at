package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelFileStorer = (*Postgres)(nil)

type channelFileRow struct {
	ID              string         `db:"id"`
	WorkspaceID     string         `db:"workspace_id"`
	ChannelID       string         `db:"channel_id"`
	MessageID       sql.NullString `db:"message_id"`
	UploadedBy      string         `db:"uploaded_by"`
	Name            string         `db:"name"`
	ContentType     string         `db:"content_type"`
	SizeBytes       int64          `db:"size_bytes"`
	StorageObjectID string         `db:"storage_object_id"`
	CreatedAt       time.Time      `db:"created_at"`
}

var channelFileColumns = []any{"id", "workspace_id", "channel_id", "message_id", "uploaded_by", "name", "content_type", "size_bytes", "storage_object_id", "created_at"}

func (p *Postgres) tableChannelFiles() exp.IdentifierExpression {
	return p.workspaceTable("channel_files")
}

func channelFileRecord(row channelFileRow) service.ChannelFile {
	return service.ChannelFile{
		ChannelAttachment: service.ChannelAttachment{ID: row.ID, Name: row.Name, ContentType: row.ContentType, SizeBytes: row.SizeBytes},
		WorkspaceID:       row.WorkspaceID, ChannelID: row.ChannelID, MessageID: row.MessageID.String,
		UploadedBy: row.UploadedBy, StorageObjectID: row.StorageObjectID, CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func (p *Postgres) CreateChannelFile(ctx context.Context, file service.ChannelFile) (*service.ChannelFile, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	state, err := p.lockChannel(ctx, tx, a, file.ChannelID)
	if err != nil {
		return nil, err
	}
	if state.row.ArchivedAt.Valid {
		return nil, service.ErrChannelArchived
	}
	// Uploading is preparing to post: public channels admit anyone who could
	// post (posting joins), private channels and DMs only members.
	if !state.member && state.row.Kind != service.ChannelPublic {
		return nil, service.ErrChannelNotFound
	}
	var row channelFileRow
	if _, err := tx.Insert(p.tableChannelFiles()).Rows(goqu.Record{
		"id": ulid.Make().String(), "workspace_id": a.WorkspaceID, "channel_id": file.ChannelID, "uploaded_by": a.UserID,
		"name": file.Name, "content_type": file.ContentType, "size_bytes": file.SizeBytes, "storage_object_id": file.StorageObjectID,
	}).Returning(channelFileColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("create channel file: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := channelFileRecord(row)
	return &out, nil
}

// attachChannelFiles binds the caller's pending uploads in this channel to a
// message, in the order given, and writes the display copy.
func (p *Postgres) attachChannelFiles(ctx context.Context, tx *goqu.TxDatabase, a service.AccessPrincipal, channelID, messageID string, refs []service.ChannelAttachment) ([]service.ChannelAttachment, error) {
	ids := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, r := range refs {
		if r.ID != "" && !seen[r.ID] {
			seen[r.ID] = true
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return nil, service.ChannelInvalid("no file to attach")
	}
	var rows []channelFileRow
	if err := tx.From(p.tableChannelFiles()).Select(channelFileColumns...).Where(
		goqu.C("id").In(ids), goqu.Ex{"channel_id": channelID, "workspace_id": a.WorkspaceID, "uploaded_by": a.UserID}, goqu.C("message_id").IsNull(),
	).ForUpdate(exp.Wait).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("read channel files: %w", err)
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
	if _, err := tx.Update(p.tableChannelFiles()).Set(goqu.Record{"message_id": messageID}).Where(goqu.C("id").In(ids)).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("attach channel files: %w", err)
	}
	encoded, _ := json.Marshal(out)
	if _, err := tx.Update(p.tableChannelMessages()).Set(goqu.Record{"attachments": string(encoded)}).Where(goqu.Ex{"id": messageID}).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("write message attachments: %w", err)
	}
	return out, nil
}

func (p *Postgres) GetChannelFile(ctx context.Context, channelID, fileID string) (*service.ChannelFile, *service.StoredObject, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, nil, err
	}
	var row channelFileRow
	found, err := p.goqu.From(p.tableChannelFiles().As("f")).
		Join(p.tableChannels().As("c"), goqu.On(goqu.I("c.id").Eq(goqu.I("f.channel_id")))).
		LeftJoin(p.tableChannelMessages().As("m"), goqu.On(goqu.I("m.id").Eq(goqu.I("f.message_id")))).
		Select(prefixColumns("f", channelFileColumns)...).
		Where(goqu.I("f.id").Eq(fileID), goqu.I("f.channel_id").Eq(channelID), p.channelVisible(a),
			goqu.Or(
				goqu.And(goqu.I("f.message_id").IsNotNull(), goqu.I("m.deleted_at").IsNull()),
				goqu.And(goqu.I("f.message_id").IsNull(), goqu.I("f.uploaded_by").Eq(a.UserID)),
			)).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, nil, fmt.Errorf("get channel file: %w", err)
	}
	if !found {
		return nil, nil, service.ErrChannelNotFound
	}
	obj, err := p.storageObjectByID(ctx, a.WorkspaceID, row.StorageObjectID)
	if err != nil {
		return nil, nil, err
	}
	out := channelFileRecord(row)
	return &out, obj, nil
}

func prefixColumns(alias string, cols []any) []any {
	out := make([]any, len(cols))
	for i, c := range cols {
		out[i] = goqu.I(alias + "." + c.(string))
	}
	return out
}

func (p *Postgres) storageObjectByID(ctx context.Context, workspace, id string) (*service.StoredObject, error) {
	var row storageObjectRow
	found, err := p.goqu.From(p.tableStorageObjects).Select(storageObjectColumns...).Where(goqu.Ex{"id": id, "workspace_id": workspace, "namespace": service.StorageNamespaceChannels}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get channel file object: %w", err)
	}
	if !found {
		return nil, service.ErrChannelNotFound
	}
	out := storageObjectRecord(row)
	return &out, nil
}

func (p *Postgres) DeletePendingChannelFile(ctx context.Context, channelID, fileID string) (*service.StoredObject, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	var row channelFileRow
	found, err := p.goqu.Delete(p.tableChannelFiles()).Where(goqu.Ex{"id": fileID, "channel_id": channelID, "workspace_id": a.WorkspaceID, "uploaded_by": a.UserID}, goqu.C("message_id").IsNull()).
		Returning(channelFileColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("delete channel file: %w", err)
	}
	if !found {
		return nil, service.ErrChannelNotFound
	}
	var obj storageObjectRow
	ok, err := p.goqu.Delete(p.tableStorageObjects).Where(goqu.Ex{"id": row.StorageObjectID, "workspace_id": a.WorkspaceID}).Returning(storageObjectColumns...).Executor().ScanStructContext(ctx, &obj)
	if err != nil || !ok {
		return nil, err
	}
	out := storageObjectRecord(obj)
	return &out, nil
}

// SweepChannelFiles removes stale unsent uploads and files of deleted
// messages, with their catalog rows; the caller deletes the blobs.
func (p *Postgres) SweepChannelFiles(ctx context.Context, pendingOlderThanHours int) ([]service.StoredObject, error) {
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	deletedMessages := p.goqu.From(p.tableChannelMessages()).Select("id").Where(goqu.C("deleted_at").IsNotNull())
	var rows []channelFileRow
	if err := tx.Delete(p.tableChannelFiles()).Where(goqu.Or(
		goqu.And(goqu.C("message_id").IsNull(), goqu.L("created_at < clock_timestamp() - make_interval(hours => ?)", pendingOlderThanHours)),
		goqu.C("message_id").In(deletedMessages),
	)).Returning(channelFileColumns...).Executor().ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("sweep channel files: %w", err)
	}
	// Files whose message row is gone entirely went with ON DELETE CASCADE;
	// their catalog rows are orphans in the channels namespace.
	var objs []storageObjectRow
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.StorageObjectID)
	}
	referenced := p.goqu.From(p.tableChannelFiles()).Select("storage_object_id")
	cond := goqu.And(goqu.Ex{"namespace": service.StorageNamespaceChannels}, goqu.Or(
		goqu.C("id").In(append(ids, "")),
		goqu.And(goqu.C("id").NotIn(referenced), goqu.L("created_at < clock_timestamp() - interval '1 hour'")),
	))
	if err := tx.Delete(p.tableStorageObjects).Where(cond).Returning(storageObjectColumns...).Executor().ScanStructsContext(ctx, &objs); err != nil {
		return nil, fmt.Errorf("sweep channel file objects: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	out := make([]service.StoredObject, 0, len(objs))
	for _, o := range objs {
		out = append(out, storageObjectRecord(o))
	}
	return out, nil
}
