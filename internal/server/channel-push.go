package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/webpush"
)

const (
	// channelPushPreviewChars bounds the message text in a notification.
	channelPushPreviewChars = 180
	// channelPushTimeout bounds one delivery.
	channelPushTimeout = 15 * time.Second
	// channelPushConcurrency is the number of delivery workers per replica.
	channelPushConcurrency = 8
)

// channelPushHTTP posts to push services. Push endpoints are chosen by the
// browser, not by AT, so private and loopback addresses are refused at
// connect time (redirects and DNS answers included), as for remote images.
var channelPushHTTP = &http.Client{
	Timeout: channelPushTimeout,
	Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           publicOnlyDialer(),
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// channelPushNotice is the payload the service worker shows. Without
// preview it carries who and where, never the text.
type channelPushNotice struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// Tag groups notifications of one conversation on the device.
	Tag string `json:"tag"`
	// URL is the hash route the notification opens.
	URL         string `json:"url"`
	WorkspaceID string `json:"workspace_id"`
	Kind        string `json:"kind"`
}

type channelPushJob struct {
	workspaceID string
	channelID   string
	kind        string
	users       []string
	notice      channelPushNotice
	preview     string
	urgency     string
	// chat marks a Chats notice: no channel, delivered to users[0] while
	// they still reach the workspace and background runs are enabled.
	chat bool
}

// channelPusher delivers channel notifications in the background through a
// bounded queue and a fixed set of workers, so a burst of messages cannot
// start unbounded goroutines. Delivery is best effort: a full queue drops
// the notice, and a failed push never fails the message that caused it.
type channelPusher struct {
	jobs chan channelPushJob
	// send replaces the network call (tests).
	send func(ctx context.Context, keys webpush.Keys, sub webpush.Subscription, payload []byte, opts webpush.Options) (webpush.Result, error)
}

// channelPushQueue bounds notices waiting for a worker.
const channelPushQueue = 256

func newChannelPusher() *channelPusher {
	return &channelPusher{
		jobs: make(chan channelPushJob, channelPushQueue),
		send: func(ctx context.Context, keys webpush.Keys, sub webpush.Subscription, payload []byte, opts webpush.Options) (webpush.Result, error) {
			return webpush.Send(ctx, channelPushHTTP, keys, sub, payload, opts)
		},
	}
}

// startChannelPush runs the delivery workers until ctx ends. The workers
// serve the pusher present at start; it is never read from the field again.
func (s *Server) startChannelPush(ctx context.Context) {
	pusher := s.channelPush
	if pusher == nil {
		return
	}
	for range channelPushConcurrency {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case job := <-pusher.jobs:
					s.deliverChannelPushWith(ctx, pusher, job)
				}
			}
		}()
	}
}

func clipPreview(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= channelPushPreviewChars {
		return text
	}
	return string([]rune(text)[:channelPushPreviewChars]) + "…"
}

// pushSubject identifies the sender to push services (RFC 8292 §2.1).
func (s *Server) pushSubject() string {
	if ext := s.activeSystemSettings().ExternalURL; strings.HasPrefix(ext, "https://") {
		return ext
	}
	return "mailto:noreply@" + pushSubjectHost(s.activeSystemSettings().ExternalURL)
}

func pushSubjectHost(ext string) string {
	if u, err := url.Parse(ext); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "localhost"
}

// queueChannelPush hands one notice to the delivery workers. Recipients are
// resolved at delivery, so callers pass only who should be told and why.
func (s *Server) queueChannelPush(job channelPushJob) {
	if s.channelPush == nil || len(job.users) == 0 {
		return
	}
	select {
	case s.channelPush.jobs <- job:
	default:
		slog.Warn("push: queue full, notice dropped", "kind", job.kind, "channel_id", job.channelID)
	}
}

