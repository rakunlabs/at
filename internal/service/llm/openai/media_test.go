package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func TestAPIURL(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		path    string
		want    string
	}{
		{
			"openai standard",
			"https://api.openai.com/v1/chat/completions",
			"/embeddings",
			"https://api.openai.com/v1/embeddings",
		},
		{
			"trailing slash",
			"https://api.openai.com/v1/chat/completions/",
			"/moderations",
			"https://api.openai.com/v1/moderations",
		},
		{
			"azure with api-version query",
			"https://res.openai.azure.com/openai/deployments/gpt4o/chat/completions?api-version=2024-06-01",
			"/embeddings",
			"https://res.openai.azure.com/openai/deployments/gpt4o/embeddings?api-version=2024-06-01",
		},
		{
			"generic base without chat suffix",
			"https://example.com/v1",
			"/images/generations",
			"https://example.com/v1/images/generations",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Provider{BaseURL: tt.baseURL}
			if got := p.apiURL(tt.path); got != tt.want {
				t.Errorf("apiURL(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

func TestCreateEmbeddingForwardsOptionalFields(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Errorf("path = %q, want /v1/embeddings", r.URL.Path)
		}
		var body embeddingRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if body.EncodingFormat != "base64" || body.Dimensions == nil || *body.Dimensions != 256 || body.User != "user-123" {
			t.Errorf("request = %+v", body)
		}
		embedding := base64.StdEncoding.EncodeToString(make([]byte, 256*4))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":  []any{map[string]any{"embedding": embedding}},
			"model": "text-embedding-3-small",
			"usage": map[string]any{"prompt_tokens": 2, "total_tokens": 2},
		})
	}))
	defer server.Close()

	provider, err := New("test-key", "unused", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	dimensions := 256
	resp, err := provider.CreateEmbedding(context.Background(), service.EmbeddingRequest{
		Input:          []string{"hello"},
		Model:          "text-embedding-3-small",
		EncodingFormat: "base64",
		Dimensions:     &dimensions,
		User:           "user-123",
	})
	if err != nil {
		t.Fatalf("CreateEmbedding: %v", err)
	}
	if len(resp.Base64Embeddings) != 1 || resp.Base64Embeddings[0] != base64.StdEncoding.EncodeToString(make([]byte, 256*4)) {
		t.Fatalf("base64 embeddings = %#v", resp.Base64Embeddings)
	}
}

func TestCreateEmbeddingRestoresResponseIndexOrder(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[2]},{"index":0,"embedding":[1]}],"model":"embed","usage":{"prompt_tokens":2,"total_tokens":2}}`))
	}))
	defer server.Close()
	provider, err := New("key", "embed", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	resp, err := provider.CreateEmbedding(context.Background(), service.EmbeddingRequest{Input: []string{"a", "b"}, Model: "embed"})
	if err != nil {
		t.Fatalf("CreateEmbedding: %v", err)
	}
	if resp.Embeddings[0][0] != 1 || resp.Embeddings[1][0] != 2 {
		t.Fatalf("embeddings = %#v", resp.Embeddings)
	}
}

func TestCreateEmbeddingConfiguredBatchLimit(t *testing.T) {
	provider, err := New("key", "embed", "https://example.invalid/v1/chat/completions", "", false, nil, WithEmbeddingMaxInputs(1))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = provider.CreateEmbedding(context.Background(), service.EmbeddingRequest{Input: []string{"a", "b"}, Model: "embed"})
	if err == nil || !strings.Contains(err.Error(), "configured maximum 1") {
		t.Fatalf("error = %v", err)
	}
}

func TestTranscribeAudio(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("path = %q, want /v1/audio/transcriptions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q, want bearer token", got)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("ParseMultipartForm: %v", err)
		}
		if got := r.FormValue("model"); got != "whisper-1" {
			t.Errorf("model = %q, want whisper-1", got)
		}
		if got := r.FormValue("language"); got != "tr" {
			t.Errorf("language = %q, want tr", got)
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Fatalf("FormFile: %v", err)
		}
		defer file.Close() //nolint:errcheck
		if header.Filename != "speech.mp3" {
			t.Errorf("filename = %q, want speech.mp3", header.Filename)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"merhaba","language":"tr","duration":1.5}`))
	}))
	defer server.Close()

	provider, err := New("test-key", "unused", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	resp, err := provider.TranscribeAudio(context.Background(), service.AudioTranscribeRequest{
		AudioBase64: base64.StdEncoding.EncodeToString([]byte("fake wav")),
		ContentType: "audio/wav",
		Filename:    "speech.mp3",
		Model:       "whisper-1",
		Language:    "tr",
	})
	if err != nil {
		t.Fatalf("TranscribeAudio: %v", err)
	}
	if resp.Text != "merhaba" || resp.Language != "tr" || resp.Duration != 1.5 {
		t.Fatalf("response = %#v", resp)
	}
}

