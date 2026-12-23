package service

import (
	"context"
	"time"
)

// AuthSecurityState is private, bounded state operated on only under the account
// row lock. Secret fields are encrypted by the store, never serialized to HTTP.
type AuthSecurityState struct {
	Secret              string
	LastStep            int64
	Generation          int64
	BackupHashes        []string
	Transactions        []AuthTransaction
	Window              time.Time
	Attempts            int
	PasswordFailures    int
	PasswordLockedUntil time.Time
}

type AuthTransaction struct {
	Hash       string
	Binding    string
	Purpose    string
	Method     string
	SessionID  string
	Version    int64
	Generation int64
	Expires    time.Time
	Attempts   int
	Remember   bool
	Secret     string
	Data       []byte
}

// AuthSecurityUpdate is an atomic account-security unit of work. A callback
// rejection can be committed as an attempt by returning nil and recording the
// public error outside the callback. Session and reset are applied at commit.
type AuthSecurityUpdate struct {
	User          AuthUser
	State         AuthSecurityState
	Now           time.Time
	Session       *AuthSession
	Revoke        bool
	ResetPassword string
	PasswordHash  string
	Deadline      time.Time
	// NotifyEmail replaces the confirmed notification address; "" removes it.
	NotifyEmail    *string
	RecoveryAction string
	RecoverySource string
}

type AuthSecurityStorer interface {
	UpdateAuthSecurity(context.Context, string, string, int64, func(*AuthSecurityUpdate) error) error
}

// AuthFactorReader answers whether an account has an active authenticator.
type AuthFactorReader interface {
	AuthFactorEnrolled(context.Context, string) (bool, error)
}

// AuthContact is where security notices of an account go.
type AuthContact struct {
	Username string `db:"username"`
	// NotifyEmail was confirmed by the account with an emailed code.
	NotifyEmail string `db:"notify_email"`
	// ProviderEmail is the verified address of a linked identity provider.
	ProviderEmail string `db:"-"`
}

// Address prefers the address the person chose.
func (c AuthContact) Address() string {
	if c.NotifyEmail != "" {
		return c.NotifyEmail
	}
	return c.ProviderEmail
}

type AuthNotificationStorer interface {
	GetAuthContact(context.Context, string) (*AuthContact, error)
	// RememberAuthDevice records a browser and reports whether it was known.
	RememberAuthDevice(ctx context.Context, userID, deviceHash string) (bool, error)
}

type AuthSecurityAdmissionStorer interface {
	AdmitAuthSecuritySource(context.Context, string) (bool, error)
}

// AuthLoginLockoutReader exposes only active password locks to administrator lists.
type AuthLoginLockoutReader interface {
	ListAuthLoginLocks(context.Context, []string) (map[string]time.Time, error)
}

type AuthRecoveryIssuer interface {
	IssueAuthRecovery(context.Context, string, string, int64, string, string, string) error
}
