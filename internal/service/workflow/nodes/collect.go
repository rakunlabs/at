package nodes

import (
	"context"
	"fmt"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// collectNode closes a Loop: it waits for every item and continues once with
// all results in item order. The engine gathers the values (see
// workflow/scope-run.go) and hands them over as "items", "errors" and "total".
type collectNode struct{}

func init() {
	workflow.RegisterNodeType("collect", newCollectNode)
	service.RegisterExecutionCapability("node", "collect", false)
}

func newCollectNode(node service.WorkflowNode) (workflow.Noder, error) {
	if mappings, ok := node.Data["input_mappings"].(map[string]any); ok && len(mappings) > 0 {
		return nil, fmt.Errorf("collect: input mappings are not supported; select fields with Edit Fields before or after it")
	}
	return collectNode{}, nil
}

func (collectNode) Type() string { return "collect" }

func (collectNode) Meta() workflow.NodeMeta {
	return workflow.NodeMeta{
		Type:        "collect",
		Label:       "Collect",
		Category:    "flow_control",
		Description: "Wait for every item of the Loop before it, then continue once with the list of results",
		Inputs: []workflow.PortMeta{
			{Name: "item", Type: workflow.PortTypeData, Accept: []workflow.PortType{workflow.PortTypeText, workflow.PortTypeImage, workflow.PortTypeAudio, workflow.PortTypeVideo, workflow.PortTypeEmbedding, workflow.PortTypeBoolean}, Label: "Item", Position: "left"},
		},
		Outputs: []workflow.PortMeta{
			{Name: "data", Type: workflow.PortTypeData, Label: "Results", Position: "right"},
			{Name: "errors", Type: workflow.PortTypeData, Label: "Errors", Position: "right"},
			{Name: "count", Type: workflow.PortTypeData, Label: "Count", Position: "right"},
		},
		Fields: []workflow.FieldMeta{{Name: "label", Type: "string", Required: true, Description: "Display name"}},
		Color:  "violet",
	}
}

func (collectNode) Validate(context.Context, *workflow.Registry) error { return nil }

func (collectNode) Run(_ context.Context, _ *workflow.Registry, inputs map[string]any) (workflow.NodeResult, error) {
	items, ok := inputs["items"].([]any)
	if !ok {
		return nil, fmt.Errorf("collect: must be connected after a Loop")
	}
	failures, _ := inputs["errors"].([]any)
	if failures == nil {
		failures = []any{}
	}
	return workflow.NewResult(map[string]any{"data": items, "errors": failures, "count": len(items)}), nil
}
