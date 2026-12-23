package nodes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// probe is a step that reports how many copies of it run at the same time.
type probe struct {
	running, peak, calls atomic.Int32
}

var loopProbe atomic.Pointer[probe]

type probeNode struct{ node service.WorkflowNode }

func init() {
	service.RegisterExecutionCapability("node", "test_probe", false)
	workflow.RegisterNodeType("test_probe", func(n service.WorkflowNode) (workflow.Noder, error) { return probeNode{n}, nil })
}
func (probeNode) Type() string                                       { return "test_probe" }
func (probeNode) Validate(context.Context, *workflow.Registry) error { return nil }
func (n probeNode) Run(ctx context.Context, _ *workflow.Registry, inputs map[string]any) (workflow.NodeResult, error) {
	p := loopProbe.Load()
	p.calls.Add(1)
	now := p.running.Add(1)
	defer p.running.Add(-1)
	for {
		peak := p.peak.Load()
		if now <= peak || p.peak.CompareAndSwap(peak, now) {
			break
		}
	}
	value := inputs["data"]
	item, isMap := value.(map[string]any)
	if isMap {
		value = item["v"]
	}
	index, _ := item["index"].(int)
	delay := 10 * time.Millisecond
	if ms, ok := n.node.Data["sleep"].(int); ok {
		delay = time.Duration(ms) * time.Millisecond
	} else {
		// Later items finish first, so order cannot come from timing.
		delay += time.Duration(12-min(index, 12)) * time.Millisecond
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(delay):
	}
	if item["fail"] == true {
		return nil, errors.New("item broke")
	}
	// Writing to the input must never affect other items or steps.
	if item != nil {
		item["touched"] = true
	}
	return workflow.NewResult(map[string]any{"data": value}), nil
}

func edge(source, sourceHandle, target, targetHandle string) service.WorkflowEdge {
	return service.WorkflowEdge{Source: source, SourceHandle: sourceHandle, Target: target, TargetHandle: targetHandle}
}

func collectGraph(loop map[string]any) service.WorkflowGraph {
	if loop["expression"] == nil {
		loop["expression"] = "data.items"
	}
	return service.WorkflowGraph{Nodes: []service.WorkflowNode{
		{ID: "in", Type: "input"}, {ID: "loop", Type: "loop", Data: loop}, {ID: "work", Type: "test_probe"},
		{ID: "collect", Type: "collect"}, {ID: "out", Type: "output", Data: map[string]any{"fields": []any{map[string]any{"name": "results"}, map[string]any{"name": "failures"}, map[string]any{"name": "count"}}}},
	}, Edges: []service.WorkflowEdge{
		edge("in", "data", "loop", "data"), edge("loop", "item", "work", "data"), edge("work", "data", "collect", "item"),
		edge("collect", "data", "out", "results"), edge("collect", "errors", "out", "failures"), edge("collect", "count", "out", "count"),
	}}
}

func runGraph(t *testing.T, graph service.WorkflowGraph, inputs map[string]any) (*workflow.RunResult, error) {
	t.Helper()
	loopProbe.Store(&probe{})
	return workflow.NewEngineWithDependencies(workflow.Dependencies{}).Run(executiontest.Context(t), graph, inputs, []string{"in"}, nil)
}

func outputJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCollectWaitsForEveryItemInOrder(t *testing.T) {
	items := make([]any, 25)
	want := make([]string, 25)
	for i := range items {
		items[i], want[i] = map[string]any{"v": fmt.Sprint(i)}, fmt.Sprintf("%q", fmt.Sprint(i))
	}
	for _, tt := range []struct {
		name  string
		limit any
		peak  int32
	}{{"default limit", nil, workflow.DefaultFanOutConcurrency}, {"configured limit", float64(3), 3}, {"one at a time", float64(1), 1}} {
		t.Run(tt.name, func(t *testing.T) {
			loop := map[string]any{}
			if tt.limit != nil {
				loop["concurrency"] = tt.limit
			}
			result, err := runGraph(t, collectGraph(loop), map[string]any{"items": items})
			if err != nil {
				t.Fatal(err)
			}
			if got := outputJSON(t, result.Outputs["results"]); got != "["+strings.Join(want, ",")+"]" {
				t.Fatalf("results = %s", got)
			}
			if result.Outputs["count"] != 25 {
				t.Fatalf("count = %v", result.Outputs["count"])
			}
			if peak := loopProbe.Load().peak.Load(); peak != tt.peak {
				t.Fatalf("%d items ran at once, want %d", peak, tt.peak)
			}
		})
	}
}

