package nodes

import (
	"context"
	"fmt"

	"github.com/dop251/goja"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// loopNode iterates over an array from the input data and fans out each
// item as a separate downstream branch. Uses Goja JS to extract the
// iterable from the input data.
//
// Config (node.Data):
//
//	"expression": string — JS expression returning an array (required)
//	                       e.g. "data.items", "data.results.filter(r => r.active)"
//	"concurrency":   number — items running at the same time (1-50, default 10)
//	"on_item_error": string — "stop" (default) fails the run with the first
//	                       failed item; "continue" runs the other items and
//	                       reports failures to Collect and run history
//
// Input ports:  "data" — upstream data exposed as `data` in JS
// Output ports: port 0 — each fan-out item is sent here
//
// Returns NodeResultFanOut. An empty array runs nothing per item but still
// lets a Collect step report an empty list; null or undefined stops the
// branch via ErrStopBranch.
type loopNode struct {
	expression  string
	concurrency int
	onItemError string
}

func init() {
	workflow.RegisterNodeType("loop", newLoopNode)
}

func newLoopNode(node service.WorkflowNode) (workflow.Noder, error) {
	expr, _ := node.Data["expression"].(string)

	n := &loopNode{expression: expr, concurrency: workflow.DefaultFanOutConcurrency, onItemError: "stop"}
	switch v := node.Data["concurrency"].(type) {
	case nil:
	case float64:
		if v != float64(int(v)) {
			return nil, fmt.Errorf("loop: 'concurrency' must be a whole number")
		}
		n.concurrency = int(v)
	case int:
		n.concurrency = v
	default:
		return nil, fmt.Errorf("loop: 'concurrency' must be a number")
	}
	if v, ok := node.Data["on_item_error"].(string); ok && v != "" {
		n.onItemError = v
	}
	return n, nil
}

func (n *loopNode) Type() string { return "loop" }

func (n *loopNode) Meta() workflow.NodeMeta {
	return workflow.NodeMeta{
		Type:        "loop",
		Label:       "Loop",
		Category:    "flow_control",
		Description: "Run the following steps once per array item, several at a time. Add a Collect step to continue once with all results",
		Inputs: []workflow.PortMeta{
			{Name: "data", Type: workflow.PortTypeData, Accept: []workflow.PortType{workflow.PortTypeText}, Label: "Data", Position: "left"},
		},
		Outputs: []workflow.PortMeta{
			{Name: "item", Type: workflow.PortTypeData, Label: "Item", Position: "right"},
		},
		Fields: []workflow.FieldMeta{
			{Name: "label", Type: "string", Required: true, Description: "Display name"},
			{Name: "expression", Type: "string", Required: true, Description: "JavaScript expression returning an array; access input as 'data'"},
			{Name: "concurrency", Type: "number", Default: workflow.DefaultFanOutConcurrency, Description: "Items running at the same time (1-50)"},
			{Name: "on_item_error", Type: "string", Default: "stop", Enum: []string{"stop", "continue"}, Description: "stop: the first failed item fails the run; continue: run the other items"},
		},
		Color: "violet",
	}
}

func (n *loopNode) Validate(_ context.Context, _ *workflow.Registry) error {
	if n.expression == "" {
		return fmt.Errorf("loop: 'expression' is required")
	}
	if n.concurrency < 1 || n.concurrency > workflow.MaxFanOutConcurrency {
		return fmt.Errorf("loop: 'concurrency' must be between 1 and %d", workflow.MaxFanOutConcurrency)
	}
	if n.onItemError != "stop" && n.onItemError != "continue" {
		return fmt.Errorf("loop: 'on_item_error' must be stop or continue")
	}
	return nil
}

func (n *loopNode) Run(ctx context.Context, reg *workflow.Registry, inputs map[string]any) (workflow.NodeResult, error) {
	vm := goja.New()
	defer workflow.InterruptOnDone(ctx, vm)()

	// Set up global helpers and wrap io.ReadCloser values (e.g. HTTP body).
	if err := workflow.SetupGojaVM(vm, withDataAlias(inputs), reg.VarLookup); err != nil {
		return nil, fmt.Errorf("loop: %w", err)
	}

	val, err := vm.RunString(n.expression)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("loop: expression error: %w", err)
	}

	// Export the JS value back to Go.
	exported := val.Export()
	if exported == nil {
		return nil, workflow.ErrStopBranch
	}

	// Convert to []map[string]any for fan-out items.
	var items []map[string]any

	switch v := exported.(type) {
	case []any:
		for i, item := range v {
			m := toMap(item, i)
			items = append(items, m)
		}
	case []map[string]any:
		items = v
	default:
		// If it's a single value, treat as a single-item loop.
		items = []map[string]any{{"item": exported, "index": 0}}
	}

	return workflow.NewFanOutResultWithOptions(items, workflow.FanOutOptions{
		Concurrency:     n.concurrency,
		ContinueOnError: n.onItemError == "continue",
	}), nil
}

// toMap wraps a value as a map with "item" and "index" keys.
// If the value is already a map[string]any, the index is added to a copy: the
// map belongs to the upstream step's result.
func toMap(v any, index int) map[string]any {
	if m, ok := v.(map[string]any); ok {
		out := make(map[string]any, len(m)+1)
		for k, value := range m {
			out[k] = value
		}
		out["index"] = index
		return out
	}
	return map[string]any{"item": v, "index": index}
}
