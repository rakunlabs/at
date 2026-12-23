package nativeauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rakunlabs/ada"
	"github.com/rakunlabs/ada/middleware/auth/cookie"
	"github.com/rakunlabs/ada/middleware/auth/identity"
	"github.com/rakunlabs/ada/middleware/auth/issuer"
	"github.com/rakunlabs/ada/middleware/auth/password"
	"github.com/rakunlabs/ada/middleware/auth/session"
	"github.com/rakunlabs/ada/middleware/auth/strategy/passkey"

	"github.com/rakunlabs/at/internal/clientip"
	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/httpx"
	"github.com/rakunlabs/at/internal/service"
)

const nativeSessionTTL = 8 * time.Hour

const nativeRememberTTL = 30 * 24 * time.Hour

// nativePasswordMinLength is the floor for every password entry point: setup,
// user creation, self change, administrator reset and recovery redemption.
// 8 matches NIST SP 800-63B's minimum for user-chosen secrets. Length alone is
// weak protection here, so enrol a second factor on administrator accounts.
const nativePasswordMinLength = 8

// passwordSlotWait lets sign-ins that arrive together queue briefly.
const passwordSlotWait = 3 * time.Second

// nativePasswordMaxBytes bounds the hashing work a single request can request.
const nativePasswordMaxBytes = 1024

// nativePasswordHasher is the single construction point for the password
// hasher, so every entry point shares one work factor.
func nativePasswordHasher() password.PBKDF2 {
	return password.PBKDF2{MinLength: nativePasswordMinLength, Iterations: nativePasswordIterations}
}

// nativePasswordIterations is the PBKDF2 work factor. Zero keeps the library
// default (600k, the OWASP figure for PBKDF2-SHA256), which is what production
// uses. Tests lower it: an encoded hash carries its own iteration count, so
// verification stays self-consistent, and 600k rounds under the race detector
// cost minutes per hash — enough to hang `make test` outright.
var nativePasswordIterations = 0

// nativePasswordDummy is the comparison target for a username that does not
// exist, so "no such user" costs the same derivation as a wrong password and
// cannot be timed apart. It must carry the same work factor as real hashes;
// tests replace it alongside nativePasswordIterations, because the library's
// value is built at the 600k default and an encoded hash is verified with its
// own iteration count — a lowered factor for new hashes would not touch it.
var nativePasswordDummy = password.Dummy

// LowerPasswordCostForTests lowers the work factor for new hashes and the
// unknown-user dummy, and returns a hash of plaintext built at that factor.
// Test binaries call it from TestMain; production never does.
func LowerPasswordCostForTests(plaintext string) (string, error) {
	nativePasswordIterations = 1000
	hasher := nativePasswordHasher()
	dummy, err := hasher.Hash(strings.Repeat("d", 32))
	if err != nil {
		return "", fmt.Errorf("build test dummy hash: %w", err)
	}
	nativePasswordDummy = dummy
	hash, err := hasher.Hash(plaintext)
	if err != nil {
		return "", fmt.Errorf("build test password hash: %w", err)
	}
	return hash, nil
}

// nativePasswordMessage reports why a password was refused. The byte ceiling is
// an implementation bound almost nobody reaches, so it is mentioned only when
// it is the actual reason rather than advertised in every prompt.
func nativePasswordMessage(pw string) string {
	if len(pw) > nativePasswordMaxBytes {
		return "password must be at most 1024 bytes"
	}
	return "password must be at least 8 characters"
}

type nativeRememberContextKey struct{}

type nativeCeremonyDeadlineContextKey struct{}

