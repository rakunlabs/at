package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/rakunlabs/at/internal/service"
)

// fakeRealtime answers every response.create with two PCM deltas and a
// response.done carrying usage, recording what the client sent.
type fakeRealtime struct {
	mu      sync.Mutex
	path    string
	query   string
	auth    string
	session map[string]any
	inputs  []string
	fail    string
}

func (f *fakeRealtime) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.path, f.query, f.auth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		f.mu.Unlock()
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close() //nolint:errcheck
		_ = conn.WriteJSON(map[string]any{"type": "session.created"})
		for {
			var event map[string]any
			if err := conn.ReadJSON(&event); err != nil {
				return
			}
			switch event["type"] {
			case "session.update":
				f.mu.Lock()
				f.session, _ = event["session"].(map[string]any)
				f.mu.Unlock()
				_ = conn.WriteJSON(map[string]any{"type": "session.updated"})
			case "response.create":
				resp, _ := event["response"].(map[string]any)
				input, _ := resp["input"].([]any)
				msg, _ := input[0].(map[string]any)
				content, _ := msg["content"].([]any)
				part, _ := content[0].(map[string]any)
				text, _ := part["text"].(string)
				f.mu.Lock()
				f.inputs = append(f.inputs, text)
				fail := f.fail
				f.mu.Unlock()
				if resp["conversation"] != "none" {
					_ = conn.WriteJSON(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "expected an out-of-band response"}})
					continue
				}
				if fail != "" {
					_ = conn.WriteJSON(map[string]any{"type": "error", "error": map[string]any{"type": "invalid_request_error", "code": "bad", "message": fail}})
					continue
				}
				for _, chunk := range [][]byte{{1, 0, 2, 0}, {3, 0}} {
					_ = conn.WriteJSON(map[string]any{"type": "response.output_audio.delta", "delta": base64.StdEncoding.EncodeToString(chunk)})
				}
				_ = conn.WriteJSON(map[string]any{"type": "response.done", "response": map[string]any{
					"status": "completed",
					"usage": map[string]any{"input_tokens": 30, "output_tokens": 100, "total_tokens": 130,
						"input_token_details":  map[string]any{"cached_tokens": 10},
						"output_token_details": map[string]any{"audio_tokens": 90}},
				}})
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The Speech API models shut down on 2027-01-06; gpt-realtime-* synthesize
// over the Realtime WebSocket instead of /audio/speech.
func TestRealtimeSpeech(t *testing.T) {
	fake := &fakeRealtime{}
	srv := fake.server(t)
	p, err := New("sk-test", "m", srv.URL+"/v1/chat/completions?api-version=1", "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded := speechTranscoder
	speechTranscoder = nil // no ffmpeg: default format is wav
	t.Cleanup(func() { speechTranscoder = encoded })

	resp, err := p.GenerateAudio(context.Background(), service.AudioGenerateRequest{
		Input: "Merhaba dünya.", Model: "gpt-realtime-2.1-mini", Voice: "cedar", Instructions: "calm", Speed: 1.2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fake.path != "/v1/realtime" || !strings.Contains(fake.query, "model=gpt-realtime-2.1-mini") || !strings.Contains(fake.query, "api-version=1") || fake.auth != "Bearer sk-test" {
		t.Fatalf("dial: path=%q query=%q auth=%q", fake.path, fake.query, fake.auth)
	}
	audio, _ := fake.session["audio"].(map[string]any)
	output, _ := audio["output"].(map[string]any)
	if output["voice"] != "cedar" || output["speed"] != 1.2 || !strings.Contains(fake.session["instructions"].(string), "How to speak: calm") {
		t.Fatalf("session = %#v", fake.session)
	}
	if len(fake.inputs) != 1 || fake.inputs[0] != "Merhaba dünya." {
		t.Fatalf("inputs = %q", fake.inputs)
	}
	data, _ := base64.StdEncoding.DecodeString(resp.AudioBase64)
	if resp.ContentType != "audio/wav" || !bytes.HasPrefix(data, []byte("RIFF")) || !bytes.HasSuffix(data, []byte{1, 0, 2, 0, 3, 0}) {
		t.Fatalf("audio = %s % x", resp.ContentType, data)
	}
	if rate := binary.LittleEndian.Uint32(data[24:28]); rate != 24000 {
		t.Fatalf("sample rate = %d", rate)
	}
	if resp.Usage.PromptTokens != 20 || resp.Usage.CacheReadTokens != 10 || resp.Usage.CompletionTokens != 100 || resp.Usage.AudioCompletionTokens != 90 {
		t.Fatalf("usage = %+v", resp.Usage)
	}

	// Long text is read in several responses and the audio concatenated.
	fake.inputs = nil
	long := strings.Repeat("Bu bir cümle. ", 200)
	resp, err = p.GenerateAudio(context.Background(), service.AudioGenerateRequest{Input: long, Model: "gpt-realtime-2.1", ResponseFormat: "pcm"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.inputs) < 2 || strings.Join(fake.inputs, " ") != strings.TrimSpace(long) {
		t.Fatalf("chunks = %d, joined text differs", len(fake.inputs))
	}
	if data, _ := base64.StdEncoding.DecodeString(resp.AudioBase64); len(data) != 6*len(fake.inputs) {
		t.Fatalf("pcm length %d for %d chunks", len(data), len(fake.inputs))
	}

	// Formats needing an encoder fail before any audio is paid for.
	fake.inputs = nil
	if _, err := p.GenerateAudio(context.Background(), service.AudioGenerateRequest{Input: "x", Model: "gpt-realtime-2.1", ResponseFormat: "mp3"}); err == nil || !strings.Contains(err.Error(), "ffmpeg") || len(fake.inputs) != 0 {
		t.Fatalf("mp3 without encoder: err=%v inputs=%d", err, len(fake.inputs))
	}
	speechTranscoder = func(_ context.Context, pcm []byte, format string) ([]byte, error) {
		return append([]byte(format+":"), pcm...), nil
	}
	resp, err = p.GenerateAudio(context.Background(), service.AudioGenerateRequest{Input: "x", Model: "gpt-realtime-2.1"})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := base64.StdEncoding.DecodeString(resp.AudioBase64); resp.ContentType != "audio/mpeg" || !bytes.HasPrefix(data, []byte("mp3:")) {
		t.Fatalf("default with encoder = %s %q", resp.ContentType, data)
	}

	// Upstream errors surface instead of hanging.
	fake.fail = "voice is not supported"
	if _, err := p.GenerateAudio(context.Background(), service.AudioGenerateRequest{Input: "x", Model: "gpt-realtime-2.1"}); err == nil || !strings.Contains(err.Error(), "voice is not supported") {
		t.Fatalf("error = %v", err)
	}

	for _, bad := range []service.AudioGenerateRequest{
		{Input: "x", Model: "gpt-realtime-2.1", Voice: "nova"},
		{Input: "x", Model: "gpt-realtime-2.1", Speed: 3},
		{Input: strings.Repeat("a", RealtimeSpeechMaxRunes+1), Model: "gpt-realtime-2.1"},
	} {
		if _, err := p.GenerateAudio(context.Background(), bad); err == nil {
			t.Errorf("accepted %+v", bad.Voice+string(rune(int(bad.Speed))))
		}
	}
}

func TestSpeechModelDefaults(t *testing.T) {
	official, _ := New("sk", "m", "", "", false, nil)
	compatible, _ := New("sk", "m", "http://localhost:8000/v1/chat/completions", "", false, nil)
	if got := official.speechModel(""); got != DefaultSpeechModel {
		t.Fatalf("official default = %q", got)
	}
	if got := compatible.speechModel(""); got != CompatibleSpeechModel {
		t.Fatalf("compatible default = %q", got)
	}
	if !IsRealtimeSpeechModel("openai/gpt-realtime-2.1-mini") || IsRealtimeSpeechModel("gpt-4o-mini-tts") {
		t.Fatal("realtime model detection")
	}
}

func TestSpeechChunks(t *testing.T) {
	text := strings.Repeat("Kısa bir cümle burada. ", 60) + strings.Repeat("x", 50)
	chunks := speechChunks(text, 200)
	for _, c := range chunks {
		if n := len([]rune(c)); n > 200 {
			t.Fatalf("chunk of %d runes", n)
		}
	}
	if strings.Join(chunks, " ") != strings.TrimSpace(text) {
		t.Fatal("chunks lose text")
	}
	if !strings.HasSuffix(chunks[0], ".") {
		t.Fatalf("first chunk not cut at a sentence end: %q", chunks[0])
	}
	raw, _ := json.Marshal(speechChunks(strings.Repeat("a", 450), 200))
	if string(raw) != `["`+strings.Repeat("a", 200)+`","`+strings.Repeat("a", 200)+`","`+strings.Repeat("a", 50)+`"]` {
		t.Fatalf("hard cut = %s", raw)
	}
}