// deliverChannelPushWith sends one notice to every matching device in turn.
func (s *Server) deliverChannelPushWith(ctx context.Context, pusher *channelPusher, job channelPushJob) {
	store, ok := s.store.(service.ChannelPushStorer)
	if !ok {
		return
	}
	feature := service.FeatureChannels
	if job.chat {
		feature = service.FeatureChatBackgroundRuns
	}
	if on, err := s.isFeatureEnabled(ctx, feature); err != nil || !on {
		return
	}
	var targets []service.ChannelPushTarget
	var err error
	if job.chat {
		targets, err = store.ChatPushTargets(ctx, job.workspaceID, job.kind, job.users[0])
	} else {
		targets, err = store.ChannelPushTargets(ctx, job.workspaceID, job.channelID, job.kind, job.users)
	}
	if err != nil {
		slog.Warn("push: targets", "error", err)
		return
	}
	if len(targets) == 0 {
		return
	}
	private, public, err := store.WebPushKeys(ctx)
	if err != nil {
		slog.Warn("channel push: keys", "error", err)
		return
	}
	keys := webpush.Keys{Private: private, Public: public}
	for _, target := range targets {
		if ctx.Err() != nil {
			return
		}
		notice := job.notice
		if target.Preview && job.preview != "" {
			notice.Body = job.preview
		}
		payload, err := json.Marshal(notice)
		if err != nil {
			continue
		}
		sendCtx, done := context.WithTimeout(ctx, channelPushTimeout)
		res, err := pusher.send(sendCtx, keys, webpush.Subscription{Endpoint: target.Endpoint, P256dh: target.P256dh, Auth: target.Auth}, payload, webpush.Options{
			Subject: s.pushSubject(), TTL: 24 * time.Hour, Urgency: job.urgency, Topic: pushTopic(notice.Tag),
		})
		done()
		if err != nil {
			slog.Debug("channel push: deliver", "subscription", target.ID, "status", res.Status, "error", err)
			// A shutdown is not the device's failure.
			if ctx.Err() != nil {
				return
			}
		}
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		if recErr := store.RecordChannelPushResult(recordCtx, target.ID, err == nil, res.Gone); recErr != nil {
			slog.Warn("channel push: record", "error", recErr)
		}
		cancel()
	}
}

