// Package copilot adapts GitHub Copilot's model API: authentication, the
// account's API host, its model catalog and per-model endpoint routing.
package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultAPIURL serves Copilot when the account reports no host of its own.
	DefaultAPIURL = "https://api.githubcopilot.com"
	// DefaultChatURL is the chat endpoint stored by the Providers preset.
	DefaultChatURL = DefaultAPIURL + "/chat/completions"

	githubAPIURL  = "https://api.github.com"
	tokenPath     = "/copilot_internal/v2/token"
	userPath      = "/copilot_internal/user"
	userAPIVer    = "2025-04-01"
	expiryBuffer  = 5 * time.Minute
	endpointTTL   = time.Hour
	endpointRetry = 5 * time.Minute
	directModeTTL = time.Hour
)

// APIVersion is sent as X-GitHub-Api-Version on Copilot API calls, matching
// GitHub's current clients.
const APIVersion = "2026-08-01"

// DefaultHeaders identify AT as an editor integration; the Copilot API
// rejects requests without them. Configured extra headers override them.
var DefaultHeaders = map[string]string{
	"Editor-Version":         "vscode/1.151.0",
	"Editor-Plugin-Version":  "copilot-chat/0.48.1",
	"User-Agent":             "GithubCopilot/1.0",
	"Copilot-Integration-Id": "vscode-chat",
	"X-GitHub-Api-Version":   APIVersion,
	"Openai-Intent":          "conversation-edits",
}

// Auth turns a stored GitHub credential into Copilot API credentials.
//
// GitHub's Copilot API takes two kinds of bearer token. The editor flow
// exchanges a GitHub OAuth token for a short-lived Copilot token at
// api.github.com/copilot_internal/v2/token, which also names the account's
// API host. That endpoint answers 404 for some Business/Enterprise seats and
// does not exist on GitHub Enterprise data-residency hosts, where (as for
// fine-grained personal access tokens with the Copilot Requests permission)
// the GitHub token itself is the API credential. Auth tries the exchange and
// falls back to the GitHub token when GitHub refuses it, reading the host from
// copilot_internal/user instead.
type Auth struct {
	githubToken string
	client      *http.Client
	githubAPI   string

	mu          sync.Mutex
	token       string
	expires     time.Time
	endpoint    string
	endpointAt  time.Time
	lookupAt    time.Time
	directUntil time.Time
}

// NewAuth creates an Auth for a stored GitHub token. client carries the
// provider's proxy and TLS settings; nil uses http.DefaultClient.
func NewAuth(githubToken string, client *http.Client) *Auth {
	if client == nil {
		client = http.DefaultClient
	}
	return &Auth{githubToken: strings.TrimSpace(githubToken), client: client, githubAPI: githubAPIURL}
}

// direct reports tokens that are themselves Copilot API credentials.
func direct(token string) bool {
	return strings.HasPrefix(token, "github_pat_")
}

