package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

// ─── Provider Template Tool Executors ───

var providerTemplateToolSchemas = []builtinToolDef{
	{Name: "provider_template_list", Description: "List provider templates visible in the current workspace (workspace templates plus installation-wide ones), with how many providers follow each. A template carries a provider type, endpoint, model list, default model and per-model prices, limits and capabilities, never credentials.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "provider_template_get", Description: "Get one provider template by id, or several when `id` is a list, including its full config (models, model_pricing, model_limits, model_capabilities).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("Template ID.")}, "required": []string{"id"}}},
	{Name: "provider_template_create", Description: "Create a provider template. `config` has the provider_create.config shape; put the models in config.models, the default in config.model and prices in config.model_pricing ({model: {input, output, cache_read?, cache_write?}}, USD per 1M tokens). Credentials are dropped. global=true makes it visible in every workspace (platform administrators only); otherwise it belongs to the current workspace and needs providers.write.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":        map[string]any{"type": "string", "description": "Template name (unique per scope)"},
			"description": map[string]any{"type": "string"},
			"key":         map[string]any{"type": "string", "description": "Suggested provider key for providers created from it"},
			"global":      map[string]any{"type": "boolean", "description": "Visible in every workspace (platform administrators only)"},
			"config":      map[string]any{"type": "object", "description": "Provider config; config.type is required"},
		},
		"required": []string{"name", "config"},
	}},
	{Name: "provider_template_update", Description: "Update a provider template. Omitted fields keep their value; a given `config` replaces the whole config (read it with provider_template_get first). The change is written into every provider linked to the template immediately: models, default model, embedding models and per-model prices, limits and capabilities follow the template unless that provider changed the value itself (its overrides). Returns the providers that were updated.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":          map[string]any{"type": "string", "description": "Template ID"},
			"name":        map[string]any{"type": "string"},
			"description": map[string]any{"type": "string"},
			"key":         map[string]any{"type": "string"},
			"config":      map[string]any{"type": "object", "description": "Full replacement config"},
		},
		"required": []string{"id"},
	}},
	{Name: "provider_template_delete", Description: "Delete a provider template. Linked providers are unlinked and keep their current models and prices.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Template ID"}}, "required": []string{"id"}}},
	{Name: "provider_create_from_template", Description: "Create a workspace provider from a template and link it, so later template changes (new models, prices) reach it. Supply the credentials the template leaves out. Values the provider later changes itself become overrides and are kept on template updates.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"template_id": map[string]any{"type": "string", "description": "Template ID"},
			"key":         map[string]any{"type": "string", "description": "Provider key; defaults to the template's key"},
			"api_key":     map[string]any{"type": "string", "description": "API key for the new provider"},
			"base_url":    map[string]any{"type": "string", "description": "Override the template's base URL"},
		},
		"required": []string{"template_id"},
	}},
}

func (s *Server) providerTemplateToolStore() (service.ProviderTemplateStorer, error) {
	store, ok := s.store.(service.ProviderTemplateStorer)
	if !ok || s.store == nil {
		return nil, fmt.Errorf("provider template store not configured")
	}

	return store, nil
}

func marshalToolResult(v any) (string, error) {
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal result: %w", err)
	}

	return string(out), nil
}

func (s *Server) execProviderTemplateList(ctx context.Context, _ map[string]any) (string, error) {
	store, err := s.providerTemplateToolStore()
	if err != nil {
		return "", err
	}
	items, err := store.ListProviderTemplates(ctx)
	if err != nil {
		return "", fmt.Errorf("list provider templates: %w", err)
	}
	type summary struct {
		ID              string   `json:"id"`
		Name            string   `json:"name"`
		Description     string   `json:"description,omitempty"`
		Global          bool     `json:"global"`
		Type            string   `json:"type"`
		Key             string   `json:"key,omitempty"`
		DefaultModel    string   `json:"default_model,omitempty"`
		Models          []string `json:"models,omitempty"`
		PricedModels    int      `json:"priced_models"`
		LinkedProviders int      `json:"linked_providers"`
		CanEdit         bool     `json:"can_edit"`
	}
	out := make([]summary, 0, len(items))
	for _, t := range items {
		out = append(out, summary{
			ID: t.ID, Name: t.Name, Description: t.Description, Global: t.Global, Type: t.Config.Type, Key: t.Key,
			DefaultModel: t.Config.Model, Models: t.Config.Models, PricedModels: len(t.Config.ModelPricing),
			LinkedProviders: t.LinkedProviders, CanEdit: t.CanEdit,
		})
	}

	return marshalToolResult(map[string]any{"templates": out})
}

func (s *Server) execProviderTemplateGet(ctx context.Context, args map[string]any) (string, error) {
	store, err := s.providerTemplateToolStore()
	if err != nil {
		return "", err
	}

	return multiGet(ctx, args, "id", func(ctx context.Context, id string) (string, error) {
		t, err := store.GetProviderTemplate(ctx, id)
		if err != nil {
			return "", fmt.Errorf("get provider template: %w", err)
		}
		if t == nil {
			return "", fmt.Errorf("provider template %q not found", id)
		}
		return marshalToolResult(t)
	})
}

