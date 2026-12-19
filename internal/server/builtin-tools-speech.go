package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/openai"
	"github.com/rakunlabs/at/internal/service/workflow"
)

const generateSpeechUsage = "Turn text into spoken audio (text-to-speech) with an OpenAI provider (API key; Realtime voices such as marin and cedar) or MiniMax. Use it when the user asks to hear something, wants narration, a voice-over, a podcast segment or an audio version of text. Pass the exact words to speak in text; describe tone, pace, accent or emotion in instructions. The result is JSON: in an AT chat the audio player is attached after your answer automatically, so just say what you read; never invent an audio URL. In other agent runs the file is delivered automatically (\"artifacts\", or \"files\" in the run's work directory). Through an external MCP client each artifact has a credential-free \"download_url\" (24 hours by default). Never paste audio data into your answer."

// speechProviderTypes are the provider types whose adapters implement
// service.AudioProvider.
var speechProviderTypes = map[string]bool{"openai": true, "minimax": true}

// speechProviderCandidates lists providers the caller could synthesize speech
// with. ChatGPT, Copilot and other subscription sign-ins have no speech API.
func (s *Server) speechProviderCandidates(ctx context.Context) []string {
	var out []string
	if catalogStore, ok := s.store.(service.WorkspaceProviderCatalogStorer); ok {
		if catalog, err := catalogStore.ListWorkspaceProviderCatalog(ctx); err == nil {
			for _, entry := range catalog {
				if !speechProviderTypes[entry.Type] || entry.AuthType != "" {
					continue
				}
				key := entry.Key
				if entry.Reference != "" {
					key = entry.Reference
				}
				out = append(out, key)
			}
			slices.Sort(out)
			return out
		}
	}
	for key, info := range s.providers {
		if _, ok := info.provider.(service.AudioProvider); ok && !info.disabled && info.authType == "" {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

func missingSpeechProviderError(candidates []string) error {
	if len(candidates) == 0 {
		return fmt.Errorf("no speech-capable provider is available; configure an OpenAI provider with a Platform API key (ChatGPT, Copilot and Claude subscriptions include no speech API) or a MiniMax provider")
	}
	return fmt.Errorf("provider is required; choose one of: %s", strings.Join(candidates, ", "))
}

// execGenerateSpeech lets any agent produce spoken audio. Like generate_image
// it never puts audio bytes into the conversation: the file goes to the run's
// work directory or the caller's media.
func (s *Server) execGenerateSpeech(ctx context.Context, args map[string]any) (string, error) {
	text, _ := args["text"].(string)
	text = strings.TrimSpace(text)
	if text == "" {
		return "", fmt.Errorf("text is required")
	}
	ref, _ := args["provider"].(string)
	ref = strings.TrimSpace(ref)
	if ref == "" {
		candidates := s.speechProviderCandidates(ctx)
		if len(candidates) != 1 {
			return "", missingSpeechProviderError(candidates)
		}
		ref = candidates[0]
	}
	providerKey, model := ref, ""
	if i := strings.Index(ref, "/"); i > 0 {
		providerKey, model = ref[:i], ref[i+1:]
	}
	if m, _ := args["model"].(string); strings.TrimSpace(m) != "" {
		model = strings.TrimSpace(m)
	}
	voice, _ := args["voice"].(string)
	instructions, _ := args["instructions"].(string)
	format, _ := args["format"].(string)
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "pcm" {
		return "", fmt.Errorf("format pcm has no container and cannot be played; use mp3, wav, opus, aac or flac")
	}
	speed, _ := args["speed"].(float64)
	if v, ok := args["expires_in_seconds"].(float64); ok && v > 0 {
		ctx = contextWithGatewayMediaTTL(ctx, time.Duration(v)*time.Second)
	}

	info, err := s.getExecutionProviderInfo(ctx, providerKey)
	if err != nil {
		return "", fmt.Errorf("provider %q: %w", providerKey, err)
	}
	if info.authType != "" {
		return "", fmt.Errorf("provider %q signs in with %s, which includes no speech API; use an OpenAI provider with a Platform API key or MiniMax", providerKey, info.authType)
	}
	speaker, ok := info.provider.(service.AudioProvider)
	if !ok {
		return "", fmt.Errorf("provider %q does not support text-to-speech", providerKey)
	}
	if model == "" && info.providerType == "minimax" {
		model = "speech-2.8-hd"
	}
	if model == "" {
		// The adapter picks per host (Realtime on api.openai.com), but the
		// execution provider needs an explicit model to resolve the route.
		model = openai.DefaultSpeechModel
	}
	resp, err := speaker.GenerateAudio(ctx, service.AudioGenerateRequest{
		Input: text, Model: model, Voice: strings.TrimSpace(voice), ResponseFormat: format,
		Speed: speed, Instructions: strings.TrimSpace(instructions),
	})
	if errors.Is(err, service.ErrUnsupportedOperation) {
		return "", fmt.Errorf("provider %q does not support text-to-speech", providerKey)
	}
	if err != nil {
		return "", fmt.Errorf("generate speech: %w", err)
	}
	data, err := base64.StdEncoding.DecodeString(resp.AudioBase64)
	if err != nil || len(data) == 0 {
		return "", fmt.Errorf("provider returned no audio")
	}
	ext := speechExtension(resp.ContentType, format)

	out := map[string]any{"model": providerKey + "/" + model}
	if resp.DurationMs > 0 {
		out["duration_seconds"] = float64(resp.DurationMs) / 1000
	}
	if dir := workflow.WorkDirFromContext(ctx); dir != "" {
		path, err := writeSpeechFile(dir, data, ext)
		if err != nil {
			return "", err
		}
		out["files"] = []string{path}
		out["note"] = "The audio was saved in the run's work directory; mention it by file name in your answer."
	} else {
		delivered, note, err := s.storeSpeech(ctx, data, ext)
		if err != nil {
			return "", err
		}
		artifacts := gatewayArtifacts(ctx, delivered, nil)
		for i := range artifacts {
			// A Markdown link would replace the attached player with a
			// plain link, so audio is never placed in the answer text.
			artifacts[i].Markdown = ""
			if artifacts[i].DownloadURL != "" {
				artifacts[i].Markdown = fmt.Sprintf("[%s](%s)", markdownAltText(artifacts[i].Name), artifacts[i].DownloadURL)
			}
		}
		out["artifacts"] = artifacts
		if note != "" {
			out["artifacts_note"] = note
		}
		out["note"] = "The audio is delivered to the user automatically."
		if chatMediaRefsFromContext(ctx) {
			out["note"] = "An audio player is attached after your answer automatically. Do not write a link or URL for it."
		}
		if gatewayTokenFromContext(ctx) != nil {
			out["note"] = fmt.Sprintf("The user does not hear this audio yet. Give them the download_url (no credentials needed; valid for %s), or save it into the project, e.g. curl -fsSL -o <file> '<download_url>'.", gatewayMediaTTLText(gatewayMediaTTL(ctx)))
		}
	}
	encoded, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode result: %w", err)
	}
	return string(encoded), nil
}

// speechExtension names the file after the returned type, falling back to
// the requested format.
func speechExtension(contentType, format string) string {
	base := strings.TrimSpace(strings.Split(contentType, ";")[0])
	switch base {
	case "audio/mpeg", "audio/mp3":
		return ".mp3"
	case "audio/wav", "audio/wave", "audio/x-wav":
		return ".wav"
	case "audio/ogg", "audio/opus":
		return ".ogg"
	case "audio/aac":
		return ".aac"
	case "audio/flac":
		return ".flac"
	}
	switch format {
	case "wav", "aac", "flac":
		return "." + format
	case "opus":
		return ".ogg"
	}
	if exts, _ := mime.ExtensionsByType(base); strings.HasPrefix(base, "audio/") && len(exts) > 0 {
		return exts[0]
	}
	return ".mp3"
}

func writeSpeechFile(dir string, data []byte, ext string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("open work directory: %w", err)
	}
	defer root.Close() //nolint:errcheck
	name := "speech-" + strings.ToLower(ulid.Make().String()) + ext
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("save %s: %w", name, err)
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = root.Remove(name)
		return "", fmt.Errorf("save %s: %w", name, errors.Join(writeErr, closeErr))
	}
	return filepath.Join(dir, name), nil
}

// storeSpeech stores the audio as media owned by the run's account.
func (s *Server) storeSpeech(ctx context.Context, data []byte, ext string) ([]chatArtifact, string, error) {
	dir, err := os.MkdirTemp("", "at-generated-speech-")
	if err != nil {
		return nil, "", fmt.Errorf("create staging directory: %w", err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck
	path, err := writeSpeechFile(dir, data, ext)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", fmt.Errorf("open staging directory: %w", err)
	}
	defer root.Close() //nolint:errcheck
	delivered, note := s.storeChatArtifacts(ctx, root, []pendingArtifact{{name: filepath.Base(path)}})
	if len(delivered) == 0 {
		if note == "" {
			note = "generated audio could not be stored"
		}
		return nil, "", errors.New(note)
	}
	return delivered, note, nil
}