// pushTopic maps a tag onto the Topic header alphabet (base64url, ≤32).
func pushTopic(tag string) string {
	var b strings.Builder
	for _, r := range tag {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 32 {
		out = out[len(out)-32:]
	}
	return out
}

func channelPlace(ch *service.Channel) string {
	if ch.Kind == service.ChannelDM {
		return "Direct message"
	}
	return "#" + ch.Name
}

func channelMessageRoute(ch *service.Channel, msg *service.ChannelMessage) string {
	route := "/channels/" + ch.ID
	if msg.ThreadRootID != "" {
		route += "?thread=" + url.QueryEscape(msg.ThreadRootID)
	}
	return route
}

// notifyChannelMessage tells people about a posted message: mentioned
// members, and in a direct message every other person. The author is never
// told about their own message.
func (s *Server) notifyChannelMessage(ctx context.Context, ch *service.Channel, msg *service.ChannelMessage) {
	if ch == nil || msg == nil || msg.Status != service.ChannelMessagePosted {
		return
	}
	// An automated post is news to the person it was posted for.
	self := func(id string) bool {
		return msg.Via == nil && msg.AuthorKind == service.ChannelMemberUser && msg.AuthorID == id
	}
	var mentioned, dm []string
	for _, m := range msg.Mentions {
		if m.Kind == service.ChannelMemberUser && !self(m.ID) {
			mentioned = append(mentioned, m.ID)
		}
	}
	if ch.Kind == service.ChannelDM {
		for _, m := range ch.Members {
			if m.Kind == service.ChannelMemberUser && !self(m.ID) && !slices.Contains(mentioned, m.ID) {
				dm = append(dm, m.ID)
			}
		}
	}
	// People who asked to hear about every message here; the store keeps
	// only those. An answer already tells the person who asked.
	var all []string
	if ch.Kind != service.ChannelDM {
		for _, m := range ch.Members {
			if m.Kind == service.ChannelMemberUser && !self(m.ID) && m.ID != msg.RunByUserID && !slices.Contains(mentioned, m.ID) {
				all = append(all, m.ID)
			}
		}
	}
	if len(mentioned) == 0 && len(dm) == 0 && len(all) == 0 {
		return
	}
	author := s.channelNames(ctx, []service.ChannelRef{{Kind: msg.AuthorKind, ID: msg.AuthorID}})[service.ChannelRef{Kind: msg.AuthorKind, ID: msg.AuthorID}]
	if msg.Via != nil {
		author = msg.Via.Name + " (" + author + ")"
	}
	preview := clipPreview(msg.Content)
	if preview == "" && len(msg.Attachments) > 0 {
		preview = "Shared " + msg.Attachments[0].Name
		if len(msg.Attachments) > 1 {
			preview += fmt.Sprintf(" and %d more", len(msg.Attachments)-1)
		}
	}
	base := channelPushNotice{Tag: "channel-" + ch.ID, URL: channelMessageRoute(ch, msg), WorkspaceID: ch.WorkspaceID}
	if len(mentioned) > 0 {
		n := base
		n.Kind, n.Title, n.Body = service.ChannelPushMention, author+" mentioned you", channelPlace(ch)
		s.queueChannelPush(channelPushJob{workspaceID: ch.WorkspaceID, channelID: ch.ID, kind: service.ChannelPushMention, users: mentioned, notice: n, preview: preview, urgency: "high"})
	}
	if len(all) > 0 {
		n := base
		n.Kind, n.Title, n.Body = service.ChannelPushMessage, author, "New message in "+channelPlace(ch)
		s.queueChannelPush(channelPushJob{workspaceID: ch.WorkspaceID, channelID: ch.ID, kind: service.ChannelPushMessage, users: all, notice: n, preview: preview, urgency: "normal"})
	}
	if len(dm) > 0 {
		n := base
		n.Kind, n.Title, n.Body = service.ChannelPushDM, author, "New direct message"
		s.queueChannelPush(channelPushJob{workspaceID: ch.WorkspaceID, channelID: ch.ID, kind: service.ChannelPushDM, users: dm, notice: n, preview: preview, urgency: "high"})
	}
}

// notifyChannelAnswer tells people about an agent's finished answer: the
// usual mention and direct-message notices, plus "answered" for the person
// the run acted for when nothing else already told them.
func (s *Server) notifyChannelAnswer(ctx context.Context, ch *service.Channel, answer *service.ChannelMessage) {
	if ch == nil || answer == nil || answer.Status != service.ChannelMessagePosted {
		return
	}
	s.notifyChannelMessage(ctx, ch, answer)
	if answer.RunByUserID == "" || ch.Kind == service.ChannelDM {
		return
	}
	for _, m := range answer.Mentions {
		if m.Kind == service.ChannelMemberUser && m.ID == answer.RunByUserID {
			return
		}
	}
	ref := service.ChannelRef{Kind: service.ChannelMemberAgent, ID: answer.AuthorID}
	n := channelPushNotice{
		Kind: service.ChannelPushAnswer, Title: s.channelNames(ctx, []service.ChannelRef{ref})[ref] + " answered", Body: channelPlace(ch),
		Tag: "channel-" + ch.ID, URL: channelMessageRoute(ch, answer), WorkspaceID: ch.WorkspaceID,
	}
	s.queueChannelPush(channelPushJob{workspaceID: ch.WorkspaceID, channelID: ch.ID, kind: service.ChannelPushAnswer, users: []string{answer.RunByUserID}, notice: n, preview: clipPreview(answer.Content), urgency: "normal"})
}

// notifyChannelApproval asks the person a run acts for to decide.
func (s *Server) notifyChannelApproval(ctx context.Context, ch *service.Channel, msg *service.ChannelMessage, approval *service.ChannelApproval) {
	if ch == nil || msg == nil || approval == nil {
		return
	}
	agent := s.channelNames(ctx, []service.ChannelRef{{Kind: service.ChannelMemberAgent, ID: approval.AgentID}})[service.ChannelRef{Kind: service.ChannelMemberAgent, ID: approval.AgentID}]
	n := channelPushNotice{
		Kind: service.ChannelPushApproval, Title: agent + " needs your approval", Body: "Wants to run " + approval.ToolName + " in " + channelPlace(ch),
		Tag: "approval-" + approval.ID, URL: channelMessageRoute(ch, msg), WorkspaceID: ch.WorkspaceID,
	}
	s.queueChannelPush(channelPushJob{workspaceID: ch.WorkspaceID, channelID: ch.ID, kind: service.ChannelPushApproval, users: []string{approval.RunByUserID}, notice: n, urgency: "high"})
}

// ─── Device API ───

func (s *Server) channelPushStore(w http.ResponseWriter) service.ChannelPushStorer {
	store, ok := s.store.(service.ChannelPushStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "push notifications unavailable")
		return nil
	}
	return store
}

