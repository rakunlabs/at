package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/devfs"
	"github.com/rakunlabs/at/internal/devmachine"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
)

// buildMCPEcho compiles the test MCP server into a temp folder.
func buildMCPEcho(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "mcpecho")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, "./testdata/mcpecho")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cannot build the test MCP server: %v %s", err, out)
	}
	return bin
}

func mcpFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() //nolint:errcheck
	return l.Addr().(*net.TCPAddr).Port
}

// developerMachineSpaceFixture pairs and connects a computer (a real agent
// against a live listener) and creates a space on it. It returns the server,
// the caller's token, the space and the computer's shared folder.
func developerMachineSpaceFixture(t *testing.T, subscriber ...*string) (*Server, string, service.DeveloperSpace, string) {
	t.Helper()
	s, _, tokens := playgroundFixtureKey(t, []byte("0123456789abcdef0123456789abcdef"))
	if len(subscriber) > 0 {
		*subscriber[0] = tokens[1]
	}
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
	shared := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		_ = (&devmachine.Agent{Server: srv.URL + "/at", Credential: paired.Credential, Root: shared, Version: "test"}).Run(ctx)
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
	return s, token, space, shared
}

// TestDeveloperSpaceMCPServers adds a stdio and an http MCP server to a
// space on a connected computer and uses both from Chats: AT starts the
// stdio one inside the space, reaches the http one on the space's own
// loopback through the space, and pools the clients between calls.
func TestDeveloperSpaceMCPServers(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	echo := buildMCPEcho(t)
	var subscriber string
	s, token, space, shared := developerMachineSpaceFixture(t, &subscriber)
	header := map[string]string{"X-AT-Developer-Space": space.ID}

	// An http MCP server already listening on the space's loopback.
	port := mcpFreePort(t)
	httpServer := exec.Command(echo, "-http", fmt.Sprint(port))
	if err := httpServer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = httpServer.Process.Kill(); _ = httpServer.Wait() })

	// Add both servers; ?check=true starts them and lists their tools.
	add := func(body string) []developerMCPServerInfo {
		t.Helper()
		w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers?check=true", body, header)
		if w.Code != http.StatusOK {
			t.Fatalf("add: %d %s", w.Code, w.Body)
		}
		var out struct {
			Servers []developerMCPServerInfo `json:"servers"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Servers
	}
	add(`{"name":"echo","transport":"stdio","command":"` + echo + `","env":{"MCPECHO_TAG":"from-env"}}`)
	add(`{"name":"far","transport":"remote","url":"http://localhost:` + fmt.Sprint(port) + `/mcp","headers":{"Authorization":"Bearer remote"}}`)
	servers := add(`{"name":"web","transport":"http","port":` + fmt.Sprint(port) + `,"path":"/mcp","headers":{"Authorization":"Bearer secret"}}`)
	if len(servers) != 3 {
		t.Fatalf("servers: %+v", servers)
	}
	for _, srv := range servers {
		if srv.Error != "" || len(srv.Tools) != 1 || srv.Tools[0] != "echo" {
			t.Fatalf("server %s: %+v", srv.Name, srv)
		}
		if srv.Name != "echo" && srv.Headers["Authorization"] != "" {
			t.Fatal("header value leaked to the page")
		}
	}
	// Bad definitions are refused.
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"r","transport":"remote","url":"https://u:p@x/mcp"}`, header); w.Code != http.StatusBadRequest {
		t.Fatalf("credentials in url accepted: %d", w.Code)
	}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"Bad Name","transport":"stdio","command":"x"}`, header); w.Code != http.StatusBadRequest {
		t.Fatalf("bad name accepted: %d", w.Code)
	}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"h","transport":"http","port":0}`, header); w.Code != http.StatusBadRequest {
		t.Fatalf("no port accepted: %d", w.Code)
	}

	// Chats sees the tools next to the dev_* ones.
	w := developerAPIRequest(s, token, "GET", "/api/v1/developer-space/tools", "", header)
	stdioTool, httpTool := developerMCPToolName("echo", "echo"), developerMCPToolName("web", "echo")
	t.Run("agent MCP-only dispatch", func(t *testing.T) {
		actor, _, err := s.store.(service.WorkspaceStorer).ResolveWorkspaceAccess(t.Context(), space.WorkspaceID, space.OwnerUserID, "admin-a")
		if err != nil {
			t.Fatal(err)
		}
		ctx, err := s.bindRuntimePrincipal(service.WithAccessPrincipal(t.Context(), actor), "sessions")
		if err != nil {
			t.Fatal(err)
		}
		tools := s.newAgentMCPTools("test", nil)
		defer tools.Close()
		tools.addSpaceTools(ctx, []string{space.ID + "/echo"})
		if len(tools.Tools()) != 1 || tools.Owns("dev_bash") || tools.Owns(httpTool) {
			t.Fatalf("unexpected tools %v", tools.Tools())
		}
		name := tools.Tools()[0].Name
		if !tools.Owns(name) {
			t.Fatalf("missing route %q", name)
		}
		out, err := tools.Call(ctx, name, map[string]any{"text": "agent"}, 10*time.Second)
		if err != nil || !strings.Contains(out, "echo:agent") {
			t.Fatalf("agent call: %s %v", out, err)
		}
	})
	t.Run("explicit selection and live publication", func(t *testing.T) {
		list := developerAPIRequest(s, token, "GET", "/api/v1/developer-space/tools?mcp_only=true&mcp="+space.ID+"/web", "", header)
		if !strings.Contains(list.Body.String(), httpTool) || strings.Contains(list.Body.String(), stdioTool) || strings.Contains(list.Body.String(), "dev_read_file") {
			t.Fatalf("filtered discovery: %s", list.Body)
		}
		path := "/api/v1/developer-space/publications"
		published := developerAPIRequest(s, token, "POST", path, `{"name":"web","kind":"live","tools":["echo"]}`, header)
		if published.Code != 201 {
			t.Fatalf("publish: %d %s", published.Code, published.Body)
		}
		list = developerAPIRequest(s, subscriber, "GET", path, "", nil)
		var pubs []service.DeveloperMCPPublication
		if json.Unmarshal(list.Body.Bytes(), &pubs) != nil || len(pubs) != 1 || strings.Contains(list.Body.String(), "secret") {
			t.Fatalf("publications: %s", list.Body)
		}
		id := pubs[0].ID
		if pubs[0].Mine || developerAPIRequest(s, subscriber, "DELETE", path+"/"+id, "", nil).Code != 404 {
			t.Fatal("subscriber can delete owner's publication")
		}
		list = developerAPIRequest(s, subscriber, "GET", "/api/v1/developer-space/tools?mcp=shared:"+id, "", nil)
		if !strings.Contains(list.Body.String(), sharedSpaceToolName(id, "echo")) || strings.Contains(list.Body.String(), stdioTool) {
			t.Fatalf("shared discovery: %s", list.Body)
		}
		invoke := func(tool string) int {
			body := `{"name":"` + sharedSpaceToolName(id, tool) + `","mcp":["shared:` + id + `"],"arguments":{"text":"workspace"}}`
			res := developerAPIRequest(s, subscriber, "POST", "/api/v1/developer-space/tools/call", body, nil)
			if res.Code == 200 && !strings.Contains(res.Body.String(), "echo:workspace") {
				t.Fatalf("tool result: %s", res.Body)
			}
			return res.Code
		}
		if got := invoke("echo"); got != 200 {
			t.Fatalf("shared tool: %d", got)
		}
		if invoke("other") != 403 {
			t.Fatal("unpublished tool allowed")
		}
		if developerAPIRequest(s, token, "DELETE", path+"/"+id, "", header).Code != 204 || invoke("echo") != 403 {
			t.Fatal("revoked tool still callable")
		}
		template := fmt.Sprintf(`{"name":"web","kind":"template","template":{"name":"web","transport":"http","port":%d,"path":"/mcp"}}`, port)
		if res := developerAPIRequest(s, token, "POST", path, template, header); res.Code != 201 {
			t.Fatalf("template: %s", res.Body)
		}
		list = developerAPIRequest(s, subscriber, "GET", path, "", nil)
		if !strings.Contains(list.Body.String(), `"template":{`) || strings.Contains(list.Body.String(), "Authorization") || strings.Contains(list.Body.String(), "secret") {
			t.Fatalf("template exposed credentials: %s", list.Body)
		}
	})
	if !strings.Contains(w.Body.String(), `"`+stdioTool+`"`) || !strings.Contains(w.Body.String(), `"`+httpTool+`"`) {
		t.Fatalf("tool list: %s", w.Body)
	}
	call := func(name, args string) developerToolResult {
		t.Helper()
		w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/tools/call",
			`{"name":"`+name+`","arguments":`+args+`,"project":"","space":"`+space.ID+`"}`, header)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		var r developerToolResult
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		return r
	}
	r := call(stdioTool, `{"text":"hi"}`)
	if r.Error != "" || !strings.Contains(r.Output, "echo:hi") || !strings.Contains(r.Output, "cwd:"+shared) || !strings.Contains(r.Output, "env:from-env") {
		t.Fatalf("stdio call: %+v", r)
	}
	r = call(httpTool, `{"text":"over http"}`)
	if r.Error != "" || !strings.Contains(r.Output, "echo:over http") {
		t.Fatalf("http call: %+v", r)
	}
	r = call(developerMCPToolName("far", "echo"), `{"text":"by url"}`)
	if r.Error != "" || !strings.Contains(r.Output, "echo:by url") {
		t.Fatalf("remote call: %+v", r)
	}
	// The stdio server is pooled: one process across calls.
	key := developerMCPKey(&space, "echo")
	s.developerMCP.mu.Lock()
	first := s.developerMCP.entries[key]
	s.developerMCP.mu.Unlock()
	call(stdioTool, `{"text":"again"}`)
	s.developerMCP.mu.Lock()
	second := s.developerMCP.entries[key]
	s.developerMCP.mu.Unlock()
	if first == nil || first != second {
		t.Fatal("the stdio server was started again instead of reused")
	}

	// Removing a server ends it and its tools go away.
	if res := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/publications", `{"name":"echo","kind":"live","tools":["echo"]}`, header); res.Code != 201 {
		t.Fatalf("publish stdio: %s", res.Body)
	}
	if w := developerAPIRequest(s, token, "DELETE", "/api/v1/developer-space/mcp-servers?name=echo", "", header); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if r := call(stdioTool, `{"text":"gone"}`); !strings.Contains(r.Error, "no MCP server") {
		t.Fatalf("removed server still answers: %+v", r)
	}
	if res := developerAPIRequest(s, subscriber, "GET", "/api/v1/developer-space/publications", "", nil); res.Code != 200 || strings.Contains(res.Body.String(), `"kind":"live"`) {
		t.Fatalf("removing server did not revoke publication: %s", res.Body)
	}
	// A server that is not running reports why instead of failing the list.
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers?check=true", `{"name":"dead","transport":"http","port":`+fmt.Sprint(mcpFreePort(t))+`}`, header); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "nothing answered") {
		t.Fatalf("dead server: %d %s", w.Code, w.Body)
	}
}

