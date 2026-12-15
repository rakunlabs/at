package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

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

// TestDeveloperSpaceMCPServers adds a stdio and an http MCP server to a
// space on a connected computer and uses both from Chats: AT starts the
// stdio one inside the space, reaches the http one on the space's own
// loopback through the space, and pools the clients between calls.
func TestDeveloperSpaceMCPServers(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	echo := buildMCPEcho(t)
	s, _, tokens := playgroundFixture(t)
	if _, ok := s.store.(service.DeveloperMachineStorer); !ok {
		t.Skip("needs the postgres store")
	}
	srv := httptest.NewServer(s.server)
	t.Cleanup(srv.Close)
	token := tokens[0]

	// Pair and connect a computer.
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
	servers := add(`{"name":"web","transport":"http","port":` + fmt.Sprint(port) + `,"path":"/mcp","headers":{"Authorization":"Bearer secret"}}`)
	if len(servers) != 2 {
		t.Fatalf("servers: %+v", servers)
	}
	for _, srv := range servers {
		if srv.Error != "" || len(srv.Tools) != 1 || srv.Tools[0] != "echo" {
			t.Fatalf("server %s: %+v", srv.Name, srv)
		}
		if srv.Name == "web" && srv.Headers["Authorization"] != "" {
			t.Fatal("header value leaked to the page")
		}
	}
	// Bad definitions are refused.
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"Bad Name","transport":"stdio","command":"x"}`, header); w.Code != http.StatusBadRequest {
		t.Fatalf("bad name accepted: %d", w.Code)
	}
	if w := developerAPIRequest(s, token, "PUT", "/api/v1/developer-space/mcp-servers", `{"name":"h","transport":"http","port":0}`, header); w.Code != http.StatusBadRequest {
		t.Fatalf("no port accepted: %d", w.Code)
	}

	// Chats sees the tools next to the dev_* ones.
	w = developerAPIRequest(s, token, "GET", "/api/v1/developer-space/tools", "", header)
	stdioTool, httpTool := developerMCPToolName("echo", "echo"), developerMCPToolName("web", "echo")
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
	if w := developerAPIRequest(s, token, "DELETE", "/api/v1/developer-space/mcp-servers?name=echo", "", header); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if r := call(stdioTool, `{"text":"gone"}`); !strings.Contains(r.Error, "no MCP server") {
		t.Fatalf("removed server still answers: %+v", r)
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
