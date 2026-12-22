package service

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ReasoningEffortValidator is an optional adapter guard for agent reasoning effort.
// Support here describes the adapter, not model capability: upstream models may
// still reject an effort. Empty effort leaves the provider default unchanged.
type ReasoningEffortValidator interface {
	ValidateReasoningEffort(effort string) error
}

// ReasoningEffortLevels is the whole reasoning-effort vocabulary in ascending
// order. It is the union of the provider vocabularies: OpenAI uses all seven,
// Anthropic's output_config.effort uses low..max, and Gemini's thinking levels
// use minimal..high.
var ReasoningEffortLevels = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// ValidateReasoningEffort checks the exact, case-sensitive configuration vocabulary.
func ValidateReasoningEffort(effort string) error {
	if effort == "" || slices.Contains(ReasoningEffortLevels, effort) {
		return nil
	}

	return fmt.Errorf("invalid reasoning_effort %q: expected empty or one of %s", effort, strings.Join(ReasoningEffortLevels, ", "))
}

// ProviderReasoningEfforts lists the efforts an adapter can express, not what
// a particular model accepts (see ModelReasoningEfforts). Empty means the
// adapter has no reasoning-effort mapping.
func ProviderReasoningEfforts(providerType string) []string {
	switch providerType {
	case "openai", "azure", "vertex":
		// Forwarded verbatim; the upstream model decides.
		return ReasoningEffortLevels
	case "anthropic":
		// output_config.effort on adaptive models, a thinking budget on the
		// extended-thinking generation.
		return []string{"low", "medium", "high", "xhigh", "max"}
	case "minimax":
		// Anthropic-compatible API: output_config.effort on M3.1-Flash,
		// extended-thinking budgets on older models.
		return []string{"low", "medium", "high", "xhigh", "max"}
	case "gemini", "vertex-gemini":
		// thinkingLevel on Gemini 3+ (XHIGH on Gemini 4 Neon/Hydrogen),
		// thinkingBudget on 2.5.
		return []string{"minimal", "low", "medium", "high", "xhigh"}
	}

	return nil
}

// ValidateProviderReasoningEffort checks adapter support, not model capability.
// It neither rewrites model IDs nor maps one effort to another or caps output tokens.
func ValidateProviderReasoningEffort(providerType, effort string) error {
	if err := ValidateReasoningEffort(effort); err != nil {
		return err
	}
	if effort == "" || slices.Contains(ProviderReasoningEfforts(providerType), effort) {
		return nil
	}

	return fmt.Errorf("reasoning_effort %q is not supported by provider type %q", effort, providerType)
}

// ValidateModelReasoningEffortOverride checks an operator-declared effort list
// for one model: known levels, no duplicates, all expressible by the adapter.
// An empty list is valid and declares the model non-reasoning.
func ValidateModelReasoningEffortOverride(providerType string, efforts []string) error {
	seen := make(map[string]bool, len(efforts))
	for _, effort := range efforts {
		if effort == "" {
			return fmt.Errorf("reasoning effort must not be empty")
		}
		if seen[effort] {
			return fmt.Errorf("reasoning effort %q is listed twice", effort)
		}
		seen[effort] = true
		if err := ValidateProviderReasoningEffort(providerType, effort); err != nil {
			return err
		}
	}

	return nil
}

// ModelReasoningEfforts reports the efforts a model accepts, in ascending
// order. An operator override (non-nil, possibly empty) wins over detection.
// known is false when the model is not recognised; callers then fall back to
// ProviderReasoningEfforts for pickers and advertise nothing to catalog
// clients rather than guessing.
func ModelReasoningEfforts(providerType, model string, override []string) (efforts []string, known bool) {
	if override != nil {
		return sortEfforts(slices.DeleteFunc(slices.Clone(override), func(e string) bool {
			return !slices.Contains(ProviderReasoningEfforts(providerType), e)
		})), true
	}

	return DetectModelReasoningEfforts(providerType, model)
}