func TestLoopItemFailures(t *testing.T) {
	inputs := map[string]any{"items": []any{
		map[string]any{"v": "a"}, map[string]any{"v": "b", "fail": true}, map[string]any{"v": "c"},
	}}
	t.Run("stop fails the run", func(t *testing.T) {
		_, err := runGraph(t, collectGraph(map[string]any{"concurrency": float64(1)}), inputs)
		if id, _ := workflow.FailedNode(err); id != "work" {
			t.Fatalf("err = %v", err)
		}
		if calls := loopProbe.Load().calls.Load(); calls != 2 {
			t.Fatalf("%d items ran after the failure", calls-2)
		}
	})
	t.Run("continue reports the item", func(t *testing.T) {
		result, err := runGraph(t, collectGraph(map[string]any{"on_item_error": "continue"}), inputs)
		if err != nil {
			t.Fatal(err)
		}
		if got := outputJSON(t, result.Outputs["results"]); got != `["a","c"]` {
			t.Fatalf("results = %s", got)
		}
		failures := outputJSON(t, result.Outputs["failures"])
		if !strings.Contains(failures, `"index":1`) || !strings.Contains(failures, "item broke") || !strings.Contains(failures, `"node_id":"work"`) {
			t.Fatalf("failures = %s", failures)
		}
		if result.HandledErrorCount != 1 || result.HandledErrors[0].NodeID != "work" {
			t.Fatalf("handled = %+v", result.HandledErrors)
		}
	})
}

