package nativeauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/rakunlabs/ada"
	"github.com/rakunlabs/ada/middleware/auth/identity"
	"github.com/rakunlabs/ada/middleware/auth/strategy/passkey"
	"golang.org/x/net/publicsuffix"

	"github.com/rakunlabs/at/internal/httpx"
	"github.com/rakunlabs/at/internal/service"
)

func (a *Auth) initPasskeys(host string) error {
	a.keyStore, _ = a.store.(service.AuthPasskeyStorer)
	// IP origins remain usable for password auth, but are not WebAuthn RPs.
	if a.keyStore == nil || net.ParseIP(host) != nil {
		return nil
	}
	suffix, _ := publicsuffix.PublicSuffix(host)
	if host != "localhost" && (host == suffix || host != strings.ToLower(host) || len(host) > 253) {
		return fmt.Errorf("native_auth.origin must have a canonical DNS hostname for passkeys")
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("invalid native_auth.origin DNS hostname")
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') { //nolint:staticcheck // QF1001: keep the un-negated condition readable
				return fmt.Errorf("invalid native_auth.origin DNS hostname")
			}
		}
	}
	var err error
	a.passkey, err = passkey.New(&passkey.Config{RPID: host, RPDisplayName: "AT", RPOrigins: []string{a.cfg.Origin}, UserVerification: passkey.UVRequired, ChallengeTTL: 5 * time.Minute})
	if err != nil {
		return fmt.Errorf("initialize native passkeys: %w", err)
	}
	return nil
}

func (a *Auth) registerPasskeys(mux *ada.Server, base string) {
	public := mux.Group(base + "/auth")
	if a.passkey == nil {
		return
	}
	public.POST("/passkeys/login/begin", a.passkeyLoginBegin)
	// Finish consumes before checking origin/body/session, even on invalid attempts.
	public.POST("/passkeys/login/finish", a.passkeyFinish("login"))
	public.POST("/passkeys/enroll/finish", a.passkeyFinish("enroll"))
	self := mux.Group(base + "/auth/passkeys")
	self.Use(a.Require(false))
	self.GET("", func(w http.ResponseWriter, r *http.Request) {
		keys, err := a.keyStore.ListAuthPasskeys(r.Context(), identity.FromContext(r.Context()).Subject)
		if err != nil {
			WriteError(w, 503, "passkeys unavailable")
			return
		}
		httpx.JSON(w, map[string]any{"items": keys}, 200)
	})
	self.POST("/enroll/begin", a.passkeyEnrollBegin)
	self.POST("/{id}/delete", a.passkeyDelete)
}

func (a *Auth) passkeyCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: a.sessionCookieName(r) + "_ceremony", Value: value, Path: a.session.Cookie.Path + "auth/passkeys/", HttpOnly: true, Secure: a.cookieSecure(r), SameSite: http.SameSiteStrictMode, MaxAge: maxAge}
}

func (a *Auth) savePasskeyBegin(w http.ResponseWriter, r *http.Request, c service.AuthChallenge, options any) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		WriteError(w, 503, "passkeys unavailable")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	c.Hash = SessionHash(token)
	if err := a.keyStore.SaveAuthChallenge(r.Context(), c); err != nil {
		if errors.Is(err, service.ErrAuthConflict) {
			WriteError(w, 429, "ceremony capacity reached; retry later")
		} else {
			WriteError(w, 503, "passkeys unavailable")
		}
		return
	}
	http.SetCookie(w, a.passkeyCookie(r, token, 300))
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, map[string]any{"publicKey": options}, 200)
}

func (a *Auth) passkeyRate(w http.ResponseWriter, r *http.Request) bool {
	if !a.LoginLimit.allow(a.clientIP, r) {
		w.Header().Set("Retry-After", "6")
		WriteError(w, 429, "authentication rate limit exceeded")
		return false
	}
	return true
}

