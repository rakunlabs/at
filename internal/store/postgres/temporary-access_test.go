package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

func TestTemporaryAccessPostgres(t *testing.T) {
	p, ctx, w, _ := workspaceFixture(t)
	bob := workspaceUser(t, p, "bob")
	carol := workspaceUser(t, p, "carol")
	dave := workspaceUser(t, p, "dave")
	workspaceMember(t, p, ctx, w.ID, bob, "member")
	workspaceMember(t, p, ctx, w.ID, carol, "member")
	workspaceMember(t, p, ctx, w.ID, dave, "viewer")
	week := time.Now().Add(7 * 24 * time.Hour)
	workspace := service.AccessResource{WorkspaceID: w.ID}

	resolve := func(u string) (service.AccessPrincipal, service.EffectiveAccess) {
		t.Helper()
		a, report, err := p.ResolveWorkspaceAccess(ctx, w.ID, u, "")
		if err != nil {
			t.Fatal(err)
		}
		return a, report
	}
	as := func(u string) context.Context {
		a, _ := resolve(u)
		return service.WithAccessPrincipal(ctx, a)
	}

	before, _ := resolve(bob.ID)
	g, err := p.GrantTemporaryAccess(ctx, service.TemporaryAccessGrant{UserID: bob.ID, Kind: service.TemporaryAccessRole, Role: "admin", Reason: "on-call week", ExpiresAt: week})
	if err != nil {
		t.Fatal(err)
	}
	a, report := resolve(bob.ID)
	if a.Role != "admin" || a.BaseRole != "member" || !a.TemporaryAccess || !a.Allows("members.manage", workspace) {
		t.Fatalf("elevation not applied: %+v", a)
	}
	if a.MembershipVersion <= before.MembershipVersion {
		t.Fatal("grant did not bump membership version")
	}
	if len(report.Temporary) != 1 || report.BaseRole != "member" {
		t.Fatalf("report missing temporary grant: %+v", report)
	}

	t.Run("rules", func(t *testing.T) {
		cases := []struct {
			name string
			ctx  context.Context
			g    service.TemporaryAccessGrant
			want error
		}{
			{"self", as(carol.ID), service.TemporaryAccessGrant{UserID: carol.ID, Kind: "role", Role: "admin", ExpiresAt: week}, service.ErrAccessDenied},
			{"owner", ctx, service.TemporaryAccessGrant{UserID: carol.ID, Kind: "role", Role: "owner", ExpiresAt: week}, service.ErrAccessDenied},
			{"not higher", ctx, service.TemporaryAccessGrant{UserID: carol.ID, Kind: "role", Role: "member", ExpiresAt: week}, service.ErrWorkspaceConflict},
			{"too long", ctx, service.TemporaryAccessGrant{UserID: carol.ID, Kind: "role", Role: "admin", ExpiresAt: time.Now().Add(100 * 24 * time.Hour)}, service.ErrWorkspaceConflict},
			{"member cannot grant", as(carol.ID), service.TemporaryAccessGrant{UserID: dave.ID, Kind: "role", Role: "member", ExpiresAt: week}, service.ErrAccessDenied},
			// Temporary authority cannot hand out more than the actor's stored role.
			{"elevated actor capped", as(bob.ID), service.TemporaryAccessGrant{UserID: dave.ID, Kind: "role", Role: "admin", ExpiresAt: week}, service.ErrAccessDenied},
		}
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				if _, err := p.GrantTemporaryAccess(tt.ctx, tt.g); !errors.Is(err, tt.want) {
					t.Fatalf("got %v, want %v", err, tt.want)
				}
			})
		}
		// The elevated actor may still grant up to their own stored role.
		if _, err := p.GrantTemporaryAccess(as(bob.ID), service.TemporaryAccessGrant{UserID: dave.ID, Kind: "role", Role: "member", ExpiresAt: week}); err != nil {
			t.Fatalf("grant within base role: %v", err)
		}
	})

	t.Run("cannot become permanent", func(t *testing.T) {
		bobCtx := as(bob.ID)
		if err := p.SetWorkspaceMember(bobCtx, service.WorkspaceMembership{WorkspaceID: w.ID, UserID: bob.ID, Role: "admin", Status: "active"}); !errors.Is(err, service.ErrAccessDenied) {
			t.Fatalf("self promotion: %v", err)
		}
		if err := p.SetWorkspaceMember(bobCtx, service.WorkspaceMembership{WorkspaceID: w.ID, UserID: carol.ID, Role: "admin", Status: "active"}); !errors.Is(err, service.ErrAccessDenied) {
			t.Fatalf("promotion by proxy: %v", err)
		}
	})

	t.Run("permission bundle", func(t *testing.T) {
		b, err := p.SavePermission(ctx, service.PermissionBundle{Key: "tokens", Name: "Tokens", Keys: []string{"credentials.manage"}})
		if err != nil {
			t.Fatal(err)
		}
		if a, _ := resolve(dave.ID); a.Allows("credentials.manage", workspace) {
			t.Fatal("precondition")
		}
		pg, err := p.GrantTemporaryAccess(ctx, service.TemporaryAccessGrant{UserID: dave.ID, Kind: "permission", PermissionID: b.ID, ExpiresAt: week})
		if err != nil {
			t.Fatal(err)
		}
		if a, _ := resolve(dave.ID); !a.Allows("credentials.manage", workspace) {
			t.Fatal("bundle not applied")
		}
		if err = p.SetUserPermissions(as(dave.ID), dave.ID, []string{b.ID}); !errors.Is(err, service.ErrAccessDenied) {
			t.Fatalf("self permanent bundle: %v", err)
		}
		// Others cannot end it without authority; the holder may give it up.
		if err = p.RevokeTemporaryAccess(as(carol.ID), pg.ID); !errors.Is(err, service.ErrAccessDenied) {
			t.Fatalf("foreign revoke: %v", err)
		}
		if err = p.RevokeTemporaryAccess(as(dave.ID), pg.ID); err != nil {
			t.Fatal(err)
		}
		if a, _ := resolve(dave.ID); a.Allows("credentials.manage", workspace) {
			t.Fatal("revoked bundle still applies")
		}
	})

	t.Run("extend and list", func(t *testing.T) {
		later := time.Now().Add(14 * 24 * time.Hour)
		if _, err := p.ExtendTemporaryAccess(as(bob.ID), g.ID, later); !errors.Is(err, service.ErrAccessDenied) {
			t.Fatalf("self extend: %v", err)
		}
		got, err := p.ExtendTemporaryAccess(ctx, g.ID, later)
		if err != nil || got.ExpiresAt.Sub(later).Abs() > time.Second {
			t.Fatalf("extend: %+v %v", got, err)
		}
		items, err := p.ListTemporaryAccess(ctx, bob.ID)
		if err != nil || len(items) != 1 || items[0].Reason != "on-call week" {
			t.Fatalf("list: %+v %v", items, err)
		}
		mine, err := p.ListMyTemporaryAccess(as(bob.ID))
		if err != nil || len(mine) != 1 {
			t.Fatalf("mine: %+v %v", mine, err)
		}
	})

	t.Run("temporary bundle cannot mint lasting authority", func(t *testing.T) {
		power, err := p.SavePermission(ctx, service.PermissionBundle{Key: "power", Name: "Power", Keys: []string{"permissions.read", "permissions.manage", "credentials.manage"}})
		if err != nil {
			t.Fatal(err)
		}
		creds, err := p.SavePermission(ctx, service.PermissionBundle{Key: "creds", Name: "Creds", Keys: []string{"credentials.manage"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.GrantTemporaryAccess(ctx, service.TemporaryAccessGrant{UserID: carol.ID, Kind: "permission", PermissionID: power.ID, ExpiresAt: week}); err != nil {
			t.Fatal(err)
		}
		carolCtx := as(carol.ID)
		if mine, err := p.ListMyTemporaryAccess(carolCtx); err != nil || len(mine) != 1 || mine[0].PermissionName != "Power" {
			t.Fatalf("holder should see the bundle name: %+v %v", mine, err)
		}
		if a, _ := resolve(carol.ID); !a.Allows("permissions.manage", workspace) || !a.Allows("credentials.manage", workspace) {
			t.Fatal("precondition: carol should manage permissions")
		}
		if err = p.SetUserPermissions(carolCtx, dave.ID, []string{creds.ID}); !errors.Is(err, service.ErrAccessDenied) {
			t.Fatalf("permanent bundle from temporary authority: %v", err)
		}
		if _, err = p.SavePermission(carolCtx, service.PermissionBundle{Key: "sneaky", Name: "Sneaky", Keys: []string{"credentials.manage"}}); !errors.Is(err, service.ErrAccessDenied) {
			t.Fatalf("bundle definition from temporary authority: %v", err)
		}
		// Time-bounded delegation of the same bundle stays allowed.
		if _, err = p.GrantTemporaryAccess(carolCtx, service.TemporaryAccessGrant{UserID: dave.ID, Kind: "permission", PermissionID: creds.ID, ExpiresAt: week}); err != nil {
			t.Fatalf("temporary delegation: %v", err)
		}
	})

	t.Run("expiry", func(t *testing.T) {
		v, _ := resolve(bob.ID)
		// Move the grant into the past, as the clock would.
		if _, err := p.goqu.Update(p.workspaceTable("workspace_temporary_grants")).Set(goqu.Record{"expires_at": goqu.L("now() - interval '1 second'")}).Where(goqu.Ex{"id": g.ID}).Executor().ExecContext(ctx); err != nil {
			t.Fatal(err)
		}
		// Effective at once, before any sweep.
		if a, _ := resolve(bob.ID); a.Role != "member" || a.Allows("members.manage", workspace) || a.TemporaryAccess {
			t.Fatalf("expired elevation still applies: %+v", a)
		}
		n, err := p.ExpireTemporaryAccess(t.Context())
		if err != nil || n != 1 {
			t.Fatalf("sweep: %d %v", n, err)
		}
		if a, _ := resolve(bob.ID); a.MembershipVersion <= v.MembershipVersion {
			t.Fatal("sweep did not bump membership version")
		}
		if items, _ := p.ListTemporaryAccess(ctx, bob.ID); len(items) != 0 {
			t.Fatalf("expired grant listed: %+v", items)
		}
	})
}
