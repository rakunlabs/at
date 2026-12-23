package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
)

const (
	MailProviderSMTP      = "smtp"
	MailProviderNightmail = "nightmail"

	MailSecurityTLS      = "tls"
	MailSecurityStartTLS = "starttls"
	MailSecurityNone     = "none"
	// MailSecurityAuto uses STARTTLS when offered. Only workspace servers have it.
	MailSecurityAuto = "auto"

	// MailSecretMask replaces stored secrets on reads and keeps them on writes.
	MailSecretMask = "***"
)

// ErrInvalidNodeConfig marks settings the person has to correct.
var ErrInvalidNodeConfig = errors.New("invalid node config")

var ErrMailConflict = errors.New("email settings changed; reload and retry")

// MailServer is one way to send email. Adding a provider means a constant, its
// settings block, a case in Validate and a sender in the mailer package.
type MailServer struct {
	Provider  string                `json:"provider"`
	From      string                `json:"from"`
	FromName  string                `json:"from_name"`
	SMTP      MailSMTPSettings      `json:"smtp"`
	Nightmail MailNightmailSettings `json:"nightmail"`
}

// MailSettings is the installation's own server, used for security notices.
// Agents and workflows use the workspace's EmailServerConfig records instead.
type MailSettings struct {
	Version int64 `json:"version"`
	Enabled bool  `json:"enabled"`
	MailServer
}

type MailSMTPSettings struct {
	Host               string `json:"host"`
	Port               int    `json:"port"`
	Security           string `json:"security"`
	Username           string `json:"username"`
	Password           string `json:"password"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify,omitempty"`
	Proxy              string `json:"proxy,omitempty"`
}

type MailNightmailSettings struct {
	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`
}

type MailSettingsStorer interface {
	GetMailSettings(context.Context) (*MailSettings, error)
	SaveMailSettings(context.Context, MailSettings) (*MailSettings, error)
}

func DefaultMailSettings() MailSettings {
	return MailSettings{MailServer: MailServer{
		Provider:  MailProviderSMTP,
		FromName:  "AT",
		SMTP:      MailSMTPSettings{Port: 587, Security: MailSecurityStartTLS},
		Nightmail: MailNightmailSettings{BaseURL: "https://nightmail.dev"},
	}}
}

func (s MailSettings) Normalized() MailSettings {
	s.From = strings.TrimSpace(s.From)
	s.FromName = strings.TrimSpace(s.FromName)
	s.SMTP.Host = strings.TrimSpace(s.SMTP.Host)
	s.SMTP.Username = strings.TrimSpace(s.SMTP.Username)
	s.Nightmail.BaseURL = strings.TrimRight(strings.TrimSpace(s.Nightmail.BaseURL), "/")
	s.Nightmail.APIKey = strings.TrimSpace(s.Nightmail.APIKey)
	return s
}

func (s MailSettings) Redacted() MailSettings {
	if s.SMTP.Password != "" {
		s.SMTP.Password = MailSecretMask
	}
	if s.Nightmail.APIKey != "" {
		s.Nightmail.APIKey = MailSecretMask
	}
	return s
}

// WithStoredSecrets resolves masked secrets against the saved settings. A
// secret is never carried over to a different server.
func (s MailSettings) WithStoredSecrets(stored MailSettings) (MailSettings, error) {
	if s.SMTP.Password == MailSecretMask {
		if s.SMTP.Host != stored.SMTP.Host || s.SMTP.Port != stored.SMTP.Port {
			return s, fmt.Errorf("the SMTP server changed; enter its password again")
		}
		s.SMTP.Password = stored.SMTP.Password
	}
	if s.Nightmail.APIKey == MailSecretMask {
		if s.Nightmail.BaseURL != stored.Nightmail.BaseURL {
			return s, fmt.Errorf("the Nightmail address changed; enter its API key again")
		}
		s.Nightmail.APIKey = stored.Nightmail.APIKey
	}
	return s, nil
}

// Validate checks everything needed to send. A disabled draft may be incomplete.
func (s MailSettings) Validate() error {
	if s.Provider != MailProviderSMTP && s.Provider != MailProviderNightmail {
		return fmt.Errorf("unknown email provider %q", s.Provider)
	}
	if !s.Enabled {
		return nil
	}
	if _, err := NormalizeMailAddress(s.From); err != nil {
		return fmt.Errorf("sender address: %w", err)
	}
	if s.Provider == MailProviderSMTP {
		if s.SMTP.Security == MailSecurityAuto {
			return fmt.Errorf("SMTP security must be tls, starttls or none")
		}
		if (s.SMTP.Username == "") != (s.SMTP.Password == "") {
			return fmt.Errorf("enter both the SMTP username and password, or neither")
		}
	}
	return s.MailServer.Validate()
}

// Validate checks that the server can be contacted safely.
func (s MailServer) Validate() error {
	if len(s.FromName) > 200 || strings.ContainsAny(s.FromName, "\r\n\x00") {
		return fmt.Errorf("invalid sender name")
	}
	if s.Provider == MailProviderNightmail {
		u, err := url.Parse(s.Nightmail.BaseURL)
		if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("invalid Nightmail address")
		}
		if u.Scheme != "https" && (u.Scheme != "http" || !LocalMCPHostAllowed(u.Hostname())) {
			return fmt.Errorf("the Nightmail address must use https (http is accepted only on a local network)")
		}
		if s.Nightmail.APIKey == "" {
			return fmt.Errorf("the Nightmail API key is required")
		}
		return nil
	}
	if s.Provider != MailProviderSMTP {
		return fmt.Errorf("unknown email provider %q", s.Provider)
	}
	if s.SMTP.Host == "" || strings.ContainsAny(s.SMTP.Host, " /:@\r\n\t") && !strings.Contains(s.SMTP.Host, "::") {
		return fmt.Errorf("enter the SMTP host name without a scheme or port")
	}
	if s.SMTP.Port < 1 || s.SMTP.Port > 65535 {
		return fmt.Errorf("SMTP port must be 1-65535")
	}
	switch s.SMTP.Security {
	case MailSecurityTLS, MailSecurityStartTLS, MailSecurityAuto:
	case MailSecurityNone:
		local := s.SMTP.Host == "localhost" || s.SMTP.Host == "127.0.0.1" || s.SMTP.Host == "::1"
		if (s.SMTP.Username != "" || s.SMTP.Password != "") && !local {
			return fmt.Errorf("SMTP credentials need TLS or STARTTLS")
		}
	default:
		return fmt.Errorf("SMTP security must be tls, starttls or none")
	}
	return nil
}

// NodeConfigTypeEmail is the node config type of a workspace email server.
const NodeConfigTypeEmail = "email"

// EmailServerConfig is the data of an "email" node config: one of a
// workspace's email servers, used by the Email workflow step and, when
// AllowAgents is on, by the send_email tool.
type EmailServerConfig struct {
	Provider string `json:"provider"` // "" is smtp
	From     string `json:"from"`
	FromName string `json:"from_name"`

	Host               string `json:"host"`
	Port               int    `json:"port"`
	Username           string `json:"username"`
	Password           string `json:"password"`
	TLS                bool   `json:"tls"`
	NoTLS              bool   `json:"no_tls"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify"`
	Proxy              string `json:"proxy"`

	BaseURL string `json:"base_url"`
	APIKey  string `json:"api_key"`

	AllowAgents bool `json:"allow_agents"`
	// AllowedRecipients limits send_email to addresses (a@x.com) and domains
	// (@x.com). Empty allows everybody.
	AllowedRecipients []string `json:"allowed_recipients"`
}