func (a *Auth) passkeyReauth(w http.ResponseWriter, r *http.Request, currentPassword string) (*service.AuthUser, string) {
	if !a.passkeyRate(w, r) || !a.passwordSlot(w) {
		return nil, ""
	}
	defer func() { <-a.passwordSlots }()
	cookies := r.CookiesNamed(a.sessionCookieName(r))
	if len(cookies) != 1 {
		WriteError(w, 401, "reauthentication required")
		return nil, ""
	}
	pair, err := a.CurrentSession(r)
	if err != nil {
		WriteError(w, 401, "reauthentication required")
		return nil, ""
	}
	hash := pair.SessionID
	live, _, err := a.store.ResolveAuthSession(r.Context(), hash)
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return nil, ""
	}
	if live == nil {
		WriteError(w, 401, "reauthentication required")
		return nil, ""
	}
	u, err := a.store.GetAuthUserByID(r.Context(), live.ID)
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return nil, ""
	}
	if u != nil && !a.admitSecurityAccount(w, r, u.ID) {
		return nil, ""
	}
	if u != nil && !u.Disabled && !a.verifyCurrentPassword(w, r, u, currentPassword) {
		return nil, ""
	}
	if u == nil || u.Disabled || u.SessionVersion != live.SessionVersion {
		WriteError(w, 401, "reauthentication required")
		return nil, ""
	}
	return u, hash
}

func (a *Auth) passkeyEnrollBegin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name            string `json:"name"`
		CurrentPassword string `json:"current_password"`
		Proof           string `json:"proof"`
	}
	if !DecodeBody(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if len(req.Name) == 0 || len(req.Name) > 80 || strings.ContainsFunc(req.Name, unicode.IsControl) {
		WriteError(w, 400, "name must be 1-80 bytes without control characters")
		return
	}
	u, hash := a.passkeySecurityReauth(w, r, req.CurrentPassword, req.Proof, "passkey.enroll")
	if u == nil {
		return
	}
	keys, err := a.keyStore.ListAuthPasskeys(r.Context(), u.ID)
	if err != nil {
		WriteError(w, 503, "passkeys unavailable")
		return
	}
	if len(keys) >= 20 {
		WriteError(w, 409, "maximum 20 passkeys per user")
		return
	}
	exclude := make([]passkey.PublicKeyCredentialDescriptor, 0, len(keys))
	for _, k := range keys {
		exclude = append(exclude, passkey.PublicKeyCredentialDescriptor{Type: "public-key", ID: base64.RawURLEncoding.EncodeToString(k.Credential.ID), Transports: k.Credential.Transports})
	}
	opts, data, err := a.passkey.BeginRegistration(passkey.User{Handle: []byte(u.ID), Name: u.Username, DisplayName: u.Username}, exclude)
	if err != nil {
		WriteError(w, 503, "passkeys unavailable")
		return
	}
	a.savePasskeyBegin(w, r, service.AuthChallenge{Purpose: "enroll", UserID: u.ID, Version: u.SessionVersion, SessionHash: hash, Name: req.Name, Data: *data}, opts)
}

func (a *Auth) passkeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !a.SameOrigin(w, r) || !a.passkeyRate(w, r) {
		return
	}
	var req struct {
		Username   string `json:"username"`
		RememberMe bool   `json:"remember_me"`
	}
	if !DecodeBody(w, r, &req) {
		return
	}
	// No username: a discoverable ceremony. The authenticator picks the
	// credential and the assertion identifies the account at finish time, so
	// nothing here reads or reveals account state. A username is still accepted
	// because credentials that were not stored as discoverable (older hardware
	// keys) can only be asserted from an explicit allow list.
	challenge := service.AuthChallenge{Purpose: "login", Remember: req.RememberMe}
	var ids [][]byte
	if username := normalizeNativeUsername(req.Username); username != "" {
		u, err := a.store.GetAuthUser(r.Context(), username)
		if err != nil {
			WriteError(w, 503, "passkeys unavailable")
			return
		}
		if u == nil || u.Disabled {
			WriteError(w, 401, "passkey login unavailable; use password")
			return
		}
		if !a.admitSecurityAccount(w, r, u.ID) {
			return
		}
		keys, err := a.keyStore.ListAuthPasskeys(r.Context(), u.ID)
		if err != nil {
			WriteError(w, 503, "passkeys unavailable")
			return
		}
		if len(keys) == 0 {
			WriteError(w, 401, "passkey login unavailable; use password")
			return
		}
		ids = make([][]byte, 0, len(keys))
		for _, key := range keys {
			ids = append(ids, key.Credential.ID)
		}
		challenge.UserID, challenge.Version = u.ID, u.SessionVersion
	}
	opts, data, err := a.passkey.BeginLogin(ids)
	if err != nil {
		WriteError(w, 503, "passkeys unavailable")
		return
	}
	challenge.Data = *data
	a.savePasskeyBegin(w, r, challenge, opts)
}

