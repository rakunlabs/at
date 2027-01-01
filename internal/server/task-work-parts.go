package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// A large task may be split into parts. Each part is a sub-task with its own
// work, run by the main task's run during its produce stage: stopping, the
// budget and a restart are handled there once. Parts are checked and verified
// like any work, but hand their result to the main task instead of waiting for
// approval. The owner approves the split and the combined result.

const (
	taskPartsParallel = 3
	taskPartsPoll     = 3 * time.Second
	taskPartsDir      = ".parts"
)

// checkTaskParts refuses a split that cannot run. A part may only wait for
// parts listed before it, so there is never a cycle.
func checkTaskParts(parts []service.TaskWorkPart) error {
	if len(parts) > service.TaskWorkMaxParts {
		return fmt.Errorf("more than %d parts", service.TaskWorkMaxParts)
	}
	for i, p := range parts {
		if strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.Description) == "" {
			return fmt.Errorf("part %d has no title or description", i+1)
		}
		for _, n := range p.After {
			if n < 1 || n > i {
				return fmt.Errorf("part %d may only wait for parts listed before it", i+1)
			}
		}
	}
	return nil
}

func cleanTaskParts(parts []service.TaskWorkPart) []service.TaskWorkPart {
	if len(parts) < 2 {
		return nil
	}
	out := make([]service.TaskWorkPart, 0, len(parts))
	for _, p := range parts {
		criteria := limitStrings(p.Criteria, service.TaskWorkMaxItems)
		if len(criteria) == 0 {
			criteria = []string{"The part does what it describes, completely."}
		}
		out = append(out, service.TaskWorkPart{
			Title: clipChannelText(strings.TrimSpace(p.Title), 200), Description: clipChannelText(p.Description, 8000), Criteria: criteria, After: p.After,
		})
	}
	return out
}

