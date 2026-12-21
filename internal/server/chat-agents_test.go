package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// TestDeveloperCodeMode checks which dev_* tools a code_execute script gets
// and that a command needing approval is refused instead of run.
func TestDeveloperCodeMode(t *testing.T) {
	inner := func(context.Context) (*service.CodeModeToolset, func(), error) {
		return &service.CodeModeToolset{
			Tools: []service.Tool{{Name: "web_url_read"}},
			Call: func(_ context.Context, name string, _ map[string]any) (string, error) {
				return "inner:" + name, nil
			},
		}, nil, nil
	}
	var ran []string
	exec := func(_ context.Context, name string, args map[string]any, project string) (developerToolResult, error) {
		ran = append(ran, name+"@"+project)
		if name == "dev_read_file" && args["path"] == "missing" {
			return developerToolResult{Error: "not found: missing"}, nil
		}
		return developerToolResult{Output: "ok " + name}, nil
	}
	names := func(set *service.CodeModeToolset) string {
		var out []string
		for _, tool := range set.Tools {
			out = append(out, tool.Name)
		}
		return strings.Join(out, ",")
	}

	// ask: files and Git, but no shell.
	set, _, err := withDeveloperCodeMode(inner, &codeModeDeveloper{Project: "at", Mode: "ask"}, exec)(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := names(set); !strings.Contains(got, "web_url_read") || !strings.Contains(got, "dev_read_file") || strings.Contains(got, "dev_bash,") || strings.Contains(got, "dev_bash_kill") {
		t.Fatalf("ask mode tools: %s", got)
	}
	if out, err := set.Call(t.Context(), "dev_read_file", map[string]any{"path": "x"}); err != nil || out != "ok dev_read_file" {
		t.Fatalf("read: %q %v", out, err)
	}
	if _, err := set.Call(t.Context(), "dev_read_file", map[string]any{"path": "missing"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("a tool error must reject: %v", err)
	}
	if _, err := set.Call(t.Context(), "dev_bash", map[string]any{"command": "ls"}); err == nil || !strings.Contains(err.Error(), "approval") {
		t.Fatalf("ask mode ran a command: %v", err)
	}
	if out, _ := set.Call(t.Context(), "web_url_read", nil); out != "inner:web_url_read" {
		t.Fatalf("other tools must pass through: %q", out)
	}

	// auto: safe commands run, risky ones are refused.
	set, _, _ = withDeveloperCodeMode(inner, &codeModeDeveloper{Project: "at", Mode: "auto"}, exec)(t.Context())
	if out, err := set.Call(t.Context(), "dev_bash", map[string]any{"command": "go test ./..."}); err != nil || out != "ok dev_bash" {
		t.Fatalf("auto safe command: %q %v", out, err)
	}
	if _, err := set.Call(t.Context(), "dev_bash", map[string]any{"command": "git push origin main"}); err == nil {
		t.Fatal("auto mode pushed from a script")
	}

	// all: everything runs.
	set, _, _ = withDeveloperCodeMode(inner, &codeModeDeveloper{Project: "at", Mode: "all"}, exec)(t.Context())
	if _, err := set.Call(t.Context(), "dev_bash", map[string]any{"command": "git push origin main"}); err != nil {
		t.Fatalf("allow all refused: %v", err)
	}
	if last := ran[len(ran)-1]; last != "dev_bash@at" {
		t.Fatalf("project not passed: %s", last)
	}

	// An MCP-only setup cannot discover or call file tools, even in allow-all mode.
	set, _, _ = withDeveloperCodeMode(inner, &codeModeDeveloper{MCPOnly: true, Mode: "all"}, exec, func(context.Context) []service.Tool { return []service.Tool{{Name: "dev_mcp_echo__echo"}} })(t.Context())
	if got := names(set); got != "web_url_read,dev_mcp_echo__echo" {
		t.Fatalf("MCP only: %s", got)
	}
	if _, err := set.Call(t.Context(), "dev_read_file", nil); err == nil {
		t.Fatal("MCP-only script reached files")
	}

	// No developer setup: the provider is unchanged.
	set, _, _ = withDeveloperCodeMode(inner, nil, exec)(t.Context())
	if got := names(set); got != "web_url_read" {
		t.Fatalf("without developer tools: %s", got)
	}
}

func TestChatAgentMessagesText(t *testing.T) {
	text := chatAgentMessagesText([]service.ChatAgentMessage{
		{FromConversationID: "c1", FromTitle: "Fix devfs", Body: "I am editing devfs.go"},
		{FromConversationID: "c2", Body: "done"},
	})
	if !strings.Contains(text, `[message from chat "Fix devfs" (c1)]`+"\nI am editing devfs.go") || !strings.Contains(text, `"Untitled" (c2)`) {
		t.Fatalf("text = %q", text)
	}
	if !strings.HasPrefix(chatAgentsPrompt(), "Other chats") || len(chatAgentToolDefs) != 2 {
		t.Fatal("agent tools missing")
	}
}

// TestRenderChatAgentPeers: finished chats must not look like colleagues.
// Working ones come first, stale idle ones are hidden unless asked for.
func TestRenderChatAgentPeers(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	peers := []service.ChatAgentPeer{
		{ID: "self", Title: "me", UpdatedAt: at(0)},
		{ID: "old", Title: "Finished last week", UpdatedAt: at(7 * 24 * time.Hour)},
		{ID: "recent", Title: "Idle this morning", UpdatedAt: at(3 * time.Hour)},
		{ID: "page", Title: "Open page", UpdatedAt: at(2 * time.Minute)},
		{ID: "bg", Title: "Background", Running: true, UpdatedAt: at(40 * time.Minute)},
	}
	out := renderChatAgentPeers(peers, "self", "at", false, now)
	if strings.Contains(out, "self\t") || strings.Contains(out, "old\t") {
		t.Fatalf("self or stale peer listed:\n%s", out)
	}
	bg, page, recent := strings.Index(out, "bg\trunning"), strings.Index(out, "page\tactive\t2m ago"), strings.Index(out, "recent\tidle\t3h ago")
	if bg < 0 || page < 0 || recent < 0 || !(bg < page && page < recent) {
		t.Fatalf("order/state wrong:\n%s", out)
	}
	if !strings.Contains(out, "1 idle chats older than 24 hours not shown") {
		t.Fatalf("hidden count missing:\n%s", out)
	}
	if all := renderChatAgentPeers(peers, "self", "at", true, now); !strings.Contains(all, "old\tidle\t7d ago") || strings.Contains(all, "not shown") {
		t.Fatalf("all=true:\n%s", all)
	}

	onlyIdle := renderChatAgentPeers(peers[:3], "self", "at", false, now)
	if !strings.Contains(onlyIdle, "None of these is working now") {
		t.Fatalf("idle-only note missing:\n%s", onlyIdle)
	}
	if none := renderChatAgentPeers(peers[:2], "self", "", false, now); !strings.HasPrefix(none, "No other chats are working on the whole space.") {
		t.Fatalf("empty:\n%s", none)
	}
}
