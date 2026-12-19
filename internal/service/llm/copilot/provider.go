package copilot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/gateway/wire"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/antropic"
	"github.com/rakunlabs/at/internal/service/llm/openai"
	"github.com/rakunlabs/at/internal/service/ratelimit"
)

// catalogTTL is how long the model catalog routes requests before a reload.
const catalogTTL = 30 * time.Minute

// Config builds a Provider.
type Config struct {
	// GitHubToken is the stored credential: an OAuth token from the device
	// flow or a fine-grained personal access token.
	GitHubToken string
	Model       string
	// BaseURL is the configured chat URL or API root; empty uses the public
	// API and follows the account's own host.
	BaseURL            string
	Proxy              string
	InsecureSkipVerify bool
	// ExtraHeaders override the editor headers.
	ExtraHeaders       map[string]string
	Limiter            *ratelimit.Limiter
	EmbeddingMaxInputs int
}

// Provider routes each model to the Copilot API that serves it: Claude to the
// Anthropic Messages endpoint, models listed for /responses (GPT-5 and later,
// Codex) to the Responses API, the rest to Chat Completions.
type Provider struct {
	Model string

	root      string
	auth      *Auth
	http      *http.Client
	catalog   *Catalog
	openai    *openai.Provider
	anthropic *antropic.Provider
}

