package copilot

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// retryBodyLimit bounds the body kept for one retry after a rejected token.
const retryBodyLimit = 32 << 20

// Transport authenticates requests to the Copilot API. It replaces any
// Authorization or x-api-key header (the Messages route would send x-api-key),
// adds the editor headers, sends requests aimed at the public host to the
// account's own API host, and marks agent follow-ups and image requests the
// way GitHub's clients do.
type Transport struct {
	Auth *Auth
	// Base performs the request; nil uses http.DefaultTransport.
	Base http.RoundTripper
	// Headers override DefaultHeaders (the provider's extra_headers).
	Headers map[string]string
	// FollowAccountHost sends requests for api.githubcopilot.com to the
	// account's host (individual, business, enterprise).
	FollowAccountHost bool
}

func (t *Transport) base() http.RoundTripper {
	if t.Base != nil {
		return t.Base
	}
	return http.DefaultTransport
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	out := req.Clone(ctx)
	body := readBody(out, retryBodyLimit)

	if t.FollowAccountHost && strings.EqualFold(out.URL.Host, "api.githubcopilot.com") {
		if endpoint := t.Auth.Endpoint(ctx); endpoint != "" {
			if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
				out.URL.Scheme, out.URL.Host, out.Host = u.Scheme, u.Host, u.Host
			}
		}
	}
	for key, value := range DefaultHeaders {
		if out.Header.Get(key) == "" {
			out.Header.Set(key, value)
		}
	}
	for key, value := range t.Headers {
		// The request's own content negotiation wins: an Accept saved by the
		// old preset (application/vnd.github+json) would break SSE streams.
		if isNegotiationHeader(key) && out.Header.Get(key) != "" {
			continue
		}
		out.Header.Set(key, value)
	}
	agent, vision := requestMetadata(out.URL.Path, body)
	if out.Header.Get("X-Initiator") == "" {
		if agent {
			out.Header.Set("X-Initiator", "agent")
		} else {
			out.Header.Set("X-Initiator", "user")
		}
	}
	if vision {
		out.Header.Set("Copilot-Vision-Request", "true")
	}
	if session := service.UpstreamSessionFromContext(ctx); session != "" && out.Header.Get("X-Interaction-Id") == "" {
		out.Header.Set("X-Interaction-Id", session)
	}

	send := func() (*http.Response, error) {
		token, err := t.Auth.Token(ctx)
		if err != nil {
			return nil, err
		}
		out.Header.Del("X-Api-Key")
		out.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			out.Body = io.NopCloser(bytes.NewReader(body))
		}
		return t.base().RoundTrip(out)
	}
	resp, err := send()
	if err != nil || resp.StatusCode != http.StatusUnauthorized || (body == nil && out.Body != nil && out.Body != http.NoBody) {
		return resp, err
	}
	// An exchanged Copilot token can be revoked before it expires.
	_ = resp.Body.Close()
	t.Auth.Invalidate()
	return send()
}

// requestMetadata reports whether a request continues an agent turn (its
// last message is not a person's) and whether it carries images. GitHub bills
// premium requests by the first; images need the vision header.
func requestMetadata(path string, body []byte) (agent, vision bool) {
	if len(body) == 0 {
		return false, false
	}
	var parsed struct {
		Input    []map[string]any `json:"input"`
		Messages []map[string]any `json:"messages"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return false, false
	}
	switch {
	case len(parsed.Input) > 0:
		last := parsed.Input[len(parsed.Input)-1]
		agent = last["role"] != "user"
		for _, item := range parsed.Input {
			if hasPart(item["content"], "input_image") || hasPart(item["output"], "input_image") {
				vision = true
				break
			}
		}
	case len(parsed.Messages) > 0:
		last := parsed.Messages[len(parsed.Messages)-1]
		if strings.HasSuffix(path, "/messages") {
			agent = last["role"] != "user" || !hasNonToolResult(last["content"])
			for _, m := range parsed.Messages {
				if hasPart(m["content"], "image") || hasNestedToolImage(m["content"]) {
					vision = true
					break
				}
			}
		} else {
			agent = last["role"] != "user"
			if len(parsed.Messages) > 1 && parsed.Messages[len(parsed.Messages)-2]["role"] == "tool" {
				agent = true
			}
			for _, m := range parsed.Messages {
				if hasPart(m["content"], "image_url") {
					vision = true
					break
				}
			}
		}
	}
	return agent, vision
}

func hasPart(content any, kind string) bool {
	parts, _ := content.([]any)
	for _, part := range parts {
		if p, ok := part.(map[string]any); ok && p["type"] == kind {
			return true
		}
	}
	return false
}

func hasNonToolResult(content any) bool {
	if _, ok := content.(string); ok {
		return true
	}
	parts, _ := content.([]any)
	for _, part := range parts {
		if p, ok := part.(map[string]any); ok && p["type"] != "tool_result" {
			return true
		}
	}
	return false
}

func hasNestedToolImage(content any) bool {
	parts, _ := content.([]any)
	for _, part := range parts {
		if p, ok := part.(map[string]any); ok && p["type"] == "tool_result" && hasPart(p["content"], "image") {
			return true
		}
	}
	return false
}

func isNegotiationHeader(key string) bool {
	return strings.EqualFold(key, "Accept") || strings.EqualFold(key, "Content-Type")
}