// Auth is intentionally not a general authorization framework. Every
// management route requires a live administrator; organizations are NOT scopes.
type Auth struct {
	security           service.AuthSecurityStorer
	store              service.AuthStorer
	credentials        service.AuthCredentialStorer
	cfg                config.NativeAuth
	clientIP           clientip.Resolver
	session            session.Session
	password           password.PBKDF2
	LoginLimit         *SourceLimiter
	passwordSlots      chan struct{}
	allowedOrigins     []string
	oauthMu            sync.Mutex
	oauthStates        map[string]nativeOAuthState
	passkey            *passkey.WebAuthn
	keyStore           service.AuthPasskeyStorer
	mobileStore        service.AuthMobileStorer
	mobileBeginMu      sync.Mutex
	mobileBeginSources map[string]nativeMobileSource
	// mfaRequired, displayTitle and mailer are set per settings snapshot.
	mfaRequired  bool
	displayTitle string
	mailer       Mailer
	// OnUserDeleted releases resources held outside the database for a
	// deleted account (its developer home volume). Failures are logged only.
	OnUserDeleted func(ctx context.Context, userID string)
}

func New(cfg config.Server, store any) (*Auth, error) {
	if cfg.NativeAuth == nil || !cfg.NativeAuth.Enabled {
		return nil, nil
	}
	if cfg.BasePath != "" && (cfg.BasePath == "/" || !strings.HasPrefix(cfg.BasePath, "/") || path.Clean(cfg.BasePath) != cfg.BasePath || strings.ContainsAny(cfg.BasePath, "?#%\\")) {
		return nil, fmt.Errorf("native_auth requires a canonical base_path without a trailing slash")
	}
	c := *cfg.NativeAuth
	if c.SessionTTL == 0 {
		c.SessionTTL = nativeSessionTTL
	}
	if c.RememberTTL == 0 {
		c.RememberTTL = nativeRememberTTL
	}
	if c.SessionTTL < 10*time.Minute || c.SessionTTL > 24*time.Hour || c.RememberTTL < c.SessionTTL || c.RememberTTL > nativeRememberTTL {
		return nil, fmt.Errorf("native_auth requires session_ttl in [10m,24h] and remember_ttl in [session_ttl,720h]")
	}
	u, err := url.Parse(c.Origin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.Opaque != "" || c.Origin != u.Scheme+"://"+u.Host {
		return nil, fmt.Errorf("native_auth.origin must be an exact HTTP(S) origin without a path")
	}
	secure := cookie.SecureAlways
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || !c.InsecureHTTP || (u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
			return nil, fmt.Errorf("native_auth requires HTTPS (insecure_http permits only loopback HTTP)")
		}
		secure = cookie.SecureNever
	}
	if c.BootstrapToken != "" && len(c.BootstrapToken) < 32 {
		return nil, fmt.Errorf("native_auth.bootstrap_token must be at least 32 bytes")
	}
	authStore, ok := store.(service.AuthStorer)
	if !ok || authStore == nil {
		return nil, fmt.Errorf("native_auth requires a persistent AuthStorer")
	}
	resolver, err := clientip.New(cfg)
	if err != nil {
		return nil, err
	}
	a := &Auth{store: authStore, cfg: c, clientIP: resolver, password: nativePasswordHasher(), LoginLimit: newLoginLimiter(), passwordSlots: make(chan struct{}, 2)}
	a.credentials, ok = store.(service.AuthCredentialStorer)
	if !ok {
		return nil, fmt.Errorf("native_auth requires a persistent AuthCredentialStorer")
	}
	a.mobileStore, _ = store.(service.AuthMobileStorer)
	a.security, _ = store.(service.AuthSecurityStorer)
	a.mobileBeginSources = make(map[string]nativeMobileSource)
	name := "__Secure-at_session"
	if secure == cookie.SecureNever {
		name = "at_session"
	}
	a.session = session.Session{Issuer: a, CookieName: name, Cookie: session.CookieOptions{Path: cfg.BasePath + "/", Secure: secure, SameSite: http.SameSiteLaxMode}}
	if err := a.session.Init(); err != nil {
		return nil, fmt.Errorf("initialize native session: %w", err)
	}
	if err := a.initPasskeys(u.Hostname()); err != nil {
		return nil, err
	}
	return a, nil
}

func Identity(u *service.AuthUser) *identity.Identity {
	id := &identity.Identity{Subject: u.ID, Name: u.Username, Provider: "local"}
	if u.Admin {
		id.Roles = []string{"admin"}
	}
	return id
}

func SessionHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

