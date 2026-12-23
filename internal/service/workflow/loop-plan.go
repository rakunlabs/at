package workflow

import (
	"fmt"
	"slices"

	"github.com/rakunlabs/at/internal/service"
)

const (
	loopNodeType    = "loop"
	collectNodeType = "collect"
)

// loopPlan is the static loop structure of a graph. Every step has a scope:
// the stack of Loops whose items it runs for, outermost first. A Loop opens a
// scope for its output and a Collect step closes the innermost one, so what
// follows it runs once with the results of all items.
type loopPlan struct {
	// scope is the stack a step itself runs in; outScope the stack its output
	// belongs to.
	scope    map[string][]string
	outScope map[string][]string
	// collectors lists the Collect steps closing each Loop, in graph order.
	collectors map[string][]string
	// collects maps a Collect step to the Loop it closes.
	collects map[string]string
	// closed lists the Loops whose results a step only sees collected.
	closed map[string]map[string]bool
	// mixed names a step joining independent Loop streams, if there is one.
	mixed string
}

func isScopePrefix(short, long []string) bool {
	return len(short) <= len(long) && slices.Equal(short, long[:len(short)])
}

// planLoops computes loop scopes for the reachable part of a graph and rejects
// Collect wiring that has no meaning. order is the topological order of the
// reachable steps.
func planLoops(graph service.WorkflowGraph, order []string, reachable map[string]bool) (*loopPlan, error) {
	nodes := make(map[string]service.WorkflowNode, len(graph.Nodes))
	for _, n := range graph.Nodes {
		nodes[n.ID] = n
	}
	parents := make(map[string][]string)
	for _, edge := range graph.Edges {
		if reachable[edge.Source] && reachable[edge.Target] {
			parents[edge.Target] = append(parents[edge.Target], edge.Source)
		}
	}

	plan := &loopPlan{scope: map[string][]string{}, outScope: map[string][]string{}, collectors: map[string][]string{}, collects: map[string]string{}, closed: map[string]map[string]bool{}}
	for _, id := range order {
		node := nodes[id]
		var scope []string
		done := map[string]bool{}
		for i, parent := range parents[id] {
			out := plan.outScope[parent]
			switch {
			case node.Type == collectNodeType && i > 0 && !slices.Equal(scope, out):
				return nil, fmt.Errorf("%s: every step connected to Collect must run for the same Loop", rawNodeRef(node))
			case isScopePrefix(scope, out):
				scope = out
			case !isScopePrefix(out, scope) && plan.mixed == "":
				plan.mixed = id
			}
			for loop := range plan.closed[parent] {
				done[loop] = true
			}
		}
		for _, loop := range scope {
			if done[loop] {
				return nil, fmt.Errorf("%s: uses both a single item of Loop %q and its collected results; read the collected results after the Collect step only", rawNodeRef(node), loop)
			}
		}
		plan.scope[id] = scope
		out := scope
		switch node.Type {
		case loopNodeType:
			out = append(slices.Clone(scope), id)
		case collectNodeType:
			if len(scope) == 0 {
				return nil, fmt.Errorf("%s: Collect must be connected after a Loop", rawNodeRef(node))
			}
			loop := scope[len(scope)-1]
			plan.collectors[loop] = append(plan.collectors[loop], id)
			plan.collects[id] = loop
			out = slices.Clone(scope[:len(scope)-1])
			done[loop] = true
			// The step itself runs once, outside the Loop it closes.
			plan.scope[id] = out
		}
		plan.outScope[id] = out
		plan.closed[id] = done
	}
	if plan.mixed != "" && len(plan.collects) > 0 {
		return nil, fmt.Errorf("%s: independent Loops meet here, so their results cannot be collected; collect each Loop before joining them", rawNodeRef(nodes[plan.mixed]))
	}
	return plan, nil
}

// loopBody returns the steps that run once per item of a Loop: everything
// downstream of it up to, and excluding, the Collect steps that close it.
func (p *loopPlan) loopBody(loop string, states map[string]*nodeState) map[string]bool {
	stop := map[string]bool{}
	for _, id := range p.collectors[loop] {
		stop[id] = true
	}
	body := map[string]bool{}
	var visit func(id string)
	visit = func(id string) {
		st := states[id]
		if st == nil {
			return
		}
		for _, conns := range st.outputs {
			for _, conn := range conns {
				if !body[conn.nodeID] && !stop[conn.nodeID] {
					body[conn.nodeID] = true
					visit(conn.nodeID)
				}
			}
		}
	}
	visit(loop)
	return body
}
