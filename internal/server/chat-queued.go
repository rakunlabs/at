package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// Queued messages for background runs.
//
// While a background run answers a conversation, the transcript belongs to
// the run (writes are fenced by run ID), so a message the person writes then
// cannot be appended. The page used to keep it in its own memory and send it
// when the run ended, so closing the page lost it. It is now stored on the
// server (POST /chats/conversations/{id}/queue): the run takes it at its next
// step, checks again before it ends, and when a message still arrives after
// that, the server starts the next run itself — the page may be closed.

// chatRunTriggerQueued is a run the server starts for queued messages.
const chatRunTriggerQueued = "queued"

// deliverQueuedMessages appends the conversation's queued messages as user
// messages (in order) and reports whether there were any.
func (c *chatRun) deliverQueuedMessages(ctx context.Context) (bool, error) {
	store, ok := c.server.chatAgentStore()
	if !ok {
		return false, nil
	}
	queued, err := store.ClaimChatQueuedMessages(context.WithoutCancel(ctx), c.owner, c.conversationID)
	if err != nil || len(queued) == 0 {
		return false, nil //nolint:nilerr // a failed claim leaves them for the next step
	}
	for _, m := range queued {
		if err := c.appendUser(ctx, m.Content); err != nil {
			return true, err
		}
	}
	c.events.send(map[string]any{"type": "queue", "delivered": len(queued)})
	return true, nil
}

// resumeChatForQueued starts a run for messages queued while the previous
// run was ending (it had already looked for the last time). It waits until
// no live run holds the conversation; the person's identity from the run
// that just ended is admitted again from scratch.
func (s *Server) resumeChatForQueued(base context.Context, owner, workspaceID, conversationID string) {
	store, ok := s.chatAgentStore()
	runs, ok2 := s.store.(service.PlaygroundRunStorer)
	if !ok || !ok2 || base == nil {
		return
	}
	go func() {
		ctx := context.Background()
		if s.ctx != nil {
			ctx = s.ctx
		}
		for attempt := 0; attempt < 20; attempt++ {
			if attempt > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
			queued, err := store.ListChatQueuedMessages(ctx, owner, conversationID)
			if err != nil || len(queued) == 0 {
				return
			}
			if active, err := runs.GetPlaygroundRun(ctx, owner, conversationID); err != nil || (active != nil && !active.Stale) {
				continue
			}
			if s.startTriggeredRun(base, owner, workspaceID, conversationID, chatRunTriggerQueued) {
				return
			}
		}
	}()
}

// startTriggeredRun runs the conversation like POST …/run with a trigger,
// as the person who started the turn. Its events are replayable like any
// run's.
func (s *Server) startTriggeredRun(base context.Context, owner, workspaceID, conversationID, trigger string) bool {
	body := `{"trigger":"` + trigger + `"}`
	request, err := http.NewRequestWithContext(base, http.MethodPost, "/", strings.NewReader(body))
	if err != nil {
		return false
	}
	request.SetPathValue("id", conversationID)
	request.Header.Set("Content-Type", "application/json")
	request.ContentLength = int64(len(body))
	stream, _, _ := s.launchReplayStream(base, owner, workspaceID, ulid.Make().String(), conversationID, replayChatRun, func(ctx context.Context, w http.ResponseWriter) {
		s.runChatConversation(w, request.WithContext(ctx))
	})
	return stream != nil
}

// ChatQueueAPI handles /api/v1/chats/conversations/{id}/queue:
// GET lists the waiting messages, POST {content} adds one, and
// DELETE ?message_id= takes one back before a run took it.
func (s *Server) ChatQueueAPI(w http.ResponseWriter, r *http.Request) {
	_, owner := s.playgroundAccess(w, r)
	if owner == "" {
		return
	}
	store, ok := s.chatAgentStore()
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "queued messages are unavailable")
		return
	}
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		messages, err := store.ListChatQueuedMessages(r.Context(), owner, id)
		if err != nil {
			playgroundError(w, err)
			return
		}
		httpResponseJSON(w, map[string]any{"messages": messages}, http.StatusOK)
	case http.MethodPost:
		var req struct {
			Content string `json:"content"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, service.ChatQueuedMessageMaxBytes+(4<<10))).Decode(&req); err != nil {
			nativeError(w, http.StatusBadRequest, "invalid queued message")
			return
		}
		message, err := store.QueueChatMessage(r.Context(), owner, id, req.Content)
		if errors.Is(err, service.ErrChatAgentLimit) {
			nativeError(w, http.StatusTooManyRequests, "too many messages are waiting for this run")
			return
		}
		if err != nil {
			playgroundError(w, err)
			return
		}
		// The run may have ended between the page's check and this write:
		// make sure something answers it.
		principal, _ := service.AccessPrincipalFromContext(r.Context())
		s.resumeChatForQueued(context.WithoutCancel(r.Context()), owner, principal.WorkspaceID, id)
		httpResponseJSON(w, message, http.StatusCreated)
	case http.MethodDelete:
		if err := store.DeleteChatQueuedMessage(r.Context(), owner, id, r.URL.Query().Get("message_id")); err != nil {
			playgroundError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
