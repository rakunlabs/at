package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// OAuth sign-ins to local MCP servers are per account, never returned on an
// ordinary read, bound to a server the caller can use and to its URL, and
// dropped with the server.
func TestLocalMCPOAuthSignIns(t *testing.T) {
	s, _, tokens := playgroundFixture(t)
	const oauth = "local-mcp-oauth"

	// An Authorization header beside OAuth would race the sign-in.
	if w := chatCommandsRequest(s, tokens[0], "PUT", "local-mcp-servers", `{"servers":[{"name":"gh","url":"https://mcp.example.com/mcp","headers":{"Authorization":"x"},"auth":{"type":"oauth2"}}]}`); w.Code != 400 {
		t.Fatalf("auth with Authorization header: %d %s", w.Code, w.Body)
	}
	w := chatCommandsRequest(s, tokens[0], "PUT", "local-mcp-servers", `{"servers":[{"name":"gh","url":"https://mcp.example.com/mcp","auth":{"type":"oauth2","scopes":["repo read:user","repo"]}},{"name":"plain","url":"http://127.0.0.1:3000/mcp"}]}`)
	if w.Code != 200 {
		t.Fatalf("save registry: %d %s", w.Code, w.Body)
	}
	reg := decodeLocalMCPRegistry(t, w)
	gh, plain := reg.Servers[0], reg.Servers[1]
	if gh.Auth == nil || strings.Join(gh.Auth.Scopes, " ") != "repo read:user" || plain.Auth != nil {
		t.Fatalf("auth not normalized: %+v %+v", gh.Auth, plain.Auth)
	}

	cred := func(url string) string {
		return `{"access_token":"at-secret","refresh_token":"rt-secret","expires_at":"2030-01-01T00:00:00Z","client_id":"c1","issuer":"https://auth.example.com","token_endpoint":"https://auth.example.com/token","mcp_url":"` + url + `"}`
	}
	if w := chatCommandsRequest(s, tokens[0], "PUT", oauth+"/"+plain.ID, cred(plain.URL)); w.Code != 400 {
		t.Fatalf("sign-in to a server without OAuth: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[0], "PUT", oauth+"/"+gh.ID, cred("https://other.example.com/mcp")); w.Code != 400 {
		t.Fatalf("sign-in for another URL: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[1], "PUT", oauth+"/"+gh.ID, cred(gh.URL)); w.Code != 404 {
		t.Fatalf("sign-in to another account's server: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[0], "PUT", oauth+"/"+gh.ID, `{"client_id":"c1","token_endpoint":"https://auth.example.com/token","mcp_url":"https://mcp.example.com/mcp"}`); w.Code != 400 {
		t.Fatalf("empty token accepted: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[0], "PUT", oauth+"/"+gh.ID, cred(gh.URL)); w.Code != 200 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("sign in: %d %s", w.Code, w.Body)
	}

	w = chatCommandsRequest(s, tokens[0], "GET", oauth, "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "secret") || !strings.Contains(w.Body.String(), `"signed_in":true`) || !strings.Contains(w.Body.String(), `"can_refresh":true`) {
		t.Fatalf("status: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[1], "GET", oauth, ""); strings.Contains(w.Body.String(), gh.ID) {
		t.Fatalf("another account sees the sign-in: %s", w.Body)
	}
	if w := chatCommandsRequest(s, tokens[1], "POST", oauth+"/"+gh.ID+"/reveal", ""); w.Code != 404 {
		t.Fatalf("another account revealed the sign-in: %d %s", w.Code, w.Body)
	}
	w = chatCommandsRequest(s, tokens[0], "POST", oauth+"/"+gh.ID+"/reveal", "")
	var revealed service.LocalMCPOAuthCredential
	if err := json.Unmarshal(w.Body.Bytes(), &revealed); err != nil || revealed.AccessToken != "at-secret" || revealed.RefreshToken != "rt-secret" {
		t.Fatalf("reveal: %d %s", w.Code, w.Body)
	}

	// Removing the server from the registry drops its sign-in.
	if w := chatCommandsRequest(s, tokens[0], "PUT", "local-mcp-servers", `{"servers":[{"id":"`+plain.ID+`","name":"plain","url":"http://127.0.0.1:3000/mcp"}]}`); w.Code != 200 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[0], "POST", oauth+"/"+gh.ID+"/reveal", ""); w.Code != 404 {
		t.Fatalf("sign-in kept after removal: %d %s", w.Code, w.Body)
	}
}

// A workspace server carries the sign-in configuration; every member signs
// in with their own account and keeps their own tokens.
func TestWorkspaceLocalMCPOAuthPerMember(t *testing.T) {
	s, _, tokens := playgroundFixture(t)
	w := chatCommandsRequest(s, tokens[0], "POST", "workspace-local-mcp-servers", `{"name":"Linear","url":"https://mcp.linear.example/mcp","auth":{"type":"oauth2","client_id":"pre-registered"}}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var created service.WorkspaceLocalMCPServer
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.Auth == nil || created.Auth.ClientID != "pre-registered" {
		t.Fatalf("auth not stored: %s", w.Body)
	}
	if w := chatCommandsRequest(s, tokens[1], "GET", "workspace-local-mcp-servers", ""); !strings.Contains(w.Body.String(), `"client_id":"pre-registered"`) {
		t.Fatalf("member does not see the sign-in configuration: %s", w.Body)
	}
	for i, token := range tokens[:2] {
		body := `{"access_token":"member-` + string(rune('a'+i)) + `","client_id":"pre-registered","issuer":"https://auth.example","token_endpoint":"https://auth.example/token","mcp_url":"https://mcp.linear.example/mcp"}`
		if w := chatCommandsRequest(s, token, "PUT", "local-mcp-oauth/"+created.ID, body); w.Code != 200 {
			t.Fatalf("member %d sign in: %d %s", i, w.Code, w.Body)
		}
	}
	for i, token := range tokens[:2] {
		w := chatCommandsRequest(s, token, "POST", "local-mcp-oauth/"+created.ID+"/reveal", "")
		if !strings.Contains(w.Body.String(), `"member-`+string(rune('a'+i))+`"`) {
			t.Fatalf("member %d got another member's token: %s", i, w.Body)
		}
	}
}

func TestLocalMCPOAuthAdmission(t *testing.T) {
	policies := map[string]string{}
	for _, p := range workspaceBusinessPolicies() {
		policies[p.Method+" "+p.Pattern] = p.Capability
	}
	for _, pattern := range []string{
		"GET /chats/local-mcp-oauth",
		"PUT /chats/local-mcp-oauth/{id}",
		"DELETE /chats/local-mcp-oauth/{id}",
		"POST /chats/local-mcp-oauth/{id}/reveal",
	} {
		if got := policies[pattern]; got != "models.use" {
			t.Errorf("%s admitted on %q, want models.use", pattern, got)
		}
	}
	if got := featureKeyForRoute("/at/api/v1/chats/local-mcp-oauth", "GET", "/at"); got != service.FeatureChatLocalMCP {
		t.Errorf("feature = %q, want %q", got, service.FeatureChatLocalMCP)
	}
}
