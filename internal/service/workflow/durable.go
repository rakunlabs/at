package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

type WaitRequest struct {
	Mode           string
	Seconds        int
	ExpiresSeconds int
	Prompt         string
}

type NodeResultWait interface {
	NodeResult
	WaitRequest() WaitRequest
}

type waitResult struct {
	data    map[string]any
	request WaitRequest
}

func (r *waitResult) Data() map[string]any     { return r.data }
func (r *waitResult) WaitRequest() WaitRequest { return r.request }
func NewWaitResult(data map[string]any, request WaitRequest) NodeResultWait {
	return &waitResult{data: data, request: request}
}

func HasDurableWait(graph service.WorkflowGraph, entries []string) bool {
	reachable := reachableNodes(entries, graph.Nodes, graph.Edges)
	for _, node := range graph.Nodes {
		if reachable[node.ID] && node.Type == "wait" {
			return true
		}
	}
	return false
}

// RunsDurable reports whether a workflow run must be started as a durable
// execution: it waits, or it is set to survive restarts. A caller that waits
// for the result (sync) gets an ordinary run unless the workflow has a Wait.
func RunsDurable(graph service.WorkflowGraph, entries []string, sync bool) bool {
	return HasDurableWait(graph, entries) || (!sync && graph.Settings != nil && graph.Settings.Durable)
}

// Durable execution checkpoints the serial DAG, including conditional
// branches. A Loop with everything it runs per item is one checkpointed step.
func ValidateDurableGraph(graph service.WorkflowGraph, entries []string) error {
	ids := make(map[string]bool)
	for _, node := range graph.Nodes {
		if strings.TrimSpace(node.ID) == "" || len(node.ID) > 256 || ids[node.ID] {
			return fmt.Errorf("durable workflows require unique nonempty node IDs up to 256 bytes")
		}
		ids[node.ID] = true
	}
	reachable := reachableNodes(entries, graph.Nodes, graph.Edges)
	if len(reachable) == 0 {
		return fmt.Errorf("durable workflow requires an Input entry point")
	}
	if len(reachable) > 240 {
		return fmt.Errorf("durable workflow exceeds 240 reachable nodes")
	}
	order, err := topoSort(reachable, graph.Edges)
	if err != nil {
		return err
	}
	plan, err := planLoops(graph, order, reachable)
	if err != nil {
		return err
	}
	for _, node := range graph.Nodes {
		if reachable[node.ID] && node.Type == "wait" && len(plan.scope[node.ID]) > 0 {
			return fmt.Errorf("%s: a Wait step cannot run inside a Loop; place it before the Loop or after a Collect step", rawNodeRef(node))
		}
	}
	return nil
}

// durableOrder is a topological order in which everything a Loop body reads
// from outside comes before the Loop, so the whole body can run at once.
func durableOrder(graph service.WorkflowGraph, reachable map[string]bool, states map[string]*nodeState, plan *loopPlan) ([]string, error) {
	edges := append([]service.WorkflowEdge(nil), graph.Edges...)
	for _, node := range graph.Nodes {
		if !reachable[node.ID] || node.Type != loopNodeType || len(plan.scope[node.ID]) > 0 {
			continue
		}
		body := plan.loopBody(node.ID, states)
		for id := range body {
			for _, conns := range states[id].inputs {
				for _, conn := range conns {
					if conn.nodeID != node.ID && !body[conn.nodeID] {
						edges = append(edges, service.WorkflowEdge{Source: conn.nodeID, Target: node.ID})
					}
				}
			}
		}
		for _, id := range plan.collectors[node.ID] {
			edges = append(edges, service.WorkflowEdge{Source: node.ID, Target: id})
		}
	}
	return topoSort(reachable, edges)
}

// checkpointLoop stores a finished Loop for its Collect steps.
func checkpointLoop(results *loopResults) service.WorkflowNodeCheckpoint {
	collected := make(map[string]any, len(results.collected))
	for id, items := range results.collected {
		collected[id] = items
	}
	return service.WorkflowNodeCheckpoint{Kind: "loop", Data: map[string]any{"collected": collected, "errors": results.errors, "total": results.total}}
}

func restoreLoop(data map[string]any) *loopResults {
	results := &loopResults{collected: map[string][]any{}}
	if collected, ok := data["collected"].(map[string]any); ok {
		for id, items := range collected {
			results.collected[id], _ = items.([]any)
		}
	}
	results.errors, _ = data["errors"].([]any)
	switch total := data["total"].(type) {
	case float64:
		results.total = int(total)
	case int:
		results.total = total
	}
	return results
}

