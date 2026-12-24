package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"
	"github.com/oklog/ulid/v2"

	atcrypto "github.com/rakunlabs/at/internal/crypto"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/webpush"
)

var _ service.ChannelPushStorer = (*Postgres)(nil)

// channelPushFailureLimit retires a subscription after this many failed
// deliveries in a row.
const channelPushFailureLimit = 10

type channelPushRow struct {
	ID            string       `db:"id"`
	WorkspaceID   string       `db:"workspace_id"`
	UserID        string       `db:"user_id"`
	EndpointHash  string       `db:"endpoint_hash"`
	Data          string       `db:"data"`
	Label         string       `db:"label"`
	Kinds         string       `db:"kinds"`
	Preview       bool         `db:"preview"`
	Failures      int          `db:"failures"`
	LastSuccessAt sql.NullTime `db:"last_success_at"`
	CreatedAt     time.Time    `db:"created_at"`
	UpdatedAt     time.Time    `db:"updated_at"`
}

var channelPushColumns = []any{"id", "workspace_id", "user_id", "endpoint_hash", "data", "label", "kinds", "preview", "failures", "last_success_at", "created_at", "updated_at"}

func (p *Postgres) tableChannelPush() exp.IdentifierExpression {
	return p.workspaceTable("channel_push_subscriptions")
}

func (p *Postgres) currentEncKey() []byte {
	p.encKeyMu.RLock()
	defer p.encKeyMu.RUnlock()
	return p.encKey
}

func sealPushBlob(v any, key []byte) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if key == nil {
		return string(b), nil
	}
	return atcrypto.Encrypt(string(b), key)
}

func openPushBlob(raw string, key []byte, out any) error {
	if atcrypto.IsEncrypted(raw) {
		var err error
		if raw, err = atcrypto.Decrypt(raw, key); err != nil {
			return fmt.Errorf("decrypt push data: %w", err)
		}
	}
	return json.Unmarshal([]byte(raw), out)
}

func pushEndpointHash(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:])
}

// normalizePushKinds keeps known kinds in canonical order; nil means all.
func normalizePushKinds(kinds []string) []string {
	if kinds == nil {
		return slices.Clone(service.ChannelPushKinds)
	}
	out := []string{}
	for _, k := range service.ChannelPushKinds {
		if slices.Contains(kinds, k) {
			out = append(out, k)
		}
	}
	return out
}

