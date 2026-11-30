package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
)

const (
	channelSocketPing          = 25 * time.Second
	channelSocketMaxSubscribed = 500
)

type channelSocketCommand struct {
	Type     string   `json:"type"`
	Channels []string `json:"channels"`
	// Channel and Thread name where a "typing" command applies.
	Channel string `json:"channel"`
	Thread  string `json:"thread"`
}

// channelTypingInterval bounds how often one socket announces typing in one
// channel; the page repeats it while the person keeps writing.
const channelTypingInterval = 2 * time.Second

// channelPresenceInterval is how often an open socket says its person is
// still online; the page treats a person as offline after about two missed
// repeats.
const channelPresenceInterval = 25 * time.Second

// announceChannelPresence tells the workspace's sockets this person's state.
func (s *Server) announceChannelPresence(ctx context.Context, actor service.AccessPrincipal, state string) {
	runs, ok := s.store.(service.ChannelRunStorer)
	if !ok {
		return
	}
	_ = runs.NotifyChannelEvent(ctx, service.ChannelEvent{
		Type: service.ChannelEventPresence, WorkspaceID: actor.WorkspaceID,
		MemberKind: service.ChannelMemberUser, MemberID: actor.UserID, Detail: state,
	})
}

// ChannelSocketAPI handles GET /api/v1/channels/ws. The socket only tells the
// page that something changed; content is always read through REST under
// the caller's access. Visibility is checked when subscribing and again
// before every forwarded event, so a member removed while connected stops
// receiving at the next event.
func (s *Server) ChannelSocketAPI(w http.ResponseWriter, r *http.Request) {
	auth := nativeauth.RuntimeFromRequest(r, s.nativeAuth)
	if auth == nil || r.Header.Get("Origin") == "" {
		nativeError(w, http.StatusForbidden, "configured browser Origin required")
		return
	}
	if !auth.SameOrigin(w, r) {
		return
	}
	store := s.channelStore(w)
	if store == nil {
		return
	}
	actor, ok := service.AccessPrincipalFromContext(r.Context())
	if !ok || actor.WorkspaceID == "" || actor.UserID == "" {
		nativeError(w, http.StatusForbidden, "workspace selection is required")
		return
	}
	// Confirm the caller may use channels before upgrading.
	if _, err := store.FilterSubscribableChannels(r.Context(), nil); err != nil {
		channelError(w, r, err)
		return
	}
	upgrader := websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 8192, CheckOrigin: func(*http.Request) bool { return true }} // origin validated above
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close() //nolint:errcheck

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	sub := s.channelHub.add(actor.WorkspaceID)
	defer s.channelHub.remove(sub)

	var writeMu sync.Mutex
	write := func(v any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return ws.WriteJSON(v)
	}
	if write(map[string]string{"type": "ready"}) != nil {
		return
	}
	presenceKey := actor.WorkspaceID + "/" + actor.UserID
	s.channelHub.connected(presenceKey)
	s.announceChannelPresence(ctx, actor, "online")
	defer func() {
		if !s.channelHub.disconnected(presenceKey) {
			return
		}
		// The request context is gone by now; offline is best effort.
		offCtx, offCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer offCancel()
		s.announceChannelPresence(offCtx, actor, "offline")
	}()

	go func() {
		// Closing the socket ends the blocked reader below at once.
		defer ws.Close() //nolint:errcheck
		defer cancel()
		ping := time.NewTicker(channelSocketPing)
		defer ping.Stop()
		presence := time.NewTicker(channelPresenceInterval)
		defer presence.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-presence.C:
				s.announceChannelPresence(ctx, actor, "online")
			case <-ping.C:
				writeMu.Lock()
				_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
				err := ws.WriteMessage(websocket.PingMessage, nil)
				writeMu.Unlock()
				if err != nil {
					return
				}
			case ev := <-sub.events:
				if sub.takeOverflow() {
					ev = service.ChannelEvent{Type: channelEventResync}
				}
				if ev.Type != channelEventResync && ev.Type != service.ChannelEventPresence {
					visible, err := store.FilterSubscribableChannels(ctx, []string{ev.ChannelID})
					if err != nil {
						return
					}
					if len(visible) == 0 {
						// Only a channel this socket could see may be reported
						// gone; anything else would reveal that another
						// person's private channel or DM exists and is active.
						was := sub.subscribed(ev.ChannelID)
						sub.set([]string{ev.ChannelID}, false)
						if was && (ev.Type == service.ChannelEventMemberChanged || ev.Type == service.ChannelEventChannelUpdated) {
							ev = service.ChannelEvent{Type: "channel.removed", ChannelID: ev.ChannelID}
						} else {
							continue
						}
					}
				}
				ev.WorkspaceID = ""
				if write(ev) != nil {
					return
				}
			}
		}
	}()

	ws.SetReadLimit(64 * 1024)
	typingSent := map[string]time.Time{}
	_ = ws.SetReadDeadline(time.Now().Add(2 * channelSocketPing))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(2 * channelSocketPing))
	})
	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		_ = ws.SetReadDeadline(time.Now().Add(2 * channelSocketPing))
		var cmd channelSocketCommand
		if json.Unmarshal(data, &cmd) != nil {
			continue
		}
		switch cmd.Type {
		case "subscribe":
			if len(cmd.Channels) > channelSocketMaxSubscribed {
				cmd.Channels = cmd.Channels[:channelSocketMaxSubscribed]
			}
			allowed, err := store.FilterSubscribableChannels(ctx, cmd.Channels)
			if err != nil {
				return
			}
			sub.set(allowed, true)
			_ = write(map[string]any{"type": "subscribed", "channels": allowed})
		case "unsubscribe":
			sub.set(cmd.Channels, false)
		case "typing":
			s.announceChannelTyping(ctx, sub, actor, cmd, typingSent)
		case "ping":
			_ = write(map[string]string{"type": "pong"})
		}
	}
}

// announceChannelTyping tells the channel's other sockets that this person
// is writing. Only channels the socket subscribed to (so passed the
// visibility check) are announced, at most once per interval per channel.
func (s *Server) announceChannelTyping(ctx context.Context, sub *channelSubscriber, actor service.AccessPrincipal, cmd channelSocketCommand, sent map[string]time.Time) {
	if cmd.Channel == "" || !sub.subscribed(cmd.Channel) || !channelTypingThreadOK(cmd.Thread) {
		return
	}
	key := cmd.Channel + "/" + cmd.Thread
	if last, ok := sent[key]; ok && time.Since(last) < channelTypingInterval {
		return
	}
	if len(sent) > channelSocketMaxSubscribed {
		clear(sent)
	}
	sent[key] = time.Now()
	runs, ok := s.store.(service.ChannelRunStorer)
	if !ok {
		return
	}
	_ = runs.NotifyChannelEvent(ctx, service.ChannelEvent{
		Type: service.ChannelEventTyping, WorkspaceID: actor.WorkspaceID, ChannelID: cmd.Channel, ThreadID: cmd.Thread,
		MemberKind: service.ChannelMemberUser, MemberID: actor.UserID,
	})
}

// channelTypingThreadOK accepts an empty thread or a message ID shape; the
// value is only echoed to members, never looked up.
func channelTypingThreadOK(id string) bool {
	if len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}
