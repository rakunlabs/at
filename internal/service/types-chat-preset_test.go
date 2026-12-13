package service

import "testing"

func TestNormalizeChatPresetsReasoningEffort(t *testing.T) {
	tests := []struct {
		name    string
		effort  string
		wantErr bool
	}{
		{name: "default", effort: ""},
		{name: "high", effort: "high"},
		{name: "xhigh", effort: "xhigh"},
		{name: "max", effort: "max"},
		{name: "invalid", effort: "extreme", wantErr: true},
		{name: "case sensitive", effort: "High", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := NormalizeChatPresets([]ChatPreset{{Name: "p", ChatWorkbenchSetup: ChatWorkbenchSetup{ReasoningEffort: tt.effort}}})
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && out[0].ReasoningEffort != tt.effort {
				t.Fatalf("effort = %q, want %q", out[0].ReasoningEffort, tt.effort)
			}
		})
	}
}

func TestChatMaxIterations(t *testing.T) {
	tests := []struct {
		name      string
		in        int
		wantErr   bool
		effective int
	}{
		{"default", 0, false, ChatDefaultMaxIterations},
		{"custom", 50, false, 50},
		{"ceiling", ChatMaxIterationsCeiling, false, ChatMaxIterationsCeiling},
		{"above ceiling", ChatMaxIterationsCeiling + 1, true, ChatMaxIterationsCeiling},
		{"unlimited", ChatUnlimitedMaxIterations, false, 0},
		{"below unlimited", -2, true, ChatDefaultMaxIterations},
	}
	if ChatDefaultMaxIterations != 60 {
		t.Fatalf("default step budget = %d", ChatDefaultMaxIterations)
	}
	if got := ChatSubagentMaxIterations(ChatUnlimitedMaxIterations); got != ChatMaxIterationsCeiling {
		t.Fatalf("an unlimited turn's subagent gets %d steps", got)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateChatMaxIterations(tt.in); (err != nil) != tt.wantErr {
				t.Fatalf("ValidateChatMaxIterations(%d) error = %v", tt.in, err)
			}
			if got := EffectiveChatMaxIterations(tt.in); got != tt.effective {
				t.Fatalf("EffectiveChatMaxIterations(%d) = %d, want %d", tt.in, got, tt.effective)
			}
			_, err := NormalizeChatPresets([]ChatPreset{{Name: "p", ChatWorkbenchSetup: ChatWorkbenchSetup{MaxIterations: tt.in}}})
			if (err != nil) != tt.wantErr {
				t.Fatalf("NormalizeChatPresets error = %v", err)
			}
		})
	}
}
