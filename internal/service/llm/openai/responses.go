package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/common"
)

// Wire APIs an OpenAI-compatible provider can speak for chat.
const (
	// WireAPIAuto uses Chat Completions, except for models a known host
	// serves only through the Responses API.
	WireAPIAuto = ""
	// WireAPIChat always uses /chat/completions.
	WireAPIChat = "chat"
	// WireAPIResponses always uses /responses.
	WireAPIResponses = "responses"
)

// ResponsesRoute decides per model whether a request goes to /responses.
type ResponsesRoute func(ctx context.Context, model string) bool

// WithResponsesRoute replaces the built-in wire API choice; GitHub Copilot
// routes by the endpoints its model catalog lists.
func WithResponsesRoute(route ResponsesRoute) Option {
	return func(p *Provider) {
		p.responsesRoute = route
	}
}

var openAIResponsesLabel = responsesLabel{name: "OpenAI Responses", provider: "openai"}

// usesResponsesFor reports whether a request is sent to the Responses API. On
// api.openai.com, GPT-5.6 and GPT-6 models refuse function tools on
// /chat/completions unless the reasoning effort is "none" (GPT-6 Astra, 6.1
// Sol and 6.2 not even then), so the automatic route also sends such requests
// to /responses, where tools and reasoning combine.
func (p *Provider) usesResponsesFor(ctx context.Context, model string, tools []service.Tool, opts *service.ChatOptions) bool {
	if p.responsesRoute != nil {
		return p.responsesRoute(ctx, model)
	}
	switch p.compat.WireAPI {
	case WireAPIResponses:
		return true
	case WireAPIChat:
		return false
	}
	if openAIResponsesOnlyModel(p.BaseURL, model) {
		return true
	}
	if len(tools) == 0 || !isOpenAIHost(p.BaseURL) {
		return false
	}
	effort := ""
	if opts != nil {
		effort = opts.ReasoningEffort
	}
	return ChatToolsNeedResponses(model, effort)
}

// ChatToolsNeedResponses reports whether OpenAI refuses function tools for
// this model and effort on /chat/completions (HTTP 400 "Function tools with
// reasoning_effort are not supported … use /v1/responses"). From GPT-5.6 on,
// tools work there only with reasoning_effort "none"; an omitted effort is
// refused on GPT-6, and GPT-6 Astra, 6.1 Sol and 6.2+ have no "none" at all.
func ChatToolsNeedResponses(model, effort string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	m := gptVersionRe.FindStringSubmatch(id)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	switch {
	case major < 5 || (major == 5 && minor < 6) || strings.Contains(id, "-chat"):
		return false
	case major == 5:
		// GPT-5.6 still reasons and calls tools when the effort is omitted.
		return effort != "" && effort != "none"
	default:
		return effort != "none"
	}
}

var gptVersionRe = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?`)

// openAIResponsesOnlyModel reports the models api.openai.com serves only
// through /responses; /chat/completions answers them with a 400. Other hosts
// are never guessed at: their catalogs differ, so they opt in through the
// wire API setting.
func openAIResponsesOnlyModel(baseURL, model string) bool {
	u, err := url.Parse(baseURL)
	if err != nil || !strings.EqualFold(u.Hostname(), "api.openai.com") {
		return false
	}
	return ResponsesOnlyModelName(model)
}

// ResponsesOnlyModelName reports model names OpenAI publishes for the
// Responses API only: Codex models, the pro tiers, deep research and computer
// use.
func ResponsesOnlyModelName(model string) bool {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	switch {
	case strings.Contains(id, "codex"),
		strings.Contains(id, "deep-research"),
		strings.Contains(id, "computer-use"):
		return true
	}
	for _, part := range strings.Split(id, "-") {
		if part == "pro" && (strings.HasPrefix(id, "gpt-") || strings.HasPrefix(id, "o1") || strings.HasPrefix(id, "o3")) {
			return true
		}
	}
	return false
}

// responsesURL is the Responses endpoint next to the configured chat one.
func (p *Provider) responsesURL() string {
	return p.apiURL("/responses")
}

// chatResponses collects a streamed Responses call into one response.
func (p *Provider) chatResponses(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (*service.LLMResponse, error) {
	stream, headers, err := p.chatStreamResponses(ctx, model, messages, tools, opts)
	if err != nil {
		return nil, err
	}
	return collectResponsesStream(stream, headers, openAIResponsesLabel)
}

// chatStreamResponses sends one request to the Responses API. The request is
// stateless (store: false); the whole conversation travels every time.
func (p *Provider) chatStreamResponses(ctx context.Context, model string, messages []service.Message, tools []service.Tool, opts *service.ChatOptions) (<-chan service.StreamChunk, http.Header, error) {
	release, err := p.limiter.Acquire(ctx, common.EstimateInputTokens("", messages, tools))
	if err != nil {
		return nil, nil, err
	}
	releaseOnce := sync.OnceFunc(release)

	request := buildResponsesRequest(model, messages, tools, opts, responsesStyleAPI)
	header := http.Header{}
	p.applyRequestIdentity(ctx, opts, request, header)
	body, err := json.Marshal(request)
	if err != nil {
		releaseOnce()
		return nil, nil, fmt.Errorf("marshal Responses request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.responsesURL(), bytes.NewReader(body))
	if err != nil {
		releaseOnce()
		return nil, nil, err
	}
	for key, values := range header {
		req.Header[key] = values
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if p.tokenSource != nil {
		token, err := p.tokenSource.Token(ctx)
		if err != nil {
			releaseOnce()
			return nil, nil, fmt.Errorf("failed to get auth token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := p.client.HTTP.Do(req)
	if err != nil {
		releaseOnce()
		return nil, nil, fmt.Errorf("responses request failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close() //nolint:errcheck
		defer releaseOnce()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, nil, responsesHTTPError(resp, respBody, openAIResponsesLabel)
	}

	ch := make(chan service.StreamChunk, 64)
	go readResponsesStream(resp, ch, releaseOnce, openAIResponsesLabel)
	return common.StreamWithContext(ctx, ch, resp.Body), resp.Header, nil
}

// collectResponsesStream turns a Responses stream into one response.
func collectResponsesStream(stream <-chan service.StreamChunk, headers http.Header, label responsesLabel) (*service.LLMResponse, error) {
	response := &service.LLMResponse{Header: headers}
	for chunk := range stream {
		if chunk.Error != nil {
			return nil, chunk.Error
		}
		response.Content += chunk.Content
		response.ReasoningContent += chunk.ReasoningContent
		response.ToolCalls = append(response.ToolCalls, chunk.ToolCalls...)
		if chunk.Usage != nil {
			response.Usage = *chunk.Usage
		}
		if chunk.FinishReason != "" {
			response.FinishReason = chunk.FinishReason
		}
	}
	if response.FinishReason == "" {
		return nil, fmt.Errorf("stream from %s closed without response.completed", label.name)
	}
	response.Finished = response.FinishReason != "tool_calls"
	return response, nil
}
