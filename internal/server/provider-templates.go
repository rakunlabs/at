package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/rakunlabs/at/internal/service"
)

type providerTemplateList struct {
	Templates []service.ProviderTemplate `json:"templates"`
}

func (s *Server) providerTemplateStore(w http.ResponseWriter) (service.ProviderTemplateStorer, bool) {
	store, ok := s.store.(service.ProviderTemplateStorer)
	if !ok || s.store == nil {
		httpResponse(w, "store not configured", http.StatusServiceUnavailable)
		return nil, false
	}

	return store, true
}

func providerTemplateError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrProviderTemplateNameConflict):
		httpResponse(w, err.Error(), http.StatusConflict)
	case errors.Is(err, sql.ErrNoRows):
		httpResponse(w, "provider template not found", http.StatusNotFound)
	case workspaceBusinessError(w, err):
	default:
		slog.Error("provider template operation failed", "error", err)
		httpResponse(w, "provider template storage unavailable", http.StatusInternalServerError)
	}
}

func decodeProviderTemplate(w http.ResponseWriter, r *http.Request) (service.ProviderTemplate, bool) {
	var req service.ProviderTemplate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return req, false
	}
	// Linked providers receive these values verbatim, so they pass the same
	// checks as the provider editor.
	if msg := validateProviderTemplateModels(req.Config); msg != "" {
		httpResponse(w, msg, http.StatusBadRequest)
		return req, false
	}
	normalized, err := service.NormalizeProviderTemplate(req)
	if err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return req, false
	}

	return normalized, true
}

// refreshTemplateLinkedProviders reloads the Default-workspace providers a
// template write rewrote into the live gateway registry. Other workspaces and
// personal providers resolve through the execution cache, which notices the
// changed configuration on its own.
func (s *Server) refreshTemplateLinkedProviders(links []service.ProviderTemplateLink) {
	if s.store == nil {
		return
	}
	// A fresh context: the caller's principal may select another workspace,
	// and the registry only ever holds the Default workspace's providers.
	legacy := service.WithLegacyWorkspaceAccess(context.Background())
	for _, link := range links {
		if link.WorkspaceID != service.DefaultWorkspaceID || link.OwnerUserID != "" {
			continue
		}
		record, err := s.store.GetProvider(legacy, link.Key)
		if err != nil || record == nil {
			slog.Warn("provider template: cannot read linked provider", "key", link.Key, "error", err)
			continue
		}
		if err := s.reloadWorkspaceProvider(legacy, link.Key, record.Config); err != nil {
			slog.Warn("provider template: linked provider failed to hot-reload", "key", link.Key, "error", err)
		}
	}
}

// ListProviderTemplatesAPI handles GET /api/v1/provider-templates: the
// selected workspace's templates plus the installation-wide ones.
func (s *Server) ListProviderTemplatesAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.providerTemplateStore(w)
	if !ok {
		return
	}
	items, err := store.ListProviderTemplates(r.Context())
	if err != nil {
		providerTemplateError(w, err)
		return
	}
	httpResponseJSON(w, providerTemplateList{Templates: items}, http.StatusOK)
}

// CreateProviderTemplateAPI handles POST /api/v1/provider-templates.
func (s *Server) CreateProviderTemplateAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.providerTemplateStore(w)
	if !ok {
		return
	}
	req, ok := decodeProviderTemplate(w, r)
	if !ok {
		return
	}
	created, err := store.CreateProviderTemplate(r.Context(), req)
	if err != nil {
		providerTemplateError(w, err)
		return
	}
	httpResponseJSON(w, created, http.StatusCreated)
}

// UpdateProviderTemplateAPI handles PUT /api/v1/provider-templates/{id}.
func (s *Server) UpdateProviderTemplateAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.providerTemplateStore(w)
	if !ok {
		return
	}
	req, ok := decodeProviderTemplate(w, r)
	if !ok {
		return
	}
	updated, err := store.UpdateProviderTemplate(r.Context(), r.PathValue("id"), req)
	if err != nil {
		providerTemplateError(w, err)
		return
	}
	if updated == nil {
		httpResponse(w, "provider template not found", http.StatusNotFound)
		return
	}
	s.refreshTemplateLinkedProviders(updated.Updated)
	httpResponseJSON(w, updated, http.StatusOK)
}

// DeleteProviderTemplateAPI handles DELETE /api/v1/provider-templates/{id}.
func (s *Server) DeleteProviderTemplateAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.providerTemplateStore(w)
	if !ok {
		return
	}
	links, err := store.DeleteProviderTemplate(r.Context(), r.PathValue("id"))
	if err != nil {
		providerTemplateError(w, err)
		return
	}
	s.refreshTemplateLinkedProviders(links)
	w.WriteHeader(http.StatusNoContent)
}
