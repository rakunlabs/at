package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
)

// channelPostBodyLimit bounds a message request: the content cap plus room
// for mentions and JSON escaping.
const channelPostBodyLimit = 4*service.ChannelMessageMaxBytes + 16384

func (s *Server) channelStore(w http.ResponseWriter) service.ChannelStorer {
	store, ok := s.store.(service.ChannelStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel storage unavailable")
		return nil
	}
	return store
}

// channelError is the one place channel errors become HTTP answers. Errors
// with a reason meant for the person carry it; anything unexpected is
// logged (it is the only trace of a storage failure) and answered generically.
func channelError(w http.ResponseWriter, r *http.Request, err error) {
	var forbidden *service.ChannelForbiddenError
	switch {
	case errors.Is(err, service.ErrChannelNotFound):
		nativeError(w, http.StatusNotFound, "channel not found")
	case errors.Is(err, service.ErrChannelMessageGone):
		nativeError(w, http.StatusNotFound, "message not found")
	case errors.Is(err, service.ErrChannelNameConflict),
		errors.Is(err, service.ErrChannelArchived),
		errors.Is(err, service.ErrChannelNotesConflict),
		errors.Is(err, service.ErrChannelApprovalClosed):
		nativeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, service.ErrChannelInvalid):
		nativeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), service.ErrChannelInvalid.Error()+": "))
	case errors.Is(err, service.ErrChannelStorage):
		nativeError(w, http.StatusServiceUnavailable, strings.TrimPrefix(err.Error(), service.ErrChannelStorage.Error()+": "))
	case errors.As(err, &forbidden):
		nativeError(w, http.StatusForbidden, forbidden.Reason)
	case errors.Is(err, service.ErrAccessDenied), errors.Is(err, service.ErrWorkspaceRequired):
		workspaceError(w, err)
	case errors.Is(err, context.Canceled):
		// The caller went away; nobody reads the answer.
		nativeError(w, http.StatusServiceUnavailable, "request cancelled")
	default:
		slog.Error("channel operation failed", "method", r.Method, "path", r.URL.Path, "error", err)
		nativeError(w, http.StatusInternalServerError, "channel operation failed")
	}
}

// ─── Names ───

// channelNames resolves display names for members and authors. Agents are
// read under the caller's visibility; an agent the caller cannot see keeps
// its ID, which never reveals more than the membership row already does.
func (s *Server) channelNames(ctx context.Context, refs []service.ChannelRef) map[service.ChannelRef]string {
	out := map[service.ChannelRef]string{}
	var users []string
	for _, ref := range refs {
		if _, done := out[ref]; done {
			continue
		}
		out[ref] = ref.ID
		switch ref.Kind {
		case service.ChannelMemberAgent:
			if s.agentStore != nil {
				if agent, err := s.agentStore.GetAgent(ctx, ref.ID); err == nil && agent != nil {
					out[ref] = agent.Name
				}
			}
		case service.ChannelMemberUser:
			users = append(users, ref.ID)
		}
	}
	if len(users) == 0 {
		return out
	}
	if dir, ok := s.store.(service.AuthStorer); ok {
		for _, id := range users {
			if u, err := dir.GetAuthUserByID(ctx, id); err == nil && u != nil {
				out[service.ChannelRef{Kind: service.ChannelMemberUser, ID: id}] = u.Username
			}
		}
	}
	if dir, ok := s.store.(service.AuthUserDirectory); ok {
		if links, err := dir.ListAuthUserIdentities(ctx, users); err == nil {
			for id, list := range links {
				ref := service.ChannelRef{Kind: service.ChannelMemberUser, ID: id}
				for _, l := range list {
					if l.DisplayName != "" {
						out[ref] = l.DisplayName
						break
					}
					if l.Username != "" && strings.HasPrefix(out[ref], "external-") {
						out[ref] = l.Username
					}
				}
			}
		}
	}
	return out
}

