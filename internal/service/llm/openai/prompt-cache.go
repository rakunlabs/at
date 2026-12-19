package openai

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// promptCacheRouting says how an OpenAI-compatible host accepts a cache
// routing key. Hosts route a conversation to the server holding its cached
// prefix only when told which conversation a request belongs to; without it
// consecutive turns land on cold servers and are billed uncached.
type promptCacheRouting int

const (
	promptCacheNone   promptCacheRouting = iota
	promptCacheBody                      // prompt_cache_key in the request body
	promptCacheHeader                    // x-grok-conv-id header
)

// Only hosts documented to accept the key get one. Strict OpenAI-compatible
// servers reject unknown fields with 400/422 (Groq, Cerebras, NVIDIA NIM,
// Azure AI Foundry all refuse prompt_cache_key), so this is an allowlist.
func promptCacheRoutingFor(baseURL string) promptCacheRouting {
	u, err := url.Parse(baseURL)
	if err != nil {
		return promptCacheNone
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.openai.com", "api.mistral.ai", "inference.do-ai.run":
		return promptCacheBody
	case "api.x.ai":
		// xAI's Chat Completions takes the key as a header; the body field is
		// documented only for its Responses API.
		return promptCacheHeader
	default:
		return promptCacheNone
	}
}

// applyPromptCacheKey adds the conversation identity as a cache routing key
// for hosts that accept one. An explicit prompt_cache_key (extra_body) wins.
// force true sends the body key to any host, false never sends one, nil uses
// the host allowlist.
func applyPromptCacheKey(ctx context.Context, baseURL string, force *bool, reqBody map[string]any, header http.Header) {
	applyPromptCacheKeyValue(ctx, baseURL, force, "", reqBody, header)
}

// applyRequestIdentity applies the caller's prompt_cache_key (falling back to
// the conversation identity) and safety_identifier. Both are OpenAI fields
// that strict OpenAI-compatible servers refuse, so they follow the same host
// rules as the derived cache key rather than being sent everywhere.
func (p *Provider) applyRequestIdentity(ctx context.Context, opts *service.ChatOptions, reqBody map[string]any, header http.Header) {
	explicit := ""
	if opts != nil {
		explicit = opts.PromptCacheKey
	}
	applyPromptCacheKeyValue(ctx, p.BaseURL, p.compat.PromptCacheKey, explicit, reqBody, header)
	if opts != nil && opts.SafetyIdentifier != "" && isOpenAIHost(p.BaseURL) {
		if _, set := reqBody["safety_identifier"]; !set {
			reqBody["safety_identifier"] = opts.SafetyIdentifier
		}
	}
}

func isOpenAIHost(baseURL string) bool {
	u, err := url.Parse(baseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}

func applyPromptCacheKeyValue(ctx context.Context, baseURL string, force *bool, explicit string, reqBody map[string]any, header http.Header) {
	routing := promptCacheRoutingFor(baseURL)
	if force != nil {
		if !*force {
			return
		}
		if routing == promptCacheNone {
			routing = promptCacheBody
		}
	}
	if routing == promptCacheNone {
		return
	}
	if key, _ := reqBody["prompt_cache_key"].(string); key != "" {
		return
	}
	key := explicit
	if key == "" {
		key = service.UpstreamSessionFromContext(ctx)
	}
	if key == "" {
		return
	}
	switch routing {
	case promptCacheBody:
		reqBody["prompt_cache_key"] = key
	case promptCacheHeader:
		if header.Get("x-grok-conv-id") == "" {
			header.Set("x-grok-conv-id", key)
		}
	}
}
