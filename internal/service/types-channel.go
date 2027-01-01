package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Channel kinds.
const (
	ChannelPublic  = "public"
	ChannelPrivate = "private"
	ChannelDM      = "dm"
)

// Channel member and message author kinds.
const (
	ChannelMemberUser    = "user"
	ChannelMemberAgent   = "agent"
	ChannelAuthorSystem  = "system"
	ChannelRoleOwner     = "owner"
	ChannelRoleMember    = "member"
	ChannelMessagePosted = "posted"
	ChannelMessageRun    = "running"
	ChannelMessageFailed = "failed"
	// ChannelMessagePassed is an agent run not called by name that had
	// nothing to add. The row stays for the record; timelines hide it.
	ChannelMessagePassed = "passed"
)

// Bounds shared by the store, the handlers and the agent runtime.
const (
	ChannelMessageMaxBytes  = 65536
	ChannelTopicMaxBytes    = 1024
	ChannelMaxMembers       = 500
	ChannelMaxDMMembers     = 9
	ChannelMaxAgentMentions = 3
	// ChannelMaxHop: an agent's answer may wake another agent by mention
	// only while its hop is below this; a person's message resets to 0.
	ChannelMaxHop = 4
	// ChannelRouterMaxAgents bounds how many agents answer a message nobody
	// mentioned.
	ChannelRouterMaxAgents   = 2
	ChannelPageLimit         = 100
	ChannelNotifyChannelName = "at_channels"
)

var (
	ErrChannelNotFound     = errors.New("channel not found")
	ErrChannelMessageGone  = errors.New("channel message not found")
	ErrChannelNameConflict = errors.New("a channel with this name already exists")
	ErrChannelInvalid      = errors.New("invalid channel request")
	ErrChannelArchived     = errors.New("channel is archived")
	// ErrChannelStorage: channel files need a storage backend that is
	// missing or misconfigured. Wrapped with a reason the handler may show.
	ErrChannelStorage = errors.New("channel file storage unavailable")

	channelNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
)

// ChannelInvalid wraps ErrChannelInvalid with a reason the handler may show.
func ChannelInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrChannelInvalid, fmt.Sprintf(format, args...))
}

// ChannelForbiddenError refuses an action inside a channel the caller can
// see (not a member, not a manager). It matches ErrAccessDenied, so callers
// that treat access errors alike keep working, and carries a reason the
// handler may show instead of a generic workspace refusal.
type ChannelForbiddenError struct {
	Reason string
}

func (e *ChannelForbiddenError) Error() string { return e.Reason }

func (e *ChannelForbiddenError) Is(target error) bool { return target == ErrAccessDenied }

// ChannelForbidden returns a ChannelForbiddenError with a reason.
func ChannelForbidden(reason string) error {
	return &ChannelForbiddenError{Reason: reason}
}

