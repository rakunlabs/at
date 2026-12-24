package server

import (
	"net/http"

	"github.com/rakunlabs/at/internal/service"
)

func (s *Server) channelThreadStore(w http.ResponseWriter) service.ChannelThreadStorer {
	store, ok := s.store.(service.ChannelThreadStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel threads unavailable")
		return nil
	}
	return store
}

// ListChannelThreadsAPI handles GET /api/v1/channels/threads: the threads
// the caller follows, latest reply first.
func (s *Server) ListChannelThreadsAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelThreadStore(w)
	if store == nil {
		return
	}
	threads, err := store.ListChannelThreads(r.Context(), 50)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"threads": threads}, http.StatusOK)
}

type channelFollowRequest struct {
	On bool `json:"on"`
}

// FollowChannelThreadAPI handles PUT /api/v1/channels/{id}/threads/{message}/follow.
func (s *Server) FollowChannelThreadAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelThreadStore(w)
	if store == nil {
		return
	}
	var req channelFollowRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	if err := store.FollowChannelThread(r.Context(), r.PathValue("id"), r.PathValue("message"), req.On); err != nil {
		channelError(w, r, err)
		return
	}
	httpResponse(w, "saved", http.StatusOK)
}

// MarkChannelUnreadAPI handles POST /api/v1/channels/{id}/unread.
func (s *Server) MarkChannelUnreadAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelThreadStore(w)
	if store == nil {
		return
	}
	var req markChannelReadRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	if err := store.MarkChannelUnread(r.Context(), r.PathValue("id"), req.MessageID); err != nil {
		channelError(w, r, err)
		return
	}
	httpResponse(w, "unread", http.StatusOK)
}

type channelNotifyRequest struct {
	Mode string `json:"mode"`
}

// SetChannelNotifyAPI handles PUT /api/v1/channels/{id}/notify: the caller's
// own notification mode for the channel.
func (s *Server) SetChannelNotifyAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelThreadStore(w)
	if store == nil {
		return
	}
	var req channelNotifyRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	if err := store.SetChannelNotify(r.Context(), r.PathValue("id"), req.Mode); err != nil {
		channelError(w, r, err)
		return
	}
	httpResponse(w, "saved", http.StatusOK)
}