func (p *Postgres) channelPushDevice(row channelPushRow) service.ChannelPushDevice {
	d := service.ChannelPushDevice{
		ID: row.ID, Label: row.Label, Preview: row.Preview, EndpointHash: row.EndpointHash,
		LastSuccessAt: formatNullTime(row.LastSuccessAt), CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
	_ = json.Unmarshal([]byte(row.Kinds), &d.Kinds)
	if d.Kinds == nil {
		d.Kinds = []string{}
	}
	var sub webpush.Subscription
	if openPushBlob(row.Data, p.currentEncKey(), &sub) == nil {
		if u, err := url.Parse(sub.Endpoint); err == nil {
			d.Host = u.Host
		}
	}
	return d
}

func (p *Postgres) WebPushKeys(ctx context.Context) (string, string, error) {
	table := p.workspaceTable("web_push_keys")
	read := func() (string, string, bool, error) {
		var row struct {
			Private string `db:"private_key"`
			Public  string `db:"public_key"`
		}
		found, err := p.goqu.From(table).Select("private_key", "public_key").Where(goqu.Ex{"id": 1}).ScanStructContext(ctx, &row)
		if err != nil || !found {
			return "", "", found, err
		}
		var private string
		if err := openPushBlob(row.Private, p.currentEncKey(), &private); err != nil {
			return "", "", true, err
		}
		return private, row.Public, true, nil
	}
	private, public, found, err := read()
	if err != nil {
		return "", "", fmt.Errorf("read web push keys: %w", err)
	}
	if found {
		return private, public, nil
	}
	keys, err := webpush.GenerateKeys()
	if err != nil {
		return "", "", err
	}
	sealed, err := sealPushBlob(keys.Private, p.currentEncKey())
	if err != nil {
		return "", "", err
	}
	// Concurrent first uses converge on whichever pair was stored first.
	if _, err := p.goqu.Insert(table).Rows(goqu.Record{"id": 1, "private_key": sealed, "public_key": keys.Public}).
		OnConflict(goqu.DoNothing()).Executor().ExecContext(ctx); err != nil {
		return "", "", fmt.Errorf("store web push keys: %w", err)
	}
	private, public, _, err = read()
	return private, public, err
}

func (p *Postgres) SaveChannelPushDevice(ctx context.Context, endpoint, p256dh, auth, label string, kinds []string, preview bool) (*service.ChannelPushDevice, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	sub := webpush.Subscription{Endpoint: strings.TrimSpace(endpoint), P256dh: strings.TrimSpace(p256dh), Auth: strings.TrimSpace(auth)}
	if err := sub.Validate(); err != nil {
		return nil, service.ChannelInvalid("%s", err.Error())
	}
	label = strings.TrimSpace(label)
	if len([]rune(label)) > 80 {
		label = string([]rune(label)[:80])
	}
	data, err := sealPushBlob(sub, p.currentEncKey())
	if err != nil {
		return nil, err
	}
	kindsJSON, _ := json.Marshal(normalizePushKinds(kinds))
	hash := pushEndpointHash(sub.Endpoint)
	tx, err := p.goqu.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	// A browser endpoint belongs to whoever is signed in on it now: another
	// account's rows for the same device go, in every workspace, so the
	// previous person's notifications stop arriving on it.
	if _, err := tx.Delete(p.tableChannelPush()).Where(goqu.Ex{"endpoint_hash": hash}, goqu.C("user_id").Neq(a.UserID)).Executor().ExecContext(ctx); err != nil {
		return nil, fmt.Errorf("release push endpoint: %w", err)
	}
	// Serialize the device limit per person and workspace.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", "channel-push:"+a.WorkspaceID+":"+a.UserID); err != nil {
		return nil, fmt.Errorf("lock push devices: %w", err)
	}
	var count int
	if _, err := tx.From(p.tableChannelPush()).Select(goqu.COUNT("*")).Where(goqu.Ex{"workspace_id": a.WorkspaceID, "user_id": a.UserID}, goqu.C("endpoint_hash").Neq(hash)).ScanValContext(ctx, &count); err != nil {
		return nil, err
	}
	if count >= service.ChannelPushMaxDevices {
		return nil, service.ChannelInvalid("at most %d devices can receive notifications; remove one first", service.ChannelPushMaxDevices)
	}
	var row channelPushRow
	if _, err := tx.Insert(p.tableChannelPush()).Rows(goqu.Record{
		"id": ulid.Make().String(), "workspace_id": a.WorkspaceID, "user_id": a.UserID, "endpoint_hash": hash,
		"data": data, "label": label, "kinds": string(kindsJSON), "preview": preview,
	}).OnConflict(goqu.DoUpdate("workspace_id, endpoint_hash", goqu.Record{
		"data": data, "label": label, "kinds": string(kindsJSON), "preview": preview, "failures": 0, "updated_at": goqu.L("clock_timestamp()"),
	})).Returning(channelPushColumns...).Executor().ScanStructContext(ctx, &row); err != nil {
		return nil, fmt.Errorf("save push device: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	d := p.channelPushDevice(row)
	return &d, nil
}

func (p *Postgres) ListChannelPushDevices(ctx context.Context) ([]service.ChannelPushDevice, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	var rows []channelPushRow
	if err := p.goqu.From(p.tableChannelPush()).Select(channelPushColumns...).Where(goqu.Ex{"workspace_id": a.WorkspaceID, "user_id": a.UserID}).
		Order(goqu.C("created_at").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list push devices: %w", err)
	}
	out := make([]service.ChannelPushDevice, 0, len(rows))
	for _, row := range rows {
		out = append(out, p.channelPushDevice(row))
	}
	return out, nil
}

func (p *Postgres) UpdateChannelPushDevice(ctx context.Context, id string, kinds []string, preview bool) (*service.ChannelPushDevice, error) {
	a, err := p.channelActor(ctx)
	if err != nil {
		return nil, err
	}
	if kinds == nil {
		kinds = []string{}
	}
	kindsJSON, _ := json.Marshal(normalizePushKinds(kinds))
	var row channelPushRow
	found, err := p.goqu.Update(p.tableChannelPush()).Set(goqu.Record{"kinds": string(kindsJSON), "preview": preview, "updated_at": goqu.L("clock_timestamp()")}).
		Where(goqu.Ex{"id": id, "workspace_id": a.WorkspaceID, "user_id": a.UserID}).Returning(channelPushColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("update push device: %w", err)
	}
	if !found {
		return nil, service.ErrChannelNotFound
	}
	d := p.channelPushDevice(row)
	return &d, nil
}

func (p *Postgres) DeleteChannelPushDevice(ctx context.Context, id string) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	res, err := p.goqu.Delete(p.tableChannelPush()).Where(goqu.Ex{"id": id, "workspace_id": a.WorkspaceID, "user_id": a.UserID}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("delete push device: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return service.ErrChannelNotFound
	}
	return nil
}

func (p *Postgres) DeleteChannelPushDeviceByEndpoint(ctx context.Context, endpoint string) error {
	a, err := p.channelActor(ctx)
	if err != nil {
		return err
	}
	_, err = p.goqu.Delete(p.tableChannelPush()).Where(goqu.Ex{"workspace_id": a.WorkspaceID, "user_id": a.UserID, "endpoint_hash": pushEndpointHash(strings.TrimSpace(endpoint))}).Executor().ExecContext(ctx)
	return err
}

func (p *Postgres) ChannelPushTargets(ctx context.Context, workspaceID, channelID, kind string, userIDs []string) ([]service.ChannelPushTarget, error) {
	if workspaceID == "" || channelID == "" || len(userIDs) == 0 || !slices.Contains(service.ChannelPushKinds, kind) {
		return nil, nil
	}
	// Recipients must still be channel members with an enabled account and
	// workspace access: an active membership, or installation administrator
	// (who reaches workspaces without a membership row).
	activeMember := p.goqu.From(p.workspaceTable("workspace_memberships").As("wm")).Select(goqu.L("1")).
		Where(goqu.I("wm.user_id").Eq(goqu.I("cm.member_id")), goqu.I("wm.workspace_id").Eq(workspaceID), goqu.I("wm.status").Eq("active"))
	members := p.goqu.From(p.tableChannelMembers().As("cm")).
		Join(p.tableAuthUsers.As("u"), goqu.On(goqu.I("u.id").Eq(goqu.I("cm.member_id")), goqu.I("u.disabled").IsFalse())).
		Select(goqu.I("cm.member_id")).
		Where(goqu.I("cm.channel_id").Eq(channelID), goqu.I("cm.member_kind").Eq(service.ChannelMemberUser), goqu.I("cm.member_id").In(userIDs),
			goqu.Or(goqu.I("u.admin").IsTrue(), goqu.L("EXISTS ?", activeMember)))
	// The person's own mode for this channel. An approval blocks work that
	// they started, so it always arrives.
	switch kind {
	case service.ChannelPushApproval:
	case service.ChannelPushMessage:
		members = members.Where(goqu.I("cm.notify").Eq(service.ChannelNotifyAll))
	default:
		members = members.Where(goqu.I("cm.notify").Neq(service.ChannelNotifyMute))
	}
	var rows []channelPushRow
	if err := p.goqu.From(p.tableChannelPush()).Select(channelPushColumns...).Where(
		goqu.Ex{"workspace_id": workspaceID},
		goqu.C("user_id").In(members),
		goqu.L("kinds @> ?::jsonb", fmt.Sprintf("[%q]", kind)),
	).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list push targets: %w", err)
	}
	return p.openPushTargets(rows), nil
}

func (p *Postgres) ChatPushTargets(ctx context.Context, workspaceID, kind, userID string) ([]service.ChannelPushTarget, error) {
	if workspaceID == "" || userID == "" || !slices.Contains(service.ChannelPushKinds, kind) {
		return nil, nil
	}
	// The person must still reach the workspace with an enabled account: an
	// active membership, or installation administrator.
	activeMember := p.goqu.From(p.workspaceTable("workspace_memberships").As("wm")).Select(goqu.L("1")).
		Where(goqu.I("wm.user_id").Eq(goqu.I("u.id")), goqu.I("wm.workspace_id").Eq(workspaceID), goqu.I("wm.status").Eq("active"))
	allowed := p.goqu.From(p.tableAuthUsers.As("u")).Select(goqu.I("u.id")).
		Where(goqu.I("u.id").Eq(userID), goqu.I("u.disabled").IsFalse(), goqu.Or(goqu.I("u.admin").IsTrue(), goqu.L("EXISTS ?", activeMember)))
	var rows []channelPushRow
	if err := p.goqu.From(p.tableChannelPush()).Select(channelPushColumns...).Where(
		goqu.Ex{"workspace_id": workspaceID},
		goqu.C("user_id").In(allowed),
		goqu.L("kinds @> ?::jsonb", fmt.Sprintf("[%q]", kind)),
	).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list chat push targets: %w", err)
	}
	return p.openPushTargets(rows), nil
}