// Channel is a shared conversation inside one workspace.
type Channel struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Topic       string `json:"topic"`
	CreatedBy   string `json:"created_by"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	ArchivedAt  string `json:"archived_at,omitempty"`

	// Caller-relative fields, filled on reads.
	IsMember   bool   `json:"is_member"`
	Role       string `json:"role,omitempty"`
	LastReadID string `json:"last_read_message_id,omitempty"`
	Unread     int    `json:"unread"`
	// ThreadUnread counts threads the caller follows here with new replies.
	ThreadUnread int `json:"thread_unread"`
	// Notify is the caller's own notification mode ("" for non-members).
	Notify       string          `json:"notify,omitempty"`
	LastActivity string          `json:"last_activity_at,omitempty"`
	MemberCount  int             `json:"member_count"`
	Members      []ChannelMember `json:"members,omitempty"`
}

// ChannelMember is one account or agent in a channel.
type ChannelMember struct {
	ChannelID  string `json:"channel_id"`
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Role       string `json:"role"`
	LastReadID string `json:"last_read_message_id,omitempty"`
	AddedBy    string `json:"added_by,omitempty"`
	JoinedAt   string `json:"joined_at"`
	// AutoReply (agents only): the router may pick it for messages nobody
	// mentioned.
	AutoReply bool `json:"auto_reply"`

	// Display name resolved by the handler (username or agent name).
	Name string `json:"name,omitempty"`
}

// ChannelRef names a member without its membership metadata.
type ChannelRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// ChannelMessage is one message in a channel or thread.
type ChannelMessage struct {
	ID           string       `json:"id"`
	ChannelID    string       `json:"channel_id"`
	WorkspaceID  string       `json:"workspace_id"`
	ThreadRootID string       `json:"thread_root_id,omitempty"`
	AuthorKind   string       `json:"author_kind"`
	AuthorID     string       `json:"author_id"`
	Content      string       `json:"content"`
	Mentions     []ChannelRef `json:"mentions"`
	// Referenced are mentioned agents the judge read as only named, not
	// asked; they get no run.
	Referenced []ChannelRef    `json:"referenced"`
	Routing    *ChannelRouting `json:"routing,omitempty"`
	Hop        int             `json:"hop"`
	// Reactions are emoji reactions, most used first.
	Reactions []ChannelReaction `json:"reactions"`
	// Attachments are the files shared with the message.
	Attachments []ChannelAttachment `json:"attachments"`
	// Approval is the card of a tool call waiting for (or decided by) the
	// person the run acts for.
	Approval    *ChannelApprovalCard `json:"approval,omitempty"`
	Status      string               `json:"status"`
	Error       string               `json:"error,omitempty"`
	RunByUserID string               `json:"run_by_user_id,omitempty"`
	TraceID     string               `json:"trace_id,omitempty"`
	ReplyCount  int                  `json:"reply_count"`
	LastReplyAt string               `json:"last_reply_at,omitempty"`
	CreatedAt   string               `json:"created_at"`
	EditedAt    string               `json:"edited_at,omitempty"`
	DeletedAt   string               `json:"deleted_at,omitempty"`
	// PinnedAt is set while the message is pinned in its channel.
	PinnedAt string `json:"pinned_at,omitempty"`
	PinnedBy string `json:"pinned_by,omitempty"`
	// Steps are the tools an agent's answer used, in order.
	Steps []ChannelRunStep `json:"steps,omitempty"`
	// Via is set when automation posted the message for its author.
	Via *ChannelVia `json:"via,omitempty"`
	// The caller's own state of the thread under this message.
	ThreadFollowing  bool   `json:"thread_following,omitempty"`
	ThreadUnread     int    `json:"thread_unread,omitempty"`
	ThreadLastReadID string `json:"thread_last_read_id,omitempty"`
}

// ChannelRunStep is one tool call of an answer. Arguments and results are
// left out on purpose: the tool ran with one person's access, while every
// member reads the message. The trace has the details.
type ChannelRunStep struct {
	Tool   string `json:"tool"`
	Status string `json:"status"` // running | ok | error
	MS     int64  `json:"ms"`
}

// Channel run step statuses and the number kept per answer.
const (
	ChannelStepRunning = "running"
	ChannelStepOK      = "ok"
	ChannelStepError   = "error"
	ChannelMaxSteps    = 200
)

// ChannelVia names the automation that posted a message in its author's
// name: Kind is "workflow", "agent" or "assistant".
type ChannelVia struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// ID is the task of a work card (Kind "task").
	ID string `json:"id,omitempty"`
}

// ChannelAgentResult is how a running answer ended.
type ChannelAgentResult struct {
	Content  string
	Status   string
	Error    string
	TraceID  string
	Mentions []ChannelRef
	// Consulted are agents it asked privately (a receipt on the message).
	Consulted []ChannelRef
	Steps     []ChannelRunStep
	// Attachments are pending files uploaded for the person it ran for.
	Attachments []ChannelAttachment
}

// Notification modes of one person in one channel.
const (
	ChannelNotifyAll      = "all"
	ChannelNotifyMentions = "mentions"
	ChannelNotifyMute     = "mute"
)

// ChannelThread is a thread the caller follows.
type ChannelThread struct {
	Channel ChannelInboxRef `json:"channel"`
	Root    ChannelMessage  `json:"root"`
	Latest  *ChannelMessage `json:"latest,omitempty"`
	Unread  int             `json:"unread"`
}

// ChannelThreadStorer keeps each person's own thread and read state. Every
// method needs membership of the channel.
type ChannelThreadStorer interface {
	// ListChannelThreads lists followed threads, latest reply first.
	ListChannelThreads(ctx context.Context, limit int) ([]ChannelThread, error)
	// MarkChannelThreadRead moves the read position of a followed thread
	// forward, stopping before an answer still being written, and returns it.
	MarkChannelThreadRead(ctx context.Context, channelID, rootID, messageID string) (string, error)
	FollowChannelThread(ctx context.Context, channelID, rootID string, on bool) error
	// MarkChannelUnread makes a message and what follows it unread again,
	// in its thread or in the timeline.
	MarkChannelUnread(ctx context.Context, channelID, messageID string) error
	SetChannelNotify(ctx context.Context, channelID, mode string) error
}

// ChannelRouting records who answers a message and why: for a message nobody
// mentioned, the router's pick; for mentions of several agents, the
// addressee judge's reading. By names the step that decided ("judge",
// "rule:reply", "rule:alone", "none", "fallback").
type ChannelRouting struct {
	By     string             `json:"by"`
	Picked []ChannelRef       `json:"picked"`
	Scores map[string]float64 `json:"scores,omitempty"`
	Reason string             `json:"reason,omitempty"`
}

// ChannelReaction is one emoji on a message and who used it.
type ChannelReaction struct {
	Emoji string   `json:"emoji"`
	Count int      `json:"count"`
	Users []string `json:"users"`
}

// ChannelReactionStorer toggles reactions.
type ChannelReactionStorer interface {
	// SetChannelReaction adds (on) or removes the caller's emoji on a
	// visible message; returns the message's reactions.
	SetChannelReaction(ctx context.Context, channelID, messageID, emoji string, on bool) ([]ChannelReaction, error)
}

// ChannelMessageEdit changes the caller's own message. Content nil keeps
// the text; FileIDs nil keeps the files. Otherwise FileIDs is the full new
// list, in order: kept files of the message plus the caller's pending
// uploads in the channel. Removed files are hidden and swept like files of
// a deleted message.
type ChannelMessageEdit struct {
	Content *string
	FileIDs []string
}

// ChannelMessageEditor edits text and files together.
type ChannelMessageEditor interface {
	EditChannelMessageFiles(ctx context.Context, channelID, messageID string, edit ChannelMessageEdit) (*ChannelMessage, error)
}

// ChannelPinStorer pins timeline messages.
type ChannelPinStorer interface {
	// SetChannelPin pins (on) or unpins a posted root message; members only.
	SetChannelPin(ctx context.Context, channelID, messageID string, on bool) (*ChannelMessage, error)
	// ListChannelPins returns the channel's pinned messages, newest pin first.
	ListChannelPins(ctx context.Context, channelID string) ([]ChannelMessage, error)
}

// ChannelPinsMax bounds the pins of one channel.
const ChannelPinsMax = 50

// ChannelSearchQuery searches messages the caller can read.
type ChannelSearchQuery struct {
	Text      string
	ChannelID string
	// From limits to one author ("user:<id>" or "agent:<id>" form split).
	AuthorKind string
	AuthorID   string
	// HasFile limits to messages with files.
	HasFile bool
	// Before pages by message ID (newest first).
	Before string
	Limit  int
}

// ChannelSearchHit is one matching message with its channel.
type ChannelSearchHit struct {
	Channel ChannelInboxRef `json:"channel"`
	Message ChannelMessage  `json:"message"`
	// Snippet marks matches with «…» (plain text; the client renders it).
	Snippet string `json:"snippet"`
}

// ChannelSearchStorer searches messages.
type ChannelSearchStorer interface {
	SearchChannelMessages(ctx context.Context, q ChannelSearchQuery) ([]ChannelSearchHit, error)
}

// ChannelReactionsPerMessage bounds distinct emoji on one message.
const ChannelReactionsPerMessage = 20

// Channel file limits.
const (
	ChannelFileMaxBytes      = 25 << 20
	ChannelFilesPerMessage   = 10
	ChannelPendingFileHours  = 24
	StorageNamespaceChannels = "channels"
)

// ChannelAttachment is a file on a message (display copy).
type ChannelAttachment struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
}

// ChannelFile is one uploaded file. MessageID is empty while it waits to be
// sent.
type ChannelFile struct {
	ChannelAttachment
	WorkspaceID     string `json:"workspace_id"`
	ChannelID       string `json:"channel_id"`
	MessageID       string `json:"message_id,omitempty"`
	UploadedBy      string `json:"uploaded_by"`
	StorageObjectID string `json:"-"`
	CreatedAt       string `json:"created_at"`
}

// ChannelFileStorer stores file metadata; bytes go through blob.Store.
type ChannelFileStorer interface {
	// CreateChannelFile records an uploaded, not yet sent file. The caller
	// must be able to post in the channel.
	CreateChannelFile(ctx context.Context, file ChannelFile) (*ChannelFile, error)
	// GetChannelFile reads a file the caller may see: attached to a visible
	// message, or their own pending upload.
	GetChannelFile(ctx context.Context, channelID, fileID string) (*ChannelFile, *StoredObject, error)
	// DeletePendingChannelFile removes the caller's own unsent upload.
	DeletePendingChannelFile(ctx context.Context, channelID, fileID string) (*StoredObject, error)
	// SweepPendingChannelFiles removes unsent uploads older than the cutoff
	// and files of deleted messages; returns their storage objects.
	SweepChannelFiles(ctx context.Context, pendingOlderThanHours int) ([]StoredObject, error)
}

// Channel approval states.
const (
	ChannelApprovalPending   = "pending"
	ChannelApprovalApproved  = "approved"
	ChannelApprovalDenied    = "denied"
	ChannelApprovalExpired   = "expired"
	ChannelApprovalCancelled = "cancelled"
	// ChannelApprovalArgsMax bounds the arguments shown on a card.
	ChannelApprovalArgsMax = 4096
)

// ChannelApproval is one tool call an agent wants to make in a channel. It
// executes with the authority of the person the run acts for, so only that
// person decides; the decision is taken once and bound to the call by
// ArgsHash.
type ChannelApproval struct {
	ID          string         `json:"id"`
	WorkspaceID string         `json:"workspace_id"`
	ChannelID   string         `json:"channel_id"`
	MessageID   string         `json:"message_id"`
	AgentID     string         `json:"agent_id"`
	RunByUserID string         `json:"run_by_user_id"`
	ToolName    string         `json:"tool_name"`
	Arguments   map[string]any `json:"arguments"`
	ArgsHash    string         `json:"args_hash"`
	Status      string         `json:"status"`
	// AllowGrant is the standing grant ("go *") the person may allow for
	// the rest of the thread instead of this call only; Remember is set when
	// they chose it.
	AllowGrant string `json:"allow_grant,omitempty"`
	Remember   bool   `json:"remember,omitempty"`
	DecidedBy  string `json:"decided_by,omitempty"`
	DecidedAt  string `json:"decided_at,omitempty"`
	CreatedAt  string `json:"created_at"`
	ExpiresAt  string `json:"expires_at"`
}

// ChannelApprovalCard is the copy shown on the agent's message.
type ChannelApprovalCard struct {
	ID          string `json:"id"`
	Tool        string `json:"tool"`
	Arguments   string `json:"arguments"`
	Status      string `json:"status"`
	AllowGrant  string `json:"allow_grant,omitempty"`
	Remember    bool   `json:"remember,omitempty"`
	RunByUserID string `json:"run_by_user_id"`
	DecidedAt   string `json:"decided_at,omitempty"`
	ExpiresAt   string `json:"expires_at"`
}

// ChannelEventApprovalDecided wakes the run waiting on an approval. It goes
// to the hub's waiters only, never to sockets (they get message.updated).
const ChannelEventApprovalDecided = "approval.decided"

// ChannelSettings is the per-workspace channel behaviour.
type ChannelSettings struct {
	WorkspaceID   string `json:"workspace_id"`
	JudgeProvider string `json:"judge_provider"`
	RouterEnabled bool   `json:"router_enabled"`
	UpdatedBy     string `json:"updated_by,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// ChannelMessageQuery selects a page of messages. Root messages of the
