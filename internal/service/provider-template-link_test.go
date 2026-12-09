package service

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/rakunlabs/at/internal/config"
)

func TestProviderTemplateOverridesAndMerge(t *testing.T) {
	tmpl := config.LLMConfig{
		Model:  "a",
		Models: []string{"a", "b"},
		ModelPricing: map[string]config.ModelPrice{
			"a": {Input: 1, Output: 2},
			"b": {Input: 3, Output: 4},
		},
	}

	tests := []struct {
		name      string
		cfg       config.LLMConfig
		overrides []string
	}{
		{name: "same as template", cfg: tmpl},
		{
			name: "own price and default",
			cfg: config.LLMConfig{Model: "b", Models: []string{"a", "b"}, ModelPricing: map[string]config.ModelPrice{
				"a": {Input: 1, Output: 2}, "b": {Input: 9, Output: 9},
			}},
			overrides: []string{"model", "model_pricing:b"},
		},
		{
			name:      "removed price and own list",
			cfg:       config.LLMConfig{Model: "a", Models: []string{"a"}, ModelPricing: map[string]config.ModelPrice{"a": {Input: 1, Output: 2}}},
			overrides: []string{"model_pricing:b", "models"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ProviderTemplateOverrides(tt.cfg, tmpl)
			if len(got) != len(tt.overrides) || (len(got) > 0 && !reflect.DeepEqual(got, tt.overrides)) {
				t.Fatalf("overrides = %v, want %v", got, tt.overrides)
			}
		})
	}

	// The template gains a model and changes a price; overrides survive.
	next := config.LLMConfig{
		Model:  "c",
		Models: []string{"a", "b", "c"},
		ModelPricing: map[string]config.ModelPrice{
			"a": {Input: 5, Output: 6}, "b": {Input: 3, Output: 4}, "c": {Input: 7, Output: 8},
		},
	}
	own := tests[1].cfg
	merged := MergeProviderTemplate(own, next, tests[1].overrides)
	if merged.Model != "b" || !reflect.DeepEqual(merged.Models, next.Models) {
		t.Fatalf("merged models: %+v", merged)
	}
	if merged.ModelPricing["a"].Input != 5 || merged.ModelPricing["b"].Input != 9 || merged.ModelPricing["c"].Input != 7 {
		t.Fatalf("merged prices: %+v", merged.ModelPricing)
	}
}

func TestApplyProviderTemplateRawKeepsOtherFields(t *testing.T) {
	raw := []byte(`{"type":"openai","api_key":"enc:secret","unknown":1,"template_id":"t","template_overrides":["model_pricing:a"],"models":["a"],"model_pricing":{"a":{"input":9,"output":9}}}`)
	tmpl := config.LLMConfig{Models: []string{"a", "b"}, ModelPricing: map[string]config.ModelPrice{"a": {Input: 1, Output: 1}, "b": {Input: 2, Output: 2}}}

	out, changed, err := ApplyProviderTemplateRaw(raw, tmpl, "v1")
	if err != nil || !changed {
		t.Fatalf("apply: %v %v", changed, err)
	}
	var fields map[string]any
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["api_key"] != "enc:secret" || fields["unknown"] != float64(1) || fields["template_id"] != "t" {
		t.Fatalf("non-managed fields changed: %s", out)
	}
	prices := fields["model_pricing"].(map[string]any)
	if prices["a"].(map[string]any)["input"] != float64(9) || prices["b"].(map[string]any)["input"] != float64(2) {
		t.Fatalf("prices: %s", out)
	}
	if _, changed, _ := ApplyProviderTemplateRaw(out, tmpl, "v1"); changed {
		t.Fatal("second apply should be a no-op")
	}
}

func TestReconcileProviderTemplateKeepsOnlyChanges(t *testing.T) {
	next := config.LLMConfig{Models: []string{"a", "b"}, ModelPricing: map[string]config.ModelPrice{"a": {Input: 2, Output: 2}, "b": {Input: 3, Output: 3}}}

	// The stored row is out of sync (e.g. written before linking rules), and
	// the writer resends it unchanged: nothing becomes the person's own.
	stored := config.LLMConfig{TemplateID: "t", Models: []string{"a", "b"}, ModelPricing: map[string]config.ModelPrice{"a": {Input: 1, Output: 1}, "b": {Input: 3, Output: 3}}}
	form := stored
	got := ReconcileProviderTemplate(form, &stored, next)
	if len(got.TemplateOverrides) != 0 || got.ModelPricing["a"].Input != 2 {
		t.Fatalf("unchanged value became an override: %+v", got)
	}

	// A value the person actually changed is kept.
	stored = next
	stored.TemplateID = "t"
	form = stored
	form.ModelPricing = map[string]config.ModelPrice{"a": {Input: 9, Output: 9}, "b": {Input: 3, Output: 3}}
	got = ReconcileProviderTemplate(form, &stored, next)
	if !reflect.DeepEqual(got.TemplateOverrides, []string{"model_pricing:a"}) || got.ModelPricing["a"].Input != 9 {
		t.Fatalf("own change lost: %+v", got)
	}
}

func TestMergeProviderTemplatePrunesRemovedModels(t *testing.T) {
	tmpl := config.LLMConfig{Models: []string{"a"}, ModelPricing: map[string]config.ModelPrice{"a": {Input: 1, Output: 1}}}
	raw := []byte(`{"type":"openai","template_id":"t","template_overrides":["model_pricing:b"],"models":["a","b"],"model_pricing":{"a":{"input":1,"output":1},"b":{"input":5,"output":5}},"model_limits":{"b":{"context":10,"output":5}}}`)

	out, changed, err := ApplyProviderTemplateRaw(raw, tmpl, "v1")
	if err != nil || !changed {
		t.Fatalf("apply: %v %v", changed, err)
	}
	var cfg config.LLMConfig
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Models) != 1 || len(cfg.ModelPricing) != 1 || cfg.ModelLimits != nil || len(cfg.TemplateOverrides) != 0 {
		t.Fatalf("removed model left behind: %s", out)
	}
}
