package service

import (
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"

	"github.com/rakunlabs/at/internal/config"
)

// ErrProviderTemplateNotFound reports a template_id that does not name a
// template visible from the provider's workspace.
var ErrProviderTemplateNotFound = errors.New("provider template not found")

// ErrProviderTemplateChanged reports a provider save based on an older
// template revision than the stored provider follows.
var ErrProviderTemplateChanged = errors.New("the provider's template changed since this provider was loaded; reload it and apply your changes again")

// Template-managed keys. Lists and the default model are overridden as a
// whole; maps are overridden per model ("model_pricing:gpt-5").
const (
	TemplateFieldModel             = "model"
	TemplateFieldModels            = "models"
	TemplateFieldEmbeddingModels   = "embedding_models"
	TemplateFieldModelPricing      = "model_pricing"
	TemplateFieldModelLimits       = "model_limits"
	TemplateFieldModelCapabilities = "model_capabilities"
)

// TemplateManagedFields lists the JSON fields of config.LLMConfig a linked
// template owns. Credentials, endpoint, headers and availability stay with
// the provider.
var TemplateManagedFields = []string{
	TemplateFieldModel, TemplateFieldModels, TemplateFieldEmbeddingModels,
	TemplateFieldModelPricing, TemplateFieldModelLimits, TemplateFieldModelCapabilities,
}

func templateMapKey(field, model string) string { return field + ":" + model }

func sameValue(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)

	return errA == nil && errB == nil && string(ja) == string(jb)
}

func sameList(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}

	return reflect.DeepEqual(a, b)
}

func mapOverrides[V any](field string, own, tmpl map[string]V) []string {
	var out []string
	for model, value := range own {
		if t, ok := tmpl[model]; !ok || !sameValue(value, t) {
			out = append(out, templateMapKey(field, model))
		}
	}
	for model := range tmpl {
		if _, ok := own[model]; !ok {
			out = append(out, templateMapKey(field, model))
		}
	}

	return out
}

// ProviderTemplateOverrides returns the managed keys where cfg differs from
// the template, sorted. A key absent here follows the template.
func ProviderTemplateOverrides(cfg, tmpl config.LLMConfig) []string {
	var out []string
	if strings.TrimSpace(cfg.Model) != strings.TrimSpace(tmpl.Model) {
		out = append(out, TemplateFieldModel)
	}
	if !sameList(cfg.Models, tmpl.Models) {
		out = append(out, TemplateFieldModels)
	}
	if !sameList(cfg.EmbeddingModels, tmpl.EmbeddingModels) {
		out = append(out, TemplateFieldEmbeddingModels)
	}
	out = append(out, mapOverrides(TemplateFieldModelPricing, cfg.ModelPricing, tmpl.ModelPricing)...)
	out = append(out, mapOverrides(TemplateFieldModelLimits, cfg.ModelLimits, tmpl.ModelLimits)...)
	out = append(out, mapOverrides(TemplateFieldModelCapabilities, cfg.ModelCapabilities, tmpl.ModelCapabilities)...)
	sort.Strings(out)

	return out
}

func mergeTemplateMap[V any](field string, own, tmpl map[string]V, overridden map[string]bool) map[string]V {
	out := make(map[string]V, len(tmpl))
	for model, value := range tmpl {
		if !overridden[templateMapKey(field, model)] {
			out[model] = value
		}
	}
	for model, value := range own {
		if overridden[templateMapKey(field, model)] {
			out[model] = value
		}
	}
	if len(out) == 0 {
		return nil
	}

	return out
}

// MergeProviderTemplate returns cfg with every managed key that is not in
// overrides taken from the template. Non-managed fields are untouched.
func MergeProviderTemplate(cfg, tmpl config.LLMConfig, overrides []string) config.LLMConfig {
	overridden := make(map[string]bool, len(overrides))
	for _, key := range overrides {
		overridden[key] = true
	}
	if !overridden[TemplateFieldModel] {
		cfg.Model = tmpl.Model
	}
	if !overridden[TemplateFieldModels] {
		cfg.Models = append([]string(nil), tmpl.Models...)
	}
	if !overridden[TemplateFieldEmbeddingModels] {
		cfg.EmbeddingModels = append([]string(nil), tmpl.EmbeddingModels...)
	}
	served, advertised := templateModelSets(cfg)
	cfg.ModelPricing = pruneModelMap(mergeTemplateMap(TemplateFieldModelPricing, cfg.ModelPricing, tmpl.ModelPricing, overridden), served)
	cfg.ModelLimits = pruneModelMap(mergeTemplateMap(TemplateFieldModelLimits, cfg.ModelLimits, tmpl.ModelLimits, overridden), advertised)
	cfg.ModelCapabilities = pruneModelMap(mergeTemplateMap(TemplateFieldModelCapabilities, cfg.ModelCapabilities, tmpl.ModelCapabilities, overridden), advertised)

	return cfg
}

// templateModelSets mirrors the provider validators: prices may name any
// chat, embedding or default model; limits and capabilities only advertised
// chat models (the list, or the default when there is no list).
func templateModelSets(cfg config.LLMConfig) (served, advertised map[string]bool) {
	served = map[string]bool{}
	advertised = map[string]bool{}
	for _, model := range cfg.Models {
		served[model] = true
		advertised[model] = true
	}
	for _, model := range cfg.EmbeddingModels {
		served[model] = true
	}
	if cfg.Model != "" {
		served[cfg.Model] = true
		if len(cfg.Models) == 0 {
			advertised[cfg.Model] = true
		}
	}

	return served, advertised
}

