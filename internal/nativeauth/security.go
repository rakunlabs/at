package nativeauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/rakunlabs/ada"
	"github.com/rakunlabs/ada/middleware/auth/strategy/totp"

	"github.com/rakunlabs/at/internal/httpx"
	"github.com/rakunlabs/at/internal/service"
)

type nativeMFAContextKey struct{}
type nativeMFAEvidence struct{ Challenge, Binding, Code string }

// nativePasskeyVerifiedContextKey marks a sign-in whose passkey assertion was
// just checked with user verification. Possession plus PIN or biometric is
// already two factors, so such a sign-in is not asked for a code. Only the
// passkey login ceremony may set it.
type nativePasskeyVerifiedContextKey struct{}

func passkeyVerified(ctx context.Context) bool {
	verified, _ := ctx.Value(nativePasskeyVerifiedContextKey{}).(bool)
	return verified
}

func securityToken(userID string) (string, string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("generate security token: %w", err)
	}
	raw := userID + "." + base64.RawURLEncoding.EncodeToString(b[:])
	return raw, SessionHash(raw), nil
}

func securityTokenUser(raw string) string {
	user, token, ok := strings.Cut(raw, ".")
	if !ok || len(user) != 26 || len(token) != 43 {
		return ""
	}
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) != 32 {
		return ""
	}
	return user
}

func (a *Auth) securityCookie(r *http.Request, raw string, age int) *http.Cookie {
	return &http.Cookie{Name: a.sessionCookieName(r) + "_security", Value: raw, Path: a.session.Cookie.Path + "auth/", HttpOnly: true, Secure: a.cookieSecure(r), SameSite: http.SameSiteStrictMode, MaxAge: age}
}

func (a *Auth) securityBinding(r *http.Request) string {
	cs := r.CookiesNamed(a.securityCookie(r, "", 0).Name)
	if len(cs) != 1 || len(cs[0].Value) != 43 {
		return ""
	}
	return SessionHash(cs[0].Value)
}

func (a *Auth) ensureSecurityBinding(w http.ResponseWriter, r *http.Request) (string, error) {
	if binding := a.securityBinding(r); binding != "" {
		http.SetCookie(w, a.securityCookie(r, r.CookiesNamed(a.securityCookie(r, "", 0).Name)[0].Value, 900))
		return binding, nil
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	raw := base64.RawURLEncoding.EncodeToString(b[:])
	http.SetCookie(w, a.securityCookie(r, raw, 900))
	return SessionHash(raw), nil
}

func securityAttempt(u *service.AuthSecurityUpdate) bool {
	if !u.State.Window.Add(5 * time.Minute).After(u.Now) {
		u.State.Window = u.Now
		u.State.Attempts = 0
	}
	u.State.Attempts++
	return u.State.Attempts <= 60
}

func (a *Auth) admitSecurityAccount(w http.ResponseWriter, r *http.Request, userID string) bool {
	if a.security == nil {
		return true
	}
	allowed := false
	err := a.security.UpdateAuthSecurity(r.Context(), userID, "", -1, func(u *service.AuthSecurityUpdate) error { allowed = securityAttempt(u); return nil })
	if err != nil {
		a.securityError(w, err)
		return false
	}
	if !allowed {
		WriteError(w, 429, "authentication rate limit exceeded")
		return false
	}
	return true
}

func securityTransaction(u *service.AuthSecurityUpdate, raw, binding, purpose string) *service.AuthTransaction {
	hash := SessionHash(raw)
	for i := range u.State.Transactions {
		c := &u.State.Transactions[i]
		if c.Hash == hash && c.Binding == binding && c.Purpose == purpose && c.Version == u.User.SessionVersion && c.Expires.After(u.Now) && c.Attempts < 5 {
			if u.Deadline.IsZero() || c.Expires.Before(u.Deadline) {
				u.Deadline = c.Expires
			}
			return c
		}
	}
	return nil
}

func verifySecurityCode(s *service.AuthSecurityState, code string, now time.Time) bool {
	if s.Secret == "" {
		return false
	}
	if len(code) == 6 {
		secret, err := totp.SecretFromBase32(s.Secret)
		if err != nil {
			return false
		}
		cfg := totp.Default()
		cfg.Skew = 0
		step := now.Unix() / 30
		for delta := int64(-1); delta <= 1; delta++ {
			candidate := step + delta
			if candidate <= s.LastStep {
				continue
			}
			want, err := cfg.Generate(secret, time.Unix(candidate*30, 0))
			if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
				s.LastStep = candidate
				return true
			}
		}
		return false
	}
	hash := SessionHash(strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", "")))
	for i, want := range s.BackupHashes {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(want)) == 1 {
			s.BackupHashes = append(s.BackupHashes[:i], s.BackupHashes[i+1:]...)
			return true
		}
	}
	return false
}