func (s *Server) execProviderTemplateCreate(ctx context.Context, args map[string]any) (string, error) {
	store, err := s.providerTemplateToolStore()
	if err != nil {
		return "", err
	}
	cfg, err := decodeLLMConfig(args["config"])
	if err != nil {
		return "", fmt.Errorf("config: %w", err)
	}
	if msg := validateProviderTemplateModels(cfg); msg != "" {
		return "", fmt.Errorf("%s", msg)
	}
	global, _ := args["global"].(bool)
	t, err := service.NormalizeProviderTemplate(service.ProviderTemplate{
		Name: stringArg(args, "name"), Description: stringArg(args, "description"), Key: stringArg(args, "key"),
		Global: global, Config: cfg,
	})
	if err != nil {
		return "", err
	}
	created, err := store.CreateProviderTemplate(ctx, t)
	if err != nil {
		return "", fmt.Errorf("create provider template: %w", err)
	}

	return marshalToolResult(created)
}

func (s *Server) execProviderTemplateUpdate(ctx context.Context, args map[string]any) (string, error) {
	store, err := s.providerTemplateToolStore()
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(stringArg(args, "id"))
	if id == "" {
		return "", fmt.Errorf("id is required")
	}
	current, err := store.GetProviderTemplate(ctx, id)
	if err != nil {
		return "", fmt.Errorf("read provider template: %w", err)
	}
	if current == nil {
		return "", fmt.Errorf("provider template %q not found", id)
	}
	next := *current
	for field, target := range map[string]*string{"name": &next.Name, "description": &next.Description, "key": &next.Key} {
		if value, ok := args[field].(string); ok {
			*target = value
		}
	}
	if raw, ok := args["config"]; ok && raw != nil {
		cfg, err := decodeLLMConfig(raw)
		if err != nil {
			return "", fmt.Errorf("config: %w", err)
		}
		next.Config = cfg
	}
	if msg := validateProviderTemplateModels(next.Config); msg != "" {
		return "", fmt.Errorf("%s", msg)
	}
	next, err = service.NormalizeProviderTemplate(next)
	if err != nil {
		return "", err
	}
	updated, err := store.UpdateProviderTemplate(ctx, id, next)
	if err != nil {
		return "", fmt.Errorf("update provider template: %w", err)
	}
	if updated == nil {
		return "", fmt.Errorf("provider template %q not found or not editable", id)
	}
	s.refreshTemplateLinkedProviders(updated.Updated)

	return marshalToolResult(updated)
}

func (s *Server) execProviderTemplateDelete(ctx context.Context, args map[string]any) (string, error) {
	store, err := s.providerTemplateToolStore()
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(stringArg(args, "id"))
	if id == "" {
		return "", fmt.Errorf("id is required")
	}
	links, err := store.DeleteProviderTemplate(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("provider template %q not found", id)
	}
	if err != nil {
		return "", fmt.Errorf("delete provider template: %w", err)
	}
	s.refreshTemplateLinkedProviders(links)

	return marshalToolResult(map[string]any{"deleted": id, "unlinked_providers": links})
}

func (s *Server) execProviderCreateFromTemplate(ctx context.Context, args map[string]any) (string, error) {
	store, err := s.providerTemplateToolStore()
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(stringArg(args, "template_id"))
	if id == "" {
		return "", fmt.Errorf("template_id is required")
	}
	tmpl, err := store.GetProviderTemplate(ctx, id)
	if err != nil {
		return "", fmt.Errorf("read provider template: %w", err)
	}
	if tmpl == nil {
		return "", fmt.Errorf("provider template %q not found", id)
	}
	key := strings.TrimSpace(stringArg(args, "key"))
	if key == "" {
		key = tmpl.Key
	}
	if key == "" {
		return "", fmt.Errorf("key is required (the template suggests none)")
	}
	cfg := tmpl.Config
	cfg.TemplateID = tmpl.ID
	if v := stringArg(args, "api_key"); v != "" {
		cfg.APIKey = v
	}
	if v := strings.TrimSpace(stringArg(args, "base_url")); v != "" {
		cfg.BaseURL = v
	}

	return s.execProviderCreate(ctx, map[string]any{"key": key, "config": cfg})
}

// validateProviderTemplateModels applies the provider editor's model metadata
// checks to a template, so a linked provider never receives invalid values.
func validateProviderTemplateModels(cfg config.LLMConfig) string {
	for _, check := range []func(config.LLMConfig) string{validateEmbeddingConfig, validateModelLimits, validateModelCapabilities, validateModelPricing} {
		if msg := check(cfg); msg != "" {
			return msg
		}
	}

	return ""
}