func (p *Postgres) openPushTargets(rows []channelPushRow) []service.ChannelPushTarget {
	key := p.currentEncKey()
	out := make([]service.ChannelPushTarget, 0, len(rows))
	for _, row := range rows {
		var sub webpush.Subscription
		if err := openPushBlob(row.Data, key, &sub); err != nil {
			continue
		}
		out = append(out, service.ChannelPushTarget{ID: row.ID, UserID: row.UserID, Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth, Preview: row.Preview})
	}
	return out
}

func (p *Postgres) RecordChannelPushResult(ctx context.Context, id string, ok, gone bool) error {
	t := p.tableChannelPush()
	var err error
	switch {
	case gone:
		_, err = p.goqu.Delete(t).Where(goqu.Ex{"id": id}).Executor().ExecContext(ctx)
	case ok:
		_, err = p.goqu.Update(t).Set(goqu.Record{"failures": 0, "last_success_at": goqu.L("clock_timestamp()")}).Where(goqu.Ex{"id": id}).Executor().ExecContext(ctx)
	default:
		_, err = p.goqu.Update(t).Set(goqu.Record{"failures": goqu.L("failures + 1")}).Where(goqu.Ex{"id": id}).Executor().ExecContext(ctx)
		if err == nil {
			_, err = p.goqu.Delete(t).Where(goqu.Ex{"id": id}, goqu.C("failures").Gte(channelPushFailureLimit)).Executor().ExecContext(ctx)
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("record push result: %w", err)
	}
	return nil
}

// rotateChannelPushKeys re-encrypts subscriptions and the VAPID private key.
func (p *Postgres) rotateChannelPushKeys(ctx context.Context, tx *sql.Tx, oldKey, newKey []byte) error {
	type item struct{ table, key, column, id, raw string }
	var items []item
	for _, src := range []struct{ table, key, column string }{
		{"channel_push_subscriptions", "id", "data"},
		{"web_push_keys", "id", "private_key"},
	} {
		q, _, err := p.goqu.From(p.workspaceTable(src.table)).Select(goqu.C(src.key), goqu.C(src.column)).ForUpdate(goqu.Wait).ToSQL()
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, q)
		if err != nil {
			return fmt.Errorf("read %s for rotation: %w", src.table, err)
		}
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				_ = rows.Close()
				return err
			}
			items = append(items, item{src.table, src.key, src.column, id, raw})
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	for _, it := range items {
		var v json.RawMessage
		if err := openPushBlob(it.raw, oldKey, &v); err != nil {
			return fmt.Errorf("decrypt %s %s: %w", it.table, it.id, err)
		}
		raw, err := sealPushBlob(v, newKey)
		if err != nil {
			return err
		}
		q, _, err := p.goqu.Update(p.workspaceTable(it.table)).Set(goqu.Record{it.column: raw}).Where(goqu.Ex{it.key: it.id}).ToSQL()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("rotate %s: %w", it.table, err)
		}
	}
	return nil
}
