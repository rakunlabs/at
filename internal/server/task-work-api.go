package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
)

func (s *Server) taskWorkStore(w http.ResponseWriter) service.TaskWorkStorer {
	store, ok := s.store.(service.TaskWorkStorer)
	if !ok {
		httpResponse(w, "task work storage unavailable", http.StatusServiceUnavailable)
		return nil
	}
	return store
}

func taskWorkError(w http.ResponseWriter, err error) {
	var conflict service.TaskWorkConflict
	switch {
	case errors.As(err, &conflict):
		httpResponse(w, string(conflict), http.StatusConflict)
	case errors.Is(err, service.ErrTaskWorkNotFound):
		httpResponse(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, service.ErrTaskWorkLost):
		httpResponse(w, "The work is not running any more; reload.", http.StatusConflict)
	default:
		if workspaceBusinessError(w, err) {
			return
		}
		httpResponse(w, "task work error: "+err.Error(), http.StatusInternalServerError)
	}
}

type taskWorkResponse struct {
	*service.TaskWork
	// Mine: the caller owns the work and may steer and approve it.
	Mine bool `json:"mine"`
}

// taskWorkView hides the scenarios from everyone but the owner: whoever reads
// them could pass them to the agent doing the work.
func taskWorkView(ctx context.Context, w *service.TaskWork) taskWorkResponse {
	a, _ := service.AccessPrincipalFromContext(ctx)
	out := taskWorkResponse{TaskWork: w, Mine: a.UserID != "" && a.UserID == w.OwnerUserID}
	if out.Mine {
		return out
	}
	w.Spec.Scenarios, w.Notes = []string{}, []string{}
	for i := range w.Stages {
		for j := range w.Stages[i].Evidence {
			if e := &w.Stages[i].Evidence[j]; e.Hidden {
				e.Name, e.Detail = "Hidden scenario", ""
			}
		}
	}
	return out
}

// ListTaskWorkAPI handles GET /api/v1/task-work.
func (s *Server) ListTaskWorkAPI(w http.ResponseWriter, r *http.Request) {
	store := s.taskWorkStore(w)
	if store == nil {
		return
	}
	list, err := store.ListTaskWork(r.Context(), 200)
	if err != nil {
		taskWorkError(w, err)
		return
	}
	out := make([]taskWorkResponse, 0, len(list))
	for i := range list {
		out = append(out, taskWorkView(r.Context(), &list[i]))
	}
	httpResponseJSON(w, map[string]any{"work": out}, http.StatusOK)
}

// GetTaskWorkAPI handles GET /api/v1/tasks/{id}/work; null without work.
func (s *Server) GetTaskWorkAPI(w http.ResponseWriter, r *http.Request) {
	store := s.taskWorkStore(w)
	if store == nil {
		return
	}
	work, err := store.GetTaskWork(r.Context(), r.PathValue("id"))
	if errors.Is(err, service.ErrTaskWorkNotFound) {
		httpResponseJSON(w, map[string]any{"work": nil}, http.StatusOK)
		return
	}
	if err != nil {
		taskWorkError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"work": taskWorkView(r.Context(), work)}, http.StatusOK)
}

// SaveTaskWorkAPI handles PUT /api/v1/tasks/{id}/work: what done means and who
// does it. It can change whenever nothing runs.
func (s *Server) SaveTaskWorkAPI(w http.ResponseWriter, r *http.Request) {
	store := s.taskWorkStore(w)
	if store == nil {
		return
	}
	var spec service.TaskWorkSpec
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&spec); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if err := spec.Normalize(); err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	work, err := store.ChangeTaskWork(r.Context(), r.PathValue("id"), true, func(work *service.TaskWork) error {
		if work.Status == service.TaskWorkRunning {
			return service.TaskWorkConflict("Stop the work before changing it.")
		}
		old := work.Spec
		if old.Kind != spec.Kind || old.Space != spec.Space || old.Project != spec.Project || old.BaseBranch != spec.BaseBranch {
			if work.Status == service.TaskWorkWaiting || work.Parent != nil {
				return service.TaskWorkConflict("The kind of work and its project cannot change once it has started.")
			}
			// The earlier result belongs to another project.
			work.Deliverable = nil
		}
		if len(work.Criteria) > 0 {
			// Keep the planner's criteria and replace the owner's.
			work.Criteria = append(append([]string{}, spec.Criteria...), work.Criteria[min(len(old.Criteria), len(work.Criteria)):]...)
		}
		work.Spec = spec
		return nil
	})
	if err != nil {
		taskWorkError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"work": taskWorkView(r.Context(), work)}, http.StatusOK)
}