// channel are returned unless ThreadRootID is set, in which case the root
// and its replies are returned. Before and After are exclusive message IDs.
type ChannelMessageQuery struct {
	ThreadRootID string
	Before       string
	After        string
	Limit        int
}

// ChannelThreadReplyStorer reads agent answers kept in threads, so an agent
// called from the timeline sees what was answered under earlier messages.
type ChannelThreadReplyStorer interface {
	// ListChannelAgentReplies returns, per root ID, the newest perRoot posted
	// agent replies (oldest first) of visible threads in the channel.
	ListChannelAgentReplies(ctx context.Context, channelID string, rootIDs []string, perRoot int) (map[string][]ChannelMessage, error)
}

// ChannelRecallStorer finds older messages related to a new one, so an agent
// sees earlier discussion of the same subject that has left its history
// window.
type ChannelRecallStorer interface {
	// RecallChannelMessages returns up to limit posted messages of the
	// channel (timeline and threads) older than beforeID that match at least
	// minMatch of the prefix terms, best match first.
	RecallChannelMessages(ctx context.Context, channelID string, terms []string, minMatch int, beforeID string, limit int) ([]ChannelMessage, error)
}

// ChannelNotesMaxBytes bounds a channel's notes.
const ChannelNotesMaxBytes = 32 << 10

