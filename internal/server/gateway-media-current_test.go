package server

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// mediaRecorder is a provider double recording the media requests it gets.
type mediaRecorder struct {
	scriptedProvider
	image      service.ImageGenerateRequest
	speech     service.AudioGenerateRequest
	transcribe service.AudioTranscribeRequest
	transcript *service.AudioTranscribeResponse
}

func (p *mediaRecorder) GenerateImage(_ context.Context, req service.ImageGenerateRequest) (*service.ImageResponse, error) {
	p.image = req
	return &service.ImageResponse{
		Images:       []service.GeneratedImage{{Base64: "aW1n"}},
		Usage:        service.Usage{PromptTokens: 50, CompletionTokens: 4000, TotalTokens: 4050},
		OutputFormat: "webp",
	}, nil
}

func (p *mediaRecorder) GenerateAudio(_ context.Context, req service.AudioGenerateRequest) (*service.AudioResponse, error) {
	p.speech = req
	return &service.AudioResponse{AudioBase64: "bXAz", ContentType: "audio/mpeg"}, nil
}

func (p *mediaRecorder) TranscribeAudio(_ context.Context, req service.AudioTranscribeRequest) (*service.AudioTranscribeResponse, error) {
	p.transcribe = req
	return p.transcript, nil
}

func TestGatewayMediaCurrentOpenAIFields(t *testing.T) {
	provider := &mediaRecorder{transcript: &service.AudioTranscribeResponse{
		Text: "selam",
		Raw:  json.RawMessage(`{"text":"selam","languages":[{"code":"tr"}],"usage":{"type":"tokens","input_tokens":14,"output_tokens":3,"total_tokens":17}}`),
	}}
	s, p, ctx := anthropicEndpointServer(t, map[string]ProviderInfo{
		"oa": {provider: provider, providerType: "openai", defaultModel: "gpt", models: []string{"gpt", "gpt-image", "gpt-4o-mini-tts", "m", "gpt-transcribe"}},
	})
	token := gatewayRoutingToken(t, ctx, p, "at_media_current_tok", service.APIToken{})
	post := func(path, contentType string, body *bytes.Buffer) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/at/gateway/v1/"+path, body)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		s.server.ServeHTTP(w, r)
		return w
	}

	t.Run("images forward GPT Image options and report usage", func(t *testing.T) {
		w := post("images/generations", "application/json", bytes.NewBufferString(
			`{"model":"oa/gpt-image","prompt":"otter","output_format":"webp","output_compression":70,"moderation":"low","background":"transparent","user":"legacy-user"}`))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		got := provider.image
		if got.OutputFormat != "webp" || got.OutputCompression == nil || *got.OutputCompression != 70 || got.Moderation != "low" ||
			got.Background != "transparent" || got.SafetyIdentifier != "legacy-user" {
			t.Fatalf("request = %+v", got)
		}
		var out imagesGenResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Usage == nil || out.Usage.OutputTokens != 4000 || out.Usage.TotalTokens != 4050 || out.OutputFormat != "webp" {
			t.Fatalf("response = %s", w.Body)
		}
		if w := post("images/generations", "application/json", bytes.NewBufferString(`{"model":"oa/gpt-image","prompt":"x","stream":true}`)); w.Code != http.StatusBadRequest {
			t.Fatalf("stream: %d %s", w.Code, w.Body)
		}
	})

	t.Run("speech takes instructions and custom voices", func(t *testing.T) {
		w := post("audio/speech", "application/json", bytes.NewBufferString(
			`{"model":"oa/gpt-4o-mini-tts","input":"hi","voice":{"id":"voice_42"},"instructions":"calm"}`))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		if provider.speech.Voice != "voice_42" || provider.speech.Instructions != "calm" {
			t.Fatalf("request = %+v", provider.speech)
		}
		if w := post("audio/speech", "application/json", bytes.NewBufferString(`{"model":"oa/m","input":"hi","stream_format":"sse"}`)); w.Code != http.StatusBadRequest {
			t.Fatalf("sse: %d %s", w.Code, w.Body)
		}
	})

	t.Run("transcription passes fields through and keeps the provider JSON", func(t *testing.T) {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, _ := form.CreateFormFile("file", "a.wav")
		_, _ = part.Write([]byte("wav"))
		_ = form.WriteField("model", "oa/gpt-transcribe")
		_ = form.WriteField("languages[]", "tr")
		_ = form.WriteField("languages[]", "en")
		_ = form.WriteField("temperature", "0.2")
		_ = form.Close()
		w := post("audio/transcriptions", form.FormDataContentType(), &body)
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		got := provider.transcribe
		if got.ResponseFormat != "" || strings.Join(got.Options["languages[]"], ",") != "tr,en" || strings.Join(got.Options["temperature"], ",") != "0.2" {
			t.Fatalf("request = %+v", got)
		}
		if _, ok := got.Options["model"]; ok {
			t.Fatalf("model leaked into options: %+v", got.Options)
		}
		if !strings.Contains(w.Body.String(), `"languages":[{"code":"tr"}]`) || !strings.Contains(w.Body.String(), `"usage"`) {
			t.Fatalf("provider JSON not returned: %s", w.Body)
		}
	})
}

func TestTranscriptionUsage(t *testing.T) {
	if got := transcriptionUsage(json.RawMessage(`{"usage":{"type":"tokens","input_tokens":14,"output_tokens":3,"total_tokens":17}}`)); got.TotalTokens != 17 || got.PromptTokens != 14 {
		t.Fatalf("token usage = %+v", got)
	}
	if got := transcriptionUsage(json.RawMessage(`{"usage":{"type":"duration","seconds":4}}`)); got.TotalTokenCount() != 0 {
		t.Fatalf("duration usage counted as tokens: %+v", got)
	}
}
