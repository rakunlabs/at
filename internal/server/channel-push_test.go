package server

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/webpush"
)

type pushCapture struct {
	mu   sync.Mutex
	sent map[string][]channelPushNotice // endpoint -> notices
}

func (c *pushCapture) install(t *testing.T, s *Server) {
	c.sent = map[string][]channelPushNotice{}
	s.channelPush = newChannelPusher()
	s.channelPush.send = func(ctx context.Context, keys webpush.Keys, sub webpush.Subscription, payload []byte, _ webpush.Options) (webpush.Result, error) {
		// A cancelled context here would mean a real send was cut short.
		if ctx.Err() != nil {
			return webpush.Result{}, ctx.Err()
		}
		var n channelPushNotice
		_ = json.Unmarshal(payload, &n)
		c.mu.Lock()
		c.sent[sub.Endpoint] = append(c.sent[sub.Endpoint], n)
		c.mu.Unlock()
		return webpush.Result{Status: http.StatusCreated}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.startChannelPush(ctx)
}

func (c *pushCapture) wait(t *testing.T, endpoint string, n int) []channelPushNotice {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		got := append([]channelPushNotice(nil), c.sent[endpoint]...)
		c.mu.Unlock()
		if len(got) >= n {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	t.Fatalf("%s: want %d notices, got %+v", endpoint, n, c.sent)
	return nil
}

func (c *pushCapture) count(endpoint string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent[endpoint])
}

func subscribePush(t *testing.T, ctx context.Context, s *Server, endpoint string, kinds []string, preview bool) {
	t.Helper()
	key, _ := ecdh.P256().GenerateKey(rand.Reader)
	// The shape of PushSubscription.toJSON(), expirationTime included.
	body := map[string]any{
		"subscription": map[string]any{"endpoint": endpoint, "expirationTime": nil, "keys": map[string]string{
			"p256dh": base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
			"auth":   base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
		}},
		"kinds": kinds, "preview": preview,
	}
	if w := channelRequest(t, ctx, s.SaveChannelPushDeviceAPI, http.MethodPost, "/", body, nil); w.Code != http.StatusOK {
		t.Fatalf("subscribe: %d %s", w.Code, w.Body.String())
	}
}

// TestChannelPushNotifications: a mention, an agent's answer and an
// approval card reach the right person's devices; the author is never told
// about their own message, and preview off keeps the text out.
func TestChannelPushNotifications(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic, "writer")
	var capture pushCapture
	capture.install(t, sc.f.s)
	member, _, err := sc.f.store.ResolveWorkspaceAccess(t.Context(), sc.f.workspace, sc.f.member, "")
	if err != nil {
		t.Fatal(err)
	}
	memberCtx := service.WithAccessPrincipal(t.Context(), member)
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: sc.f.member}}); err != nil {
		t.Fatal(err)
	}
	if w := channelRequest(t, sc.browser, sc.f.s.ChannelPushKeyAPI, http.MethodGet, "/", nil, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "public_key") {
		t.Fatalf("key: %d %s", w.Code, w.Body.String())
	}
	const adminDev, memberDev = "https://push.example.com/admin", "https://push.example.com/member"
	subscribePush(t, sc.browser, sc.f.s, adminDev, nil, true)
	subscribePush(t, memberCtx, sc.f.s, memberDev, nil, false)

	// The admin mentions the member: only the member is told, without text.
	w := channelRequest(t, sc.browser, sc.f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{
		"content": "@member please review the secret plan", "mentions": []map[string]string{{"kind": "user", "id": sc.f.member}, {"kind": "user", "id": member.UserID}},
	}, map[string]string{"id": sc.ch.ID})
	if w.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", w.Code, w.Body.String())
	}
	got := capture.wait(t, memberDev, 1)
	if got[0].Kind != service.ChannelPushMention || !strings.HasSuffix(got[0].Title, "mentioned you") || got[0].Body != "#team" || strings.Contains(got[0].Body, "secret") || got[0].URL != "/channels/"+sc.ch.ID {
		t.Fatalf("mention notice: %+v", got[0])
	}

	// The admin asks the agent; its answer notifies the admin with preview.
	sc.llm.scripts["ROLE=writer"] = []*service.LLMResponse{{Content: "Draft is ready.", Finished: true}}
	_, runs := sc.post(t, "@writer draft it", "", "writer")
	waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
	answer := capture.wait(t, adminDev, 1)
	if answer[0].Kind != service.ChannelPushAnswer || answer[0].Title != "writer answered" || answer[0].Body != "Draft is ready." || !strings.Contains(answer[0].URL, "?thread=") {
		t.Fatalf("answer notice: %+v", answer[0])
	}
	time.Sleep(200 * time.Millisecond)
	if n := capture.count(memberDev); n != 1 {
		t.Fatalf("member got notices for someone else's run: %d", n)
	}

	// Turning a kind off on the device stops it.
	list := channelRequest(t, memberCtx, sc.f.s.ChannelPushDevicesAPI, http.MethodGet, "/", nil, nil)
	var devices struct {
		Devices []service.ChannelPushDevice `json:"devices"`
	}
	_ = json.Unmarshal(list.Body.Bytes(), &devices)
	if len(devices.Devices) != 1 || devices.Devices[0].Host != "push.example.com" || strings.Contains(list.Body.String(), "p256dh") {
		t.Fatalf("devices: %s", list.Body.String())
	}
	if w := channelRequest(t, memberCtx, sc.f.s.UpdateChannelPushDeviceAPI, http.MethodPatch, "/", map[string]any{"kinds": []string{"dm"}, "preview": false}, map[string]string{"id": devices.Devices[0].ID}); w.Code != http.StatusOK {
		t.Fatalf("update: %d", w.Code)
	}
	if w := channelRequest(t, sc.browser, sc.f.s.UpdateChannelPushDeviceAPI, http.MethodPatch, "/", map[string]any{"kinds": []string{}}, map[string]string{"id": devices.Devices[0].ID}); w.Code != http.StatusNotFound {
		t.Fatalf("admin edited member's device: %d", w.Code)
	}
	channelRequest(t, sc.browser, sc.f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{
		"content": "@member again", "mentions": []map[string]string{{"kind": "user", "id": sc.f.member}},
	}, map[string]string{"id": sc.ch.ID})
	time.Sleep(300 * time.Millisecond)
	if n := capture.count(memberDev); n != 1 {
		t.Fatalf("disabled kind delivered: %d", n)
	}
}

