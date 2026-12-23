package nativeauth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/ada/middleware/auth/strategy/totp"
	"golang.org/x/time/rate"

	"github.com/rakunlabs/at/internal/nativeauth/nativeauthtest"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/mailer"
	"github.com/rakunlabs/at/internal/store/postgres"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

type recordingMailer struct{ sent []mailer.Message }

func (m *recordingMailer) Enabled(context.Context) bool { return true }
func (m *recordingMailer) Send(_ context.Context, v mailer.Message) error {
	m.sent = append(m.sent, v)
	return nil
}
func (m *recordingMailer) Enqueue(build func(context.Context) (mailer.Message, error)) {
	if v, err := build(context.Background()); err == nil && len(v.To) > 0 {
		m.sent = append(m.sent, v)
	}
}

type hardeningClient struct {
	t       *testing.T
	m       *Settings
	cookies map[string]*http.Cookie
}

func (c *hardeningClient) call(method, path string, body any, want int) map[string]any {
	c.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "https://at.example/at/auth/"+path, strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://at.example")
	for _, k := range c.cookies {
		r.AddCookie(k)
	}
	w := httptest.NewRecorder()
	c.m.ServeHTTP(w, r)
	if w.Code != want {
		c.t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, want, w.Body)
	}
	for _, k := range w.Result().Cookies() {
		if k.MaxAge < 0 {
			delete(c.cookies, k.Name)
		} else {
			c.cookies[k.Name] = k
		}
	}
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func (c *hardeningClient) login(user, password string) map[string]any {
	return c.call("POST", "login", map[string]any{"username": user, "password": password}, 200)
}

func (c *hardeningClient) verify(purpose, password, code string) string {
	c.t.Helper()
	begin := c.call("POST", "reauth/begin", map[string]string{"purpose": purpose, "method": "password"}, 200)
	out := c.call("POST", "reauth/finish", map[string]any{"challenge": begin["challenge"], "password": password}, 200)
	if out["mfa_required"] == true {
		if code == "" {
			c.t.Fatalf("%s asked for a code", purpose)
		}
		out = c.call("POST", "reauth/mfa", map[string]any{"challenge": out["challenge"], "code": code}, 200)
	} else if code != "" {
		c.t.Fatalf("%s did not ask for a code", purpose)
	}
	return out["proof"].(string)
}

// enroll returns the backup codes; the session ends.
func (c *hardeningClient) enroll(password string) []string {
	c.t.Helper()
	e := c.call("POST", "totp/enroll", map[string]string{"proof": c.verify("totp.enroll", password, "")}, 200)
	secret, err := totp.SecretFromBase32(e["secret"].(string))
	if err != nil {
		c.t.Fatal(err)
	}
	code, _ := totp.Default().Generate(secret, time.Now())
	out := c.call("POST", "totp/confirm", map[string]any{"enrollment": e["enrollment"], "code": code}, 200)
	var codes []string
	for _, v := range out["backup_codes"].([]any) {
		codes = append(codes, v.(string))
	}
	return codes
}

func hardeningFixture(t *testing.T) (*Settings, *postgres.Postgres, *recordingMailer, map[string]*service.AuthUser) {
	t.Helper()
	p := postgrestest.New(t, []byte(strings.Repeat("k", 32)))
	users := map[string]*service.AuthUser{}
	for _, name := range []string{"admin", "reader"} {
		u, err := p.CreateAuthUser(t.Context(), service.AuthUser{Username: name, PasswordHash: nativeauthtest.PasswordHash}, name == "admin")
		if err != nil {
			t.Fatal(err)
		}
		users[name] = u
	}
	m, err := NewSettings(t.Context(), nativeauthtest.Config(), p)
	if err != nil {
		t.Fatal(err)
	}
	mail := &recordingMailer{}
	m.SetMailer(mail)
	m.limit = NewSourceLimiter(rate.Inf, 100)
	m.native.LoginLimit = m.limit
	return m, p, mail, users
}

func client(t *testing.T, m *Settings) *hardeningClient {
	return &hardeningClient{t: t, m: m, cookies: map[string]*http.Cookie{}}
}

