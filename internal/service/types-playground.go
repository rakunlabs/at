package service

import (
	"context"
	"errors"
)

var (
	// ErrPlaygroundNotFound is returned for unknown conversations and for
	// conversations owned by another user. The two cases are deliberately
	// indistinguishable so ownership cannot be probed.
	ErrPlaygroundNotFound = errors.New("playground conversation not found")
	// ErrPlaygroundConflict is returned when a write cannot be serialized
	// against a concurrent one.
	ErrPlaygroundConflict = errors.New("playground conversation conflict")
	// ErrPlaygroundTooLarge is returned when a request would copy more rows
	// than the store is willing to move in one transaction. Refusing beats
	// truncating: a partially copied transcript is a wrong transcript.
	ErrPlaygroundTooLarge = errors.New("playground conversation too large")
)

// PlaygroundForkMaxMessages caps how many messages a single fork copies. A
// fork reads the whole prefix and rewrites it inside one transaction that
// holds the source row lock, so an unbounded prefix would block every
// concurrent append to the source for an unbounded time. A longer prefix is
// refused with ErrPlaygroundTooLarge (413 at the HTTP layer) rather than
// silently shortened: a partial transcript is a wrong fork, not a smaller one.
const PlaygroundForkMaxMessages = 2000

// PlaygroundHistoryMaxBytes bounds the saved text one model request loads.
const PlaygroundHistoryMaxBytes = 64 << 20

// PlaygroundConversation is a per-user private record of a Chat playground
// session. It is owner scoped only: there is no workspace, no sharing and no
// workspace capability governing it.
type PlaygroundConversation struct {
	ID           string `json:"id" db:"id"`
	OwnerUserID  string `json:"owner_user_id" db:"owner_user_id"`
	Title        string `json:"title" db:"title"`
	SystemPrompt string `json:"system_prompt" db:"system_prompt"`
	ProviderKey  string `json:"provider_key" db:"provider_key"`
	Model        string `json:"model" db:"model"`
	// Config is opaque client state (selected tools, MCP urls/headers, MCP
	// sets, skills). The server never interprets it.
	Config map[string]any `json:"config"`
	// ForkedFromID and ForkedFromSequence record where this conversation
	// branched off: the source conversation and the last message sequence
	// that was copied from it. Both are zero for a conversation started from
	// scratch, and ForkedFromID reverts to zero when the source is deleted
	// (the column is ON DELETE SET NULL, so the fork itself survives).
	ForkedFromID             string `json:"forked_from_id,omitempty" db:"forked_from_id"`
	ForkedFromSequence       int64  `json:"forked_from_sequence,omitempty" db:"forked_from_sequence"`
	ImportedFromShareID      string `json:"imported_from_share_id,omitempty" db:"imported_from_share_id"`
	ImportedFromShareVersion int64  `json:"imported_from_share_version,omitempty" db:"imported_from_share_version"`
	CreatedAt                string `json:"created_at" db:"created_at"`
	UpdatedAt                string `json:"updated_at" db:"updated_at"`
}

// PlaygroundMessage is one durable transcript entry.
type PlaygroundMessage struct {
	// ClientID deduplicates ambiguous append retries within this conversation.
	ClientID       string `json:"client_id,omitempty" db:"client_id"`
	ID             string `json:"id" db:"id"`
	ConversationID string `json:"conversation_id" db:"conversation_id"`
	// Sequence is assigned by the store, never by the client. It is gapless
	// and strictly increasing within a conversation, starting at 1.
	Sequence    int64  `json:"sequence" db:"sequence"`
	Role        string `json:"role" db:"role"`
	ProviderKey string `json:"provider_key" db:"provider_key"`
	Model       string `json:"model" db:"model"`
	// Data is the opaque OpenAI-shaped message body (content, tool_calls,
	// tool_call_id, name, usage, error, attachments). The server
	// validates it only with a size cap on write. Browser completions may
	// resolve saved rows and owner-scoped media references on read.
	Data      map[string]any `json:"data"`
	CreatedAt string         `json:"created_at" db:"created_at"`
}

// PlaygroundRoles are the only accepted message roles.
var PlaygroundRoles = []string{"user", "assistant", "tool"}

