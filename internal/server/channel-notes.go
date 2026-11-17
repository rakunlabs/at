package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
)

// Channel notes are the channel's standing context (its "AGENTS.md"): what
// the channel is for, conventions, decisions. Every agent answering in the
// channel gets them in its system prompt, and may update them with the
// channel_notes_update tool; members edit them in the channel's Notes panel.

func (s *Server) channelNotesStore(w http.ResponseWriter) service.ChannelNotesStorer {
	store, ok := s.store.(service.ChannelNotesStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel notes unavailable")
		return nil
	}
	return store
}

func channelNotesError(w http.ResponseWriter, err error) {
	if errors.Is(err, service.ErrChannelNotesConflict) {
		nativeError(w, http.StatusConflict, err.Error())
		return
	}
	channelError(w, err)
}

func (s *Server) nameChannelNotes(ctx context.Context, notes *service.ChannelNotes) {
	if notes == nil || notes.UpdatedByID == "" {
		return
	}
	ref := service.ChannelRef{Kind: notes.UpdatedByKind, ID: notes.UpdatedByID}
	notes.UpdatedByName = s.channelNames(ctx, []service.ChannelRef{ref})[ref]
}

// GetChannelNotesAPI handles GET /api/v1/channels/{id}/notes.
func (s *Server) GetChannelNotesAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelNotesStore(w)
	if store == nil {
		return
	}
	notes, err := store.GetChannelNotes(r.Context(), r.PathValue("id"))
	if err != nil {
		channelNotesError(w, err)
		return
	}
	s.nameChannelNotes(r.Context(), notes)
	httpResponseJSON(w, notes, http.StatusOK)
}

// SaveChannelNotesAPI handles PUT /api/v1/channels/{id}/notes with
// {content, version}; version is the one the editor opened (409 if stale).
func (s *Server) SaveChannelNotesAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelNotesStore(w)
	if store == nil {
		return
	}
	var req struct {
		Content string `json:"content"`
		Version *int64 `json:"version"`
	}
	if !nativeauth.DecodeBodyLimit(w, r, &req, service.ChannelNotesMaxBytes+4096) {
		return
	}
	notes, err := store.SaveChannelNotes(r.Context(), r.PathValue("id"), req.Content, req.Version, "")
	if err != nil {
		channelNotesError(w, err)
		return
	}
	s.nameChannelNotes(r.Context(), notes)
	httpResponseJSON(w, notes, http.StatusOK)
}

// channelNotesPrompt is the system-prompt section carrying the notes.
func channelNotesPrompt(notes string) string {
	var b strings.Builder
	b.WriteString("\n\n## Channel notes\n")
	if strings.TrimSpace(notes) == "" {
		b.WriteString("This channel has no notes yet. ")
	} else {
		b.WriteString("Standing context the channel's members keep for agents (like an AGENTS.md). Follow it unless a person in the conversation says otherwise:\n\n<channel_notes>\n")
		b.WriteString(strings.TrimSpace(notes))
		b.WriteString("\n</channel_notes>\n\n")
	}
	b.WriteString("When a person asks you to remember something for this channel, or a lasting decision or convention is agreed, update the notes with channel_notes_update. Keep them short and organised; do not record one-off chatter.")
	return b.String()
}

const channelNotesToolName = "channel_notes_update"

var channelNotesTool = service.Tool{
	Name:        channelNotesToolName,
	Description: "Update this channel's notes (its AGENTS.md: purpose, conventions, decisions, links) that every agent answering here reads. Send the complete new Markdown document; it replaces the current notes, so keep what is still valid. Every member can see and edit the notes.",
	InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"content": map[string]any{"type": "string", "description": fmt.Sprintf("The whole notes document in Markdown, at most %d KiB", service.ChannelNotesMaxBytes>>10)},
		"summary": map[string]any{"type": "string", "description": "One line on what changed, for your answer"},
	}, "required": []string{"content"}},
}

// updateChannelNotes runs the tool for an agent: written as the agent, in
// the channel of the run, with the poster's identity (who must be a member).
func (s *Server) updateChannelNotes(ctx context.Context, channelID, agentID string, args map[string]any) (string, error) {
	store, ok := s.store.(service.ChannelNotesStorer)
	if !ok {
		return "", fmt.Errorf("channel notes are not available")
	}
	content, _ := args["content"].(string)
	notes, err := store.SaveChannelNotes(ctx, channelID, content, nil, agentID)
	if err != nil {
		if errors.Is(err, service.ErrChannelInvalid) {
			return "", err
		}
		return "", fmt.Errorf("could not update the channel notes: %w", err)
	}
	return fmt.Sprintf(`{"updated":true,"version":%d,"bytes":%d}`, notes.Version, len(notes.Content)), nil
}
