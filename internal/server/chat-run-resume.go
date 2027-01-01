package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/rakunlabs/ada/middleware/auth/identity"

	"github.com/rakunlabs/at/internal/service"
)

// Resuming background runs after a restart.
//
// A deploy, restart or crash ends every run in flight. Each background run
// records a resume request (MarkPlaygroundRunResume) with its execution
// provenance when it starts, and clears it when it ends on its own (answer,
// question, Stop, error), so a run that was cut short — even by a process
// that was killed without a chance to clean up — leaves the request behind.
// When the server starts again it takes the
// requests (one replica each) and starts a run with trigger "resume" as the
// same person: the provenance names the user, workspace and session, and
// that session must still be valid — admission (membership, policy, the
// conversation's owner) runs again from scratch, exactly as for a request.
// The resumed run continues from the saved transcript: steps completed
// before the restart are kept, a tool call that was cut off is answered as
// interrupted, and the model goes on from there.

const (
	chatRunTriggerResume = "resume"
	// chatRunResumeMaxAge drops requests older than this: a server that was
	// down for a day should not wake old work up.
	chatRunResumeMaxAge = 24 * time.Hour
	// chatRunResumeNote is added to the transcript so the model knows why it
	// continues without a new message.
	chatRunResumeNote = "[The server restarted while you were working on this. Continue the task from where you left off; tool calls that were cut off are marked as interrupted — check their effect before repeating them.]"
	// chatRunRestartInterruptedResult answers a tool call the restart cut off.
	chatRunRestartInterruptedResult = "Interrupted: the server restarted while this tool was running (possibly because of this very command, e.g. a deploy). It may or may not have taken effect; check before repeating it."
	// chatRunShutdownWait bounds how long a shutdown waits for background
	// runs to save and release the conversation.
	chatRunShutdownWait = 10 * time.Second
	// chatRunResumeWait bounds how long a resume waits for the previous
	// process's receipt to be released or go stale (a killed process never
	// releases it; it goes stale after service.PlaygroundRunStaleAfter).
	chatRunResumeWait = 90 * time.Second
)

// waitChatRuns waits until no background run handler is left on this
// replica, or the limit passes.
func (s *Server) waitChatRuns(limit time.Duration) {
	deadline := time.Now().Add(limit)
	for s.liveChatRunCount.Load() > 0 {
		if time.Now().After(deadline) {
			slog.Warn("chats: shutdown did not wait for every background run", "running", s.liveChatRunCount.Load())
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// resumeInterruptedChatRuns starts the runs a previous shutdown cut short.
// Called once at startup, after the routes are ready.
func (s *Server) resumeInterruptedChatRuns(ctx context.Context) {
	store, ok := s.chatAgentStore()
	if !ok {
		return
	}
	go func() {
		// Let the server finish starting (listener, caches) first.
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
		resumes, err := store.TakePlaygroundRunResumes(ctx, chatRunResumeMaxAge, 200)
		if err != nil {
			slog.Error("chats: read runs to resume", "error", err)
			return
		}
		for _, resume := range resumes {
			// Each waits for its own conversation's receipt independently.
			go func() {
				if err := s.resumeChatRun(ctx, resume); err != nil {
					slog.Warn("chats: background run not resumed", "conversation", resume.ConversationID, "error", err)
				} else {
					slog.Info("chats: background run resumed after restart", "conversation", resume.ConversationID)
				}
			}()
		}
	}()
}

// resumeChatRun rebuilds the person's request context from the interrupted
// run's provenance and starts the conversation's run with trigger "resume".
func (s *Server) resumeChatRun(ctx context.Context, resume service.PlaygroundRunResume) error {
	executions, ok := s.store.(service.ExecutionStorer)
	if !ok {
		return service.ErrExecutionDenied
	}
	provenance, err := executions.GetExecutionProvenance(ctx, resume.RunID)
	if err != nil {
		return err
	}
	base, err := s.resumePersonContext(ctx, resume.RunID, resume.OwnerUserID, "chat")
	if err != nil {
		return err
	}
	// The previous process may not have released the conversation (it was
	// killed, or its store closed first). Starting now would be refused as
	// busy and the request, already taken, would be lost — the run silently
	// never resumed. Wait until no live run holds it.
	if err := s.waitResumableRun(ctx, resume); err != nil {
		return err
	}
	if !s.startResumeRun(base, provenance.UserID, provenance.WorkspaceID, resume.ConversationID) {
		return fmt.Errorf("could not start the run")
	}
	return nil
}

// resumePersonContext rebuilds a person's request context from a recorded run.
// Their session must still be valid and their access is resolved now.
func (s *Server) resumePersonContext(ctx context.Context, runID, owner, source string) (context.Context, error) {
	executions, ok := s.store.(service.ExecutionStorer)
	if !ok {
		return nil, service.ErrExecutionDenied
	}
	provenance, err := executions.GetExecutionProvenance(ctx, runID)
	if err != nil {
		return nil, err
	}
	if provenance == nil || provenance.UserID != owner || provenance.SessionID == "" || provenance.Source != source {
		return nil, fmt.Errorf("no resumable session for run %s: %w", runID, service.ErrExecutionDenied)
	}
	base, err := s.authSettings.WithRuntimeContext(ctx)
	if err != nil {
		return nil, err
	}
	// The session must still be valid; the person's live access (membership,
	// role, workspace) is resolved now, not copied from before the restart.
	workspaces, ok := s.store.(service.WorkspaceStorer)
	if !ok {
		return nil, service.ErrExecutionDenied
	}
	live, _, err := workspaces.ResolveWorkspaceAccess(base, provenance.WorkspaceID, provenance.UserID, provenance.SessionID)
	if err != nil {
		return nil, fmt.Errorf("session no longer valid: %w", err)
	}
	roles := []string{}
	if live.PlatformAdmin {
		roles = append(roles, "admin")
	}
	base = identity.WithContext(base, &identity.Identity{Subject: provenance.UserID, Roles: roles})
	base = service.WithAccessPrincipal(base, live)
	return base, nil
}

// errChatRunLiveElsewhere: the conversation's run is alive (another replica
// keeps renewing it), so it was not cut short and needs no resume.
var errChatRunLiveElsewhere = errors.New("the run is still alive on another replica")

// waitResumableRun waits until the conversation has no live run: released,
// or stale because its process died. A receipt that keeps being renewed
// belongs to a run alive on another replica, which needs no resume.
func (s *Server) waitResumableRun(ctx context.Context, resume service.PlaygroundRunResume) error {
	runs, ok := s.store.(service.PlaygroundRunStorer)
	if !ok {
		return nil
	}
	deadline := time.Now().Add(chatRunResumeWait)
	firstHeartbeat := ""
	for {
		run, err := runs.GetPlaygroundRun(ctx, resume.OwnerUserID, resume.ConversationID)
		if err != nil {
			return err
		}
		if run == nil || run.Stale {
			return nil
		}
		if firstHeartbeat == "" {
			firstHeartbeat = run.HeartbeatAt
		} else if run.HeartbeatAt != firstHeartbeat {
			return errChatRunLiveElsewhere
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the conversation is still held by run %s", run.ID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(chatRunResumePoll):
		}
	}
}

// chatRunResumePoll is how often a resume checks the previous receipt.
var chatRunResumePoll = 2 * time.Second

func (s *Server) startResumeRun(base context.Context, owner, workspaceID, conversationID string) bool {
	body := `{"trigger":"` + chatRunTriggerResume + `"}`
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