// pruneModelMap drops entries for models the provider no longer serves, so a
// template that removes a model (or a provider keeping its own model list)
// never leaves a config the provider validators would refuse on next save.
func pruneModelMap[V any](m map[string]V, keep map[string]bool) map[string]V {
	for model := range m {
		if !keep[model] {
			delete(m, model)
		}
	}
	if len(m) == 0 {
		return nil
	}

	return m
}

// pruneTemplateOverrides drops per-model override keys whose model the merged
// config no longer serves; a removed model leaves nothing to keep.
func pruneTemplateOverrides(cfg config.LLMConfig, overrides []string) []string {
	served, advertised := templateModelSets(cfg)
	var out []string
	for _, key := range overrides {
		field, model, perModel := strings.Cut(key, ":")
		switch {
		case !perModel:
		case field == TemplateFieldModelPricing && !served[model]:
			continue
		case (field == TemplateFieldModelLimits || field == TemplateFieldModelCapabilities) && !advertised[model]:
			continue
		}
		out = append(out, key)
	}

	return out
}

// ApplyProviderTemplateRaw writes the merged managed fields into a stored
// provider config without decoding the rest, so encrypted credentials and
// unknown keys are kept byte-for-byte.
func ApplyProviderTemplateRaw(raw []byte, tmpl config.LLMConfig, version string) ([]byte, bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, false, err
	}
	var cfg config.LLMConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, false, err
	}
	merged := MergeProviderTemplate(cfg, tmpl, cfg.TemplateOverrides)
	merged.TemplateOverrides = pruneTemplateOverrides(merged, cfg.TemplateOverrides)
	merged.TemplateVersion = version
	encoded, err := json.Marshal(merged)
	if err != nil {
		return nil, false, err
	}
	var mergedFields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &mergedFields); err != nil {
		return nil, false, err
	}
	changed := false
	for _, field := range append([]string{"template_overrides", "template_version"}, TemplateManagedFields...) {
		value, ok := mergedFields[field]
		if !ok || string(value) == "null" {
			if _, had := fields[field]; had {
				delete(fields, field)
				changed = true
			}
			continue
		}
		if string(fields[field]) != string(value) {
			fields[field] = value
			changed = true
		}
	}
	if !changed {
		return raw, false, nil
	}
	out, err := json.Marshal(fields)

	return out, true, err
}

func templateMapValue[V any](m map[string]V, model string) (V, bool) {
	v, ok := m[model]
	return v, ok
}

func sameMapEntry[V any](a, b map[string]V, model string) bool {
	va, okA := templateMapValue(a, model)
	vb, okB := templateMapValue(b, model)

	return okA == okB && (!okA || sameValue(va, vb))
}

// sameManagedValue reports whether a and b hold the same value for one
// managed key ("models", "model_pricing:gpt-5", ...).
func sameManagedValue(a, b config.LLMConfig, key string) bool {
	field, model, _ := strings.Cut(key, ":")
	switch field {
	case TemplateFieldModel:
		return strings.TrimSpace(a.Model) == strings.TrimSpace(b.Model)
	case TemplateFieldModels:
		return sameList(a.Models, b.Models)
	case TemplateFieldEmbeddingModels:
		return sameList(a.EmbeddingModels, b.EmbeddingModels)
	case TemplateFieldModelPricing:
		return sameMapEntry(a.ModelPricing, b.ModelPricing, model)
	case TemplateFieldModelLimits:
		return sameMapEntry(a.ModelLimits, b.ModelLimits, model)
	case TemplateFieldModelCapabilities:
		return sameMapEntry(a.ModelCapabilities, b.ModelCapabilities, model)
	}

	return false
}

// ReconcileProviderTemplate computes the overrides of a provider save and
// returns cfg with every non-overridden managed value taken from the
// template. prev is the stored config (nil on create).
//
// A value that differs from the template becomes an override only when the
// writer changed it (it differs from the stored value) or it already was one.
// Otherwise a form opened before a template update, and saved for an
// unrelated edit, would turn every value it still showed from the old
// template into an override and stop following the template.
func ReconcileProviderTemplate(cfg config.LLMConfig, prev *config.LLMConfig, tmpl config.LLMConfig) config.LLMConfig {
	overrides := ProviderTemplateOverrides(cfg, tmpl)
	if prev != nil && prev.TemplateID == cfg.TemplateID {
		was := make(map[string]bool, len(prev.TemplateOverrides))
		for _, key := range prev.TemplateOverrides {
			was[key] = true
		}
		kept := overrides[:0]
		for _, key := range overrides {
			if was[key] || !sameManagedValue(cfg, *prev, key) {
				kept = append(kept, key)
			}
		}
		overrides = kept
	}
	if len(overrides) == 0 {
		overrides = nil
	}
	cfg = MergeProviderTemplate(cfg, tmpl, overrides)
	cfg.TemplateOverrides = pruneTemplateOverrides(cfg, overrides)

	return cfg
}