// Issue uses the version observed at password verification, never a newly read
// version, so concurrent disable/revoke wins over an in-flight login.
func (a *Auth) Issue(ctx context.Context, id *identity.Identity) (*issuer.Pair, error) {
	version, ok := id.Claims["session_version"].(int64)
	if !ok {
		return nil, fmt.Errorf("issue native session: missing verified version")
	}
	raw, refresh, err := CredentialPair()
	if err != nil {
		return nil, err
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, fmt.Errorf("generate session ID: %w", err)
	}
	sid := hex.EncodeToString(nonce[:])
	remember, _ := ctx.Value(nativeRememberContextKey{}).(bool)
	ttl := a.cfg.SessionTTL
	if remember {
		ttl = a.cfg.RememberTTL
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(ttl)
	accessExpires := now.Add(10 * time.Minute)
	if accessExpires.After(expires) {
		accessExpires = expires
	}
	deadline, _ := ctx.Value(nativeCeremonyDeadlineContextKey{}).(time.Time)
	s := service.AuthSession{Hash: sid, AccessHash: SessionHash(raw), RefreshHash: SessionHash(refresh), AccessExpiresAt: accessExpires, Remember: remember, UserID: id.Subject, Version: version, ExpiresAt: expires, AdmissionDeadline: deadline}
	if err := a.createCompletedSession(ctx, s); err != nil {
		return nil, fmt.Errorf("persist native session: %w", err)
	}
	id.Claims = map[string]any{"session_id": sid, "session_expires_at": expires, "remember_me": remember}
	id.ExpiresAt = accessExpires
	return &issuer.Pair{SessionID: sid, Identity: id, Access: issuer.Token{Value: raw, ExpiresAt: accessExpires}, Refresh: issuer.Token{Value: refresh, ExpiresAt: expires}}, nil
}

func (a *Auth) Resolve(ctx context.Context, token string) (*issuer.Pair, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(decoded) != 32 || len(token) != 43 {
		return nil, issuer.ErrNotFound
	}
	u, s, err := a.credentials.ResolveAuthAccess(ctx, SessionHash(token))
	if err != nil {
		return nil, fmt.Errorf("resolve native session: %w", err)
	}
	if u == nil || u.Disabled || s == nil || s.Transport == "mobile" || !s.AccessExpiresAt.After(time.Now()) {
		return nil, issuer.ErrNotFound
	}
	return nativeAuthPair(u, s, "", ""), nil
}

// Disable Ada's automatic refresh protocol. Only the explicit refresh endpoint
// consumes the browser's refresh cookie; a stable session ID is never a bearer.
func (a *Auth) Refresh(context.Context, string, string) (*issuer.Pair, error) {
	return nil, issuer.ErrRefreshExpired
}

func (a *Auth) Revoke(ctx context.Context, token string) error {
	return a.credentials.RevokeAuthCredential(ctx, SessionHash(token))
}

func WriteError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, map[string]string{"message": message}, code)
}

// Unsafe cookie requests require an exact configured Origin, including login
// and bootstrap. This also rejects cross-origin WebSocket handshakes; neither
// Host nor forwarded headers are trusted to define the allowed origin.
func (a *Auth) SameOrigin(w http.ResponseWriter, r *http.Request) bool {
	// Only require's cookie-free mobile bearer branch sets this marker.
	if mobile, _ := r.Context().Value(MobileContextKey{}).(bool); mobile {
		return true
	}
	origin := r.Header.Get("Origin")
	unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
	// Only connector and MCP OAuth returns may navigate cross-site. Their handlers
	// must consume session-bound state before displaying a code or exchanging
	// credentials.
	oauthPath := a.session.Cookie.Path + "api/v1/oauth/"
	routePath := ada.RoutingPath(r)
	callbackNavigation := r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" &&
		(routePath == oauthPath+"callback" || routePath == oauthPath+"code-display" || routePath == a.session.Cookie.Path+"api/v1/mcp/oauth/callback")
	allowed := origin == a.cfg.Origin || slices.Contains(a.allowedOrigins, origin)
	if len(r.Header.Values("Origin")) > 1 || (unsafe && !allowed) || (origin != "" && !allowed) || (r.Header.Get("Sec-Fetch-Site") == "cross-site" && !callbackNavigation) {
		WriteError(w, http.StatusForbidden, "same-origin request required")
		return false
	}
	if unsafe && strings.HasPrefix(routePath, a.session.Cookie.Path+"auth/") {
		if limiter, ok := a.security.(service.AuthSecurityAdmissionStorer); ok {
			allowed, err := limiter.AdmitAuthSecuritySource(r.Context(), SessionHash(a.clientIP.LimitKey(r)))
			if err != nil {
				WriteError(w, 503, "authentication unavailable")
				return false
			}
			if !allowed {
				WriteError(w, 429, "authentication rate limit exceeded")
				return false
			}
		}
	}
	return true
}

