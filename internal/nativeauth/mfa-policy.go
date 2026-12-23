package nativeauth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/rakunlabs/ada"
	"github.com/rakunlabs/ada/middleware/auth/identity"

	"github.com/rakunlabs/at/internal/httpx"
	"github.com/rakunlabs/at/internal/service"
)

const mfaSetupMessage = "set up an authenticator to continue"

// mfaSetupClaim tells the browser to show the authenticator setup screen.
const mfaSetupClaim = "mfa_setup_required"

func (a *Auth) factorEnrolled(ctx context.Context, userID string) (bool, error) {
	reader, ok := a.security.(service.AuthFactorReader)
	if !ok {
		return false, nil
	}
	return reader.AuthFactorEnrolled(ctx, userID)
}

// MFASetupRequired reports whether the installation requires an authenticator
// that this account does not have yet.
func (a *Auth) MFASetupRequired(ctx context.Context, userID string) (bool, error) {
	if !a.mfaRequired {
		return false, nil
	}
	enrolled, err := a.factorEnrolled(ctx, userID)
	return !enrolled, err
}

// AdmitMFA refuses a signed-in account that must set up its authenticator
// first. Every session check outside the setup routes has to pass it.
func (a *Auth) AdmitMFA(w http.ResponseWriter, r *http.Request, userID string) bool {
	required, err := a.MFASetupRequired(r.Context(), userID)
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return false
	}
	if required {
		WriteError(w, 403, mfaSetupMessage)
		return false
	}
	return true
}

// mfaSetupRoute lists what an account needs to enrol its authenticator.
func (a *Auth) mfaSetupRoute(r *http.Request) bool {
	path, ok := strings.CutPrefix(ada.RoutingPath(r), a.session.Cookie.Path+"auth/")
	if !ok {
		return false
	}
	switch path {
	case "me", "reauth/begin", "reauth/finish", "reauth/mfa", "external/reauth/finish", "totp/status", "totp/enroll", "totp/confirm":
		return true
	case "identities":
		return r.Method == http.MethodGet
	}
	return false
}

func (a *Auth) withMFAClaim(ctx context.Context, id *identity.Identity) (*identity.Identity, error) {
	if id == nil {
		return nil, nil
	}
	required, err := a.MFASetupRequired(ctx, id.Subject)
	if err != nil || !required {
		return id, err
	}
	out := *id
	out.Claims = map[string]any{mfaSetupClaim: true}
	for k, v := range id.Claims {
		out.Claims[k] = v
	}
	return &out, nil
}

// writeIdentity answers with an identity, including the setup claim.
func (a *Auth) writeIdentity(w http.ResponseWriter, r *http.Request, id *identity.Identity) {
	id, err := a.withMFAClaim(r.Context(), id)
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return
	}
	httpx.JSON(w, id, 200)
}

// requireProof consumes a step-up proof of the signed-in account.
func (a *Auth) requireProof(w http.ResponseWriter, r *http.Request, purpose, proof string) bool {
	// Only test doubles have no security store.
	if a.security == nil {
		return true
	}
	if proof == "" {
		WriteError(w, 401, "verify your identity to make this change")
		return false
	}
	u, sid, err := a.securitySelf(r)
	if err == nil {
		err = a.consumeRecentAuthProof(r.Context(), u.ID, sid, u.SessionVersion, purpose, proof)
	}
	if err != nil {
		a.securityError(w, err)
		return false
	}
	return true
}

// admitMFAPolicyChange keeps the switch from locking everybody out, and keeps
// a stolen session from turning it off.
func (a *Auth) admitMFAPolicyChange(w http.ResponseWriter, r *http.Request, current, next bool, proof string) bool {
	if current == next {
		return true
	}
	if !next {
		return a.requireProof(w, r, "settings.mfa", proof)
	}
	if store, ok := a.security.(interface{ EncryptionEnabled() bool }); !ok || !store.EncryptionEnabled() {
		WriteError(w, 409, "authenticators need an installation encryption key; set store.encryption_key and restart AT first")
		return false
	}
	enrolled, err := a.factorEnrolled(r.Context(), identity.FromContext(r.Context()).Subject)
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return false
	}
	if !enrolled {
		WriteError(w, 409, "set up your own authenticator under Account security before requiring one from everybody")
		return false
	}
	return true
}

// beginReauthMFA adds the second step of a verification to the same update.
func beginReauthMFA(u *service.AuthSecurityUpdate, hash, binding, sid, purpose string, expires time.Time) error {
	if len(u.State.Transactions) >= 20 {
		return service.ErrAuthConflict
	}
	u.State.Transactions = append(u.State.Transactions, service.AuthTransaction{Hash: hash, Binding: binding, Purpose: "reauth-mfa:" + purpose, SessionID: sid, Version: u.User.SessionVersion, Generation: u.State.Generation, Expires: expires})
	return nil
}

// reauthNeedsCode excludes authenticator changes, whose own requests already
// carry a fresh code.
func reauthNeedsCode(s *service.AuthSecurityState, purpose string) bool {
	return s.Secret != "" && !strings.HasPrefix(purpose, "totp.")
}

func (a *Auth) reauthMFA(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Challenge string `json:"challenge"`
		Code      string `json:"code"`
	}
	if !DecodeBody(w, r, &req) {
		return
	}
	u, sid, err := a.securitySelf(r)
	if err != nil {
		a.securityError(w, err)
		return
	}
	binding := a.securityBinding(r)
	purpose := ""
	var expires time.Time
	err = a.security.UpdateAuthSecurity(r.Context(), u.ID, sid, u.SessionVersion, func(update *service.AuthSecurityUpdate) error {
		if !securityAttempt(update) || binding == "" {
			return nil
		}
		for i := range update.State.Transactions {
			c := &update.State.Transactions[i]
			if c.Hash != SessionHash(req.Challenge) || c.Binding != binding || c.SessionID != sid || c.Generation != update.State.Generation || c.Attempts >= 5 {
				continue
			}
			p, ok := strings.CutPrefix(c.Purpose, "reauth-mfa:")
			if !ok {
				continue
			}
			c.Attempts++
			if verifySecurityCode(&update.State, req.Code, update.Now) {
				purpose, expires = p, c.Expires
				c.Expires = update.Now
			}
			return nil
		}
		return nil
	})
	if err == nil && purpose == "" {
		err = service.ErrAuthConflict
	}
	if err != nil {
		if errors.Is(err, service.ErrAuthConflict) {
			securityAudit("reauth", u.ID, "rejected")
		}
		a.securityError(w, err)
		return
	}
	a.issueRecentAuthProof(w, r.WithContext(context.WithValue(r.Context(), nativeCeremonyDeadlineContextKey{}, expires)), u, sid, purpose)
}
