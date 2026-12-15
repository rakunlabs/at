package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rakunlabs/ok"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/antropic"
	"github.com/rakunlabs/at/internal/service/llm/gemini"
	"github.com/rakunlabs/at/internal/service/llm/openai"
	"github.com/rakunlabs/at/internal/service/llm/systemone"
)

// discoverRequest is the JSON body for POST /api/v1/providers/discover-models.
type discoverRequest struct {
	Config     config.LLMConfig `json:"config"`
	Key        string           `json:"key,omitempty"`         // optional: existing workspace provider key
	ProviderID string           `json:"provider_id,omitempty"` // optional: existing personal provider ID
}

// discoverResponse is returned by the discover-models endpoint.
type discoverResponse struct {
	Models []string `json:"models"`
}

// DiscoverModelsAPI handles POST /api/v1/providers/discover-models.
// It uses the provided config (type, api_key, base_url, extra_headers, proxy) to
// call the upstream provider's model listing API and returns available model IDs.
func (s *Server) DiscoverModelsAPI(w http.ResponseWriter, r *http.Request) {
	s.discoverModelsAPI(w, r, false)
}

func (s *Server) DiscoverPersonalProviderModelsAPI(w http.ResponseWriter, r *http.Request) {
	s.discoverModelsAPI(w, r, true)
}

func (s *Server) discoverModelsAPI(w http.ResponseWriter, r *http.Request, personal bool) {
	var req discoverRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	if req.Config.Type == "" {
		httpResponse(w, "config.type is required", http.StatusBadRequest)
		return
	}

	// When editing an existing provider the UI redacts the API key. If the
	// request omits the key but includes a provider key, look up the stored
	// config and use its API key so discovery still works.
	existing, admitted := s.discoveryConfig(w, r, &req, personal)
	if !admitted {
		return
	}
	if !s.discoveryDeveloperSpace(w, r, &req, existing, personal) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var models []string
	var err error

	switch req.Config.Type {
	case "openai":
		models, err = s.discoverOpenAIProviderModels(ctx, req.Key, req.Config, existing)
	case "anthropic":
		if req.Config.AuthType == "claude-code" && req.Config.RefreshToken != "" {
			if existing == nil {
				httpResponse(w, "Save and authorize the Claude provider before discovering models.", http.StatusBadRequest)
				return
			}
			client, clientErr := s.providerAuthHTTPClient(req.Config.Proxy, req.Config.InsecureSkipVerify)
			if clientErr != nil {
				httpResponse(w, "failed to create OAuth client", http.StatusBadRequest)
				return
			}
			expiry, _ := time.Parse(time.RFC3339, req.Config.TokenExpiresAt)
			authReference := existing.Key
			if existing.Reference != "" {
				authReference = existing.Reference
			}
			source := antropic.NewOAuthTokenSource(req.Config.APIKey, req.Config.RefreshToken, expiry, client, s.claudeOAuthRefreshCallback(authReference, existing.WorkspaceID))
			// Discovery must not rotate the shared single-use refresh token
			// out from under the gateway and execution sources.
			if fn := s.claudeOAuthCoordinator(authReference, existing.WorkspaceID); fn != nil {
				source.SetCoordinator(fn)
			}
			req.Config.APIKey, err = source.Token(ctx)
			if err != nil {
				httpResponse(w, fmt.Sprintf("Claude authorization could not be refreshed: %v. Reauthorize the provider if its refresh token is invalid.", err), http.StatusBadGateway)
				return
			}
		}
		models, err = discoverAnthropicModels(ctx, req.Config)
	case "gemini":
		models, err = discoverGeminiModels(ctx, req.Config)
	case "vertex", "vertex-gemini":
		models, err = discoverVertexModels(ctx, req.Config)
	case "systemone":
		// The /v1/systemone protocol has no model listing; these are the
		// checkpoint names laya-serve accepts ("auto" lets it route).
		models = append([]string(nil), systemone.KnownModels...)
	case "minimax":
		// MiniMax does not have a /v1/models endpoint. Return known models.
		models = []string{
			"MiniMax-M2.7",
			"MiniMax-M2.7-highspeed",
			"MiniMax-M2.5",
			"MiniMax-M2.5-highspeed",
			"MiniMax-M2.1",
			"MiniMax-M2.1-highspeed",
			"MiniMax-M2",
		}
	default:
		httpResponse(w, fmt.Sprintf("model discovery is not supported for provider type %q", req.Config.Type), http.StatusBadRequest)
		return
	}

	if err != nil {
		slog.Error("discover models failed", "type", req.Config.Type, "error", err)
		httpResponse(w, fmt.Sprintf("failed to discover models: %v", err), http.StatusBadGateway)
		return
	}

	if models == nil {
		models = []string{}
	}
	httpResponseJSON(w, discoverResponse{Models: models}, http.StatusOK)
}

