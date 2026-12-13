package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// Replay is replica-local and bounded. Unknown IDs are never relaunched: an
// outage/restart may lose replay, but cannot repeat an agent's tool effects.
const chatStreamMaxBytes = 8 << 20
const chatStreamTTL = 10 * time.Minute

// replayStreamCeiling is how long one replay stream may run; 0 is no limit.
// A browser completion is one model call (with its tools) and keeps 30
// minutes. A background run answers a whole turn and may be meant to work
// through the night: it has no time limit and ends when the model answers,
// on Stop, at its step budget (when one is set), on lost ownership or at
// server shutdown.
func replayStreamCeiling(kind replayKind) time.Duration {
	if kind == replayChatRun {
		return 0
	}
	return 30 * time.Minute
}

var errReplayTruncated = errors.New("live replay limit reached; the run continues and saves its results")

// replayTruncatedEvent is the last event a full durable-run replay carries.
// The reserve below keeps room for it. Readers stop following and reload.
var replayTruncatedEvent = []byte("data: {\"type\":\"truncated\"}\n\n")

type chatStreamRegistry struct {
	mu      sync.Mutex
	streams map[string]*chatStream
}

type chatStream struct {
	mu                        sync.Mutex
	header                    http.Header
	status                    int
	data                      []byte
	notify                    chan struct{}
	done                      bool
	expires                   time.Time
	expireTimer               *time.Timer
	owner, workspace, session string
	kind                      replayKind
	truncated                 bool
	cancel                    context.CancelFunc
}

// replayKind separates the transports sharing this registry. A stream ID is
// client-chosen, so each replay endpoint admits only its own kind.
type replayKind int

const (
	replayChat replayKind = iota
	replayChatRun
)

func (stream *chatStream) Header() http.Header { return stream.header }
func (stream *chatStream) signal()             { close(stream.notify); stream.notify = make(chan struct{}) }
func (stream *chatStream) WriteHeader(status int) {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.status == 0 {
		stream.status = status
		stream.signal()
	}
}
func (stream *chatStream) Write(p []byte) (int, error) {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.status == 0 {
		stream.status = http.StatusOK
	}
	if stream.truncated {
		return 0, errReplayTruncated
	}
	if len(stream.data)+len(p) > chatStreamMaxBytes-len(replayTruncatedEvent) {
		// A durable run writes its results to storage as it goes, so a full
		// replay buffer only ends the live view; the run keeps going and the
		// page reloads saved history. A one-shot stream has no other record.
		if stream.kind == replayChatRun {
			stream.truncated = true
			stream.data = append(stream.data, replayTruncatedEvent...)
			stream.signal()
			return 0, errReplayTruncated
		}
		stream.cancel()
		return 0, fmt.Errorf("stream replay exceeded 8 MiB; check saved history")
	}
	stream.data = append(stream.data, p...)
	stream.signal()
	return len(p), nil
}
func (stream *chatStream) Flush() {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.status == 0 {
		stream.status = http.StatusOK
	}
	stream.signal()
}

func (s *Server) startChatStream(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc) {
	s.startReplayStream(w, r, handler, replayChat)
}

func (s *Server) startReplayStream(w http.ResponseWriter, r *http.Request, handler http.HandlerFunc, kind replayKind) {
	principal, ok := service.AccessPrincipalFromContext(r.Context())
	id := r.Header.Get("X-AT-Stream-ID")
	if !ok || principal.UserID == "" {
		nativeError(w, http.StatusForbidden, "stream requires an account")
		return
	}
	if len(id) < 16 || len(id) > 128 || strings.ContainsAny(id, "/\\ \t\r\n") {
		nativeError(w, http.StatusBadRequest, "invalid stream id")
		return
	}
	// Take ownership of the body before the request handler returns. Admission
	// and the original execution identity survive detachment, not HTTP deadlines.
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<20+1))
	if err != nil {
		nativeError(w, http.StatusBadRequest, "cannot read stream request")
		return
	}
	if len(body) > 16<<20 {
		nativeError(w, http.StatusRequestEntityTooLarge, "stream request exceeds 16 MiB")
		return
	}
	stream, status, message := s.launchReplayStream(r.Context(), principal.UserID, principal.WorkspaceID, id, r.PathValue("id"), kind, func(ctx context.Context, w http.ResponseWriter) {
		request := r.Clone(ctx)
		request.Header.Del("X-AT-Stream-ID")
		request.Body = io.NopCloser(bytes.NewReader(body))
		handler(w, request)
	})
	if stream == nil {
		nativeError(w, status, message)
		return
	}
	s.replayChatStream(w, r, stream, 0)
}

