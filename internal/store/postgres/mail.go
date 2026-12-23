package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/doug-martin/goqu/v9"

	atcrypto "github.com/rakunlabs/at/internal/crypto"
	"github.com/rakunlabs/at/internal/service"
)

var _ service.MailSettingsStorer = (*Postgres)(nil)

func encodeMailSettings(s service.MailSettings, key []byte) (string, error) {
	b, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("encode email settings: %w", err)
	}
	if key == nil {
		return string(b), nil
	}
	return atcrypto.Encrypt(string(b), key)
}

func decodeMailSettings(raw string, key []byte) (service.MailSettings, error) {
	s := service.DefaultMailSettings()
	if atcrypto.IsEncrypted(raw) {
		var err error
		if raw, err = atcrypto.Decrypt(raw, key); err != nil {
			return s, fmt.Errorf("decrypt email settings: %w", err)
		}
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return s, fmt.Errorf("decode email settings: %w", err)
	}
	return s, nil
}

// GetMailSettings returns the disabled default when nothing was saved.
func (p *Postgres) GetMailSettings(ctx context.Context) (*service.MailSettings, error) {
	p.encKeyMu.RLock()
	defer p.encKeyMu.RUnlock()
	var row struct {
		Version int64  `db:"version"`
		Config  string `db:"config"`
	}
	found, err := p.goqu.From(p.authSecurityTable("mail_settings")).Select("version", "config").Where(goqu.Ex{"singleton": true}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get email settings: %w", err)
	}
	if !found {
		s := service.DefaultMailSettings()
		return &s, nil
	}
	s, err := decodeMailSettings(row.Config, p.encKey)
	if err != nil {
		return nil, err
	}
	s.Version = row.Version
	return &s, nil
}

// SaveMailSettings compares the version in the write itself; 0 creates the row.
func (p *Postgres) SaveMailSettings(ctx context.Context, s service.MailSettings) (*service.MailSettings, error) {
	s = s.Normalized()
	if err := s.Validate(); err != nil {
		return nil, err
	}
	p.encKeyMu.RLock()
	defer p.encKeyMu.RUnlock()
	expected := s.Version
	s.Version++
	raw, err := encodeMailSettings(s, p.encKey)
	if err != nil {
		return nil, err
	}
	table := p.authSecurityTable("mail_settings")
	var result sql.Result
	if expected == 0 {
		result, err = p.goqu.Insert(table).Rows(goqu.Record{"singleton": true, "version": s.Version, "config": raw}).OnConflict(goqu.DoNothing()).Executor().ExecContext(ctx)
	} else {
		result, err = p.goqu.Update(table).Set(goqu.Record{"version": s.Version, "config": raw}).Where(goqu.Ex{"singleton": true, "version": expected}).Executor().ExecContext(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("save email settings: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("save email settings: %w", err)
	}
	if n != 1 {
		return nil, service.ErrMailConflict
	}
	return &s, nil
}

func (p *Postgres) rotateMailSettingsKey(ctx context.Context, tx *sql.Tx, oldKey, newKey []byte) error {
	table := p.authSecurityTable("mail_settings")
	q, _, err := p.goqu.From(table).Select("config").ForUpdate(goqu.Wait).ToSQL()
	if err != nil {
		return err
	}
	var raw string
	if err := tx.QueryRowContext(ctx, q).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return nil
		}
		return err
	}
	s, err := decodeMailSettings(raw, oldKey)
	if err != nil {
		return err
	}
	if raw, err = encodeMailSettings(s, newKey); err != nil {
		return err
	}
	q, args, err := p.goqu.Update(table).Set(goqu.Record{"config": raw}).Prepared(true).ToSQL()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, q, args...)
	return err
}
