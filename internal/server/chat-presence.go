package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
)

// Chat presence: which browser tab is answering a conversation right now.
//
// A foreground turn runs in the browser that started it, so a second device
// that opens the same conversation must not start its own turn on top of it.
// The answering tab holds a short lease and renews it while the turn runs,
// publishing its live draft with each renewal; every other tab watches that
// draft, cannot write, and may take the lease over. A tab that lost the lease
// is fenced: its later writes to the transcript are refused, so the two
// devices never interleave rows.
//
// Background runs are serialised by the stored run receipt instead and do not
// use this. The registry is replica-local; behind several replicas a watcher
// on another replica simply sees no holder and falls back to saved history.

const (
	// chatPresenceTTL is how long a lease lives without renewal. The page
	// renews every two seconds while its turn runs, but browsers throttle
	// timers in hidden tabs to about once a minute, so the lease must outlive
	// that. A closed tab releases at once; a crashed one is taken over.
	chatPresenceTTL = 75 * time.Second
	// chatPresenceRevokedTTL is how long a taken-over tab stays fenced. It
	// notices on its next renewal, well within this.
	chatPresenceRevokedTTL = 5 * time.Minute
	chatPresenceDraftMax   = 32 << 10
	chatPresenceStatusMax  = 200
	chatPresenceDeviceMax  = 80
	chatPresenceClientMax  = 128
	// chatClientHeader names the tab on transcript writes.
	chatClientHeader = "X-AT-Chat-Client"
)

type chatPresenceKey struct{ owner, workspace, conversation string }

type chatPresenceLease struct {
	ClientID    string    `json:"client_id"`
	Device      string    `json:"device"`
	Since       time.Time `json:"since"`
	HeartbeatAt time.Time `json:"heartbeat_at"`
	Draft       string    `json:"draft"`
	Status      string    `json:"status"`
	expires     time.Time
}

type chatPresenceEntry struct {
	lease   *chatPresenceLease
	revoked map[string]time.Time
}

type chatPresenceRegistry struct {
	mu        sync.Mutex
	entries   map[chatPresenceKey]*chatPresenceEntry
	lastSweep time.Time
}

// chatPresenceConflict is the refusal a non-holder gets.
type chatPresenceConflict struct {
	holder  *chatPresenceLease
	revoked bool
}

func (r *chatPresenceRegistry) entry(key chatPresenceKey, now time.Time, create bool) *chatPresenceEntry {
	if r.entries == nil {
		if !create {
			return nil
		}
		r.entries = map[chatPresenceKey]*chatPresenceEntry{}
	}
	e := r.entries[key]
	if e != nil {
		if e.lease != nil && now.After(e.lease.expires) {
			e.lease = nil
		}
		for id, until := range e.revoked {
			if now.After(until) {
				delete(e.revoked, id)
			}
		}
		if e.lease == nil && len(e.revoked) == 0 && !create {
			delete(r.entries, key)
			return nil
		}
	}
	if e == nil && create {
		e = &chatPresenceEntry{revoked: map[string]time.Time{}}
		r.entries[key] = e
	}
	return e
}

// sweep drops lapsed leases and fences of conversations nobody asks about
// again (a crashed tab), so their drafts do not stay in memory. Runs at most
// once a minute, under r.mu.
func (r *chatPresenceRegistry) sweep(now time.Time) {
	if now.Sub(r.lastSweep) < time.Minute {
		return
	}
	r.lastSweep = now
	for key := range r.entries {
		r.entry(key, now, false)
	}
}

// claim takes or renews the lease. renew only succeeds for the current
// holder; force takes it from another tab and fences that tab. A fenced tab
// stays fenced for renewals and writes, but may start a new turn with a plain
// claim once the conversation is free: that is the person acting again, not
// the old loop writing blindly.
func (r *chatPresenceRegistry) claim(key chatPresenceKey, client, device, draft, status string, renew, force bool, now time.Time) (*chatPresenceLease, *chatPresenceConflict) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweep(now)
	e := r.entry(key, now, true)
	held := e.lease != nil && e.lease.ClientID == client
	_, fenced := e.revoked[client]
	switch {
	case held:
	case renew && fenced:
		// Another tab took this conversation: stop rather than write blindly.
		return nil, &chatPresenceConflict{holder: e.lease.copy(), revoked: true}
	case renew && e.lease != nil:
		// The lease lapsed and another tab started a turn meanwhile.
		return nil, &chatPresenceConflict{holder: e.lease.copy()}
	case e.lease != nil && !force:
		return nil, &chatPresenceConflict{holder: e.lease.copy()}
	default:
		// Free (or lapsed with nobody else answering), or taken by force.
		if e.lease != nil {
			e.revoked[e.lease.ClientID] = now.Add(chatPresenceRevokedTTL)
		}
		delete(e.revoked, client)
		e.lease = &chatPresenceLease{ClientID: client, Device: device, Since: now}
	}
	e.lease.HeartbeatAt = now
	e.lease.expires = now.Add(chatPresenceTTL)
	if device != "" {
		e.lease.Device = device
	}
	e.lease.Draft = draft
	e.lease.Status = status
	return e.lease.copy(), nil
}