// DiscoverEmbeddingModelsAPI handles POST /api/v1/providers/discover-embedding-models.
// It uses the provided config to call the upstream provider's model listing API
// and returns model IDs that look like embedding models.
func (s *Server) DiscoverEmbeddingModelsAPI(w http.ResponseWriter, r *http.Request) {
	s.discoverEmbeddingModelsAPI(w, r, false)
}

func (s *Server) DiscoverPersonalProviderEmbeddingModelsAPI(w http.ResponseWriter, r *http.Request) {
	s.discoverEmbeddingModelsAPI(w, r, true)
}

func (s *Server) discoverEmbeddingModelsAPI(w http.ResponseWriter, r *http.Request, personal bool) {
	var req discoverRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}

	if req.Config.Type == "" {
		httpResponse(w, "config.type is required", http.StatusBadRequest)
		return
	}

	// When editing an existing provider the UI redacts the API key. Fall back
	// to the stored config's key so discovery still works.
	if _, admitted := s.discoveryConfig(w, r, &req, personal); !admitted {
		return
	}
	if req.Config.AuthType == "chatgpt" {
		httpResponse(w, "ChatGPT/Codex authorization does not support embeddings. Add a separate OpenAI provider with an API key to use embedding models.", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var models []string
	var err error

	switch req.Config.Type {
	case "openai", "azure":
		if isCopilotConfig(req.Config) {
			// The Copilot catalog labels embedding models, so it is asked
			// directly instead of name-filtering a /v1/models listing.
			models, err = discoverCopilotModels(ctx, req.Config, copilotEmbeddingCapability)
		} else {
			models, err = discoverOpenAIModels(ctx, req.Config, s.version)
			if err == nil {
				models = filterEmbeddingModelIDs(models)
			}
		}
	case "gemini":
		models, err = discoverGeminiEmbeddingModels(ctx, req.Config, false)
	case "vertex-gemini":
		models, err = discoverVertexEmbeddingModels(ctx, req.Config)
	case "cohere":
		models, err = discoverCohereEmbeddingModels(ctx, req.Config)
	default:
		httpResponse(w, fmt.Sprintf("embedding model discovery is not supported for provider type %q", req.Config.Type), http.StatusBadRequest)
		return
	}

	if err != nil {
		slog.Error("discover embedding models failed", "type", req.Config.Type, "error", err)
		httpResponse(w, fmt.Sprintf("failed to discover embedding models: %v", err), http.StatusBadGateway)
		return
	}

	if models == nil {
		models = []string{}
	}
	httpResponseJSON(w, discoverResponse{Models: models}, http.StatusOK)
}

func (s *Server) discoveryConfig(w http.ResponseWriter, r *http.Request, req *discoverRequest, personal bool) (*service.ProviderRecord, bool) {
	if personal && req.Key != "" || !personal && req.ProviderID != "" {
		httpResponse(w, "provider reference does not match the discovery endpoint", http.StatusBadRequest)
		return nil, false
	}
	if personal && req.ProviderID == "" || !personal && req.Key == "" {
		return nil, true
	}
	if s.store == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return nil, false
	}
	var existing *service.ProviderRecord
	var err error
	if personal {
		store, ok := s.store.(service.PersonalProviderStorer)
		if !ok {
			httpResponse(w, "personal provider store unavailable", http.StatusServiceUnavailable)
			return nil, false
		}
		existing, err = store.GetPersonalProvider(r.Context(), req.ProviderID)
	} else {
		existing, err = s.store.GetProvider(r.Context(), req.Key)
	}
	if err != nil {
		if !workspaceBusinessError(w, err) {
			httpResponse(w, "failed to load provider credentials", http.StatusInternalServerError)
		}
		return nil, false
	}
	if existing == nil {
		httpResponse(w, "provider not found in this workspace", http.StatusNotFound)
		return nil, false
	}
	if !personal {
		actor, ok := service.AccessPrincipalFromContext(r.Context())
		if ok && !actor.Allows("credentials.manage", service.AccessResource{WorkspaceID: existing.WorkspaceID, ID: existing.ID}) {
			httpResponse(w, "provider credential access required", http.StatusForbidden)
			return nil, false
		}
	}
	// A disabled provider must not reach upstream at all, not even to list
	// models: discovery spends the same credentials as a request would.
	if existing.Config.Disabled {
		httpResponse(w, "provider is disabled; enable it to discover models", http.StatusConflict)
		return nil, false
	}
	if req.Config.AuthType == "" {
		req.Config.AuthType = existing.Config.AuthType
	}
	if req.Config.APIKey == "***" {
		req.Config.APIKey = ""
	}
	if req.Config.RefreshToken == "***" {
		req.Config.RefreshToken = ""
	}
	preserveProviderManagedAuth(&req.Config, existing.Config)
	// Discovery spends the same credentials a request would, so it resolves the
	// stored service-account key the same way — the caller only ever held the
	// redaction sentinel.
	preserveProviderCredentialsJSON(&req.Config, existing.Config, false)
	if personal {
		req.Key = existing.Reference
	}
	return existing, true
}

