package service

import (
	"context"
	"errors"
	"strings"
	"time"
)

// DeveloperMachine is one of an account's own computers, connected with
// `at machine connect`. Developer Spaces of kind "machine" run on it: the
// agent keeps an outbound connection to AT, so the computer needs no open
// port. It belongs to the account, not a workspace.
type DeveloperMachine struct {
	ID           string `json:"id"`
	OwnerUserID  string `json:"owner_user_id"`
	Name         string `json:"name"`
	OS           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	Hostname     string `json:"hostname,omitempty"`
	AgentVersion string `json:"agent_version,omitempty"`
	// DefaultRoot is the folder the computer shares (absolute, on the
	// computer). Spaces address folders relative to it.
	DefaultRoot string `json:"default_root,omitempty"`
	// Paired is false until `at machine connect` used the pairing token.
	Paired           bool   `json:"paired"`
	PairingExpiresAt string `json:"pairing_expires_at,omitempty"`
	LastSeenAt       string `json:"last_seen_at,omitempty"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
	// Online is filled in by the server from its live connections.
	Online bool `json:"online"`
}

// DeveloperMachineInfo is what a connecting agent reports about itself.
type DeveloperMachineInfo struct {
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Hostname     string `json:"hostname"`
	AgentVersion string `json:"agent_version"`
	DefaultRoot  string `json:"default_root"`
}

// Clean bounds the reported strings before they are stored.
func (i DeveloperMachineInfo) Clean() DeveloperMachineInfo {
	clip := func(v string, n int) string {
		v = strings.TrimSpace(strings.ToValidUTF8(v, ""))
		if len(v) > n {
			v = v[:n]
		}
		return v
	}
	return DeveloperMachineInfo{OS: clip(i.OS, 32), Arch: clip(i.Arch, 32), Hostname: clip(i.Hostname, 255), AgentVersion: clip(i.AgentVersion, 64), DefaultRoot: clip(i.DefaultRoot, 1024)}
}

// DeveloperMachinePairingTTL is how long an "Add computer" command works.
const DeveloperMachinePairingTTL = 15 * time.Minute

var ErrDeveloperMachinePairingInvalid = errors.New("pairing token is invalid or expired; create a new one under Developer Spaces → Computers")

type DeveloperMachineStorer interface {
	ListDeveloperMachines(ctx context.Context) ([]DeveloperMachine, error)
	GetDeveloperMachine(ctx context.Context, id string) (*DeveloperMachine, error)
	// CreateDeveloperMachine registers a computer that is not paired yet and
	// stores the hash of its one-time pairing token.
	CreateDeveloperMachine(ctx context.Context, name, pairingHash string, expires time.Time) (*DeveloperMachine, error)
	// RenewDeveloperMachinePairing replaces the pairing token, e.g. to move
	// the computer's credential to a reinstalled agent.
	RenewDeveloperMachinePairing(ctx context.Context, id, pairingHash string, expires time.Time) (*DeveloperMachine, error)
	RenameDeveloperMachine(ctx context.Context, id, name string) (*DeveloperMachine, error)
	DeleteDeveloperMachine(ctx context.Context, id string) error

	// PairDeveloperMachine and AuthenticateDeveloperMachine run without a
	// signed-in account: the token itself is the proof. Pairing consumes the
	// token and replaces any earlier credential.
	PairDeveloperMachine(ctx context.Context, pairingHash, credentialHash string, info DeveloperMachineInfo) (*DeveloperMachine, error)
	AuthenticateDeveloperMachine(ctx context.Context, credentialHash string) (*DeveloperMachine, error)
	TouchDeveloperMachine(ctx context.Context, id string, info DeveloperMachineInfo) error
}
