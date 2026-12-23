package postgres

import (
	"context"
	"fmt"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

var (
	_ service.AuthNotificationStorer = (*Postgres)(nil)
	_ service.AuthFactorReader       = (*Postgres)(nil)
)

// AuthFactorEnrolled reports whether the account has an active authenticator.
// The secret itself is not read.
func (p *Postgres) AuthFactorEnrolled(ctx context.Context, userID string) (bool, error) {
	var enrolled bool
	if _, err := p.goqu.From(p.authSecurityTable("auth_security")).Select(goqu.L("COALESCE(data->>'Secret', '') <> ''")).Where(goqu.Ex{"user_id": userID}).ScanValContext(ctx, &enrolled); err != nil {
		return false, fmt.Errorf("read authenticator state: %w", err)
	}
	return enrolled, nil
}

func (p *Postgres) GetAuthContact(ctx context.Context, userID string) (*service.AuthContact, error) {
	var c service.AuthContact
	found, err := p.goqu.From(p.tableAuthUsers).Select("username", "notify_email").Where(goqu.Ex{"id": userID}).ScanStructContext(ctx, &c)
	if err != nil {
		return nil, fmt.Errorf("get account contact: %w", err)
	}
	if !found {
		return nil, nil
	}
	if _, err := p.goqu.From(p.externalTable("auth_identity_links")).Select("email").Where(goqu.Ex{"user_id": userID, "email_verified": true}, goqu.I("email").Neq("")).Order(goqu.I("id").Asc()).Limit(1).ScanValContext(ctx, &c.ProviderEmail); err != nil {
		return nil, fmt.Errorf("get account identity email: %w", err)
	}
	return &c, nil
}

func (p *Postgres) RememberAuthDevice(ctx context.Context, userID, deviceHash string) (bool, error) {
	var added bool
	if _, err := p.goqu.Insert(p.authSecurityTable("auth_known_devices")).Rows(goqu.Record{"user_id": userID, "device_hash": deviceHash}).
		OnConflict(goqu.DoUpdate("user_id, device_hash", goqu.Record{"last_seen": goqu.L("clock_timestamp()")})).
		Returning(goqu.L("(xmax = 0)")).Executor().ScanValContext(ctx, &added); err != nil {
		return false, fmt.Errorf("remember sign-in device: %w", err)
	}
	return !added, nil
}