func (a *Auth) Require(admin bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if len(r.Header.Values("Authorization")) != 0 {
				if !admin && ada.RoutingPath(r) != a.session.Cookie.Path+"auth/me" {
					WriteError(w, 401, "browser authentication required")
					return
				}
				pair, err := a.MobileBearer(r)
				if err != nil {
					if errors.Is(err, issuer.ErrNotFound) {
						WriteError(w, 401, "authentication required")
					} else {
						WriteError(w, 503, "authentication unavailable")
					}
					return
				}
				if admin && !pair.Identity.HasRole("admin") {
					WriteError(w, 403, "management access is administrator-only")
					return
				}
				if !a.mfaSetupRoute(r) && !a.AdmitMFA(w, r, pair.Identity.Subject) {
					return
				}
				ctx := context.WithValue(r.Context(), SessionContextKey{}, pair)
				ctx = context.WithValue(ctx, MobileContextKey{}, true)
				next.ServeHTTP(w, r.WithContext(identity.WithContext(ctx, pair.Identity)))
				return
			}
			pair, err := a.CurrentSession(r)
			if err != nil {
				if errors.Is(err, issuer.ErrNotFound) {
					WriteError(w, 401, "authentication required")
				} else {
					WriteError(w, 503, "authentication unavailable")
				}
				return
			}
			if !a.SameOrigin(w, r) {
				return
			}
			if admin && !pair.Identity.HasRole("admin") {
				WriteError(w, http.StatusForbidden, "management access is administrator-only")
				return
			}
			if !a.mfaSetupRoute(r) && !a.AdmitMFA(w, r, pair.Identity.Subject) {
				return
			}
			ctx := context.WithValue(r.Context(), SessionContextKey{}, pair)
			next.ServeHTTP(w, r.WithContext(identity.WithContext(ctx, pair.Identity)))
		})
	}
}

func DecodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	return DecodeBodyLimit(w, r, dst, 4096)
}

func DecodeBodyLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		WriteError(w, 415, "application/json required")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err = d.Decode(dst)
	if err == nil {
		if trailing := d.Decode(new(any)); trailing != io.EOF {
			err = trailing
			if err == nil {
				err = errors.New("trailing data")
			}
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		code := http.StatusBadRequest
		if errors.As(err, &tooLarge) {
			code = http.StatusRequestEntityTooLarge
		}
		WriteError(w, code, "invalid authentication request")
		return false
	}
	return true
}

func normalizeNativeUsername(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func validNativeUsername(name string) bool {
	if len(name) < 3 || len(name) > 128 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("._@+-", c)) { //nolint:staticcheck // QF1001: keep the un-negated condition readable
			return false
		}
	}
	return true
}

