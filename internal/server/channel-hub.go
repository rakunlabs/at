package server

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// channelEventResync tells subscribers that notifications may have been lost
// (the listener reconnected) and they should refetch after their cursor.
const channelEventResync = "resync"

// channelSubscriber is one browser socket. Events are delivered through a
// bounded queue; a slow socket drops events and is told to resync instead of
// blocking the hub.
type channelSubscriber struct {
	workspaceID string
	events      chan service.ChannelEvent
	mu          sync.Mutex
	channels    map[string]bool
	overflow    bool
}

func (c *channelSubscriber) subscribed(channelID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.channels[channelID]
}

func (c *channelSubscriber) set(ids []string, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		if on {
			c.channels[id] = true
		} else {
			delete(c.channels, id)
		}
	}
}

func (c *channelSubscriber) push(ev service.ChannelEvent) {
	select {
	case c.events <- ev:
	default:
		c.mu.Lock()
		c.overflow = true
		c.mu.Unlock()
	}
}

// takeOverflow reports and clears a dropped-event condition.
func (c *channelSubscriber) takeOverflow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.overflow
	c.overflow = false
	return v
}

// channelHub fans PostgreSQL channel notifications out to the sockets
// connected to this replica. It holds one LISTEN connection and reconnects
// with backoff; after every reconnect it asks all subscribers to resync,
// because notifications sent while it was disconnected are gone.
type channelHub struct {
	mu   sync.RWMutex
	subs map[*channelSubscriber]struct{}
	// runs are cancel handles for agent runs started on this replica.
	runs sync.Map // message id -> context.CancelFunc
	// approvals are runs on this replica waiting for a decision.
	approvals sync.Map // approval id -> chan struct{}
	// online counts open sockets per workspace/user on this replica.
	onlineMu sync.Mutex
	online   map[string]int
}

// connected records a socket for key and reports whether it is the first.
func (h *channelHub) connected(key string) bool {
	h.onlineMu.Lock()
	defer h.onlineMu.Unlock()
	if h.online == nil {
		h.online = map[string]int{}
	}
	h.online[key]++
	return h.online[key] == 1
}

// disconnected removes a socket for key and reports whether it was the last.
func (h *channelHub) disconnected(key string) bool {
	h.onlineMu.Lock()
	defer h.onlineMu.Unlock()
	h.online[key]--
	if h.online[key] <= 0 {
		delete(h.online, key)
		return true
	}
	return false
}

func newChannelHub() *channelHub {
	return &channelHub{subs: map[*channelSubscriber]struct{}{}}
}

func (h *channelHub) add(workspaceID string) *channelSubscriber {
	sub := &channelSubscriber{workspaceID: workspaceID, events: make(chan service.ChannelEvent, 256), channels: map[string]bool{}}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	return sub
}

func (h *channelHub) remove(sub *channelSubscriber) {
	h.mu.Lock()
	delete(h.subs, sub)
	h.mu.Unlock()
}

func (h *channelHub) dispatch(ev service.ChannelEvent) {
	if ev.Type == service.ChannelEventRunCancel {
		if cancel, ok := h.runs.Load(ev.MessageID); ok {
			cancel.(context.CancelFunc)()
		}
		return
	}
	if ev.Type == service.ChannelEventApprovalDecided {
		if ch, ok := h.approvals.Load(ev.Detail); ok {
			select {
			case ch.(chan struct{}) <- struct{}{}:
			default:
			}
		}
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for sub := range h.subs {
		if ev.Type == channelEventResync {
			sub.push(ev)
			continue
		}
		if sub.workspaceID != ev.WorkspaceID {
			continue
		}
		// Channel-level changes are sent to every socket of the workspace,
		// so a newly visible channel appears in the list; the socket
		// re-checks visibility before forwarding.
		if sub.subscribed(ev.ChannelID) || ev.Type == service.ChannelEventChannelUpdated || ev.Type == service.ChannelEventMemberChanged || ev.Type == service.ChannelEventPresence {
			sub.push(ev)
		}
	}
}

// waitApproval registers interest in an approval's decision; the returned
// channel receives once per decision notification on this replica.
func (h *channelHub) waitApproval(id string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.approvals.Store(id, ch)
	return ch, func() { h.approvals.Delete(id) }
}

func (h *channelHub) registerRun(messageID string, cancel context.CancelFunc) func() {
	h.runs.Store(messageID, cancel)
	return func() { h.runs.Delete(messageID) }
}

// start runs the listener until ctx ends.
func (h *channelHub) start(ctx context.Context, listener service.ChannelListener) {
	go func() {
		backoff := time.Second
		first := true
		for ctx.Err() == nil {
			err := listener.ListenChannelEvents(ctx, func() {
				backoff = time.Second
				if !first {
					h.dispatch(service.ChannelEvent{Type: channelEventResync})
				}
				first = false
			}, h.dispatch)
			if ctx.Err() != nil {
				return
			}
			slog.Warn("channel listener stopped, reconnecting", "error", err, "backoff", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
		}
	}()
}
