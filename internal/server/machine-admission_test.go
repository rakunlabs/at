package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/loopgov"
	"github.com/rakunlabs/at/internal/store/postgres"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

type machineFixture struct {
	s         *Server
	store     *postgres.Postgres
	ctx       context.Context
	member    string
	workspace string
}

func newMachineFixture(t *testing.T) machineFixture {
	t.Helper()
	store := postgrestest.New(t, bytes.Repeat([]byte{1}, 32))
	admin, err := store.CreateAuthUser(t.Context(), service.AuthUser{Username: "machine-admin", Admin: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	member, err := store.CreateAuthUser(t.Context(), service.AuthUser{Username: "machine-member"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAuthSession(t.Context(), service.AuthSession{Hash: "machine-login", UserID: admin.ID, Version: admin.SessionVersion, Transport: "web", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	workspace, err := store.CreateWorkspace(service.WithAccessPrincipal(t.Context(), service.AccessPrincipal{UserID: admin.ID}), "machine workspace", member.ID)
	if err != nil {
		t.Fatal(err)
	}
	principal, _, err := store.ResolveWorkspaceAccess(t.Context(), workspace.ID, admin.ID, "machine-login")
	if err != nil {
		t.Fatal(err)
	}
	ctx := service.WithAccessPrincipal(t.Context(), principal)
	workspace.ExecutionEnabled = true
	if _, err := store.UpdateWorkspace(ctx, *workspace); err != nil {
		t.Fatal(err)
	}
	s := &Server{ctx: t.Context(), store: store, botConfigStore: store, mcpServerStore: store, mcpSetStore: store, tokenStore: store, taskStore: store, agentStore: store, chatSessionStore: store, loopGov: loopgov.New(loopgov.Config{WorkspaceRoot: t.TempDir()}, nil)}
	req := httptest.NewRequest(http.MethodPut, "/execution-policy", strings.NewReader(`{"mode":"trusted_host","version":0,"allowed_tools":["task_list"]}`)).WithContext(ctx)
	req.SetPathValue("workspace", workspace.ID)
	w := httptest.NewRecorder()
	s.RuntimeExecutionPolicyAPI(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("policy: %d %s", w.Code, w.Body.String())
	}
	ctx, err = s.bindRuntimePrincipal(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	return machineFixture{s: s, store: store, ctx: ctx, member: member.ID, workspace: workspace.ID}
}

func (f machineFixture) token(t *testing.T, name, mode string, mcps []string) string {
	t.Helper()
	raw := "gateway-token-" + name
	hash := sha256.Sum256([]byte(raw))
	if _, err := f.store.CreateAPIToken(f.ctx, service.APIToken{Name: name, AllowedMCPsMode: mode, AllowedMCPs: mcps}, hex.EncodeToString(hash[:])); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestGatewayMCPMachineIdentityEndToEnd(t *testing.T) {
	f := newMachineFixture(t)
	srv, err := f.store.CreateMCPServer(f.ctx, service.MCPServer{Name: "at-management", Config: service.MCPServerConfig{EnabledBuiltinTools: []string{"task_list"}}})
	if err != nil {
		t.Fatal(err)
	}
	token := f.token(t, "allowed", "list", []string{srv.Name})
	deniedToken := f.token(t, "denied", "none", nil)
	request := func(credential, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/gateway/v1/mcp/at-management", strings.NewReader(body))
		r.SetPathValue("name", srv.Name)
		if credential != "" {
			r.Header.Set("Authorization", "Bearer "+credential)
		}
		w := httptest.NewRecorder()
		f.s.GatewayMCPHandler(w, r)
		if w.Code != want {
			t.Fatalf("status %d want %d: %s", w.Code, want, w.Body.String())
		}
		return w
	}
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize"}`
	request("", init, http.StatusUnauthorized)
	request("bad-token", init, http.StatusUnauthorized)
	request(token, init, http.StatusForbidden) // missing identity must never be 500
	if _, err := f.s.saveRuntimeBinding(f.ctx, "mcp", srv.ID, false, f.member); err != nil {
		t.Fatal(err)
	}
	request(deniedToken, init, http.StatusForbidden)
	request(token, init, http.StatusOK)
	listed := request(token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, http.StatusOK)
	if !strings.Contains(listed.Body.String(), `"task_list"`) {
		t.Fatalf("tools not discovered: %s", listed.Body.String())
	}
	called := request(token, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"task_list","arguments":{}}}`, http.StatusOK)
	var rpc struct {
		Error  any `json:"error"`
		Result any `json:"result"`
	}
	if err := json.Unmarshal(called.Body.Bytes(), &rpc); err != nil || rpc.Error != nil || rpc.Result == nil {
		t.Fatalf("scoped tool call failed: %s (%v)", called.Body.String(), err)
	}
	if _, err := f.store.GetMCPServerByName(t.Context(), srv.Name); !errors.Is(err, service.ErrWorkspaceRequired) {
		t.Fatalf("anonymous business lookup allowed: %v", err)
	}
	// Browser logout must not revoke a separately bound machine identity.
	if err := f.store.DeleteAuthSession(t.Context(), "machine-login"); err != nil {
		t.Fatal(err)
	}
	request(token, init, http.StatusOK)
	if _, err := f.store.InvalidateAuthUser(t.Context(), f.member, true); err != nil {
		t.Fatal(err)
	}
	request(token, init, http.StatusForbidden)
}

func TestGatewayMCPRouteWorkspaceAndPublicAdmission(t *testing.T) {
	f := newMachineFixture(t)
	first, err := f.store.CreateMCPServer(f.ctx, service.MCPServer{Name: "shared-name", Public: true})
	if err != nil {
		t.Fatal(err)
	}
	actor, _ := service.AccessPrincipalFromContext(f.ctx)
	p, _, err := f.store.ResolveWorkspaceAccess(f.ctx, "legacy-default", actor.UserID, actor.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	otherCtx := service.WithAccessPrincipal(t.Context(), p)
	second, err := f.store.CreateMCPServer(otherCtx, service.MCPServer{Name: first.Name, Public: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, server := range []*service.MCPServer{first, second} {
		route, err := f.store.GetGatewayMCPRoute(t.Context(), server.Name, server.WorkspaceID)
		if err != nil || route == nil || route.ID != server.ID {
			t.Fatalf("workspace route: %+v %v", route, err)
		}
		if len(route.Config.EnabledBuiltinTools) != 0 {
			t.Fatal("admission metadata contained executable config")
		}
	}
	if _, err := f.store.GetGatewayMCPRoute(t.Context(), first.Name, ""); !errors.Is(err, service.ErrWorkspaceConflict) {
		t.Fatalf("ambiguous public route accepted: %v", err)
	}
	if route, err := f.store.GetGatewayMCPRoute(t.Context(), first.Name, "another-workspace"); err != nil || route != nil {
		t.Fatalf("cross workspace route: %+v %v", route, err)
	}
}

func TestBotMachineIdentitySessionAndMessage(t *testing.T) {
	f := newMachineFixture(t)
	if _, err := f.store.CreateProvider(f.ctx, service.ProviderRecord{Key: "test", Config: config.LLMConfig{Type: "openai", Model: "test", APIKey: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	f.s.providerFactory = func(config.LLMConfig) (service.LLMProvider, error) {
		return &fakeObsProvider{responses: []*service.LLMResponse{{Content: "Merhaba!", Finished: true}}}, nil
	}
	agent, err := f.store.CreateAgent(f.ctx, service.Agent{Name: "bot-agent", Config: service.AgentConfig{Provider: "test", Model: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	bot, err := f.store.CreateBotConfig(f.ctx, service.BotConfig{Name: "test-bot", Platform: "telegram", Token: "fixture-token", DefaultAgentID: agent.ID})
	if err != nil {
		t.Fatal(err)
	}
	start := httptest.NewRequest(http.MethodPost, "/api/v1/bots/"+bot.ID+"/start", nil).WithContext(f.ctx)
	start.SetPathValue("id", bot.ID)
	w := httptest.NewRecorder()
	f.s.StartBotAPI(w, start)
	if w.Code != http.StatusForbidden || f.s.isBotRunning(bot.ID) {
		t.Fatalf("unbound bot falsely started: %d %s", w.Code, w.Body.String())
	}
	if _, err := f.s.saveRuntimeBinding(f.ctx, "bot", bot.ID, false, f.member); err != nil {
		t.Fatal(err)
	}
	ctx, err := f.s.ResumeRuntimeSubject(t.Context(), "bot", bot.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := f.store.GetExecutionBotConfig(ctx, bot.ID)
	if err != nil || credentials == nil || credentials.Token != bot.Token {
		t.Fatalf("bot credential admission: %+v %v", credentials, err)
	}
	sessionID, _, err := f.s.findOrCreateBotSession(ctx, "telegram", bot.ID, "123", "456", agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	response, err := f.s.collectAgenticResponse(ctx, sessionID, "selam")
	if err != nil || response != "Merhaba!" {
		t.Fatalf("bot reply %q: %v", response, err)
	}
	messages, err := f.store.ListChatMessages(ctx, sessionID, 10)
	if err != nil || len(messages) != 2 {
		t.Fatalf("messages not persisted: %d %v", len(messages), err)
	}
	if _, err := f.s.saveRuntimeBinding(f.ctx, "bot", bot.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.GetExecutionBotConfig(ctx, bot.ID); !errors.Is(err, service.ErrExecutionDenied) {
		t.Fatalf("revoked bot credentials available: %v", err)
	}
	if _, _, err := f.s.findOrCreateBotSession(ctx, "telegram", bot.ID, "123", "456", agent.ID); !errors.Is(err, service.ErrExecutionDenied) {
		t.Fatalf("revoked bot session allowed: %v", err)
	}
}

func TestRuntimeBindingManagementAPI(t *testing.T) {
	f := newMachineFixture(t)
	bot, err := f.store.CreateBotConfig(f.ctx, service.BotConfig{Name: "binding-ui", Platform: "telegram"})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		r := httptest.NewRequest(method, "/api/v1/bots/"+bot.ID+"/execution-binding", strings.NewReader(fmt.Sprintf(`{"run_as_user_id":%q}`, f.member))).WithContext(f.ctx)
		r.SetPathValue("id", bot.ID)
		w := httptest.NewRecorder()
		f.s.RuntimeBotBindingAPI(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body.String())
		}
		if method == http.MethodGet && !strings.Contains(w.Body.String(), "machine-member") {
			t.Fatalf("eligible identity absent: %s", w.Body.String())
		}
		if method == http.MethodPost {
			get := httptest.NewRequest(http.MethodGet, "/api/v1/bots/"+bot.ID+"/execution-binding", nil).WithContext(f.ctx)
			get.SetPathValue("id", bot.ID)
			got := httptest.NewRecorder()
			f.s.RuntimeBotBindingAPI(got, get)
			if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"binding_valid":true`) {
				t.Fatalf("valid binding status: %d %s", got.Code, got.Body.String())
			}
		}
	}
}

func TestMachineAdministratorRunAs(t *testing.T) {
	f := newMachineFixture(t)
	actor, _ := service.AccessPrincipalFromContext(f.ctx)
	candidates, err := f.s.runtimeBindingCandidates(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, candidate := range candidates {
		listed = listed || candidate.UserID == actor.UserID && candidate.Role == "platform administrator"
	}
	if !listed {
		t.Fatal("current platform admin missing without membership row")
	}
	bot, err := f.store.CreateBotConfig(f.ctx, service.BotConfig{Name: "admin-bot", Platform: "telegram", Token: "admin-bot-token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.saveRuntimeBinding(f.ctx, "bot", bot.ID, false, actor.UserID); err != nil {
		t.Fatal(err)
	}
	bound, err := f.s.ResumeRuntimeSubject(t.Context(), "bot", bot.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.GetExecutionBotConfig(bound, bot.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.CheckExecution(bound, service.ExecutionAction{Kind: "tool", Name: "bash_execute"}); !errors.Is(err, service.ErrExecutionDenied) {
		t.Fatalf("admin binding bypassed policy: %v", err)
	}
	if err := f.store.DeleteAuthSession(t.Context(), actor.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := service.CheckExecution(bound, service.ExecutionAction{Kind: "resource", Name: "bots.use", ResourceID: bot.ID}); err != nil {
		t.Fatalf("admin service depended on browser login: %v", err)
	}
}

func TestExecutionPolicyAllowAllPersists(t *testing.T) {
	f := newMachineFixture(t)
	actor, _ := service.AccessPrincipalFromContext(f.ctx)
	ctx := service.WithAccessPrincipal(t.Context(), actor)
	r := httptest.NewRequest(http.MethodPut, "/execution-policy", strings.NewReader(`{"mode":"trusted_host","version":1,"allow_all_tools":true,"allow_all_nodes":true}`)).WithContext(ctx)
	r.SetPathValue("workspace", f.workspace)
	w := httptest.NewRecorder()
	f.s.RuntimeExecutionPolicyAPI(w, r)
	if w.Code != 200 {
		t.Fatalf("allow all policy: %d %s", w.Code, w.Body.String())
	}
	p, err := f.store.GetExecutionPolicy(ctx, f.workspace)
	if err != nil || !p.AllowAllTools || !p.AllowAllNodes {
		t.Fatalf("flags not persisted: %+v %v", p, err)
	}
	request := httptest.NewRequest(http.MethodGet, "/execution-policy", nil).WithContext(ctx)
	request.SetPathValue("workspace", f.workspace)
	w = httptest.NewRecorder()
	f.s.RuntimeExecutionPolicyAPI(w, request)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"available_tools"`) || !strings.Contains(w.Body.String(), `"available_nodes"`) {
		t.Fatalf("permission picker: %d %s", w.Code, w.Body.String())
	}
}

func TestBotMachineCredentialsDoNotDependOnSecretDTOGrants(t *testing.T) {
	f := newMachineFixture(t)
	member, err := f.store.CreateAuthUser(t.Context(), service.AuthUser{Username: "bot-runner"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetWorkspaceMember(f.ctx, service.WorkspaceMembership{WorkspaceID: f.workspace, UserID: member.ID, Role: "member", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	bot, err := f.store.CreateBotConfig(f.ctx, service.BotConfig{Name: "token-dto", Platform: "invalid-platform", Token: "actual-platform-token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.saveRuntimeBinding(f.ctx, "bot", bot.ID, false, member.ID); err != nil {
		t.Fatal(err)
	}
	ctx, err := f.s.ResumeRuntimeSubject(t.Context(), "bot", bot.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	dto, err := f.store.GetBotConfig(ctx, bot.ID)
	if err != nil || dto == nil || dto.Token != "***" {
		t.Fatalf("human DTO leaked token: %+v %v", dto, err)
	}
	actual, err := f.store.GetExecutionBotConfig(ctx, bot.ID)
	if err != nil || actual == nil || actual.Token != bot.Token {
		t.Fatalf("dispatcher did not receive token: %+v %v", actual, err)
	}
	if _, err := f.store.GetExecutionBotConfig(f.ctx, bot.ID); !errors.Is(err, service.ErrExecutionDenied) {
		t.Fatalf("human principal entered machine credential accessor: %v", err)
	}
	// Unsupported platform exercises the adapter failure cleanup without making
	// an external Telegram/Discord request.
	if err := f.s.startBotFromConfig(t.Context(), dto); err == nil || f.s.isBotRunning(bot.ID) {
		t.Fatalf("failed adapter remained running: %v", err)
	}
}

// TestBotStartRetriesAfterPlatformOutage: Telegram answered 502 when the
// server started (it did right after a deploy), which used to leave the bot
// stopped until someone pressed Start. The start is now retried and the bot
// comes up once Telegram answers; a refused token (401) is not retried.
func TestBotStartRetriesAfterPlatformOutage(t *testing.T) {
	for _, tc := range []struct {
		name       string
		failStatus int
		wantRetry  bool
	}{
		{"outage is retried", http.StatusBadGateway, true},
		{"refused token is not", http.StatusUnauthorized, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var getMe atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "/getMe"):
					if getMe.Add(1) <= 2 {
						w.WriteHeader(tc.failStatus)
						fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":"%s"}`, tc.failStatus, http.StatusText(tc.failStatus))
						return
					}
					_, _ = w.Write([]byte(`{"ok":true,"result":{"id":1,"is_bot":true,"first_name":"T","username":"retry_bot"}}`))
				case strings.HasSuffix(r.URL.Path, "/getUpdates"):
					select {
					case <-r.Context().Done():
					case <-time.After(200 * time.Millisecond):
					}
					_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
				default:
					_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
				}
			}))
			defer api.Close()
			oldEndpoint, oldRetries := telegramAPIEndpoint, botStartRetries
			telegramAPIEndpoint = api.URL + "/bot%s/%s"
			botStartRetries = []time.Duration{20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond}
			t.Cleanup(func() { telegramAPIEndpoint, botStartRetries = oldEndpoint, oldRetries })

			f := newMachineFixture(t)
			member, err := f.store.CreateAuthUser(t.Context(), service.AuthUser{Username: "bot-runner"}, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.store.SetWorkspaceMember(f.ctx, service.WorkspaceMembership{WorkspaceID: f.workspace, UserID: member.ID, Role: "member", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			bot, err := f.store.CreateBotConfig(f.ctx, service.BotConfig{Name: "retry", Platform: "telegram", Token: "123:abc", Enabled: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.saveRuntimeBinding(f.ctx, "bot", bot.ID, false, member.ID); err != nil {
				t.Fatal(err)
			}
			bound, err := f.s.ResumeRuntimeSubject(t.Context(), "bot", bot.ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			dto, err := f.store.GetBotConfig(bound, bot.ID)
			if err != nil || dto == nil {
				t.Fatalf("bot config: %+v %v", dto, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			defer f.s.stopBot(bot.ID)
			f.s.startBotWithRetry(ctx, bound, dto)

			// A bot is listed as running while an attempt is still connecting,
			// so wait for the connected client instead.
			connected := func() bool {
				rb := f.s.getBotRunningInfo(bot.ID)
				return rb != nil && rb.telegram.Load() != nil
			}
			if tc.wantRetry {
				deadline := time.Now().Add(5 * time.Second)
				for !connected() && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if !connected() || getMe.Load() != 3 {
					t.Fatalf("bot not started after the outage: connected=%v getMe=%d", connected(), getMe.Load())
				}
				return
			}
			// Longer than every retry wait together.
			time.Sleep(200 * time.Millisecond)
			if f.s.isBotRunning(bot.ID) || getMe.Load() != 1 {
				t.Fatalf("refused token was retried: running=%v getMe=%d", f.s.isBotRunning(bot.ID), getMe.Load())
			}
		})
	}
}
