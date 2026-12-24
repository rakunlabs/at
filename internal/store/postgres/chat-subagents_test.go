package postgres

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/doug-martin/goqu/v9"

	"github.com/rakunlabs/at/internal/service"
)

func TestChatSubagentRuns(t *testing.T) {
	p, ctx, w, owner := workspaceFixture(t)
	other := workspaceUser(t, p, "subagent-other")
	conversation := playgroundConversation(t, p, owner.ID)
	foreign := playgroundConversation(t, p, other.ID)

	run, err := p.CreateChatSubagentRun(ctx, service.ChatSubagentRun{
		ID: "sub_1", WorkspaceID: w.ID, OwnerUserID: owner.ID, ConversationID: conversation.ID,
		AgentName: "general", Description: "inspect", Task: "look", Model: "p/m",
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != service.ChatSubagentQueued || run.ConversationID != conversation.ID {
		t.Fatalf("created: %+v", run)
	}
	// Another account's conversation is never linked.
	stray, err := p.CreateChatSubagentRun(ctx, service.ChatSubagentRun{ID: "sub_2", WorkspaceID: w.ID, OwnerUserID: owner.ID, ConversationID: foreign.ID, AgentName: "general"})
	if err != nil || stray.ConversationID != "" {
		t.Fatalf("foreign conversation linked: %+v %v", stray, err)
	}

	// Spending accumulates per call.
	for _, u := range []service.ChatSubagentUsage{{ModelCalls: 1, InputTokens: 100, OutputTokens: 10, CostCents: 0.25}, {ModelCalls: 1, UnpricedCalls: 1, InputTokens: 50, OutputTokens: 5}} {
		if err := p.AddChatSubagentUsage(ctx, run.ID, u); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := p.GetChatSubagentRun(ctx, owner.ID, w.ID, run.ID); err != nil || got.ChatSubagentUsage != (service.ChatSubagentUsage{ModelCalls: 2, UnpricedCalls: 1, InputTokens: 150, OutputTokens: 15, CostCents: 0.25}) {
		t.Fatalf("spending: %+v %v", got, err)
	}

	// Ownership: other accounts and workspaces read not found.
	if _, err := p.GetChatSubagentRun(ctx, other.ID, w.ID, run.ID); !errors.Is(err, service.ErrChatSubagentNotFound) {
		t.Fatalf("foreign read: %v", err)
	}
	if _, err := p.GetChatSubagentRun(ctx, owner.ID, "other-ws", run.ID); !errors.Is(err, service.ErrChatSubagentNotFound) {
		t.Fatalf("other workspace read: %v", err)
	}
	if _, err := p.ListChatSubagentEvents(ctx, other.ID, w.ID, run.ID, 0, 10); !errors.Is(err, service.ErrChatSubagentNotFound) {
		t.Fatalf("foreign events: %v", err)
	}
	if err := p.RequestChatSubagentCancel(ctx, other.ID, w.ID, run.ID); !errors.Is(err, service.ErrChatSubagentNotFound) {
		t.Fatalf("foreign cancel: %v", err)
	}

	// Steps are numbered in order and move the activity line.
	if _, err := p.AppendChatSubagentEvent(ctx, run.ID, "tool_call", "read_file a.go", map[string]any{"name": "read_file"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.AppendChatSubagentEvent(ctx, run.ID, "tool_result", "", map[string]any{"result": "ok"}); err != nil {
		t.Fatal(err)
	}
	events, err := p.ListChatSubagentEvents(ctx, owner.ID, w.ID, run.ID, 0, 10)
	if err != nil || len(events) != 2 || events[0].Seq != 1 || events[1].Kind != "tool_result" || events[1].Data["result"] != "ok" {
		t.Fatalf("events: %+v %v", events, err)
	}
	if after, _ := p.ListChatSubagentEvents(ctx, owner.ID, w.ID, run.ID, 1, 10); len(after) != 1 || after[0].Seq != 2 {
		t.Fatalf("events after 1: %+v", after)
	}
	got, _ := p.GetChatSubagentRun(ctx, owner.ID, w.ID, run.ID)
	if got.EventCount != 2 || got.Activity != "read_file a.go" {
		t.Fatalf("counted: %+v", got)
	}

	// Cancellation is seen by the heartbeat.
	running := service.ChatSubagentRunning
	if err := p.UpdateChatSubagentRun(ctx, owner.ID, w.ID, run.ID, service.ChatSubagentUpdate{Status: &running, Started: true}); err != nil {
		t.Fatal(err)
	}
	if stop, err := p.HeartbeatChatSubagentRun(ctx, run.ID); err != nil || stop {
		t.Fatalf("heartbeat: %v %v", stop, err)
	}
	if err := p.RequestChatSubagentCancel(ctx, owner.ID, w.ID, run.ID); err != nil {
		t.Fatal(err)
	}
	if stop, _ := p.HeartbeatChatSubagentRun(ctx, run.ID); !stop {
		t.Fatal("cancel not reported")
	}

	// Outcome and history.
	done, result := service.ChatSubagentCompleted, "found it"
	history, _ := json.Marshal([]service.Message{{Role: "user", Content: "look"}, {Role: "assistant", Content: "found it"}})
	if err := p.UpdateChatSubagentRun(ctx, owner.ID, w.ID, run.ID, service.ChatSubagentUpdate{Status: &done, Result: &result, History: history, Completed: true}); err != nil {
		t.Fatal(err)
	}
	got, _ = p.GetChatSubagentRun(ctx, owner.ID, w.ID, run.ID)
	if got.Status != done || got.Result != result || got.CompletedAt == "" || len(got.History) == 0 {
		t.Fatalf("outcome: %+v", got)
	}

	// Listing by conversation excludes history; by IDs finds unlinked runs.
	list, err := p.ListChatSubagentRuns(ctx, owner.ID, w.ID, conversation.ID, nil)
	if err != nil || len(list) != 1 || list[0].ID != run.ID || list[0].History != nil {
		t.Fatalf("list: %+v %v", list, err)
	}
	if list, _ := p.ListChatSubagentRuns(ctx, other.ID, w.ID, conversation.ID, nil); len(list) != 0 {
		t.Fatalf("foreign list: %+v", list)
	}
	if err := p.LinkChatSubagentRuns(ctx, owner.ID, w.ID, conversation.ID, []string{stray.ID}); err != nil {
		t.Fatal(err)
	}
	if err := p.LinkChatSubagentRuns(ctx, owner.ID, w.ID, foreign.ID, []string{stray.ID}); !errors.Is(err, service.ErrPlaygroundNotFound) {
		t.Fatalf("link into foreign conversation: %v", err)
	}
	if list, _ := p.ListChatSubagentRuns(ctx, owner.ID, w.ID, conversation.ID, nil); len(list) != 2 {
		t.Fatalf("after link: %+v", list)
	}
	if err := p.MarkChatSubagentRunsReported(ctx, owner.ID, w.ID, []string{run.ID}); err != nil {
		t.Fatal(err)
	}
	if got, _ := p.GetChatSubagentRun(ctx, owner.ID, w.ID, run.ID); !got.Reported {
		t.Fatal("not marked reported")
	}
	// Claiming takes finished, unreported runs once; running ones stay.
	if _, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{"status": service.ChatSubagentCompleted, "reported": false}).
		Where(goqu.Ex{"id": run.ID}).Executor().ExecContext(ctx); err != nil {
		t.Fatal(err)
	}
	claimed, err := p.ClaimChatSubagentReports(ctx, owner.ID, w.ID, conversation.ID, nil)
	if err != nil || len(claimed) != 1 || claimed[0].ID != run.ID || !claimed[0].Reported {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	if again, err := p.ClaimChatSubagentReports(ctx, owner.ID, w.ID, conversation.ID, nil); err != nil || len(again) != 0 {
		t.Fatalf("second claim: %+v %v", again, err)
	}
	if foreign, _ := p.ClaimChatSubagentReports(ctx, "someone-else", w.ID, conversation.ID, nil); len(foreign) != 0 {
		t.Fatalf("foreign claim: %+v", foreign)
	}

	// A running row without a heartbeat is failed by the sweep.
	if _, err := p.goqu.Update(p.chatSubagentRuns()).Set(goqu.Record{"status": service.ChatSubagentRunning, "heartbeat_at": goqu.L("clock_timestamp() - interval '10 minutes'")}).
		Where(goqu.Ex{"id": stray.ID}).Executor().ExecContext(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := p.FailStaleChatSubagentRuns(ctx, 90); err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if got, _ := p.GetChatSubagentRun(ctx, owner.ID, w.ID, stray.ID); got.Status != service.ChatSubagentFailed || got.Error == "" {
		t.Fatalf("swept: %+v", got)
	}

	// Deleting the conversation removes its runs and their steps.
	if err := p.DeletePlaygroundConversation(ctx, owner.ID, conversation.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.GetChatSubagentRun(ctx, owner.ID, w.ID, run.ID); !errors.Is(err, service.ErrChatSubagentNotFound) {
		t.Fatalf("run survived its conversation: %v", err)
	}
}