// DetectModelReasoningEfforts derives efforts from the model family, following
// the providers' published per-model tables. Only named families are
// recognised: an OpenAI-compatible endpoint serving an unfamiliar model is
// reported unknown rather than assumed to reason.
func DetectModelReasoningEfforts(providerType, model string) ([]string, bool) {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	if id == "" {
		return nil, false
	}

	switch providerType {
	case "anthropic":
		return claudeReasoningEfforts(id)
	case "gemini", "vertex-gemini":
		return geminiReasoningEfforts(id)
	case "minimax":
		return minimaxReasoningEfforts(id)
	case "vertex":
		// The OpenAI-compatible Vertex endpoint maps reasoning_effort onto
		// Gemini thinking with the OpenAI low/medium/high vocabulary.
		if strings.HasPrefix(id, "gemini-") {
			efforts, known := geminiReasoningEfforts(id)
			return slices.DeleteFunc(efforts, func(e string) bool { return e == "minimal" || e == "xhigh" }), known
		}
		return openAIReasoningEfforts(id)
	case "openai", "azure":
		return openAIReasoningEfforts(id)
	}

	return nil, false
}

func sortEfforts(efforts []string) []string {
	slices.SortFunc(efforts, func(a, b string) int {
		return slices.Index(ReasoningEffortLevels, a) - slices.Index(ReasoningEffortLevels, b)
	})

	return efforts
}

// ─── Anthropic ───

// AnthropicThinkingMode classifies how a Claude model expresses reasoning:
//
//	adaptive        thinking {type: adaptive} + output_config.effort (4.6+;
//	                4.7+ rejects {type: enabled} with a 400)
//	extended_effort extended thinking budget plus output_config.effort (Opus 4.5)
//	extended        extended thinking budget only
//	none            no thinking support
//	""              not a recognised Claude model
func AnthropicThinkingMode(model string) string {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	id = strings.ReplaceAll(id, ".", "-")

	if strings.Contains(id, "claude-3-7-sonnet") {
		return "extended"
	}
	if legacyClaudeRe.MatchString(id) {
		return "none"
	}
	m := claudeRe.FindStringSubmatch(id)
	if m == nil {
		return ""
	}
	family := m[1]
	if m[2] == "preview" {
		// Claude Mythos Preview: adaptive and extended.
		return "adaptive"
	}
	major, _ := strconv.Atoi(m[2])
	minor := 0
	if m[3] != "" {
		minor, _ = strconv.Atoi(m[3])
	}
	version := major*100 + minor

	switch family {
	case "fable", "mythos":
		return "adaptive"
	case "opus":
		switch {
		case version >= 406:
			return "adaptive"
		case version == 405:
			return "extended_effort"
		default:
			return "extended"
		}
	case "sonnet":
		if version >= 406 {
			return "adaptive"
		}
		return "extended"
	case "haiku":
		if version >= 505 {
			return "adaptive"
		}
		if version >= 405 {
			return "extended"
		}
		return "none"
	}

	return ""
}

// AnthropicHidesThinkingByDefault reports whether the API omits thinking text
// unless `thinking.display: "summarized"` is requested: Claude 5 and later
// models and Mythos Preview. Streams then show nothing while the model thinks.
func AnthropicHidesThinkingByDefault(model string) bool {
	if AnthropicThinkingMode(model) != "adaptive" {
		return false
	}
	id := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(model)), ".", "-")
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	m := claudeRe.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	if m[2] == "preview" {
		return true
	}
	major, _ := strconv.Atoi(m[2])
	return major >= 5
}

// claudeFamilyVersion parses a Claude model ID into its family and a
// major*100+minor version ("claude-opus-5-6" → "opus", 506). Mythos Preview
// and unrecognised IDs report ok=false.
func claudeFamilyVersion(model string) (family string, version int, ok bool) {
	id := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(model)), ".", "-")
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	m := claudeRe.FindStringSubmatch(id)
	if m == nil || m[2] == "preview" {
		return "", 0, false
	}
	major, _ := strconv.Atoi(m[2])
	minor := 0
	if m[3] != "" {
		minor, _ = strconv.Atoi(m[3])
	}

	return m[1], major*100 + minor, true
}

// AnthropicRejectsForcedToolUse reports whether a Claude model answers a
// forced tool_choice ({type: "any"} or {type: "tool"}) with a 400 regardless
// of thinking settings: Fable and Mythos 5.1+, Opus 5.5+ and Sonnet 5.5+
// (platform.claude.com tool-use docs, "Forcing tool use").
func AnthropicRejectsForcedToolUse(model string) bool {
	family, version, ok := claudeFamilyVersion(model)
	if !ok {
		return false
	}
	switch family {
	case "fable", "mythos":
		return version >= 501
	case "opus", "sonnet":
		return version >= 505
	}

	return false
}

