package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrUnsupportedOperation is returned by providers that implement a media
// interface only partially (e.g. MiniMax implements AudioProvider for TTS
// but not STT). The gateway maps it to HTTP 501 `unsupported_operation`
// instead of a generic 502 provider error.
var ErrUnsupportedOperation = errors.New("operation not supported by provider")

// ─── Media Provider Interfaces ───
//
// Providers may optionally implement these interfaces alongside LLMProvider
// to support media operations (image generation, TTS, transcription, embeddings).
// The workflow engine checks for these via type assertion.

// ImageProvider generates and edits images.
type ImageProvider interface {
	GenerateImage(ctx context.Context, req ImageGenerateRequest) (*ImageResponse, error)
}

// AudioProvider handles text-to-speech and speech-to-text.
type AudioProvider interface {
	GenerateAudio(ctx context.Context, req AudioGenerateRequest) (*AudioResponse, error)
	TranscribeAudio(ctx context.Context, req AudioTranscribeRequest) (*AudioTranscribeResponse, error)
}

// EmbeddingProvider creates vector embeddings from text.
type EmbeddingProvider interface {
	CreateEmbedding(ctx context.Context, req EmbeddingRequest) (*EmbeddingResponse, error)
}

// ModerationProvider classifies text against a safety policy.
// Providers that implement this surface OpenAI-shaped moderation results.
type ModerationProvider interface {
	Moderate(ctx context.Context, req ModerationRequest) (*ModerationResponse, error)
}

// RerankProvider re-orders a list of documents by relevance to a query.
// First-party support exists on Cohere; other providers can implement it
// against their own rerank endpoint.
type RerankProvider interface {
	Rerank(ctx context.Context, req RerankRequest) (*RerankResponse, error)
}

// ─── Media Request/Response Types ───

// ImageGenerateRequest describes a text-to-image generation request.
type ImageGenerateRequest struct {
	Prompt  string `json:"prompt"`
	Model   string `json:"model,omitempty"`
	N       int    `json:"n,omitempty"`       // number of images (default 1)
	Size    string `json:"size,omitempty"`    // e.g. "1024x1024", "1792x1024"
	Quality string `json:"quality,omitempty"` // e.g. "standard", "hd"
	Style   string `json:"style,omitempty"`   // e.g. "vivid", "natural"
	// Background is "transparent", "opaque" or "auto" on GPT Image models.
	Background string `json:"background,omitempty"`
	// OutputFormat ("png", "jpeg", "webp", …), OutputCompression (0–100) and
	// Moderation ("auto" | "low") are GPT Image options; SafetyIdentifier
	// replaces the deprecated `user`.
	OutputFormat      string `json:"output_format,omitempty"`
	OutputCompression *int   `json:"output_compression,omitempty"`
	Moderation        string `json:"moderation,omitempty"`
	SafetyIdentifier  string `json:"safety_identifier,omitempty"`
	// ReferenceImages turns the request into an edit: the provider changes or
	// combines these images according to Prompt. Empty means generate.
	ReferenceImages []ReferenceImage `json:"-"`
}

// ReferenceImage is one input image of an edit request.
type ReferenceImage struct {
	Data        []byte
	ContentType string
	Name        string
}

// DataURL encodes the image as a data: URL.
func (r ReferenceImage) DataURL() string {
	return "data:" + r.ContentType + ";base64," + base64.StdEncoding.EncodeToString(r.Data)
}

// ImageResponse is the result of an image generation or edit operation.
type ImageResponse struct {
	Images []GeneratedImage `json:"images"`
	Usage  Usage            `json:"usage,omitempty"`
	// OutputFormat, Size, Quality and Background are what the provider
	// reports it actually produced (GPT Image), when it reports them.
	OutputFormat string `json:"output_format,omitempty"`
	Size         string `json:"size,omitempty"`
	Quality      string `json:"quality,omitempty"`
	Background   string `json:"background,omitempty"`
}

// GeneratedImage represents a single generated image.
type GeneratedImage struct {
	URL           string `json:"url,omitempty"`            // URL to the image (when response_format is url)
	Base64        string `json:"base64,omitempty"`         // base64-encoded image data
	RevisedPrompt string `json:"revised_prompt,omitempty"` // prompt revised by the model (DALL-E 3)
}