func TestTranslateAudioUsesTranslationsEndpoint(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/translations" {
			t.Errorf("path = %q, want /v1/audio/translations", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatalf("ParseMultipartForm: %v", err)
		}
		// OpenAI rejects a language on translations; it is never sent.
		if _, ok := r.MultipartForm.Value["language"]; ok {
			t.Error("language must not be sent to /audio/translations")
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"hello"}`))
	}))
	defer server.Close()

	provider, err := New("test-key", "unused", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	resp, err := provider.TranscribeAudio(context.Background(), service.AudioTranscribeRequest{
		AudioBase64: base64.StdEncoding.EncodeToString([]byte("fake wav")),
		ContentType: "audio/wav",
		Model:       "whisper-1",
		Language:    "tr",
		Translate:   true,
	})
	if err != nil {
		t.Fatalf("TranscribeAudio: %v", err)
	}
	if resp.Text != "hello" {
		t.Fatalf("response = %#v", resp)
	}
}

func TestTranscribeAudioRateLimit(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","param":null,"code":"insufficient_quota"}}`))
	}))
	defer server.Close()

	provider, err := New("test-key", "unused", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = provider.TranscribeAudio(context.Background(), service.AudioTranscribeRequest{
		AudioBase64: base64.StdEncoding.EncodeToString([]byte("fake wav")),
		ContentType: "audio/wav",
		Model:       "whisper-1",
	})
	var rateLimitErr *service.RateLimitError
	if !errors.As(err, &rateLimitErr) {
		t.Fatalf("error = %T %v, want *service.RateLimitError", err, err)
	}
	if rateLimitErr.StatusCode != http.StatusTooManyRequests {
		t.Errorf("StatusCode = %d, want 429", rateLimitErr.StatusCode)
	}
	if rateLimitErr.RetryAfter != 7*time.Second {
		t.Errorf("RetryAfter = %s, want 7s", rateLimitErr.RetryAfter)
	}
	if rateLimitErr.Message != "You exceeded your current quota" {
		t.Errorf("Message = %q, want quota message", rateLimitErr.Message)
	}
}

func TestTranscribeAudioPreservesOpenAIErrorFields(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"Invalid file format","type":"invalid_request_error","param":"file","code":"invalid_value"}}`))
	}))
	defer server.Close()

	provider, err := New("test-key", "unused", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = provider.TranscribeAudio(context.Background(), service.AudioTranscribeRequest{
		AudioBase64: base64.StdEncoding.EncodeToString([]byte("not audio")),
		ContentType: "application/octet-stream",
		Model:       "whisper-1",
	})

	var upstreamErr *service.UpstreamError
	if !errors.As(err, &upstreamErr) {
		t.Fatalf("error = %T %v, want *service.UpstreamError", err, err)
	}
	if upstreamErr.Code != "invalid_value" || upstreamErr.Param != "file" || upstreamErr.Message != "Invalid file format" {
		t.Fatalf("UpstreamError = %#v", upstreamErr)
	}
}

// GPT Image options were dropped and usage was not read, so image calls
// were billed as free. DALL-E's style is no longer sent to GPT Image models.
func TestGenerateImageForwardsGPTImageOptions(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"created":1,"data":[{"b64_json":"aW1n"}],"output_format":"webp","size":"1536x1024","quality":"high",
			"usage":{"input_tokens":50,"output_tokens":4000,"total_tokens":4050}}`))
	}))
	defer server.Close()
	p, err := New("sk", "m", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	compression := 80
	resp, err := p.GenerateImage(context.Background(), service.ImageGenerateRequest{
		Prompt: "otter", Style: "vivid", OutputFormat: "webp", OutputCompression: &compression,
		Moderation: "low", SafetyIdentifier: "u1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if body["output_format"] != "webp" || body["output_compression"] != float64(80) || body["moderation"] != "low" || body["safety_identifier"] != "u1" {
		t.Fatalf("request = %#v", body)
	}
	if _, ok := body["style"]; ok {
		t.Fatalf("style sent to a GPT Image model: %#v", body)
	}
	if resp.Usage.TotalTokens != 4050 || resp.Usage.CompletionTokens != 4000 || resp.OutputFormat != "webp" || resp.Size != "1536x1024" {
		t.Fatalf("response = %+v", resp)
	}
}

func TestGenerateAudioCurrentFields(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("mp3"))
	}))
	defer server.Close()
	p, err := New("sk", "m", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.GenerateAudio(context.Background(), service.AudioGenerateRequest{Input: "hi", Voice: "voice_123", Instructions: "calm"}); err != nil {
		t.Fatal(err)
	}
	voice, _ := body["voice"].(map[string]any)
	// A compatible host serves /audio/speech, not the Realtime API.
	if body["model"] != CompatibleSpeechModel || voice["id"] != "voice_123" || body["instructions"] != "calm" {
		t.Fatalf("request = %#v", body)
	}
	if _, err := p.GenerateAudio(context.Background(), service.AudioGenerateRequest{Input: "hi", Voice: "marin"}); err != nil {
		t.Fatal(err)
	}
	if body["voice"] != "marin" {
		t.Fatalf("named voice = %#v", body["voice"])
	}
}

// response_format used to be forced to verbose_json, which gpt-transcribe
// refuses; extra fields were dropped; the provider JSON was flattened.
func TestTranscribeAudioCurrentModels(t *testing.T) {
	var form map[string][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Fatal(err)
		}
		form = r.MultipartForm.Value
		_, _ = w.Write([]byte(`{"text":"selam","languages":[{"code":"tr"}],"usage":{"type":"tokens","input_tokens":14,"output_tokens":3,"total_tokens":17}}`))
	}))
	defer server.Close()
	p, err := New("sk", "m", server.URL+"/v1/chat/completions", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.TranscribeAudio(context.Background(), service.AudioTranscribeRequest{
		AudioBase64: base64.StdEncoding.EncodeToString([]byte("a")), ContentType: "audio/wav", Model: "gpt-transcribe",
		Options: map[string][]string{"languages[]": {"tr", "en"}, "keywords[]": {"AT"}, "model": {"ignored"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := form["response_format"]; ok {
		t.Fatalf("response_format sent although none was requested: %v", form)
	}
	if strings.Join(form["languages[]"], ",") != "tr,en" || strings.Join(form["keywords[]"], ",") != "AT" || strings.Join(form["model"], ",") != "gpt-transcribe" {
		t.Fatalf("form = %v", form)
	}
	if resp.Text != "selam" || !strings.Contains(string(resp.Raw), `"languages"`) {
		t.Fatalf("response = %+v", resp)
	}
}