// AnthropicAcceptsThinkingType reports whether a Claude model accepts an
// explicit thinking.type of "disabled" or "between_tools", following the
// "Thinking types by model" table: only Sonnet 5.5 takes between_tools, and
// Fable, Mythos, Opus 5.5+ and Sonnet 5.5+ always think (disabled is a 400).
// Other types and unrecognised models report true; the API stays the judge.
func AnthropicAcceptsThinkingType(model, thinkingType string) bool {
	if thinkingType != "disabled" && thinkingType != "between_tools" {
		return true
	}
	if strings.Contains(strings.ToLower(model), "claude-mythos-preview") {
		return false
	}
	family, version, ok := claudeFamilyVersion(model)
	if !ok {
		return true
	}
	if thinkingType == "between_tools" {
		return family == "sonnet" && version == 505
	}
	switch family {
	case "fable", "mythos":
		return false
	case "opus", "sonnet":
		return version < 505
	}

	return true
}

var (
	// so a trailing 8-digit date snapshot is never read as a version.
	claudeRe       = regexp.MustCompile(`claude-(opus|sonnet|haiku|fable|mythos)-(\d+|preview)(?:-(\d{1,2}))?(?:$|[^0-9])`)
	legacyClaudeRe = regexp.MustCompile(`claude-(?:3|3-5|2|2-1|instant)(?:-|$)`)
)

func claudeReasoningEfforts(id string) ([]string, bool) {
	mode := AnthropicThinkingMode(id)
	if mode == "" {
		return nil, false
	}
	if mode == "none" {
		return []string{}, true
	}
	if mode != "adaptive" {
		return []string{"low", "medium", "high"}, true
	}

	id = strings.ReplaceAll(id, ".", "-")
	m := claudeRe.FindStringSubmatch(id)
	if m != nil && m[2] != "preview" {
		major, _ := strconv.Atoi(m[2])
		minor := 0
		if m[3] != "" {
			minor, _ = strconv.Atoi(m[3])
		}
		// Opus 4.6 and Sonnet 4.6 have max but no xhigh.
		if major == 4 && minor == 6 {
			return []string{"low", "medium", "high", "max"}, true
		}
	}
	if m != nil && m[2] == "preview" {
		return []string{"low", "medium", "high", "max"}, true
	}

	return []string{"low", "medium", "high", "xhigh", "max"}, true
}

// ─── Gemini ───

var geminiLevels = []struct {
	prefix  string
	efforts []string
}{
	// Most specific prefixes first.
	{"gemini-4-carbon", []string{"low", "medium", "high"}},
	{"gemini-4-argon", []string{"low", "medium", "high"}},
	{"gemini-4-neon", []string{"low", "medium", "high", "xhigh"}},
	{"gemini-4-hydrogen", []string{"low", "medium", "high", "xhigh"}},
	{"gemini-3.1-flash-lite-image", []string{"minimal", "high"}},
	{"gemini-3.1-flash-lite", []string{"minimal", "low", "medium", "high"}},
	{"gemini-3.1-pro", []string{"low", "medium", "high"}},
	{"gemini-3-pro", []string{"low", "high"}},
	{"gemini-3-flash", []string{"minimal", "low", "medium", "high"}},
	{"gemini-3.5-flash", []string{"minimal", "low", "medium", "high"}},
	{"gemini-3.6-flash", []string{"minimal", "low", "medium", "high"}},
	{"gemini-3.7-flash", []string{"low", "medium", "high"}},
	{"gemini-3.8-flash", []string{"low", "medium", "high"}},
	{"gemini-robotics-er", []string{"minimal", "low", "medium", "high"}},
	{"gemini-2.5-", []string{"low", "medium", "high"}},
}

func geminiReasoningEfforts(id string) ([]string, bool) {
	for _, entry := range geminiLevels {
		if strings.HasPrefix(id, entry.prefix) {
			return slices.Clone(entry.efforts), true
		}
	}
	if strings.HasPrefix(id, "gemini-2.0") || strings.HasPrefix(id, "gemini-1.") {
		return []string{}, true
	}

	return nil, false
}

// ─── OpenAI ───