func TestCollectEmptyAndSkippedLoops(t *testing.T) {
	result, err := runGraph(t, collectGraph(map[string]any{}), map[string]any{"items": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	if got := outputJSON(t, result.Outputs); got != `{"count":0,"failures":[],"results":[]}` {
		t.Fatalf("empty list = %s", got)
	}
	result, err = runGraph(t, collectGraph(map[string]any{}), map[string]any{})
	if err != nil || len(result.Outputs) != 0 {
		t.Fatalf("a Loop without a list must skip Collect: %v %v", result, err)
	}
}

func TestCollectNestedLoops(t *testing.T) {
	graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{
		{ID: "in", Type: "input"}, {ID: "outer", Type: "loop", Data: map[string]any{"expression": "data.items"}},
		{ID: "inner", Type: "loop", Data: map[string]any{"expression": "data"}}, {ID: "work", Type: "test_probe"},
		{ID: "c1", Type: "collect"}, {ID: "c2", Type: "collect"}, {ID: "out", Type: "output"},
	}, Edges: []service.WorkflowEdge{
		edge("in", "data", "outer", "data"), edge("outer", "item", "inner", "data"), edge("inner", "item", "work", "data"),
		edge("work", "data", "c1", "item"), edge("c1", "data", "c2", "item"), edge("c2", "data", "out", "input"),
	}}
	result, err := runGraph(t, graph, map[string]any{"items": []any{[]any{"a", "b"}, []any{}, []any{"c"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := outputJSON(t, result.Outputs); got != `{"input":[["a","b"],[],["c"]]}` {
		t.Fatalf("nested = %s", got)
	}
}

func TestCollectWiringIsValidated(t *testing.T) {
	base := func() service.WorkflowGraph { return collectGraph(map[string]any{}) }
	tests := []struct {
		name string
		edit func(*service.WorkflowGraph)
		want string
	}{
		{"outside a loop", func(g *service.WorkflowGraph) {
			g.Edges = []service.WorkflowEdge{edge("in", "data", "collect", "item")}
		}, "after a Loop"},
		{"item and results together", func(g *service.WorkflowGraph) {
			g.Nodes = append(g.Nodes, service.WorkflowNode{ID: "both", Type: "merge"})
			g.Edges = append(g.Edges, edge("work", "data", "both", "left"), edge("collect", "data", "both", "right"))
		}, "collected results"},
		{"input from outside the loop", func(g *service.WorkflowGraph) {
			g.Edges = append(g.Edges, edge("in", "data", "collect", "item"))
		}, "same Loop"},
		{"bad concurrency", func(g *service.WorkflowGraph) { g.Nodes[1].Data["concurrency"] = float64(500) }, "between 1 and 50"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			graph := base()
			tt.edit(&graph)
			_, err := runGraph(t, graph, map[string]any{"items": []any{"a"}})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if loopProbe.Load().calls.Load() != 0 {
				t.Fatal("steps ran before validation")
			}
		})
	}
}

// Two collected Loops may be merged: each delivers one list.
func TestMergeAcceptsCollectedLoops(t *testing.T) {
	graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{
		{ID: "in", Type: "input"}, {ID: "a", Type: "loop", Data: map[string]any{"expression": "data.a"}}, {ID: "b", Type: "loop", Data: map[string]any{"expression": "data.b"}},
		{ID: "wa", Type: "test_probe"}, {ID: "wb", Type: "test_probe"}, {ID: "ca", Type: "collect"}, {ID: "cb", Type: "collect"}, {ID: "merge", Type: "merge"}, {ID: "out", Type: "output"},
	}, Edges: []service.WorkflowEdge{
		edge("in", "data", "a", "data"), edge("in", "data", "b", "data"), edge("a", "item", "wa", "data"), edge("b", "item", "wb", "data"),
		edge("wa", "data", "ca", "item"), edge("wb", "data", "cb", "item"), edge("ca", "data", "merge", "left"), edge("cb", "data", "merge", "right"), edge("merge", "data", "out", "input"),
	}}
	for _, parallel := range []bool{false, true} {
		graph.Settings = &service.WorkflowSettings{Parallel: parallel}
		result, err := runGraph(t, graph, map[string]any{"a": []any{1, 2}, "b": []any{3}})
		if err != nil {
			t.Fatal(err)
		}
		if got := outputJSON(t, result.Outputs); got != `{"input":[1,2,3]}` {
			t.Fatalf("merged = %s", got)
		}
	}
}

func TestParallelStepsAndTimeLimit(t *testing.T) {
	graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{{ID: "in", Type: "input"}, {ID: "out", Type: "output"}}}
	for i := range 4 {
		id := fmt.Sprintf("s%d", i)
		graph.Nodes = append(graph.Nodes, service.WorkflowNode{ID: id, Type: "test_probe", Data: map[string]any{"sleep": 60}})
		graph.Edges = append(graph.Edges, edge("in", "data", id, "data"))
	}
	graph.Edges = append(graph.Edges, edge("s0", "data", "out", "input"))
	shared := map[string]any{"v": "x"}
	if _, err := runGraph(t, graph, shared); err != nil || loopProbe.Load().peak.Load() != 1 {
		t.Fatalf("default runs must stay serial: %v peak=%d", err, loopProbe.Load().peak.Load())
	}
	graph.Settings = &service.WorkflowSettings{Parallel: true}
	if _, err := runGraph(t, graph, shared); err != nil || loopProbe.Load().peak.Load() != 4 {
		t.Fatalf("parallel: %v peak=%d", err, loopProbe.Load().peak.Load())
	}

	graph.Settings = &service.WorkflowSettings{TimeoutSeconds: 1}
	for i := range graph.Nodes {
		if graph.Nodes[i].Type == "test_probe" {
			graph.Nodes[i].Data["sleep"] = 5000
		}
	}
	started := time.Now()
	_, err := runGraph(t, graph, shared)
	if !errors.Is(err, workflow.ErrRunTimeout) || errors.Is(err, context.Canceled) || time.Since(started) > 3*time.Second {
		t.Fatalf("time limit: %v after %s", err, time.Since(started))
	}
	graph.Settings.TimeoutSeconds = -1
	if _, err := runGraph(t, graph, shared); err == nil {
		t.Fatal("negative time limit accepted")
	}
}

func TestWorkflowCallingItselfStops(t *testing.T) {
	loopProbe.Store(&probe{})
	graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{
		{ID: "in", Type: "input"}, {ID: "work", Type: "test_probe", Data: map[string]any{"sleep": 0}}, {ID: "self", Type: "workflow_call", Data: map[string]any{"workflow_id": "wf"}},
	}, Edges: []service.WorkflowEdge{edge("in", "data", "work", "data"), edge("in", "data", "self", "inputs")}}
	e := workflow.NewEngineWithDependencies(workflow.Dependencies{WorkflowLookup: func(context.Context, string) (*service.Workflow, error) {
		return &service.Workflow{ID: "wf", Graph: graph}, nil
	}})
	_, err := e.Run(executiontest.Context(t), graph, nil, []string{"in"}, nil)
	if !errors.Is(err, workflow.ErrWorkflowDepth) {
		t.Fatalf("err = %v", err)
	}
	if calls := loopProbe.Load().calls.Load(); calls > 10 {
		t.Fatalf("ran %d levels", calls)
	}
}

func TestWorkflowCallNeverRunsTheDraft(t *testing.T) {
	active := 3
	e := workflow.NewEngineWithDependencies(workflow.Dependencies{
		WorkflowLookup: func(context.Context, string) (*service.Workflow, error) {
			return &service.Workflow{ID: "wf", ActiveVersion: &active, Graph: service.WorkflowGraph{Nodes: []service.WorkflowNode{{ID: "i", Type: "input"}}}}, nil
		},
		VersionLookup: func(context.Context, string) (*service.WorkflowGraph, error) { return nil, errors.New("database down") },
	})
	graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{{ID: "in", Type: "input"}, {ID: "call", Type: "workflow_call", Data: map[string]any{"workflow_id": "wf"}}}, Edges: []service.WorkflowEdge{edge("in", "data", "call", "inputs")}}
	if _, err := e.Run(executiontest.Context(t), graph, nil, []string{"in"}, nil); err == nil || !strings.Contains(err.Error(), "database down") {
		t.Fatalf("err = %v", err)
	}
}

