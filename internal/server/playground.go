package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/rakunlabs/ada/middleware/auth/identity"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
)

const (
	// playgroundPayloadMaxBytes caps one serialized `data` (or conversation
	// `config`) payload. Playground transcripts persist text, tool calls and
	// tool results only; inline images and other binary attachments are
	// deliberately NOT persisted, so a megabyte is a generous ceiling that
	// still keeps a single row from becoming a denial-of-service vector.
	playgroundPayloadMaxBytes = 1 << 20
	// playgroundBodyMaxBytes bounds a whole request. A batch append carries
	// several messages, each individually capped at playgroundPayloadMaxBytes.
	playgroundBodyMaxBytes = 8 << 20
	playgroundLimitDefault = 50
	playgroundLimitMax     = 200
	// playgroundMessageBatchMax bounds one append call so a single request
	// cannot allocate an unbounded number of sequences.
	playgroundMessageBatchMax = 200
)

// playgroundListMeta mirrors service.ListMeta but carries a keyset cursor
// instead of a total: playground history is paged backwards, and counting the
// whole owner history on every read would be wasted work.
type playgroundListMeta struct {
	Limit      uint   `json:"limit,omitempty"`
	NextBefore string `json:"next_before,omitempty"`
}

type playgroundList[T any] struct {
	Data []T                `json:"data"`
	Meta playgroundListMeta `json:"meta"`
}

// playgroundAccess guards the Playground surfaces: native authentication must
// be configured and the caller must hold models.use for the selected
// workspace. Route admission already checked the capability; this second gate
// means the history never depends on route configuration alone. Transcripts
// stay owner-scoped regardless of how broad the caller's grants are.
func (s *Server) playgroundAccess(w http.ResponseWriter, r *http.Request) (service.PlaygroundStorer, string) {
	w.Header().Set("Cache-Control", "no-store")
	// Authentication settings live in the database, so the coordinator is
	// resolved per request; the boot-time field is nil on a normal server.
	if nativeauth.RuntimeFromRequest(r, s.nativeAuth) == nil {
		nativeError(w, http.StatusServiceUnavailable, "playground history requires native authentication")
		return nil, ""
	}
	id := identity.FromContext(r.Context())
	if id == nil || id.Subject == "" {
		nativeError(w, http.StatusForbidden, "playground history requires a native user")
		return nil, ""
	}
	if a, ok := service.AccessPrincipalFromContext(r.Context()); ok {
		if !a.PlatformAdmin && !a.Allows("models.use", service.AccessResource{WorkspaceID: a.WorkspaceID}) {
			nativeError(w, http.StatusForbidden, "playground requires the models.use capability")
			return nil, ""
		}
	} else if !id.HasRole("admin") {
		nativeError(w, http.StatusForbidden, "playground history requires a native administrator")
		return nil, ""
	}
	if s.store == nil {
		nativeError(w, http.StatusServiceUnavailable, "store not configured")
		return nil, ""
	}
	store, ok := s.store.(service.PlaygroundStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "playground history storage unavailable")
		return nil, ""
	}
	return store, id.Subject
}

func playgroundError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrPlaygroundNotFound):
		nativeError(w, http.StatusNotFound, "conversation not found")
	case errors.Is(err, service.ErrPlaygroundRunBusy):
		nativeError(w, http.StatusConflict, "a background run is answering this conversation; wait for it or stop it first")
	case errors.Is(err, service.ErrPlaygroundConflict):
		nativeError(w, http.StatusConflict, "conversation conflict")
	case errors.Is(err, service.ErrPlaygroundTooLarge):
		nativeError(w, http.StatusRequestEntityTooLarge, "conversation is too large to copy")
	default:
		nativeError(w, http.StatusServiceUnavailable, "playground history storage unavailable")
	}
}

func decodePlaygroundBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, playgroundBodyMaxBytes))
	d.DisallowUnknownFields()
	err := d.Decode(dst)
	if err == nil {
		if trailing := d.Decode(new(any)); !errors.Is(trailing, io.EOF) {
			err = trailing
			if err == nil {
				err = errors.New("trailing JSON")
			}
		}
	}
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			nativeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return false
		}
		nativeError(w, http.StatusBadRequest, "invalid playground request")
		return false
	}
	return true
}

// playgroundPayloadSize is the payload's JSON size without HTML escaping,
// which would count every <, > and & of a page or source file six times.
func playgroundPayloadSize(v map[string]any) (int, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(v)
	return b.Len() - 1, err
}

// playgroundPayloadFits rejects payloads that would bloat a single row. Images
// are not persisted, so anything this large is a client bug.
func playgroundPayloadFits(w http.ResponseWriter, field string, v map[string]any) bool {
	if v == nil {
		return true
	}
	size, err := playgroundPayloadSize(v)
	if err != nil {
		nativeError(w, http.StatusBadRequest, "invalid playground "+field)
		return false
	}
	if size > playgroundPayloadMaxBytes {
		nativeError(w, http.StatusRequestEntityTooLarge, field+" exceeds the 1 MiB limit; playground history does not persist images or binary attachments")
		return false
	}
	return true
}