// PortableJSON refuses streams, functions and structs instead of silently
// serializing their implementation details as {}. Durable data must be JSON.
func PortableJSON(value any) error {
	var check func(reflect.Value, int) error
	check = func(v reflect.Value, depth int) error {
		if depth > 64 {
			return fmt.Errorf("durable data exceeds 64 levels or contains a cycle")
		}
		if !v.IsValid() {
			return nil
		}
		if v.Kind() == reflect.Interface {
			return check(v.Elem(), depth+1)
		}
		switch v.Kind() {
		case reflect.Map:
			if v.Type().Key().Kind() != reflect.String {
				return fmt.Errorf("durable objects require string keys")
			}
			it := v.MapRange()
			for it.Next() {
				if !utf8.ValidString(it.Key().String()) {
					return fmt.Errorf("durable object keys must be valid UTF-8")
				}
				if err := check(it.Value(), depth+1); err != nil {
					return err
				}
			}
		case reflect.Array, reflect.Slice:
			if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
				return fmt.Errorf("durable data requires a base64 string or artifact reference instead of raw bytes")
			}
			for i := 0; i < v.Len(); i++ {
				if err := check(v.Index(i), depth+1); err != nil {
					return err
				}
			}
		case reflect.String:
			if !utf8.ValidString(v.String()) {
				return fmt.Errorf("durable strings must be valid UTF-8")
			}
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		default:
			return fmt.Errorf("durable data cannot contain %s values; use JSON or artifact references", v.Kind())
		}
		return nil
	}
	if err := check(reflect.ValueOf(value), 0); err != nil {
		return err
	}
	_, err := json.Marshal(value)
	return err
}

