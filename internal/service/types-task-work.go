package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Work statuses. A waiting work needs its owner; WaitingFor says for what.
const (
	TaskWorkDraft     = "draft"
	TaskWorkRunning   = "running"
	TaskWorkWaiting   = "waiting"
	TaskWorkDone      = "done"
	TaskWorkCancelled = "cancelled"
)

// Stages, in order. The engine decides what comes next, never an agent.
const (
	TaskStagePlan    = "plan"
	TaskStageProduce = "produce"
	TaskStageCheck   = "check"
	TaskStageVerify  = "verify"
	TaskStageApprove = "approve"
	TaskStageDeliver = "deliver"
)

const (
	TaskWaitQuestion = "question"
	TaskWaitPlan     = "plan"
	TaskWaitApproval = "approval"
	TaskWaitProblem  = "problem"
)

// Kinds of work differ in deliverable, checks and delivery only.
const (
	TaskKindSoftware = "software"
	TaskKindMedia    = "media"
	TaskKindDocument = "document"
	TaskKindGeneral  = "general"
)

const (
	TaskWorkMaxItems = 30
	TaskWorkMaxParts = 8
	// TaskWorkRetries is how often failed checks or verification go back to
	// the producer before a person is asked.
	TaskWorkRetries = 2
	// TaskWorkStaleAfter: a running work without a heartbeat this long lost
	// its process and may be taken over.
	TaskWorkStaleAfter = time.Minute
)

// TaskWorkSpec is what the owner decides before the work starts.
type TaskWorkSpec struct {
	Kind     string   `json:"kind"`
	Criteria []string `json:"criteria"`
	// Scenarios are shown to the verifier and the owner only.
	Scenarios []string `json:"scenarios"`
	// Checks are shell commands AT runs itself (software).
	Checks []string `json:"checks"`

	Space      string `json:"space,omitempty"`
	Project    string `json:"project,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`

	PlannerAgentID  string `json:"planner_agent_id,omitempty"`
	ProducerAgentID string `json:"producer_agent_id"`
	VerifierAgentID string `json:"verifier_agent_id"`
	// ApprovePlan stops after planning a large task.
	ApprovePlan bool `json:"approve_plan,omitempty"`
	// KeepWhole never splits the work into parts.
	KeepWhole bool `json:"keep_whole,omitempty"`
	// BudgetCents stops the work when the models cost more; 0 = no limit.
	BudgetCents float64 `json:"budget_cents,omitempty"`
}

func (s *TaskWorkSpec) Normalize() error {
	if s.Kind == "" {
		s.Kind = TaskKindGeneral
	}
	switch s.Kind {
	case TaskKindSoftware, TaskKindMedia, TaskKindDocument, TaskKindGeneral:
	default:
		return fmt.Errorf("unknown kind of work %q", s.Kind)
	}
	for _, list := range []struct {
		name  string
		items *[]string
	}{{"criteria", &s.Criteria}, {"scenarios", &s.Scenarios}, {"checks", &s.Checks}} {
		out := []string{}
		for _, item := range *list.items {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		if len(out) > TaskWorkMaxItems {
			return fmt.Errorf("at most %d %s", TaskWorkMaxItems, list.name)
		}
		for _, item := range out {
			if len(item) > 4000 {
				return fmt.Errorf("an entry of %s is too long", list.name)
			}
		}
		*list.items = out
	}
	if s.BudgetCents < 0 {
		return errors.New("the budget cannot be negative")
	}
	project, err := CleanDeveloperPath(s.Project)
	if err != nil || strings.Contains(project, "/") || strings.HasPrefix(project, "-") {
		return errors.New("project must be a top-level folder of the Developer Space")
	}
	s.Project, s.Space, s.BaseBranch = project, strings.TrimSpace(s.Space), strings.TrimSpace(s.BaseBranch)
	if s.BaseBranch != "" && !ValidDeveloperBranch(s.BaseBranch) {
		return errors.New("the base branch is invalid")
	}
	if s.Kind != TaskKindSoftware {
		s.Checks, s.Space, s.Project, s.BaseBranch = []string{}, "", "", ""
	}
	return nil
}

// Ready reports what is missing to start.
func (s TaskWorkSpec) Ready() error {
	switch {
	case s.ProducerAgentID == "":
		return errors.New("choose the agent that does the work")
	case s.VerifierAgentID == "":
		return errors.New("choose the agent that verifies the work")
	case s.Kind == TaskKindSoftware && s.Project == "":
		return errors.New("choose the project in your Developer Space")
	}
	return nil
}

// TaskEvidence is one thing AT recorded about a stage.
type TaskEvidence struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
	// Hidden marks a scenario: its name is shown to the owner only.
	Hidden bool `json:"hidden,omitempty"`
}

type TaskWorkStage struct {
	Stage     string         `json:"stage"`
	Round     int            `json:"round"`
	Status    string         `json:"status"` // running | passed | failed | interrupted
	AgentID   string         `json:"agent_id,omitempty"`
	Summary   string         `json:"summary,omitempty"`
	Evidence  []TaskEvidence `json:"evidence,omitempty"`
	TraceID   string         `json:"trace_id,omitempty"`
	CostCents float64        `json:"cost_cents,omitempty"`
	// Unpriced counts model calls without a price, so unknown is not free.
	Unpriced  int    `json:"unpriced,omitempty"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at,omitempty"`
}

type TaskWorkFile struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Checksum    string `json:"checksum"`
}