func TestDurableLoopIsOneCheckpointedStep(t *testing.T) {
	graph := collectGraph(map[string]any{})
	graph.Nodes = append(graph.Nodes, service.WorkflowNode{ID: "wait", Type: "wait", Data: map[string]any{"mode": "approval", "expires_seconds": 60}}, service.WorkflowNode{ID: "sum", Type: "aggregate", Data: map[string]any{"operation": "count"}}, service.WorkflowNode{ID: "out2", Type: "output"})
	graph.Edges = append(graph.Edges[:3:3], edge("collect", "data", "wait", "data"), edge("wait", "data", "sum", "data"), edge("sum", "data", "out2", "input"))
	loopProbe.Store(&probe{})
	var checkpoint service.WorkflowCheckpoint
	status := ""
	save := func(value service.WorkflowCheckpoint, next string) error {
		b, err := json.Marshal(value)
		if err != nil {
			return err
		}
		checkpoint, status = service.WorkflowCheckpoint{}, next
		return json.Unmarshal(b, &checkpoint)
	}
	run := func(resume bool) (*workflow.RunResult, error) {
		return workflow.NewEngineWithDependencies(workflow.Dependencies{}).RunDurable(executiontest.Context(t), graph, map[string]any{"items": []any{"a", "b", "c"}}, []string{"in"}, checkpoint, resume, save)
	}
	if _, err := run(false); err != nil || status != "waiting" || loopProbe.Load().calls.Load() != 3 {
		t.Fatalf("before wait: %v %s calls=%d", err, status, loopProbe.Load().calls.Load())
	}
	result, err := run(true)
	if err != nil || status != "completed" || loopProbe.Load().calls.Load() != 3 {
		t.Fatalf("resume: %v %s calls=%d", err, status, loopProbe.Load().calls.Load())
	}
	if got := outputJSON(t, result.Outputs); got != `{"input":{"count":3,"value":3}}` {
		t.Fatalf("outputs = %s", got)
	}

	inside := collectGraph(map[string]any{})
	inside.Nodes[2] = service.WorkflowNode{ID: "work", Type: "wait", Data: map[string]any{"seconds": 1}}
	if err := workflow.ValidateDurableGraph(inside, []string{"in"}); err == nil || !strings.Contains(err.Error(), "inside a Loop") {
		t.Fatalf("wait inside loop: %v", err)
	}
}

// A crash between a finished Loop and its Collect step must not lose results.
func TestDurableLoopResultsSurviveRestart(t *testing.T) {
	graph := collectGraph(map[string]any{})
	loopProbe.Store(&probe{})
	var kept service.WorkflowCheckpoint
	stop := errors.New("process died")
	_, err := workflow.NewEngineWithDependencies(workflow.Dependencies{}).RunDurable(executiontest.Context(t), graph, map[string]any{"items": []any{"a", "b"}}, []string{"in"}, service.WorkflowCheckpoint{}, false, func(cp service.WorkflowCheckpoint, _ string) error {
		if cp.InFlight == "collect" {
			return stop
		}
		b, _ := json.Marshal(cp)
		kept = service.WorkflowCheckpoint{}
		return json.Unmarshal(b, &kept)
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	result, err := workflow.NewEngineWithDependencies(workflow.Dependencies{}).RunDurable(executiontest.Context(t), graph, nil, []string{"in"}, kept, false, func(service.WorkflowCheckpoint, string) error { return nil })
	if err != nil || loopProbe.Load().calls.Load() != 2 {
		t.Fatalf("resume: %v calls=%d", err, loopProbe.Load().calls.Load())
	}
	if got := outputJSON(t, result.Outputs["results"]); got != `["a","b"]` {
		t.Fatalf("results = %s", got)
	}
}
