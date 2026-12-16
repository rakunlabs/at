package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/devmachine"
	"github.com/rakunlabs/at/internal/service"
)

func developerAPIRequest(s *Server, token, method, path, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/at"+path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("X-AT-Workspace-ID", "legacy-default")
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.server.ServeHTTP(w, r)
	return w
}

// TestDeveloperMachineEndToEnd pairs a computer through the real routes, runs
// a real `at machine connect` agent against a live listener, creates a space
// on it and drives it with the Chats tools and the page's file API. Removing
// the computer closes its connection and its credential stops working.
func TestDeveloperMachineEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	s, _, tokens := playgroundFixture(t)
	if _, ok := s.store.(service.DeveloperMachineStorer); !ok {
		t.Skip("needs the postgres store")
	}
	srv := httptest.NewServer(s.server)
	t.Cleanup(srv.Close)
	token := tokens[0]

	// Add computer → one-time pairing token.
	w := developerAPIRequest(s, token, "POST", "/api/v1/developer-machines", `{"name":"Laptop"}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create computer: %d %s", w.Code, w.Body)
	}
	var pairing struct {
		Token   string                   `json:"token"`
		Command string                   `json:"command"`
		Machine service.DeveloperMachine `json:"machine"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pairing); err != nil || !strings.HasPrefix(pairing.Token, "atpair_") || !strings.Contains(pairing.Command, "--token "+pairing.Token) {
		t.Fatalf("pairing: %s", w.Body)
	}
	// Pair as the agent does (no session; the token is the proof).
	pair := func(tok string) *httptest.ResponseRecorder {
		return developerAPIRequest(s, "", "POST", "/gateway/v1/developer-machines/pair", `{"token":"`+tok+`","info":{"os":"linux","arch":"amd64","hostname":"box"}}`, nil)
	}
	w = pair(pairing.Token)
	if w.Code != http.StatusOK {
		t.Fatalf("pair: %d %s", w.Code, w.Body)
	}
	var paired struct {
		Credential string `json:"credential"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &paired)
	if w := pair(pairing.Token); w.Code != http.StatusUnauthorized {
		t.Fatalf("pairing token reused: %d", w.Code)
	}

	// Connect a real agent sharing a temporary folder.
	shared := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	agentDone := make(chan error, 1)
	agent := &devmachine.Agent{Server: srv.URL + "/at", Credential: paired.Credential, Root: shared, Version: "test"}
	go func() { agentDone <- agent.Run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for !s.developerMachines.Online(pairing.Machine.ID) {
		if time.Now().After(deadline) {
			t.Fatal("agent did not connect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	w = developerAPIRequest(s, token, "GET", "/api/v1/developer-machines", "", nil)
	if !strings.Contains(w.Body.String(), `"online":true`) || !strings.Contains(w.Body.String(), shared) {
		t.Fatalf("computer list: %s", w.Body)
	}

	// A space on the computer, in the folder "code".
	w = developerAPIRequest(s, token, "POST", "/api/v1/developer-spaces", `{"name":"Home","kind":"machine","machine_id":"`+pairing.Machine.ID+`","root_path":"code"}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create space: %d %s", w.Code, w.Body)
	}
	var space service.DeveloperSpace
	_ = json.Unmarshal(w.Body.Bytes(), &space)
	header := map[string]string{"X-AT-Developer-Space": space.ID}
	if w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/start", "", header); w.Code != http.StatusOK {
		t.Fatalf("open space: %d %s", w.Code, w.Body)
	}

	// Chats tools work on the computer: write a file, read it back, run a
	// command whose terminal keeps its directory.
	call := func(name, args string) developerToolResult {
		t.Helper()
		w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/tools/call",
			`{"name":"`+name+`","arguments":`+args+`,"project":"","space":"`+space.ID+`","session_id":"conv-1"}`, header)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		var r developerToolResult
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		return r
	}
	if r := call("dev_write_file", `{"path":"app/main.txt","content":"hello from AT\n"}`); r.Error != "" {
		t.Fatalf("write: %+v", r)
	}
	data, err := os.ReadFile(filepath.Join(shared, "code", "app", "main.txt"))
	if err != nil || string(data) != "hello from AT\n" {
		t.Fatalf("file on the computer = %q %v", data, err)
	}
	if r := call("dev_read_file", `{"path":"app/main.txt"}`); !strings.Contains(r.Output, "hello from AT") {
		t.Fatalf("read: %+v", r)
	}
	if r := call("dev_bash", `{"command":"cd app"}`); r.Error != "" || !strings.Contains(r.Output, "[cwd: ") {
		t.Fatalf("cd: %+v", r)
	}
	if r := call("dev_bash", `{"command":"cat main.txt && pwd"}`); r.Error != "" || !strings.Contains(r.Output, "hello from AT") || !strings.Contains(r.Output, filepath.Join(shared, "code", "app")) {
		t.Fatalf("terminal did not keep its directory: %+v", r)
	}
	// A background job starts in the terminal's directory and is read back.
	r := call("dev_bash", `{"command":"cat main.txt","background":true}`)
	if r.Error != "" || !strings.Contains(r.Output, "Started background job") {
		t.Fatalf("background: %+v", r)
	}
	job := strings.Fields(strings.TrimPrefix(r.Output, "Started background job "))[0]
	job = strings.TrimSuffix(job, ".")
	deadline = time.Now().Add(10 * time.Second)
	for {
		out := call("dev_bash_output", `{"job_id":"`+job+`"}`)
		if strings.Contains(out.Output, "hello from AT") && strings.Contains(out.Output, "[exit 0]") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("background job output: %+v", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The page's file API reaches the same folder.
	if w := developerAPIRequest(s, token, "GET", "/api/v1/developer-space/files?path=app", "", header); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "main.txt") {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	// Raw bytes stream through the helper with Range support (video seeking).
	ranged := map[string]string{"Range": "bytes=6-9"}
	for k, v := range header {
		ranged[k] = v
	}
	if w := developerAPIRequest(s, token, "GET", "/api/v1/developer-space/files/raw?path=app/main.txt", "", ranged); w.Code != http.StatusPartialContent || w.Body.String() != "from" || !strings.HasPrefix(w.Header().Get("Content-Range"), "bytes 6-9/") {
		t.Fatalf("ranged raw: %d %q %v", w.Code, w.Body, w.Header())
	}
	if w := developerAPIRequest(s, token, "GET", "/api/v1/developer-space/files/raw?path=app/main.txt", "", header); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hello from AT") || w.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("raw: %d %q", w.Code, w.Body)
	}
	// A folder downloads as a zip.
	if w := developerAPIRequest(s, token, "GET", "/api/v1/developer-space/files/archive?path=app", "", header); w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/zip" || !strings.HasPrefix(w.Body.String(), "PK") {
		t.Fatalf("archive: %d %v", w.Code, w.Header())
	}
	// Copy works the same way.
	if w := developerAPIRequest(s, token, "POST", "/api/v1/developer-space/files/copy", `{"from":"app/main.txt","to":"app/copy.txt"}`, header); w.Code != http.StatusOK {
		t.Fatalf("copy: %d %s", w.Code, w.Body)
	}
	// The default space is still the container one: no header, no computer.
	w = developerAPIRequest(s, token, "GET", "/api/v1/developer-space", "", nil)
	if strings.Contains(w.Body.String(), `"kind":"machine"`) {
		t.Fatalf("default space changed: %s", w.Body)
	}
	// Removing the space keeps the files on the computer.
	if w := developerAPIRequest(s, token, "DELETE", "/api/v1/developer-spaces/"+space.ID+"?confirm=true", "", nil); w.Code != http.StatusOK {
		t.Fatalf("delete space: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(shared, "code", "app", "main.txt")); err != nil {
		t.Fatalf("deleting a machine space removed files: %v", err)
	}

	// Removing the computer disconnects it; the agent stops for good.
	if w := developerAPIRequest(s, token, "DELETE", "/api/v1/developer-machines/"+pairing.Machine.ID, "", nil); w.Code != http.StatusOK {
		t.Fatalf("delete computer: %d %s", w.Code, w.Body)
	}
	select {
	case err := <-agentDone:
		if err == nil || !strings.Contains(err.Error(), "removed") {
			t.Fatalf("agent ended with %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("agent kept running after the computer was removed")
	}
}
