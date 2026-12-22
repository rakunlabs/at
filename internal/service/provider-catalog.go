package service

import (
	"context"
	"slices"

	"github.com/rakunlabs/at/internal/config"
)

type ProviderCatalogEntry struct {
	Key       string `json:"key"`
	Reference string `json:"reference,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Type      string `json:"type"`
	// AuthType is the provider's auth mechanism ("" = API key, "chatgpt",
	// "copilot", "claude-code"); never a credential.
	AuthType string `json:"auth_type,omitempty"`
	// BaseURL identifies the billing vendor for price matching. It is never
	// serialized: members may use a provider without seeing its endpoint.
	BaseURL      string   `json:"-"`
	DefaultModel string   `json:"default_model"`
	Models       []string `json:"models"`
	Shared       bool     `json:"shared"`
	// ReasoningEfforts lists the efforts each model accepts. Only models with
	// a known answer are present; an empty list means non-reasoning. Pickers
	// fall back to ProviderReasoningEfforts for absent models.
	ReasoningEfforts map[string][]string `json:"reasoning_efforts,omitempty"`
	// ModelCapabilities is the resolved per-model view (detection plus
	// overrides). Models with nothing known are absent.
	ModelCapabilities map[string]ModelCapabilities `json:"model_capabilities,omitempty"`
	// ContextWindows is the configured context length (tokens) per model,
	// from the provider's model_limits. Models without a limit are absent.
	ContextWindows map[string]int `json:"context_windows,omitempty"`
}

// CatalogContextWindows returns the configured context length of each listed
// model, or nil when none is known.
func CatalogContextWindows(limits map[string]config.ModelLimit, models []string) map[string]int {
	out := map[string]int{}
	for _, model := range models {
		if limit, ok := limits[model]; ok && limit.Context > 0 {
			out[model] = limit.Context
		}
	}
	if len(out) == 0 {
		return nil
	}

	return out
}

// CatalogReasoningEfforts resolves ReasoningEfforts for a provider's models.
func CatalogReasoningEfforts(providerType string, models []string, overrides func(model string) []string) map[string][]string {
	out := map[string][]string{}
	for _, model := range models {
		if efforts, known := ModelReasoningEfforts(providerType, model, overrides(model)); known {
			out[model] = efforts
		}
	}
	if len(out) == 0 {
		return nil
	}

	return out
}

// CatalogModelCapabilities resolves every advertised chat model of a stored
// provider configuration.
func CatalogModelCapabilities(cfg config.LLMConfig, models []string) map[string]ModelCapabilities {
	out := map[string]ModelCapabilities{}
	for _, model := range models {
		if caps := ProviderModelCapabilities(cfg, model); caps.Known() {
			out[model] = caps
		}
	}
	if len(out) == 0 {
		return nil
	}

	return out
}

// ProviderChatModels is the advertised chat model list: models plus the
// default model when it is not already listed.
func ProviderChatModels(cfg config.LLMConfig) []string {
	models := slices.Clone(cfg.Models)
	if cfg.Model != "" && !slices.Contains(models, cfg.Model) {
		models = append(models, cfg.Model)
	}

	return models
}

type WorkspaceProviderCatalogStorer interface {
	ListWorkspaceProviderCatalog(context.Context) ([]ProviderCatalogEntry, error)
}