type taskWorkActionRequest struct {
	Action string `json:"action"`
	Text   string `json:"text"`
	// Version is the result the owner looked at; approving another one is
	// refused.
	Version string `json:"version"`
}

// TaskWorkActionAPI handles POST /api/v1/tasks/{id}/work.
func (s *Server) TaskWorkActionAPI(w http.ResponseWriter, r *http.Request) {
	store := s.taskWorkStore(w)
	if store == nil {
		return
	}
	var req taskWorkActionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.Text = strings.TrimSpace(req.Text)
	if len(req.Text) > 20000 {
		httpResponse(w, "the text is too long", http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	var err error
	switch req.Action {
	case "note":
		if req.Text == "" {
			httpResponse(w, "the message is empty", http.StatusBadRequest)
			return
		}
		err = store.AddTaskWorkNote(r.Context(), id, req.Text)
	case "stop":
		err = store.StopTaskWork(r.Context(), id)
		if errors.Is(err, service.ErrTaskWorkLost) {
			var stopped *service.TaskWork
			stopped, err = store.ChangeTaskWork(r.Context(), id, false, func(work *service.TaskWork) error {
				if work.Status != service.TaskWorkWaiting {
					return service.TaskWorkConflict("Nothing is running.")
				}
				work.Status, work.WaitingFor, work.Message = service.TaskWorkCancelled, "", "Stopped."
				return nil
			})
			if err == nil {
				s.stopParts(r.Context(), store, stopped.Parts)
			}
		}
	case "start", "approve", "reject", "continue":
		err = s.runTaskWorkAction(r.Context(), store, id, req)
	default:
		httpResponse(w, "unknown action", http.StatusBadRequest)
		return
	}
	if err != nil {
		taskWorkError(w, err)
		return
	}
	s.GetTaskWorkAPI(w, r)
}

func (s *Server) runTaskWorkAction(ctx context.Context, store service.TaskWorkStorer, id string, req taskWorkActionRequest) error {
	before, err := store.GetTaskWork(ctx, id)
	if err != nil {
		return err
	}
	if before.Parent != nil {
		return s.actOnPart(ctx, store, before, req)
	}
	if before.PartsOpen() && before.OwnerUserID == taskWorkCaller(ctx) {
		switch {
		case req.Action == "reject" && before.Status == service.TaskWorkWaiting && req.Text != "":
			s.stopParts(ctx, store, before.Parts)
		case req.Action == "continue" && before.Status == service.TaskWorkWaiting, req.Action == "start" && before.Status == service.TaskWorkCancelled:
			s.queueStuckParts(ctx, store, before.Parts, req.Text)
			req.Text = ""
		}
	}
	return s.startTaskWork(ctx, store, id, req)
}

func taskWorkCaller(ctx context.Context) string {
	a, _ := service.AccessPrincipalFromContext(ctx)
	return a.UserID
}

// startTaskWork applies the owner's decision and runs the work.
func (s *Server) startTaskWork(ctx context.Context, store service.TaskWorkStorer, id string, req taskWorkActionRequest) error {
	bound, err := s.bindRuntimePrincipal(ctx, "task")
	if err != nil {
		return service.TaskWorkConflict("You are not allowed to run agents in this workspace.")
	}
	p, _, _ := service.ExecutionFromContext(bound)
	if s.liveTaskWork(p.UserID) >= taskWorkMaxPerOwner {
		return service.TaskWorkConflict(fmt.Sprintf("You already have %d tasks running; wait for one to finish.", taskWorkMaxPerOwner))
	}
	task, err := s.taskStore.GetTask(ctx, id)
	if err != nil {
		return err
	}
	if task == nil {
		return service.ErrTaskWorkNotFound
	}
	if err := s.persistRuntimeRun(bound); err != nil {
		return err
	}
	work, err := store.ChangeTaskWork(ctx, id, false, func(work *service.TaskWork) error {
		if err := applyTaskWorkAction(work, task, req); err != nil {
			return err
		}
		if err := work.Spec.Ready(); err != nil {
			return service.TaskWorkConflict("Not ready: " + err.Error() + ".")
		}
		if work.Spec.BudgetCents > 0 && work.CostCents >= work.Spec.BudgetCents {
			return service.TaskWorkConflict("The budget is used up; raise it first.")
		}
		work.Status, work.WaitingFor, work.Message = service.TaskWorkRunning, "", ""
		work.RunID, work.ProvenanceRunID = ulid.Make().String(), p.RunID
		return nil
	})
	if err != nil {
		return err
	}
	s.launchTaskWork(bound, store, work)
	return nil
}

// applyTaskWorkAction decides which stage the owner's decision leads to.
func applyTaskWorkAction(w *service.TaskWork, task *service.Task, req taskWorkActionRequest) error {
	addFeedback := func() {
		if req.Text != "" {
			w.Feedback = strings.TrimSpace(w.Feedback + "\n\nThe owner says: " + req.Text)
		}
	}
	if req.Action == "start" {
		if w.Status != service.TaskWorkDraft && w.Status != service.TaskWorkCancelled {
			return service.TaskWorkConflict("The work has already started.")
		}
		w.Retries = 0
		if w.Parent != nil {
			w.Stage = service.TaskStageProduce
			return nil
		}
		w.Brief = strings.TrimSpace(task.Title + "\n\n" + task.Description)
		if w.PartsOpen() && w.Stage == service.TaskStageProduce && w.Parts[0].TaskID != "" {
			return nil // go on with the parts that are left
		}
		w.Stage, w.Feedback, w.Parts, w.PartsDone = service.TaskStagePlan, "", nil, false
		return nil
	}
	if w.Status != service.TaskWorkWaiting {
		return service.TaskWorkConflict("The work is not waiting for you; reload.")
	}
	switch req.Action {
	case "approve":
		switch {
		case w.WaitingFor == service.TaskWaitPlan:
			return nil // the stage is already produce
		case w.Deliverable == nil || w.Deliverable.Version == "":
			return service.TaskWorkConflict("There is no result to approve.")
		case w.WaitingFor != service.TaskWaitApproval && (w.WaitingFor != service.TaskWaitProblem || w.Stage != service.TaskStageVerify):
			// The owner may overrule the verifier, but not failed checks.
			return service.TaskWorkConflict("This result cannot be approved.")
		case req.Version != w.Deliverable.Version:
			return service.TaskWorkConflict("The result changed since you looked at it; reload.")
		}
		w.Stage = service.TaskStageDeliver
	case "reject":
		if req.Text == "" {
			return service.TaskWorkConflict("Say what should change.")
		}
		w.Retries = 0
		if w.PartsOpen() && w.WaitingFor == service.TaskWaitProblem {
			// Planned again, around what is already finished.
			for _, p := range w.Parts {
				if p.Status == service.TaskWorkDone {
					w.Feedback += "\n- Already finished and in place: " + p.Title
				}
			}
			addFeedback()
			w.Stage, w.Parts = service.TaskStagePlan, nil
			return nil
		}
		addFeedback()
		if w.WaitingFor == service.TaskWaitPlan || w.WaitingFor == service.TaskWaitQuestion {
			w.Stage = service.TaskStagePlan
		} else {
			w.Stage = service.TaskStageProduce
		}
	case "continue":
		if w.WaitingFor == service.TaskWaitApproval || w.WaitingFor == service.TaskWaitPlan {
			return service.TaskWorkConflict("Approve it or send it back.")
		}
		if w.WaitingFor == service.TaskWaitQuestion && req.Text == "" {
			return service.TaskWorkConflict("Write an answer.")
		}
		if w.WaitingFor == service.TaskWaitQuestion {
			req.Text = "You asked: " + w.Message + "\nAnswer: " + req.Text
		}
		addFeedback()
		w.Retries = 0
		if w.Stage != service.TaskStagePlan && (req.Text != "" || w.Feedback != "") {
			w.Stage = service.TaskStageProduce
		}
	}
	return nil
}

// ChannelMessageTaskAPI handles POST /api/v1/channels/{id}/messages/{message}/task:
// it turns a message into a task of the caller and links its thread. Nothing
// runs until the caller starts the task.
func (s *Server) ChannelMessageTaskAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	works := s.taskWorkStore(w)
	if works == nil || s.taskStore == nil {
		return
	}
	var req struct {
		Title string `json:"title"`
	}
	if !nativeauth.DecodeBodyLimit(w, r, &req, 8<<10) {
		return
	}
	ctx, channelID := r.Context(), r.PathValue("id")
	ch, err := store.GetChannel(ctx, channelID)
	if err != nil {
		channelError(w, r, err)
		return
	}
	if !ch.IsMember {
		channelError(w, r, service.ChannelForbidden("join the channel first"))
		return
	}
	msg, err := store.GetChannelMessage(ctx, channelID, r.PathValue("message"))
	if err != nil {
		channelError(w, r, err)
		return
	}
	if msg.DeletedAt != "" || strings.TrimSpace(msg.Content) == "" {
		channelError(w, r, service.ChannelInvalid("the message has no text"))
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		line, _, _ := strings.Cut(strings.TrimSpace(msg.Content), "\n")
		title = clipChannelText(line, 120)
	}
	root := msg.ThreadRootID
	if root == "" {
		root = msg.ID
	}
	a, _ := service.AccessPrincipalFromContext(ctx)
	task, err := s.taskStore.CreateTask(ctx, service.Task{
		Title: title, Status: service.TaskStatusTodo, CreatedBy: s.getUserEmail(r), UpdatedBy: a.UserID,
		Description: fmt.Sprintf("%s\n\n[From #%s](#/channels/%s?thread=%s)", msg.Content, channelLabel(ch), channelID, root),
	})
	if err != nil {
		taskWorkError(w, err)
		return
	}
	work, err := works.ChangeTaskWork(ctx, task.ID, true, func(work *service.TaskWork) error {
		work.ChannelID, work.ThreadRootID = channelID, root
		return work.Spec.Normalize()
	})
	if err != nil {
		taskWorkError(w, err)
		return
	}
	card, err := store.PostChannelMessage(ctx, service.ChannelMessage{
		ChannelID: channelID, ThreadRootID: root, Content: "Created a task: " + title, Via: taskWorkVia(task.ID, title),
	})
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"task": task, "work": taskWorkView(ctx, work), "message": card}, http.StatusCreated)
}