func (s *Server) nameChannelMembers(ctx context.Context, members []service.ChannelMember) {
	refs := make([]service.ChannelRef, 0, len(members))
	for _, m := range members {
		refs = append(refs, service.ChannelRef{Kind: m.Kind, ID: m.ID})
	}
	names := s.channelNames(ctx, refs)
	for i := range members {
		members[i].Name = names[service.ChannelRef{Kind: members[i].Kind, ID: members[i].ID}]
	}
}

// ─── Channels ───

// ListChannelsAPI handles GET /api/v1/channels. ?browse=true also lists
// public channels the caller has not joined.
func (s *Server) ListChannelsAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	channels, err := store.ListChannels(r.Context(), r.URL.Query().Get("browse") == "true")
	if err != nil {
		channelError(w, r, err)
		return
	}
	for i := range channels {
		s.nameChannelMembers(r.Context(), channels[i].Members)
	}
	httpResponseJSON(w, map[string]any{"channels": channels}, http.StatusOK)
}

type createChannelRequest struct {
	Kind    string               `json:"kind"`
	Name    string               `json:"name"`
	Topic   string               `json:"topic"`
	Members []service.ChannelRef `json:"members"`
}

// CreateChannelAPI handles POST /api/v1/channels.
func (s *Server) CreateChannelAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req createChannelRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, 65536) {
		return
	}
	ch, err := store.CreateChannel(r.Context(), service.Channel{Kind: req.Kind, Name: req.Name, Topic: req.Topic}, req.Members)
	if err != nil {
		channelError(w, r, err)
		return
	}
	s.nameChannelMembers(r.Context(), ch.Members)
	httpResponseJSON(w, ch, http.StatusCreated)
}

type openDMRequest struct {
	Members []service.ChannelRef `json:"members"`
}

// OpenDirectMessageAPI handles POST /api/v1/channels/dm.
func (s *Server) OpenDirectMessageAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req openDMRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, 16384) {
		return
	}
	ch, err := store.OpenDirectMessage(r.Context(), req.Members)
	if err != nil {
		channelError(w, r, err)
		return
	}
	s.nameChannelMembers(r.Context(), ch.Members)
	httpResponseJSON(w, ch, http.StatusOK)
}

// GetChannelAPI handles GET /api/v1/channels/{id}.
func (s *Server) GetChannelAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	ch, err := store.GetChannel(r.Context(), r.PathValue("id"))
	if err != nil {
		channelError(w, r, err)
		return
	}
	s.nameChannelMembers(r.Context(), ch.Members)
	httpResponseJSON(w, ch, http.StatusOK)
}

type updateChannelRequest struct {
	Name     *string `json:"name"`
	Topic    *string `json:"topic"`
	Archived *bool   `json:"archived"`
}

// UpdateChannelAPI handles PATCH /api/v1/channels/{id}.
func (s *Server) UpdateChannelAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req updateChannelRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, 8192) {
		return
	}
	id := r.PathValue("id")
	var (
		ch  *service.Channel
		err error
	)
	if req.Name != nil || req.Topic != nil {
		if ch, err = store.UpdateChannel(r.Context(), id, req.Name, req.Topic); err != nil {
			channelError(w, r, err)
			return
		}
	}
	if req.Archived != nil {
		if ch, err = store.ArchiveChannel(r.Context(), id, *req.Archived); err != nil {
			channelError(w, r, err)
			return
		}
	}
	if ch == nil {
		if ch, err = store.GetChannel(r.Context(), id); err != nil {
			channelError(w, r, err)
			return
		}
	}
	s.nameChannelMembers(r.Context(), ch.Members)
	httpResponseJSON(w, ch, http.StatusOK)
}

// JoinChannelAPI handles POST /api/v1/channels/{id}/join.
func (s *Server) JoinChannelAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	if err := store.JoinChannel(r.Context(), r.PathValue("id")); err != nil {
		channelError(w, r, err)
		return
	}
	httpResponse(w, "joined", http.StatusOK)
}

type channelMembersRequest struct {
	Members []service.ChannelRef `json:"members"`
}

