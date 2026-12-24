package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// Chats subagents are child runs a Chats turn starts through the `subagent`
// tool (OpenCode's subagent): each runs its own agentic loop on the server in
// a fresh context, the parent turn waits for it before answering, and the
// reader can open it to watch its steps. They are stored so a child stays
// readable after a reload or on another device.

var (
	// ErrChatSubagentNotFound covers unknown runs and runs of another account
	// or workspace alike, so ownership cannot be probed.
	ErrChatSubagentNotFound = errors.New("subagent run not found")
)

const (
	ChatSubagentQueued    = "queued"
	ChatSubagentRunning   = "running"
	ChatSubagentCompleted = "completed"
	ChatSubagentFailed    = "failed"
	ChatSubagentCancelled = "cancelled"

	// ChatSubagentEventsMax bounds the steps stored per run; later steps are
	// still executed but recorded only as a count.
	ChatSubagentEventsMax = 20000
	// ChatSubagentEventMaxBytes bounds one stored step; longer text is cut.
	ChatSubagentEventMaxBytes = 64 << 10
	// ChatSubagentStaleAfterSeconds marks a running row without a heartbeat
	// as interrupted (its replica stopped).
	ChatSubagentStaleAfterSeconds = 90
)

// ChatSubagentTerminal reports whether a status is final.
func ChatSubagentTerminal(status string) bool {
	return status == ChatSubagentCompleted || status == ChatSubagentFailed || status == ChatSubagentCancelled
}

// ChatSubagentRun is one child run.
type ChatSubagentRun struct {
	ID             string `json:"id"`
	WorkspaceID    string `json:"workspace_id"`
	OwnerUserID    string `json:"owner_user_id"`
	ConversationID string `json:"conversation_id,omitempty"`
	// ContinuesRunID is the earlier run whose transcript this one continued.
	ContinuesRunID string `json:"continues_run_id,omitempty"`
	// AgentID is empty for the built-in general subagent.
	AgentID       string          `json:"agent_id,omitempty"`
	AgentName     string          `json:"agent_name"`
	Description   string          `json:"description,omitempty"`
	Task          string          `json:"task,omitempty"`
	Model         string          `json:"model,omitempty"`
	Status        string          `json:"status"`
	Result        string          `json:"result,omitempty"`
	Error         string          `json:"error,omitempty"`
	Artifacts     json.RawMessage `json:"artifacts,omitempty"`
	ArtifactsNote string          `json:"artifacts_note,omitempty"`
	TraceID       string          `json:"trace_id,omitempty"`
	ParentTraceID string          `json:"parent_trace_id,omitempty"`
	EventCount    int             `json:"event_count"`
	// Reported is set once the parent conversation received the final report.
	Reported bool `json:"reported"`
	// Activity is one line on what the run did last.
	Activity    string `json:"activity,omitempty"`
	CreatedAt   string `json:"created_at"`
	StartedAt   string `json:"started_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
	ChatSubagentUsage
	// History is the child's transcript (no system prompt) in the runner's own
	// message shape, kept so a later call can continue it. Never sent to clients.
	History json.RawMessage `json:"-"`
}

// ChatSubagentUsage is what a run spent on model calls, agents it started
// included. UnpricedCalls used a model without a price and are not in
// CostCents.
type ChatSubagentUsage struct {
	ModelCalls    int     `json:"model_calls"`
	UnpricedCalls int     `json:"unpriced_calls"`
	InputTokens   int64   `json:"input_tokens"`
	OutputTokens  int64   `json:"output_tokens"`
	CostCents     float64 `json:"cost_cents"`
}

// ChatSubagentEvent is one step of a child run, in order.
type ChatSubagentEvent struct {
	Seq       int            `json:"seq"`
	Kind      string         `json:"kind"` // text, tool_call, tool_result, error
	Data      map[string]any `json:"data"`
	CreatedAt string         `json:"created_at"`
}

// ChatSubagentUpdate is a partial update of a run; nil fields are kept.
type ChatSubagentUpdate struct {
	Status        *string
	Result        *string
	Error         *string
	Artifacts     json.RawMessage
	ArtifactsNote *string
	History       json.RawMessage
	Started       bool
	Completed     bool
}

// ChatSubagentStorer persists child runs. Every method is scoped to the
// owner and workspace; other rows read as ErrChatSubagentNotFound.
type ChatSubagentStorer interface {
	CreateChatSubagentRun(ctx context.Context, run ChatSubagentRun) (*ChatSubagentRun, error)
	GetChatSubagentRun(ctx context.Context, owner, workspaceID, id string) (*ChatSubagentRun, error)
	// ListChatSubagentRuns lists a conversation's runs, oldest first. ids, when
	// given, selects runs by ID instead (for an unsaved chat).
	ListChatSubagentRuns(ctx context.Context, owner, workspaceID, conversationID string, ids []string) ([]ChatSubagentRun, error)
	UpdateChatSubagentRun(ctx context.Context, owner, workspaceID, id string, update ChatSubagentUpdate) error
	// AddChatSubagentUsage adds one or more model calls to a run's totals.
	AddChatSubagentUsage(ctx context.Context, runID string, usage ChatSubagentUsage) error
	// AppendChatSubagentEvent stores the next step; past the cap it only counts.
	// activity, when set, replaces the run's one-line activity.
	AppendChatSubagentEvent(ctx context.Context, runID, kind, activity string, data map[string]any) (int, error)
	ListChatSubagentEvents(ctx context.Context, owner, workspaceID, id string, after, limit int) ([]ChatSubagentEvent, error)
	// RequestChatSubagentCancel flags a running run; its loop stops at the
	// next check (on any replica).
	RequestChatSubagentCancel(ctx context.Context, owner, workspaceID, id string) error
	// HeartbeatChatSubagentRun renews a running row and reports whether a
	// cancellation was requested.
	HeartbeatChatSubagentRun(ctx context.Context, id string) (cancelRequested bool, err error)
	MarkChatSubagentRunsReported(ctx context.Context, owner, workspaceID string, ids []string) error
	// ClaimChatSubagentReports marks the finished, unreported runs of a
	// conversation (or of ids) reported and returns them; a run is claimed
	// by exactly one caller.
	ClaimChatSubagentReports(ctx context.Context, owner, workspaceID, conversationID string, ids []string) ([]ChatSubagentRun, error)
	// LinkChatSubagentRuns attaches runs started from an unsaved chat to the
	// conversation it became.
	LinkChatSubagentRuns(ctx context.Context, owner, workspaceID, conversationID string, ids []string) error
	// FailStaleChatSubagentRuns marks running rows without a recent heartbeat
	// as failed.
	FailStaleChatSubagentRuns(ctx context.Context, staleSeconds int) (int, error)
}

// ClipChatSubagentText cuts text to n bytes on a UTF-8 boundary.
func ClipChatSubagentText(text string, n int) string {
	if len(text) <= n {
		return text
	}
	cut := n
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return strings.ToValidUTF8(text[:cut], "") + "\n… [cut]"
}
