package copilot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Endpoint is the Copilot API that serves a model.
type Endpoint string

const (
	EndpointChat      Endpoint = "chat"      // /chat/completions
	EndpointResponses Endpoint = "responses" // /responses
	EndpointMessages  Endpoint = "messages"  // /v1/messages (Anthropic)
)

// Model is one entry of GET /models.
type Model struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Version            string   `json:"version"`
	ModelPickerEnabled bool     `json:"model_picker_enabled"`
	SupportedEndpoints []string `json:"supported_endpoints"`
	Policy             *struct {
		State string `json:"state"`
	} `json:"policy"`
	Capabilities struct {
		Type   string `json:"type"`
		Family string `json:"family"`
		Limits struct {
			MaxContextWindowTokens int `json:"max_context_window_tokens"`
			MaxOutputTokens        int `json:"max_output_tokens"`
			MaxPromptTokens        int `json:"max_prompt_tokens"`
		} `json:"limits"`
		Supports struct {
			ToolCalls       *bool    `json:"tool_calls"`
			Vision          *bool    `json:"vision"`
			ReasoningEffort []string `json:"reasoning_effort"`
		} `json:"supports"`
	} `json:"capabilities"`
}

// Disabled reports a model the account's policy turned off. Models whose
// policy is merely unaccepted stay listed: they can be enabled in GitHub.
func (m Model) Disabled() bool {
	return m.Policy != nil && m.Policy.State == "disabled"
}

// Kind is the catalog's capability type; an entry without one is a chat
// model, so a catalog change cannot silently empty the chat list.
func (m Model) Kind() string {
	if m.Capabilities.Type == "" {
		return "chat"
	}
	return m.Capabilities.Type
}

// Endpoint picks the API for the model. The catalog's list is authoritative:
// Messages first (native Claude features), then Responses (models such as
// gpt-5.6-luna answer 400 on /chat/completions, and some list both yet only
// work on /responses), then Chat Completions.
func (m Model) Endpoint() Endpoint {
	if endpoint, ok := advertisedEndpoint(m.SupportedEndpoints); ok {
		return endpoint
	}
	return FallbackEndpoint(m.ID)
}

func advertisedEndpoint(supported []string) (Endpoint, bool) {
	has := func(want string) bool {
		for _, s := range supported {
			if strings.TrimRight(s, "/") == want {
				return true
			}
		}
		return false
	}
	switch {
	case has("/v1/messages"):
		return EndpointMessages, true
	case has("/responses"):
		return EndpointResponses, true
	case has("/chat/completions"):
		return EndpointChat, true
	}
	return "", false
}

var gptMajorRe = regexp.MustCompile(`^gpt-(\d+)`)

// FallbackEndpoint routes a model the catalog does not describe: Claude on
// Messages, GPT-5 and later (except GPT-5 mini), Codex, Grok and MAI Code on
// Responses, everything else (Gemini, older GPTs) on Chat Completions.
func FallbackEndpoint(model string) Endpoint {
	id := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(id, "claude-"):
		return EndpointMessages
	case strings.Contains(id, "codex"), strings.HasPrefix(id, "grok-"), strings.HasPrefix(id, "mai-code-"):
		return EndpointResponses
	}
	if m := gptMajorRe.FindStringSubmatch(id); m != nil {
		major, _ := strconv.Atoi(m[1])
		if major >= 5 && !strings.HasPrefix(id, "gpt-5-mini") {
			return EndpointResponses
		}
	}
	return EndpointChat
}

// FetchModels reads GET <root>/models through client, which must authenticate
// (Transport does).
func FetchModels(ctx context.Context, client *http.Client, root string) ([]Model, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(root, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GitHub Copilot models request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("read GitHub Copilot models: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub Copilot models endpoint returned %d: %s", resp.StatusCode, clip(string(body), 200))
	}
	var catalog struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil {
		return nil, fmt.Errorf("parse GitHub Copilot models: %w", err)
	}
	// One entry the client cannot read must not lose the whole list.
	models := make([]Model, 0, len(catalog.Data))
	for _, raw := range catalog.Data {
		var model Model
		if json.Unmarshal(raw, &model) == nil && model.ID != "" {
			models = append(models, model)
		}
	}
	return models, nil
}

// Catalog caches the model list for routing.
type Catalog struct {
	fetch func(ctx context.Context) ([]Model, error)
	ttl   time.Duration

	mu      sync.Mutex
	loading chan struct{}
	models  map[string]Model
	at      time.Time
	failed  time.Time
}

// NewCatalog caches fetch for ttl; a failed fetch is retried after a minute.
func NewCatalog(fetch func(ctx context.Context) ([]Model, error), ttl time.Duration) *Catalog {
	return &Catalog{fetch: fetch, ttl: ttl}
}

// Lookup returns the catalog entry for model, loading the catalog when stale.
// A failed load is not an error: routing falls back to the model name.
func (c *Catalog) Lookup(ctx context.Context, model string) (Model, bool) {
	models := c.load(ctx)
	m, ok := models[model]
	return m, ok
}

// Route returns the endpoint serving model.
func (c *Catalog) Route(ctx context.Context, model string) Endpoint {
	if m, ok := c.Lookup(ctx, model); ok {
		return m.Endpoint()
	}
	return FallbackEndpoint(model)
}

func (c *Catalog) load(ctx context.Context) map[string]Model {
	for {
		c.mu.Lock()
		now := time.Now()
		if c.models != nil && now.Sub(c.at) < c.ttl {
			models := c.models
			c.mu.Unlock()
			return models
		}
		if now.Sub(c.failed) < time.Minute {
			models := c.models
			c.mu.Unlock()
			return models
		}
		if c.loading != nil {
			wait := c.loading
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil
			}
		}
		c.loading = make(chan struct{})
		c.mu.Unlock()

		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		list, err := c.fetch(fetchCtx)
		cancel()

		c.mu.Lock()
		if err == nil {
			models := make(map[string]Model, len(list))
			for _, m := range list {
				if _, seen := models[m.ID]; !seen {
					models[m.ID] = m
				}
			}
			c.models, c.at = models, time.Now()
		} else {
			c.failed = time.Now()
		}
		close(c.loading)
		c.loading = nil
		models := c.models
		c.mu.Unlock()
		return models
	}
}
