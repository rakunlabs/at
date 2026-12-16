package server

import (
	"context"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/config"
)

func TestDiscoverCopilotModelsRequiresAuthorization(t *testing.T) {
	_, err := discoverCopilotModels(context.Background(), config.LLMConfig{Type: "openai", AuthType: "copilot"}, copilotChatCapability)
	if err == nil || !strings.Contains(err.Error(), "Authorize with GitHub") {
		t.Fatalf("error = %v, want an authorization hint", err)
	}
}

func TestIsCopilotConfig(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.LLMConfig
		want bool
	}{
		{"auth type", config.LLMConfig{Type: "openai", AuthType: "copilot"}, true},
		{"copilot base URL without auth type", config.LLMConfig{Type: "openai", BaseURL: "https://api.githubcopilot.com/chat/completions"}, true},
		{"plain openai", config.LLMConfig{Type: "openai", BaseURL: "https://api.openai.com/v1/chat/completions"}, false},
		{"no base URL", config.LLMConfig{Type: "openai"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isCopilotConfig(tt.cfg); got != tt.want {
				t.Fatalf("isCopilotConfig = %v, want %v", got, tt.want)
			}
		})
	}
}