// runParts does the parts and waits for them. It returns with the work
// waiting when a part needs the owner.
func (r *taskWorkRun) runParts(ctx context.Context) error {
	w := r.work
	w.Round++
	if err := r.startStage(ctx, ""); err != nil {
		return err
	}
	if err := r.createParts(ctx); err != nil {
		return err
	}
	live := map[int]bool{}
	ended := make(chan int, len(w.Parts))
	var running sync.WaitGroup
	// Parts never outlive this run.
	defer running.Wait()
	ticker := time.NewTicker(taskPartsPoll)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		works, done, changed, err := r.readParts(ctx)
		if err != nil {
			return err
		}
		if changed {
			if err := r.store.SaveTaskWork(ctx, w); err != nil {
				return err
			}
		}
		r.setActivity(fmt.Sprintf("%d of %d parts done", done, len(w.Parts)))
		if done == len(w.Parts) {
			return r.combineParts(ctx, works)
		}
		var stuck []string
		for i, part := range works {
			switch {
			case live[i] || part.Status == service.TaskWorkDone:
			case part.Status == service.TaskWorkWaiting || part.Status == service.TaskWorkCancelled:
				stuck = append(stuck, fmt.Sprintf("- [%s](#/tasks/%s): %s", w.Parts[i].Title, part.TaskID, part.Message))
			case len(live) < taskPartsParallel && r.partReady(works, i):
				child, err := r.takePart(ctx, works, i)
				if err != nil {
					var conflict service.TaskWorkConflict
					if errors.As(err, &conflict) {
						continue // the owner changed it just now
					}
					return err
				}
				live[i] = true
				running.Go(func() {
					defer func() { ended <- i }()
					childCtx, cancel := context.WithCancelCause(ctx)
					defer cancel(nil)
					(&taskWorkRun{s: r.s, store: r.store, work: child, stop: cancel}).run(childCtx)
				})
			}
		}
		if len(live) == 0 && len(stuck) > 0 {
			r.endStage("failed", fmt.Sprintf("%d of %d parts done", done, len(w.Parts)), nil)
			r.wait(service.TaskWaitProblem, "These parts need you:\n"+clipChannelText(strings.Join(stuck, "\n"), 4000))
			return nil
		}
		select {
		case i := <-ended:
			delete(live, i)
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}

func (r *taskWorkRun) createParts(ctx context.Context) error {
	w := r.work
	for i := range w.Parts {
		p := &w.Parts[i]
		if p.TaskID != "" {
			continue
		}
		task, err := r.s.taskStore.CreateTask(ctx, service.Task{
			ParentID: w.TaskID, Title: p.Title, Description: p.Description, Status: service.TaskStatusTodo,
			CreatedBy: r.task.CreatedBy, UpdatedBy: w.OwnerUserID, MaxIterations: r.task.MaxIterations,
		})
		if err != nil {
			return err
		}
		if _, err := r.store.ChangeTaskWork(ctx, task.ID, true, func(child *service.TaskWork) error {
			spec := w.Spec
			// The budget and the hidden scenarios belong to the whole.
			spec.BudgetCents, spec.Scenarios, spec.Criteria = 0, []string{}, p.Criteria
			child.Parent = &service.TaskWorkParent{TaskID: w.TaskID, Title: r.task.Title, Part: i + 1, Project: w.Spec.Project}
			if spec.Kind == service.TaskKindSoftware {
				// The main task's worktree is what the parts merge into.
				spec.Project, spec.BaseBranch = w.Deliverable.Worktree, w.Deliverable.Branch
			}
			child.Spec, child.Criteria, child.Stage = spec, p.Criteria, service.TaskStageProduce
			return nil
		}); err != nil {
			return err
		}
		p.TaskID, p.Status = task.ID, service.TaskWorkDraft
		if err := r.store.SaveTaskWork(ctx, w); err != nil {
			return err
		}
	}
	return nil
}

func (r *taskWorkRun) readParts(ctx context.Context) (works []*service.TaskWork, done int, changed bool, err error) {
	for i := range r.work.Parts {
		p := &r.work.Parts[i]
		part, err := r.store.GetTaskWork(ctx, p.TaskID)
		if errors.Is(err, service.ErrTaskWorkNotFound) {
			return nil, 0, false, taskProblem("The part “" + p.Title + "” was deleted. Send the work back to have it planned again.")
		}
		if err != nil {
			return nil, 0, false, err
		}
		if p.Status != part.Status {
			p.Status, changed = part.Status, true
		}
		if part.Status == service.TaskWorkDone {
			done++
		}
		works = append(works, part)
	}
	return works, done, changed, nil
}

func (r *taskWorkRun) partReady(works []*service.TaskWork, i int) bool {
	for _, n := range r.work.Parts[i].After {
		if works[n-1].Status != service.TaskWorkDone {
			return false
		}
	}
	return true
}

// takePart marks a part as running for this run. A part left running belongs
// to an earlier process of the main task and continues where it was.
func (r *taskWorkRun) takePart(ctx context.Context, works []*service.TaskWork, i int) (*service.TaskWork, error) {
	return r.store.ChangeTaskWork(ctx, r.work.Parts[i].TaskID, false, func(child *service.TaskWork) error {
		if child.Status != service.TaskWorkDraft && child.Status != service.TaskWorkRunning {
			return service.TaskWorkConflict("The part is not ready to run.")
		}
		if child.Brief == "" {
			child.Brief = r.partBrief(ctx, works, i)
			child.Plan = "Do the part as described."
		}
		child.Status, child.WaitingFor, child.Message = service.TaskWorkRunning, "", ""
		child.RunID, child.ProvenanceRunID = ulid.Make().String(), r.work.ProvenanceRunID
		return nil
	})
}

func (r *taskWorkRun) partBrief(ctx context.Context, works []*service.TaskWork, i int) string {
	w, p := r.work, r.work.Parts[i]
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s\n\nThis is part %d of %d of a larger task. Do only this part; the others are done separately:\n", p.Title, p.Description, i+1, len(w.Parts))
	for j, other := range w.Parts {
		if j != i {
			fmt.Fprintf(&b, "- Part %d: %s\n", j+1, other.Title)
		}
	}
	b.WriteString("\nThe larger task, for context only:\n" + clipChannelText(w.Brief, 8000))
	for _, n := range p.After {
		d := works[n-1].Deliverable
		if d == nil {
			continue
		}
		fmt.Fprintf(&b, "\n\nResult of part %d, which this part builds on:\n%s", n, clipChannelText(d.Text, 6000))
		if len(d.Files) > 0 {
			if _, root, ok := service.ExecutionFromContext(ctx); ok {
				fmt.Fprintf(&b, "\nIts files are in %s. Read them there and do not change them.", filepath.Join(root, filepath.FromSlash(partDir(w.TaskID, n))))
			}
		}
	}
	return b.String()
}

func partDir(taskID string, part int) string {
	return path.Join(taskWorkDir(taskID), taskPartsDir, fmt.Sprint(part))
}

// handOverPart puts a finished part's files where the main task finds them,
// out of reach of the cleanup of finished tasks.
func (r *taskWorkRun) handOverPart(ctx context.Context) (string, error) {
	w := r.work
	files, err := r.readFiles(ctx)
	if err != nil {
		return "", err
	}
	if filesVersion(w.Deliverable.Text, files) != w.Deliverable.Version {
		return "", taskFlaw("The files changed after they were verified.")
	}
	// An earlier attempt may have left other files there.
	if _, base, ok := service.ExecutionFromContext(ctx); ok {
		if root, err := os.OpenRoot(base); err == nil {
			_ = root.RemoveAll(partDir(w.Parent.TaskID, w.Parent.Part))
			_ = root.Close()
		}
	}
	to, err := executionDir(ctx, partDir(w.Parent.TaskID, w.Parent.Part))
	if err != nil {
		return "", err
	}
	workCtx, err := r.withWorkDir(ctx)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if _, err := copyTaskFile(workflow.WorkDirFromContext(workCtx), to, f); err != nil {
			return "", fmt.Errorf("hand over %s: %w", f.Name, err)
		}
	}
	return "", nil
}