// discoveryDeveloperSpace attaches the Developer Space relay when a personal
// provider runs inside one of the caller's spaces. An edit that leaves the
// space unset keeps the stored one (the form may not send it). Workspace
// providers cannot run inside a space.
func (s *Server) discoveryDeveloperSpace(w http.ResponseWriter, r *http.Request, req *discoverRequest, existing *service.ProviderRecord, personal bool) bool {
	if req.Config.DeveloperSpace == nil && existing != nil && existing.Config.DeveloperSpace != nil {
		route := *existing.Config.DeveloperSpace
		req.Config.DeveloperSpace = &route
	}
	if req.Config.DeveloperSpace == nil || req.Config.DeveloperSpace.SpaceID == "" {
		req.Config.DeveloperSpace = nil
		return true
	}
	if !personal {
		httpResponse(w, "only personal providers can run inside a Developer Space", http.StatusBadRequest)
		return false
	}
	if err := s.developerProviderDiscoveryConfig(r.Context(), &req.Config); err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// filterEmbeddingModelIDs keeps model IDs that look like embedding models
// (name-based heuristic for OpenAI-compatible providers, whose /models
// endpoint carries no capability metadata).
func filterEmbeddingModelIDs(models []string) []string {
	var out []string
	for _, m := range models {
		lower := strings.ToLower(m)
		if strings.Contains(lower, "embed") || strings.HasPrefix(lower, "bge-") || strings.Contains(lower, "-bge-") {
			out = append(out, m)
		}
	}
	return out
}

// discoverCohereEmbeddingModels calls GET /v1/models?endpoint=embed on the Cohere API.
func discoverCohereEmbeddingModels(ctx context.Context, cfg config.LLMConfig) ([]string, error) {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "https://api.cohere.com"
	}
	modelsURL := strings.TrimSuffix(baseURL, "/") + "/v1/models?endpoint=embed&page_size=100"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	client, err := clientForConfig(cfg)
	if err != nil {
		return nil, err
	}

	resp, err := client.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}

	var modelsResp struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &modelsResp); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	models := make([]string, 0, len(modelsResp.Models))
	for _, m := range modelsResp.Models {
		if m.Name != "" {
			models = append(models, m.Name)
		}
	}
	return models, nil
}

type providerModelDiscoverer interface {
	Models(ctx context.Context) ([]string, error)
}

