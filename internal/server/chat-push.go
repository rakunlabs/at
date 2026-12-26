package server

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// Chats push notifications. A background run that finishes, fails, or stops
// at a question or a command approval tells its person through the same Web
// Push devices Channels uses (kinds chat_answer and chat_waiting), unless a
// page shows that conversation right now. Delivery is best effort and goes
// through the channel pusher's bounded queue.

// chatWatchTTL is how long a page counts as showing a conversation after its
// last activity poll. A visible Chats page polls every 4 s while a run is
// live and not at all while hidden, so a phone that is locked or switched to
// another app stops counting within this.
const chatWatchTTL = 12 * time.Second

// chatWatchMax bounds the registry; older entries are swept first.
const chatWatchMax = 4096

// chatWatchRegistry records when a visible page last showed a conversation
// to its person. It is replica-local: behind several replicas a page on
// another replica is not seen and the notice is sent anyway.
type chatWatchRegistry struct {
	mu   sync.Mutex
	seen map[chatPresenceKey]time.Time
}

func (r *chatWatchRegistry) note(key chatPresenceKey, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[chatPresenceKey]time.Time{}
	}
	if len(r.seen) >= chatWatchMax {
		for k, at := range r.seen {
			if now.Sub(at) > chatWatchTTL {
				delete(r.seen, k)
			}
		}
		if len(r.seen) >= chatWatchMax {
			return
		}
	}
	r.seen[key] = now
}

func (r *chatWatchRegistry) watching(key chatPresenceKey, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.seen[key]
	return ok && now.Sub(at) <= chatWatchTTL
}

// chatRunWait is a call the run left for the person to answer.
type chatRunWait struct {
	question bool
	tool     string
	detail   string
}

func chatRunRoute(conversationID string) string {
	return "/chats/" + url.PathEscape(conversationID)
}

func chatRunPlace(title string) string {
	if title = strings.TrimSpace(title); title != "" {
		return clipPreview(title)
	}
	return "Chats"
}

// notifyChatRun tells the person about a background run that ended without
// them watching. runErr is the run's failure (nil for an answer or a wait).
func (s *Server) notifyChatRun(c *chatRun, workspaceID string, runErr error) {
	if c == nil || c.owner == "" || workspaceID == "" {
		return
	}
	if s.chatWatch.watching(chatPresenceKey{owner: c.owner, workspace: workspaceID, conversation: c.conversationID}, time.Now()) {
		return
	}
	n := channelPushNotice{Tag: "chat-" + c.conversationID, URL: chatRunRoute(c.conversationID), WorkspaceID: workspaceID}
	job := channelPushJob{workspaceID: workspaceID, users: []string{c.owner}, chat: true, urgency: "normal"}
	place := chatRunPlace(c.title)
	switch {
	case len(c.waits) > 0:
		w := c.waits[0]
		n.Kind = service.ChatPushWaiting
		job.urgency = "high"
		if w.question {
			n.Title, n.Body = "A question is waiting for you", place
		} else {
			n.Title, n.Body = "Approval needed", "Wants to run "+w.tool+" in "+place
		}
		if w.detail != "" {
			job.preview = place + ": " + w.detail
		}
	case runErr != nil:
		n.Kind, n.Title, n.Body = service.ChatPushAnswer, "Chat stopped", place
		job.preview = place + ": " + clipPreview(runErr.Error())
	case c.answered:
		n.Kind, n.Title, n.Body = service.ChatPushAnswer, "Chat answered", place
		if text := clipPreview(c.answer); text != "" {
			job.preview = place + ": " + text
		}
	default:
		// Nothing new for the person (a report run with nothing to report).
		return
	}
	job.kind = n.Kind
	job.notice = n
	s.queueChannelPush(job)
}

// chatRunWaitFor describes a call that waits for the person.
func chatRunWaitFor(call service.ToolCall, question bool) chatRunWait {
	w := chatRunWait{question: question, tool: call.Name}
	key := "command"
	if question {
		key = "question"
	}
	if v, ok := call.Arguments[key].(string); ok {
		w.detail = clipPreview(v)
	}
	switch call.Name {
	case developerAddMCPTool:
		w.detail = clipPreview("add MCP server " + stringArg(call.Arguments, "name"))
	case developerRemoveMCPTool:
		w.detail = clipPreview("remove MCP server " + stringArg(call.Arguments, "name"))
	}
	return w
}

// noteChatWatching records that a visible page shows conversationID.
func (s *Server) noteChatWatching(ctx context.Context, owner, conversationID string) {
	if conversationID == "" || len(conversationID) > 128 {
		return
	}
	principal, _ := service.AccessPrincipalFromContext(ctx)
	s.chatWatch.note(chatPresenceKey{owner: owner, workspace: principal.WorkspaceID, conversation: conversationID}, time.Now())
}
