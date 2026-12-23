package nodes

import (
	"context"
	"fmt"
	"strings"

	"github.com/rytsh/mugo/templatex"

	"github.com/rakunlabs/at/internal/render"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// templateNode renders a Go text/template with the upstream data as context.
//
// Config (node.Data):
//
//	"template": string — the Go template text (required)
//
// Input ports:  "data" — upstream data used as template context
// Output ports: "text" — the rendered string
type templateNode struct {
	tmplText string
}

func init() {
	workflow.RegisterNodeType("template", newTemplateNode)
}

func newTemplateNode(node service.WorkflowNode) (workflow.Noder, error) {
	raw, ok := node.Data["template"]
	if !ok {
		return nil, fmt.Errorf("template: missing 'template' in node data")
	}

	tmplText, ok := raw.(string)
	if !ok {
		return nil, fmt.Errorf("template: 'template' must be a string")
	}

	return &templateNode{tmplText: tmplText}, nil
}

func (n *templateNode) Type() string { return "template" }

func (n *templateNode) Meta() workflow.NodeMeta {
	return workflow.NodeMeta{
		Type:        "template",
		Label:       "Template",
		Category:    "processing",
		Description: "Render a Go text/template with upstream data",
		Inputs: []workflow.PortMeta{
			{Name: "data", Type: workflow.PortTypeData, Accept: []workflow.PortType{workflow.PortTypeText}, Label: "Data", Position: "left"},
		},
		Outputs: []workflow.PortMeta{
			{Name: "text", Type: workflow.PortTypeText, Label: "Text", Position: "right"},
		},
		Fields: []workflow.FieldMeta{
			{Name: "label", Type: "string", Required: true, Description: "Display name"},
			{Name: "template", Type: "string", Required: true, Description: "Go template string with {{.var}} syntax"},
			{Name: "variables", Type: "array", Description: "Variable names"},
		},
		Color: "yellow",
	}
}

func (n *templateNode) Validate(_ context.Context, _ *workflow.Registry) error {
	if strings.TrimSpace(n.tmplText) == "" {
		return fmt.Errorf("template: template text is empty")
	}
	return nil
}

func (n *templateNode) Run(_ context.Context, reg *workflow.Registry, inputs map[string]any) (workflow.NodeResult, error) {
	// If there is a single "data" key holding a map, use its contents
	// directly as the template context so users can write {{.field}}
	// instead of {{.data.field}}.
	// Drawn in the editor the input arrives as "input"; its fields are then
	// available both directly and as {{.input.field}}.
	ctx := any(inputs)
	if drawn, ok := inputs["input"].(map[string]any); ok && inputs["data"] == nil {
		merged := make(map[string]any, len(drawn)+len(inputs)+1)
		for k, v := range drawn {
			merged[k] = v
		}
		for k, v := range withDataAlias(inputs) {
			if _, taken := drawn[k]; !taken || k == "input" {
				merged[k] = v
			}
		}
		ctx = merged
	}
	if len(inputs) == 1 {
		if data, ok := inputs["data"]; ok {
			if m, ok := data.(map[string]any); ok {
				ctx = m
			}
		}
	}

	result, err := render.ExecuteWithData(n.tmplText, ctx, templatex.WithExecFuncMap(varFuncMap(reg)))
	if err != nil {
		return nil, fmt.Errorf("template: execute error: %w", err)
	}

	return workflow.NewResult(map[string]any{
		"text": string(result),
	}), nil
}
