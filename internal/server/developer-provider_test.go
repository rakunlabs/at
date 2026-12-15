package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/devmachine"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/llm/openai"
)

// TestValidateDeveloperProviderURL: only http to the space's loopback, with
// a port.
func TestValidateDeveloperProviderURL(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:11434/v1/chat/completions", "http://localhost:8000/v1/chat/completions"} {
		if _, err := validateDeveloperProviderURL(ok); err != nil {
			t.Fatalf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"https://127.0.0.1:1/x", "http://10.0.0.1:80/x", "http://127.0.0.1/x", "http://u:p@127.0.0.1:1/x", "api.openai.com"} {
		if _, err := validateDeveloperProviderURL(bad); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}

// TestDeveloperProviderFactoryNeverDialsDirectly: a space provider built
// without its relay is refused instead of dialling the server's loopback.
func TestDeveloperProviderFactoryNeverDialsDirectly(t *testing.T) {
	cfg := config.LLMConfig{Type: "openai", BaseURL: "http://127.0.0.1:1/v1/chat/completions", DeveloperSpace: &config.DeveloperSpaceRoute{SpaceID: "x"}}
	if _, err := clientForConfig(cfg); err == nil {
		t.Fatal("discovery client built without the relay")
	}
}

// TestDeveloperSpaceProvider runs a real computer agent, an OpenAI-compatible
// streaming server on its loopback, and a personal provider that names the
// space: discovery and a streamed chat go through the relay, chunk by chunk;
// sharing, workspace providers and other accounts are refused.
func TestDeveloperSpaceProvider(t *testing.T) {
	s, _, tokens := playgroundFixture(t)
	if _, ok := s.store.(service.DeveloperMachineStorer); !ok {
		t.Skip("needs the postgres store")
	}
	srv := httptest.NewServer(s.server)
	t.Cleanup(srv.Close)
	token := tokens[0]

	w := developerAPIRequest(s, token, "POST", "/api/v1/developer-machines", `{"name":"Box"}`, nil)
	var pairing struct {
		Token   string                   `json:"token"`
		Machine service.DeveloperMachine `json:"machine"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &pairing)
	w = developerAPIRequest(s, "", "POST", "/gateway/v1/developer-machines/pair", `{"token":"`+pairing.Token+`"}`, nil)
	var paired struct {
		Credential string `json:"credential"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &paired)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		_ = (&devmachine.Agent{Server: srv.URL + "/at", Credential: paired.Credential, Root: t.TempDir(), Version: "test"}).Run(ctx)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !s.developerMachines.Online(pairing.Machine.ID) {
		if time.Now().After(deadline) {
			t.Fatal("agent did not connect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	w = developerAPIRequest(s, token, "POST", "/api/v1/developer-spaces", `{"name":"Home","kind":"machine","machine_id":"`+pairing.Machine.ID+`"}`, nil)
	var space service.DeveloperSpace
	_ = json.Unmarshal(w.Body.Bytes(), &space)
	if space.ID == "" {
		t.Fatalf("space: %d %s", w.Code, w.Body)
	}

	// The model server inside the space (the agent runs on this host, so its
	// loopback is ours). The second chunk waits until the first was read.
	next := make(chan struct{})
	model := http.NewServeMux()
	model.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer space-key" {
			http.Error(w, "no key", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"tiny"},{"id":"small"}]}`))
	})
	model.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"1","choices":[{"index":0,"delta":{"content":"Hel"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-next:
		case <-time.After(5 * time.Second):
		}
		fmt.Fprint(w, `data: {"id":"1","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	modelServer := &http.Server{Handler: model}
	go func() { _ = modelServer.Serve(listener) }()
	t.Cleanup(func() { _ = modelServer.Close() })
	base := fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", listener.Addr().(*net.TCPAddr).Port)

	// Discovery before saving goes through the space.
	providerCfg := fmt.Sprintf(`{"type":"openai","api_key":"space-key","base_url":%q,"model":"tiny","models":["tiny"],"developer_space":{"space_id":%q}}`, base, space.ID)
	w = developerAPIRequest(s, token, "POST", "/api/v1/personal-providers/discover-models", `{"config":`+providerCfg+`}`, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "small") {
		t.Fatalf("discover: %d %s", w.Code, w.Body)
	}

	// Save it; the workspace of the space is stamped.
	w = developerAPIRequest(s, token, "POST", "/api/v1/personal-providers", `{"key":"space-llm","config":`+providerCfg+`}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var record service.ProviderRecord
	_ = json.Unmarshal(w.Body.Bytes(), &record)
	if record.Config.DeveloperSpace == nil || record.Config.DeveloperSpace.WorkspaceID != "legacy-default" {
		t.Fatalf("route not stamped: %+v", record.Config.DeveloperSpace)
	}

	// Sharing or moving it is refused; so is a workspace provider naming a space.
	if w = developerAPIRequest(s, token, "PUT", "/api/v1/personal-providers/"+record.ID+"/scope", `{"scope":"workspace"}`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("share: %d %s", w.Code, w.Body)
	}
	if w = developerAPIRequest(s, token, "POST", "/api/v1/personal-providers/"+record.ID+"/move-to-workspace", ``, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	if w = developerAPIRequest(s, token, "POST", "/api/v1/providers", `{"key":"ws-space","config":`+providerCfg+`}`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("workspace provider: %d %s", w.Code, w.Body)
	}
	// Another account cannot name this space.
	other := fmt.Sprintf(`{"key":"theirs","config":{"type":"openai","base_url":%q,"developer_space":{"space_id":%q}}}`, base, space.ID)
	if w = developerAPIRequest(s, tokens[1], "POST", "/api/v1/personal-providers", other, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("foreign space: %d %s", w.Code, w.Body)
	}

	// A streamed chat through the stored provider, as the owner.
	stored := &service.ProviderRecord{ID: record.ID, OwnerUserID: space.OwnerUserID, Key: record.Key, Config: record.Config}
	stored.Config.APIKey = "space-key"
	provider, err := openai.New(stored.Config.APIKey, "tiny", stored.Config.BaseURL, "", false, nil, openai.WithTransport(s.providerFactoryConfig(stored).HTTPTransport))
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := s.store.(service.WorkspaceStorer).ResolveWorkspaceAccess(ctx, "legacy-default", space.OwnerUserID, "")
	if err != nil {
		t.Fatal(err)
	}
	chunks, _, err := provider.ChatStream(service.WithAccessPrincipal(ctx, owner), "tiny", []service.Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	first := true
	for c := range chunks {
		if c.Error != nil {
			t.Fatal(c.Error)
		}
		text.WriteString(c.Content)
		if first && c.Content != "" {
			// The first delta arrived while the server still holds the second.
			first = false
			close(next)
		}
	}
	if text.String() != "Hello" || first {
		t.Fatalf("stream: %q (first chunk streamed: %v)", text.String(), !first)
	}

	// Another account's context never reaches the owner's space.
	stranger, _, err := s.store.(service.WorkspaceStorer).ResolveWorkspaceAccess(ctx, "legacy-default", tokensOwner(t, s, tokens[1]), "")
	if err == nil {
		if _, _, err := provider.ChatStream(service.WithAccessPrincipal(ctx, stranger), "tiny", []service.Message{{Role: "user", Content: "hi"}}, nil, nil); err == nil {
			t.Fatal("another account reached the owner's space")
		}
	}
}

// tokensOwner returns the account a page token belongs to.
func tokensOwner(t *testing.T, s *Server, token string) string {
	t.Helper()
	w := developerAPIRequest(s, token, "GET", "/api/v1/developer-spaces", "", nil)
	var out struct {
		Spaces []service.DeveloperSpace `json:"spaces"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if len(out.Spaces) == 0 {
		t.Fatalf("spaces: %d %s", w.Code, w.Body)
	}
	return out.Spaces[0].OwnerUserID
}
