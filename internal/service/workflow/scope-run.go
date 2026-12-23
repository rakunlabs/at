package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime/debug"

	"github.com/rakunlabs/logi"

	"github.com/rakunlabs/at/internal/service"
)

const (
	// maxParallelSteps is how many independent steps of one scope run at once
	// in a workflow with the parallel setting.
	maxParallelSteps = 8
	// maxRunSteps bounds the steps one run executes at the same time across
	// all branches, Loops and nested Loops.
	maxRunSteps = 64
)

// graphRun is the read-only plan of one run plus its shared limits.
type graphRun struct {
	engine *Engine
	states map[string]*nodeState
	order  []string
	plan   *loopPlan
	signal outputSignal
	limit  int
	steps  chan struct{}
}

func (e *Engine) newGraphRun(graph service.WorkflowGraph, states map[string]*nodeState, order []string, plan *loopPlan, signal outputSignal) *graphRun {
	g := &graphRun{engine: e, states: states, order: order, plan: plan, signal: signal, limit: 1, steps: make(chan struct{}, maxRunSteps)}
	if graph.Settings != nil && graph.Settings.Parallel {
		g.limit = maxParallelSteps
	}
	return g
}

// loopResults is what the items of a finished Loop delivered.
type loopResults struct {
	// collected holds, per Collect step, the values in item order. An item
	// that sent nothing (filtered, inactive or failed) leaves no entry.
	collected map[string][]any
	errors    []any
	total     int
}

// inputs builds the input of a Collect step.
func (r *loopResults) inputs(collector string) map[string]any {
	items := r.collected[collector]
	if items == nil {
		items = []any{}
	}
	failures := r.errors
	if failures == nil {
		failures = []any{}
	}
	return map[string]any{"items": items, "errors": failures, "total": r.total}
}

type loopGroup struct {
	loop    string
	items   []map[string]any
	options FanOutOptions
	body    map[string]bool
	started bool
}

type stepOutcome struct {
	id      string
	group   *loopGroup
	reg     *Registry
	result  NodeResult
	stopped bool
	loop    *loopResults
	err     error
}

// scopeRun executes the steps of one scope: the whole graph, or the body of a
// Loop for one item. One goroutine owns this state; steps run on their own
// goroutines and report back over done.
type scopeRun struct {
	*graphRun
	members map[string]bool // nil means every step
	reg     *Registry
	isolate bool
	outputs map[string]NodeResult
	settled map[string]bool // finished, skipped, or run by a Loop instead
	started map[string]bool
	groups  []*loopGroup
	loops   map[string]*loopResults // finished Loops; nil value = did not run
	regs    map[string]*Registry
	running int
	done    chan stepOutcome
}

// runScope runs a scope to completion and returns its step results. base are
// results of enclosing scopes. seed, when set, is the Loop item that opened
// the scope.
//
// Steps start in topological order as soon as everything they depend on has
// settled. A failure starts nothing new but lets running steps finish, so an
// email being sent is never cut off by an unrelated error.
func (g *graphRun) runScope(ctx context.Context, members map[string]bool, base map[string]NodeResult, reg *Registry, seed func(map[string]NodeResult)) (map[string]NodeResult, error) {
	s := &scopeRun{
		graphRun: g, members: members, reg: reg,
		isolate: members != nil || g.limit > 1,
		outputs: cloneNodeOutputs(base),
		settled: map[string]bool{}, started: map[string]bool{},
		loops: map[string]*loopResults{}, regs: map[string]*Registry{},
		done: make(chan stepOutcome),
	}
	if seed != nil {
		seed(s.outputs)
	}

	var failure error
	for {
		if failure == nil {
			if err := ctx.Err(); err != nil {
				failure = fmt.Errorf("workflow cancelled: %w", err)
			} else {
				s.startReady(ctx)
			}
		}
		if s.running == 0 {
			break
		}
		outcome := <-s.done
		s.running--
		if err := s.apply(outcome); err != nil && failure == nil {
			failure = err
			// Synchronous callers need not wait for steps still running.
			if members == nil {
				g.signal(nil, err)
			}
		}
	}
	if failure != nil {
		return nil, failure
	}
	for _, id := range g.order {
		if s.member(id) && !s.settled[id] {
			return nil, fmt.Errorf("%s never became ready to run", nodeRef(g.states[id]))
		}
	}
	s.mergeOutputs()
	return s.outputs, nil
}