// launchReplayStream registers a replay stream and runs it detached: bound to
// server shutdown and replayStreamCeiling, not to the caller. A refusal
// returns a nil stream with the HTTP status and message to report.
func (s *Server) launchReplayStream(parent context.Context, owner, workspace, id, session string, kind replayKind, run func(ctx context.Context, w http.ResponseWriter)) (*chatStream, int, string) {
	s.chatStreams.mu.Lock()
	if s.chatStreams.streams == nil {
		s.chatStreams.streams = make(map[string]*chatStream)
	}
	now := time.Now()
	for key, stream := range s.chatStreams.streams {
		stream.mu.Lock()
		expired := stream.done && now.After(stream.expires)
		if expired && stream.expireTimer != nil {
			stream.expireTimer.Stop()
		}
		stream.mu.Unlock()
		if expired {
			delete(s.chatStreams.streams, key)
		}
	}
	if _, exists := s.chatStreams.streams[id]; exists {
		s.chatStreams.mu.Unlock()
		return nil, http.StatusConflict, "stream already started; reconnect with GET"
	}
	if len(s.chatStreams.streams) >= 32 {
		// Prefer eviction of the oldest completed replay over refusing the
		// next tool-loop completion. Active execution is never evicted/restarted.
		oldestID := ""
		var oldest time.Time
		for key, retained := range s.chatStreams.streams {
			retained.mu.Lock()
			if retained.done && (oldestID == "" || retained.expires.Before(oldest)) {
				oldestID, oldest = key, retained.expires
			}
			retained.mu.Unlock()
		}
		if oldestID == "" {
			s.chatStreams.mu.Unlock()
			return nil, http.StatusServiceUnavailable, "stream replay capacity reached; retry later"
		}
		evicted := s.chatStreams.streams[oldestID]
		evicted.mu.Lock()
		if evicted.expireTimer != nil {
			evicted.expireTimer.Stop()
		}
		evicted.mu.Unlock()
		delete(s.chatStreams.streams, oldestID)
	}
	if session != "" {
		for _, active := range s.chatStreams.streams {
			active.mu.Lock()
			busy := !active.done && active.kind == kind && active.session == session && active.workspace == workspace
			active.mu.Unlock()
			if busy {
				s.chatStreams.mu.Unlock()
				return nil, http.StatusConflict, "session already has an active turn"
			}
		}
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if ceiling := replayStreamCeiling(kind); ceiling > 0 {
		ctx, cancel = context.WithTimeout(context.WithoutCancel(parent), ceiling)
	} else {
		ctx, cancel = context.WithCancel(context.WithoutCancel(parent))
	}
	stopShutdown := func() bool { return false }
	if s.ctx != nil {
		stopShutdown = context.AfterFunc(s.ctx, cancel)
	}
	stream := &chatStream{header: make(http.Header), notify: make(chan struct{}), owner: owner, workspace: workspace, session: session, cancel: cancel,
		kind: kind}
	s.chatStreams.streams[id] = stream
	s.chatStreams.mu.Unlock()
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("chat stream handler panicked", "panic", recovered)
				_, _ = stream.Write([]byte("event: error\ndata: {\"error\":\"Stream execution failed; check saved history\"}\n\n"))
			}
			cancel()
			stopShutdown()
			stream.mu.Lock()
			if stream.status == http.StatusOK && strings.HasPrefix(stream.header.Get("Content-Type"), "text/event-stream") {
				stream.data = append(stream.data, []byte(": at-stream-complete\n\n")...)
			}
			stream.done = true
			stream.expires = time.Now().Add(chatStreamTTL)
			stream.expireTimer = time.AfterFunc(chatStreamTTL, func() {
				s.chatStreams.mu.Lock()
				defer s.chatStreams.mu.Unlock()
				if s.chatStreams.streams[id] == stream {
					delete(s.chatStreams.streams, id)
				}
			})
			stream.signal()
			stream.mu.Unlock()
		}()
		run(ctx, stream)
	}()
	return stream, 0, ""
}

func (s *Server) ChatStreamAPI(w http.ResponseWriter, r *http.Request) {
	p, ok := service.AccessPrincipalFromContext(r.Context())
	s.chatStreams.mu.Lock()
	stream := s.chatStreams.streams[r.PathValue("stream")]
	s.chatStreams.mu.Unlock()
	if !ok || stream == nil || stream.kind != replayChat || stream.owner != p.UserID || stream.workspace != p.WorkspaceID || stream.session != r.PathValue("id") {
		nativeError(w, http.StatusNotFound, "stream replay unavailable on this server; check saved history, do not resend automatically")
		return
	}
	stream.mu.Lock()
	expired := stream.done && time.Now().After(stream.expires)
	stream.mu.Unlock()
	if expired {
		nativeError(w, http.StatusGone, "stream replay expired; check saved history")
		return
	}
	if stream.session != "" {
		if existing, status, msg := s.chatSessionForRequest(r, stream.session); existing == nil {
			httpResponse(w, msg, status)
			return
		}
	}
	if r.Method == http.MethodDelete {
		stream.cancel()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	offset, err := strconv.Atoi(r.URL.Query().Get("offset"))
	if err != nil || offset < 0 {
		nativeError(w, http.StatusBadRequest, "invalid stream offset")
		return
	}
	s.replayChatStream(w, r, stream, offset)
}

func (s *Server) replayChatStream(w http.ResponseWriter, r *http.Request, stream *chatStream, offset int) {
	committed := false
	for {
		stream.mu.Lock()
		if offset > len(stream.data) {
			stream.mu.Unlock()
			nativeError(w, http.StatusConflict, "stream offset exceeds recorded output")
			return
		}
		status, done, changed := stream.status, stream.done, stream.notify
		if status == 0 && !done {
			stream.mu.Unlock()
			select {
			case <-r.Context().Done():
				return
			case <-changed:
				continue
			}
		}
		if !committed {
			for key, values := range stream.header {
				w.Header()[key] = append([]string(nil), values...)
			}
			w.Header().Set("X-AT-Stream-Replay", "1")
			w.Header().Set("X-AT-Stream-Complete", strconv.FormatBool(done))
			if done {
				w.Header().Set("X-AT-Stream-Length", strconv.Itoa(len(stream.data)))
			}
			w.Header().Set("Cache-Control", "no-store")
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			committed = true
		}
		data := append([]byte(nil), stream.data[offset:]...)
		stream.mu.Unlock()
		if len(data) > 0 {
			if _, err := w.Write(data); err != nil {
				return
			}
			offset += len(data)
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if done {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-changed:
		}
	}
}
