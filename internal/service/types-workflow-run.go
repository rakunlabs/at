package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrInvalidWorkflowRunQuery reports an unsupported run-history filter.
var ErrInvalidWorkflowRunQuery = errors.New("invalid workflow run query")

// Workflow run history covers non-durable runs (cron, webhook, API, the
// workflow_run tool), which execute on in-memory goroutines. Durable runs keep
// their own record in WorkflowExecution.
const (
	WorkflowRunRunning     = "running"
	WorkflowRunCompleted   = "completed"
	WorkflowRunFailed      = "failed"
	WorkflowRunCancelled   = "cancelled"
	WorkflowRunInterrupted = "interrupted" // owning process stopped heartbeating
)

// WorkflowRunHandledError is a node failure the run survived (on_error
// continue/error_output). It is recorded because a run that "completed" while
// skipping a failed step is exactly what nobody notices otherwise.
type WorkflowRunHandledError struct {
	NodeID   string `json:"node_id"`
	NodeType string `json:"node_type"`
	Error    string `json:"error"`
}

type WorkflowRun struct {
	ID             string                    `json:"id"`
	WorkspaceID    string                    `json:"workspace_id"`
	WorkflowID     string                    `json:"workflow_id"`
	OwnerUserID    string                    `json:"owner_user_id"`
	Source         string                    `json:"source"`
	TriggerID      string                    `json:"trigger_id"`
	Status         string                    `json:"status"`
	Error          string                    `json:"error"`
	FailedNodeID   string                    `json:"failed_node_id"`
	FailedNodeType string                    `json:"failed_node_type"`
	HandledErrors  []WorkflowRunHandledError `json:"handled_errors"`
	StartedAt      time.Time                 `json:"started_at"`
	FinishedAt     *time.Time                `json:"finished_at"`
	// Version is the workflow version that ran; nil means the draft.
	Version      *int     `json:"version"`
	EntryNodeIDs []string `json:"entry_node_ids"`
	TraceID      string   `json:"trace_id"`
	// Steps and Data are returned for a single run, not in lists.
	Steps []WorkflowRunStep `json:"steps,omitempty"`
	Data  *WorkflowRunData  `json:"data,omitempty"`
}

// WorkflowRunStep summarises one step over all its executions in a run.
type WorkflowRunStep struct {
	NodeID     string `json:"node_id"`
	NodeType   string `json:"node_type"`
	Status     string `json:"status"` // completed, failed, handled, skipped, running
	Runs       int    `json:"runs"`
	Failed     int    `json:"failed,omitempty"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// WorkflowRunStepData is the latest output of a step.
type WorkflowRunStepData struct {
	Output  json.RawMessage `json:"output,omitempty"`
	Omitted bool            `json:"omitted,omitempty"`
}

// WorkflowRunData is the content of a run. It is kept only while request and
// response bodies are captured for traces, and shorter than the run itself.
type WorkflowRunData struct {
	Inputs         json.RawMessage                `json:"inputs,omitempty"`
	InputsOmitted  bool                           `json:"inputs_omitted,omitempty"`
	Outputs        json.RawMessage                `json:"outputs,omitempty"`
	OutputsOmitted bool                           `json:"outputs_omitted,omitempty"`
	Steps          map[string]WorkflowRunStepData `json:"steps,omitempty"`
}

// WorkflowRunFinish is the terminal state a run is closed with.
type WorkflowRunFinish struct {
	Status         string
	Error          string
	FailedNodeID   string
	FailedNodeType string
	HandledErrors  []WorkflowRunHandledError
	TraceID        string
	Steps          []WorkflowRunStep
	Data           *WorkflowRunData
}

type WorkflowRunQuery struct {
	WorkflowID string
	Status     string // optional; "failed" also matches interrupted runs
	Limit      int
}

type WorkflowRunStorer interface {
	// StartWorkflowRun and FinishWorkflowRun are recorder operations bound to
	// the run's execution identity; they are never exposed as an HTTP write.
	StartWorkflowRun(ctx context.Context, run WorkflowRun) error
	FinishWorkflowRun(ctx context.Context, id string, finish WorkflowRunFinish) error
	HeartbeatWorkflowRuns(ctx context.Context, ids []string) error
	ListWorkflowRuns(ctx context.Context, q WorkflowRunQuery) ([]WorkflowRun, error)
	// GetWorkflowRun returns one run with its steps and data, or nil.
	GetWorkflowRun(ctx context.Context, workflowID, id string) (*WorkflowRun, error)
	// SweepWorkflowRuns marks running rows whose heartbeat is older than
	// staleAfter as interrupted and deletes rows past their retention.
	SweepWorkflowRuns(ctx context.Context, staleAfter, keepCompleted, keepFailed time.Duration) (interrupted, deleted int64, err error)
}
