package postgres

import (
	"context"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/pricing"
)

func TestModelPricingRules(t *testing.T) {
	p := newTestStore(t, nil)
	ctx := context.Background()
	rule := func(over int) []pricing.Rule {
		one := 1.0
		return []pricing.Rule{{InputTokensOver: over, Input: &one, Output: &one, CacheRead: &one, CacheWrite: &one}}
	}
	get := func() service.ModelPricing {
		t.Helper()
		items, err := p.ListModelPricing(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ProviderKey == "rules" && item.Model == "m" {
				return item
			}
		}
		t.Fatal("price not stored")
		return service.ModelPricing{}
	}

	if err := p.SetModelPricing(ctx, service.ModelPricing{ProviderKey: "rules", Model: "m", Source: "at-pricing", Rules: rule(100), SourceRules: rule(100)}); err != nil {
		t.Fatal(err)
	}
	// A manual edit replaces the effective rules and keeps the synced copy.
	if err := p.SetModelPricing(ctx, service.ModelPricing{ProviderKey: "rules", Model: "m", ManualOverride: true}); err != nil {
		t.Fatal(err)
	}
	got := get()
	if len(got.Rules) != 0 || !pricing.SameRules(got.SourceRules, rule(100)) {
		t.Fatalf("after override: %+v", got)
	}
	if err := p.ResetModelPricingOverride(ctx, got.ID); err != nil {
		t.Fatal(err)
	}
	if got = get(); !pricing.SameRules(got.Rules, rule(100)) || got.ManualOverride {
		t.Fatalf("after reset: %+v", got)
	}
}
