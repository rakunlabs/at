package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/gateway/wire"
	"github.com/rakunlabs/at/internal/service"
)

func mediaRows(kind, mime string, sizes ...int) []service.PlaygroundMessage {
	var rows []service.PlaygroundMessage
	for i, size := range sizes {
		rows = append(rows, service.PlaygroundMessage{ID: fmt.Sprint("m", i), Role: "user", Data: map[string]any{"content": []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": kind, "mime_type": mime, "attachment": true, "media_id": fmt.Sprint("id", i), "name": fmt.Sprint("f", i), "bytes": float64(size)},
		}}})
	}
	return rows
}

func TestChatMediaPlan(t *testing.T) {
	const mb = 1 << 20
	for _, tc := range []struct {
		name string
		rows []service.PlaygroundMessage
		want int // oldest attachments dropped
	}{
		{"below the trigger", mediaRows("image", "", 8*mb, 8*mb, 8*mb), 0},
		{"cut to the target", mediaRows("image", "", 8*mb, 8*mb, 8*mb, 8*mb), 3},
		{"the cut stays for the next images", mediaRows("image", "", 8*mb, 8*mb, 8*mb, 8*mb, 8*mb, 8*mb), 3},
		{"the newest always stays", mediaRows("image", "", 30*mb), 0},
		{"audio by count", mediaRows("file", "audio/mpeg", mb, mb, mb, mb, mb), 3},
		{"documents by total size", mediaRows("file", "application/pdf", 20*mb, 20*mb, 20*mb), 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sr := newStoredMessageResolver(nil, "u")
			sr.plan(tc.rows)
			if len(sr.dropped) != tc.want {
				t.Fatalf("dropped %v, want %d", sr.dropped, tc.want)
			}
			for i := range tc.want {
				msg, err := sr.message(t.Context(), tc.rows[i])
				if err != nil || !strings.Contains(string(msg.Content), "no longer visible to you") {
					t.Fatalf("message %d: %s %v", i, msg.Content, err)
				}
			}
		})
	}
}

func imageMessages(n int) []wire.OpenAIMessage {
	var out []wire.OpenAIMessage
	for i := range n {
		out = append(out, wire.OpenAIMessage{Role: "user", Content: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":"n%d"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]`, i))})
	}
	return out
}

func TestRecoverChatMedia(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		left int // -1: not recovered
	}{
		{"stated maximum", errors.New("400 too many images: 10 > 8"), 7},
		{"no number halves", errors.New("too_many_images"), 4},
		{"request too large", &service.UpstreamError{StatusCode: http.StatusRequestEntityTooLarge, Message: "nope"}, 4},
		{"another kind", errors.New("too many videos: at most 1 video"), -1},
		{"one image's size", errors.New("image exceeds 5 MB maximum"), -1},
		{"rate limit", errors.New("too many requests"), -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := imageMessages(10)
			s := &Server{}
			got, ok := s.recoverChatMedia("c|m", messages, tc.err)
			if ok != (tc.left >= 0) {
				t.Fatalf("recovered = %v", ok)
			}
			if !ok {
				return
			}
			if left := len(wireMedia(got)); left != tc.left || len(wireMedia(messages)) != 10 {
				t.Fatalf("%d images left, want %d", left, tc.left)
			}
			if again, _ := boundWireMedia(imageMessages(10), s.chatMedia.get("c|m")); len(wireMedia(again)) != tc.left {
				t.Fatal("the limit was not remembered")
			}
		})
	}
	if _, ok := (&Server{}).recoverChatMedia("", imageMessages(1), errors.New("request_too_large")); ok {
		t.Fatal("the only image was removed")
	}
}

// fewImagesProvider refuses requests with more than two images.
type fewImagesProvider struct{ calls []int }

func (p *fewImagesProvider) Chat(_ context.Context, _ string, messages []service.Message, _ []service.Tool, _ *service.ChatOptions) (*service.LLMResponse, error) {
	raw, _ := json.Marshal(messages)
	n := strings.Count(string(raw), "iVBORw0KGgo=")
	p.calls = append(p.calls, n)
	if n > 2 {
		return nil, &service.UpstreamError{StatusCode: 400, Message: "too many images: at most 2 images"}
	}
	return &service.LLMResponse{Content: "seen", FinishReason: "stop", Finished: true}, nil
}

func (p *fewImagesProvider) Proxy(http.ResponseWriter, *http.Request, string) error { return nil }

func TestChatCompletionRetriesWithFewerAttachments(t *testing.T) {
	p := &fewImagesProvider{}
	s, tokens, c := chatRunFixture(t, &chatRunProvider{})
	s.providerMu.Lock()
	info := s.providers["runprov"]
	info.provider = p
	s.providers["runprov"] = info
	s.providerMu.Unlock()
	body, _ := json.Marshal(map[string]any{"model": "runprov/model", "stream": true, "at_conversation_id": c.ID, "messages": imageMessages(5)})
	send := func() string {
		r := httptest.NewRequest("POST", "/at/api/v1/chats/completions", strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer "+tokens[0])
		r.Header.Set("X-AT-Workspace-ID", service.DefaultWorkspaceID)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.server.ServeHTTP(w, r)
		return w.Body.String()
	}
	if out := send(); !strings.Contains(out, "seen") || strings.Contains(out, "too many") {
		t.Fatalf("calls %v: %s", p.calls, out)
	}
	first := len(p.calls)
	if out := send(); !strings.Contains(out, "seen") || len(p.calls) != first+1 {
		t.Fatalf("the learned limit was not used: %v %s", p.calls, out)
	}
}