// AddChannelMembersAPI handles POST /api/v1/channels/{id}/members.
func (s *Server) AddChannelMembersAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req channelMembersRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, 65536) {
		return
	}
	if err := store.AddChannelMembers(r.Context(), r.PathValue("id"), req.Members); err != nil {
		channelError(w, r, err)
		return
	}
	members, err := store.ListChannelMembers(r.Context(), r.PathValue("id"))
	if err != nil {
		channelError(w, r, err)
		return
	}
	s.nameChannelMembers(r.Context(), members)
	httpResponseJSON(w, map[string]any{"members": members}, http.StatusOK)
}

// RemoveChannelMemberAPI handles DELETE /api/v1/channels/{id}/members/{kind}/{member}.
func (s *Server) RemoveChannelMemberAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	ref := service.ChannelRef{Kind: r.PathValue("kind"), ID: r.PathValue("member")}
	if err := store.RemoveChannelMember(r.Context(), r.PathValue("id"), ref); err != nil {
		channelError(w, r, err)
		return
	}
	httpResponse(w, "removed", http.StatusOK)
}

type markChannelReadRequest struct {
	MessageID string `json:"message_id"`
	// ThreadRootID marks a thread instead of the timeline.
	ThreadRootID string `json:"thread_root_id"`
}

// MarkChannelReadAPI handles POST /api/v1/channels/{id}/read.
func (s *Server) MarkChannelReadAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req markChannelReadRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, 1024) {
		return
	}
	if strings.TrimSpace(req.MessageID) == "" {
		nativeError(w, http.StatusBadRequest, "message_id is required")
		return
	}
	var position string
	var err error
	if req.ThreadRootID != "" {
		threads := s.channelThreadStore(w)
		if threads == nil {
			return
		}
		position, err = threads.MarkChannelThreadRead(r.Context(), r.PathValue("id"), req.ThreadRootID, req.MessageID)
	} else {
		position, err = store.MarkChannelRead(r.Context(), r.PathValue("id"), req.MessageID)
	}
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"last_read_message_id": position}, http.StatusOK)
}

// ─── Messages ───

// ListChannelMessagesAPI handles GET /api/v1/channels/{id}/messages with
// optional before, after, thread and limit.
func (s *Server) ListChannelMessagesAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	q := r.URL.Query()
	for key := range q {
		switch key {
		case "before", "after", "thread", "limit", "workspace_id":
		default:
			nativeError(w, http.StatusBadRequest, "unknown query parameter: "+key)
			return
		}
	}
	limit := 0
	if v := q.Get("limit"); v != "" {
		for _, c := range v {
			if c < '0' || c > '9' {
				nativeError(w, http.StatusBadRequest, "limit must be a number")
				return
			}
			limit = limit*10 + int(c-'0')
			if limit > service.ChannelPageLimit {
				limit = service.ChannelPageLimit
				break
			}
		}
	}
	messages, err := store.ListChannelMessages(r.Context(), r.PathValue("id"), service.ChannelMessageQuery{
		ThreadRootID: q.Get("thread"), Before: q.Get("before"), After: q.Get("after"), Limit: limit,
	})
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"messages": messages}, http.StatusOK)
}

// GetChannelMessageAPI handles GET /api/v1/channels/{id}/messages/{message}.
func (s *Server) GetChannelMessageAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	msg, err := store.GetChannelMessage(r.Context(), r.PathValue("id"), r.PathValue("message"))
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, msg, http.StatusOK)
}

type postChannelMessageRequest struct {
	Content      string               `json:"content"`
	ThreadRootID string               `json:"thread_root_id"`
	Mentions     []service.ChannelRef `json:"mentions"`
	// FileIDs are the caller's pending uploads in this channel.
	FileIDs []string `json:"file_ids"`
}

