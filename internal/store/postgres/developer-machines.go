package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.DeveloperMachineStorer = (*Postgres)(nil)

var developerMachineColumns = []any{
	"id", "owner_user_id", "name", "os", "arch", "hostname", "agent_version", "default_root",
	"credential_hash", "pairing_expires_at", "last_seen_at", "created_at", "updated_at",
}

type developerMachineRow struct {
	ID               string       `db:"id"`
	OwnerUserID      string       `db:"owner_user_id"`
	Name             string       `db:"name"`
	OS               string       `db:"os"`
	Arch             string       `db:"arch"`
	Hostname         string       `db:"hostname"`
	AgentVersion     string       `db:"agent_version"`
	DefaultRoot      string       `db:"default_root"`
	CredentialHash   string       `db:"credential_hash"`
	PairingExpiresAt sql.NullTime `db:"pairing_expires_at"`
	LastSeenAt       sql.NullTime `db:"last_seen_at"`
	CreatedAt        time.Time    `db:"created_at"`
	UpdatedAt        time.Time    `db:"updated_at"`
}

func developerMachineRecord(row developerMachineRow) *service.DeveloperMachine {
	m := &service.DeveloperMachine{
		ID: row.ID, OwnerUserID: row.OwnerUserID, Name: row.Name, OS: row.OS, Arch: row.Arch,
		Hostname: row.Hostname, AgentVersion: row.AgentVersion, DefaultRoot: row.DefaultRoot,
		Paired:    row.CredentialHash != "",
		CreatedAt: row.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: row.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if row.PairingExpiresAt.Valid {
		m.PairingExpiresAt = row.PairingExpiresAt.Time.UTC().Format(time.RFC3339)
	}
	if row.LastSeenAt.Valid {
		m.LastSeenAt = row.LastSeenAt.Time.UTC().Format(time.RFC3339)
	}
	return m
}

// developerMachineOwner is the signed-in account. Machines belong to the
// account, so no workspace is required.
func developerMachineOwner(ctx context.Context) (string, error) {
	actor, ok := service.AccessPrincipalFromContext(ctx)
	if !ok || actor.UserID == "" {
		return "", service.ErrAccessDenied
	}
	return actor.UserID, nil
}

func cleanDeveloperMachineName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return "", errors.New("name must be 1-64 characters")
	}
	return name, nil
}

func (p *Postgres) ListDeveloperMachines(ctx context.Context) ([]service.DeveloperMachine, error) {
	owner, err := developerMachineOwner(ctx)
	if err != nil {
		return nil, err
	}
	var rows []developerMachineRow
	if err := p.goqu.From(p.tableDeveloperMachines).Select(developerMachineColumns...).
		Where(goqu.Ex{"owner_user_id": owner}).Order(goqu.L("lower(name)").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list computers: %w", err)
	}
	out := make([]service.DeveloperMachine, 0, len(rows))
	for _, row := range rows {
		out = append(out, *developerMachineRecord(row))
	}
	return out, nil
}

func (p *Postgres) GetDeveloperMachine(ctx context.Context, id string) (*service.DeveloperMachine, error) {
	owner, err := developerMachineOwner(ctx)
	if err != nil {
		return nil, err
	}
	var row developerMachineRow
	found, err := p.goqu.From(p.tableDeveloperMachines).Select(developerMachineColumns...).
		Where(goqu.Ex{"id": id, "owner_user_id": owner}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("get computer: %w", err)
	}
	if !found {
		return nil, service.ErrDeveloperMachineNotFound
	}
	return developerMachineRecord(row), nil
}

func (p *Postgres) CreateDeveloperMachine(ctx context.Context, name, pairingHash string, expires time.Time) (*service.DeveloperMachine, error) {
	owner, err := developerMachineOwner(ctx)
	if err != nil {
		return nil, err
	}
	if name, err = cleanDeveloperMachineName(name); err != nil {
		return nil, err
	}
	if pairingHash == "" {
		return nil, errors.New("pairing token is required")
	}
	var row developerMachineRow
	_, err = p.goqu.Insert(p.tableDeveloperMachines).Rows(goqu.Record{
		"id": ulid.Make().String(), "owner_user_id": owner, "name": name,
		"pairing_hash": pairingHash, "pairing_expires_at": expires.UTC(),
	}).Returning(developerMachineColumns...).Executor().ScanStructContext(ctx, &row)
	if isUniqueViolation(err) {
		return nil, service.ErrDeveloperMachineConflict
	}
	if err != nil {
		return nil, fmt.Errorf("create computer: %w", err)
	}
	return developerMachineRecord(row), nil
}