var (
	gptRe = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?(?:-([a-z]+))?`)
	oRe   = regexp.MustCompile(`^o(\d)(?:-(mini|pro))?(?:$|-)`)
)

func openAIReasoningEfforts(id string) ([]string, bool) {
	// GPT-OSS on OpenAI-compatible hosts (including Groq and Cerebras).
	if id == "gpt-oss-120b" || id == "gpt-oss-20b" {
		return []string{"low", "medium", "high"}, true
	}
	// Published DeepSeek /models effort tables; do not infer legacy aliases.
	if id == "deepseek-flash" || id == "deepseek-v4-pro" {
		return []string{"low", "high", "max"}, true
	}
	if efforts, ok := grokReasoningEfforts(id); ok {
		return efforts, true
	}
	if m := oRe.FindStringSubmatch(id); m != nil {
		if m[1] == "1" && (strings.HasPrefix(id, "o1-mini") || strings.HasPrefix(id, "o1-preview")) {
			return []string{}, true
		}
		if m[2] == "pro" {
			return nil, false
		}
		return []string{"low", "medium", "high"}, true
	}

	m := gptRe.FindStringSubmatch(id)
	if m == nil {
		return nil, false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	variant := m[3]
	if major < 5 {
		return []string{}, true
	}
	if strings.Contains(id, "-chat") {
		return []string{}, true
	}
	if variant == "pro" {
		// Pro models publish their own, narrower tables.
		switch {
		case major == 5 && minor == 0:
			return []string{"high"}, true
		case major == 5 && (minor == 2 || minor == 4 || minor == 5):
			return []string{"medium", "high", "xhigh"}, true
		}
		return nil, false
	}
	// Codex and other variants publish differing tables; do not guess.
	if strings.Contains(id, "-pro") || strings.Contains(id, "-codex") {
		return nil, false
	}

	// Per-model "Reasoning.effort supports" lines on developers.openai.com.
	switch {
	case major == 5 && minor == 0:
		return []string{"minimal", "low", "medium", "high"}, true
	case major == 5 && minor == 1:
		return []string{"none", "low", "medium", "high"}, true
	case major == 5 && (minor == 2 || minor == 4 || minor == 5):
		return []string{"none", "low", "medium", "high", "xhigh"}, true
	case major == 5 && minor == 6:
		return []string{"none", "low", "medium", "high", "xhigh", "max"}, true
	case major == 6 && minor == 0 && variant == "astra":
		return []string{"low", "medium", "high", "xhigh", "max"}, true
	case major == 6 && minor == 0 && (variant == "sol" || variant == "luna"):
		return []string{"none", "low", "medium", "high", "xhigh", "max"}, true
	case major == 6 && minor == 1 && variant == "sol":
		return []string{"low", "medium", "high", "xhigh", "max"}, true
	case major == 6 && minor == 1 && variant == "terra":
		return []string{"none", "low", "medium", "high", "xhigh", "max"}, true
	case major == 6 && minor == 2 && (variant == "astra" || variant == "sol"):
		// The API rejects none; Codex's catalog lists low..max.
		return []string{"low", "medium", "high", "xhigh", "max"}, true
	case major == 6 && minor == 3 && variant == "astra":
		// Persistent reasoning is a separate mode (effort omitted), not an effort.
		return []string{"low", "medium", "high", "xhigh", "max"}, true
	}

	return nil, false
}

// ─── xAI ───

// grokReasoningEfforts follows the "Reasoning efforts (supported)" line on
// docs.x.ai model pages. Grok 4.20 reasons without a configurable effort and
// is left unknown.
func grokReasoningEfforts(id string) ([]string, bool) {
	id = strings.TrimSuffix(id, "-latest")
	switch id {
	case "grok-4.7", "grok-4.6", "grok-4.5":
		return []string{"low", "medium", "high", "xhigh"}, true
	case "grok-4.3":
		return []string{"none", "low", "medium", "high", "xhigh"}, true
	}

	return nil, false
}

// ─── MiniMax ───

// minimaxReasoningEfforts follows platform.minimax.io's Anthropic API
// reference: only MiniMax-M3.1-Flash tunes depth with output_config.effort
// (none is a 400). MiniMax-M3 only switches adaptive thinking on, so it has
// no effort table and stays unknown.
func minimaxReasoningEfforts(id string) ([]string, bool) {
	if strings.HasPrefix(id, "minimax-m3.1-flash") {
		return []string{"low", "medium", "high", "xhigh", "max"}, true
	}

	return nil, false
}

// MiniMaxThinkingMode classifies how a MiniMax model on the
// Anthropic-compatible API expresses reasoning:
//
//	effort    adaptive thinking steered by output_config.effort (M3.1-Flash)
//	adaptive  adaptive thinking switched on, no depth control (M3)
//	""        older models, which take extended-thinking budgets
func MiniMaxThinkingMode(model string) string {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	switch {
	case strings.HasPrefix(id, "minimax-m3.1-flash"):
		return "effort"
	case id == "minimax-m3" || strings.HasPrefix(id, "minimax-m3-"):
		return "adaptive"
	}

	return ""
}