// PostChannelMessageAPI handles POST /api/v1/channels/{id}/messages. Agent
// mentions start runs after the message is stored; their answers arrive as
// agent messages over the live channel.
func (s *Server) PostChannelMessageAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req postChannelMessageRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, channelPostBodyLimit) {
		return
	}
	files := make([]service.ChannelAttachment, 0, len(req.FileIDs))
	for _, id := range req.FileIDs {
		files = append(files, service.ChannelAttachment{ID: id})
	}
	msg, err := store.PostChannelMessage(r.Context(), service.ChannelMessage{
		ChannelID: r.PathValue("id"), ThreadRootID: req.ThreadRootID, Content: req.Content, Mentions: req.Mentions, Attachments: files,
	})
	if err != nil {
		channelError(w, r, err)
		return
	}
	if s.noteTaskWorkFromThread(r.Context(), msg) {
		httpResponseJSON(w, map[string]any{"message": msg, "runs": []service.ChannelMessage{}, "deciding": false, "task_note": true}, http.StatusCreated)
		return
	}
	runs, decided := s.startChannelMentionRunsBounded(r.Context(), msg, channelPostDecisionWait)
	httpResponseJSON(w, map[string]any{"message": msg, "runs": runs, "deciding": !decided}, http.StatusCreated)
}

// channelPostDecisionWait bounds how long posting waits for the decision of
// who answers. Rules decide at once; a judge is a model call, and the poster
// should not watch their message sit in the composer meanwhile. A variable
// so tests that read the started runs from the response can wait longer.
var channelPostDecisionWait = 400 * time.Millisecond

// startChannelMentionRunsBounded starts the runs for msg, returning them if
// the decision finished within wait. Otherwise it returns no runs and the
// decision continues detached; its answers arrive over the live channel.
func (s *Server) startChannelMentionRunsBounded(ctx context.Context, msg *service.ChannelMessage, wait time.Duration) ([]service.ChannelMessage, bool) {
	// The copy keeps the routing fields the decision writes off the message
	// being encoded in the response.
	trigger := *msg
	done := make(chan []service.ChannelMessage, 1)
	go func() { done <- s.startChannelMentionRuns(context.WithoutCancel(ctx), &trigger) }()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case runs := <-done:
		msg.Routing, msg.Referenced = trigger.Routing, trigger.Referenced
		return runs, true
	case <-timer.C:
		return []service.ChannelMessage{}, false
	}
}

type editChannelMessageRequest struct {
	Content *string `json:"content"`
	// FileIDs, when present, is the message's new file list: kept files and
	// the caller's pending uploads in this channel.
	FileIDs *[]string `json:"file_ids"`
}

// EditChannelMessageAPI handles PATCH /api/v1/channels/{id}/messages/{message}.
func (s *Server) EditChannelMessageAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req editChannelMessageRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, channelPostBodyLimit) {
		return
	}
	var msg *service.ChannelMessage
	var err error
	if req.FileIDs != nil {
		editor, ok := s.store.(service.ChannelMessageEditor)
		if !ok {
			nativeError(w, http.StatusServiceUnavailable, "editing files is unavailable")
			return
		}
		ids := *req.FileIDs
		if ids == nil {
			ids = []string{}
		}
		msg, err = editor.EditChannelMessageFiles(r.Context(), r.PathValue("id"), r.PathValue("message"), service.ChannelMessageEdit{Content: req.Content, FileIDs: ids})
	} else {
		content := ""
		if req.Content != nil {
			content = *req.Content
		}
		msg, err = store.EditChannelMessage(r.Context(), r.PathValue("id"), r.PathValue("message"), content)
	}
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, msg, http.StatusOK)
}

// DeleteChannelMessageAPI handles DELETE /api/v1/channels/{id}/messages/{message}.
func (s *Server) DeleteChannelMessageAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	if err := store.DeleteChannelMessage(r.Context(), r.PathValue("id"), r.PathValue("message")); err != nil {
		channelError(w, r, err)
		return
	}
	httpResponse(w, "deleted", http.StatusOK)
}