func TestMFARequiredPolicyPostgres(t *testing.T) {
	m, _, _, _ := hardeningFixture(t)
	pw := nativeauthtest.Password
	admin, reader := client(t, m), client(t, m)
	admin.login("admin", pw)
	reader.login("reader", pw)
	policy := func(required bool, extra map[string]any, want int) {
		t.Helper()
		body := admin.call("GET", "settings", nil, 200)
		body["mfa_required"] = required
		for k, v := range extra {
			body[k] = v
		}
		admin.call("PUT", "settings", body, want)
	}
	if admin.call("GET", "settings", nil, 200)["mfa_required"] != false {
		t.Fatal("the requirement must be off by default")
	}
	policy(true, nil, 409) // the administrator would lock themselves out
	codes := admin.enroll(pw)
	signIn := func() {
		t.Helper()
		pending := admin.login("admin", pw)
		admin.call("POST", "mfa/verify", map[string]any{"challenge": pending["challenge"], "code": codes[0]}, 200)
		codes = codes[1:]
	}
	signIn()
	policy(true, nil, 200)

	// The existing session is limited to setting up the authenticator.
	me := reader.call("GET", "me", nil, 200)
	if me["claims"].(map[string]any)["mfa_setup_required"] != true {
		t.Fatalf("missing setup claim: %v", me)
	}
	reader.call("POST", "password", map[string]string{"current_password": pw, "new_password": "another long passphrase"}, 403)
	reader.call("GET", "passkeys", nil, 403)
	reader.call("GET", "notification-email", nil, 403)
	readerCodes := reader.enroll(pw)
	pending := reader.login("reader", pw)
	done := reader.call("POST", "mfa/verify", map[string]any{"challenge": pending["challenge"], "code": readerCodes[0]}, 200)
	if _, ok := done["claims"].(map[string]any)["mfa_setup_required"]; ok {
		t.Fatal("enrolled account still limited")
	}
	reader.call("GET", "passkeys", nil, 200)

	policy(false, nil, 401)
	policy(false, map[string]any{"proof": admin.verify("settings.mfa", pw, codes[0])}, 200)
}

func TestSecondFactorCannotBeSkippedPostgres(t *testing.T) {
	m, _, _, _ := hardeningFixture(t)
	pw := nativeauthtest.Password
	c := client(t, m)
	c.login("reader", pw)
	codes := c.enroll(pw)
	pending := c.login("reader", pw)
	c.call("POST", "mfa/verify", map[string]any{"challenge": pending["challenge"], "code": codes[0]}, 200)

	c.call("POST", "password", map[string]string{"current_password": pw, "new_password": "another long passphrase"}, 403)
	c.call("POST", "passkeys/enroll/begin", map[string]string{"current_password": pw, "name": "key"}, 403)
	c.call("POST", "passkeys/missing/delete", map[string]string{"current_password": pw}, 403)

	begin := c.call("POST", "reauth/begin", map[string]string{"purpose": "password.change", "method": "password"}, 200)
	out := c.call("POST", "reauth/finish", map[string]any{"challenge": begin["challenge"], "password": pw}, 200)
	if out["proof"] != nil || out["mfa_required"] != true {
		t.Fatalf("password alone produced a proof: %v", out)
	}
	c.call("POST", "reauth/mfa", map[string]any{"challenge": out["challenge"], "code": "000000"}, 401)
	proof := c.call("POST", "reauth/mfa", map[string]any{"challenge": out["challenge"], "code": codes[1]}, 200)["proof"]
	c.call("POST", "reauth/mfa", map[string]any{"challenge": out["challenge"], "code": codes[2]}, 401)
	c.call("POST", "password", map[string]any{"proof": proof, "new_password": "another long passphrase"}, 204)
}

func TestVerificationSharesPasswordLockoutPostgres(t *testing.T) {
	m, _, _, _ := hardeningFixture(t)
	c := client(t, m)
	c.login("reader", nativeauthtest.Password)
	for i := range 5 {
		want := 401
		if i == 4 {
			want = 429
		}
		begin := c.call("POST", "reauth/begin", map[string]string{"purpose": "password.change", "method": "password"}, 200)
		c.call("POST", "reauth/finish", map[string]any{"challenge": begin["challenge"], "password": "wrong"}, want)
	}
	client(t, m).call("POST", "login", map[string]any{"username": "reader", "password": nativeauthtest.Password}, 429)
}

func TestAdministratorChangesNeedVerificationPostgres(t *testing.T) {
	m, _, _, users := hardeningFixture(t)
	pw := nativeauthtest.Password
	c := client(t, m)
	c.login("admin", pw)
	reset := "users/" + users["reader"].ID + "/password"
	c.call("POST", reset, map[string]string{"password": "another long passphrase"}, 401)
	c.call("POST", reset, map[string]string{"password": "another long passphrase", "proof": c.verify("password.change", pw, "")}, 401)
	c.call("POST", reset, map[string]string{"password": "another long passphrase", "proof": c.verify("user.password", pw, "")}, 204)
	c.call("POST", "users", map[string]any{"username": "second", "password": "another long passphrase", "admin": true}, 401)
	c.call("POST", "users", map[string]any{"username": "second", "password": "another long passphrase", "admin": true, "proof": c.verify("user.admin", pw, "")}, 201)
	c.call("POST", "users", map[string]any{"username": "third", "password": "another long passphrase"}, 201)
	c.call("POST", "users", map[string]any{"username": "fourth", "password": "Password123"}, 400)
}