func newBackupCodes() ([]string, []string, error) {
	codes := make([]string, 10)
	hashes := make([]string, 10)
	for i := range codes {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, nil, err
		}
		codes[i] = fmt.Sprintf("%X", b[:])
		hashes[i] = SessionHash(codes[i])
	}
	return codes, hashes, nil
}

func securityAudit(action, user, outcome string) {
	slog.Info("account security", "action", action, "user_id", user, "outcome", outcome)
}

func (a *Auth) securityError(w http.ResponseWriter, err error) {
	if errors.Is(err, service.ErrAuthConflict) {
		WriteError(w, 401, "invalid or expired security request")
	} else if errors.Is(err, service.ErrAuthEncryptionRequired) {
		WriteError(w, 409, "authenticator setup needs an installation encryption key; ask an administrator to set store.encryption_key and restart AT")
	} else {
		slog.Error("account security failed", "error", err.Error())
		WriteError(w, 503, "account security unavailable")
	}
}

func (a *Auth) createCompletedSession(ctx context.Context, s service.AuthSession) error {
	if a.security == nil {
		return a.store.CreateAuthSession(ctx, s)
	}
	var rejected bool
	err := a.security.UpdateAuthSecurity(ctx, s.UserID, "", s.Version, func(u *service.AuthSecurityUpdate) error {
		if u.State.Secret != "" && !passkeyVerified(ctx) {
			e, ok := ctx.Value(nativeMFAContextKey{}).(nativeMFAEvidence)
			if !ok {
				return service.ErrAuthConflict
			}
			c := securityTransaction(u, e.Challenge, e.Binding, "mfa")
			if !securityAttempt(u) || c == nil || c.Generation != u.State.Generation {
				rejected = true
				return nil
			}
			c.Attempts++
			if !verifySecurityCode(&u.State, e.Code, u.Now) {
				rejected = true
				return nil
			}
			deadline := c.Expires
			c.Expires = u.Now
			s.Remember = c.Remember
			s.AdmissionDeadline = deadline
		}
		u.Session = &s
		return nil
	})
	if err == nil && rejected {
		securityAudit("mfa", s.UserID, "rejected")
		return service.ErrAuthConflict
	}
	if _, ok := ctx.Value(nativeMFAContextKey{}).(nativeMFAEvidence); ok {
		outcome := "success"
		if err != nil {
			outcome = "rejected"
		}
		securityAudit("mfa", s.UserID, outcome)
	}
	return err
}

func (a *Auth) finishPrimaryLogin(w http.ResponseWriter, r *http.Request, user *service.AuthUser, remember bool, method string) {
	w.Header().Set("Cache-Control", "no-store")
	if a.security == nil {
		a.finishCompletedLogin(w, r, user, remember)
		return
	}
	raw, hash, err := securityToken(user.ID)
	if err != nil {
		a.securityError(w, err)
		return
	}
	pending := false
	err = a.security.UpdateAuthSecurity(r.Context(), user.ID, "", user.SessionVersion, func(u *service.AuthSecurityUpdate) error {
		if deadline, _ := r.Context().Value(nativeCeremonyDeadlineContextKey{}).(time.Time); !deadline.IsZero() {
			if !deadline.After(u.Now) {
				return service.ErrAuthConflict
			}
			if u.Deadline.IsZero() || deadline.Before(u.Deadline) {
				u.Deadline = deadline
			}
		}
		if u.State.Secret == "" || passkeyVerified(r.Context()) {
			return nil
		}
		binding, err := a.ensureSecurityBinding(w, r)
		if err != nil {
			return err
		}
		if !securityAttempt(u) || len(u.State.Transactions) >= 20 {
			return service.ErrAuthConflict
		}
		u.State.Transactions = append(u.State.Transactions, service.AuthTransaction{Hash: hash, Binding: binding, Purpose: "mfa", Method: method, Version: user.SessionVersion, Generation: u.State.Generation, Remember: remember, Expires: u.Now.Add(5 * time.Minute)})
		pending = true
		return nil
	})
	if err != nil {
		a.securityError(w, err)
		return
	}
	if pending {
		if err := a.revokeCookies(r); err != nil {
			a.securityError(w, err)
			return
		}
		a.clearCredentialCookies(w, r)
		httpx.JSON(w, map[string]any{"mfa_required": true, "challenge": raw, "expires_in": 300, "methods": []string{"totp", "backup_code"}}, 200)
		return
	}
	a.finishCompletedLogin(w, r, user, remember)
}

