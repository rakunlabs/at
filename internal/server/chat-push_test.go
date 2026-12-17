package server

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func chatPushSubscribe(t *testing.T, s *Server, token, endpoint string, kinds []string) {
	t.Helper()
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	body, _ := json.Marshal(map[string]any{
		"subscription": map[string]any{"endpoint": endpoint, "keys": map[string]string{
			"p256dh": base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		}},
		"kinds": kinds, "preview": true,
	})
	r := httptest.NewRequest(http.MethodPost, "/at/api/v1/channels/push/devices", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-AT-Workspace-ID", service.DefaultWorkspaceID)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.server.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("subscribe: %d %s", w.Code, w.Body)
	}
}

// TestChatPushNotifications: a background run that stops at a question and
// one that answers notify their person's device, linking to the
// conversation; nothing is sent while a visible page shows it.
func TestChatPushNotifications(t *testing.T) {
	p := &chatRunProvider{responses: []*service.LLMResponse{
		{ToolCalls: []service.ToolCall{{ID: "q1", Name: "question", Arguments: map[string]any{"question": "Which zone?", "options": []any{map[string]any{"label": "UTC"}}}}}, FinishReason: "tool_calls"},
		{Content: "It is noon.", FinishReason: "stop", Finished: true},
		{Content: "Watched answer.", FinishReason: "stop", Finished: true},
	}}
	s, tokens, c := chatRunFixture(t, p)
	if _, ok := s.store.(service.ChannelPushStorer); !ok {
		t.Skip("push needs the postgres store")
	}
	var capture pushCapture
	capture.install(t, s)
	const dev = "https://push.example.com/chat"
	chatPushSubscribe(t, s, tokens[0], dev, []string{service.ChatPushWaiting, service.ChatPushAnswer})

	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-push-stream-0001"}); !strings.Contains(w.Body.String(), `"waiting":true`) {
		t.Fatalf("run did not wait: %s", w.Body)
	}
	got := capture.wait(t, dev, 1)
	if got[0].Kind != service.ChatPushWaiting || got[0].Title != "A question is waiting for you" || got[0].URL != "/chats/"+c.ID || got[0].Body != "Run: Which zone?" {
		t.Fatalf("waiting notice: %+v", got[0])
	}

	// The person answers; the next run's answer notifies again.
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"tool","data":{"content":"UTC","tool_call_id":"q1"}}]}`); w.Code != 201 {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-push-stream-0002"}); !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("second run: %s", w.Body)
	}
	got = capture.wait(t, dev, 2)
	if got[1].Kind != service.ChatPushAnswer || got[1].Title != "Chat answered" || got[1].Body != "Run: It is noon." {
		t.Fatalf("answer notice: %+v", got[1])
	}

	// A visible page shows the conversation: no notice.
	r := httptest.NewRequest(http.MethodGet, "/at/api/v1/chats/activity?watching="+c.ID, nil)
	r.Header.Set("Authorization", "Bearer "+tokens[0])
	r.Header.Set("X-AT-Workspace-ID", service.DefaultWorkspaceID)
	aw := httptest.NewRecorder()
	s.server.ServeHTTP(aw, r)
	if aw.Code != http.StatusOK {
		t.Fatalf("activity: %d %s", aw.Code, aw.Body)
	}
	if w := playgroundRequest(s, tokens[0], "POST", "/"+c.ID+"/messages", `{"messages":[{"role":"user","data":{"content":"again"}}]}`); w.Code != 201 {
		t.Fatalf("append: %d %s", w.Code, w.Body)
	}
	if w := chatRunRequest(s, tokens[0], "POST", "/"+c.ID+"/run", `{}`, map[string]string{"X-AT-Stream-ID": "chat-push-stream-0003"}); !strings.Contains(w.Body.String(), "Watched answer.") {
		t.Fatalf("third run: %s", w.Body)
	}
	time.Sleep(300 * time.Millisecond)
	if n := capture.count(dev); n != 2 {
		t.Fatalf("notice sent while watching: %d", n)
	}
}

func TestChatWatchRegistryExpires(t *testing.T) {
	var r chatWatchRegistry
	key := chatPresenceKey{owner: "u", workspace: "w", conversation: "c"}
	now := time.Now()
	r.note(key, now)
	if !r.watching(key, now.Add(chatWatchTTL/2)) {
		t.Fatal("fresh watch not seen")
	}
	if r.watching(key, now.Add(chatWatchTTL+time.Second)) {
		t.Fatal("stale watch still counts")
	}
	if r.watching(chatPresenceKey{owner: "u", workspace: "w", conversation: "other"}, now) {
		t.Fatal("other conversation counted")
	}
}