func (a *Auth) passwordSlot(w http.ResponseWriter) bool {
	timer := time.NewTimer(passwordSlotWait)
	defer timer.Stop()
	select {
	case a.passwordSlots <- struct{}{}:
		return true
	case <-timer.C:
		WriteError(w, 429, "authentication busy; retry later")
		return false
	}
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	if !a.SameOrigin(w, r) {
		return
	}
	if !a.LoginLimit.allow(a.clientIP, r) {
		w.Header().Set("Retry-After", "6")
		WriteError(w, 429, "login rate limit exceeded")
		return
	}
	var req struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		RememberMe bool   `json:"remember_me"`
	}
	if !DecodeBody(w, r, &req) {
		return
	}
	if !a.passwordSlot(w) {
		return
	}
	defer func() { <-a.passwordSlots }()
	u, err := a.store.GetAuthUser(r.Context(), normalizeNativeUsername(req.Username))
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return
	}
	if u != nil {
		if !a.admitSecurityAccount(w, r, u.ID) {
			return
		}
		if !a.verifyLoginPassword(w, r, u, req.Password) {
			return
		}
	} else {
		_ = a.password.Verify(nativePasswordDummy, req.Password)
		securityAudit("login", "", "rejected")
		WriteError(w, 401, "invalid credentials")
		return
	}
	a.finishPrimaryLogin(w, r, u, req.RememberMe, "password")
}

// The lifetime belongs to this issuance only, never to mutable shared config.
func (a *Auth) finishLogin(w http.ResponseWriter, r *http.Request, u *service.AuthUser, remember bool) {
	a.finishPrimaryLogin(w, r, u, remember, "password")
}

func (a *Auth) finishCompletedLogin(w http.ResponseWriter, r *http.Request, u *service.AuthUser, remember bool) {
	id := Identity(u)
	id.Claims = map[string]any{"session_version": u.SessionVersion}
	pair, err := a.Issue(context.WithValue(r.Context(), nativeRememberContextKey{}, remember), id)
	if errors.Is(err, service.ErrAuthConflict) {
		WriteError(w, 401, "invalid or expired authentication")
		return
	}
	if errors.Is(err, service.ErrAuthSessionLimit) {
		WriteError(w, 429, "maximum 20 active sessions; sign out a device or revoke sessions")
		return
	}
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return
	}
	// Only nonsecret family metadata enters JSON, never bearer values or hashes.
	// A successful login ignores any client-supplied session identity.
	if err := a.revokeCookies(r); err != nil {
		_ = a.Revoke(r.Context(), pair.Access.Value)
		WriteError(w, 503, "authentication unavailable")
		return
	}
	a.setCredentialCookies(w, r, pair, remember)
	securityAudit("login", u.ID, "success")
	a.recordLoginEvent(r, u.ID, "login_success")
	a.noteDevice(w, r, u.ID)
	w.Header().Set("Cache-Control", "no-store")
	a.writeIdentity(w, r, pair.Identity)
}

func (a *Auth) createUser(bootstrap bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.SameOrigin(w, r) {
			return
		}
		if bootstrap {
			if !a.LoginLimit.allow(a.clientIP, r) {
				WriteError(w, 429, "login rate limit exceeded")
				return
			}
			want := sha256.Sum256([]byte(a.cfg.BootstrapToken))
			got := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
			if a.cfg.BootstrapToken == "" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || subtle.ConstantTimeCompare(want[:], got[:]) != 1 {
				WriteError(w, 401, "invalid bootstrap credentials")
				return
			}
		}
		var req struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Admin    bool   `json:"admin"`
			Proof    string `json:"proof"`
		}
		if !DecodeBody(w, r, &req) {
			return
		}
		req.Username = normalizeNativeUsername(req.Username)
		if !validNativeUsername(req.Username) {
			WriteError(w, 400, "username must be 3-128 ASCII letters, digits, or ._@+-")
			return
		}
		if message := weakPassword(req.Username, req.Password); message != "" {
			WriteError(w, 400, message)
			return
		}
		if req.Admin && !bootstrap && !a.requireProof(w, r, "user.admin", req.Proof) {
			return
		}
		if !a.passwordSlot(w) {
			return
		}
		defer func() { <-a.passwordSlots }()
		hash, err := a.password.Hash(req.Password)
		if err != nil {
			WriteError(w, 400, nativePasswordMessage(req.Password))
			return
		}
		u, err := a.store.CreateAuthUser(r.Context(), service.AuthUser{Username: req.Username, PasswordHash: hash, Admin: req.Admin}, bootstrap)
		if errors.Is(err, service.ErrAuthConflict) {
			WriteError(w, 409, "username unavailable or bootstrap already completed")
			return
		}
		if err != nil {
			WriteError(w, 503, "authentication unavailable")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		httpx.JSON(w, Identity(u), 201)
	}
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request) {
	if !a.SameOrigin(w, r) {
		return
	}
	if err := a.revokeCookies(r); err != nil {
		WriteError(w, 503, "authentication unavailable")
		return
	}
	a.clearCredentialCookies(w, r)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (a *Auth) invalidateUser(disable bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if disable && id == identity.FromContext(r.Context()).Subject {
			WriteError(w, 409, "cannot disable your own account")
			return
		}
		found, err := a.store.InvalidateAuthUser(r.Context(), id, disable)
		if errors.Is(err, service.ErrAuthConflict) {
			WriteError(w, 409, "cannot disable the last active administrator")
			return
		}
		if err != nil {
			WriteError(w, 503, "authentication unavailable")
			return
		}
		if !found {
			WriteError(w, 404, "user not found")
			return
		}
		a.recordLoginEvent(r, r.PathValue("id"), "sessions_revoked")
		w.WriteHeader(http.StatusNoContent)
	}
}