// TestChannelPushApprovalNotice: an approval card notifies only the person
// the run acts for.
func TestChannelPushApprovalNotice(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPublic)
	var capture pushCapture
	capture.install(t, sc.f.s)
	agent, err := sc.f.store.CreateAgent(sc.f.ctx, service.Agent{Name: "ops", Config: service.AgentConfig{
		Provider: "test", Model: "test", SystemPrompt: "ROLE=ops",
		BuiltinTools: []string{"task_list"}, ConfirmationRequiredTools: []string{"task_list"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	sc.agents["ops"] = agent
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: agent.ID}}); err != nil {
		t.Fatal(err)
	}
	hubCtx, stop := context.WithCancel(t.Context())
	defer stop()
	sc.f.s.channelHub.start(hubCtx, sc.f.store)
	const dev = "https://push.example.com/approver"
	subscribePush(t, sc.browser, sc.f.s, dev, []string{"approval"}, true)
	sc.llm.scripts["ROLE=ops"] = []*service.LLMResponse{{ToolCalls: []service.ToolCall{{ID: "c1", Name: "task_list", Arguments: map[string]any{}}}}, {Content: "done", Finished: true}}
	_, runs := sc.post(t, "@ops list", "", "ops")
	got := capture.wait(t, dev, 1)
	if got[0].Kind != service.ChannelPushApproval || got[0].Title != "ops needs your approval" || !strings.Contains(got[0].Body, "task_list") {
		t.Fatalf("approval notice: %+v", got[0])
	}
	// Let the run finish so the test does not leave it waiting.
	msg, _ := sc.f.store.GetChannelMessage(sc.browser, sc.ch.ID, runs[0].ID)
	if msg.Approval == nil {
		t.Fatal("no card")
	}
	channelRequest(t, sc.browser, sc.f.s.DecideChannelApprovalAPI, http.MethodPost, "/", map[string]any{"approve": false}, map[string]string{"id": msg.Approval.ID})
	waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, runs[0].ID)
}

// TestChannelPushRefusesPrivateEndpoints: the endpoint is chosen by the
// browser, so the delivery client must not reach private addresses.
func TestChannelPushRefusesPrivateEndpoints(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusCreated) }))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, nil)
	if _, err := channelPushHTTP.Do(req); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("loopback push endpoint reached: %v", err)
	}
}