// ValidPlaygroundRole reports whether role is storable.
func ValidPlaygroundRole(role string) bool {
	for _, v := range PlaygroundRoles {
		if v == role {
			return true
		}
	}
	return false
}

// PlaygroundStorer deliberately does not extend the composite Storer: the
// server type-asserts it so a backend without playground support degrades to
// 503 instead of failing to satisfy Storer. Every method takes the owner as
// its first scoping argument and must filter on it; a foreign or unknown
// conversation resolves to ErrPlaygroundNotFound so existence never leaks.
type PlaygroundStorer interface {
	// search, when non-empty, keeps conversations whose title contains it
	// (case-insensitive, LIKE metacharacters literal); paging is unchanged.
	ListPlaygroundConversations(ctx context.Context, owner, before, search string, limit uint) ([]PlaygroundConversation, error)
	CreatePlaygroundConversation(ctx context.Context, c PlaygroundConversation) (*PlaygroundConversation, error)
	GetPlaygroundConversation(ctx context.Context, owner, id string) (*PlaygroundConversation, error)
	PatchPlaygroundConversation(ctx context.Context, owner, id string, patch map[string]any) (*PlaygroundConversation, error)
	DeletePlaygroundConversation(ctx context.Context, owner, id string) error
	// ForkPlaygroundConversation branches a new conversation off an existing
	// one: it copies the source settings and every message up to and
	// including fromSequence, renumbered gaplessly from 1. An empty title
	// derives one from the source. fromSequence must name a message that
	// exists in the source, otherwise ErrPlaygroundConflict.
	ForkPlaygroundConversation(ctx context.Context, owner, id string, fromSequence int64, title string) (*PlaygroundConversation, error)
	ListPlaygroundMessages(ctx context.Context, owner, id, before string, limit uint) ([]PlaygroundMessage, error)
	// AppendPlaygroundMessages assigns sequences atomically and bumps the
	// conversation's updated_at in the same transaction.
	AppendPlaygroundMessages(ctx context.Context, owner, id string, items []PlaygroundMessage) ([]PlaygroundMessage, error)
	// TruncatePlaygroundMessages removes every message at or after
	// fromSequence, which is how retry and edit rewind a transcript.
	TruncatePlaygroundMessages(ctx context.Context, owner, id string, fromSequence int64) error
}

// PlaygroundBranchesMax caps archived tails per conversation. Archiving past it
// drops the oldest ones, so retrying indefinitely cannot grow a conversation
// without bound.
const PlaygroundBranchesMax = 500

// PlaygroundBranch is an archived transcript tail: an earlier answer (or an
// earlier version of an edited message and everything after it) that the
// reader can switch back to. Only branches hanging off the active path are
// listed; branches inside an archived tail come back when it does.
type PlaygroundBranch struct {
	ID           string `json:"id"`
	FromSequence int64  `json:"from_sequence"`
	MessageCount int    `json:"message_count"`
	// StartedAt is when the tail's first message was written; siblings at one
	// sequence are ordered by it.
	StartedAt string `json:"started_at"`
	// Role and Preview describe the tail's first message.
	Role    string `json:"role"`
	Preview string `json:"preview"`
}

// PlaygroundBranchStorer keeps earlier versions of a conversation's tail.
// Writes take the conversation lock and refuse while a background run owns
// the transcript, like appends.
type PlaygroundBranchStorer interface {
	// ArchivePlaygroundMessages moves every message at or after fromSequence
	// into a new branch, together with the branches that started inside it.
	// Nothing to move is not an error.
	ArchivePlaygroundMessages(ctx context.Context, owner, id string, fromSequence int64) error
	ListPlaygroundBranches(ctx context.Context, owner, id string) ([]PlaygroundBranch, error)
	// ActivatePlaygroundBranch archives the active tail at the branch's
	// sequence and restores the branch in its place. An unknown branch, or
	// one that is not reachable from the active path, is ErrPlaygroundNotFound.
	ActivatePlaygroundBranch(ctx context.Context, owner, id, branchID string) error
}