// StopChannelRunAPI handles POST /api/v1/channels/{id}/messages/{message}/stop.
// The poster of the mention and channel managers may stop a running answer;
// the cancel request reaches whichever replica runs it.
func (s *Server) StopChannelRunAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	channelID, messageID := r.PathValue("id"), r.PathValue("message")
	msg, err := store.GetChannelMessage(r.Context(), channelID, messageID)
	if err != nil {
		channelError(w, r, err)
		return
	}
	if msg.Status != service.ChannelMessageRun {
		nativeError(w, http.StatusConflict, "this answer is not running")
		return
	}
	actor, _ := service.AccessPrincipalFromContext(r.Context())
	if msg.RunByUserID != actor.UserID {
		ch, err := store.GetChannel(r.Context(), channelID)
		if err != nil {
			channelError(w, r, err)
			return
		}
		if ch.Role != service.ChannelRoleOwner && !actor.PlatformAdmin && actor.Role != "owner" && actor.Role != "admin" {
			nativeError(w, http.StatusForbidden, "only the person who asked or a channel owner can stop this answer")
			return
		}
	}
	runs, ok := s.store.(service.ChannelRunStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel runs unavailable")
		return
	}
	if err := runs.NotifyChannelEvent(r.Context(), service.ChannelEvent{Type: service.ChannelEventRunCancel, WorkspaceID: actor.WorkspaceID, ChannelID: channelID, MessageID: messageID}); err != nil {
		nativeError(w, http.StatusInternalServerError, "failed to stop the answer")
		return
	}
	httpResponse(w, "stopping", http.StatusAccepted)
}

type channelDirectoryEntry struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Personal    bool   `json:"personal,omitempty"`
	AvatarSeed  string `json:"avatar_seed,omitempty"`
}

// ChannelDirectoryAPI handles GET /api/v1/channels/directory: the people and
// agents the caller may add to a channel. People come from the workspace
// membership list (members.read); without it only the caller is listed.
// Agents are those visible to the caller.
func (s *Server) ChannelDirectoryAPI(w http.ResponseWriter, r *http.Request) {
	if s.channelStore(w) == nil {
		return
	}
	ctx := r.Context()
	actor, ok := service.AccessPrincipalFromContext(ctx)
	if !ok {
		workspaceError(w, service.ErrAccessDenied)
		return
	}
	refs := []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: actor.UserID}}
	if store, ok := s.store.(service.WorkspaceStorer); ok {
		if members, err := store.ListWorkspaceMembers(ctx); err == nil {
			for _, m := range members {
				if m.Status == "active" && m.UserID != actor.UserID {
					refs = append(refs, service.ChannelRef{Kind: service.ChannelMemberUser, ID: m.UserID})
				}
			}
		}
	}
	names := s.channelNames(ctx, refs)
	out := make([]channelDirectoryEntry, 0, len(refs))
	for _, ref := range refs {
		out = append(out, channelDirectoryEntry{Kind: ref.Kind, ID: ref.ID, Name: names[ref]})
	}
	if s.agentStore != nil {
		if agents, err := s.agentStore.ListAgents(ctx, nil); err == nil && agents != nil {
			for _, a := range agents.Data {
				out = append(out, channelDirectoryEntry{
					Kind: service.ChannelMemberAgent, ID: a.ID, Name: a.Name, Description: a.Config.Description,
					Personal: a.OwnerUserID != "", AvatarSeed: a.Config.AvatarSeed,
				})
			}
		}
	}
	httpResponseJSON(w, map[string]any{"self": actor.UserID, "entries": out}, http.StatusOK)
}

type channelAutoReplyRequest struct {
	AutoReply bool `json:"auto_reply"`
}

// SetChannelAgentAutoReplyAPI handles PUT /api/v1/channels/{id}/agents/{agent}/auto-reply.
func (s *Server) SetChannelAgentAutoReplyAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	var req channelAutoReplyRequest
	if !nativeauth.DecodeBodyLimit(w, r, &req, 256) {
		return
	}
	if err := store.SetChannelAgentAutoReply(r.Context(), r.PathValue("id"), r.PathValue("agent"), req.AutoReply); err != nil {
		channelError(w, r, err)
		return
	}
	httpResponse(w, "saved", http.StatusOK)
}