func (s *scopeRun) member(id string) bool {
	return s.states[id] != nil && (s.members == nil || s.members[id])
}

// ready reports whether every upstream step of id has settled. Steps outside
// this scope settled before it started.
func (s *scopeRun) ready(id string) bool {
	if loop, ok := s.plan.collects[id]; ok {
		if _, finished := s.loops[loop]; !finished {
			return false
		}
	}
	for _, conns := range s.states[id].inputs {
		for _, conn := range conns {
			if s.member(conn.nodeID) && !s.settled[conn.nodeID] {
				return false
			}
		}
	}
	return true
}

// groupReady reports whether everything the body of a Loop reads from outside
// it has settled.
func (s *scopeRun) groupReady(group *loopGroup) bool {
	for id := range group.body {
		for _, conns := range s.states[id].inputs {
			for _, conn := range conns {
				if !group.body[conn.nodeID] && s.member(conn.nodeID) && !s.settled[conn.nodeID] {
					return false
				}
			}
		}
	}
	return true
}

func (s *scopeRun) startReady(ctx context.Context) {
	for _, id := range s.order {
		if s.running >= s.limit {
			return
		}
		if !s.member(id) || s.settled[id] || s.started[id] || !s.ready(id) {
			continue
		}
		st := s.states[id]
		inputs, active := s.engine.gatherInputs(id, s.states, s.outputs)
		if loop, ok := s.plan.collects[id]; ok {
			results := s.loops[loop]
			active = results != nil
			if active {
				inputs = results.inputs(id)
			}
		}
		if !active {
			s.engine.emitSkipped(st)
			s.settle(id)
			continue
		}
		if s.isolate {
			inputs = isolateInputs(inputs)
		}
		s.started[id] = true
		s.running++
		reg := s.reg.newBranch()
		go func() {
			outcome := stepOutcome{id: id, reg: reg}
			defer func() { s.done <- outcome }()
			// Node panics are already errors (runNode); this guards the
			// bookkeeping, on a goroutine no caller can recover.
			defer recoverStep(ctx, id, &outcome.err)
			s.steps <- struct{}{}
			defer func() { <-s.steps }()
			outcome.result, outcome.stopped, outcome.err = s.engine.executeNode(ctx, st, reg, inputs, s.signal)
		}()
	}
	// Ordinary steps go first, so in a serial workflow Loops run last.
	for _, group := range s.groups {
		if s.running >= s.limit {
			return
		}
		if group.started || !s.groupReady(group) {
			continue
		}
		group.started = true
		s.running++
		base, reg := maps.Clone(s.outputs), s.reg.newBranch()
		go func() {
			outcome := stepOutcome{id: group.loop, group: group, reg: reg}
			defer func() { s.done <- outcome }()
			defer recoverStep(ctx, group.loop, &outcome.err)
			outcome.loop, outcome.err = s.runLoop(ctx, group, base, reg)
		}()
	}
}