// AudioGenerateRequest describes a text-to-speech request.
type AudioGenerateRequest struct {
	Input          string  `json:"input"`                     // text to synthesize
	Model          string  `json:"model,omitempty"`           // e.g. "gpt-realtime-2.1-mini" or "gpt-4o-mini-tts"
	Voice          string  `json:"voice,omitempty"`           // built-in name ("alloy", "marin", …) or custom voice ID ("voice_…")
	ResponseFormat string  `json:"response_format,omitempty"` // e.g. "mp3", "opus", "aac", "flac", "wav", "pcm"
	Speed          float64 `json:"speed,omitempty"`           // 0.25 to 4.0
	// Instructions steers tone and delivery (not supported by tts-1 / tts-1-hd).
	Instructions string `json:"instructions,omitempty"`
	// ReplaceRetired lets the provider use its current speech model instead of
	// one it no longer serves. Saved workflows set it; API callers, who chose
	// the model for this request, get the provider's error instead.
	ReplaceRetired bool `json:"-"`
}

// AudioResponse is the result of a text-to-speech operation.
type AudioResponse struct {
	AudioBase64 string `json:"audio_base64"` // base64-encoded audio data
	ContentType string `json:"content_type"` // e.g. "audio/mpeg"
	DurationMs  int64  `json:"duration_ms,omitempty"`
	// Usage is reported by token-billed speech models (Realtime); zero
	// otherwise.
	Usage Usage `json:"-"`
}

// AudioTranscribeRequest describes a speech-to-text request.
type AudioTranscribeRequest struct {
	AudioBase64    string `json:"audio_base64"`              // base64-encoded audio data
	ContentType    string `json:"content_type"`              // e.g. "audio/mpeg", "audio/wav"
	Filename       string `json:"filename,omitempty"`        // original filename, including its audio extension
	Model          string `json:"model,omitempty"`           // e.g. "gpt-transcribe", "whisper-1"
	Language       string `json:"language,omitempty"`        // ISO-639-1 code
	Prompt         string `json:"prompt,omitempty"`          // optional context prompt
	ResponseFormat string `json:"response_format,omitempty"` // "json", "text", "srt", "verbose_json", "vtt", "diarized_json"
	// Translate asks for an English translation instead of a same-language
	// transcript (OpenAI /audio/translations). Language is not sent then.
	Translate bool `json:"translate,omitempty"`
	// Options carries further provider form fields verbatim (temperature,
	// languages[], keywords[], include[], timestamp_granularities[],
	// chunking_strategy, known_speaker_names[], …). Each key maps to one or
	// more values; array fields keep their "[]" suffix.
	Options map[string][]string `json:"options,omitempty"`
}

// AudioTranscribeResponse is the result of a transcription.
type AudioTranscribeResponse struct {
	Text     string                 `json:"text"`
	Language string                 `json:"language,omitempty"`
	Duration float64                `json:"duration,omitempty"`
	Segments []TranscriptionSegment `json:"segments,omitempty"`
	// Raw is the provider's JSON response, kept so a gateway can return
	// fields this struct does not model (usage, languages, words, speaker
	// segments, logprobs) instead of dropping them.
	Raw json.RawMessage `json:"-"`
	// RawContentType is the Content-Type of a non-JSON response (srt, vtt,
	// text), whose body is in Text.
	RawContentType string `json:"-"`
}

// TranscriptionSegment is a timed segment from verbose transcription.
type TranscriptionSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// EmbeddingRequest describes a text embedding request.
type EmbeddingRequest struct {
	Input            []string `json:"input"`                     // one or more texts to embed
	Model            string   `json:"model,omitempty"`           // e.g. "text-embedding-3-small"
	EncodingFormat   string   `json:"encoding_format,omitempty"` // "float" (default) or "base64"
	Dimensions       *int     `json:"dimensions,omitempty"`
	User             string   `json:"user,omitempty"`
	SafetyIdentifier string   `json:"safety_identifier,omitempty"`
	InputType        string   `json:"input_type,omitempty"` // search_document, search_query, classification, clustering
}