// ChannelSettingsAPI handles GET/PUT /api/v1/channels/settings. Reading is
// open to members (the page shows how routing works); saving needs
// workspace.write, enforced in the store.
func (s *Server) ChannelSettingsAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelStore(w)
	if store == nil {
		return
	}
	if r.Method == http.MethodGet {
		settings, err := store.GetChannelSettings(r.Context())
		if err != nil {
			channelError(w, r, err)
			return
		}
		httpResponseJSON(w, settings, http.StatusOK)
		return
	}
	var req service.ChannelSettings
	if !nativeauth.DecodeBodyLimit(w, r, &req, 4096) {
		return
	}
	if judge := strings.TrimSpace(req.JudgeProvider); judge != "" {
		key := judge
		if i := strings.Index(judge, "/"); i > 0 {
			key = judge[:i]
		}
		if !s.channelJudgeCandidate(r.Context(), key) {
			nativeError(w, http.StatusBadRequest, "the judge must be a provider available in this workspace: "+key)
			return
		}
	}
	saved, err := store.SaveChannelSettings(r.Context(), req)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, saved, http.StatusOK)
}

// channelJudgeCandidate reports whether key names a provider in the caller's
// workspace catalog. Decision providers (systemone, OpenAI with an API key)
// answer with one System 1 call; any other provider answers through its chat
// model (chatChannelJudge).
func (s *Server) channelJudgeCandidate(ctx context.Context, key string) bool {
	if catalogStore, ok := s.store.(service.WorkspaceProviderCatalogStorer); ok {
		catalog, err := catalogStore.ListWorkspaceProviderCatalog(ctx)
		if err != nil {
			return false
		}
		for _, entry := range catalog {
			if entry.Key == key || entry.Reference == key {
				return true
			}
		}
		return false
	}
	_, ok := s.getProviderInfo(key)
	return ok
}

type channelReactionRequest struct {
	Emoji string `json:"emoji"`
	On    bool   `json:"on"`
}

// SetChannelReactionAPI handles PUT /api/v1/channels/{id}/messages/{message}/reactions
// ({emoji, on}): add or remove the caller's reaction.
func (s *Server) SetChannelReactionAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.ChannelReactionStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "reactions unavailable")
		return
	}
	var req channelReactionRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	reactions, err := store.SetChannelReaction(r.Context(), r.PathValue("id"), r.PathValue("message"), req.Emoji, req.On)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"reactions": reactions}, http.StatusOK)
}

type channelPinRequest struct {
	On bool `json:"on"`
}

// SetChannelPinAPI handles PUT /api/v1/channels/{id}/messages/{message}/pin ({on}).
func (s *Server) SetChannelPinAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.ChannelPinStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "pins unavailable")
		return
	}
	var req channelPinRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	msg, err := store.SetChannelPin(r.Context(), r.PathValue("id"), r.PathValue("message"), req.On)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, msg, http.StatusOK)
}

// ListChannelPinsAPI handles GET /api/v1/channels/{id}/pins.
func (s *Server) ListChannelPinsAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.ChannelPinStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "pins unavailable")
		return
	}
	pins, err := store.ListChannelPins(r.Context(), r.PathValue("id"))
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"messages": pins}, http.StatusOK)
}

// SearchChannelsAPI handles GET /api/v1/channels/search?q=&channel=&from=kind:id&has=file&before=&limit=.
// Results cover channels the caller can read, newest first.
func (s *Server) SearchChannelsAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.ChannelSearchStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "search unavailable")
		return
	}
	v := r.URL.Query()
	q := service.ChannelSearchQuery{Text: v.Get("q"), ChannelID: v.Get("channel"), Before: v.Get("before"), HasFile: v.Get("has") == "file"}
	if from := v.Get("from"); from != "" {
		kind, id, found := strings.Cut(from, ":")
		if !found || (kind != service.ChannelMemberUser && kind != service.ChannelMemberAgent) || id == "" {
			nativeError(w, http.StatusBadRequest, "from must be user:<id> or agent:<id>")
			return
		}
		q.AuthorKind, q.AuthorID = kind, id
	}
	if n, err := strconv.Atoi(v.Get("limit")); err == nil {
		q.Limit = n
	}
	if len(q.Text) > 500 {
		nativeError(w, http.StatusBadRequest, "search text is too long")
		return
	}
	hits, err := store.SearchChannelMessages(r.Context(), q)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"results": hits}, http.StatusOK)
}
