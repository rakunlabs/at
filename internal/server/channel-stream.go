package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

const (
	// channelStreamInterval batches text so a fast model does not send one
	// notification per token.
	channelStreamInterval = 250 * time.Millisecond
	// channelStreamPayloadBytes bounds each notification's JSON payload,
	// under PostgreSQL's 8000-byte NOTIFY limit. Escaping can grow text up
	// to six times (`<` becomes \u003c), so chunks are sized by their
	// encoded length, not their raw length.
	channelStreamPayloadBytes = 7000
	// channelStreamMaxBytes stops streaming a very long answer; the stored
	// answer still arrives in full when the run finishes.
	channelStreamMaxBytes = 64 * 1024
)

// channelAnswerStream relays a running answer's text to the channel's
// sockets as transient run.text events. Each model call starts a new text
// (Call increments); within a call, events carry the text from Offset on, so
// a page that missed one can tell and wait for the stored answer.
//
// Notifications are sent by one sender goroutine outside the lock, so a slow
// database delays the stream to the page but never the model.
type channelAnswerStream struct {
	notify func(service.ChannelEvent)
	base   service.ChannelEvent

	mu      sync.Mutex
	call    int
	text    strings.Builder
	sent    int
	stopped bool
	timer   *time.Timer
	queue   []service.ChannelEvent
	wake    chan struct{}
	done    chan struct{}
}

func newChannelAnswerStream(base service.ChannelEvent, notify func(service.ChannelEvent)) *channelAnswerStream {
	base.Type = service.ChannelEventRunText
	c := &channelAnswerStream{base: base, notify: notify, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go c.send()
	return c
}

// write receives model text; "" marks the start of a new model call.
func (c *channelAnswerStream) write(delta string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	if delta == "" {
		c.flushLocked()
		c.call++
		c.text.Reset()
		c.sent = 0
		return
	}
	if c.text.Len() >= channelStreamMaxBytes {
		return
	}
	c.text.WriteString(delta)
	if c.timer == nil {
		c.timer = time.AfterFunc(channelStreamInterval, func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.timer = nil
			c.flushLocked()
		})
	}
}

// close queues what is pending, waits for it to be sent and stops; the
// finished answer then replaces the streamed text.
func (c *channelAnswerStream) close() {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.flushLocked()
	c.stopped = true
	c.mu.Unlock()
	c.signal()
	<-c.done
}

func (c *channelAnswerStream) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// send delivers queued events in order until the stream is closed and empty.
func (c *channelAnswerStream) send() {
	defer close(c.done)
	for range c.wake {
		for {
			c.mu.Lock()
			if len(c.queue) == 0 {
				stopped := c.stopped
				c.mu.Unlock()
				if stopped {
					return
				}
				break
			}
			ev := c.queue[0]
			c.queue = c.queue[1:]
			c.mu.Unlock()
			c.notify(ev)
		}
	}
}

// flushLocked queues the unsent text as events whose encoded payload fits.
func (c *channelAnswerStream) flushLocked() {
	text := c.text.String()
	queued := false
	for c.sent < len(text) {
		end := c.chunkEnd(text, c.sent)
		if end == c.sent {
			break
		}
		ev := c.base
		ev.Text, ev.Offset, ev.Call = text[c.sent:end], c.sent, c.call
		c.queue = append(c.queue, ev)
		c.sent = end
		queued = true
	}
	if queued {
		c.signal()
	}
}

// chunkEnd is the largest end, on a rune boundary, whose event encodes within
// the payload limit. Text ending in a partial rune waits for the rest.
func (c *channelAnswerStream) chunkEnd(text string, start int) int {
	end := len(text)
	for end > start && !utf8.FullRuneInString(text[runeStartBefore(text, end):end]) {
		end = runeStartBefore(text, end)
	}
	for end > start {
		ev := c.base
		ev.Text, ev.Offset, ev.Call = text[start:end], start, c.call
		if encoded, err := json.Marshal(ev); err == nil && len(encoded) <= channelStreamPayloadBytes {
			return end
		}
		// Shrink by roughly the overshoot ratio, then to a rune boundary.
		next := start + (end-start)/2
		for next > start && !utf8.RuneStart(text[next]) {
			next--
		}
		end = next
	}
	return start
}

// runeStartBefore is the start of the rune ending at end.
func runeStartBefore(text string, end int) int {
	i := end - 1
	for i > 0 && !utf8.RuneStart(text[i]) {
		i--
	}
	return i
}

// channelStreamNotifier sends run.text through the store, bounded so a slow
// database cannot keep the sender forever.
func channelStreamNotifier(ctx context.Context, runs service.ChannelRunStorer) func(service.ChannelEvent) {
	return func(ev service.ChannelEvent) {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := runs.NotifyChannelEvent(nctx, ev); err != nil {
			slog.Debug("channel stream: notify", "message_id", ev.MessageID, "error", err)
		}
	}
}
