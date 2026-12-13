package service

import (
	"context"
	"errors"
	"time"
)

// Chats activity and agent messages.
//
// Activity is what the conversation list shows beside each title: a run is
// answering it now, or a run finished since the person last opened it.
//
// Agent messages let the chats working on one Developer Space project talk to
// each other: one conversation's model leaves a message for another, and the
// recipient receives it as a user message at its next step (or when it is
// next woken). Every record is owner scoped; a person's chats only ever reach
// that person's other chats.

// ErrChatAgentLimit refuses a message when the recipient already has many
// undelivered messages or the sender sent too many recently, which stops two
// agents from answering each other forever.
var ErrChatAgentLimit = errors.New("too many agent messages; wait for the recipient to read them")

// ChatAgentMessageMaxBytes bounds one agent message.
const ChatAgentMessageMaxBytes = 16 << 10

type PlaygroundActivity struct {
	// Running are conversations a live background run is answering.
	Running []string `json:"running"`
	// Unread are conversations whose last run finished after the person last
	// opened them.
	Unread []string `json:"unread"`
	// Inbox counts undelivered agent messages per conversation.
	Inbox map[string]int `json:"inbox"`
}

type ChatAgentMessage struct {
	ID                 string `json:"id"`
	FromConversationID string `json:"from_conversation_id"`
	FromTitle          string `json:"from_title"`
	ToConversationID   string `json:"to_conversation_id"`
	Body               string `json:"body"`
	CreatedAt          string `json:"created_at"`
}

// ChatAgentPeer is another conversation working on the same project.
type ChatAgentPeer struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Running   bool   `json:"running"`
	UpdatedAt string `json:"updated_at"`
}

// ChatAgentStorer is type-asserted like PlaygroundRunStorer.
type ChatAgentStorer interface {
	GetPlaygroundActivity(ctx context.Context, owner string) (*PlaygroundActivity, error)
	MarkPlaygroundSeen(ctx context.Context, owner, id string) error
	// ListChatAgentPeers lists the owner's conversations that have the
	// Developer Space tools on for project, newest activity first.
	ListChatAgentPeers(ctx context.Context, owner, project string, limit uint) ([]ChatAgentPeer, error)
	// SendChatAgentMessage stores a message from one of the owner's
	// conversations to another. Both must belong to owner.
	SendChatAgentMessage(ctx context.Context, owner, from, to, body string) (*ChatAgentMessage, error)
	// ClaimChatAgentMessages marks the recipient's undelivered messages as
	// delivered and returns them, oldest first.
	ClaimChatAgentMessages(ctx context.Context, owner, to string, limit uint) ([]ChatAgentMessage, error)

	// QueueChatMessage stores a message the person wrote while a background
	// run answered the conversation. It fails with ErrChatAgentLimit when
	// too many are waiting.
	QueueChatMessage(ctx context.Context, owner, conversationID, content string) (*ChatQueuedMessage, error)
	// ListChatQueuedMessages returns the undelivered ones, oldest first.
	ListChatQueuedMessages(ctx context.Context, owner, conversationID string) ([]ChatQueuedMessage, error)
	// DeleteChatQueuedMessage removes an undelivered one (the person took it back).
	DeleteChatQueuedMessage(ctx context.Context, owner, conversationID, id string) error
	// ClaimChatQueuedMessages marks the undelivered ones delivered and
	// returns them, oldest first; each is delivered once.
	ClaimChatQueuedMessages(ctx context.Context, owner, conversationID string) ([]ChatQueuedMessage, error)

	// MarkPlaygroundRunResume records that the conversation's background run
	// was cut short by a shutdown and should be resumed as the execution
	// provenance runID when the server starts again.
	MarkPlaygroundRunResume(ctx context.Context, owner, conversationID, runID string) error
	// ClearPlaygroundRunResume drops the request (the person stopped the run).
	ClearPlaygroundRunResume(ctx context.Context, owner, conversationID string) error
	// TakePlaygroundRunResumes returns the pending resume requests and clears
	// them, so each is resumed by one replica only. Requests older than
	// maxAge are dropped.
	TakePlaygroundRunResumes(ctx context.Context, maxAge time.Duration, limit uint) ([]PlaygroundRunResume, error)
}

// PlaygroundRunResume is a background run to resume after a restart.
type PlaygroundRunResume struct {
	OwnerUserID    string
	ConversationID string
	RunID          string
}

// ChatQueuedMessage is a message waiting for the next step of a background run.
type ChatQueuedMessage struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Content        string `json:"content"`
	CreatedAt      string `json:"created_at"`
}

// ChatQueuedMessageMaxBytes bounds one queued message; ChatQueuedMessageLimit
// how many may wait in one conversation.
const (
	ChatQueuedMessageMaxBytes = 256 << 10
	ChatQueuedMessageLimit    = 50
)
