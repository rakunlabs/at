package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestChatPresenceRegistryLeaseAndTakeover(t *testing.T) {
	var r chatPresenceRegistry
	key := chatPresenceKey{owner: "u", workspace: "w", conversation: "c"}
	now := time.Unix(1000, 0)

	if l, c := r.claim(key, "laptop", "Linux · Firefox", "", "", false, false, now); c != nil || l.ClientID != "laptop" {
		t.Fatalf("first claim: %+v %+v", l, c)
	}
	// The holder renews and publishes its draft.
	if l, c := r.claim(key, "laptop", "", "Hello wor", "running dev_bash", true, false, now.Add(time.Second)); c != nil || l.Draft != "Hello wor" || l.Device != "Linux · Firefox" {
		t.Fatalf("renew: %+v %+v", l, c)
	}
	// A second tab cannot take it without force, and cannot write.
	if _, c := r.claim(key, "phone", "Android", "", "", false, false, now.Add(2*time.Second)); c == nil || c.revoked || c.holder.ClientID != "laptop" || c.holder.Draft != "Hello wor" {
		t.Fatalf("second claim: %+v", c)
	}
	if _, ok := r.writeAllowed(key, "phone", now); ok {
		t.Fatal("watcher wrote while the lease was held")
	}
	if _, ok := r.writeAllowed(key, "", now); ok {
		t.Fatal("anonymous write while the lease was held")
	}
	if _, ok := r.writeAllowed(key, "laptop", now); !ok {
		t.Fatal("holder could not write")
	}

	// Take over: the phone holds it, the laptop is fenced.
	if l, c := r.claim(key, "phone", "Android", "", "", false, true, now.Add(3*time.Second)); c != nil || l.ClientID != "phone" || l.Draft != "" {
		t.Fatalf("takeover: %+v %+v", l, c)
	}
	if _, c := r.claim(key, "laptop", "", "late", "", true, false, now.Add(4*time.Second)); c == nil || !c.revoked {
		t.Fatalf("taken-over renew must be revoked: %+v", c)
	}
	if _, ok := r.writeAllowed(key, "laptop", now.Add(4*time.Second)); ok {
		t.Fatal("taken-over tab wrote")
	}
	// Even after the phone releases, the laptop stays fenced until it reloads.
	r.release(key, "phone", now.Add(5*time.Second))
	if _, ok := r.writeAllowed(key, "laptop", now.Add(6*time.Second)); ok {
		t.Fatal("fenced tab wrote after release")
	}
	if _, ok := r.writeAllowed(key, "phone", now.Add(6*time.Second)); !ok {
		t.Fatal("free conversation refused a write")
	}
	// A new turn from the fenced tab is a plain claim once it is free.
	if _, c := r.claim(key, "laptop", "", "", "", false, false, now.Add(7*time.Second)); c != nil {
		t.Fatalf("reclaim: %+v", c)
	}
	if _, ok := r.writeAllowed(key, "laptop", now.Add(7*time.Second)); !ok {
		t.Fatal("reclaimed tab still fenced")
	}
	r.release(key, "laptop", now.Add(8*time.Second))

	// Fences and leases expire; the entry is dropped.
	if _, ok := r.writeAllowed(key, "phone", now.Add(10*time.Minute)); !ok {
		t.Fatal("expired fence still refused")
	}
	if len(r.entries) != 0 {
		t.Fatalf("entries left: %d", len(r.entries))
	}
}

func TestChatPresenceRegistryLapsedLease(t *testing.T) {
	var r chatPresenceRegistry
	key := chatPresenceKey{owner: "u", conversation: "c"}
	now := time.Unix(1000, 0)
	r.claim(key, "a", "", "", "", false, false, now)
	later := now.Add(chatPresenceTTL + time.Second)
	if l := r.current(key, later); l != nil {
		t.Fatalf("lapsed lease still current: %+v", l)
	}
	// A tab that slept past the TTL keeps its turn when nobody else answers.
	if l, c := r.claim(key, "a", "", "", "", true, false, later); c != nil || l.ClientID != "a" {
		t.Fatalf("lapsed renew with nobody else: %+v %+v", l, c)
	}
	// Once another tab started meanwhile, it must stop — but it was not taken over.
	much := later.Add(chatPresenceTTL + time.Second)
	if _, c := r.claim(key, "b", "", "", "", false, false, much); c != nil {
		t.Fatalf("free claim: %+v", c)
	}
	if _, c := r.claim(key, "a", "", "", "", true, false, much); c == nil || c.revoked || c.holder.ClientID != "b" {
		t.Fatalf("lapsed renew after another tab: %+v", c)
	}
}

func TestChatPresenceTakenOverTabStaysStoppedAfterRelease(t *testing.T) {
	var r chatPresenceRegistry
	key := chatPresenceKey{owner: "u", conversation: "c"}
	now := time.Unix(1000, 0)
	r.claim(key, "laptop", "", "", "", false, false, now)
	r.claim(key, "phone", "", "", "", false, true, now)
	// The phone took over but has not started a turn: it lets go.
	r.release(key, "phone", now.Add(time.Second))
	// The laptop's running loop must still learn it was taken over.
	if _, c := r.claim(key, "laptop", "", "", "", true, false, now.Add(2*time.Second)); c == nil || !c.revoked {
		t.Fatalf("taken-over renew after release: %+v", c)
	}
}

