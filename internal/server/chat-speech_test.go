package server

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

type chatSpeechProvider struct {
	speechCaptureProvider
}

func (p *chatSpeechProvider) GenerateAudio(_ context.Context, req service.AudioGenerateRequest) (*service.AudioResponse, error) {
	p.req = req
	return &service.AudioResponse{
		AudioBase64: base64.StdEncoding.EncodeToString([]byte("RIFFwav")), ContentType: "audio/wav",
		Usage: service.Usage{PromptTokens: 12, CompletionTokens: 80, TotalTokens: 92},
	}, nil
}

// Chats' read aloud returns the audio file and meters the call to the
// signed-in account like a Chats completion.
func TestChatSpeechAPI(t *testing.T) {
	provider := &chatSpeechProvider{}
	s, costs, _ := meteredProxyServer(t, provider, "")
	s.providers["codex"] = ProviderInfo{provider: provider, providerType: "openai", authType: "chatgpt"}
	ctx := service.WithAccessPrincipal(t.Context(), service.AccessPrincipal{UserID: "reader", WorkspaceID: "workspace", PlatformAdmin: true})
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.ChatSpeechAPI(w, httptest.NewRequest(http.MethodPost, "/at/api/v1/chats/speech", strings.NewReader(body)).WithContext(ctx))
		return w
	}

	w := post(`{"model":"anthropic/gpt-realtime-2.1-mini","input":"  Hello there. ","voice":"marin"}`)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "audio/wav" || w.Body.String() != "RIFFwav" {
		t.Fatalf("status %d %s: %q", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
	if provider.req.Input != "Hello there." || provider.req.Model != "gpt-realtime-2.1-mini" || provider.req.Voice != "marin" {
		t.Fatalf("request = %#v", provider.req)
	}
	events, _ := waitForRecords(t, costs, &recordingLLMCallStore{}, 1, 0)
	if events[0].UserID != "reader" || events[0].Source != "chats" || events[0].OutputTokens != 80 {
		t.Fatalf("cost event = %+v", events[0])
	}

	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"model":"anthropic/x","input":"  "}`, http.StatusBadRequest},
		{`{"model":"nomodel","input":"hi"}`, http.StatusBadRequest},
		{`{"model":"codex/gpt-realtime-2.1-mini","input":"hi"}`, http.StatusBadRequest},
		{`{"model":"anthropic/x","input":"` + strings.Repeat("a", chatSpeechMaxRunes+1) + `"}`, http.StatusBadRequest},
	} {
		if w := post(tc.body); w.Code != tc.code {
			t.Errorf("%.60s: status %d, want %d: %s", tc.body, w.Code, tc.code, w.Body)
		}
	}
}
