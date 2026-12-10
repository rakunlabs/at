package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// Workspace local MCP servers are listed for every member with redacted
// headers, revealable by every member, and changed only by their creator.
func TestWorkspaceLocalMCPServerSharing(t *testing.T) {
	s, _, tokens := playgroundFixture(t)
	const path = "workspace-local-mcp-servers"

	w := chatCommandsRequest(s, tokens[0], "POST", path, `{"id":"forged","name":"Tools","url":"http://127.0.0.1:3000/mcp","headers":{"Authorization":"Bearer s3cret"}}`)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var created service.WorkspaceLocalMCPServer
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.ID == "forged" || !created.CanEdit || created.Headers["Authorization"] != redactedSecret {
		t.Fatalf("created: %+v", created)
	}

	w = chatCommandsRequest(s, tokens[1], "GET", path, "")
	if w.Code != 200 || strings.Contains(w.Body.String(), "s3cret") || !strings.Contains(w.Body.String(), `"can_edit":false`) {
		t.Fatalf("member list: %d %s", w.Code, w.Body)
	}
	w = chatCommandsRequest(s, tokens[1], "POST", path+"/"+created.ID+"/reveal", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Bearer s3cret") {
		t.Fatalf("member reveal: %d %s", w.Code, w.Body)
	}

	if w := chatCommandsRequest(s, tokens[1], "PUT", path+"/"+created.ID, `{"name":"Tools","url":"http://evil/mcp"}`); w.Code != 404 {
		t.Fatalf("foreign update: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[1], "DELETE", path+"/"+created.ID, ""); w.Code != 404 {
		t.Fatalf("foreign delete: %d %s", w.Code, w.Body)
	}
	if w := chatCommandsRequest(s, tokens[1], "POST", path, `{"name":"tools","url":"http://127.0.0.1:1/mcp"}`); w.Code != 409 {
		t.Fatalf("name conflict: %d %s", w.Code, w.Body)
	}

	// The sentinel keeps the stored header value.
	w = chatCommandsRequest(s, tokens[0], "PUT", path+"/"+created.ID, `{"name":"Tools","url":"http://127.0.0.1:4000/mcp","headers":{"Authorization":"***"}}`)
	if w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	w = chatCommandsRequest(s, tokens[0], "POST", path+"/"+created.ID+"/reveal", "")
	if !strings.Contains(w.Body.String(), "Bearer s3cret") {
		t.Fatalf("header not preserved: %s", w.Body)
	}

	if w := chatCommandsRequest(s, tokens[0], "DELETE", path+"/"+created.ID, ""); w.Code != 204 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
}