// Token returns the bearer token for a Copilot API request.
func (a *Auth) Token(ctx context.Context) (string, error) {
	if a.githubToken == "" {
		return "", errors.New("GitHub Copilot provider is not authorized; run \"Authorize with GitHub\" first")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if direct(a.githubToken) || now.Before(a.directUntil) {
		return a.githubToken, nil
	}
	if a.token != "" && now.Before(a.expires.Add(-expiryBuffer)) {
		return a.token, nil
	}
	token, expires, endpoint, err := a.exchange(ctx)
	if err != nil {
		var refused *exchangeRefusedError
		if errors.As(err, &refused) {
			a.directUntil = now.Add(directModeTTL)
			a.token = ""
			return a.githubToken, nil
		}
		return "", err
	}
	a.token, a.expires = token, expires
	if endpoint != "" {
		a.endpoint, a.endpointAt = endpoint, now
	}
	return token, nil
}

// Invalidate drops a cached Copilot token after the API rejected it.
func (a *Auth) Invalidate() {
	a.mu.Lock()
	a.token = ""
	a.mu.Unlock()
}

// Endpoint returns the account's Copilot API host, or "" when unknown. A
// failed lookup is not repeated for endpointRetry, so an account whose host
// cannot be read does not pay a lookup on every request.
func (a *Auth) Endpoint(ctx context.Context) string {
	if endpoint, ok := a.cachedEndpoint(); ok {
		return endpoint
	}
	// The exchange reports the host as a side effect.
	if _, err := a.Token(ctx); err == nil {
		if endpoint, ok := a.cachedEndpoint(); ok {
			return endpoint
		}
	}
	a.mu.Lock()
	stale := a.endpoint
	if time.Since(a.lookupAt) < endpointRetry {
		a.mu.Unlock()
		return stale
	}
	a.lookupAt = time.Now()
	a.mu.Unlock()

	user, err := a.User(ctx)
	if err != nil || user.Endpoints.API == "" {
		return stale
	}
	a.mu.Lock()
	a.endpoint, a.endpointAt = user.Endpoints.API, time.Now()
	a.mu.Unlock()
	return user.Endpoints.API
}

func (a *Auth) cachedEndpoint() (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.endpoint, a.endpoint != "" && time.Since(a.endpointAt) < endpointTTL
}

type exchangeRefusedError struct{ status int }

func (e *exchangeRefusedError) Error() string {
	return fmt.Sprintf("copilot token exchange refused with %d", e.status)
}

type tokenResponse struct {
	Token     string `json:"token"`
	ExpiresAt int64  `json:"expires_at"`
	Endpoints struct {
		API string `json:"api"`
	} `json:"endpoints"`
}

func (a *Auth) exchange(ctx context.Context) (token string, expires time.Time, endpoint string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.githubAPI+tokenPath, nil)
	if err != nil {
		return "", time.Time{}, "", err
	}
	req.Header.Set("Authorization", "token "+a.githubToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", DefaultHeaders["User-Agent"])
	resp, err := a.client.Do(req)
	if err != nil {
		return "", time.Time{}, "", fmt.Errorf("copilot token exchange failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", time.Time{}, "", fmt.Errorf("read Copilot token response: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusForbidden:
		return "", time.Time{}, "", &exchangeRefusedError{status: resp.StatusCode}
	case http.StatusUnauthorized:
		return "", time.Time{}, "", fmt.Errorf("GitHub rejected the stored token (401); authorize the provider again")
	default:
		return "", time.Time{}, "", fmt.Errorf("copilot token exchange returned %d: %s", resp.StatusCode, clip(string(body), 300))
	}
	var parsed tokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", time.Time{}, "", fmt.Errorf("parse Copilot token response: %w", err)
	}
	if parsed.Token == "" {
		return "", time.Time{}, "", errors.New("copilot token exchange returned an empty token")
	}
	return parsed.Token, time.Unix(parsed.ExpiresAt, 0), cleanEndpoint(parsed.Endpoints.API), nil
}

// User is the account description GitHub's Copilot clients read.
type User struct {
	ChatEnabled         *bool  `json:"chat_enabled"`
	CanSignupForLimited bool   `json:"can_signup_for_limited"`
	Plan                string `json:"copilot_plan"`
	Endpoints           struct {
		API string `json:"api"`
	} `json:"endpoints"`
}

// EntitlementError explains an account without Copilot chat, or "".
func (u *User) EntitlementError() string {
	if u == nil || u.ChatEnabled == nil || *u.ChatEnabled {
		return ""
	}
	if u.CanSignupForLimited {
		return "this GitHub account is not signed up for GitHub Copilot; sign up for Copilot Free at https://github.com/features/copilot/plans and authorize again"
	}
	return "this GitHub account has no GitHub Copilot access; it needs a Copilot subscription or a seat assigned by an organization"
}

// User reads copilot_internal/user with the GitHub token.
func (a *Auth) User(ctx context.Context) (*User, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.githubAPI+userPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+a.githubToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", DefaultHeaders["User-Agent"])
	req.Header.Set("X-GitHub-Api-Version", userAPIVer)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := a.client.Do(req.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("copilot user lookup failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("copilot user lookup returned %d: %s", resp.StatusCode, clip(string(body), 200))
	}
	var user User
	if err := json.Unmarshal(body, &user); err != nil {
		return nil, fmt.Errorf("parse Copilot user: %w", err)
	}
	user.Endpoints.API = cleanEndpoint(user.Endpoints.API)
	return &user, nil
}

func cleanEndpoint(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".githubcopilot.com") && !strings.HasSuffix(strings.ToLower(u.Hostname()), ".ghe.com") {
		return ""
	}
	return raw
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// readBody buffers a request body up to limit so it can be inspected and
// resent, and leaves req.Body readable from the start. A larger body, or one
// that fails to read, is returned as nil and streamed unchanged: the bytes
// already read are put back in front of the rest.
func readBody(req *http.Request, limit int64) []byte {
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}
	original := req.Body
	data, err := io.ReadAll(io.LimitReader(original, limit+1))
	if err != nil || int64(len(data)) > limit {
		req.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(data), original), Closer: original}
		return nil
	}
	_ = original.Close()
	req.Body = io.NopCloser(bytes.NewReader(data))
	req.ContentLength = int64(len(data))
	return data
}

type readCloser struct {
	io.Reader
	io.Closer
}
