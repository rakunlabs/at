package nativeauth

import (
	"net/http"
	"strconv"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

const passwordFailureLimit = 5
const passwordLockDuration = 15 * time.Minute

type passwordAttempt struct {
	verified, failed, newlyLocked bool
	retry                         time.Duration
}

// attemptPassword verifies a password and accounts for failures under the
// account row lock, so concurrent requests on different replicas cannot pass
// the fifth failure. Sign-in and step-up verification share the counter.
func (a *Auth) attemptPassword(u *service.AuthSecurityUpdate, password string) passwordAttempt {
	if u.User.Disabled {
		return passwordAttempt{failed: true}
	}
	if u.State.PasswordLockedUntil.After(u.Now) {
		return passwordAttempt{retry: u.State.PasswordLockedUntil.Sub(u.Now)}
	}
	if !u.State.PasswordLockedUntil.IsZero() {
		u.State.PasswordFailures = 0
		u.State.PasswordLockedUntil = time.Time{}
	}
	if a.password.Verify(u.User.PasswordHash, password) == nil {
		u.State.PasswordFailures = 0
		return passwordAttempt{verified: true}
	}
	u.State.PasswordFailures++
	if u.State.PasswordFailures >= passwordFailureLimit {
		u.State.PasswordLockedUntil = u.Now.Add(passwordLockDuration)
		return passwordAttempt{retry: passwordLockDuration, newlyLocked: true}
	}
	return passwordAttempt{failed: true}
}

// refusePasswordAttempt records and answers an unsuccessful attempt.
func (a *Auth) refusePasswordAttempt(w http.ResponseWriter, r *http.Request, userID string, attempt passwordAttempt) bool {
	if attempt.retry > 0 {
		if attempt.newlyLocked {
			securityAudit("password_login_lock", userID, "locked")
			a.recordLoginEvent(r, userID, "login_locked")
			a.notifySecurity(r, userID, "Password sign-in locked after 5 incorrect passwords")
		} else {
			a.recordLoginEvent(r, userID, "login_blocked")
		}
		w.Header().Set("Retry-After", strconv.FormatInt(int64((attempt.retry+time.Second-1)/time.Second), 10))
		WriteError(w, 429, "password sign-in temporarily locked after 5 incorrect attempts; wait for the lock to expire or ask an administrator to unlock it")
		return true
	}
	if attempt.failed {
		securityAudit("login", userID, "rejected")
		a.recordLoginEvent(r, userID, "login_failed")
		WriteError(w, 401, "invalid credentials")
		return true
	}
	return false
}

// verifyLoginPassword refreshes user with the row the password was checked against.
func (a *Auth) verifyLoginPassword(w http.ResponseWriter, r *http.Request, user *service.AuthUser, password string) bool {
	if a.security == nil {
		if !user.Disabled && a.password.Verify(user.PasswordHash, password) == nil {
			return true
		}
		return !a.refusePasswordAttempt(w, r, user.ID, passwordAttempt{failed: true})
	}
	var attempt passwordAttempt
	err := a.security.UpdateAuthSecurity(r.Context(), user.ID, "", -1, func(u *service.AuthSecurityUpdate) error {
		attempt = a.attemptPassword(u, password)
		if attempt.verified {
			*user = u.User
		}
		return nil
	})
	if err != nil {
		a.securityError(w, err)
		return false
	}
	return !a.refusePasswordAttempt(w, r, user.ID, attempt)
}

// verifyCurrentPassword backs the requests that carry the current password
// instead of a proof. An account with an authenticator must use a proof, which
// also asks for a code.
func (a *Auth) verifyCurrentPassword(w http.ResponseWriter, r *http.Request, user *service.AuthUser, password string) bool {
	enrolled, err := a.factorEnrolled(r.Context(), user.ID)
	if err != nil {
		WriteError(w, 503, "authentication unavailable")
		return false
	}
	if enrolled {
		WriteError(w, 403, "this account has an authenticator; verify your identity with it first")
		return false
	}
	return a.verifyLoginPassword(w, r, user, password)
}

func (a *Auth) unlockLogin(w http.ResponseWriter, r *http.Request) {
	if a.security == nil {
		WriteError(w, 503, "account security unavailable")
		return
	}
	id := r.PathValue("id")
	err := a.security.UpdateAuthSecurity(r.Context(), id, "", -1, func(u *service.AuthSecurityUpdate) error {
		u.State.PasswordFailures = 0
		u.State.PasswordLockedUntil = time.Time{}
		return nil
	})
	if err != nil {
		a.securityError(w, err)
		return
	}
	a.recordLoginEvent(r, id, "login_unlocked")
	w.WriteHeader(http.StatusNoContent)
}
