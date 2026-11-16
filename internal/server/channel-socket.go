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
		channelError(w, err)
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

	go func() {
		// Closing the socket ends the blocked reader below at once.
		defer ws.Close() //nolint:errcheck
		defer cancel()
		ping := time.NewTicker(channelSocketPing)
		defer ping.Stop()
		for {
			select {
			case <-ctx.Done():
				return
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
				if ev.Type != channelEventResync {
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
		case "ping":
			_ = write(map[string]string{"type": "pong"})
		}
	}
}