func (p *Postgres) RenewDeveloperMachinePairing(ctx context.Context, id, pairingHash string, expires time.Time) (*service.DeveloperMachine, error) {
	return p.updateDeveloperMachine(ctx, id, goqu.Record{"pairing_hash": pairingHash, "pairing_expires_at": expires.UTC()})
}

func (p *Postgres) RenameDeveloperMachine(ctx context.Context, id, name string) (*service.DeveloperMachine, error) {
	name, err := cleanDeveloperMachineName(name)
	if err != nil {
		return nil, err
	}
	return p.updateDeveloperMachine(ctx, id, goqu.Record{"name": name})
}

func (p *Postgres) updateDeveloperMachine(ctx context.Context, id string, set goqu.Record) (*service.DeveloperMachine, error) {
	owner, err := developerMachineOwner(ctx)
	if err != nil {
		return nil, err
	}
	set["updated_at"] = goqu.L("clock_timestamp()")
	var row developerMachineRow
	found, err := p.goqu.Update(p.tableDeveloperMachines).Set(set).Where(goqu.Ex{"id": id, "owner_user_id": owner}).
		Returning(developerMachineColumns...).Executor().ScanStructContext(ctx, &row)
	if isUniqueViolation(err) {
		return nil, service.ErrDeveloperMachineConflict
	}
	if err != nil {
		return nil, fmt.Errorf("update computer: %w", err)
	}
	if !found {
		return nil, service.ErrDeveloperMachineNotFound
	}
	return developerMachineRecord(row), nil
}

// DeleteDeveloperMachine removes the computer. Spaces on it stay as records
// (their files are on the computer, not here) and report it as missing.
func (p *Postgres) DeleteDeveloperMachine(ctx context.Context, id string) error {
	owner, err := developerMachineOwner(ctx)
	if err != nil {
		return err
	}
	result, err := p.goqu.Delete(p.tableDeveloperMachines).Where(goqu.Ex{"id": id, "owner_user_id": owner}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("delete computer: %w", err)
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return service.ErrDeveloperMachineNotFound
	}
	return nil
}

func (p *Postgres) PairDeveloperMachine(ctx context.Context, pairingHash, credentialHash string, info service.DeveloperMachineInfo) (*service.DeveloperMachine, error) {
	if pairingHash == "" || credentialHash == "" {
		return nil, service.ErrDeveloperMachinePairingInvalid
	}
	info = info.Clean()
	var row developerMachineRow
	found, err := p.goqu.Update(p.tableDeveloperMachines).Set(goqu.Record{
		"pairing_hash": "", "pairing_expires_at": nil, "credential_hash": credentialHash,
		"os": info.OS, "arch": info.Arch, "hostname": info.Hostname, "agent_version": info.AgentVersion,
		"default_root": info.DefaultRoot, "updated_at": goqu.L("clock_timestamp()"),
	}).Where(goqu.Ex{"pairing_hash": pairingHash}, goqu.C("pairing_expires_at").Gt(goqu.L("clock_timestamp()"))).
		Returning(developerMachineColumns...).Executor().ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("pair computer: %w", err)
	}
	if !found {
		return nil, service.ErrDeveloperMachinePairingInvalid
	}
	return developerMachineRecord(row), nil
}

func (p *Postgres) AuthenticateDeveloperMachine(ctx context.Context, credentialHash string) (*service.DeveloperMachine, error) {
	if credentialHash == "" {
		return nil, service.ErrDeveloperMachineNotFound
	}
	var row developerMachineRow
	found, err := p.goqu.From(p.tableDeveloperMachines).Select(developerMachineColumns...).
		Where(goqu.Ex{"credential_hash": credentialHash}).ScanStructContext(ctx, &row)
	if err != nil {
		return nil, fmt.Errorf("authenticate computer: %w", err)
	}
	if !found {
		return nil, service.ErrDeveloperMachineNotFound
	}
	// A disabled account's computers stop working with it.
	if owner, err := p.GetAuthUserByID(ctx, row.OwnerUserID); err != nil || owner == nil || owner.Disabled {
		return nil, service.ErrDeveloperMachineNotFound
	}
	return developerMachineRecord(row), nil
}

func (p *Postgres) TouchDeveloperMachine(ctx context.Context, id string, info service.DeveloperMachineInfo) error {
	info = info.Clean()
	_, err := p.goqu.Update(p.tableDeveloperMachines).Set(goqu.Record{
		"os": info.OS, "arch": info.Arch, "hostname": info.Hostname, "agent_version": info.AgentVersion,
		"default_root": info.DefaultRoot, "last_seen_at": goqu.L("clock_timestamp()"),
	}).Where(goqu.Ex{"id": id}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("touch computer: %w", err)
	}
	return nil
}
