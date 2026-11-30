package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
)

// Thread commands are explicit requests to an agent in a conversation:
//
//   - summarize: posts "/summarize [focus]" as the person's message and has
//     an agent answer it with a summary of the thread (or timeline).
//   - retry: sets the latest agent answer aside (deleted, under the caller's
//     own delete rights) and has the same agent answer its question again.
//
// Both start an ordinary channel run with the caller's identity, so
// membership, execution policy, providers and budgets apply as for a mention.
type channelCommandRequest struct {
	Command      string `json:"command"`
	ThreadRootID string `json:"thread_root_id"`
	// AgentID picks the agent; empty uses the one that answered last here,
	// or the channel's only agent.
	AgentID string `json:"agent_id"`
	// Focus narrows a summary.
	Focus string `json:"focus"`
}

const channelCommandFocusMax = 500

// ChannelCommandAPI handles POST /api/v1/channels/{id}/commands.
func (s *Server) ChannelCommandAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	runs, ok := s.store.(service.ChannelRunStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel runs unavailable")
		return
	}
	var req channelCommandRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, channelPostBodyLimit) {
		return
	}
	ctx := r.Context()
	channelID := r.PathValue("id")
	ch, err := store.GetChannel(ctx, channelID)
	if err != nil {
		channelError(w, r, err)
		return
	}
	if req.ThreadRootID != "" {
		root, err := store.GetChannelMessage(ctx, channelID, req.ThreadRootID)
		if err != nil {
			channelError(w, r, err)
			return
		}
		if root.ThreadRootID != "" {
			channelError(w, r, service.ChannelInvalid("commands run in a thread or in the timeline"))
			return
		}
	}
	// The conversation the command is about, oldest first.
	conversation, err := store.ListChannelMessages(ctx, channelID, service.ChannelMessageQuery{ThreadRootID: req.ThreadRootID, Limit: service.ChannelPageLimit})
	if err != nil {
		channelError(w, r, err)
		return
	}
	agent, err := channelCommandAgent(ch, conversation, req.AgentID)
	if err != nil {
		channelError(w, r, err)
		return
	}

	switch req.Command {
	case "summarize":
		focus := strings.TrimSpace(req.Focus)
		if len([]rune(focus)) > channelCommandFocusMax {
			channelError(w, r, service.ChannelInvalid("the focus is too long"))
			return
		}
		content := "/summarize"
		if focus != "" {
			content += " " + focus
		}
		msg, err := store.PostChannelMessage(ctx, service.ChannelMessage{ChannelID: channelID, ThreadRootID: req.ThreadRootID, Content: content})
		if err != nil {
			channelError(w, r, err)
			return
		}
		run, err := s.startChannelCommandRun(ctx, runs, ch, msg, agent, "summarize")
		if err != nil {
			channelError(w, r, err)
			return
		}
		httpResponseJSON(w, map[string]any{"message": msg, "run": run}, http.StatusCreated)
	case "retry":
		if req.ThreadRootID == "" && ch.Kind != service.ChannelDM {
			// Answers in a channel live in threads under the message.
			channelError(w, r, service.ChannelInvalid("open the thread with the answer and run /retry there"))
			return
		}
		if ch.ArchivedAt != "" {
			channelError(w, r, service.ErrChannelArchived)
			return
		}
		answer := channelLatestAnswer(conversation, agent.ID)
		if answer == nil {
			channelError(w, r, service.ChannelInvalid("there is no answer of this agent here to retry"))
			return
		}
		if answer.Status == service.ChannelMessageRun {
			channelError(w, r, service.ChannelInvalid("that answer is still running; stop it first"))
			return
		}
		trigger, err := s.channelRetryTrigger(ctx, store, channelID, req.ThreadRootID, answer)
		if err != nil {
			channelError(w, r, err)
			return
		}
		// Only the person who asked or a channel owner may set an answer aside;
		// check before starting so a refusal leaves nothing behind.
		if !channelMayDeleteAnswer(ctx, ch, answer) {
			channelError(w, r, service.ChannelForbidden("only the person who asked or a channel owner can retry this answer"))
			return
		}
		// The replacement starts first: if it cannot, the old answer stays.
		run, err := s.startChannelCommandRun(ctx, runs, ch, trigger, agent, "retry")
		if err != nil {
			channelError(w, r, err)
			return
		}
		if err := store.DeleteChannelMessage(ctx, channelID, answer.ID); err != nil && !errors.Is(err, service.ErrChannelMessageGone) {
			slog.Warn("channel retry: set old answer aside", "message_id", answer.ID, "error", err)
		}
		httpResponseJSON(w, map[string]any{"message": trigger, "run": run}, http.StatusCreated)
	default:
		channelError(w, r, service.ChannelInvalid("unknown command; use summarize or retry"))
	}
}

