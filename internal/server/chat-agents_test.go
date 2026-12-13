package server

import (
	"context"
	"strings"
	"testing"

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
