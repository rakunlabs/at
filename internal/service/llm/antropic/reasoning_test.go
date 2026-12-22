package antropic

import (
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// Claude 5+ hides thinking unless display is "summarized"; AT asks for the
// summary so streams are not silent while the model thinks.
func TestClaude5ThinkingDisplaySummarized(t *testing.T) {
	tests := []struct {
		name  string
		model string
		opts  *service.ChatOptions
		want  any // thinking.display, nil = no display field
		noThk bool
	}{
		{name: "fable default", model: "claude-fable-5-2", want: "summarized"},
		{name: "opus 5.5 with effort", model: "claude-opus-5-5", opts: &service.ChatOptions{ReasoningEffort: "medium"}, want: "summarized"},
		{name: "explicit display wins", model: "claude-fable-5-2", opts: &service.ChatOptions{Thinking: &service.ThinkingConfig{Display: "omitted"}}, want: "omitted"},
		{name: "disabled untouched", model: "claude-sonnet-5", opts: &service.ChatOptions{Thinking: &service.ThinkingConfig{Type: "disabled"}}, want: nil},
		{name: "claude 4 untouched", model: "claude-opus-4-7", want: nil, noThk: true},
		{name: "haiku 4.5 untouched", model: "claude-haiku-4-5", want: nil, noThk: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Provider{MaxTokens: 32768}
			body := p.buildRequestBody(tt.model, nil, nil, tt.opts)
			thinking, _ := body["thinking"].(map[string]any)
			if tt.noThk {
				if thinking != nil {
					t.Fatalf("thinking = %+v, want none", thinking)
				}
				return
			}
			if thinking["display"] != tt.want {
				t.Fatalf("thinking = %+v, want display %v", thinking, tt.want)
			}
		})
	}
}

func TestReasoningEffortBudget(t *testing.T) {
	p := &Provider{MaxTokens: 32768}
	body := p.buildRequestBody("claude-sonnet-4-5", nil, nil, &service.ChatOptions{ReasoningEffort: "medium"})
	thinking, ok := body["thinking"].(map[string]any)
	if !ok || thinking["type"] != "enabled" || thinking["budget_tokens"] != 8192 {
		t.Fatalf("thinking = %+v", body["thinking"])
	}
	if _, ok := body["output_config"]; ok {
		t.Fatalf("extended-thinking model got output_config: %+v", body)
	}
	if body["max_tokens"] != 32768 {
		t.Fatalf("provider token budget changed: %+v", body)
	}
}

// Claude 4.6+ steers thinking with output_config.effort, and 4.7+ answers
// {type: enabled} with a 400, so adaptive models must never get a budget.
func TestReasoningEffortAdaptive(t *testing.T) {
	for _, tt := range []struct{ model, effort string }{
		{"claude-opus-4-7", "xhigh"},
		{"claude-opus-5-5", "max"},
		{"claude-sonnet-4-6", "low"},
	} {
		t.Run(tt.model, func(t *testing.T) {
			p := &Provider{MaxTokens: 32768}
			body := p.buildRequestBody(tt.model, nil, nil, &service.ChatOptions{ReasoningEffort: tt.effort})
			thinking, _ := body["thinking"].(map[string]any)
			if thinking["type"] != "adaptive" || thinking["budget_tokens"] != nil {
				t.Fatalf("thinking = %+v", body["thinking"])
			}
			cfg, _ := body["output_config"].(map[string]any)
			if cfg["effort"] != tt.effort {
				t.Fatalf("output_config = %+v", body["output_config"])
			}
			if body["max_tokens"] != 32768 {
				t.Fatalf("max_tokens changed: %v", body["max_tokens"])
			}
		})
	}
}

// An explicit thinking block still wins over effort mapping.
func TestExplicitThinkingWinsOverEffort(t *testing.T) {
	p := &Provider{MaxTokens: 32768}
	body := p.buildRequestBody("claude-opus-4-6", nil, nil, &service.ChatOptions{
		ReasoningEffort: "high",
		Thinking:        &service.ThinkingConfig{Type: "enabled", BudgetTokens: 4000},
	})
	thinking, _ := body["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != 4000 {
		t.Fatalf("thinking = %+v", body["thinking"])
	}
	if _, ok := body["output_config"]; ok {
		t.Fatalf("output_config added alongside explicit thinking: %+v", body)
	}
}

