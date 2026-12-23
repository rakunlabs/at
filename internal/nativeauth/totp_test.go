package nativeauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/ada"

	"github.com/rakunlabs/at/internal/nativeauth/nativeauthtest"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

// Without an installation key the factor secret cannot be stored. The correct
// password used to be answered with a bare 503 that read as a wrong password.
func TestTOTPEnrollWithoutEncryptionKeyPostgres(t *testing.T) {
	p := postgrestest.New(t, nil)
	a, err := New(nativeauthtest.Config(), p)
	if err != nil {
		t.Fatal(err)
	}
	mux := ada.New()
	a.Register(mux, "/at")
	if _, err := p.CreateAuthUser(t.Context(), service.AuthUser{Username: "reader", PasswordHash: nativeauthtest.PasswordHash}, false); err != nil {
		t.Fatal(err)
	}
	cookies := map[string]*http.Cookie{}
	call := func(path, body string, want int) map[string]any {
		t.Helper()
		var list []*http.Cookie
		for _, c := range cookies {
			list = append(list, c)
		}
		w := nativeauthtest.PasskeyRequest(mux, "/at/auth/"+path, body, a.cfg.Origin, list...)
		if w.Code != want {
			t.Fatalf("%s: %d want %d: %s", path, w.Code, want, w.Body)
		}
		for _, c := range w.Result().Cookies() {
			cookies[c.Name] = c
		}
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	call("login", `{"username":"reader","password":"`+nativeauthtest.Password+`"}`, 200)
	r := httptest.NewRequest("GET", "/at/auth/totp/status", nil)
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"available":false`) {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
	begin := call("reauth/begin", `{"purpose":"totp.enroll","method":"password"}`, 200)
	proof := call("reauth/finish", `{"challenge":"`+begin["challenge"].(string)+`","password":"`+nativeauthtest.Password+`"}`, 200)
	out := call("totp/enroll", `{"proof":"`+proof["proof"].(string)+`"}`, 409)
	if message, _ := out["message"].(string); !strings.Contains(message, "encryption key") {
		t.Fatalf("unhelpful refusal: %q", message)
	}
}