func (a *Auth) Register(mux *ada.Server, base string) {
	a.registerSecurity(mux, base)
	a.registerMobile(mux, base)
	a.registerPasskeys(mux, base)
	public := mux.Group(base + "/auth")
	public.POST("/login", a.login)
	public.POST("/refresh", a.refresh)
	public.POST("/logout", a.logout)
	public.GET("/session", a.sessionStatus)
	public.POST("/bootstrap", a.createUser(true))
	self := mux.Group(base + "/auth")
	self.Use(a.Require(false))
	self.GET("/me", func(w http.ResponseWriter, r *http.Request) {
		a.writeIdentity(w, r, identity.FromContext(r.Context()))
	})
	self.POST("/password", a.changePassword(false))
	admin := mux.Group(base + "/auth/users")
	admin.Use(a.Require(true))
	admin.POST("", a.createUser(false))
	admin.GET("", a.listUsers)
	admin.GET("/{id}", a.getUser)
	admin.DELETE("/{id}", a.deleteUser)
	admin.POST("/{id}/enable", a.enableUser)
	admin.POST("/{id}/unlock-login", a.unlockLogin)
	admin.GET("/{id}/login-events", a.loginEvents)
	admin.POST("/{id}/password", a.changePassword(true))
	admin.POST("/{id}/disable", a.invalidateUser(true))
	admin.POST("/{id}/revoke-sessions", a.invalidateUser(false))
}

// sessionStatus treats an absent browser session as a normal probe result.
// Protected /me and management routes retain their 401 authentication contract.
func (a *Auth) sessionStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !a.SameOrigin(w, r) {
		return
	}
	pair, err := a.CurrentSession(r)
	if err != nil && !errors.Is(err, issuer.ErrNotFound) {
		WriteError(w, http.StatusServiceUnavailable, "authentication unavailable")
		return
	}
	var id *identity.Identity
	if err == nil && pair != nil {
		if id, err = a.withMFAClaim(r.Context(), pair.Identity); err != nil {
			WriteError(w, http.StatusServiceUnavailable, "authentication unavailable")
			return
		}
	}
	// This is a shape hint, not proof of validity; refresh still validates the
	// credential transactionally and rotates only under the browser's lock.
	refreshAvailable := false
	if cookies := r.CookiesNamed(a.RefreshCookieName(r)); len(cookies) == 1 && len(cookies[0].Value) == 43 {
		decoded, decodeErr := base64.RawURLEncoding.DecodeString(cookies[0].Value)
		refreshAvailable = decodeErr == nil && len(decoded) == 32
	}
	httpx.JSON(w, map[string]any{"identity": id, "refresh_available": refreshAvailable}, http.StatusOK)
}

// Origin is the exact configured browser origin.
func (a *Auth) Origin() string {
	return a.cfg.Origin
}

// SessionCookieName is the name of the access cookie.
func (a *Auth) SessionCookieName() string {
	return a.session.CookieName
}

// CookiePath is the path the session cookie is scoped to.
func (a *Auth) CookiePath() string {
	return a.session.Cookie.Path
}
