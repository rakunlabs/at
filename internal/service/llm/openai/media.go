package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/common"
)

const mediaJSONResponseMaxBytes = 256 << 20

func mediaAPIError(resp *http.Response, body []byte) error {
	message := strings.TrimSpace(string(body))
	var envelope struct {
		Error *OpenAIError `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && envelope.Error != nil && envelope.Error.Message != "" {
		message = envelope.Error.Message
	}

	underlying := fmt.Errorf("openai-compatible media API error (status %d): %s", resp.StatusCode, message)
	if resp.StatusCode == http.StatusTooManyRequests {
		return &service.RateLimitError{
			StatusCode: resp.StatusCode,
			RetryAfter: common.ParseRetryAfter(resp.Header),
			Provider:   "openai",
			Message:    message,
			Underlying: underlying,
		}
	}

	code := ""
	param := ""
	if envelope.Error != nil {
		code = envelope.Error.Code
		param = envelope.Error.Param
	}
	return &service.UpstreamError{
		Provider:   "openai",
		StatusCode: resp.StatusCode,
		Code:       code,
		Param:      param,
		Message:    message,
		Underlying: underlying,
	}
}

// apiBaseURL derives the API root from the chat completions URL.
// e.g. "https://api.openai.com/v1/chat/completions" → "https://api.openai.com/v1".
// Azure-style URLs carry a query string ("...?api-version=..."); the query is
// stripped here and re-appended by apiURL.
func (p *Provider) apiBaseURL() string {
	base, _ := splitBaseQuery(p.BaseURL)
	base = strings.TrimSuffix(base, "/")
	base = strings.TrimSuffix(base, "/chat/completions")
	return base
}

// splitBaseQuery separates an optional query string from a raw base URL.
func splitBaseQuery(raw string) (base, query string) {
	if i := strings.Index(raw, "?"); i >= 0 {
		return raw[:i], raw[i+1:]
	}
	return raw, ""
}

// apiURL joins the API root with an endpoint path, preserving any query
// string configured on the base URL (Azure's "?api-version=...").
func (p *Provider) apiURL(path string) string {
	u := p.apiBaseURL() + path
	if _, query := splitBaseQuery(p.BaseURL); query != "" {
		u += "?" + query
	}
	return u
}

// doJSON sends a JSON request and decodes the JSON response.
func (p *Provider) doJSON(ctx context.Context, method, url string, body any, result any) error {
	var bodyReader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		token := p.APIKey
		if p.tokenSource != nil {
			t, err := p.tokenSource.Token(ctx)
			if err != nil {
				return fmt.Errorf("token source: %w", err)
			}
			token = t
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := p.client.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, mediaJSONResponseMaxBytes+1))
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if len(respBody) > mediaJSONResponseMaxBytes {
		return fmt.Errorf("read response: body exceeds %d bytes", mediaJSONResponseMaxBytes)
	}

	if resp.StatusCode >= 400 {
		return mediaAPIError(resp, respBody)
	}

	if result != nil {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}

	return nil
}

// ─── Image Generation ───

// imagesRequest is the OpenAI images/generations API request.
type imagesRequest struct {
	Prompt            string `json:"prompt"`
	Model             string `json:"model,omitempty"`
	N                 int    `json:"n,omitempty"`
	Size              string `json:"size,omitempty"`
	Quality           string `json:"quality,omitempty"`
	Style             string `json:"style,omitempty"`
	Background        string `json:"background,omitempty"`
	OutputFormat      string `json:"output_format,omitempty"`
	OutputCompression *int   `json:"output_compression,omitempty"`
	Moderation        string `json:"moderation,omitempty"`
	SafetyIdentifier  string `json:"safety_identifier,omitempty"`
	ResponseFormat    string `json:"response_format,omitempty"`
}

// imagesResponse is the OpenAI images/generations API response.
type imagesResponse struct {
	Data []struct {
		URL           string `json:"url"`
		B64JSON       string `json:"b64_json"`
		RevisedPrompt string `json:"revised_prompt"`
	} `json:"data"`
	OutputFormat string `json:"output_format"`
	Size         string `json:"size"`
	Quality      string `json:"quality"`
	Background   string `json:"background"`
	Usage        *struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

// toService converts the API response, keeping usage so image calls are
// metered and priced instead of recorded as free.
func (r imagesResponse) toService() *service.ImageResponse {
	out := &service.ImageResponse{
		Images:       make([]service.GeneratedImage, 0, len(r.Data)),
		OutputFormat: r.OutputFormat,
		Size:         r.Size,
		Quality:      r.Quality,
		Background:   r.Background,
	}
	for _, img := range r.Data {
		out.Images = append(out.Images, service.GeneratedImage{URL: img.URL, Base64: img.B64JSON, RevisedPrompt: img.RevisedPrompt})
	}
	if r.Usage != nil {
		out.Usage = service.Usage{
			PromptTokens:     r.Usage.InputTokens,
			CompletionTokens: r.Usage.OutputTokens,
			TotalTokens:      r.Usage.TotalTokens,
		}
	}
	return out
}

// GenerateImage implements service.ImageProvider.
func (p *Provider) GenerateImage(ctx context.Context, req service.ImageGenerateRequest) (*service.ImageResponse, error) {
	if len(req.ReferenceImages) > 0 {
		return p.editImage(ctx, req)
	}
	url := p.apiURL("/images/generations")

	apiReq := imagesRequest{
		Prompt:            req.Prompt,
		Model:             req.Model,
		N:                 req.N,
		Size:              req.Size,
		Quality:           req.Quality,
		Background:        req.Background,
		OutputFormat:      req.OutputFormat,
		OutputCompression: req.OutputCompression,
		Moderation:        req.Moderation,
		SafetyIdentifier:  req.SafetyIdentifier,
	}

	if apiReq.Model == "" {
		apiReq.Model = DefaultImageModel
	}
	// GPT Image models always return base64 and reject response_format and
	// style; only the retired DALL-E models take them.
	if strings.HasPrefix(apiReq.Model, "dall-e") {
		apiReq.ResponseFormat = "url"
		apiReq.Style = req.Style
	}
	if apiReq.N == 0 {
		apiReq.N = 1
	}
	if apiReq.Size == "" && strings.HasPrefix(apiReq.Model, "dall-e") {
		apiReq.Size = "1024x1024"
	}

	var apiResp imagesResponse
	if err := p.doJSON(ctx, "POST", url, apiReq, &apiResp); err != nil {
		return nil, fmt.Errorf("generate image: %w", err)
	}

	return apiResp.toService(), nil
}

// editImage calls /images/edits, which takes the reference images as a
// multipart upload. GPT Image models accept several (image[]); a single image
// uses the plain field so DALL-E 2 keeps working.
func (p *Provider) editImage(ctx context.Context, req service.ImageGenerateRequest) (*service.ImageResponse, error) {
	model := req.Model
	if model == "" {
		model = DefaultImageModel
	}
	var buf bytes.Buffer
	writer := newMultipartWriter(&buf)
	field := "image"
	if len(req.ReferenceImages) > 1 {
		field = "image[]"
	}
	for i, ref := range req.ReferenceImages {
		name := ref.Name
		if name == "" {
			name = fmt.Sprintf("image-%d%s", i+1, imageExtension(ref.ContentType))
		}
		header := make(textproto.MIMEHeader)
		header.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, field, name))
		header.Set("Content-Type", ref.ContentType)
		part, err := writer.CreatePart(header)
		if err != nil {
			return nil, fmt.Errorf("create image part: %w", err)
		}
		if _, err := part.Write(ref.Data); err != nil {
			return nil, fmt.Errorf("write image part: %w", err)
		}
	}
	fields := map[string]string{
		"prompt": req.Prompt, "model": model, "size": req.Size, "quality": req.Quality, "background": req.Background,
		"output_format": req.OutputFormat, "moderation": req.Moderation, "safety_identifier": req.SafetyIdentifier,
	}
	if req.OutputCompression != nil {
		fields["output_compression"] = strconv.Itoa(*req.OutputCompression)
	}
	if req.N > 1 {
		fields["n"] = strconv.Itoa(req.N)
	}
	if strings.HasPrefix(model, "dall-e") {
		fields["response_format"] = "b64_json"
	}
	for key, value := range fields {
		if value == "" {
			continue
		}
		if err := writer.WriteField(key, value); err != nil {
			return nil, fmt.Errorf("write %s field: %w", key, err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close multipart: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiURL("/images/edits"), &buf)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", writer.FormDataContentType())
	if p.APIKey != "" {
		token := p.APIKey
		if p.tokenSource != nil {
			t, terr := p.tokenSource.Token(ctx)
			if terr != nil {
				return nil, fmt.Errorf("token source: %w", terr)
			}
			token = t
		}
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := p.client.HTTP.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(resp.Body, mediaJSONResponseMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(body) > mediaJSONResponseMaxBytes {
		return nil, fmt.Errorf("read response: body exceeds %d bytes", mediaJSONResponseMaxBytes)
	}
	if resp.StatusCode >= 400 {
		return nil, mediaAPIError(resp, body)
	}
	var apiResp imagesResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return apiResp.toService(), nil
}

func imageExtension(contentType string) string {
	switch contentType {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

// ─── Text-to-Speech ───

// GenerateAudio implements service.AudioProvider. Realtime models
// (gpt-realtime-*, the default on api.openai.com) synthesize over the
// Realtime API; other models use /audio/speech, which OpenAI shuts down on
// 2027-01-06 but compatible servers keep serving.
func (p *Provider) GenerateAudio(ctx context.Context, req service.AudioGenerateRequest) (*service.AudioResponse, error) {
	if req.ReplaceRetired && isOpenAIHost(p.BaseURL) {
		req = replaceRetiredSpeechModel(req, time.Now())
	}
	model := p.speechModel(req.Model)
	if IsRealtimeSpeechModel(model) {
		return p.generateRealtimeSpeech(ctx, req, model)
	}
	url := p.apiURL("/audio/speech")

	apiReq := map[string]any{
		"input": req.Input,
		"model": model,
		"voice": speechVoice(req.Voice),
	}
	if req.ResponseFormat != "" {
		apiReq["response_format"] = req.ResponseFormat
	}
	if req.Speed > 0 {
		apiReq["speed"] = req.Speed
	}
	if req.Instructions != "" {
		apiReq["instructions"] = req.Instructions
	}

	data, err := json.Marshal(apiReq)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		token := p.APIKey
		if p.tokenSource != nil {
			t, terr := p.tokenSource.Token(ctx)
			if terr != nil {
				return nil, fmt.Errorf("token source: %w", terr)
			}
			token = t
		}
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := p.client.HTTP.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		return nil, mediaAPIError(resp, body)
	}

	// TTS returns raw audio bytes (not JSON).
	encoded := encodeBase64(body)

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "audio/mpeg"
	}

	return &service.AudioResponse{
		AudioBase64: encoded,
		ContentType: contentType,
	}, nil
}

// speechVoice sends a custom voice ID ("voice_…") as the {id} object the API
// expects; built-in names stay strings. Empty selects "alloy".
func speechVoice(voice string) any {
	switch {
	case voice == "":
		return "alloy"
	case strings.HasPrefix(voice, "voice_"):
		return map[string]any{"id": voice}
	default:
		return voice
	}
}

// ─── Speech-to-Text ───

// transcriptionResponse is the OpenAI transcription API response.
type transcriptionResponse struct {
	Text     string  `json:"text"`
	Language string  `json:"language"`
	Duration float64 `json:"duration"`
	Segments []struct {
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
	} `json:"segments"`
}

// TranscribeAudio implements service.AudioProvider.
func (p *Provider) TranscribeAudio(ctx context.Context, req service.AudioTranscribeRequest) (*service.AudioTranscribeResponse, error) {
	endpoint := "/audio/transcriptions"
	if req.Translate {
		endpoint = "/audio/translations"
	}
	url := p.apiURL(endpoint)

	// Whisper API requires multipart/form-data. For simplicity with base64 input,
	// we first decode the base64 audio, then send as multipart.
	audioBytes, err := decodeBase64(req.AudioBase64)
	if err != nil {
		return nil, fmt.Errorf("decode audio base64: %w", err)
	}

	// Build multipart form.
	var buf bytes.Buffer
	writer := newMultipartWriter(&buf)

	// Add audio file.
	ext := extensionFromContentType(req.ContentType)
	filename := req.Filename
	if filename == "" {
		filename = "audio" + ext
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return nil, fmt.Errorf("create form file: %w", err)
	}
	if _, err := part.Write(audioBytes); err != nil {
		return nil, fmt.Errorf("write audio: %w", err)
	}

	// Add model.
	model := req.Model
	if model == "" {
		model = "whisper-1"
	}
	if err := writer.WriteField("model", model); err != nil {
		return nil, fmt.Errorf("write model field: %w", err)
	}

	// Add optional fields.
	if req.Language != "" && !req.Translate {
		_ = writer.WriteField("language", req.Language)
	}
	if req.Prompt != "" {
		_ = writer.WriteField("prompt", req.Prompt)
	}

	// The API default is json; gpt-transcribe accepts nothing else, so a
	// format is sent only when the caller chose one.
	if req.ResponseFormat != "" {
		_ = writer.WriteField("response_format", req.ResponseFormat)
	}
	for _, key := range sortedKeys(req.Options) {
		switch key {
		case "file", "model", "language", "prompt", "response_format", "stream":
			// Owned by the fields above; streaming is not relayed.
			continue
		}
		for _, value := range req.Options[key] {
			_ = writer.WriteField(key, value)
		}
	}

	if err := writer.Close(); err != nil {
		return nil, fmt.Errorf("close multipart: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", url, &buf)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	httpReq.Header.Set("Content-Type", writer.FormDataContentType())
	if p.APIKey != "" {
		token := p.APIKey
		if p.tokenSource != nil {
			t, terr := p.tokenSource.Token(ctx)
			if terr != nil {
				return nil, fmt.Errorf("token source: %w", terr)
			}
			token = t
		}
		httpReq.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := p.client.HTTP.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		return nil, mediaAPIError(resp, body)
	}

	var apiResp transcriptionResponse
	if err := json.Unmarshal(body, &apiResp); err != nil {
		// For non-JSON formats (text, srt, vtt), return raw text.
		contentType := resp.Header.Get("Content-Type")
		if contentType == "" {
			contentType = "text/plain; charset=utf-8"
		}
		return &service.AudioTranscribeResponse{
			Text:           string(body),
			RawContentType: contentType,
		}, nil
	}

	segments := make([]service.TranscriptionSegment, len(apiResp.Segments))
	for i, seg := range apiResp.Segments {
		segments[i] = service.TranscriptionSegment{
			Start: seg.Start,
			End:   seg.End,
			Text:  seg.Text,
		}
	}

	return &service.AudioTranscribeResponse{
		Text:     apiResp.Text,
		Language: apiResp.Language,
		Duration: apiResp.Duration,
		Segments: segments,
		Raw:      json.RawMessage(body),
	}, nil
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ─── Embeddings ───

// embeddingRequest is the OpenAI embeddings API request.
type embeddingRequest struct {
	Input            []string `json:"input"`
	Model            string   `json:"model"`
	EncodingFormat   string   `json:"encoding_format,omitempty"`
	Dimensions       *int     `json:"dimensions,omitempty"`
	User             string   `json:"user,omitempty"`
	SafetyIdentifier string   `json:"safety_identifier,omitempty"`
}

// embeddingResponse is the OpenAI embeddings API response.
type embeddingResponse struct {
	Data []struct {
		Embedding json.RawMessage `json:"embedding"`
		Index     *int            `json:"index"`
	} `json:"data"`
	Model string `json:"model"`
	Usage struct {
		PromptTokens int `json:"prompt_tokens"`
		TotalTokens  int `json:"total_tokens"`
	} `json:"usage"`
}

// CreateEmbedding implements service.EmbeddingProvider.
func (p *Provider) CreateEmbedding(ctx context.Context, req service.EmbeddingRequest) (*service.EmbeddingResponse, error) {
	if p.embeddingMaxInputs > 0 && len(req.Input) > p.embeddingMaxInputs {
		return nil, fmt.Errorf("embedding input count %d exceeds configured maximum %d", len(req.Input), p.embeddingMaxInputs)
	}
	release, err := p.limiter.Acquire(ctx, common.EstimateEmbeddingInputTokens(req.Input))
	if err != nil {
		return nil, err
	}
	defer release()

	url := p.apiURL("/embeddings")

	model := req.Model
	if model == "" {
		model = "text-embedding-3-small"
	}

	apiReq := embeddingRequest{
		Input:            req.Input,
		Model:            model,
		EncodingFormat:   req.EncodingFormat,
		Dimensions:       req.Dimensions,
		User:             req.User,
		SafetyIdentifier: req.SafetyIdentifier,
	}

	var apiResp embeddingResponse
	if err := p.doJSON(ctx, "POST", url, apiReq, &apiResp); err != nil {
		return nil, fmt.Errorf("create embedding: %w", err)
	}

	ordered := apiResp.Data
	indexed := len(apiResp.Data) > 0
	for _, datum := range apiResp.Data {
		if datum.Index == nil {
			indexed = false
			break
		}
	}
	if indexed {
		ordered = make([]struct {
			Embedding json.RawMessage `json:"embedding"`
			Index     *int            `json:"index"`
		}, len(apiResp.Data))
		seen := make([]bool, len(apiResp.Data))
		for _, datum := range apiResp.Data {
			if *datum.Index < 0 || *datum.Index >= len(ordered) || seen[*datum.Index] {
				return nil, fmt.Errorf("create embedding: invalid or duplicate response index %d", *datum.Index)
			}
			seen[*datum.Index] = true
			ordered[*datum.Index] = datum
		}
	}

	var (
		embeddings       [][]float64
		base64Embeddings []string
	)
	if req.EncodingFormat == "base64" {
		base64Embeddings = make([]string, len(ordered))
		for i, d := range ordered {
			if err := json.Unmarshal(d.Embedding, &base64Embeddings[i]); err != nil {
				return nil, fmt.Errorf("decode base64 embedding at index %d: %w", i, err)
			}
		}
	} else {
		embeddings = make([][]float64, len(ordered))
		for i, d := range ordered {
			if err := json.Unmarshal(d.Embedding, &embeddings[i]); err != nil {
				return nil, fmt.Errorf("decode float embedding at index %d: %w", i, err)
			}
		}
	}

	result := &service.EmbeddingResponse{
		Embeddings:       embeddings,
		Base64Embeddings: base64Embeddings,
		Model:            apiResp.Model,
		Usage: service.Usage{
			PromptTokens: apiResp.Usage.PromptTokens,
			TotalTokens:  apiResp.Usage.TotalTokens,
		},
	}
	if result.Usage.TotalTokenCount() == 0 {
		result.Usage.PromptTokens = common.EstimateEmbeddingInputTokens(req.Input)
		result.Usage.TotalTokens = result.Usage.PromptTokens
		result.UsageEstimated = true
	}
	if err := service.ValidateEmbeddingResponse(req, result); err != nil {
		return nil, fmt.Errorf("create embedding: invalid upstream response: %w", err)
	}
	return result, nil
}

// ─── Moderations ───

// moderationsRequest is the OpenAI moderations API request.
type moderationsRequest struct {
	Input []string `json:"input"`
	Model string   `json:"model,omitempty"`
}

// moderationsResponse is the OpenAI moderations API response.
type moderationsResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Results []struct {
		Flagged        bool               `json:"flagged"`
		Categories     map[string]bool    `json:"categories"`
		CategoryScores map[string]float64 `json:"category_scores"`
	} `json:"results"`
}

// Moderate implements service.ModerationProvider.
func (p *Provider) Moderate(ctx context.Context, req service.ModerationRequest) (*service.ModerationResponse, error) {
	url := p.apiURL("/moderations")

	apiReq := moderationsRequest{
		Input: req.Input,
		Model: req.Model,
	}
	if apiReq.Model == "" {
		apiReq.Model = "omni-moderation-latest"
	}

	var apiResp moderationsResponse
	if err := p.doJSON(ctx, "POST", url, apiReq, &apiResp); err != nil {
		return nil, fmt.Errorf("moderation: %w", err)
	}

	out := &service.ModerationResponse{
		ID:    apiResp.ID,
		Model: apiResp.Model,
	}
	for _, r := range apiResp.Results {
		out.Results = append(out.Results, service.ModerationResult{
			Flagged:        r.Flagged,
			Categories:     r.Categories,
			CategoryScores: r.CategoryScores,
		})
	}
	return out, nil
}
