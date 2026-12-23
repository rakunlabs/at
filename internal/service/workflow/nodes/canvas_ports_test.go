package nodes_test

import (
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

// The editor stores its own handle names for some steps ("input", "output").
// A graph drawn there must behave like one using the documented port names.
func TestCanvasHandleNamesRun(t *testing.T) {
	tests := []struct {
		name, nodeType, in, out string
		data                    map[string]any
		want                    string
	}{
		{"loop", "loop", "input", "item", map[string]any{"expression": "data.list"}, `{"input":"a"}`},
		{"loop using input", "loop", "input", "item", map[string]any{"expression": "input.list"}, `{"input":"a"}`},
		{"template", "template", "input", "output", map[string]any{"template": "hi {{.name}}"}, `{"input":"hi x"}`},
		{"template documented", "template", "data", "text", map[string]any{"template": "hi {{.name}}"}, `{"input":"hi x"}`},
		{"log", "log", "data", "output", map[string]any{"message": "m"}, `{"input":{"list":["a"],"name":"x"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{{ID: "in", Type: "input"}, {ID: "n", Type: tt.nodeType, Data: tt.data}, {ID: "out", Type: "output"}}, Edges: []service.WorkflowEdge{
				edge("in", "output", "n", tt.in), edge("n", tt.out, "out", "input"),
			}}
			result, err := runGraph(t, graph, map[string]any{"name": "x", "list": []any{"a"}})
			if err != nil {
				t.Fatal(err)
			}
			if got := outputJSON(t, result.Outputs); got != tt.want {
				t.Fatalf("outputs = %s, want %s", got, tt.want)
			}
		})
	}
	for _, expression := range []string{"data.name === 'x'", "input.name === 'x'"} {
		graph := service.WorkflowGraph{Nodes: []service.WorkflowNode{{ID: "in", Type: "input"}, {ID: "n", Type: "conditional", Data: map[string]any{"expression": expression}}, {ID: "out", Type: "output"}}, Edges: []service.WorkflowEdge{
			edge("in", "output", "n", "input"), edge("n", "true", "out", "input"),
		}}
		result, err := runGraph(t, graph, map[string]any{"name": "x"})
		if err != nil || len(result.Outputs) == 0 {
			t.Fatalf("conditional %q: %v %v", expression, result, err)
		}
	}
}
