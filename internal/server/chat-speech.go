package server

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/openai"
)

// chatSpeechMaxRunes bounds one read-aloud request.
const chatSpeechMaxRunes = openai.RealtimeSpeechMaxRunes

// ChatSpeechAPI handles POST /api/v1/chats/speech: Chats' "read aloud". The
// browser sends a message's text and a speech model; the answer is the audio
// file. The provider is resolved and admitted exactly like a Chats completion,
// and the call is metered to the signed-in account.
func (s *Server) ChatSpeechAPI(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(withUserUsage(r.Context(), "chats"))
	var req struct {
		Model        string  `json:"model"`
		Input        string  `json:"input"`
		Voice        string  `json:"voice"`
		Instructions string  `json:"instructions"`
		Speed        float64 `json:"speed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}
	req.Input = strings.TrimSpace(req.Input)
	if req.Input == "" {
		httpResponse(w, "input is required", http.StatusBadRequest)
		return
	}
	if n := utf8.RuneCountInString(req.Input); n > chatSpeechMaxRunes {
		httpResponse(w, fmt.Sprintf("the text is %d characters; read-aloud handles at most %d", n, chatSpeechMaxRunes), http.StatusBadRequest)
		return
	}
	providerKey, model, err := parseModelID(req.Model)
	if err != nil {
		httpResponse(w, "model must be provider/model, e.g. openai/"+openai.DefaultSpeechModel, http.StatusBadRequest)
		return
	}
	info, err := s.chatProviderInfo(r.Context(), providerKey, model)
	if err != nil {
		var unavailable *chatProviderUnavailableError
		switch {
		case errors.As(err, &unavailable):
			httpResponse(w, unavailable.message, http.StatusNotFound)
		case errors.Is(err, service.ErrAccessDenied):
			httpResponse(w, fmt.Sprintf("this workspace cannot use provider %q", providerKey), http.StatusForbidden)
		case errors.Is(err, service.ErrAccessResourceNotFound), errors.Is(err, service.ErrProviderDisabled):
			httpResponse(w, fmt.Sprintf("provider %q or model %q is not available in this workspace", providerKey, model), http.StatusNotFound)
		default:
			httpResponse(w, fmt.Sprintf("provider resolution failed: %v", err), http.StatusBadGateway)
		}
		return
	}
	speaker, ok := info.provider.(service.AudioProvider)
	if !ok || info.authType != "" {
		httpResponse(w, fmt.Sprintf("provider %q has no speech API; use an OpenAI provider with a Platform API key or MiniMax", providerKey), http.StatusBadRequest)
		return
	}

	started := time.Now()
	resp, err := speaker.GenerateAudio(r.Context(), service.AudioGenerateRequest{
		Input: req.Input, Model: model, Voice: strings.TrimSpace(req.Voice),
		Instructions: strings.TrimSpace(req.Instructions), Speed: req.Speed,
	})
	latency := time.Since(started).Milliseconds()
	if err != nil {
		s.recordUsageAsync(r.Context(), nil, req.Model, service.Usage{}, latency, "error", classifyHTTPError(err), err.Error())
		status, message := http.StatusBadGateway, err.Error()
		var upstream *service.UpstreamError
		if errors.As(err, &upstream) && upstream.StatusCode >= 400 && upstream.StatusCode < 500 && upstream.StatusCode != http.StatusTooManyRequests {
			status = http.StatusBadRequest
		}
		slog.Warn("chat speech failed", "provider", providerKey, "model", model, "error", err)
		httpResponse(w, "speech failed: "+message, status)
		return
	}
	audio, err := base64.StdEncoding.DecodeString(resp.AudioBase64)
	if err != nil || len(audio) == 0 {
		httpResponse(w, "the provider returned no audio", http.StatusBadGateway)
		return
	}
	s.recordUsageAsync(r.Context(), nil, req.Model, resp.Usage, latency, "ok", "", "")
	contentType := resp.ContentType
	if contentType == "" {
		contentType = "audio/mpeg"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(audio)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(audio)
}