func (s *Server) discoverOpenAIProviderModels(ctx context.Context, key string, cfg config.LLMConfig, existing *service.ProviderRecord) ([]string, error) {
	if isCopilotConfig(cfg) {
		return discoverCopilotModels(ctx, cfg, copilotChatCapability)
	}
	if cfg.AuthType == "chatgpt" {
		if key == "" || s.store == nil {
			return nil, fmt.Errorf("save and authorize the ChatGPT provider before discovering models")
		}
		var err error
		if existing == nil {
			existing, err = s.providerAuthRecordByReference(ctx, key)
			if err != nil {
				return nil, err
			}
		}
		if existing == nil {
			return nil, fmt.Errorf("ChatGPT provider not found in this workspace")
		}
		if !sameChatGPTDiscoveryConfig(cfg, existing.Config) {
			return nil, fmt.Errorf("save the ChatGPT provider's connection settings before refreshing models")
		}
		provider, err := s.cachedWorkspaceProvider(existing)
		if err != nil {
			return nil, err
		}
		if discoverer, ok := provider.(providerModelDiscoverer); ok {
			return discoverer.Models(ctx)
		}
		return nil, fmt.Errorf("ChatGPT provider does not support model discovery")
	}
	return discoverOpenAIModels(ctx, cfg, s.version)
}

func sameChatGPTDiscoveryConfig(a, b config.LLMConfig) bool {
	return a.Type == b.Type && a.AuthType == b.AuthType &&
		a.BaseURL == b.BaseURL && a.Proxy == b.Proxy && a.InsecureSkipVerify == b.InsecureSkipVerify &&
		maps.Equal(a.ExtraHeaders, b.ExtraHeaders)
}

// opencodeModelsPath rewrites OpenCode Go's per-format endpoints
// (/inference/go/openai/v1, /inference/go/anthropic/v1) to the one shared
// catalog at /inference/go/v1/models; the per-format paths answer 404.
func opencodeModelsPath(u *url.URL) {
	if !strings.EqualFold(u.Hostname(), "opencode.ai") {
		return
	}
	for _, format := range []string{"/openai/v1/models", "/anthropic/v1/models"} {
		if prefix, ok := strings.CutSuffix(u.Path, format); ok && strings.HasSuffix(prefix, "/go") {
			u.Path = prefix + "/v1/models"
			return
		}
	}
}

// discoverOpenAIModels calls GET /v1/models on an OpenAI-compatible endpoint.
// It derives the models URL from the configured base_url by stripping /chat/completions.
func discoverOpenAIModels(ctx context.Context, cfg config.LLMConfig, clientVersions ...string) ([]string, error) {
	baseURL := cfg.BaseURL
	if cfg.AuthType == "chatgpt" {
		baseURL = openai.CodexResponsesURL(baseURL)
	}
	if baseURL == "" {
		if cfg.AuthType == "chatgpt" {
			baseURL = "https://chatgpt.com/backend-api/codex/responses"
		} else {
			baseURL = "https://api.openai.com/v1/chat/completions"
		}
	}

	// Parse the base URL properly to preserve query parameters.
	parsedURL, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base_url: %w", err)
	}
	if cfg.AuthType == "chatgpt" {
		return discoverChatGPTModels(ctx, cfg, parsedURL, openai.CodexClientVersion)
	}

	// Derive the models endpoint from the chat completions URL path.
	// e.g., "/v1/chat/completions" -> "/v1/models"
	// e.g., "/inference/chat/completions" -> "/inference/models"
	path := parsedURL.Path
	if idx := strings.Index(path, "/chat/completions"); idx != -1 {
		parsedURL.Path = path[:idx] + "/models"
	} else {
		// Fallback: append /models to the path
		parsedURL.Path = strings.TrimSuffix(path, "/") + "/models"
	}
	opencodeModelsPath(parsedURL)

	modelsURL := parsedURL.String()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}

	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}

	// Apply extra headers (important for GitHub).
	for k, v := range cfg.ExtraHeaders {
		req.Header.Set(k, v)
	}

	client, err := clientForConfig(cfg)
	if err != nil {
		return nil, err
	}

	resp, err := client.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}

	// Try OpenAI-compatible /v1/models response first: { "data": [{ "id": "..." }] }
	var modelsResp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &modelsResp); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	// If "data" field is present and non-empty, use it (standard OpenAI format).
	if len(modelsResp.Data) > 0 {
		models := make([]string, 0, len(modelsResp.Data))
		for _, m := range modelsResp.Data {
			if m.ID != "" {
				models = append(models, m.ID)
			}
		}
		return models, nil
	}

	// Fallback: try flat array format [{ "id": "..." }] (e.g., GitHub Models catalog).
	var flatModels []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &flatModels); err != nil {
		return nil, fmt.Errorf("parse response: unexpected format")
	}

	models := make([]string, 0, len(flatModels))
	for _, m := range flatModels {
		if m.ID != "" {
			models = append(models, m.ID)
		}
	}

	return models, nil
}