// ErrChannelNotesConflict: the notes changed since they were read.
var ErrChannelNotesConflict = errors.New("the channel notes changed since they were opened")

// ChannelNotes is a channel's Markdown notes (its "AGENTS.md"): standing
// context every agent answering in the channel reads.
type ChannelNotes struct {
	ChannelID     string `json:"channel_id"`
	Content       string `json:"content"`
	Version       int64  `json:"version"`
	UpdatedByKind string `json:"updated_by_kind,omitempty"`
	UpdatedByID   string `json:"updated_by_id,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
	// Filled by the handler.
	UpdatedByName string `json:"updated_by_name,omitempty"`
}

// ChannelNotesStorer reads and writes channel notes. Reading follows channel
// visibility; writing needs membership of an unarchived channel. byAgentID
// attributes a write to an agent member (an agent run acting for the
// caller); expectVersion, when set, must match the stored version.
type ChannelNotesStorer interface {
	GetChannelNotes(ctx context.Context, channelID string) (*ChannelNotes, error)
	SaveChannelNotes(ctx context.Context, channelID, content string, expectVersion *int64, byAgentID string) (*ChannelNotes, error)
}

// ChannelEvent is the payload of a channel notification. It carries
// identifiers only; subscribers re-read content under their own access.
type ChannelEvent struct {
	Type        string `json:"type"`
	WorkspaceID string `json:"ws"`
	ChannelID   string `json:"channel"`
	MessageID   string `json:"message,omitempty"`
	ThreadID    string `json:"thread,omitempty"`
	MemberKind  string `json:"member_kind,omitempty"`
	MemberID    string `json:"member_id,omitempty"`
	// Detail is a short, non-sensitive label for transient run events
	// (the tool an agent is calling). Never message content.
	Detail string `json:"detail,omitempty"`
	// Text, Offset and Call carry a running answer's text as it is written
	// (run.text). Offset is where Text starts in the text of model call
	// Call; a higher Call starts the text over. Members only: the socket
	// forwards it after its visibility check, like every channel event.
	Text   string `json:"text,omitempty"`
	Offset int    `json:"offset,omitempty"`
	Call   int    `json:"call,omitempty"`
	// Step and StepIndex report a tool call of a running answer
	// (run.progress), once when it starts and once when it ends.
	Step      *ChannelRunStep `json:"step,omitempty"`
	StepIndex int             `json:"step_index,omitempty"`
}

// Channel event types.
const (
	ChannelEventMessageCreated = "message.created"
	ChannelEventMessageUpdated = "message.updated"
	ChannelEventMessageDeleted = "message.deleted"
	ChannelEventMemberChanged  = "member.changed"
	ChannelEventChannelUpdated = "channel.updated"
	ChannelEventRead           = "read"
	// Transient run events, sent with NotifyChannelEvent and never stored.
	ChannelEventRunProgress = "run.progress"
	ChannelEventRunCancel   = "run.cancel"
	// ChannelEventRunText: part of a running answer's text (see Text).
	ChannelEventRunText = "run.text"
	// ChannelEventTyping: a person is writing in the channel (ThreadID set
	// for a thread). Transient; sockets show it for a few seconds.
	ChannelEventTyping = "typing"
	// ChannelEventPresence: a person has Channels open (Detail "online",
	// repeated while connected) or closed it ("offline"). Sent to the whole
	// workspace, without a channel.
	ChannelEventPresence = "presence"
)

// ChannelStorer persists channels. Every method resolves the caller from the
// context's access principal and enforces visibility itself: private
// channels and DMs are reachable only by their members, and a hidden channel
// answers ErrChannelNotFound exactly like an unknown one.
type ChannelStorer interface {
	ListChannels(ctx context.Context, includeBrowsable bool) ([]Channel, error)
	GetChannel(ctx context.Context, id string) (*Channel, error)
	CreateChannel(ctx context.Context, channel Channel, members []ChannelRef) (*Channel, error)
	OpenDirectMessage(ctx context.Context, members []ChannelRef) (*Channel, error)
	UpdateChannel(ctx context.Context, id string, name, topic *string) (*Channel, error)
	ArchiveChannel(ctx context.Context, id string, archived bool) (*Channel, error)

	ListChannelMembers(ctx context.Context, channelID string) ([]ChannelMember, error)
	JoinChannel(ctx context.Context, channelID string) error
	AddChannelMembers(ctx context.Context, channelID string, members []ChannelRef) error
	RemoveChannelMember(ctx context.Context, channelID string, member ChannelRef) error
	// SetChannelAgentAutoReply turns routing to an agent member on or off.
	// Channel owners and workspace administrators only.
	SetChannelAgentAutoReply(ctx context.Context, channelID, agentID string, on bool) error
	// MarkChannelRead moves the timeline's read position forward, stopping
	// before an answer still being written, and returns it. Threads have
	// their own position.
	MarkChannelRead(ctx context.Context, channelID, messageID string) (string, error)

	ListChannelMessages(ctx context.Context, channelID string, q ChannelMessageQuery) ([]ChannelMessage, error)
	GetChannelMessage(ctx context.Context, channelID, messageID string) (*ChannelMessage, error)
	PostChannelMessage(ctx context.Context, msg ChannelMessage) (*ChannelMessage, error)
	EditChannelMessage(ctx context.Context, channelID, messageID, content string) (*ChannelMessage, error)
	DeleteChannelMessage(ctx context.Context, channelID, messageID string) error
	// SetChannelMessageRouting stores who answers the caller's own message
	// and which mentioned agents were only referenced.
	SetChannelMessageRouting(ctx context.Context, channelID, messageID string, routing ChannelRouting, referenced []ChannelRef) error

	GetChannelSettings(ctx context.Context) (*ChannelSettings, error)
	// SaveChannelSettings needs workspace.write.
	SaveChannelSettings(ctx context.Context, settings ChannelSettings) (*ChannelSettings, error)

	// FilterSubscribableChannels returns the subset of ids the caller may
	// receive events for: public channels of the caller's workspace and
	// channels the caller is a member of.
	FilterSubscribableChannels(ctx context.Context, ids []string) ([]string, error)
}

// ChannelRunStorer is the machine side used by agent runs: it writes an
// agent's message in a channel the poster belongs to, and is not reachable
// from browser requests.
type ChannelRunStorer interface {
	// StartChannelAgentMessage inserts a running placeholder authored by the
	// agent. The caller (the poster) must be a member and the agent too.
	StartChannelAgentMessage(ctx context.Context, msg ChannelMessage) (*ChannelMessage, error)
	// FinishChannelAgentMessage completes a running answer.
	FinishChannelAgentMessage(ctx context.Context, messageID string, result ChannelAgentResult) (*ChannelMessage, error)
	HeartbeatChannelAgentMessages(ctx context.Context, messageIDs []string) error
	// FailStaleChannelRuns marks running messages whose heartbeat is older
	// than the cutoff as failed and returns how many changed.
	FailStaleChannelRuns(ctx context.Context, olderThanSeconds int) (int, error)
	// NotifyChannelEvent publishes a transient event to every replica.
	NotifyChannelEvent(ctx context.Context, ev ChannelEvent) error

	// CreateChannelApproval puts an approval card on the caller's running
	// agent message. The caller is the person the run acts for. allowGrant,
	// when set, is offered as "allow in this thread".
	CreateChannelApproval(ctx context.Context, messageID, toolName string, arguments map[string]any, argsHash, allowGrant string, ttlSeconds int) (*ChannelApproval, error)
	// GetChannelApproval reads an approval of the caller's own run.
	GetChannelApproval(ctx context.Context, id string) (*ChannelApproval, error)
	// CloseChannelApproval moves a pending approval to expired or cancelled.
	CloseChannelApproval(ctx context.Context, id, status string) error
}

// ChannelApprovalStorer is the person's side of approvals.
type ChannelApprovalStorer interface {
	// DecideChannelApproval approves or denies a pending, unexpired approval.
	// Only the person the run acts for may decide; anything else is
	// ErrChannelNotFound. remember (with approve) also allows the card's
	// AllowGrant for the thread; it is ignored when the card offers none.
	DecideChannelApproval(ctx context.Context, id string, approve, remember bool) (*ChannelApproval, error)
	// ListPendingChannelApprovals lists the caller's approvals waiting for a
	// decision in the selected workspace, newest first.
	ListPendingChannelApprovals(ctx context.Context) ([]ChannelApproval, error)
}

// ChannelDeveloperState is what a channel conversation remembers about the
// Developer Space tools for one person: the project they address and the
// command grants ("go *") allowed for the rest of the thread. ThreadRootID
// is empty for a direct message's timeline.
type ChannelDeveloperState struct {
	ChannelID    string   `json:"channel_id"`
	ThreadRootID string   `json:"thread_root_id"`
	Project      string   `json:"project"`
	Approvals    []string `json:"approvals"`
	// Space and Spaces come from the person's channel-level row: the
	// Developer Space the tools default to ('' = their default space) and
	// further spaces the model may address with the space argument.
	Space        string   `json:"space"`
	Spaces       []string `json:"spaces"`
	DeveloperMCP []string `json:"developer_mcp,omitzero"`
	MCPSets      []string `json:"mcp_sets,omitempty"`
}

// ChannelDeveloperMaxSpaces bounds the attached spaces of one channel.
const ChannelDeveloperMaxSpaces = 16

// ChannelDeveloperMaxApprovals bounds the standing grants of one thread.
const ChannelDeveloperMaxApprovals = 32

// ChannelDeveloperStorer keeps that state. Rows belong to the caller (the
// person the run acts for) in a channel they can read.
type ChannelDeveloperStorer interface {
	GetChannelDeveloperState(ctx context.Context, channelID, threadRootID string) (*ChannelDeveloperState, error)
	// SetChannelDeveloperProject records the project the tools address.
	SetChannelDeveloperProject(ctx context.Context, channelID, threadRootID, project string) error
	// AddChannelDeveloperApproval adds one standing grant (idempotent, bounded).
	AddChannelDeveloperApproval(ctx context.Context, channelID, threadRootID, grant string) error
	// SetChannelDeveloperSpaces records the caller's spaces for the channel.
	// The server checks that they are the caller's own.
	SetChannelDeveloperSpaces(ctx context.Context, channelID, space string, spaces, mcp, sets []string) error
}

// ChannelInboxItem is something waiting for the caller: an approval, a
// message that mentions them, or an unread direct message.
type ChannelInboxItem struct {
	Kind    string          `json:"kind"` // "approval" | "mention" | "dm"
	Channel ChannelInboxRef `json:"channel"`
	Message ChannelMessage  `json:"message"`
	// Unread is true while the message is after the caller's read position.
	Unread bool `json:"unread"`
}

// ChannelInboxRef names the channel of an inbox item.
type ChannelInboxRef struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// ChannelInboxStorer reads the caller's inbox.
type ChannelInboxStorer interface {
	// ListChannelInbox lists, newest first, pending approvals of the
	// caller's runs, messages from others that mention the caller, and the
	// latest message of each direct message with unread messages, in
	// channels the caller is a member of.
	ListChannelInbox(ctx context.Context, limit int) ([]ChannelInboxItem, error)
}

// Channel push notification kinds.
const (
	ChannelPushApproval = "approval"
	ChannelPushMention  = "mention"
	ChannelPushDM       = "dm"
	// ChannelPushAnswer: an agent finished answering the person's message.
	ChannelPushAnswer = "answer"
	// ChannelPushMessage: any message in a channel the person set to "all".
	ChannelPushMessage = "message"
	// ChatPushAnswer: a Chats background run finished (or stopped on an
	// error) while the person was not watching the conversation.
	ChatPushAnswer = "chat_answer"
	// ChatPushWaiting: a Chats background run stopped at a question or a
	// command that waits for the person's approval.
	ChatPushWaiting = "chat_waiting"
	// ChannelPushMaxDevices bounds subscriptions per person and workspace.
	ChannelPushMaxDevices = 10
)

// ChannelPushKinds is every kind, in display order.
var ChannelPushKinds = []string{ChannelPushApproval, ChannelPushMention, ChannelPushDM, ChannelPushAnswer, ChannelPushMessage, ChatPushWaiting, ChatPushAnswer}

// ChannelPushDevice is one browser subscribed to channel notifications. The
// endpoint and keys are never returned.
type ChannelPushDevice struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Kinds []string `json:"kinds"`
	// Preview includes the message text; off sends only who and where.
	Preview bool   `json:"preview"`
	Host    string `json:"host"`
	// EndpointHash is hex SHA-256 of the endpoint, so a browser can find
	// its own entry without the server returning the endpoint.
	EndpointHash  string `json:"endpoint_hash"`
	LastSuccessAt string `json:"last_success_at,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// ChannelPushTarget is a subscription to deliver to.
type ChannelPushTarget struct {
	ID       string
	UserID   string
	Endpoint string
	P256dh   string
	Auth     string
	Preview  bool
}

// ChannelPushStorer manages Web Push subscriptions.
type ChannelPushStorer interface {
	// WebPushKeys returns the installation's VAPID key pair, creating it on
	// first use.
	WebPushKeys(ctx context.Context) (private, public string, err error)
	// SaveChannelPushDevice registers (or refreshes) the caller's browser in
	// the selected workspace. A known endpoint is updated in place.
	SaveChannelPushDevice(ctx context.Context, endpoint, p256dh, auth, label string, kinds []string, preview bool) (*ChannelPushDevice, error)
	ListChannelPushDevices(ctx context.Context) ([]ChannelPushDevice, error)
	// UpdateChannelPushDevice changes the caller's own device preferences.
	UpdateChannelPushDevice(ctx context.Context, id string, kinds []string, preview bool) (*ChannelPushDevice, error)
	DeleteChannelPushDevice(ctx context.Context, id string) error
	// DeleteChannelPushDeviceByEndpoint removes the caller's subscription for
	// an endpoint (unsubscribing from the browser that holds it).
	DeleteChannelPushDeviceByEndpoint(ctx context.Context, endpoint string) error

	// ChannelPushTargets lists subscriptions of the given people that accept
	// kind and are still active members of the channel. It is a system read
	// (no principal): the recipient, not the actor, decides delivery.
	ChannelPushTargets(ctx context.Context, workspaceID, channelID, kind string, userIDs []string) ([]ChannelPushTarget, error)
	// ChatPushTargets lists one person's subscriptions in a workspace that
	// accept kind, while the account is enabled and still reaches the
	// workspace. A system read like ChannelPushTargets.
	ChatPushTargets(ctx context.Context, workspaceID, kind, userID string) ([]ChannelPushTarget, error)
	// RecordChannelPushResult notes a delivery; gone removes the
	// subscription, and repeated failures retire it.
	RecordChannelPushResult(ctx context.Context, id string, ok, gone bool) error
}

// ErrChannelApprovalClosed: the approval was already decided or expired.
var ErrChannelApprovalClosed = errors.New("this approval is no longer waiting for a decision")

// ChannelListener delivers channel notifications from every replica.
type ChannelListener interface {
	ListenChannelEvents(ctx context.Context, ready func(), onEvent func(ChannelEvent)) error
}

// ValidateChannelName returns the canonical form of a channel name.
func ValidateChannelName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "#")))
	name = strings.Join(strings.Fields(name), "-")
	if !channelNamePattern.MatchString(name) {
		return "", ChannelInvalid("channel names use lowercase letters, digits, '.', '_' or '-' (1-80 characters)")
	}
	return name, nil
}

// ValidChannelKind reports whether kind is a creatable non-DM kind.
func ValidChannelKind(kind string) bool {
	return kind == ChannelPublic || kind == ChannelPrivate
}

// NormalizeChannelRefs trims, validates and de-duplicates member references,
// preserving first-seen order.
func NormalizeChannelRefs(refs []ChannelRef) ([]ChannelRef, error) {
	out := make([]ChannelRef, 0, len(refs))
	seen := map[ChannelRef]bool{}
	for _, ref := range refs {
		ref.Kind = strings.TrimSpace(ref.Kind)
		ref.ID = strings.TrimSpace(ref.ID)
		if ref.Kind != ChannelMemberUser && ref.Kind != ChannelMemberAgent {
			return nil, ChannelInvalid("member kind must be user or agent")
		}
		if ref.ID == "" || len(ref.ID) > 128 {
			return nil, ChannelInvalid("member id is required")
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	return out, nil
}

// ChannelDMKey is the deterministic identity of a direct message between a
// set of members, so opening the same DM twice converges on one channel.
func ChannelDMKey(refs []ChannelRef) string {
	parts := make([]string, 0, len(refs))
	for _, ref := range refs {
		parts = append(parts, ref.Kind+":"+ref.ID)
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}