func TestClampUTF8(t *testing.T) {
	if got := clampUTF8("ağaç", 3, false); got != "a" && got != "ağ" {
		t.Fatalf("head clamp broke a rune: %q", got)
	}
	if got := clampUTF8("ağaç", 3, true); got != "aç" && got != "ç" {
		t.Fatalf("tail clamp broke a rune: %q", got)
	}
}

func TestChatPresenceSweepDropsAbandonedLeases(t *testing.T) {
	var r chatPresenceRegistry
	now := time.Unix(1000, 0)
	for _, id := range []string{"a", "b", "c"} {
		r.claim(chatPresenceKey{owner: "u", conversation: id}, "tab", "", strings.Repeat("x", 1000), "", false, false, now)
	}
	// Nobody reads a, b or c again; a claim elsewhere later sweeps them.
	r.claim(chatPresenceKey{owner: "u", conversation: "d"}, "tab", "", "", "", false, false, now.Add(chatPresenceTTL+2*time.Minute))
	if len(r.entries) != 1 {
		t.Fatalf("abandoned leases kept: %d", len(r.entries))
	}
}

func TestChatPresenceAPIFencesTranscriptWrites(t *testing.T) {
	s, tokens, c := chatRunFixture(t, &chatRunProvider{})
	presence := func(method, body, query string) (int, map[string]any) {
		w := chatRunRequest(s, tokens[0], method, "/"+c.ID+"/presence"+query, body, nil)
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	appendAs := func(client string) int {
		header := map[string]string{}
		if client != "" {
			header[chatClientHeader] = client
		}
		return chatRunRequest(s, tokens[0], http.MethodPost, "/"+c.ID+"/messages", `{"messages":[{"role":"user","data":{"content":"hi"}}]}`, header).Code
	}

	if code, out := presence(http.MethodPut, `{"client_id":"laptop","device":"Laptop"}`, ""); code != 200 || out["you"] != true {
		t.Fatalf("claim: %d %v", code, out)
	}
	if code, _ := presence(http.MethodPut, `{"client_id":"laptop","draft":"Half an ans","status":"thinking","renew":true}`, ""); code != 200 {
		t.Fatalf("renew: %d", code)
	}
	// The watcher sees the live draft.
	if code, out := presence(http.MethodGet, "", "?client_id=phone"); code != 200 || out["you"] != false || out["holder"].(map[string]any)["draft"] != "Half an ans" {
		t.Fatalf("watch: %d %v", code, out)
	}
	if code := appendAs("phone"); code != http.StatusConflict {
		t.Fatalf("watcher append: %d", code)
	}
	if code := appendAs(""); code != http.StatusConflict {
		t.Fatalf("anonymous append: %d", code)
	}
	if code := appendAs("laptop"); code != http.StatusCreated {
		t.Fatalf("holder append: %d", code)
	}
	w := chatRunRequest(s, tokens[0], http.MethodPost, "/"+c.ID+"/run", `{}`, map[string]string{chatClientHeader: "phone"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Laptop") {
		t.Fatalf("watcher background run: %d %s", w.Code, w.Body)
	}
	if code, out := presence(http.MethodPut, `{"client_id":"phone"}`, ""); code != http.StatusConflict || out["revoked"] != false {
		t.Fatalf("claim without force: %d %v", code, out)
	}

	// Take over.
	if code, out := presence(http.MethodPut, `{"client_id":"phone","device":"Phone","force":true}`, ""); code != 200 || out["you"] != true {
		t.Fatalf("takeover: %d %v", code, out)
	}
	if code, out := presence(http.MethodPut, `{"client_id":"laptop","renew":true}`, ""); code != http.StatusConflict || out["revoked"] != true {
		t.Fatalf("old holder renew: %d %v", code, out)
	}
	if code := appendAs("laptop"); code != http.StatusConflict {
		t.Fatalf("taken-over append: %d", code)
	}
	if code := appendAs("phone"); code != http.StatusCreated {
		t.Fatalf("new holder append: %d", code)
	}
	if code, _ := presence(http.MethodDelete, "", "?client_id=phone"); code != http.StatusNoContent {
		t.Fatalf("release: %d", code)
	}
	if code, out := presence(http.MethodGet, "", ""); code != 200 || out["holder"] != nil {
		t.Fatalf("after release: %d %v", code, out)
	}
	if code := appendAs(""); code != http.StatusCreated {
		t.Fatalf("free append: %d", code)
	}

	// Another account cannot see or claim the conversation.
	w = chatRunRequest(s, tokens[1], http.MethodGet, "/"+c.ID+"/presence", "", nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("foreign presence: %d %s", w.Code, w.Body)
	}
}