const (
	copilotChatCapability      = "chat"
	copilotEmbeddingCapability = "embeddings"
	copilotDefaultBaseURL      = "https://api.githubcopilot.com/chat/completions"
)

// isCopilotConfig reports whether a config targets the GitHub Copilot API,
// either through its auth type or through an explicitly configured Copilot
// base URL (a relay or a row saved before auth_type was selected).
func isCopilotConfig(cfg config.LLMConfig) bool {
	if cfg.AuthType == "copilot" {
		return true
	}
	if cfg.BaseURL == "" {
		return false
	}
	parsed, err := url.Parse(cfg.BaseURL)
	return err == nil && strings.Contains(parsed.Host, "githubcopilot.com")
}

// discoverCopilotModels lists the models a GitHub Copilot subscription exposes.
// The catalog is authenticated with the short-lived Copilot JWT rather than the
// stored GitHub OAuth token, so the same token exchange the provider uses runs
// first. capability selects the entries to return ("chat" or "embeddings"): the
// catalog labels every model, so unlike plain OpenAI-compatible endpoints no
// name heuristic is needed.
func discoverCopilotModels(ctx context.Context, cfg config.LLMConfig, capability string) ([]string, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("GitHub Copilot provider is not authorized; save the provider and run \"Authorize with GitHub\" first")
	}
	exchangeClient, err := openai.ProxyHTTPClient(cfg.Proxy, cfg.InsecureSkipVerify)
	if err != nil {
		return nil, fmt.Errorf("create Copilot token client: %w", err)
	}
	token, err := openai.NewCopilotTokenSource(cfg.APIKey, exchangeClient).Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("GitHub Copilot token exchange failed: %w (reauthorize the provider if its GitHub authorization was revoked)", err)
	}
	return fetchCopilotModels(ctx, cfg, token, capability)
}

