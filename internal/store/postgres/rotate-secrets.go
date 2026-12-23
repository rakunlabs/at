package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/doug-martin/goqu/v9"
	"github.com/doug-martin/goqu/v9/exp"

	atcrypto "github.com/rakunlabs/at/internal/crypto"
)

// rotateSecretColumns re-encrypts the records whose secrets are encrypted
// field by field: secret variables, secret user preferences and node configs.
//
// A value the old key cannot open is left as it is and logged. Earlier
// versions did not rotate these records, so an installation may hold values
// under a key it no longer uses; they must not block every later rotation.
func (p *Postgres) rotateSecretColumns(ctx context.Context, tx *sql.Tx, oldKey, newKey []byte) error {
	reseal := func(value string) (string, error) {
		plain, err := atcrypto.Decrypt(value, oldKey)
		if err != nil {
			return "", err
		}
		return encryptVariableValue(plain, newKey)
	}
	secret := goqu.Ex{"secret": true}
	if err := p.rotateColumn(ctx, tx, p.tableVariables, "value", secret, func(_, value string) (string, error) { return reseal(value) }); err != nil {
		return err
	}
	if err := p.rotateColumn(ctx, tx, p.tableUserPreferences, "value", secret, func(_, value string) (string, error) {
		// JSONB: ciphertext is stored as a JSON string, plaintext as its own JSON.
		var sealed string
		if json.Unmarshal([]byte(value), &sealed) == nil && atcrypto.IsEncrypted(sealed) {
			value = sealed
		}
		value, err := reseal(value)
		if err != nil || !atcrypto.IsEncrypted(value) {
			return value, err
		}
		b, err := json.Marshal(value)
		return string(b), err
	}); err != nil {
		return err
	}
	return p.rotateColumn(ctx, tx, p.tableNodeConfigs, "data", nil, func(configType, data string) (string, error) {
		plain, err := decryptNodeConfigData(configType, data, oldKey)
		if err != nil {
			return "", err
		}
		return encryptNodeConfigData(configType, plain, newKey)
	})
}

func (p *Postgres) rotateColumn(ctx context.Context, tx *sql.Tx, table exp.IdentifierExpression, column string, where exp.Expression, convert func(kind, value string) (string, error)) error {
	kind := goqu.L("''")
	if table == p.tableNodeConfigs {
		kind = goqu.L("type")
	}
	ds := p.goqu.From(table).Select("id", kind, column).ForUpdate(goqu.Wait)
	if where != nil {
		ds = ds.Where(where)
	}
	q, args, err := ds.Prepared(true).ToSQL()
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	type record struct{ id, kind, value string }
	var records []record
	for rows.Next() {
		var r record
		if err := rows.Scan(&r.id, &r.kind, &r.value); err != nil {
			_ = rows.Close()
			return err
		}
		records = append(records, r)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	name := fmt.Sprint(table.GetTable(), table.GetCol())
	for _, r := range records {
		value, err := convert(r.kind, r.value)
		if err != nil {
			slog.Warn("secret cannot be opened with the current encryption key; left unchanged", "table", name, "id", r.id, "error", err.Error())
			continue
		}
		if value == r.value {
			continue
		}
		q, args, err := p.goqu.Update(table).Set(goqu.Record{column: value}).Where(goqu.Ex{"id": r.id}).Prepared(true).ToSQL()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return fmt.Errorf("update %s %q: %w", name, r.id, err)
		}
	}
	return nil
}
