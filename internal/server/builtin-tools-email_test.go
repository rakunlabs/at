package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
	"github.com/rakunlabs/at/internal/service/workflow"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

func TestSendEmailTool(t *testing.T) {
	executiontest.RequireExecutionFileAccess(t)
	var sent []map[string]any
	var uploads []string
	nightmail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/upload") {
			b, _ := io.ReadAll(r.Body)
			uploads = append(uploads, r.Header.Get("X-Nightmail-Filename")+"="+string(b))
			_, _ = io.WriteString(w, `{"id":"att"}`)
			return
		}
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		sent = append(sent, m)
		w.WriteHeader(202)
	}))
	defer nightmail.Close()

	store := postgrestest.New(t, nil)
	if _, err := store.SaveStorageSettings(t.Context(), service.StorageSettings{Version: 1, Backend: service.StorageBackendFilesystem, Filesystem: service.StorageFilesystemSettings{Root: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	legacy := service.WithLegacyWorkspaceAccess(t.Context())
	add := func(name string, extra map[string]any) {
		t.Helper()
		data := map[string]any{"provider": "nightmail", "base_url": nightmail.URL, "api_key": "key", "from": "at@example.com"}
		for k, v := range extra {
			data[k] = v
		}
		b, _ := json.Marshal(data)
		if _, err := store.CreateNodeConfig(legacy, service.NodeConfig{Name: name, Type: "email", Data: string(b)}); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	workDir := filepath.Join(root, "tasks", "t1")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{filepath.Join(workDir, "a.csv"): "1,2", filepath.Join(filepath.Dir(root), "outside.txt"): "no"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The tool resolves servers with the stored grants of the run's principal.
	ctx := workflow.ContextWithWorkDir(executiontest.WithRoot(t, root), workDir)
	admin, err := store.CreateAuthUser(t.Context(), service.AuthUser{Username: "admin", PasswordHash: "hash"}, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx = service.WithAccessPrincipal(ctx, service.AccessPrincipal{UserID: admin.ID, WorkspaceID: service.DefaultWorkspaceID, PlatformAdmin: true})
	s := &Server{store: store}
	send := func(args map[string]any) (string, error) {
		base := map[string]any{"to": []any{"ada@example.com"}, "subject": "Rapor", "body": "**Merhaba** <script>x</script>"}
		for k, v := range args {
			base[k] = v
		}
		return s.execSendEmail(ctx, base)
	}
	refused := func(want string, args map[string]any) {
		t.Helper()
		before := len(sent)
		if out, err := send(args); err == nil || !strings.Contains(err.Error(), want) || len(sent) != before {
			t.Fatalf("want %q, got %s %v", want, out, err)
		}
	}

	add("private", nil)
	refused("no email server is open to agents", nil)
	add("reports", map[string]any{"allow_agents": true, "allowed_recipients": []string{"@example.com"}})
	refused("not available", map[string]any{"server": "private"})
	refused("does not allow agents to write to eve@evil.com", map[string]any{"bcc": []any{"eve@evil.com"}})
	refused("does not allow", map[string]any{"to": "\"ada@example.com\" <eve@evil.com>"})
	refused("does not allow", map[string]any{"to": []any{"x@mail.example.com"}})
	refused("attachments[0]", map[string]any{"attachments": []any{filepath.Join(filepath.Dir(root), "outside.txt")}})
	refused("attachments[0]", map[string]any{"attachments": []any{"files:../../x"}})

	if _, err := s.execFilesPut(ctx, map[string]any{"source": "a.csv", "path": "in", "name": "stored.csv"}); err != nil {
		t.Fatal(err)
	}
	out, err := send(map[string]any{"attachments": []any{"a.csv", map[string]any{"source": "files:in/stored.csv", "name": "b.csv"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(uploads, " ") != "a.csv=1,2 b.csv=1,2" || !strings.Contains(out, `"server":"reports"`) || strings.Contains(out, "key") {
		t.Fatalf("uploads %v, result %s", uploads, out)
	}
	html, _ := sent[0]["html"].(string)
	if !strings.Contains(html, "<strong>Merhaba</strong>") || strings.Contains(html, "<script>") {
		t.Fatalf("html: %s", html)
	}

	add("second", map[string]any{"allow_agents": true})
	refused("several email servers", nil)
	if _, err := send(map[string]any{"server": "Second", "to": "anyone@else.org", "format": "text"}); err != nil {
		t.Fatal(err)
	}
	if sent[1]["html"] != nil {
		t.Fatal("text email carried HTML")
	}
}

func TestEmailLimiter(t *testing.T) {
	var l emailLimiter
	for range sendEmailBurst {
		if !l.allow("a") {
			t.Fatal("burst refused")
		}
	}
	if l.allow("a") || !l.allow("b") {
		t.Fatal("limit must apply per server")
	}
}