// fetchCopilotModels calls GET <base>/models with an already exchanged Copilot
// token.
func fetchCopilotModels(ctx context.Context, cfg config.LLMConfig, token, capability string) ([]string, error) {
	modelsURL, err := copilotModelsURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	for key, value := range cfg.ExtraHeaders {
		req.Header.Set(key, value)
	}
	for key, value := range openai.CopilotDefaultHeaders {
		if req.Header.Get(key) == "" {
			req.Header.Set(key, value)
		}
	}
	// The catalog rejects the stored GitHub OAuth token, so our exchanged
	// credential always wins over an extra_headers Authorization value.
	req.Header.Set("Authorization", "Bearer "+token)

	client, err := clientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	resp, err := client.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub Copilot models endpoint returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}

	var catalog struct {
		Data []struct {
			ID           string `json:"id"`
			Capabilities struct {
				Type string `json:"type"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	// Copilot repeats an ID when it publishes several versions of a model, and
	// lists models whose org policy is still unaccepted. The duplicates are
	// collapsed; unaccepted models are kept, because hiding them would make a
	// model the account can enable look unavailable.
	models := make([]string, 0, len(catalog.Data))
	seen := make(map[string]bool, len(catalog.Data))
	for _, model := range catalog.Data {
		if model.ID == "" || seen[model.ID] {
			continue
		}
		if !copilotCapabilityMatches(model.Capabilities.Type, capability) {
			continue
		}
		seen[model.ID] = true
		models = append(models, model.ID)
	}

	if len(models) == 0 {
		if capability == copilotEmbeddingCapability {
			return nil, fmt.Errorf("GitHub Copilot returned no embedding models for this account")
		}
		return nil, fmt.Errorf("GitHub Copilot returned no chat models for this account. Check the Copilot subscription and reauthorize the provider")
	}
	return models, nil
}

// copilotCapabilityMatches reports whether a catalog entry belongs to the
// requested capability. An entry without a declared type counts as a chat
// model, so a catalog change cannot silently empty the list.
func copilotCapabilityMatches(modelType, capability string) bool {
	if modelType == "" {
		return capability == copilotChatCapability
	}
	return modelType == capability
}

// copilotModelsURL derives the catalog endpoint from the configured chat
// completions URL.
func copilotModelsURL(baseURL string) (string, error) {
	if baseURL == "" {
		baseURL = copilotDefaultBaseURL
	}
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid base_url: %w", err)
	}
	path := strings.TrimRight(parsed.Path, "/")
	if idx := strings.Index(path, "/chat/completions"); idx != -1 {
		path = path[:idx]
	}
	parsed.Path = path + "/models"
	// The catalog is unversioned; the chat endpoint's api-version query
	// parameter is not valid here.
	parsed.RawQuery = ""
	return parsed.String(), nil
}

func discoverChatGPTModels(ctx context.Context, cfg config.LLMConfig, parsedURL *url.URL, clientVersion string) ([]string, error) {
	if cfg.APIKey == "" {
		return nil, fmt.Errorf("ChatGPT provider is not authorized")
	}
	accountID := cfg.ExtraHeaders["ChatGPT-Account-ID"]
	if accountID == "" {
		return nil, fmt.Errorf("ChatGPT account ID is missing; authorize the provider again")
	}

	parsedURL.Path = strings.TrimSuffix(strings.TrimRight(parsedURL.Path, "/"), "/responses") + "/models"
	query := parsedURL.Query()
	query.Set("client_version", openai.NormalizeCodexClientVersion(clientVersion))
	parsedURL.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("build ChatGPT models request: %w", err)
	}
	for key, value := range cfg.ExtraHeaders {
		req.Header.Set(key, value)
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	req.Header.Set("ChatGPT-Account-ID", accountID)
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("User-Agent", "at")

	client, err := clientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	resp, err := client.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ChatGPT models request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read ChatGPT models response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ChatGPT models endpoint returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}

	var result struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("parse ChatGPT models response: %w", err)
	}
	models := make([]string, 0, len(result.Models))
	for _, model := range result.Models {
		if model.Slug != "" {
			models = append(models, model.Slug)
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("no available models were returned by Codex; check this ChatGPT account's Codex access and reconnect the provider")
	}
	return models, nil
}

// discoverAnthropicModels calls GET /v1/models on the Anthropic API.
func discoverAnthropicModels(ctx context.Context, cfg config.LLMConfig) ([]string, error) {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "https://api.anthropic.com"
	}

	parsedURL, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid Anthropic base URL: %w", err)
	}
	basePath := strings.TrimRight(parsedURL.Path, "/")
	basePath = strings.TrimSuffix(strings.TrimSuffix(basePath, "/messages"), "/v1")
	parsedURL.Path = basePath + "/v1/models"
	opencodeModelsPath(parsedURL)

	client, err := clientForConfig(cfg)
	if err != nil {
		return nil, err
	}

	allModels := []string{}
	afterID := ""
	seenPages := map[string]bool{}

	for {
		query := parsedURL.Query()
		query.Set("limit", "1000")
		if afterID != "" {
			query.Set("after_id", afterID)
		}
		parsedURL.RawQuery = query.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedURL.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("build request: %w", err)
		}

		for key, value := range cfg.ExtraHeaders {
			req.Header.Set(key, value)
		}
		if cfg.AuthType == "claude-code" && cfg.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
			req.Header.Del("x-api-key")
			req.Header.Set("anthropic-beta", "oauth-2025-04-20")
		} else if cfg.APIKey != "" {
			req.Header.Set("x-api-key", cfg.APIKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")

		resp, err := client.HTTP.Do(req)
		if err != nil {
			return nil, fmt.Errorf("request failed: %w", err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read response: %w", err)
		}

		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("upstream returned %d: %s", resp.StatusCode, truncate(string(body), 200))
		}

		var page struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("parse response: %w", err)
		}

		for _, m := range page.Data {
			if m.ID != "" {
				allModels = append(allModels, m.ID)
			}
		}

		if !page.HasMore || page.LastID == "" {
			break
		}
		if seenPages[page.LastID] {
			return nil, fmt.Errorf("model pagination from Anthropic repeated cursor %q", page.LastID)
		}
		seenPages[page.LastID] = true
		afterID = page.LastID
	}

	return allModels, nil
}

// truncate shortens a string to maxLen characters.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// clientForConfig returns an *ok.Client that routes through cfg.Proxy
// when configured, with WithDisableBaseURLCheck so full URLs can be used directly.
func clientForConfig(cfg config.LLMConfig) (*ok.Client, error) {
	clientOpts := []ok.OptionClientFn{
		ok.WithEnableBaseURLCheck(false),
		ok.WithLogger(slog.Default()),
		ok.WithDisableRetry(true),
		ok.WithEnableEnvValues(false),
	}
	if cfg.HTTPTransport != nil {
		return ok.New(append(clientOpts, ok.WithBaseTransport(cfg.HTTPTransport))...)
	}
	// Without its relay, a space provider's 127.0.0.1 would be this server.
	if cfg.DeveloperSpace != nil && cfg.DeveloperSpace.SpaceID != "" {
		return nil, fmt.Errorf("this provider runs inside a Developer Space and is only reachable through it")
	}
	if cfg.Proxy != "" {
		clientOpts = append(clientOpts, ok.WithProxy(cfg.Proxy))
	}
	if cfg.InsecureSkipVerify {
		clientOpts = append(clientOpts, ok.WithInsecureSkipVerify(true))
	}
	return ok.New(clientOpts...)
}

// geminiModel represents a model returned by the Gemini /v1beta/models endpoint.
type geminiModel struct {
	Name                       string   `json:"name"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
}

// listGeminiModels calls GET /v1beta/models on the Google Generative Language API
// and returns all models without filtering. When bearerAuth is true the API key
// is sent as an Authorization Bearer token instead of the native x-goog-api-key
// header (useful when the request goes through a gateway proxy).
func listGeminiModels(ctx context.Context, cfg config.LLMConfig, bearerAuth bool) ([]geminiModel, error) {
	baseURL := cfg.BaseURL
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com"
	}
	baseURL = gemini.NormalizeBaseURL(baseURL)

	modelsURL := baseURL + "/v1beta/models"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}

	if cfg.APIKey != "" {
		if bearerAuth {
			req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
		} else {
			req.Header.Set("x-goog-api-key", cfg.APIKey)
		}
	}

	client, err := clientForConfig(cfg)
	if err != nil {
		return nil, err
	}

	resp, err := client.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upstream returned %d: %s", resp.StatusCode, truncate(string(body), 200))
	}

	// Google's /v1beta/models returns: { "models": [{ "name": "models/gemini-2.5-flash", ... }] }
	var modelsResp struct {
		Models []geminiModel `json:"models"`
	}
	if err := json.Unmarshal(body, &modelsResp); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}

	return modelsResp.Models, nil
}

