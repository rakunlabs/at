package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func (s *Server) temporaryAccessStore(w http.ResponseWriter) service.TemporaryAccessStorer {
	store, ok := s.store.(service.TemporaryAccessStorer)
	if !ok {
		nativeError(w, 503, "temporary access unavailable")
		return nil
	}
	return store
}

func (s *Server) ListTemporaryAccessAPI(w http.ResponseWriter, r *http.Request) {
	store := s.temporaryAccessStore(w)
	if store == nil {
		return
	}
	items, err := store.ListTemporaryAccess(r.Context(), r.URL.Query().Get("user_id"))
	if err != nil {
		workspaceError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"items": items}, 200)
}

func (s *Server) ListMyTemporaryAccessAPI(w http.ResponseWriter, r *http.Request) {
	store := s.temporaryAccessStore(w)
	if store == nil {
		return
	}
	items, err := store.ListMyTemporaryAccess(r.Context())
	if err != nil {
		workspaceError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"items": items}, 200)
}

// temporaryAccessExpiry takes either an absolute expires_at or a duration in
// seconds, so a client can say "one week" without trusting its own clock.
func temporaryAccessExpiry(expiresAt *time.Time, durationSeconds int64) (time.Time, bool) {
	switch {
	case expiresAt != nil && durationSeconds == 0:
		return *expiresAt, true
	// Bounded before conversion: a huge value would overflow time.Duration
	// and wrap into the allowed window.
	case expiresAt == nil && durationSeconds > 0 && durationSeconds <= int64(service.TemporaryAccessMaxDuration/time.Second):
		return time.Now().Add(time.Duration(durationSeconds) * time.Second), true
	}
	return time.Time{}, false
}

func (s *Server) GrantTemporaryAccessAPI(w http.ResponseWriter, r *http.Request) {
	store := s.temporaryAccessStore(w)
	if store == nil {
		return
	}
	var req struct {
		UserID          string     `json:"user_id"`
		Kind            string     `json:"kind"`
		Role            string     `json:"role"`
		PermissionID    string     `json:"permission_id"`
		Reason          string     `json:"reason"`
		ExpiresAt       *time.Time `json:"expires_at"`
		DurationSeconds int64      `json:"duration_seconds"`
	}
	if !decodeNativeBody(w, r, &req) {
		return
	}
	expires, ok := temporaryAccessExpiry(req.ExpiresAt, req.DurationSeconds)
	if !ok {
		nativeError(w, 400, "set either expires_at or duration_seconds")
		return
	}
	if !service.ValidTemporaryAccessExpiry(time.Now(), expires) {
		nativeError(w, 400, "temporary access must last between 5 minutes and 90 days")
		return
	}
	g, err := store.GrantTemporaryAccess(r.Context(), service.TemporaryAccessGrant{
		UserID: req.UserID, Kind: req.Kind, Role: req.Role, PermissionID: req.PermissionID, Reason: req.Reason, ExpiresAt: expires,
	})
	if err != nil {
		workspaceError(w, err)
		return
	}
	httpResponseJSON(w, g, 201)
}

func (s *Server) ExtendTemporaryAccessAPI(w http.ResponseWriter, r *http.Request) {
	store := s.temporaryAccessStore(w)
	if store == nil {
		return
	}
	var req struct {
		ExpiresAt       *time.Time `json:"expires_at"`
		DurationSeconds int64      `json:"duration_seconds"`
	}
	if !decodeNativeBody(w, r, &req) {
		return
	}
	expires, ok := temporaryAccessExpiry(req.ExpiresAt, req.DurationSeconds)
	if !ok {
		nativeError(w, 400, "set either expires_at or duration_seconds")
		return
	}
	if !service.ValidTemporaryAccessExpiry(time.Now(), expires) {
		nativeError(w, 400, "temporary access must last between 5 minutes and 90 days")
		return
	}
	g, err := store.ExtendTemporaryAccess(r.Context(), r.PathValue("id"), expires)
	if err != nil {
		workspaceError(w, err)
		return
	}
	httpResponseJSON(w, g, 200)
}

func (s *Server) RevokeTemporaryAccessAPI(w http.ResponseWriter, r *http.Request) {
	store := s.temporaryAccessStore(w)
	if store == nil {
		return
	}
	if err := store.RevokeTemporaryAccess(r.Context(), r.PathValue("id")); err != nil {
		workspaceError(w, err)
		return
	}
	w.WriteHeader(204)
}

// startTemporaryAccessJanitor removes expired grants every minute. Requests
// stop honouring a grant the moment it expires; the sweep is what bumps the
// membership version, so a run started under the grant stops within a minute.
func (s *Server) startTemporaryAccessJanitor(ctx context.Context) {
	store, ok := s.store.(service.TemporaryAccessStorer)
	if !ok {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if _, err := store.ExpireTemporaryAccess(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("temporary access janitor failed", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