// EmbeddingResponse is the result of an embedding operation.
type EmbeddingResponse struct {
	Embeddings       [][]float64 `json:"embeddings,omitempty"`
	Base64Embeddings []string    `json:"base64_embeddings,omitempty"`
	Model            string      `json:"model"`
	Usage            Usage       `json:"usage,omitempty"`
	UsageEstimated   bool        `json:"usage_estimated,omitempty"`
}

// ValidEmbeddingInputType reports whether value is a portable embedding task
// understood by AT's native embedding adapters. Empty preserves each
// provider's existing default.
func ValidEmbeddingInputType(value string) bool {
	switch value {
	case "", "search_document", "search_query", "classification", "clustering":
		return true
	default:
		return false
	}
}

// ValidateEmbeddingResponse prevents a partial or malformed upstream batch
// from being presented as a successful, positionally aligned response.
func ValidateEmbeddingResponse(req EmbeddingRequest, resp *EmbeddingResponse) error {
	if resp == nil {
		return errors.New("embedding response is nil")
	}

	useBase64 := req.EncodingFormat == "base64" && len(resp.Base64Embeddings) > 0
	count := len(resp.Embeddings)
	if useBase64 {
		count = len(resp.Base64Embeddings)
	}
	if count != len(req.Input) {
		return fmt.Errorf("embedding response count %d does not match input count %d", count, len(req.Input))
	}

	expected := 0
	if req.Dimensions != nil {
		expected = *req.Dimensions
	}
	if useBase64 {
		for i, encoded := range resp.Base64Embeddings {
			raw, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return fmt.Errorf("embedding %d is not valid base64: %w", i, err)
			}
			if len(raw) == 0 || len(raw)%4 != 0 {
				return fmt.Errorf("embedding %d has invalid float32 byte length %d", i, len(raw))
			}
			dimensions := len(raw) / 4
			if expected == 0 {
				expected = dimensions
			}
			if dimensions != expected {
				return fmt.Errorf("embedding %d has %d dimensions, expected %d", i, dimensions, expected)
			}
		}
		return nil
	}

	for i, embedding := range resp.Embeddings {
		if len(embedding) == 0 {
			return fmt.Errorf("embedding %d is empty", i)
		}
		if expected == 0 {
			expected = len(embedding)
		}
		if len(embedding) != expected {
			return fmt.Errorf("embedding %d has %d dimensions, expected %d", i, len(embedding), expected)
		}
	}
	return nil
}

// ModerationRequest describes a content-moderation request.
type ModerationRequest struct {
	Input []string `json:"input"`           // one or more strings to classify
	Model string   `json:"model,omitempty"` // e.g. "omni-moderation-latest"
}

// ModerationResponse is the result of a moderation call. Mirrors OpenAI's
// shape: each input yields one result with per-category flags + scores.
type ModerationResponse struct {
	ID      string             `json:"id"`
	Model   string             `json:"model"`
	Results []ModerationResult `json:"results"`
}

// ModerationResult is a single moderation verdict for one input.
type ModerationResult struct {
	Flagged        bool               `json:"flagged"`
	Categories     map[string]bool    `json:"categories"`
	CategoryScores map[string]float64 `json:"category_scores"`
}

// RerankRequest describes a re-ranking request.
type RerankRequest struct {
	Model           string   `json:"model,omitempty"`
	Query           string   `json:"query"`
	Documents       []string `json:"documents"`
	TopN            int      `json:"top_n,omitempty"`
	ReturnDocuments *bool    `json:"return_documents,omitempty"`
}

// RerankResponse is a re-ranked subset of the input documents, sorted by
// relevance score (highest first). When ReturnDocuments=false the
// document text is omitted and only indices/scores are returned.
type RerankResponse struct {
	ID      string         `json:"id"`
	Model   string         `json:"model"`
	Results []RerankResult `json:"results"`
	Usage   Usage          `json:"usage,omitempty"`
}

// RerankResult is a single re-ranked document entry.
type RerankResult struct {
	Index          int     `json:"index"` // original index in input documents
	Document       string  `json:"document,omitempty"`
	RelevanceScore float64 `json:"relevance_score"`
}
