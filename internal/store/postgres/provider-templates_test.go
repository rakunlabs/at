package postgres

import (
	"errors"
	"testing"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

func TestProviderTemplatesScopeAndSecrets(t *testing.T) {
	p, adminCtx, w, _ := workspaceFixture(t)
	memberCtx := workspaceMember(t, p, adminCtx, w.ID, workspaceUser(t, p, "tmpl-member"), "member")

	local, err := p.CreateProviderTemplate(adminCtx, service.ProviderTemplate{
		Name: "Company Azure", Key: "azure", Config: config.LLMConfig{
			Type: "azure", BaseURL: "https://example.invalid", APIKey: "secret", RefreshToken: "rt", Models: []string{"gpt-5"},
		},
	})
	if err != nil {
		t.Fatalf("create workspace template: %v", err)
	}
	if local.Global || local.WorkspaceID != w.ID || local.Config.APIKey != "" || local.Config.RefreshToken != "" {
		t.Fatalf("unexpected template: %+v", local)
	}
	global, err := p.CreateProviderTemplate(adminCtx, service.ProviderTemplate{Name: "Everyone", Global: true, Config: config.LLMConfig{Type: "openai"}})
	if err != nil || !global.Global {
		t.Fatalf("create global template: %+v %v", global, err)
	}
	if _, err := p.CreateProviderTemplate(adminCtx, service.ProviderTemplate{Name: "company azure", Config: config.LLMConfig{Type: "openai"}}); !errors.Is(err, service.ErrProviderTemplateNameConflict) {
		t.Fatalf("duplicate name: %v", err)
	}

	// Members read both scopes but manage neither.
	items, err := p.ListProviderTemplates(memberCtx)
	if err != nil || len(items) != 2 {
		t.Fatalf("member list: %+v %v", items, err)
	}
	for _, item := range items {
		if item.CanEdit {
			t.Fatalf("member must not edit %q", item.Name)
		}
	}
	if _, err := p.CreateProviderTemplate(memberCtx, service.ProviderTemplate{Name: "x", Config: config.LLMConfig{Type: "openai"}}); !errors.Is(err, service.ErrAccessDenied) {
		t.Fatalf("member create: %v", err)
	}
	if _, err := p.DeleteProviderTemplate(memberCtx, local.ID); !errors.Is(err, service.ErrAccessDenied) {
		t.Fatalf("member delete: %v", err)
	}

	updated, err := p.UpdateProviderTemplate(adminCtx, local.ID, service.ProviderTemplate{Name: "Company Azure 2", Config: config.LLMConfig{Type: "azure", APIKey: "again"}})
	if err != nil || updated == nil || updated.Name != "Company Azure 2" || updated.Config.APIKey != "" || updated.WorkspaceID != w.ID {
		t.Fatalf("update: %+v %v", updated, err)
	}
	if _, err := p.DeleteProviderTemplate(adminCtx, global.ID); err != nil {
		t.Fatalf("delete global: %v", err)
	}
	if items, _ := p.ListProviderTemplates(adminCtx); len(items) != 1 {
		t.Fatalf("after delete: %+v", items)
	}
}