// release drops the lease when client holds it.
func (r *chatPresenceRegistry) release(key chatPresenceKey, client string, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.entry(key, now, false); e != nil && e.lease != nil && e.lease.ClientID == client {
		e.lease = nil
		r.entry(key, now, false)
	}
}

func (r *chatPresenceRegistry) current(key chatPresenceKey, now time.Time) *chatPresenceLease {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.entry(key, now, false); e != nil {
		return e.lease.copy()
	}
	return nil
}

// writeAllowed reports whether a transcript write from client may proceed.
// An empty client (an older page, an API caller) is refused only while
// another tab holds the lease.
func (r *chatPresenceRegistry) writeAllowed(key chatPresenceKey, client string, now time.Time) (*chatPresenceLease, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entry(key, now, false)
	if e == nil {
		return nil, true
	}
	if client != "" {
		if until, ok := e.revoked[client]; ok && now.Before(until) {
			return e.lease.copy(), false
		}
	}
	if e.lease != nil && e.lease.ClientID != client {
		return e.lease.copy(), false
	}
	return nil, true
}

func (l *chatPresenceLease) copy() *chatPresenceLease {
	if l == nil {
		return nil
	}
	c := *l
	return &c
}

func clampUTF8(v string, max int, keepTail bool) string {
	if len(v) <= max {
		return v
	}
	if keepTail {
		v = v[len(v)-max:]
		for len(v) > 0 && !utf8.RuneStart(v[0]) {
			v = v[1:]
		}
		return v
	}
	v = v[:max]
	for len(v) > 0 && !utf8.ValidString(v) {
		v = v[:len(v)-1]
	}
	return v
}

func (s *Server) chatPresenceKey(r *http.Request, owner string) chatPresenceKey {
	principal, _ := service.AccessPrincipalFromContext(r.Context())
	return chatPresenceKey{owner: owner, workspace: principal.WorkspaceID, conversation: r.PathValue("id")}
}

// chatPresenceGuard refuses a transcript write while another tab answers the
// conversation. It writes the response and returns false when refused.
func (s *Server) chatPresenceGuard(w http.ResponseWriter, r *http.Request, owner string) bool {
	client := r.Header.Get(chatClientHeader)
	holder, ok := s.chatPresence.writeAllowed(s.chatPresenceKey(r, owner), client, time.Now())
	if ok {
		return true
	}
	device := "another device"
	if holder != nil && holder.Device != "" {
		device = holder.Device
	}
	if holder == nil {
		nativeError(w, http.StatusConflict, "this page was taken over by another device; reload the conversation")
		return false
	}
	nativeError(w, http.StatusConflict, "a turn is running on "+device+"; watch it there or take over")
	return false
}

func chatPresenceView(l *chatPresenceLease, client string) map[string]any {
	if l == nil {
		return map[string]any{"holder": nil, "you": false}
	}
	return map[string]any{"holder": l, "you": client != "" && l.ClientID == client}
}

// ChatPresenceAPI handles GET/PUT/DELETE
// /api/v1/chats/conversations/{id}/presence.
func (s *Server) ChatPresenceAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.playgroundAccess(w, r)
	if store == nil {
		return
	}
	id := r.PathValue("id")
	if _, err := store.GetPlaygroundConversation(r.Context(), owner, id); err != nil {
		playgroundError(w, err)
		return
	}
	key := s.chatPresenceKey(r, owner)
	now := time.Now()
	switch r.Method {
	case http.MethodGet:
		httpResponseJSON(w, chatPresenceView(s.chatPresence.current(key, now), r.URL.Query().Get("client_id")), http.StatusOK)
	case http.MethodPut:
		var body struct {
			ClientID string `json:"client_id"`
			Device   string `json:"device"`
			Draft    string `json:"draft"`
			Status   string `json:"status"`
			Renew    bool   `json:"renew"`
			Force    bool   `json:"force"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&body); err != nil {
			nativeError(w, http.StatusBadRequest, "invalid presence request")
			return
		}
		body.ClientID = strings.TrimSpace(body.ClientID)
		if body.ClientID == "" || len(body.ClientID) > chatPresenceClientMax {
			nativeError(w, http.StatusBadRequest, "client_id is required (at most 128 bytes)")
			return
		}
		lease, conflict := s.chatPresence.claim(key, body.ClientID,
			clampUTF8(strings.TrimSpace(body.Device), chatPresenceDeviceMax, false),
			clampUTF8(body.Draft, chatPresenceDraftMax, true),
			clampUTF8(body.Status, chatPresenceStatusMax, false),
			body.Renew, body.Force, now)
		if conflict != nil {
			out := chatPresenceView(conflict.holder, body.ClientID)
			out["revoked"] = conflict.revoked
			out["message"] = "another device is answering this conversation"
			if conflict.revoked {
				out["message"] = "this page was taken over by another device"
			}
			httpResponseJSON(w, out, http.StatusConflict)
			return
		}
		httpResponseJSON(w, chatPresenceView(lease, body.ClientID), http.StatusOK)
	case http.MethodDelete:
		client := r.URL.Query().Get("client_id")
		if client == "" || len(client) > chatPresenceClientMax {
			nativeError(w, http.StatusBadRequest, "client_id is required")
			return
		}
		s.chatPresence.release(key, client, now)
		w.WriteHeader(http.StatusNoContent)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