// The purpose names used to differ from the ones proofs are issued for, so
// every link and unlink was refused.
func TestIdentityLinkAcceptsItsProofPostgres(t *testing.T) {
	m, _, _, _ := hardeningFixture(t)
	c := client(t, m)
	c.login("reader", nativeauthtest.Password)
	begin := func(proof string, want int) {
		t.Helper()
		c.call("POST", "external/missing/begin", map[string]string{"purpose": "link", "recent_proof": proof}, want)
	}
	begin("", 401)
	proof := c.verify("identity.link", nativeauthtest.Password, "")
	b, _ := json.Marshal(map[string]string{"purpose": "link", "recent_proof": proof})
	r := httptest.NewRequest("POST", "https://at.example/at/auth/external/missing/begin", strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://at.example")
	for _, k := range c.cookies {
		r.AddCookie(k)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	if w.Code == 401 {
		t.Fatalf("valid proof refused: %s", w.Body)
	}
}

func TestSecurityNoticesPostgres(t *testing.T) {
	m, p, mail, users := hardeningFixture(t)
	pw := nativeauthtest.Password
	c := client(t, m)
	c.login("reader", pw)
	if len(mail.sent) != 0 {
		t.Fatalf("mail without an address: %+v", mail.sent)
	}
	begin := func(email string) string {
		t.Helper()
		return c.call("POST", "notification-email/begin", map[string]string{"proof": c.verify("email.change", pw, ""), "email": email}, 200)["challenge"].(string)
	}
	c.call("POST", "notification-email/begin", map[string]string{"proof": c.verify("email.change", pw, ""), "email": "a@b.c\r\nBcc: x@y.z"}, 400)
	challenge := begin("reader@example.com")
	code := regexp.MustCompile(`\b\d{8}\b`).FindString(mail.sent[0].Text)
	if mail.sent[0].To[0] != "reader@example.com" || code == "" {
		t.Fatalf("confirmation: %+v", mail.sent)
	}
	c.call("POST", "notification-email/confirm", map[string]string{"challenge": challenge, "code": "x"}, 401)
	if contact, _ := p.GetAuthContact(t.Context(), users["reader"].ID); contact.Address() != "" {
		t.Fatal("unconfirmed address stored")
	}
	c.call("POST", "notification-email/confirm", map[string]string{"challenge": challenge, "code": code}, 204)

	mail.sent = nil
	c.login("reader", pw) // same browser
	if len(mail.sent) != 0 {
		t.Fatalf("known browser reported: %+v", mail.sent)
	}
	other := client(t, m)
	other.login("reader", pw)
	if len(mail.sent) != 1 || !strings.Contains(mail.sent[0].Subject, "New sign-in") || !strings.Contains(mail.sent[0].Text, "192.0.2.1") {
		t.Fatalf("new browser: %+v", mail.sent)
	}

	// The previous address hears about its replacement.
	mail.sent = nil
	challenge = begin("new@example.com")
	code = regexp.MustCompile(`\b\d{8}\b`).FindString(mail.sent[0].Text)
	c.call("POST", "notification-email/confirm", map[string]string{"challenge": challenge, "code": code}, 204)
	if len(mail.sent) != 2 || mail.sent[1].To[0] != "reader@example.com" {
		t.Fatalf("replacement notice: %+v", mail.sent)
	}
	c.call("POST", "password", map[string]string{"current_password": pw, "new_password": "another long passphrase"}, 204)
	if last := mail.sent[len(mail.sent)-1]; last.To[0] != "new@example.com" || !strings.Contains(last.Subject, "Password changed") {
		t.Fatalf("password notice: %+v", last)
	}
}

func TestLoginLimitIsPerSource(t *testing.T) {
	l := NewSourceLimiter(rate.Every(time.Minute), 2)
	now := time.Now()
	key := func(s string) string { return loginSourceKey(netip.MustParseAddr(s)) }
	for range 2 {
		if !l.allowKey(key("192.0.2.1"), now) {
			t.Fatal("burst refused")
		}
	}
	if l.allowKey(key("192.0.2.1"), now) {
		t.Fatal("limit not applied")
	}
	if !l.allowKey(key("192.0.2.2"), now) {
		t.Fatal("one address exhausted another's attempts")
	}
	if key("2001:db8::1") != key("2001:db8::ffff") || key("2001:db8::1") == key("2001:db8:0:1::1") {
		t.Fatal("IPv6 must be limited per /64")
	}
}

func TestWeakPassword(t *testing.T) {
	if len(commonPasswords()) < 40000 {
		t.Fatalf("list has %d entries", len(commonPasswords()))
	}
	for _, tt := range []struct {
		user, password string
		weak           bool
	}{
		{"ada", "password1", true}, {"ada", "PASSWORD1", true}, {"ada", "galatasaray", true},
		{"adalovelace", "AdaLovelace2026!", true}, {"adalovelace", "adalovelace", true},
		{"ada", "ada likes long trains", false}, {"", "correct battery horse", false},
	} {
		if got := weakPassword(tt.user, tt.password) != ""; got != tt.weak {
			t.Errorf("%s/%s: weak=%v", tt.user, tt.password, got)
		}
	}
}