// TaskDeliverable is what is verified and approved: an exact commit, or files
// with their checksums. Version changes with its content.
type TaskDeliverable struct {
	Version  string         `json:"version"`
	Text     string         `json:"text,omitempty"`
	Branch   string         `json:"branch,omitempty"`
	Base     string         `json:"base,omitempty"`
	Worktree string         `json:"worktree,omitempty"`
	Commit   string         `json:"commit,omitempty"`
	Stat     string         `json:"stat,omitempty"`
	Diff     string         `json:"diff,omitempty"`
	Files    []TaskWorkFile `json:"files,omitempty"`
	// Folder is where the files were delivered in workspace Files.
	Folder string `json:"folder,omitempty"`
}

// TaskWorkPart is one piece of a split task. It runs as a sub-task when the
// parts in After (1-based, earlier in the list) are done.
type TaskWorkPart struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Criteria    []string `json:"criteria"`
	After       []int    `json:"after"`
	TaskID      string   `json:"task_id,omitempty"`
	Status      string   `json:"status,omitempty"`
}

// TaskWorkParent links a part to its main task, whose run does it.
type TaskWorkParent struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
	Part   int    `json:"part"`
	// Project is the main task's project; the part works on its worktree.
	Project string `json:"project,omitempty"`
}

// TaskWorkData is the stored document.
type TaskWorkData struct {
	Parent    *TaskWorkParent `json:"parent,omitempty"`
	Parts     []TaskWorkPart  `json:"parts,omitempty"`
	PartsDone bool            `json:"parts_done,omitempty"`
	Spec      TaskWorkSpec    `json:"spec"`
	// Brief is the task's text when the owner started it, so a later edit by
	// somebody else does not steer a run that acts as the owner.
	Brief      string   `json:"brief,omitempty"`
	Stage      string   `json:"stage,omitempty"`
	WaitingFor string   `json:"waiting_for,omitempty"`
	Message    string   `json:"message,omitempty"`
	Plan       string   `json:"plan,omitempty"`
	Criteria   []string `json:"criteria,omitempty"`
	Feedback   string   `json:"feedback,omitempty"`
	Round      int      `json:"round,omitempty"`
	Retries    int      `json:"retries,omitempty"`
	CostCents  float64  `json:"cost_cents,omitempty"`
	Unpriced   int      `json:"unpriced,omitempty"`
	Lessons    []string `json:"lessons,omitempty"`
	// Remarks are the verifier's small findings, for the owner to weigh.
	Remarks     []string         `json:"remarks,omitempty"`
	Stages      []TaskWorkStage  `json:"stages,omitempty"`
	Deliverable *TaskDeliverable `json:"deliverable,omitempty"`
}

// PartsOpen reports whether the work is split and not yet put together.
func (d TaskWorkData) PartsOpen() bool { return len(d.Parts) > 0 && !d.PartsDone }

type TaskWork struct {
	TaskID       string   `json:"task_id"`
	Title        string   `json:"title"`
	WorkspaceID  string   `json:"workspace_id"`
	OwnerUserID  string   `json:"owner_user_id"`
	Status       string   `json:"status"`
	Notes        []string `json:"notes"`
	Activity     string   `json:"activity,omitempty"`
	ChannelID    string   `json:"channel_id,omitempty"`
	ThreadRootID string   `json:"thread_root_id,omitempty"`
	UpdatedAt    string   `json:"updated_at"`
	TaskWorkData

	RunID           string `json:"-"`
	ProvenanceRunID string `json:"-"`
}

var (
	ErrTaskWorkNotFound = errors.New("this task has no work")
	ErrTaskWorkLost     = errors.New("another process took the work over")
)

// TaskWorkConflict is a refusal in the work's present state.
type TaskWorkConflict string

func (e TaskWorkConflict) Error() string { return string(e) }

type TaskWorkStorer interface {
	// GetTaskWork reads the work of a task the caller can read.
	GetTaskWork(ctx context.Context, taskID string) (*TaskWork, error)
	// ListTaskWork lists the workspace's work without diffs, newest first.
	ListTaskWork(ctx context.Context, limit int) ([]TaskWork, error)
	// ChangeTaskWork applies change under the row lock for the owner. create
	// makes the work (owned by the caller) when the task has none.
	ChangeTaskWork(ctx context.Context, taskID string, create bool, change func(*TaskWork) error) (*TaskWork, error)
	AddTaskWorkNote(ctx context.Context, taskID, note string) error
	StopTaskWork(ctx context.Context, taskID string) error
	// TaskWorkInThread finds the caller's running or waiting work linked to a thread.
	TaskWorkInThread(ctx context.Context, channelID, threadRootID string) (string, error)

	// The rest belongs to the run holding runID and needs no live session, so
	// the outcome is recorded even when the owner's sign-in has ended.
	SaveTaskWork(ctx context.Context, work *TaskWork) error
	TakeTaskWorkNotes(ctx context.Context, taskID, runID string) ([]string, error)
	// HoldTaskWork renews the run and reports whether it should stop.
	HoldTaskWork(ctx context.Context, taskID, runID, activity string) (stop bool, err error)
	ReleaseTaskWork(ctx context.Context, taskID, runID string) error
	// ClaimStaleTaskWork takes one running work whose process is gone. Parts
	// are left to their main task unless that was deleted.
	ClaimStaleTaskWork(ctx context.Context, runID string) (*TaskWork, error)
}