func (a *Auth) passkeyFinish(purpose string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cookies := r.CookiesNamed(a.passkeyCookie(r, "", 0).Name)
		if len(cookies) != 1 || len(cookies[0].Value) != 43 {
			WriteError(w, 401, "invalid ceremony")
			return
		}
		c, err := a.keyStore.ConsumeAuthChallenge(r.Context(), SessionHash(cookies[0].Value))
		http.SetCookie(w, a.passkeyCookie(r, "", -1))
		if err != nil {
			WriteError(w, 503, "passkeys unavailable")
			return
		}
		if c == nil || c.Purpose != purpose {
			WriteError(w, 401, "invalid ceremony")
			return
		}
		if !a.SameOrigin(w, r) || !a.passkeyRate(w, r) {
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			WriteError(w, 415, "application/json required")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
		if err != nil {
			WriteError(w, 413, "invalid ceremony body")
			return
		}
		// A discoverable login ceremony has no user yet; it is resolved below
		// from the credential the authenticator actually asserted. Every other
		// ceremony names its account up front and must still match it exactly.
		var u *service.AuthUser
		if c.UserID != "" {
			u, err = a.store.GetAuthUserByID(r.Context(), c.UserID)
			if err != nil {
				WriteError(w, 503, "passkeys unavailable")
				return
			}
			if u == nil || u.Disabled || u.SessionVersion != c.Version {
				WriteError(w, 401, "invalid ceremony")
				return
			}
		} else if purpose != "login" {
			WriteError(w, 401, "invalid ceremony")
			return
		}
		if purpose == "enroll" {
			sessions := r.CookiesNamed(a.sessionCookieName(r))
			pair, resolveErr := a.CurrentSession(r)
			if len(sessions) != 1 || resolveErr != nil || pair.SessionID != c.SessionHash {
				WriteError(w, 401, "invalid ceremony session")
				return
			}
			live, _, err := a.store.ResolveAuthSession(r.Context(), c.SessionHash)
			if err != nil {
				WriteError(w, 503, "passkeys unavailable")
				return
			}
			if live == nil || live.ID != c.UserID || live.SessionVersion != c.Version {
				WriteError(w, 401, "invalid ceremony session")
				return
			}
			key, _, err := a.passkey.FinishRegistration(&c.Data, body)
			if err != nil {
				WriteError(w, 401, "invalid passkey response")
				return
			}
			// Ada obtains the credential ID from attested data. Also require the
			// browser envelope to identify that same credential, not a second ID.
			var response passkey.RegistrationResponseJSON
			_ = json.Unmarshal(body, &response)
			id := base64.RawURLEncoding.EncodeToString(key.ID)
			if response.RawID != id || response.ID != id {
				WriteError(w, 401, "invalid credential ID")
				return
			}
			if err := a.keyStore.CreateAuthPasskey(r.Context(), *c, *key); err != nil {
				if errors.Is(err, service.ErrAuthConflict) {
					WriteError(w, 409, "enrollment no longer valid or credential already registered")
				} else {
					WriteError(w, 503, "passkeys unavailable")
				}
				return
			}
			a.notifySecurity(r, u.ID, "Passkey added")
			w.WriteHeader(204)
			return
		}
		var response passkey.AssertionResponseJSON
		if json.Unmarshal(body, &response) != nil || response.ID != response.RawID {
			WriteError(w, 401, "invalid passkey response")
			return
		}
		rawID, err := base64.RawURLEncoding.DecodeString(response.RawID)
		if err != nil {
			WriteError(w, 401, "invalid passkey response")
			return
		}
		keys, version := []service.AuthPasskey(nil), c.Version
		if c.UserID != "" {
			keys, err = a.keyStore.ListAuthPasskeys(r.Context(), c.UserID)
			if err != nil {
				WriteError(w, 503, "passkeys unavailable")
				return
			}
		} else {
			// Discoverable: the asserted credential ID is unique, so it names
			// the account. The version is read now rather than at begin, where
			// it was not yet knowable; the counter update still refuses to
			// commit if it changes underneath.
			key, err := a.keyStore.GetAuthPasskeyByCredential(r.Context(), rawID)
			if err != nil {
				WriteError(w, 503, "passkeys unavailable")
				return
			}
			if key == nil {
				WriteError(w, 401, "invalid passkey response")
				return
			}
			u, err = a.store.GetAuthUserByID(r.Context(), key.UserID)
			if err != nil {
				WriteError(w, 503, "passkeys unavailable")
				return
			}
			if u == nil || u.Disabled {
				WriteError(w, 401, "invalid passkey response")
				return
			}
			if !a.admitSecurityAccount(w, r, u.ID) {
				return
			}
			keys, version = []service.AuthPasskey{*key}, u.SessionVersion
		}
		for _, key := range keys {
			if !bytes.Equal(rawID, key.Credential.ID) {
				continue
			}
			result, err := a.passkey.FinishLogin(&c.Data, &key.Credential, body)
			if err != nil {
				WriteError(w, 401, "invalid passkey response")
				return
			}
			if err := a.keyStore.AdvanceAuthPasskey(r.Context(), u.ID, key.ID, version, key.Credential.SignCount, result.NewSignCount, c.Data.Expires); err != nil {
				if errors.Is(err, service.ErrAuthConflict) {
					WriteError(w, 401, "passkey changed; restart login")
				} else {
					WriteError(w, 503, "passkeys unavailable")
				}
				return
			}
			ctx := context.WithValue(r.Context(), nativeCeremonyDeadlineContextKey{}, c.Data.Expires)
			ctx = context.WithValue(ctx, nativePasskeyVerifiedContextKey{}, result.UserVerified)
			a.finishPrimaryLogin(w, r.WithContext(ctx), u, c.Remember, "passkey")
			return
		}
		WriteError(w, 401, "invalid passkey response")
	}
}

