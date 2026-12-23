package workflow

import (
	"io"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
)

func TestRunLogSummarisesSteps(t *testing.T) {
	graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{
		characterizationWorkflowNode("root", "source", nil, map[string]any{"value": map[string]any{"password": "hunter2", "ok": "yes"}}),
		characterizationWorkflowNode("fan", "fan_out", nil, map[string]any{"items": []map[string]any{{"v": 1}, {"v": 2}}}),
		characterizationWorkflowNode("work", "pass", nil, nil),
	}, Edges: []service.WorkflowEdge{
		{Source: "root", SourceHandle: "output", Target: "fan", TargetHandle: "input"},
		{Source: "fan", SourceHandle: "item", Target: "work", TargetHandle: "input"},
	}}
	for _, capture := range []bool{false, true} {
		log := NewRunLog(capture)
		e := NewEngineWithDependencies(Dependencies{})
		e.SetRunLog(log)
		if _, err := e.Run(executiontest.Context(t), graph, nil, []string{"root"}, nil); err != nil {
			t.Fatal(err)
		}
		steps, data, _ := log.Result()
		if len(steps) != 3 || steps[2].NodeID != "work" || steps[2].Runs != 2 || steps[2].Status != "completed" {
			t.Fatalf("steps = %+v", steps)
		}
		if !capture {
			if len(data) != 0 {
				t.Fatalf("content kept without capture: %+v", data)
			}
			continue
		}
		got := string(data["root"].Output)
		if strings.Contains(got, "hunter2") || !strings.Contains(got, `"ok":"yes"`) {
			t.Fatalf("root output = %s", got)
		}
	}
}

func TestSnapshotRunDataRedactsHeaders(t *testing.T) {
	encoded, omitted := SnapshotRunData(map[string]any{
		"headers": map[string]string{"Authorization": "Bearer x", "Accept": "json"},
		"body":    NewReplayBody([]byte(`{"a":1}`)),
	})
	if omitted || strings.Contains(string(encoded), "Bearer") || !strings.Contains(string(encoded), `"Accept":"json"`) || !strings.Contains(string(encoded), `{\"a\":1}`) {
		t.Fatalf("snapshot = %s omitted=%v", encoded, omitted)
	}
}

func TestReplayBodyGivesEveryReaderTheWholeBody(t *testing.T) {
	inputs := map[string]any{"data": map[string]any{"body": NewReplayBody([]byte("hello"))}}
	for range 2 {
		copied := isolateInputs(inputs)["data"].(map[string]any)
		copied["extra"] = true
		b, err := io.ReadAll(copied["body"].(io.Reader))
		if err != nil || string(b) != "hello" {
			t.Fatalf("body = %q %v", b, err)
		}
	}
	if len(inputs["data"].(map[string]any)) != 1 {
		t.Fatal("isolated input shares its map")
	}
}