// RunDurable never replays an in-flight step. The save callback must durably
// acknowledge the pre-step marker before any external side effect is allowed.
func (e *Engine) RunDurable(ctx context.Context, graph service.WorkflowGraph, inputs map[string]any, entries []string, checkpoint service.WorkflowCheckpoint, resume bool, save func(service.WorkflowCheckpoint, string) error) (_ *RunResult, runErr error) {
	if save == nil {
		return nil, fmt.Errorf("durable checkpoint store is required")
	}
	if err := ValidateDurableGraph(graph, entries); err != nil {
		return nil, err
	}
	if err := PortableJSON(inputs); err != nil {
		return nil, err
	}
	if checkpoint.Version == 0 {
		checkpoint.Version = 1
	}
	if checkpoint.Version != 1 {
		return nil, fmt.Errorf("unsupported workflow checkpoint version %d", checkpoint.Version)
	}
	if checkpoint.InFlight != "" {
		return nil, fmt.Errorf("step %q was interrupted; its side effects are uncertain and it will not be replayed", checkpoint.InFlight)
	}
	if checkpoint.Nodes == nil {
		checkpoint.Nodes = make(map[string]service.WorkflowNodeCheckpoint)
	}
	if checkpoint.Outputs == nil {
		checkpoint.Outputs = make(map[string]any)
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "execution.run"}); err != nil {
		return nil, err
	}
	if checkpoint.Waiting != nil {
		if !resume {
			return &RunResult{Outputs: checkpoint.Outputs}, nil
		}
		wait := checkpoint.Waiting
		checkpoint.Nodes[wait.NodeID] = service.WorkflowNodeCheckpoint{Kind: "result", Data: wait.Data}
		checkpoint.Waiting = nil
		if err := save(checkpoint, "running"); err != nil {
			return nil, err
		}
	}
	reg := NewRegistryWithDependencies(e.ensureDependencies(), inputs)
	reg.Dependencies = ScopeDependencies(ctx, *reg.Dependencies)
	reg.SetOutputs(checkpoint.Outputs)
	engine := *e
	engine.testPins = nil
	engine.resumeNodes = checkpoint.Nodes
	reg.engine = &engine
	outerCtx := ctx
	ctx, runSpan := startWorkflowRunSpan(ctx, reg.RecordObservation)
	defer func() { runSpan.finish(outerCtx, runErr) }()
	reachable := reachableNodes(entries, graph.Nodes, graph.Edges)
	for id := range reachable {
		if _, done := checkpoint.Nodes[id]; done {
			continue
		}
		for _, node := range graph.Nodes {
			if node.ID == id {
				if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "node", Name: node.Type}); err != nil {
					return nil, err
				}
			}
		}
	}
	order, err := topoSort(reachable, graph.Edges)
	if err != nil {
		return nil, err
	}
	plan, err := planLoops(graph, order, reachable)
	if err != nil {
		return nil, fmt.Errorf("durable graph validation: %w", err)
	}
	states, err := engine.parseGraph(ctx, graph, reg, reachable, plan)
	if err != nil {
		return nil, fmt.Errorf("durable graph validation: %w", err)
	}
	loopRun := engine.newGraphRun(graph, states, order, plan, func(map[string]any, error) {})
	order, err = durableOrder(graph, reachable, states, plan)
	if err != nil {
		return nil, err
	}
	loops := make(map[string]*loopResults)
	results := make(map[string]NodeResult)
	for id, saved := range checkpoint.Nodes {
		switch saved.Kind {
		case "result":
			results[id] = NewResult(saved.Data)
		case "selection":
			results[id] = NewSelectionResult(saved.Data, saved.Selection)
		case "loop":
			loops[id] = restoreLoop(saved.Data)
		case "skipped":
		default:
			return nil, fmt.Errorf("invalid checkpoint result kind for %q", id)
		}
	}
	for _, id := range order {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, done := checkpoint.Nodes[id]; done {
			continue
		}
		st := states[id]
		nodeInputs, active := engine.gatherInputs(id, states, results)
		if loop, ok := plan.collects[id]; ok {
			if active = loops[loop] != nil; active {
				nodeInputs = loops[loop].inputs(id)
			}
		}
		if !active {
			checkpoint.Nodes[id] = service.WorkflowNodeCheckpoint{Kind: "skipped"}
			if err := save(checkpoint, "running"); err != nil {
				return nil, err
			}
			continue
		}
		checkpoint.InFlight = id
		if err := save(checkpoint, "running"); err != nil {
			return nil, fmt.Errorf("persist step intent: %w", err)
		}
		result, stopped, err := engine.executeNode(ctx, st, reg, nodeInputs, func(map[string]any, error) {})
		if err != nil {
			return nil, err
		}
		if waiting, ok := result.(NodeResultWait); ok {
			if err := PortableJSON(waiting.Data()); err != nil {
				return nil, err
			}
			spec := waiting.WaitRequest()
			wait := &service.WorkflowWaitState{NodeID: id, Mode: spec.Mode, Prompt: spec.Prompt, Data: waiting.Data()}
			now := time.Now().UTC()
			if spec.Mode == "duration" {
				at := now.Add(time.Duration(spec.Seconds) * time.Second)
				wait.WakeAt = &at
			} else {
				at := now.Add(time.Duration(spec.ExpiresSeconds) * time.Second)
				wait.ExpiresAt = &at
			}
			checkpoint.Waiting, checkpoint.InFlight = wait, ""
			checkpoint.Outputs = reg.Outputs()
			if err := save(checkpoint, "waiting"); err != nil {
				return nil, fmt.Errorf("persist wait checkpoint: %w", err)
			}
			return &RunResult{Outputs: checkpoint.Outputs}, nil
		}
		entry := service.WorkflowNodeCheckpoint{Kind: "skipped"}
		if !stopped && result != nil {
			if fanOut, ok := result.(NodeResultFanOut); ok {
				// The body runs under the Loop's in-flight marker: a restart in
				// the middle blocks the run instead of repeating items.
				loop := &loopResults{}
				if len(fanOut.Items()) > 0 {
					group := &loopGroup{loop: id, items: fanOut.Items(), options: fanOutOptions(fanOut), body: plan.loopBody(id, states)}
					loop, err = loopRun.runLoop(ctx, group, results, reg)
					if err != nil {
						return nil, err
					}
					for member := range group.body {
						checkpoint.Nodes[member] = service.WorkflowNodeCheckpoint{Kind: "skipped"}
					}
				}
				entry = checkpointLoop(loop)
				if err := PortableJSON(entry.Data); err != nil {
					return nil, fmt.Errorf("checkpoint %s: %w", id, err)
				}
				checkpoint.Nodes[id], loops[id] = entry, loop
				checkpoint.Outputs, checkpoint.InFlight = reg.Outputs(), ""
				if err := save(checkpoint, "running"); err != nil {
					return nil, fmt.Errorf("persist completed loop: %w", err)
				}
				continue
			}
			if err := PortableJSON(result.Data()); err != nil {
				return nil, fmt.Errorf("checkpoint %s: %w", id, err)
			}
			entry.Kind, entry.Data = "result", result.Data()
			if selection, ok := result.(NodeResultSelection); ok {
				entry.Kind, entry.Selection = "selection", selection.Selection()
			}
			results[id] = result
		}
		checkpoint.Nodes[id] = entry
		checkpoint.Outputs, checkpoint.InFlight = reg.Outputs(), ""
		if err := save(checkpoint, "running"); err != nil {
			return nil, fmt.Errorf("persist completed step: %w", err)
		}
	}
	if err := save(checkpoint, "completed"); err != nil {
		return nil, err
	}
	return &RunResult{Outputs: checkpoint.Outputs}, nil
}