func TestDeveloperMCPToolNames(t *testing.T) {
	if got := developerMCPToolName("echo", "echo"); got != "dev_mcp_echo__echo" {
		t.Fatalf("name = %q", got)
	}
	if got := developerMCPServerOf("dev_mcp_my_srv__read_file"); got != "my_srv" {
		t.Fatalf("server = %q", got)
	}
	long := developerMCPToolName("server", strings.Repeat("x", 80))
	other := developerMCPToolName("server", strings.Repeat("x", 79)+"y")
	if len(long) > 64 || long == other || developerMCPServerOf(long) != "server" {
		t.Fatalf("long names: %q %q", long, other)
	}
	if odd := developerMCPToolName("s", "a.b"); odd == developerMCPToolName("s", "a_b") {
		t.Fatal("cleaned names collide")
	}
	if err := (service.DeveloperMCPServer{Name: "a__b", Transport: "stdio", Command: "x"}).Validate(); err == nil {
		t.Fatal("double underscore accepted")
	}
}

// TestDeveloperSpaceMCPInDocker runs both kinds of MCP server inside a real
// container: the stdio one started by AT, the http one listening on the
// container's own loopback, which nothing outside the container can reach.
func TestDeveloperSpaceMCPInDocker(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	const image = "alpine:3.22"
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skip("docker or " + image + " not available")
	}
	bin := filepath.Join(t.TempDir(), "mcpecho")
	build := exec.Command("go", "build", "-o", bin, "./testdata/mcpecho")
	build.Env = append(build.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("build: %v %s", err, out)
	}
	ctx := context.Background()
	s := &Server{containerManager: container.New(), developerMCP: newDeveloperMCPPool()}
	space := &service.DeveloperSpace{ID: "mcp-docker", Status: service.DeveloperSpaceReady}
	h := &developerRuntimeHandle{
		space: space, manager: s.containerManager, scope: "test-developer-mcp",
		cfg: container.Config{Enabled: true, Image: image, Network: true, KeepAlive: true, PersistentVolume: true, PidsLimit: 128},
	}
	t.Cleanup(func() { _ = s.containerManager.RemoveScope(context.Background(), h.scope) })
	data, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.containerManager.CopyFile(ctx, h.scope, h.cfg, "/workspace/mcpecho", data, 0o755); err != nil {
		t.Skipf("copy: %v", err)
	}
	// The http server listens on the container's loopback only.
	if _, err := s.startDeveloperBackgroundJob(ctx, h, "", "/workspace/mcpecho -http 7777", nil); err != nil {
		t.Fatal(err)
	}
	h.space.Config.MCPServers = []service.DeveloperMCPServer{
		{Name: "echo", Transport: "stdio", Command: "/workspace/mcpecho", Env: map[string]string{"MCPECHO_TAG": "docker"}},
		{Name: "web", Transport: "http", Port: 7777, Path: "/mcp"},
	}
	var servers []developerMCPServerTools
	deadline := time.Now().Add(20 * time.Second)
	for {
		servers = s.developerMCPTools(ctx, h)
		if servers[0].Error == "" && servers[1].Error == "" || time.Now().After(deadline) {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	for _, srv := range servers {
		if srv.Error != "" || len(srv.Tools) != 1 {
			t.Fatalf("%s: %+v", srv.Server.Name, srv)
		}
	}
	for _, name := range []string{"echo", "web"} {
		entry, err := s.developerMCP.get(ctx, developerMCPKey(space, name), developerMCPDefinition(h.space.Config.MCPServers[map[string]int{"echo": 0, "web": 1}[name]]), nil)
		if err != nil {
			t.Fatal(err)
		}
		out, err := entry.client.CallTool(ctx, "echo", map[string]any{"text": name})
		if err != nil || !strings.Contains(out, "echo:"+name) || !strings.Contains(out, "cwd:/workspace") {
			t.Fatalf("%s call: %q %v", name, out, err)
		}
		if name == "echo" && !strings.Contains(out, "env:docker") {
			t.Fatalf("env not passed: %q", out)
		}
	}
	// Nothing on the host answers on that port: the server is reachable only
	// through the space.
	if c, err := net.DialTimeout("tcp", "127.0.0.1:7777", time.Second); err == nil {
		_ = c.Close()
		t.Log("note: something on the host listens on 7777; the relay still went through the container")
	}
	s.developerMCP.dropSpace(space.ID)
}

// TestDeveloperSpaceMCPOAuth signs a space's remote MCP server in with
// OAuth: discovery, registration, the code exchange and the refresh all go
// through the space (the computer's agent), the tokens become the owner's
// personal connection, and tool calls carry them.
func TestDeveloperSpaceMCPOAuth(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	fake := newFakeMCPOAuth(t)
	s, token, space, _ := developerMachineSpaceFixture(t)
	header := map[string]string{"X-AT-Developer-Space": space.ID}
	list := func(path string) []developerMCPServerInfo {
		t.Helper()
		w := developerAPIRequest(s, token, "GET", path, "", header)
		var out struct {
			Servers []developerMCPServerInfo `json:"servers"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out.Servers
	}

	// OAuth with a static Authorization header, or on a non-URL server, is refused.
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"gh","transport":"remote","url":"`+fake.mcpURL()+`","headers":{"Authorization":"Bearer x"},"auth":{"type":"oauth2"}}`, header); w.Code != http.StatusBadRequest {
		t.Fatalf("oauth with a static Authorization header: %d %s", w.Code, w.Body)
	}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"gh","transport":"http","port":1,"auth":{"type":"oauth2"}}`, header); w.Code != http.StatusBadRequest {
		t.Fatalf("oauth on a local port server: %d %s", w.Code, w.Body)
	}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"gh","transport":"remote","url":"`+fake.mcpURL()+`","auth":{"type":"oauth2"}}`, header); w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	servers := list("/api/v1/developer-space/mcp-servers?check=true")
	if len(servers) != 1 || servers[0].Auth == nil || servers[0].Auth.State != "sign_in_required" || !strings.Contains(servers[0].Error, "sign in") {
		t.Fatalf("before signing in: %+v", servers)
	}

	start := func() string {
		t.Helper()
		w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/mcp-servers/oauth/start", `{"name":"gh"}`, header)
		if w.Code != http.StatusOK {
			t.Fatalf("start: %d %s", w.Code, w.Body)
		}
		var started struct {
			AuthorizeURL string `json:"authorize_url"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &started)
		u, _ := url.Parse(started.AuthorizeURL)
		if u.Query().Get("client_id") != "dyn-client" || u.Query().Get("resource") != fake.mcpURL() {
			t.Fatalf("authorize URL: %s", started.AuthorizeURL)
		}
		return u.Query().Get("state")
	}
	callback := func(state string) *httptest.ResponseRecorder {
		return developerAPIRequest(s, token, "GET", "/api/v1/mcp/oauth/callback?code=the-code&state="+url.QueryEscape(state), "", nil)
	}
	if w := callback(start()); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("callback: %d %s", w.Code, w.Body)
	}
	servers = list("/api/v1/developer-space/mcp-servers?check=true")
	if len(servers) != 1 || servers[0].Error != "" || servers[0].Auth.State != "signed_in" || len(servers[0].Tools) != 1 {
		t.Fatalf("after signing in: %+v", servers)
	}

	call := func() developerToolResult {
		t.Helper()
		w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/tools/call",
			`{"name":"`+developerMCPToolName("gh", "whoami_remote")+`","arguments":{},"project":"","space":"`+space.ID+`"}`, header)
		var r developerToolResult
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		return r
	}
	if r := call(); r.Error != "" || !strings.Contains(r.Output, "hello access-1") {
		t.Fatalf("call: %+v", r)
	}
	// A revoked token is refreshed once, through the space.
	fake.set(func(f *fakeMCPOAuth) { f.valid = "access-1-revoked" })
	if r := call(); r.Error != "" || !strings.Contains(r.Output, "hello access-2") || fake.refreshes != 1 {
		t.Fatalf("refresh: %+v (%d refreshes)", r, fake.refreshes)
	}

	// Its account is a reserved provider: an MCP set upstream may not claim it.
	if err := service.NormalizeMCPUpstreamAuth([]service.MCPUpstream{{URL: "https://x/mcp", Auth: &service.MCPUpstreamAuth{Provider: developerMCPProvider(space.ID, "gh")}}}); err == nil {
		t.Fatal("an MCP set upstream claimed a Developer Space account")
	}

	// Signing out forgets the account.
	if w := developerAPIRequest(s, token, "DELETE", "/api/v1/developer-space/mcp-servers/oauth?name=gh", "", header); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "sign_in_required") {
		t.Fatalf("sign out: %d %s", w.Code, w.Body)
	}
	if r := call(); !strings.Contains(r.Error, "sign in") {
		t.Fatalf("after signing out: %+v", r)
	}
}

// TestDeveloperSpaceMCPOAuthOnComputer opens the sign-in in the computer's
// own browser: the helper listens on the computer's loopback, the "browser"
// (here a stand-in that follows the authorization request like a person
// approving it) lands there, and AT exchanges the code through the space.
// AT's own callback is never used.
func TestDeveloperSpaceMCPOAuthOnComputer(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	fake := newFakeMCPOAuth(t)
	var opened []string
	var openedMu sync.Mutex
	previous := devfs.OpenURL
	devfs.OpenURL = func(raw string) error {
		openedMu.Lock()
		opened = append(opened, raw)
		openedMu.Unlock()
		u, _ := url.Parse(raw)
		q := u.Query()
		// The authorization server approves and redirects to the loopback.
		back := q.Get("redirect_uri") + "?code=the-code&state=" + url.QueryEscape(q.Get("state"))
		go func() {
			if resp, err := http.Get(back); err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
	t.Cleanup(func() { devfs.OpenURL = previous })

	s, token, space, _ := developerMachineSpaceFixture(t)
	header := map[string]string{"X-AT-Developer-Space": space.ID}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"gh","transport":"remote","url":"`+fake.mcpURL()+`","auth":{"type":"oauth2"}}`, header); w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	// Computer mode refuses a container space; this one is a computer.
	w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/mcp-servers/oauth/start", `{"name":"gh","mode":"computer"}`, header)
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	var started struct {
		SignInID    string `json:"sign_in_id"`
		Opened      bool   `json:"opened"`
		RedirectURI string `json:"redirect_uri"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &started)
	if started.SignInID == "" || !started.Opened || !strings.HasPrefix(started.RedirectURI, "http://127.0.0.1:") {
		t.Fatalf("started: %s", w.Body)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		w := developerAPIRequest(s, token, "GET", "/api/v1/developer-space/mcp-servers/oauth/sign-ins/"+started.SignInID, "", nil)
		var st struct {
			Status, Message string
		}
		_ = json.Unmarshal(w.Body.Bytes(), &st)
		if st.Status == "signed_in" {
			break
		}
		if st.Status == "failed" || time.Now().After(deadline) {
			t.Fatalf("sign-in: %d %s", w.Code, w.Body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(opened) != 1 {
		t.Fatalf("browser opened %d times", len(opened))
	}
	w = developerAPIRequest(s, token, "POST", "/api/v1/developer-space/tools/call",
		`{"name":"`+developerMCPToolName("gh", "whoami_remote")+`","arguments":{},"project":"","space":"`+space.ID+`"}`, header)
	if !strings.Contains(w.Body.String(), "hello access-1") {
		t.Fatalf("call after signing in on the computer: %s", w.Body)
	}
	// Another account cannot read the sign-in.
	if w := developerAPIRequest(s, "", "GET", "/api/v1/developer-space/mcp-servers/oauth/sign-ins/"+started.SignInID, "", nil); w.Code == http.StatusOK {
		t.Fatal("sign-in readable without the owner's session")
	}
}