func playgroundQueryLimit(r *http.Request) uint {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return playgroundLimitDefault
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n == 0 {
		return playgroundLimitDefault
	}
	if n > playgroundLimitMax {
		return playgroundLimitMax
	}
	return uint(n)
}

// PlaygroundConversationsAPI handles GET and POST /v1/chats/conversations.
func (s *Server) PlaygroundConversationsAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	switch r.Method {
	case http.MethodGet:
		limit := playgroundQueryLimit(r)
		before := r.URL.Query().Get("before")
		if len(before) > 128 {
			nativeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		search := strings.TrimSpace(r.URL.Query().Get("q"))
		if len(search) > 200 {
			nativeError(w, http.StatusBadRequest, "search is too long")
			return
		}
		items, err := store.ListPlaygroundConversations(r.Context(), owner, before, search, limit)
		if err != nil {
			playgroundError(w, err)
			return
		}
		next := ""
		if uint(len(items)) == limit && limit > 0 {
			next = items[len(items)-1].ID
		}
		httpResponseJSON(w, playgroundList[service.PlaygroundConversation]{Data: items, Meta: playgroundListMeta{Limit: limit, NextBefore: next}}, http.StatusOK)
	case http.MethodPost:
		var body struct {
			Title        string         `json:"title"`
			SystemPrompt string         `json:"system_prompt"`
			ProviderKey  string         `json:"provider_key"`
			Model        string         `json:"model"`
			Config       map[string]any `json:"config"`
		}
		if !decodePlaygroundBody(w, r, &body) {
			return
		}
		if !playgroundPayloadFits(w, "config", body.Config) {
			return
		}
		created, err := store.CreatePlaygroundConversation(r.Context(), service.PlaygroundConversation{
			OwnerUserID:  owner,
			Title:        body.Title,
			SystemPrompt: body.SystemPrompt,
			ProviderKey:  body.ProviderKey,
			Model:        body.Model,
			Config:       body.Config,
		})
		if err != nil {
			playgroundError(w, err)
			return
		}
		httpResponseJSON(w, created, http.StatusCreated)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// PlaygroundConversationAPI handles GET, PATCH and DELETE on a single
// /v1/chats/conversations/{id}.
func (s *Server) PlaygroundConversationAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		c, err := store.GetPlaygroundConversation(r.Context(), owner, id)
		if err != nil {
			playgroundError(w, err)
			return
		}
		httpResponseJSON(w, c, http.StatusOK)
	case http.MethodPatch:
		var body struct {
			Title        *string         `json:"title"`
			SystemPrompt *string         `json:"system_prompt"`
			ProviderKey  *string         `json:"provider_key"`
			Model        *string         `json:"model"`
			Config       *map[string]any `json:"config"`
		}
		if !decodePlaygroundBody(w, r, &body) {
			return
		}
		patch := map[string]any{}
		for key, value := range map[string]*string{"title": body.Title, "system_prompt": body.SystemPrompt, "provider_key": body.ProviderKey, "model": body.Model} {
			if value != nil {
				patch[key] = *value
			}
		}
		if body.Config != nil {
			if !playgroundPayloadFits(w, "config", *body.Config) {
				return
			}
			patch["config"] = *body.Config
		}
		if len(patch) == 0 {
			nativeError(w, http.StatusBadRequest, "no fields to patch")
			return
		}
		c, err := store.PatchPlaygroundConversation(r.Context(), owner, id, patch)
		if err != nil {
			playgroundError(w, err)
			return
		}
		httpResponseJSON(w, c, http.StatusOK)
	case http.MethodDelete:
		if shares, ok := s.store.(service.ChatShareStorer); ok {
			objects, err := shares.RevokeChatSharesForSource(r.Context(), owner, id)
			if err != nil {
				chatShareError(w, err)
				return
			}
			s.deleteChatMediaBlobs(r.Context(), objects)
		}
		if err := store.DeletePlaygroundConversation(r.Context(), owner, id); err != nil {
			playgroundError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// PlaygroundForkAPI handles POST
// /v1/chats/conversations/{id}/fork. It answers with the NEW
// conversation, so the client can navigate straight to the branch; the source
// is left untouched.
func (s *Server) PlaygroundForkAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	if r.Method != http.MethodPost {
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		FromSequence int64  `json:"from_sequence"`
		Title        string `json:"title"`
	}
	if !decodePlaygroundBody(w, r, &body) {
		return
	}
	// A missing from_sequence decodes to zero, which is never a valid
	// sequence: sequences start at 1.
	if body.FromSequence < 1 {
		nativeError(w, http.StatusBadRequest, "from_sequence must be a positive integer")
		return
	}
	forked, err := store.ForkPlaygroundConversation(r.Context(), owner, r.PathValue("id"), body.FromSequence, body.Title)
	if err != nil {
		playgroundError(w, err)
		return
	}
	httpResponseJSON(w, forked, http.StatusCreated)
}

// PlaygroundMessagesAPI handles GET, POST and DELETE on
// /v1/chats/conversations/{id}/messages.
func (s *Server) PlaygroundMessagesAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet:
		limit := playgroundQueryLimit(r)
		before := r.URL.Query().Get("before")
		if len(before) > 128 {
			nativeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		items, err := store.ListPlaygroundMessages(r.Context(), owner, id, before, limit)
		if err != nil {
			playgroundError(w, err)
			return
		}
		// Items are chronological, so the oldest one anchors the next page.
		next := ""
		if uint(len(items)) == limit && limit > 0 {
			next = items[0].ID
		}
		httpResponseJSON(w, playgroundList[service.PlaygroundMessage]{Data: items, Meta: playgroundListMeta{Limit: limit, NextBefore: next}}, http.StatusOK)
	case http.MethodPost:
		if !s.chatPresenceGuard(w, r, owner) {
			return
		}
		var body struct {
			Messages []struct {
				ClientID    string         `json:"client_id"`
				Role        string         `json:"role"`
				ProviderKey string         `json:"provider_key"`
				Model       string         `json:"model"`
				Data        map[string]any `json:"data"`
			} `json:"messages"`
		}
		if !decodePlaygroundBody(w, r, &body) {
			return
		}
		if len(body.Messages) == 0 {
			nativeError(w, http.StatusBadRequest, "messages must not be empty")
			return
		}
		if len(body.Messages) > playgroundMessageBatchMax {
			nativeError(w, http.StatusBadRequest, "messages must contain at most 200 entries")
			return
		}
		items := make([]service.PlaygroundMessage, 0, len(body.Messages))
		for _, m := range body.Messages {
			if !service.ValidPlaygroundRole(m.Role) {
				nativeError(w, http.StatusBadRequest, "role must be one of user, assistant, tool")
				return
			}
			if !playgroundPayloadFits(w, "data", m.Data) {
				return
			}
			if len(m.ClientID) > 128 {
				nativeError(w, http.StatusBadRequest, "client_id exceeds 128 bytes")
				return
			}
			items = append(items, service.PlaygroundMessage{ClientID: m.ClientID, Role: m.Role, ProviderKey: m.ProviderKey, Model: m.Model, Data: m.Data})
		}
		stored, err := store.AppendPlaygroundMessages(r.Context(), owner, id, items)
		if err != nil {
			playgroundError(w, err)
			return
		}
		httpResponseJSON(w, playgroundList[service.PlaygroundMessage]{Data: stored}, http.StatusCreated)
	case http.MethodDelete:
		if !s.chatPresenceGuard(w, r, owner) {
			return
		}
		query := r.URL.Query()
		from, err := strconv.ParseInt(query.Get("from_sequence"), 10, 64)
		if err != nil || from < 1 {
			nativeError(w, http.StatusBadRequest, "from_sequence must be a positive integer")
			return
		}
		// archive=true keeps the removed tail as a branch (retry and edit);
		// without it the messages are deleted (clear).
		if query.Get("archive") == "true" {
			branches, ok := store.(service.PlaygroundBranchStorer)
			if !ok {
				nativeError(w, http.StatusServiceUnavailable, "conversation branches are not supported by this store")
				return
			}
			err = branches.ArchivePlaygroundMessages(r.Context(), owner, id, from)
		} else {
			err = store.TruncatePlaygroundMessages(r.Context(), owner, id, from)
		}
		if err != nil {
			playgroundError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) playgroundBranchAccess(w http.ResponseWriter, r *http.Request) (service.PlaygroundBranchStorer, string) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return nil, ""
	}
	branches, ok := store.(service.PlaygroundBranchStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "conversation branches are not supported by this store")
		return nil, ""
	}
	return branches, owner
}

// PlaygroundBranchesAPI handles GET /v1/chats/conversations/{id}/branches:
// the archived tails hanging off the active transcript.
func (s *Server) PlaygroundBranchesAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundBranchAccess(w, r)
	if store == nil {
		return
	}
	items, err := store.ListPlaygroundBranches(r.Context(), owner, r.PathValue("id"))
	if err != nil {
		playgroundError(w, err)
		return
	}
	httpResponseJSON(w, playgroundList[service.PlaygroundBranch]{Data: items}, http.StatusOK)
}

// PlaygroundBranchActivateAPI handles POST
// /v1/chats/conversations/{id}/branches/{branch}/activate. The current tail
// at the branch point becomes a branch itself, so nothing is lost.
func (s *Server) PlaygroundBranchActivateAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundBranchAccess(w, r)
	if store == nil {
		return
	}
	if !s.chatPresenceGuard(w, r, owner) {
		return
	}
	if err := store.ActivatePlaygroundBranch(r.Context(), owner, r.PathValue("id"), r.PathValue("branch")); err != nil {
		playgroundError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