// New creates a Copilot provider.
func New(cfg Config) (*Provider, error) {
	if strings.TrimSpace(cfg.GitHubToken) == "" {
		return nil, fmt.Errorf("openai provider with auth_type=copilot requires an api_key (authorize via device flow)")
	}
	root, follow, err := APIRoot(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	exchange, err := openai.ProxyHTTPClient(cfg.Proxy, cfg.InsecureSkipVerify)
	if err != nil {
		return nil, fmt.Errorf("create proxy client for GitHub Copilot: %w", err)
	}
	var base http.RoundTripper
	if exchange != nil {
		base = exchange.Transport
	}
	auth := NewAuth(cfg.GitHubToken, exchange)
	transport := &Transport{Auth: auth, Base: base, Headers: cfg.ExtraHeaders, FollowAccountHost: follow}
	client := &http.Client{Transport: transport}

	p := &Provider{Model: cfg.Model, root: root, auth: auth, http: client}
	p.catalog = NewCatalog(func(ctx context.Context) ([]Model, error) {
		return FetchModels(ctx, client, root)
	}, catalogTTL)

	openaiOpts := []openai.Option{
		openai.WithTransport(transport),
		openai.WithEmbeddingMaxInputs(cfg.EmbeddingMaxInputs),
		openai.WithResponsesRoute(func(ctx context.Context, model string) bool {
			return p.catalog.Route(ctx, model) == EndpointResponses
		}),
		// Copilot does not take a prompt_cache_key; it routes by X-Interaction-Id.
		openai.WithCompatibility(openai.Compatibility{PromptCacheKey: boolPtr(false)}),
	}
	if cfg.Limiter != nil {
		openaiOpts = append(openaiOpts, openai.WithRateLimiter(cfg.Limiter))
	}
	p.openai, err = openai.New("", cfg.Model, root+"/chat/completions", "", false, nil, openaiOpts...)
	if err != nil {
		return nil, err
	}

	anthropicOpts := []antropic.Option{antropic.WithTransport(transport), antropic.WithoutNativeWebSearch(), antropic.WithoutNativeStructuredOutputs()}
	if cfg.Limiter != nil {
		anthropicOpts = append(anthropicOpts, antropic.WithRateLimiter(cfg.Limiter))
	}
	p.anthropic, err = antropic.New("", cfg.Model, root, "", false, anthropicOpts...)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func boolPtr(v bool) *bool { return &v }

// APIRoot derives the API root from a configured URL. follow reports whether
// requests may move to the account's own host: only for the public default,
// never for a relay or a host the operator typed.
func APIRoot(baseURL string) (root string, follow bool, err error) {
	raw := strings.TrimSpace(baseURL)
	if raw == "" {
		return DefaultAPIURL, true, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false, fmt.Errorf("invalid GitHub Copilot base_url %q", baseURL)
	}
	// The old preset carried ?api-version=…; the version now travels as
	// X-GitHub-Api-Version, and endpoint paths are chosen per model.
	u.RawQuery, u.Fragment = "", ""
	path := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/chat/completions", "/responses", "/v1/messages", "/models"} {
		if strings.HasSuffix(path, suffix) {
			path = strings.TrimSuffix(path, suffix)
			break
		}
	}
	u.Path = path
	root = strings.TrimRight(u.String(), "/")
	return root, strings.EqualFold(root, DefaultAPIURL), nil
}

// Endpoint reports the API serving model, for tests and diagnostics.
func (p *Provider) Endpoint(ctx context.Context, model string) Endpoint {
	if model == "" {
		model = p.Model
	}
	return p.catalog.Route(ctx, model)
}

// Chat implements service.LLMProvider.
func (p *Provider) Chat(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (*service.LLMResponse, error) {
	if model == "" {
		model = p.Model
	}
	if p.catalog.Route(ctx, model) == EndpointMessages {
		return p.anthropic.Chat(ctx, model, anthropicMessages(messages), tools, p.messagesOptions(ctx, model, opts))
	}
	return p.openai.Chat(ctx, model, messages, tools, opts)
}

// ChatStream implements service.LLMStreamProvider.
func (p *Provider) ChatStream(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (<-chan service.StreamChunk, http.Header, error) {
	if model == "" {
		model = p.Model
	}
	if p.catalog.Route(ctx, model) == EndpointMessages {
		return p.anthropic.ChatStream(ctx, model, anthropicMessages(messages), tools, p.messagesOptions(ctx, model, opts))
	}
	return p.openai.ChatStream(ctx, model, messages, tools, opts)
}

// messagesOptions caps the Messages route's output allowance at the model's
// published limit. The Anthropic adapter must send max_tokens and defaults to
// 32000, which Copilot rejects for a model with a lower limit. An explicit
// caller limit is left alone.
func (p *Provider) messagesOptions(ctx context.Context, model string, opts *service.ChatOptions) *service.ChatOptions {
	if opts != nil && (opts.MaxTokens != nil || opts.MaxCompletionTokens != nil) {
		return opts
	}
	entry, ok := p.catalog.Lookup(ctx, model)
	limit := entry.Capabilities.Limits.MaxOutputTokens
	if !ok || limit <= 0 || limit >= antropic.DefaultMaxTokens {
		return opts
	}
	capped := service.ChatOptions{}
	if opts != nil {
		capped = *opts
	}
	capped.MaxTokens = &limit
	return &capped
}

// Proxy forwards a native request (for example /v1/messages or /responses)
// with Copilot authentication.
func (p *Provider) Proxy(w http.ResponseWriter, r *http.Request, path string) error {
	return p.openai.Proxy(w, r, path)
}

// CreateEmbedding implements service.EmbeddingProvider.
func (p *Provider) CreateEmbedding(ctx context.Context, req service.EmbeddingRequest) (*service.EmbeddingResponse, error) {
	return p.openai.CreateEmbedding(ctx, req)
}

// Models lists the models of a capability ("chat" or "embeddings") the
// account can use, sorted. Disabled models are left out; models awaiting
// policy acceptance are kept, since they can be enabled in GitHub.
func (p *Provider) Models(ctx context.Context, kind string) ([]string, error) {
	return ListModels(ctx, p.http, p.root, kind)
}

// ListModels reads the catalog through an authenticated client.
func ListModels(ctx context.Context, client *http.Client, root, kind string) ([]string, error) {
	models, err := FetchModels(ctx, client, root)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, m := range models {
		if seen[m.ID] || m.Disabled() || m.Kind() != kind {
			continue
		}
		seen[m.ID] = true
		out = append(out, m.ID)
	}
	sort.Strings(out)
	return out, nil
}

// Discover lists models for a stored credential without building a provider.
func Discover(ctx context.Context, cfg Config, kind string) ([]string, error) {
	p, err := New(cfg)
	if err != nil {
		return nil, err
	}
	if user, err := p.auth.User(ctx); err == nil {
		if msg := user.EntitlementError(); msg != "" {
			return nil, fmt.Errorf("GitHub Copilot: %s", msg)
		}
	}
	return p.Models(ctx, kind)
}

// anthropicMessages converts gateway messages, which arrive in the OpenAI wire
// shape, into Anthropic content blocks for the Messages route. Consecutive
// wire messages are translated together, so parallel tool results land in one
// user message as Anthropic requires. Messages that already carry blocks or
// text pass through.
func anthropicMessages(messages []service.Message) []service.Message {
	out := make([]service.Message, 0, len(messages))
	var run []wire.OpenAIMessage
	flush := func() {
		if len(run) == 0 {
			return
		}
		system, translated := wire.TranslateOpenAIToAnthropic(run)
		if system != "" {
			out = append(out, service.Message{Role: "system", Content: system})
		}
		out = append(out, translated...)
		run = nil
	}
	for _, m := range messages {
		raw, ok := m.Content.(map[string]any)
		if !ok {
			flush()
			out = append(out, m)
			continue
		}
		data, err := json.Marshal(raw)
		if err != nil {
			continue
		}
		var msg wire.OpenAIMessage
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		if msg.Role == "" {
			msg.Role = m.Role
		}
		run = append(run, msg)
	}
	flush()
	return out
}

var (
	_ service.LLMProvider       = (*Provider)(nil)
	_ service.LLMStreamProvider = (*Provider)(nil)
	_ service.EmbeddingProvider = (*Provider)(nil)
)
