package server

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func catalogPrice(t *testing.T, vendor, model string) []service.ModelPricing {
	t.Helper()
	items, err := embeddedATModelPricing()
	if err != nil {
		t.Fatal(err)
	}
	m, _, _, ok := matchModelPricingSource(items, vendor, model)
	if !ok {
		t.Fatalf("no catalog price for %s/%s", vendor, model)
	}
	return []service.ModelPricing{{ProviderKey: "p", Model: model, PromptPricePer1M: m.PromptPricePer1M, CompletionPricePer1M: m.CompletionPricePer1M, CacheReadPricePer1M: m.CacheReadPricePer1M, CacheWritePricePer1M: m.CacheWritePricePer1M, Rules: m.Rules}}
}

func TestEstimateUsageCostConditionalRates(t *testing.T) {
	const m = 1_000_000
	offPeak := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	peak := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name, vendor, model string
		usage               service.Usage
		at                  time.Time
		want                float64 // cents
	}{
		{"haiku short", "anthropic", "claude-haiku-5-5", service.Usage{PromptTokens: 100_000, CompletionTokens: 1000}, offPeak, 1.05},
		{"haiku long", "anthropic", "claude-haiku-5-5", service.Usage{PromptTokens: 200_000, CompletionTokens: 1000}, offPeak, 10.25},
		{"cached tokens count toward length", "anthropic", "claude-haiku-5-5", service.Usage{PromptTokens: 1000, CacheReadTokens: 100_000}, offPeak, 0.55},
		{"compaction does not", "anthropic", "claude-haiku-5-5", service.Usage{PromptTokens: 200_000, RequestInputTokens: 90_000}, offPeak, 2},
		{"grok from 200K", "xai", "grok-4.7", service.Usage{PromptTokens: 200_000}, offPeak, 80},
		{"deepseek off-peak", "deepseek", "deepseek-flash", service.Usage{PromptTokens: m}, offPeak, 15},
		{"deepseek peak", "deepseek", "deepseek-flash", service.Usage{PromptTokens: m}, peak, 30},
		{"opencode go off-peak", "opencode-go", "deepseek-v4.1-flash", service.Usage{PromptTokens: m}, offPeak, 15},
		{"opencode go peak", "opencode-go", "deepseek-v4.1-flash", service.Usage{PromptTokens: m}, peak, 30},
		{"opencode go long", "opencode-go", "qwen3.7-plus", service.Usage{PromptTokens: 300_000}, offPeak, 36},
		{"deepseek holiday", "deepseek", "deepseek-flash", service.Usage{PromptTokens: m}, time.Date(2027, 10, 1, 2, 0, 0, 0, time.UTC), 15},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := estimateUsageCost(catalogPrice(t, tt.vendor, tt.model), "p", tt.model, "p/"+tt.model, tt.usage, tt.at)
			if !ok || math.Abs(got-tt.want) > 1e-6 {
				t.Fatalf("cost = %v, %v; want %v cents", got, ok, tt.want)
			}
		})
	}
}

func TestPricingVendorByHost(t *testing.T) {
	for _, tt := range []struct{ typ, url, want string }{
		{"openai", "https://api.deepseek.com/chat/completions", "deepseek"},
		{"anthropic", "https://api.deepseek.com/anthropic", "deepseek"},
		{"openai", "https://api.x.ai/v1/chat/completions", "xai"},
		{"openai", "https://opencode.ai/inference/go/openai/v1/chat/completions", "opencode-go"},
		{"anthropic", "https://opencode.ai/inference/go/anthropic", "opencode-go"},
		{"openai", "https://opencode.ai/inference/openai/v1/chat/completions", "openai"},
		{"openai", "https://api.deepseek.com.example.org/v1", "openai"},
		{"anthropic", "", "anthropic"},
	} {
		if got := pricingVendor(tt.typ, tt.url); got != tt.want {
			t.Errorf("pricingVendor(%q, %q) = %q, want %q", tt.typ, tt.url, got, tt.want)
		}
	}
}

func TestSavedFixedProfileMovesToRules(t *testing.T) {
	catalog, err := embeddedATModelPricing()
	if err != nil {
		t.Fatal(err)
	}
	store := &pricingTestBudgetStore{pricing: []service.ModelPricing{{ProviderKey: "prod", Model: "custom", Source: atPricingSource, SourceProvider: "xai", SourceModel: "grok-4.6@short", PromptPricePer1M: 2, CompletionPricePer1M: 6, CacheReadPricePer1M: 0.5}}}
	s := &Server{agentBudgetStore: store, providers: map[string]ProviderInfo{"prod": {providerType: "openai", defaultModel: "custom"}}}
	items, err := s.buildCatalogPricingPreview(context.Background(), atPricingSource, catalog, nil)
	if err != nil || len(items) != 1 {
		t.Fatalf("preview: %+v, %v", items, err)
	}
	// Base prices are equal, so only the new rules make this an update.
	if got := items[0]; got.SourceModel != "grok-4.6" || got.Status != "update" || len(got.SourceRules) != 1 {
		t.Fatalf("saved profile = %+v", got)
	}
	out := s.applyPricingSyncPreview(context.Background(), atPricingSource, items, nil, false)
	if out.Applied != 1 || len(store.set) != 1 || len(store.set[0].Rules) != 1 || len(store.set[0].SourceRules) != 1 {
		t.Fatalf("apply = %+v, stored %+v", out, store.set)
	}
}

func TestSetModelPricingRules(t *testing.T) {
	store := &pricingTestBudgetStore{}
	s := &Server{agentBudgetStore: store}
	w := httptest.NewRecorder()
	s.SetModelPricingAPI(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"provider_key":"p","model":"m","rules":[{"utc":["22:00-02:00"],"input":1,"output":1,"cache_read":0,"cache_write":0}]}`)))
	if w.Code != http.StatusBadRequest || len(store.set) != 0 {
		t.Fatalf("invalid rule: %d %s", w.Code, w.Body.String())
	}

	var args map[string]any
	if err := json.Unmarshal([]byte(`{"provider_key":"p","model":"m","input":1,"rules":[{"input_tokens_over":1000,"input":2,"output":2,"cache_read":0,"cache_write":0}]}`), &args); err != nil {
		t.Fatal(err)
	}
	if _, err := s.execModelPricingSet(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if len(store.set) != 1 || len(store.set[0].Rules) != 1 || store.set[0].Rules[0].InputTokensOver != 1000 {
		t.Fatalf("stored = %+v", store.set)
	}
	store.pricing = store.set
	if _, err := s.execModelPricingSet(context.Background(), map[string]any{"provider_key": "p", "model": "m", "input": 3.0}); err != nil {
		t.Fatal(err)
	}
	if got := store.set[len(store.set)-1]; got.PromptPricePer1M != 3 || len(got.Rules) != 1 {
		t.Fatalf("omitted rules were not kept: %+v", got)
	}
}
