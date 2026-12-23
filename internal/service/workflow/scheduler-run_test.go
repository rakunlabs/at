package workflow

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/executiontest"
)

type cronWorkflowStore struct {
	service.WorkflowStorer
	service.WorkflowVersionStorer
	wf         *service.Workflow
	versionErr error
}

func (s *cronWorkflowStore) GetWorkflow(context.Context, string) (*service.Workflow, error) {
	return s.wf, nil
}
func (s *cronWorkflowStore) GetWorkflowVersion(context.Context, string, int) (*service.WorkflowVersion, error) {
	return nil, s.versionErr
}

func TestScheduledRunsDoNotOverlapAndSurviveReload(t *testing.T) {
	entered, release := make(chan map[string]any, 4), make(chan struct{})
	service.RegisterExecutionCapability("node", "test_cron_block", false)
	RegisterNodeType("test_cron_block", func(service.WorkflowNode) (Noder, error) { return cronBlockNode{entered, release}, nil })
	store := &cronWorkflowStore{wf: &service.Workflow{ID: "wf", Name: "wf", Graph: service.WorkflowGraph{Nodes: []service.WorkflowNode{{ID: "input", Type: "test_cron_block"}}}}}
	ctx := executiontest.Context(t)
	var mu sync.Mutex
	var logs, statuses []string
	s := NewScheduler(nil, func(context.Context) *Engine { return NewEngineWithDependencies(Dependencies{}) }, nil)
	s.workflowStore, s.workflowVersionStore, s.ctx = store, store, ctx
	s.SetExecutionContext(func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil })
	s.SetCronRunRecorder(func(context.Context, service.Trigger, string, string) *CronRun {
		run := noopCronRun()
		run.ID = "run"
		run.Log = func(_, m string) { mu.Lock(); logs = append(logs, m); mu.Unlock() }
		run.Finish = func(status, _, _ string) { mu.Lock(); statuses = append(statuses, status); mu.Unlock() }
		return run
	})
	trigger := service.Trigger{ID: "t", WorkflowID: "wf", Type: "cron", EntryNodeID: "input", Config: map[string]any{
		"schedule": "* * * * *", "city": "Ankara", "payload": map[string]any{"mode": "full", "trigger_type": "forged"},
	}}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			mu.Lock()
			done := ok()
			mu.Unlock()
			if done {
				return
			}
		}
		t.Fatalf("timed out waiting for %s", what)
	}

	tickCtx, cancelTick := context.WithCancel(ctx)
	if err := s.makeCronFunc(trigger)(tickCtx); err != nil {
		t.Fatal(err)
	}
	inputs := <-entered
	if inputs["city"] != "Ankara" || inputs["mode"] != "full" || inputs["trigger_type"] != "cron" || inputs["trigger_id"] != "t" {
		t.Fatalf("inputs = %+v", inputs)
	}
	// Saving any schedule rebuilds the cron runner and ends the tick's context.
	cancelTick()
	s.fireScheduled(trigger)
	wait("the skipped tick to be logged", func() bool { return len(logs) == 2 })
	if len(entered) != 0 {
		t.Fatal("runs overlapped")
	}
	trigger.Config["overlap"] = TriggerOverlapAllow
	s.fireScheduled(trigger)
	<-entered
	close(release)
	wait("both runs to finish", func() bool { return len(statuses) == 2 })
	for _, status := range statuses {
		if status != service.CronRunCompleted {
			t.Fatalf("statuses = %v", statuses)
		}
	}

	active := 2
	store.wf.ActiveVersion, store.versionErr = &active, errors.New("database down")
	if err := s.fire(ctx, trigger, service.CronRunSourceManual, "", nil); err == nil || len(entered) != 0 {
		t.Fatalf("draft ran instead of the published version: %v", err)
	}
}

type cronBlockNode struct {
	entered chan map[string]any
	release chan struct{}
}

func (cronBlockNode) Type() string                              { return "test_cron_block" }
func (cronBlockNode) Validate(context.Context, *Registry) error { return nil }
func (n cronBlockNode) Run(ctx context.Context, reg *Registry, _ map[string]any) (NodeResult, error) {
	n.entered <- reg.RunInputs
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-n.release:
		return NewResult(nil), nil
	}
}