// ChannelPushKeyAPI handles GET /api/v1/channels/push/key: the VAPID public
// key the browser subscribes with.
func (s *Server) ChannelPushKeyAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelPushStore(w)
	if store == nil {
		return
	}
	if _, ok := service.AccessPrincipalFromContext(r.Context()); !ok {
		nativeError(w, http.StatusForbidden, "sign in to receive notifications")
		return
	}
	_, public, err := store.WebPushKeys(r.Context())
	if err != nil {
		slog.Error("channel push: keys", "error", err)
		nativeError(w, http.StatusInternalServerError, "push keys unavailable")
		return
	}
	httpResponseJSON(w, map[string]any{"public_key": public, "kinds": service.ChannelPushKinds}, http.StatusOK)
}

// ChannelPushDevicesAPI handles GET /api/v1/channels/push/devices.
func (s *Server) ChannelPushDevicesAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelPushStore(w)
	if store == nil {
		return
	}
	list, err := store.ListChannelPushDevices(r.Context())
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"devices": list}, http.StatusOK)
}

type saveChannelPushRequest struct {
	Subscription struct {
		Endpoint string `json:"endpoint"`
		// ExpirationTime is part of PushSubscription.toJSON() (usually null).
		// It is accepted because unknown fields are refused, and not stored:
		// an expired subscription answers 404/410 and is removed then.
		ExpirationTime *float64 `json:"expirationTime"`
		Keys           struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	} `json:"subscription"`
	Label   string   `json:"label"`
	Kinds   []string `json:"kinds"`
	Preview *bool    `json:"preview"`
}

// SaveChannelPushDeviceAPI handles POST /api/v1/channels/push/devices with
// the browser's PushSubscription.toJSON().
func (s *Server) SaveChannelPushDeviceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelPushStore(w)
	if store == nil {
		return
	}
	var req saveChannelPushRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	preview := true
	if req.Preview != nil {
		preview = *req.Preview
	}
	dev, err := store.SaveChannelPushDevice(r.Context(), req.Subscription.Endpoint, req.Subscription.Keys.P256dh, req.Subscription.Keys.Auth, req.Label, req.Kinds, preview)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, dev, http.StatusOK)
}

type updateChannelPushRequest struct {
	Kinds   []string `json:"kinds"`
	Preview bool     `json:"preview"`
}

// UpdateChannelPushDeviceAPI handles PATCH /api/v1/channels/push/devices/{id}.
func (s *Server) UpdateChannelPushDeviceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelPushStore(w)
	if store == nil {
		return
	}
	var req updateChannelPushRequest
	if !decodeNativeBody(w, r, &req) {
		return
	}
	dev, err := store.UpdateChannelPushDevice(r.Context(), r.PathValue("id"), req.Kinds, req.Preview)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, dev, http.StatusOK)
}

// DeleteChannelPushDeviceAPI handles DELETE /api/v1/channels/push/devices/{id}.
func (s *Server) DeleteChannelPushDeviceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelPushStore(w)
	if store == nil {
		return
	}
	if err := store.DeleteChannelPushDevice(r.Context(), r.PathValue("id")); err != nil {
		channelError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// UnsubscribeChannelPushAPI handles POST /api/v1/channels/push/unsubscribe
// ({endpoint}): the browser turning notifications off for itself.
func (s *Server) UnsubscribeChannelPushAPI(w http.ResponseWriter, r *http.Request) {
	store := s.channelPushStore(w)
	if store == nil {
		return
	}
	var req struct {
		Endpoint string `json:"endpoint"`
	}
	if !decodeNativeBody(w, r, &req) {
		return
	}
	if err := store.DeleteChannelPushDeviceByEndpoint(r.Context(), req.Endpoint); err != nil {
		channelError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