func (a *Auth) mfaVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.SameOrigin(w, r) {
		return
	}
	var req struct {
		Challenge string `json:"challenge"`
		Code      string `json:"code"`
	}
	if !DecodeBody(w, r, &req) {
		return
	}
	userID := securityTokenUser(req.Challenge)
	binding := a.securityBinding(r)
	if userID == "" || binding == "" {
		a.securityError(w, service.ErrAuthConflict)
		return
	}
	var user *service.AuthUser
	var remember bool
	var method string
	err := a.security.UpdateAuthSecurity(r.Context(), userID, "", -1, func(u *service.AuthSecurityUpdate) error {
		c := securityTransaction(u, req.Challenge, binding, "mfa")
		if c == nil || u.User.Disabled {
			return service.ErrAuthConflict
		}
		copy := u.User
		user = &copy
		remember = c.Remember
		method = c.Method
		return nil
	})
	if err != nil {
		a.securityError(w, err)
		return
	}
	ctx := context.WithValue(r.Context(), nativeMFAContextKey{}, nativeMFAEvidence{req.Challenge, binding, req.Code})
	if strings.HasPrefix(method, "external:") {
		completion, err := nativeExternalCompletionFromMethod(method)
		if err != nil {
			a.securityError(w, err)
			return
		}
		ctx = service.ContextWithAuthExternalCompletion(ctx, completion)
		ctx = context.WithValue(ctx, nativeCeremonyDeadlineContextKey{}, completion.Deadline)
	}
	a.finishCompletedLogin(w, r.WithContext(ctx), user, remember)
}

func (a *Auth) securitySelf(r *http.Request) (*service.AuthUser, string, error) {
	pair, err := a.CurrentSession(r)
	if err != nil {
		return nil, "", service.ErrAuthConflict
	}
	u, _, err := a.store.ResolveAuthSession(r.Context(), pair.SessionID)
	if err != nil {
		return nil, "", err
	}
	if u == nil {
		return nil, "", service.ErrAuthConflict
	}
	return u, pair.SessionID, nil
}

func (a *Auth) registerSecurity(mux *ada.Server, base string) {
	if a.security == nil {
		return
	}
	public := mux.Group(base + "/auth")
	public.POST("/mfa/verify", a.mfaVerify)
	public.POST("/recovery/inspect", a.recoveryInspect)
	public.POST("/recovery/redeem", a.recoveryRedeem)
	self := mux.Group(base + "/auth")
	self.Use(a.Require(false))
	self.POST("/reauth/begin", a.reauthBegin)
	self.POST("/reauth/finish", a.reauthFinish)
	self.POST("/reauth/mfa", a.reauthMFA)
	self.GET("/notification-email", a.notifyEmailStatus)
	self.POST("/notification-email/begin", a.notifyEmailBegin)
	self.POST("/notification-email/confirm", a.notifyEmailConfirm)
	self.POST("/notification-email/remove", a.notifyEmailRemove)
	self.GET("/totp/status", a.totpStatus)
	self.POST("/totp/enroll", a.totpEnroll)
	self.POST("/totp/confirm", a.totpConfirm)
	self.POST("/totp/remove", a.totpMutate(false))
	self.POST("/totp/backup-codes/regenerate", a.totpMutate(true))
	admin := mux.Group(base + "/auth/users")
	admin.Use(a.Require(true))
	admin.POST("/{id}/recovery", a.recoveryIssue)
}
