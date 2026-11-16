package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

const (
	// channelApprovalTTL is how long a card waits for the person. The run's
	// heartbeat keeps going meanwhile, so the restart sweep leaves it alone.
	channelApprovalTTL = 30 * time.Minute
	// channelApprovalRecheck bounds a missed notification: the waiting run
	// re-reads the row this often.
	channelApprovalRecheck = 10 * time.Second
)

type channelApproverKey struct{}

// channelApprover asks the person a channel run acts for to approve one tool
// call. allowGrant, when set, is offered on the card as "allow in this
// thread" (Developer Space commands).
type channelApprover func(ctx context.Context, toolName string, args map[string]any, allowGrant string) channelApprovalDecision

// channelApprovalDecision is the person's answer. refusal is the sentence
// for the model when the call may not run; remember is set when they allowed
// the card's grant for the rest of the thread.
type channelApprovalDecision struct {
	approved bool
	remember bool
	refusal  string
}

func channelRefused(refusal string) channelApprovalDecision {
	return channelApprovalDecision{refusal: refusal}
}

func contextWithChannelApprover(ctx context.Context, fn channelApprover) context.Context {
	return context.WithValue(ctx, channelApproverKey{}, fn)
}

func channelApproverFromContext(ctx context.Context) channelApprover {
	fn, _ := ctx.Value(channelApproverKey{}).(channelApprover)
	return fn
}

// channelArgsHash binds a decision to the exact call that was shown.
func channelArgsHash(tool string, args map[string]any) string {
	encoded, _ := json.Marshal(args) // map keys are sorted by encoding/json
	sum := sha256.Sum256(append([]byte(tool+"\x00"), encoded...))
	return hex.EncodeToString(sum[:])
}

// newChannelApprover builds the approver for one channel run: it writes the
// card onto the run's message, then waits for the decision, which may come
// from any replica, until the card expires or the run is stopped.
func (s *Server) newChannelApprover(runs service.ChannelRunStorer, messageID string) channelApprover {
	return func(ctx context.Context, toolName string, args map[string]any, allowGrant string) channelApprovalDecision {
		hash := channelArgsHash(toolName, args)
		// A card never outlives the run that would act on it.
		ttl := channelApprovalTTL
		if deadline, ok := ctx.Deadline(); ok {
			if left := time.Until(deadline) - 30*time.Second; left < ttl {
				ttl = left
			}
		}
		if ttl < time.Minute {
			return channelRefused("Error: Not enough time is left in this answer to wait for approval. Do not retry; tell the person what you wanted to do.")
		}
		approval, err := runs.CreateChannelApproval(ctx, messageID, toolName, args, hash, allowGrant, int(ttl.Seconds()))
		if err != nil {
			slog.Warn("channel approval: create", "message_id", messageID, "tool", toolName, "error", err)
			return channelRefused("Error: Could not ask for approval in this channel. Do not retry this tool; tell the person what you wanted to do.")
		}
		if store, ok := s.store.(service.ChannelStorer); ok {
			if ch, err := store.GetChannel(ctx, approval.ChannelID); err == nil {
				s.notifyChannelApproval(ctx, ch, &service.ChannelMessage{ID: messageID, ChannelID: approval.ChannelID, ThreadRootID: channelThreadOf(ctx, store, approval.ChannelID, messageID)}, approval)
			}
		}
		wake, stop := s.channelHub.waitApproval(approval.ID)
		defer stop()
		deadline := time.NewTimer(time.Until(parseChannelTime(approval.ExpiresAt)))
		defer deadline.Stop()
		ticker := time.NewTicker(channelApprovalRecheck)
		defer ticker.Stop()
		// The card was committed before the waiter registered, so a decision
		// in between sent its notification to nobody: read once before
		// waiting, or it is only seen at the next recheck.
		check := true
		for {
			if !check {
				select {
				case <-ctx.Done():
					_ = runs.CloseChannelApproval(context.WithoutCancel(ctx), approval.ID, service.ChannelApprovalCancelled)
					return channelRefused("Error: The run was stopped while waiting for approval.")
				case <-deadline.C:
					_ = runs.CloseChannelApproval(context.WithoutCancel(ctx), approval.ID, service.ChannelApprovalExpired)
					return channelRefused("Error: Nobody approved this tool call in time. Do not retry it; tell the person it is waiting for their approval and what it would do.")
				case <-wake:
				case <-ticker.C:
				}
			}
			check = false
			current, err := runs.GetChannelApproval(ctx, approval.ID)
			if err != nil {
				continue
			}
			switch current.Status {
			case service.ChannelApprovalApproved:
				if current.ArgsHash != hash {
					return channelRefused("Error: The approval does not match this call.")
				}
				return channelApprovalDecision{approved: true, remember: current.Remember && current.AllowGrant == allowGrant && allowGrant != ""}
			case service.ChannelApprovalDenied:
				return channelRefused("Error: The person declined this tool call. Do not retry it; ask them how they want to proceed.")
			case service.ChannelApprovalExpired, service.ChannelApprovalCancelled:
				return channelRefused("Error: This approval is no longer open. Do not retry the tool; tell the person what you wanted to do.")
			}
		}
	}
}

func channelThreadOf(ctx context.Context, store service.ChannelStorer, channelID, messageID string) string {
	if msg, err := store.GetChannelMessage(ctx, channelID, messageID); err == nil && msg != nil {
		return msg.ThreadRootID
	}
	return ""
}

func parseChannelTime(v string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Now().Add(channelApprovalTTL)
	}
	return t
}

func (s *Server) channelApprovalStore(w http.ResponseWriter) service.ChannelApprovalStorer {
	store, ok := s.store.(service.ChannelApprovalStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel approvals unavailable")
		return nil
	}
	return store
}

type decideChannelApprovalRequest struct {
	Approve bool `json:"approve"`
	// Remember allows the card's grant for the rest of the thread.
	Remember bool `json:"remember"`
}

// DecideChannelApprovalAPI handles POST /api/v1/channels/approvals/{id}.
// Only the person the run acts for decides: the tool runs with their
// authority. Anyone else gets 404.
func (s *Server) DecideChannelApprovalAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelApprovalStore(w)
	if store == nil {
		return
	}
	var req decideChannelApprovalRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	approval, err := store.DecideChannelApproval(r.Context(), r.PathValue("id"), req.Approve, req.Remember)
	if errors.Is(err, service.ErrChannelApprovalClosed) {
		nativeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		channelError(w, err)
		return
	}
	httpResponseJSON(w, approval, http.StatusOK)
}

// ListChannelApprovalsAPI handles GET /api/v1/channels/approvals: the
// caller's approvals waiting for a decision.
func (s *Server) ListChannelApprovalsAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelApprovalStore(w)
	if store == nil {
		return
	}
	list, err := store.ListPendingChannelApprovals(r.Context())
	if err != nil {
		channelError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"approvals": list}, http.StatusOK)
}

// ChannelInboxAPI handles GET /api/v1/channels/inbox: approvals waiting for
// the caller, mentions of the caller and unread direct messages.
func (s *Server) ChannelInboxAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.ChannelInboxStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel inbox unavailable")
		return
	}
	items, err := store.ListChannelInbox(r.Context(), 50)
	if err != nil {
		channelError(w, err)
		return
	}
	pending := 0
	for _, it := range items {
		if it.Kind == "approval" || it.Unread {
			pending++
		}
	}
	httpResponseJSON(w, map[string]any{"items": items, "attention": pending}, http.StatusOK)
}
