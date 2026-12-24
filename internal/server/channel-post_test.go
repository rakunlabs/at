package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

func channelFileStorage(t *testing.T, sc *channelScenario) {
	t.Helper()
	if _, err := sc.f.store.SaveStorageSettings(t.Context(), service.StorageSettings{
		Version: 1, Backend: service.StorageBackendFilesystem, Filesystem: service.StorageFilesystemSettings{Root: t.TempDir()},
	}); err != nil {
		t.Fatal(err)
	}
}

// Files a run leaves in its work directory are attached to its answer, and
// the tools it used are listed on it.
func TestChannelAnswerDeliversFilesAndSteps(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "maker")
	channelFileStorage(t, sc)
	sc.llm.scripts["ROLE=maker"] = []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{{ID: "c1", Name: "channel_notes_update", Arguments: map[string]any{"content": "made a chart"}}},
			InlineImages: []service.InlineImage{{MimeType: "image/png", Data: pngBase64(t)}}},
		{Content: "Here is the chart.", Finished: true},
	}
	_, runs := sc.post(t, "@maker draw it", "", "maker")
	answer := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	if answer.Status != service.ChannelMessagePosted || len(answer.Attachments) != 1 || answer.Attachments[0].ContentType != "image/png" {
		t.Fatalf("answer: %+v", answer)
	}
	if w := getChannelFile(sc.browser, sc.f.s, sc.ch.ID, answer.Attachments[0].ID); w.Code != http.StatusOK || w.Body.Len() == 0 {
		t.Fatalf("download: %d", w.Code)
	}
	if len(answer.Steps) != 1 || answer.Steps[0].Tool != "channel_notes_update" || answer.Steps[0].Status != service.ChannelStepOK {
		t.Fatalf("steps: %+v", answer.Steps)
	}
	// The run directory is gone once delivered.
	left, _ := filepath.Glob(filepath.Join(sc.f.s.taskWorkspaceBase(), "workspaces", sc.f.workspace, chatArtifactDirName, "*"))
	if len(left) != 0 {
		t.Fatalf("run directories left: %v", left)
	}
}

func TestChannelRunFilesDeliver(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic)
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		full := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(full), 0o700)
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("out/report.txt", "42")
	write(".tmp/scratch.txt", "no")
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("key"), 0o600)
	_ = os.Symlink(secret, filepath.Join(dir, "link.txt"))

	// Without storage the answer says what is missing.
	text, files := (&channelRunFiles{dir: dir}).deliver(sc.browser, sc.f.s, sc.ch.ID, "Done.")
	if len(files) != 0 || !strings.Contains(text, "Not attached: report.txt") {
		t.Fatalf("no storage: %q %+v", text, files)
	}
	write("out/report.txt", "42")
	write(".tmp/scratch.txt", "no")
	_ = os.Symlink(secret, filepath.Join(dir, "link.txt"))
	channelFileStorage(t, sc)
	text, files = (&channelRunFiles{dir: dir}).deliver(sc.browser, sc.f.s, sc.ch.ID, "Saved "+dir+"/out/report.txt")
	if len(files) != 1 || files[0].Name != "report.txt" || text != "Saved report.txt" {
		t.Fatalf("deliver: %q %+v", text, files)
	}
}

func TestChannelPostTool(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "helper")
	sc.llm.scripts["ROLE=helper"] = []*service.LLMResponse{{Content: "On it.", Finished: true}}
	other, err := sc.f.store.CreateChannel(sc.browser, service.Channel{Kind: service.ChannelPublic, Name: "alerts"}, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: sc.agents["helper"].ID}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := workflow.ContextWithWorkflowTrace(sc.f.ctx, "wf1", "Nightly")
	post := func(args map[string]any) workflow.ChannelPostResult {
		t.Helper()
		raw, err := sc.f.s.execChannelPost(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		var out workflow.ChannelPostResult
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := post(map[string]any{"channel": "#Team", "content": "@helper the deploy failed"})
	msg, err := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, out.MessageID)
	if err != nil || msg.Via == nil || msg.Via.Kind != "workflow" || msg.Via.Name != "Nightly" || len(msg.Mentions) != 1 {
		t.Fatalf("message: %+v %v", msg, err)
	}
	// The mentioned agent answers, told that automation wrote the message.
	replies := 0
	for i := 0; i < 20 && replies < 2; i++ {
		replies = len(sc.settle(t, out.MessageID))
	}
	if replies != 2 || sc.llm.count("ROLE=helper") != 1 {
		t.Fatalf("agent did not answer: %d messages", replies)
	}
	var seen strings.Builder
	sc.llm.mu.Lock()
	for _, m := range sc.llm.last["ROLE=helper"] {
		text, _ := m.Content.(string)
		seen.WriteString(text)
	}
	sc.llm.mu.Unlock()
	if !strings.Contains(seen.String(), "posted automatically by the workflow \"Nightly\"") {
		t.Fatalf("prompt: %s", seen.String())
	}

	// From a channel answer: other channels only, and no agent is started.
	ctx = contextWithChannelRun(sc.f.ctx, channelRunInfo{channelID: sc.ch.ID})
	if _, err := sc.f.s.execChannelPost(ctx, map[string]any{"channel": "team", "content": "x"}); err == nil {
		t.Fatal("posted into the channel being answered")
	}
	out = post(map[string]any{"channel": other.ID, "content": "@helper look"})
	if out.Note == "" || sc.llm.count("ROLE=helper") != 1 {
		t.Fatalf("a channel answer started an agent: %+v", out)
	}

	// A private channel the account is not in reads as unknown.
	member, _, err := sc.f.store.ResolveWorkspaceAccess(t.Context(), sc.f.workspace, sc.f.member, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sc.f.store.CreateChannel(service.WithAccessPrincipal(t.Context(), member), service.Channel{Kind: service.ChannelPrivate, Name: "hidden"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sc.f.s.execChannelPost(sc.f.ctx, map[string]any{"channel": "hidden", "content": "x"}); err == nil || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("private channel: %v", err)
	}
	if _, err := sc.f.s.execChannelPost(t.Context(), map[string]any{"channel": "team", "content": "x"}); err == nil {
		t.Fatal("posted without a bound run")
	}
}

func pngBase64(t *testing.T) string {
	t.Helper()
	return base64.StdEncoding.EncodeToString(testPNG(t))
}