// PlaygroundSearchHit is one saved Chats message matching a history search.
type PlaygroundSearchHit struct {
	ConversationID string `json:"conversation_id"`
	Title          string `json:"title"`
	Sequence       int64  `json:"sequence"`
	Role           string `json:"role"`
	CreatedAt      string `json:"created_at"`
	// Text is the message's text; callers cut snippets from it.
	Text string `json:"-"`
}

// PlaygroundSearcher lets a run look through its own account's saved Chats
// conversations. Only the owner's conversations are ever read, and only the
// active path of each (archived branches are not searched).
type PlaygroundSearcher interface {
	// SearchPlaygroundMessages returns user and assistant messages containing
	// every term (case-insensitive), newest first, skipping the conversation
	// named by exclude (the one asking, whose messages are already in context).
	SearchPlaygroundMessages(ctx context.Context, owner, exclude string, terms []string, limit int) ([]PlaygroundSearchHit, error)
	// ReadPlaygroundMessages returns up to limit messages at or after
	// fromSequence, in order.
	ReadPlaygroundMessages(ctx context.Context, owner, id string, fromSequence int64, limit int) ([]PlaygroundMessage, error)
}

// ErrPlaygroundRunBusy is returned when another writer owns the transcript: a
// live background run refuses browser appends, and a run whose receipt was
// lost or replaced may no longer write.
var ErrPlaygroundRunBusy = errors.New("a background run is answering this conversation")

type playgroundRunContextKey struct{}

// ContextWithPlaygroundRun marks writes as coming from the background run that
// holds the conversation's receipt. Without it a write is a browser write.
func ContextWithPlaygroundRun(ctx context.Context, runID string) context.Context {
	return context.WithValue(ctx, playgroundRunContextKey{}, runID)
}

// PlaygroundRunFromContext returns the background run ID, or "".
func PlaygroundRunFromContext(ctx context.Context) string {
	id, _ := ctx.Value(playgroundRunContextKey{}).(string)
	return id
}

// PlaygroundRun is the receipt of a server-side run answering a conversation.
// A receipt whose heartbeat is older than PlaygroundRunStaleAfter is stale: its
// owner stopped renewing it, and a new run may take it over. Writes are fenced
// by run ID, so a stale owner that is still alive can no longer append.
type PlaygroundRun struct {
	ID              string `json:"id"`
	WorkspaceID     string `json:"workspace_id"`
	HeartbeatAt     string `json:"heartbeat_at"`
	CancelRequested bool   `json:"cancel_requested"`
	Stale           bool   `json:"stale"`
}

// PlaygroundRunStaleAfter is the heartbeat age after which a receipt no longer
// blocks other writers. Runs renew every 15 seconds.
const PlaygroundRunStaleAfter = "60 seconds"

// PlaygroundRunStorer serializes background runs per conversation across
// replicas. Every method is owner scoped like PlaygroundStorer.
type PlaygroundRunStorer interface {
	AcquirePlaygroundRun(ctx context.Context, owner, id, runID, workspaceID string) error
	// HeartbeatPlaygroundRun renews the receipt. It fails with
	// ErrPlaygroundRunBusy when the receipt was replaced or cancellation was
	// requested, which tells the owner to stop.
	HeartbeatPlaygroundRun(ctx context.Context, owner, id, runID string) error
	ReleasePlaygroundRun(ctx context.Context, owner, id, runID string) error
	// CancelPlaygroundRun asks the owning replica to stop at its next check.
	// A non-empty runID cancels only that run, so a late Stop from another
	// tab cannot cancel the run that followed it.
	CancelPlaygroundRun(ctx context.Context, owner, id, runID string) error
	// GetPlaygroundRun returns nil when no run holds the conversation.
	GetPlaygroundRun(ctx context.Context, owner, id string) (*PlaygroundRun, error)
}

// PlaygroundMessageReferenceStorer resolves precisely the saved rows the
// browser displayed, never a guessed/latest history window.
type PlaygroundMessageReferenceStorer interface {
	GetPlaygroundMessageReferences(ctx context.Context, owner, conversationID string, ids []string) ([]PlaygroundMessage, error)
	GetPlaygroundMessagePrefix(ctx context.Context, owner, conversationID, beforeID string) ([]string, error)
}