func ParseEmailServer(data string) (EmailServerConfig, error) {
	var c EmailServerConfig
	if err := json.Unmarshal([]byte(data), &c); err != nil {
		return c, fmt.Errorf("invalid email server settings: %w", err)
	}
	return c, nil
}

func (c EmailServerConfig) Server() MailServer {
	s := MailServer{Provider: c.Provider, From: c.From, FromName: c.FromName}
	if s.Provider == "" {
		s.Provider = MailProviderSMTP
	}
	s.SMTP = MailSMTPSettings{Host: strings.TrimSpace(c.Host), Port: c.Port, Security: MailSecurityAuto, Username: c.Username, Password: c.Password, InsecureSkipVerify: c.InsecureSkipVerify, Proxy: c.Proxy}
	if s.SMTP.Port == 0 {
		s.SMTP.Port = 587
	}
	if c.NoTLS {
		s.SMTP.Security = MailSecurityNone
	} else if c.TLS {
		s.SMTP.Security = MailSecurityTLS
	}
	s.Nightmail = MailNightmailSettings{BaseURL: strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"), APIKey: c.APIKey}
	if s.Nightmail.BaseURL == "" {
		s.Nightmail.BaseURL = "https://nightmail.dev"
	}
	return s
}

// AdmitsRecipient reports whether agents may write to a bare address.
func (c EmailServerConfig) AdmitsRecipient(address string) bool {
	return AuthEmailAdmits(c.AllowedRecipients, address, true) == nil
}

// ValidateNodeConfig refuses settings that could not work as written. Missing
// values are allowed; they are reported when the server is used.
func ValidateNodeConfig(configType, data string) error {
	if configType != NodeConfigTypeEmail || data == "" {
		return nil
	}
	c, err := ParseEmailServer(data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidNodeConfig, err)
	}
	if c.Provider != "" && c.Provider != MailProviderSMTP && c.Provider != MailProviderNightmail {
		return fmt.Errorf("%w: unknown email provider %q", ErrInvalidNodeConfig, c.Provider)
	}
	if err := ValidateAuthEmailAllowlist(c.AllowedRecipients); err != nil {
		return fmt.Errorf("%w: allowed recipients: %w", ErrInvalidNodeConfig, err)
	}
	return nil
}

// NormalizeMailAddress accepts one bare ASCII address and refuses display
// names, so the value is safe in headers and SMTP commands.
func NormalizeMailAddress(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 254 {
		return "", fmt.Errorf("enter a valid email address")
	}
	for _, c := range raw {
		if c <= ' ' || c > '~' {
			return "", fmt.Errorf("enter a valid email address")
		}
	}
	a, err := mail.ParseAddress(raw)
	if err != nil || a.Address != raw || a.Name != "" {
		return "", fmt.Errorf("enter a valid email address")
	}
	return raw, nil
}
