package postgres

import (
	"errors"
	"reflect"
	"testing"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

func TestProviderTemplateLinkPropagation(t *testing.T) {
	p, adminCtx, _, _ := workspaceFixture(t)

	tmpl, err := p.CreateProviderTemplate(adminCtx, service.ProviderTemplate{Name: "Gateway", Config: config.LLMConfig{
		Type: "openai", Model: "a", Models: []string{"a", "b"},
		ModelPricing: map[string]config.ModelPrice{"a": {Input: 1, Output: 2}, "b": {Input: 3, Output: 4}},
	}})
	if err != nil {
		t.Fatalf("create template: %v", err)
	}

	if _, err := p.CreateProvider(adminCtx, service.ProviderRecord{Key: "missing", Config: config.LLMConfig{Type: "openai", TemplateID: "nope"}}); !errors.Is(err, service.ErrProviderTemplateNotFound) {
		t.Fatalf("unknown template: %v", err)
	}

	follow := tmpl.Config
	follow.TemplateID = tmpl.ID
	follow.APIKey = "secret"
	if _, err := p.CreateProvider(adminCtx, service.ProviderRecord{Key: "follow", Config: follow}); err != nil {
		t.Fatalf("create follower: %v", err)
	}
	own := follow
	own.ModelPricing = map[string]config.ModelPrice{"a": {Input: 1, Output: 2}, "b": {Input: 30, Output: 40}}
	created, err := p.CreateProvider(adminCtx, service.ProviderRecord{Key: "own", Config: own})
	if err != nil {
		t.Fatalf("create overriding provider: %v", err)
	}
	if !reflect.DeepEqual(created.Config.TemplateOverrides, []string{"model_pricing:b"}) {
		t.Fatalf("overrides: %v", created.Config.TemplateOverrides)
	}

	next := tmpl.Config
	next.Models = []string{"a", "b", "c"}
	next.ModelPricing = map[string]config.ModelPrice{"a": {Input: 5, Output: 6}, "b": {Input: 3, Output: 4}, "c": {Input: 7, Output: 8}}
	updated, err := p.UpdateProviderTemplate(adminCtx, tmpl.ID, service.ProviderTemplate{Name: tmpl.Name, Config: next})
	if err != nil || updated == nil {
		t.Fatalf("update template: %+v %v", updated, err)
	}
	if len(updated.Updated) != 2 || updated.LinkedProviders != 2 {
		t.Fatalf("propagated: %+v (linked %d)", updated.Updated, updated.LinkedProviders)
	}

	got, err := p.GetProvider(adminCtx, "follow")
	if err != nil || got == nil {
		t.Fatalf("get follower: %v", err)
	}
	if !reflect.DeepEqual(got.Config.Models, next.Models) || got.Config.ModelPricing["a"].Input != 5 || got.Config.APIKey != "secret" {
		t.Fatalf("follower: %+v", got.Config)
	}
	got, _ = p.GetProvider(adminCtx, "own")
	if got.Config.ModelPricing["b"].Input != 30 || got.Config.ModelPricing["c"].Input != 7 || got.Config.ModelPricing["a"].Input != 5 {
		t.Fatalf("override not kept: %+v", got.Config.ModelPricing)
	}

	// A save based on the provider as it was before the template update is
	// refused instead of turning the old values into overrides.
	stale := created.Config
	stale.APIKey = ""
	if _, err := p.UpdateProvider(adminCtx, "own", service.ProviderRecord{Key: "own", Config: stale}); !errors.Is(err, service.ErrProviderTemplateChanged) {
		t.Fatalf("stale save: %v", err)
	}
	// The current revision saves, and an unchanged value stays the template's.
	current, _ := p.GetProvider(adminCtx, "own")
	saved, err := p.UpdateProvider(adminCtx, "own", service.ProviderRecord{Key: "own", Config: current.Config})
	if err != nil || saved == nil {
		t.Fatalf("current save: %+v %v", saved, err)
	}
	if again, _ := p.GetProvider(adminCtx, "own"); !reflect.DeepEqual(again.Config.TemplateOverrides, []string{"model_pricing:b"}) {
		t.Fatalf("overrides after save: %v", again.Config.TemplateOverrides)
	}

	links, err := p.DeleteProviderTemplate(adminCtx, tmpl.ID)
	if err != nil || len(links) != 2 {
		t.Fatalf("delete: %+v %v", links, err)
	}
	got, _ = p.GetProvider(adminCtx, "follow")
	if got.Config.TemplateID != "" || got.Config.TemplateVersion != "" || len(got.Config.Models) != 3 || got.Config.APIKey != "secret" {
		t.Fatalf("after unlink: %+v", got.Config)
	}
}
