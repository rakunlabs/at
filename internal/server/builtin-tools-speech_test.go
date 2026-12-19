package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

type speechCaptureProvider struct {
	scriptedProvider
	req service.AudioGenerateRequest
}

func (p *speechCaptureProvider) GenerateAudio(_ context.Context, req service.AudioGenerateRequest) (*service.AudioResponse, error) {
	p.req = req
	return &service.AudioResponse{AudioBase64: base64.StdEncoding.EncodeToString([]byte("ID3audio")), ContentType: "audio/mpeg", DurationMs: 1500}, nil
}

func (p *speechCaptureProvider) TranscribeAudio(context.Context, service.AudioTranscribeRequest) (*service.AudioTranscribeResponse, error) {
	return nil, service.ErrUnsupportedOperation
}

func TestGenerateSpeechToolWritesToWorkDir(t *testing.T) {
	provider := &speechCaptureProvider{}
	s := &Server{providers: map[string]ProviderInfo{"openai": {provider: provider, providerType: "openai"}}}
	dir := t.TempDir()
	ctx := workflow.ContextWithWorkDir(t.Context(), dir)

	raw, err := s.execGenerateSpeech(ctx, map[string]any{"text": " Merhaba ", "voice": "cedar", "instructions": "warm", "speed": 1.1})
	if err != nil {
		t.Fatal(err)
	}
	if provider.req.Input != "Merhaba" || provider.req.Model != "gpt-realtime-2.1-mini" || provider.req.Voice != "cedar" || provider.req.Instructions != "warm" || provider.req.Speed != 1.1 {
		t.Fatalf("request = %#v", provider.req)
	}
	var out struct {
		Model    string   `json:"model"`
		Files    []string `json:"files"`
		Duration float64  `json:"duration_seconds"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if out.Model != "openai/gpt-realtime-2.1-mini" || len(out.Files) != 1 || out.Duration != 1.5 || filepath.Dir(out.Files[0]) != dir || !strings.HasSuffix(out.Files[0], ".mp3") {
		t.Fatalf("result = %s", raw)
	}
	if data, err := os.ReadFile(out.Files[0]); err != nil || string(data) != "ID3audio" {
		t.Fatalf("saved audio differs: %v", err)
	}
}

// Subscription sign-ins carry no speech API; the tool says so instead of
// sending a request that fails upstream.
func TestGenerateSpeechToolRefusesSubscriptions(t *testing.T) {
	s := &Server{providers: map[string]ProviderInfo{
		"codex": {provider: &speechCaptureProvider{}, providerType: "openai", authType: "chatgpt"},
	}}
	ctx := workflow.ContextWithWorkDir(t.Context(), t.TempDir())
	if _, err := s.execGenerateSpeech(ctx, map[string]any{"text": "x"}); err == nil || !strings.Contains(err.Error(), "no speech-capable provider") {
		t.Fatalf("omitted provider: %v", err)
	}
	if _, err := s.execGenerateSpeech(ctx, map[string]any{"text": "x", "provider": "codex"}); err == nil || !strings.Contains(err.Error(), "includes no speech API") {
		t.Fatalf("named provider: %v", err)
	}
	if _, err := s.execGenerateSpeech(ctx, map[string]any{"text": "  "}); err == nil {
		t.Fatal("empty text accepted")
	}
}

func TestSpeechExtension(t *testing.T) {
	for _, tt := range []struct{ ct, format, want string }{
		{"audio/mpeg", "", ".mp3"},
		{"audio/wav", "", ".wav"},
		{"audio/ogg", "opus", ".ogg"},
		{"", "flac", ".flac"},
		{"application/octet-stream", "", ".mp3"},
	} {
		if got := speechExtension(tt.ct, tt.format); got != tt.want {
			t.Errorf("speechExtension(%q, %q) = %q, want %q", tt.ct, tt.format, got, tt.want)
		}
	}
}