// combineParts turns the finished parts into the main task's result. Branches
// are already merged into its own; anything else is put together by the
// producer, which finds the parts in its work directory.
func (r *taskWorkRun) combineParts(ctx context.Context, works []*service.TaskWork) error {
	w := r.work
	var b strings.Builder
	for i, part := range works {
		fmt.Fprintf(&b, "## Part %d: %s\n", i+1, w.Parts[i].Title)
		if d := part.Deliverable; d != nil {
			b.WriteString(clipChannelText(d.Text, 20000) + "\n")
			for _, f := range d.Files {
				fmt.Fprintf(&b, "- File %s/%d/%s\n", taskPartsDir, i+1, f.Name)
			}
		}
		b.WriteString("\n")
	}
	summary := strings.TrimSpace(b.String())
	if w.Spec.Kind == service.TaskKindSoftware {
		if err := r.collect(ctx, summary); err != nil {
			return err
		}
		w.Stage = service.TaskStageCheck
	} else {
		w.Feedback = "All parts of this task are finished and verified. Put them together into the one result the task asks for. Keep their content; fix what does not fit together. Files named below are in your work directory; only files you save outside " + taskPartsDir + " are delivered.\n\n" + summary
	}
	w.PartsDone = true
	r.endStage("passed", fmt.Sprintf("All %d parts are done.", len(w.Parts)), nil)
	return nil
}

// stopParts ends the unfinished parts of a main task that was stopped or is
// planned again.
func (s *Server) stopParts(ctx context.Context, store service.TaskWorkStorer, parts []service.TaskWorkPart) {
	for _, p := range parts {
		if p.TaskID == "" {
			continue
		}
		_, err := store.ChangeTaskWork(ctx, p.TaskID, false, func(child *service.TaskWork) error {
			if child.Status == service.TaskWorkDone || child.Status == service.TaskWorkCancelled {
				return service.TaskWorkConflict("The part has ended.")
			}
			child.Status, child.WaitingFor, child.Message, child.RunID = service.TaskWorkCancelled, "", "Stopped with the main task.", ""
			return nil
		})
		var conflict service.TaskWorkConflict
		if err != nil && !errors.As(err, &conflict) && !errors.Is(err, service.ErrTaskWorkNotFound) {
			slog.Warn("task work: stop part", "task_id", p.TaskID, "error", err)
		}
	}
}

// queuePart applies the owner's decision to a part and leaves it for the main
// task's run to pick up.
func queuePart(ctx context.Context, store service.TaskWorkStorer, id string, req taskWorkActionRequest) error {
	_, err := store.ChangeTaskWork(ctx, id, false, func(child *service.TaskWork) error {
		if child.Status == service.TaskWorkDraft {
			return service.TaskWorkConflict("This part starts by itself when the parts before it are done.")
		}
		if err := applyTaskWorkAction(child, nil, req); err != nil {
			return err
		}
		child.Status, child.WaitingFor, child.Message, child.RunID = service.TaskWorkRunning, "", "", ""
		return nil
	})
	return err
}

// actOnPart decides about one part. The main task goes on if it was waiting.
func (s *Server) actOnPart(ctx context.Context, store service.TaskWorkStorer, part *service.TaskWork, req taskWorkActionRequest) error {
	main, err := store.GetTaskWork(ctx, part.Parent.TaskID)
	if errors.Is(err, service.ErrTaskWorkNotFound) {
		return service.TaskWorkConflict("The main task of this part was deleted.")
	}
	if err != nil {
		return err
	}
	if main.Status != service.TaskWorkRunning && main.Status != service.TaskWorkWaiting {
		return service.TaskWorkConflict("The main task is not active; start it first.")
	}
	if err := queuePart(ctx, store, part.TaskID, req); err != nil {
		return err
	}
	if main.Status == service.TaskWorkRunning {
		return nil
	}
	return s.startTaskWork(ctx, store, main.TaskID, taskWorkActionRequest{Action: "continue"})
}

// queueStuckParts tries the parts that stopped again, when the owner continues
// the main task itself.
func (s *Server) queueStuckParts(ctx context.Context, store service.TaskWorkStorer, parts []service.TaskWorkPart, text string) {
	for _, p := range parts {
		if p.TaskID == "" {
			continue
		}
		part, err := store.GetTaskWork(ctx, p.TaskID)
		if err != nil {
			continue
		}
		action := ""
		switch part.Status {
		case service.TaskWorkWaiting:
			action = "continue"
		case service.TaskWorkCancelled:
			action = "start"
		default:
			continue
		}
		if err := queuePart(ctx, store, p.TaskID, taskWorkActionRequest{Action: action, Text: text}); err != nil {
			slog.Warn("task work: continue part", "task_id", p.TaskID, "error", err)
		}
	}
}