func recoverStep(ctx context.Context, id string, err *error) {
	if r := recover(); r != nil {
		logi.Ctx(ctx).Error("workflow step bookkeeping panicked", "node_id", id, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		*err = fmt.Errorf("%w: step %q: %v", ErrNodePanic, id, r)
	}
}

// settle marks a step finished. A Loop that settles without items to run did
// not start, unless apply recorded otherwise.
func (s *scopeRun) settle(id string) {
	s.settled[id] = true
	if _, known := s.loops[id]; !known && s.states[id].node.Type == loopNodeType {
		s.loops[id] = nil
	}
}

func (s *scopeRun) apply(outcome stepOutcome) error {
	if outcome.group != nil {
		s.regs["loop:"+outcome.id] = outcome.reg
		if outcome.err != nil {
			return outcome.err
		}
		s.loops[outcome.id] = outcome.loop
		return nil
	}
	s.regs[outcome.id] = outcome.reg
	if outcome.err != nil {
		return outcome.err
	}
	if outcome.stopped || outcome.result == nil {
		s.settle(outcome.id)
		return nil
	}
	fanOut, ok := outcome.result.(NodeResultFanOut)
	if !ok {
		s.outputs[outcome.id] = outcome.result
		s.settle(outcome.id)
		return nil
	}
	s.settled[outcome.id] = true
	items := fanOut.Items()
	if len(items) == 0 {
		// Nothing ran per item, but a Collect step still reports "no results".
		s.loops[outcome.id] = &loopResults{}
		return nil
	}
	body := s.plan.loopBody(outcome.id, s.states)
	for id := range body {
		if s.member(id) {
			s.settled[id] = true
		}
	}
	s.groups = append(s.groups, &loopGroup{loop: outcome.id, items: items, options: fanOutOptions(fanOut), body: body})
	return nil
}

// mergeOutputs folds per-step outputs into the scope's registry in a fixed
// order, so which of two parallel steps finished first never decides which
// value of a duplicate output key wins.
func (s *scopeRun) mergeOutputs() {
	merge := func(key string) {
		if reg := s.regs[key]; reg != nil {
			s.reg.mergeHandled(reg)
			s.reg.SetOutputs(reg.Outputs())
		}
	}
	interleave := len(s.plan.collects) > 0
	for _, id := range s.order {
		merge(id)
		if interleave {
			merge("loop:" + id)
		}
	}
	if !interleave {
		for _, group := range s.groups {
			merge("loop:" + group.loop)
		}
	}
}

// runLoop runs the body of a Loop for every item, a bounded number at a time.
// Results and output keys follow item order whatever finishes first.
func (g *graphRun) runLoop(ctx context.Context, group *loopGroup, base map[string]NodeResult, reg *Registry) (*loopResults, error) {
	type itemResult struct {
		reg       *Registry
		collected map[string]any
		err       error
		ran       bool
	}
	results := make([]itemResult, len(group.items))
	collectors := g.plan.collectors[group.loop]

	next, finished := make(chan int), make(chan int)
	workers := min(group.options.Concurrency, len(group.items))
	for range workers {
		go func() {
			for i := range next {
				func() {
					item := &results[i]
					defer func() { finished <- i }()
					defer recoverStep(ctx, group.loop, &item.err)
					item.ran, item.reg = true, reg.newBranch()
					outputs, err := g.runScope(ctx, group.body, base, item.reg, func(outputs map[string]NodeResult) {
						outputs[group.loop] = NewSelectionResult(group.items[i], outputPorts(g.states[group.loop]))
					})
					if err != nil {
						item.err = err
						return
					}
					item.collected = map[string]any{}
					for _, id := range collectors {
						inputs, active := g.engine.gatherInputs(id, g.states, outputs)
						if value, ok := inputs["item"]; active && ok {
							item.collected[id] = value
						}
					}
				}()
			}
		}()
	}
	stop := false
	for sent, running := 0, 0; ; {
		if (stop || sent == len(results)) && running == 0 {
			break
		}
		var send chan int
		if !stop && sent < len(results) {
			send = next
		}
		select {
		case send <- sent:
			sent, running = sent+1, running+1
		case i := <-finished:
			running--
			if err := results[i].err; err != nil && (!group.options.ContinueOnError || fatalItemError(ctx, err)) {
				stop = true
			}
		}
	}
	close(next)

	out := &loopResults{collected: map[string][]any{}, total: len(results)}
	var failure error
	for i := range results {
		item := &results[i]
		if !item.ran {
			continue
		}
		if item.err == nil {
			reg.mergeHandled(item.reg)
			reg.SetOutputs(item.reg.Outputs())
			for _, id := range collectors {
				if value, ok := item.collected[id]; ok {
					out.collected[id] = append(out.collected[id], value)
				}
			}
			continue
		}
		nodeID, nodeType := FailedNode(item.err)
		if nodeID == "" {
			nodeID, nodeType = group.loop, loopNodeType
		}
		if !group.options.ContinueOnError || fatalItemError(ctx, item.err) {
			if failure == nil {
				failure = item.err
				logi.Ctx(ctx).Error("fan-out branch failed", append(nodeLogAttrs(g.states[group.loop]), "item_index", i, "error", item.err)...)
			}
			continue
		}
		reg.mergeHandled(item.reg)
		reg.recordHandled(nodeID, nodeType, fmt.Errorf("item %d: %w", i, item.err))
		out.errors = append(out.errors, map[string]any{"index": i, "message": item.err.Error(), "node_id": nodeID})
	}
	return out, failure
}

// fatalItemError reports errors that end a Loop even when it continues past
// failed items: cancellation, the run's time limit and refused permissions.
func fatalItemError(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, service.ErrAccessDenied) || errors.Is(err, service.ErrExecutionDenied)
}