func TestExplicitAdaptiveAndDisabledThinking(t *testing.T) {
	for _, mode := range []string{"adaptive", "disabled", "between_tools"} {
		t.Run(mode, func(t *testing.T) {
			p := &Provider{MaxTokens: 32768, tokenSource: NewStaticTokenSource("test-token")}
			body := p.buildRequestBody("claude-opus-4-7", nil, nil, &service.ChatOptions{
				Thinking: &service.ThinkingConfig{Type: mode, BudgetTokens: 4000}, ReasoningEffort: "high",
			})
			thinking, _ := body["thinking"].(map[string]any)
			want := mode
			if mode == "between_tools" {
				// Only Sonnet 5.5 takes between_tools; Opus 4.7 turns thinking off.
				want = "disabled"
			}
			if thinking["type"] != want || thinking["budget_tokens"] != nil {
				t.Fatalf("thinking = %+v", thinking)
			}
			cfg, _ := body["output_config"].(map[string]any)
			if want != "disabled" && cfg["effort"] != "high" || want == "disabled" && cfg != nil {
				t.Fatalf("output_config = %+v", cfg)
			}
		})
	}
}

// Always-thinking Claude models reject "disabled" and every model but Sonnet
// 5.5 rejects "between_tools", so a rejected type becomes the closest one the
// model accepts instead of a 400.
func TestThinkingTypeFallsBackToAcceptedType(t *testing.T) {
	for _, tt := range []struct {
		model, mode, effort string
		wantType, wantEff   string
	}{
		{"claude-opus-5-6", "disabled", "high", "adaptive", "low"},
		{"claude-sonnet-5-6", "between_tools", "medium", "adaptive", "medium"},
		{"claude-sonnet-5-6", "between_tools", "", "adaptive", "low"},
		{"claude-fable-5-2", "disabled", "", "adaptive", "low"},
		{"claude-sonnet-5-5", "disabled", "max", "between_tools", ""},
		{"claude-sonnet-5-5", "disabled", "medium", "between_tools", "medium"},
		{"claude-sonnet-5-5", "between_tools", "high", "between_tools", "high"},
		{"claude-opus-5", "disabled", "", "disabled", ""},
		{"claude-haiku-5-5", "disabled", "", "disabled", ""},
	} {
		t.Run(tt.model+"/"+tt.mode+"/"+tt.effort, func(t *testing.T) {
			p := &Provider{MaxTokens: 32768}
			body := p.buildRequestBody(tt.model, nil, nil, &service.ChatOptions{
				Thinking: &service.ThinkingConfig{Type: tt.mode}, ReasoningEffort: tt.effort,
			})
			thinking, _ := body["thinking"].(map[string]any)
			if thinking["type"] != tt.wantType {
				t.Fatalf("thinking = %+v, want type %q", thinking, tt.wantType)
			}
			cfg, _ := body["output_config"].(map[string]any)
			if got, _ := cfg["effort"].(string); got != tt.wantEff {
				t.Fatalf("effort = %q, want %q (body %+v)", got, tt.wantEff, body)
			}
		})
	}
}

func TestOAuthDefaultThinkingUsesModelMode(t *testing.T) {
	for _, tt := range []struct{ model, mode string }{
		{"claude-opus-4-7", "adaptive"},
		{"claude-sonnet-4-6", "adaptive"},
		{"claude-sonnet-4-5", "enabled"},
	} {
		t.Run(tt.model, func(t *testing.T) {
			p := &Provider{MaxTokens: 32768, tokenSource: NewStaticTokenSource("test-token")}
			body := p.buildRequestBody(tt.model, nil, nil, nil)
			thinking, _ := body["thinking"].(map[string]any)
			if thinking["type"] != tt.mode {
				t.Fatalf("thinking = %+v", thinking)
			}
		})
	}
}

// MiniMax serves its chat through this adapter. M3.1-Flash takes
// output_config.effort with adaptive thinking; M3 only accepts adaptive
// thinking; older models keep extended-thinking budgets.
func TestMiniMaxReasoningEffort(t *testing.T) {
	p := &Provider{MaxTokens: 32768}

	body := p.buildRequestBody("MiniMax-M3.1-Flash", nil, nil, &service.ChatOptions{ReasoningEffort: "xhigh"})
	thinking, _ := body["thinking"].(map[string]any)
	cfg, _ := body["output_config"].(map[string]any)
	if thinking["type"] != "adaptive" || cfg["effort"] != "xhigh" {
		t.Fatalf("M3.1-Flash body = %+v", body)
	}

	body = p.buildRequestBody("MiniMax-M3", nil, nil, &service.ChatOptions{ReasoningEffort: "high"})
	thinking, _ = body["thinking"].(map[string]any)
	if thinking["type"] != "adaptive" || thinking["budget_tokens"] != nil {
		t.Fatalf("M3 thinking = %+v", body["thinking"])
	}
	if _, ok := body["output_config"]; ok {
		t.Fatalf("M3 got output_config: %+v", body)
	}

	body = p.buildRequestBody("MiniMax-M2.7", nil, nil, &service.ChatOptions{ReasoningEffort: "medium"})
	thinking, _ = body["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || thinking["budget_tokens"] != 8192 {
		t.Fatalf("M2.7 thinking = %+v", body["thinking"])
	}
}
