package server

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

// typingRecorder is a ChannelRunStorer that only records notifications.
type typingRecorder struct {
	service.ChannelRunStorer
	service.ProviderStorer
	mu     sync.Mutex
	events []service.ChannelEvent
}

func (r *typingRecorder) NotifyChannelEvent(_ context.Context, ev service.ChannelEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, ev)
	return nil
}

func TestChannelTypingAnnouncement(t *testing.T) {
	rec := &typingRecorder{}
	s := &Server{store: rec}
	sub := newChannelHub().add("ws")
	sub.set([]string{"c1"}, true)
	actor := service.AccessPrincipal{WorkspaceID: "ws", UserID: "u1"}
	sent := map[string]time.Time{}
	typing := func(channel, thread string) {
		s.announceChannelTyping(t.Context(), sub, actor, channelSocketCommand{Type: "typing", Channel: channel, Thread: thread}, sent)
	}

	typing("c2", "")         // not subscribed
	typing("c1", "bad/id")   // malformed thread
	typing("c1", "")         // announced
	typing("c1", "")         // throttled
	typing("c1", "01THREAD") // other place: announced
	if len(rec.events) != 2 {
		t.Fatalf("events: %+v", rec.events)
	}
	ev := rec.events[0]
	if ev.Type != service.ChannelEventTyping || ev.ChannelID != "c1" || ev.WorkspaceID != "ws" || ev.MemberID != "u1" || ev.MemberKind != service.ChannelMemberUser {
		t.Fatalf("event: %+v", ev)
	}
	if rec.events[1].ThreadID != "01THREAD" {
		t.Fatalf("thread event: %+v", rec.events[1])
	}
	sent["c1/"] = time.Now().Add(-channelTypingInterval)
	typing("c1", "")
	if len(rec.events) != 3 {
		t.Fatal("typing not repeated after the interval")
	}
}

func TestChannelPresenceCounting(t *testing.T) {
	h := newChannelHub()
	if !h.connected("ws/u1") || h.connected("ws/u1") {
		t.Fatal("first socket not reported first")
	}
	if h.disconnected("ws/u1") {
		t.Fatal("offline while another socket is open")
	}
	if !h.disconnected("ws/u1") {
		t.Fatal("last socket not reported last")
	}
	// Presence reaches every socket of the workspace, subscribed or not.
	a, b := h.add("ws"), h.add("other")
	h.dispatch(service.ChannelEvent{Type: service.ChannelEventPresence, WorkspaceID: "ws", MemberID: "u1", Detail: "online"})
	if len(a.events) != 1 || len(b.events) != 0 {
		t.Fatalf("presence delivered a=%d b=%d", len(a.events), len(b.events))
	}
}

func TestChannelJudgeStateCutsOnRuneBoundary(t *testing.T) {
	long := ""
	for len(long) < channelJudgeStateChars+10 {
		long += "ğü"
	}
	for shift := 0; shift < 4; shift++ {
		out := channelJudgeState(nil, strings.Repeat("a", shift)+long)
		if !utf8.ValidString(out) || len(out) > channelJudgeStateChars {
			t.Fatalf("shift %d: valid=%v len=%d", shift, utf8.ValidString(out), len(out))
		}
	}
}
