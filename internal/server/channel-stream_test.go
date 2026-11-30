package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

func TestChannelAnswerStream(t *testing.T) {
	var mu sync.Mutex
	var events []service.ChannelEvent
	s := newChannelAnswerStream(service.ChannelEvent{ChannelID: "c1", MessageID: "m1"}, func(ev service.ChannelEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})
	got := func() []service.ChannelEvent {
		mu.Lock()
		defer mu.Unlock()
		return append([]service.ChannelEvent(nil), events...)
	}

	s.write("")
	s.write("Hel")
	s.write("lo")
	if len(got()) != 0 {
		t.Fatal("sent before the batching interval")
	}
	time.Sleep(channelStreamInterval + 150*time.Millisecond)
	first := got()
	if len(first) != 1 || first[0].Type != service.ChannelEventRunText || first[0].Text != "Hello" || first[0].Offset != 0 || first[0].Call != 1 || first[0].MessageID != "m1" {
		t.Fatalf("first batch: %+v", first)
	}

	// A new model call starts over; long text is split on rune boundaries,
	// and text that grows when escaped (<, >, &) still fits each payload.
	s.write("")
	long := strings.Repeat("ğ", 3000) + strings.Repeat("<a&b>", 2000)
	s.write(long)
	s.close()
	rest := got()[1:]
	var joined strings.Builder
	for i, ev := range rest {
		encoded, _ := json.Marshal(ev)
		if ev.Call != 2 || ev.Offset != joined.Len() || !utf8.ValidString(ev.Text) || len(encoded) > channelStreamPayloadBytes {
			t.Fatalf("chunk %d: call=%d offset=%d payload=%d", i, ev.Call, ev.Offset, len(encoded))
		}
		joined.WriteString(ev.Text)
	}
	if joined.String() != long || len(rest) < 3 {
		t.Fatalf("chunks did not rebuild the text (%d chunks)", len(rest))
	}
	// Closed streams send nothing more.
	s.write("late")
	time.Sleep(channelStreamInterval + 100*time.Millisecond)
	if len(got()) != len(rest)+1 {
		t.Fatal("wrote after close")
	}
}

// TestChannelRunStreamsAnswerText: a mention's answer reaches subscribed
// sockets as run.text through the database notification before it is stored.
func TestChannelRunStreamsAnswerText(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "writer")
	hubCtx, stopHub := context.WithCancel(t.Context())
	defer stopHub()
	sc.f.s.channelHub.start(hubCtx, sc.f.store)
	sub := sc.f.s.channelHub.add(sc.ch.WorkspaceID)
	defer sc.f.s.channelHub.remove(sub)
	sub.set([]string{sc.ch.ID}, true)
	time.Sleep(200 * time.Millisecond) // listener connected

	sc.llm.scripts["ROLE=writer"] = []*service.LLMResponse{{Content: "Draft ready.", Finished: true}}
	_, runs := sc.post(t, "@writer draft it", "", "writer")
	if len(runs) != 1 {
		t.Fatalf("runs: %+v", runs)
	}
	deadline := time.After(10 * time.Second)
	var text strings.Builder
	for text.String() != "Draft ready." {
		select {
		case ev := <-sub.events:
			if ev.Type == service.ChannelEventRunText && ev.MessageID == runs[0].ID {
				if ev.Offset != text.Len() {
					t.Fatalf("offset %d, have %d", ev.Offset, text.Len())
				}
				text.WriteString(ev.Text)
			}
		case <-deadline:
			t.Fatalf("no streamed text, got %q", text.String())
		}
	}
}

// A slow notification never blocks the model writing.
func TestChannelAnswerStreamSlowNotify(t *testing.T) {
	release := make(chan struct{})
	s := newChannelAnswerStream(service.ChannelEvent{MessageID: "m"}, func(service.ChannelEvent) { <-release })
	s.write("")
	s.write("first")
	time.Sleep(channelStreamInterval + 100*time.Millisecond) // sender now blocked in notify
	start := time.Now()
	for range 100 {
		s.write("x")
	}
	s.write("")
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Fatalf("writes waited for the notifier: %s", took)
	}
	close(release)
	s.close()
}