func (s *Server) startChannelCommandRun(ctx context.Context, runs service.ChannelRunStorer, ch *service.Channel, trigger *service.ChannelMessage, agent service.ChannelRef, why string) (*service.ChannelMessage, error) {
	threadID := trigger.ThreadRootID
	if threadID == "" && ch.Kind != service.ChannelDM {
		threadID = trigger.ID
	}
	return s.startChannelRun(ctx, runs, trigger, threadID, channelWake{agent: agent, why: why}, []service.ChannelRef{agent})
}

// channelMayDeleteAnswer mirrors the store's delete rule for an agent answer
// (DeleteChannelMessage): the person whose run it was, or a member who
// manages the channel (channel owner, workspace owner/admin, installation
// admin). The store still enforces it; this only avoids starting a
// replacement that the delete would then refuse.
func channelMayDeleteAnswer(ctx context.Context, ch *service.Channel, answer *service.ChannelMessage) bool {
	actor, ok := service.AccessPrincipalFromContext(ctx)
	if !ok {
		return false
	}
	if answer.RunByUserID == actor.UserID {
		return true
	}
	return ch.IsMember && (ch.Role == service.ChannelRoleOwner || actor.PlatformAdmin || actor.Role == "owner" || actor.Role == "admin")
}

// channelCommandAgent resolves which agent runs a command: the one named
// (it must be a member), else the agent that answered last, else the
// channel's only agent member.
func channelCommandAgent(ch *service.Channel, conversation []service.ChannelMessage, requested string) (service.ChannelRef, error) {
	isMember := func(id string) bool {
		for _, m := range ch.Members {
			if m.Kind == service.ChannelMemberAgent && m.ID == id {
				return true
			}
		}
		return false
	}
	if requested != "" {
		if !isMember(requested) {
			return service.ChannelRef{}, service.ChannelInvalid("that agent is not a member of this channel")
		}
		return service.ChannelRef{Kind: service.ChannelMemberAgent, ID: requested}, nil
	}
	for i := len(conversation) - 1; i >= 0; i-- {
		m := conversation[i]
		if m.AuthorKind == service.ChannelMemberAgent && m.DeletedAt == "" && isMember(m.AuthorID) {
			return service.ChannelRef{Kind: service.ChannelMemberAgent, ID: m.AuthorID}, nil
		}
	}
	var only []string
	for _, m := range ch.Members {
		if m.Kind == service.ChannelMemberAgent {
			only = append(only, m.ID)
		}
	}
	if len(only) == 1 {
		return service.ChannelRef{Kind: service.ChannelMemberAgent, ID: only[0]}, nil
	}
	if len(only) == 0 {
		return service.ChannelRef{}, service.ChannelInvalid("no agent is a member of this channel")
	}
	return service.ChannelRef{}, service.ChannelInvalid("name the agent: several agents are members here")
}

// channelLatestAnswer is the agent's newest shown answer in a conversation.
func channelLatestAnswer(conversation []service.ChannelMessage, agentID string) *service.ChannelMessage {
	for i := len(conversation) - 1; i >= 0; i-- {
		m := conversation[i]
		if m.AuthorKind == service.ChannelMemberAgent && m.AuthorID == agentID && m.DeletedAt == "" && m.Status != service.ChannelMessagePassed {
			return &conversation[i]
		}
	}
	return nil
}

// channelRetryTrigger is the message an answer replied to: the newest person
// message before it in the same conversation, read directly so a long thread
// cannot push it out of the loaded page; the thread root when the answer was
// the first reply.
func (s *Server) channelRetryTrigger(ctx context.Context, store service.ChannelStorer, channelID, threadID string, answer *service.ChannelMessage) (*service.ChannelMessage, error) {
	before, err := store.ListChannelMessages(ctx, channelID, service.ChannelMessageQuery{ThreadRootID: threadID, Before: answer.ID, Limit: service.ChannelPageLimit})
	if err != nil {
		return nil, err
	}
	for i := len(before) - 1; i >= 0; i-- {
		m := before[i]
		if m.AuthorKind == service.ChannelMemberUser && m.DeletedAt == "" && m.ID < answer.ID {
			return &before[i], nil
		}
	}
	if threadID != "" {
		root, err := store.GetChannelMessage(ctx, channelID, threadID)
		if err != nil {
			return nil, err
		}
		if root.AuthorKind == service.ChannelMemberUser && root.DeletedAt == "" {
			return root, nil
		}
	}
	return nil, service.ChannelInvalid("the message this answer replied to is gone")
}
