package postgres

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

func TestMailSettingsPersistenceAndRotation(t *testing.T) {
	p := newTestStore(t, bytes.Repeat([]byte{1}, 32))
	s, err := p.GetMailSettings(t.Context())
	if err != nil || s.Enabled || s.Version != 0 {
		t.Fatalf("default: %+v %v", s, err)
	}
	s.Enabled, s.From = true, "at@example.com"
	s.SMTP.Host, s.SMTP.Username, s.SMTP.Password = "smtp.example.com", "user", "smtp-secret"
	saved, err := p.SaveMailSettings(t.Context(), *s)
	if err != nil || saved.Version != 1 {
		t.Fatalf("save: %+v %v", saved, err)
	}
	if _, err := p.SaveMailSettings(t.Context(), *s); !errors.Is(err, service.ErrMailConflict) {
		t.Fatalf("stale save: %v", err)
	}
	var raw string
	if _, err := p.goqu.From(p.authSecurityTable("mail_settings")).Select("config").ScanValContext(t.Context(), &raw); err != nil || strings.Contains(raw, "smtp-secret") {
		t.Fatalf("stored in clear text: %v", err)
	}
	if err := p.RotateEncryptionKey(t.Context(), bytes.Repeat([]byte{2}, 32)); err != nil {
		t.Fatal(err)
	}
	got, err := p.GetMailSettings(t.Context())
	if err != nil || got.SMTP.Password != "smtp-secret" || got.Version != 1 {
		t.Fatalf("after rotation: %+v %v", got, err)
	}
}

func TestAuthNotificationStore(t *testing.T) {
	p := newTestStore(t, bytes.Repeat([]byte{1}, 32))
	u, err := p.CreateAuthUser(t.Context(), service.AuthUser{Username: "reader", PasswordHash: "hash"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, true} {
		known, err := p.RememberAuthDevice(t.Context(), u.ID, "device")
		if err != nil || known != want {
			t.Fatalf("device %d: %v %v", i, known, err)
		}
	}
	enrolled, err := p.AuthFactorEnrolled(t.Context(), u.ID)
	if err != nil || enrolled {
		t.Fatalf("factor: %v %v", enrolled, err)
	}
	email := "reader@example.com"
	if err := p.UpdateAuthSecurity(t.Context(), u.ID, "", -1, func(s *service.AuthSecurityUpdate) error {
		s.State.Secret, s.NotifyEmail = "factor", &email
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if enrolled, err = p.AuthFactorEnrolled(t.Context(), u.ID); err != nil || !enrolled {
		t.Fatalf("factor: %v %v", enrolled, err)
	}
	c, err := p.GetAuthContact(t.Context(), u.ID)
	if err != nil || c.Address() != email || c.Username != "reader" {
		t.Fatalf("contact: %+v %v", c, err)
	}
	if c, err := p.GetAuthContact(t.Context(), "missing"); err != nil || c != nil {
		t.Fatalf("missing contact: %+v %v", c, err)
	}
}

func TestNodeConfigSecretsAreKeptOnlyForTheSameServer(t *testing.T) {
	p := newTestStore(t, bytes.Repeat([]byte{1}, 32))
	ctx := service.WithLegacyWorkspaceAccess(t.Context())
	c, err := p.CreateNodeConfig(ctx, service.NodeConfig{Name: "mail", Type: "email", Data: `{"host":"smtp.example.com","port":587,"username":"u","password":"pw"}`})
	if err != nil {
		t.Fatal(err)
	}
	update := func(data string) (service.EmailServerConfig, error) {
		t.Helper()
		got, err := p.UpdateNodeConfig(ctx, c.ID, service.NodeConfig{Name: "mail", Type: "email", Data: data})
		if err != nil {
			return service.EmailServerConfig{}, err
		}
		return service.ParseEmailServer(got.Data)
	}
	for _, data := range []string{
		`{"host":"smtp.example.com","port":587,"username":"u2"}`,
		`{"host":"smtp.example.com","port":587,"username":"u2","password":"***"}`,
	} {
		if got, err := update(data); err != nil || got.Password != "pw" || got.Username != "u2" {
			t.Fatalf("%s: %+v %v", data, got, err)
		}
	}
	if _, err := update(`{"host":"evil.example.com","port":587,"username":"u"}`); !errors.Is(err, service.ErrInvalidNodeConfig) {
		t.Fatalf("stored password would go to another server: %v", err)
	}
	if _, err := update(`{"host":"smtp.example.com","port":587,"allowed_recipients":["*@x.com"]}`); !errors.Is(err, service.ErrInvalidNodeConfig) {
		t.Fatalf("wildcard recipient: %v", err)
	}
	if got, err := update(`{"host":"smtp.example.com","port":587,"password":""}`); err != nil || got.Password != "" {
		t.Fatalf("remove password: %+v %v", got, err)
	}
}

func TestRotationCoversSecretColumns(t *testing.T) {
	key1, key2, lost := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{9}, 32)
	p := newTestStore(t, lost)
	ctx := service.WithLegacyWorkspaceAccess(t.Context())
	// A value left behind by an earlier version must not block rotation.
	if _, err := p.CreateVariable(ctx, service.Variable{Key: "lost", Value: "x", Secret: true}); err != nil {
		t.Fatal(err)
	}
	p.SetEncryptionKey(key1)
	v, err := p.CreateVariable(ctx, service.Variable{Key: "token", Value: "secret", Secret: true})
	if err != nil {
		t.Fatal(err)
	}
	n, err := p.CreateNodeConfig(ctx, service.NodeConfig{Name: "mail", Type: "email", Data: `{"host":"h","password":"pw","api_key":"ak"}`})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SetUserPreference(ctx, service.UserPreference{UserID: "u", Key: "k", Value: []byte(`{"a":"b"}`), Secret: true}); err != nil {
		t.Fatal(err)
	}
	for _, key := range [][]byte{key2, nil, key1} {
		if err := p.RotateEncryptionKey(ctx, key); err != nil {
			t.Fatal(err)
		}
		if got, err := p.GetVariable(ctx, v.ID); err != nil || got.Value != "secret" {
			t.Fatalf("variable: %+v %v", got, err)
		}
		got, err := p.GetNodeConfig(ctx, n.ID)
		if err != nil {
			t.Fatal(err)
		}
		if c, err := service.ParseEmailServer(got.Data); err != nil || c.Password != "pw" || c.APIKey != "ak" {
			t.Fatalf("node config: %+v %v", c, err)
		}
		pref, err := p.GetUserPreference(ctx, "u", "k")
		if err != nil || strings.ReplaceAll(string(pref.Value), " ", "") != `{"a":"b"}` {
			t.Fatalf("preference: %+v %v", pref, err)
		}
		var raw string
		if _, err := p.goqu.From(p.tableVariables).Select("value").Where(goqu.Ex{"id": v.ID}).ScanValContext(ctx, &raw); err != nil || (raw == "secret") != (key == nil) {
			t.Fatalf("stored form: %q %v", raw, err)
		}
	}
}
