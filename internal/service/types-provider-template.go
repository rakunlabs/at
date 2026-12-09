package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rakunlabs/at/internal/config"
)

// ErrProviderTemplateNameConflict reports a template name already used in the
// same scope (one workspace, or the installation-wide list).
var ErrProviderTemplateNameConflict = errors.New("a provider template with this name already exists")

// ProviderTemplate is a reusable, prefilled provider configuration. It is
// presentation only: applying one fills the provider form, and the provider is
// then created through the ordinary, fully admitted create endpoints.
//
// An empty WorkspaceID (Global) means every workspace sees it; only platform
// administrators manage those. Workspace templates need providers.write.
type ProviderTemplate struct {
	ID          string           `json:"id"`
	WorkspaceID string           `json:"workspace_id,omitempty"`
	Global      bool             `json:"global"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Key         string           `json:"key"`
	Config      config.LLMConfig `json:"config"`
	CreatedBy   string           `json:"created_by,omitempty"`
	CreatedAt   string           `json:"created_at"`
	UpdatedAt   string           `json:"updated_at"`
	CanEdit     bool             `json:"can_edit"`

	// LinkedProviders counts the providers following this template that the
	// reader can see.
	LinkedProviders int `json:"linked_providers"`
	// Updated lists the providers an update or delete rewrote, so the server
	// can refresh its live registry. Only set on write responses.
	Updated []ProviderTemplateLink `json:"updated,omitempty"`
}

// ProviderTemplateLink names one provider linked to a template.
type ProviderTemplateLink struct {
	WorkspaceID string `json:"workspace_id"`
	OwnerUserID string `json:"owner_user_id,omitempty"`
	ID          string `json:"id"`
	Key         string `json:"key"`
}

// SanitizeProviderTemplateConfig removes credentials and per-record state, so
// a template never carries a secret to the members who can read it.
func SanitizeProviderTemplateConfig(cfg config.LLMConfig) config.LLMConfig {
	cfg.APIKey = ""
	cfg.CredentialsJSON = ""
	cfg.RefreshToken = ""
	cfg.TokenExpiresAt = ""
	cfg.Disabled = false
	cfg.SharedWithAllWorkspaces = false
	cfg.TemplateID = ""
	cfg.TemplateOverrides = nil
	cfg.TemplateVersion = ""

	return cfg
}

// NormalizeProviderTemplate validates and canonicalizes a template.
func NormalizeProviderTemplate(t ProviderTemplate) (ProviderTemplate, error) {
	t.Name = strings.TrimSpace(t.Name)
	t.Description = strings.TrimSpace(t.Description)
	t.Key = strings.TrimSpace(t.Key)
	if t.Name == "" || len([]rune(t.Name)) > 80 {
		return t, fmt.Errorf("template name must be 1-80 characters")
	}
	if len([]rune(t.Description)) > 1000 {
		return t, fmt.Errorf("template description must be at most 1000 characters")
	}
	if len(t.Key) > 128 {
		return t, fmt.Errorf("template key must be at most 128 characters")
	}
	if t.Config.Type == "" {
		return t, fmt.Errorf("template config.type is required")
	}
	if !IsSupportedProviderType(t.Config.Type) {
		return t, fmt.Errorf("unsupported provider type %q", t.Config.Type)
	}
	t.Config = SanitizeProviderTemplateConfig(t.Config)

	return t, nil
}

// ProviderTemplateStorer persists provider templates. The actor comes from the
// context; writes are refused unless it may manage the template's scope.
type ProviderTemplateStorer interface {
	ListProviderTemplates(ctx context.Context) ([]ProviderTemplate, error)
	// GetProviderTemplate returns a template visible to the caller, or nil.
	GetProviderTemplate(ctx context.Context, id string) (*ProviderTemplate, error)
	CreateProviderTemplate(ctx context.Context, t ProviderTemplate) (*ProviderTemplate, error)
	UpdateProviderTemplate(ctx context.Context, id string, t ProviderTemplate) (*ProviderTemplate, error)
	// DeleteProviderTemplate unlinks every provider following the template;
	// the providers keep their current values.
	DeleteProviderTemplate(ctx context.Context, id string) ([]ProviderTemplateLink, error)
}