// filterGeminiModelsByMethod returns model IDs that support the given generation method.
func filterGeminiModelsByMethod(models []geminiModel, method string) []string {
	var result []string
	for _, m := range models {
		for _, supported := range m.SupportedGenerationMethods {
			if supported == method {
				id := strings.TrimPrefix(m.Name, "models/")
				if id != "" {
					result = append(result, id)
				}

				break
			}
		}
	}

	return result
}

// discoverGeminiModels calls GET /v1beta/models on the Google Generative Language API
// and returns models that support generateContent (chat).
func discoverGeminiModels(ctx context.Context, cfg config.LLMConfig) ([]string, error) {
	models, err := listGeminiModels(ctx, cfg, false)
	if err != nil {
		return nil, err
	}

	return filterGeminiModelsByMethod(models, "generateContent"), nil
}

// discoverGeminiEmbeddingModels calls GET /v1beta/models on the Google Generative Language API
// and returns models that support embedContent (embedding).
func discoverGeminiEmbeddingModels(ctx context.Context, cfg config.LLMConfig, bearerAuth bool) ([]string, error) {
	models, err := listGeminiModels(ctx, cfg, bearerAuth)
	if err != nil {
		return nil, err
	}

	return filterGeminiModelsByMethod(models, "embedContent"), nil
}