func (a *Auth) passkeyDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		Proof           string `json:"proof"`
	}
	if !DecodeBody(w, r, &req) {
		return
	}
	u, hash := a.passkeySecurityReauth(w, r, req.CurrentPassword, req.Proof, "passkey.delete")
	if u == nil {
		return
	}
	if err := a.keyStore.DeleteAuthPasskey(r.Context(), u.ID, r.PathValue("id"), u.SessionVersion, hash); err != nil {
		if errors.Is(err, service.ErrAuthConflict) {
			WriteError(w, 409, "passkey or session no longer valid")
		} else {
			WriteError(w, 503, "passkeys unavailable")
		}
		return
	}
	a.notifySecurity(r, u.ID, "Passkey removed")
	a.clearCredentialCookies(w, r)
	w.WriteHeader(204)
}

func (a *Auth) passkeySecurityReauth(w http.ResponseWriter, r *http.Request, password, proof, purpose string) (*service.AuthUser, string) {
	if proof == "" {
		return a.passkeyReauth(w, r, password)
	}
	u, sid, err := a.securitySelf(r)
	if err == nil {
		err = a.consumeRecentAuthProof(r.Context(), u.ID, sid, u.SessionVersion, purpose, proof)
	}
	if err != nil {
		a.securityError(w, err)
		return nil, ""
	}
	return u, sid
}