// noteTaskWorkFromThread hands the owner's reply in a linked thread to the
// work: a running agent reads it, a question it asked is answered by it. It
// reports false when nothing takes the reply.
func (s *Server) noteTaskWorkFromThread(ctx context.Context, msg *service.ChannelMessage) bool {
	store, ok := s.store.(service.TaskWorkStorer)
	if !ok || msg.ThreadRootID == "" || strings.TrimSpace(msg.Content) == "" {
		return false
	}
	for _, m := range msg.Mentions {
		if m.Kind == service.ChannelMemberAgent {
			return false
		}
	}
	id, err := store.TaskWorkInThread(ctx, msg.ChannelID, msg.ThreadRootID)
	if err != nil || id == "" {
		return false
	}
	work, err := store.GetTaskWork(ctx, id)
	if err != nil {
		return false
	}
	if work.Status == service.TaskWorkRunning {
		return store.AddTaskWorkNote(ctx, id, msg.Content) == nil
	}
	return work.WaitingFor == service.TaskWaitQuestion &&
		s.runTaskWorkAction(ctx, store, id, taskWorkActionRequest{Action: "continue", Text: msg.Content}) == nil
}

// TaskWorkFileAPI handles GET /api/v1/tasks/{id}/work/file?name=: a file of
// the result, so it can be looked at before it is approved.
func (s *Server) TaskWorkFileAPI(w http.ResponseWriter, r *http.Request) {
	store := s.taskWorkStore(w)
	if store == nil {
		return
	}
	work, err := store.GetTaskWork(r.Context(), r.PathValue("id"))
	if err != nil {
		taskWorkError(w, err)
		return
	}
	name := r.URL.Query().Get("name")
	i := -1
	if work.Deliverable != nil {
		i = slices.IndexFunc(work.Deliverable.Files, func(f service.TaskWorkFile) bool { return f.Name == name })
	}
	if i < 0 || !filepath.IsLocal(work.WorkspaceID) || !filepath.IsLocal(work.TaskID) {
		httpResponse(w, "file not found", http.StatusNotFound)
		return
	}
	root, err := os.OpenRoot(filepath.Join(s.taskWorkspaceBase(), "workspaces", work.WorkspaceID, filepath.FromSlash(taskWorkDir(work.TaskID))))
	if err != nil {
		httpResponse(w, "the file is no longer in the work directory", http.StatusNotFound)
		return
	}
	defer root.Close() //nolint:errcheck
	f, err := root.Open(name)
	if err != nil {
		httpResponse(w, "the file is no longer in the work directory", http.StatusNotFound)
		return
	}
	defer f.Close() //nolint:errcheck
	// The agent may have replaced the file since, so its type is read again.
	contentType, _, _, err := inspectStorageFile(f)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		httpResponse(w, "the file could not be read", http.StatusInternalServerError)
		return
	}
	disposition := "attachment"
	switch {
	case mediaInlineContentType(contentType):
		disposition = "inline"
	case strings.HasPrefix(contentType, "text/"):
		disposition, contentType = "inline", "text/plain; charset=utf-8"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", disposition+"; filename*=UTF-8''"+urlPathEscape(path.Base(name)))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, "", time.Time{}, f)
}
