package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rakunlabs/at/internal/devmachine"
	"github.com/rakunlabs/at/internal/service"
)

// Several Developer Spaces per account, and spaces on the account's own
// computers. The single-space routes (/developer-space/*) keep working: they
// take the space from the X-AT-Developer-Space header or ?space=, and use the
// default space when neither is given.

// ListDeveloperSpacesAPI handles GET /api/v1/developer-spaces.
func (s *Server) ListDeveloperSpacesAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	spaces, err := store.ListDeveloperSpaces(r.Context())
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	out := make([]any, 0, len(spaces))
	for i := range spaces {
		out = append(out, s.developerSpaceResponse(&spaces[i]))
	}
	httpResponseJSON(w, map[string]any{"spaces": out}, http.StatusOK)
}

// CreateDeveloperSpaceAPI handles POST /api/v1/developer-spaces.
func (s *Server) CreateDeveloperSpaceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	var req struct {
		Name        string                       `json:"name"`
		Kind        string                       `json:"kind"`
		MachineID   string                       `json:"machine_id"`
		RootPath    string                       `json:"root_path"`
		Image       string                       `json:"image"`
		CPULimit    string                       `json:"cpu_limit"`
		MemoryLimit string                       `json:"memory_limit"`
		Config      service.DeveloperSpaceConfig `json:"config"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Kind == service.DeveloperSpaceKindMachine && s.developerMachines == nil {
		httpResponse(w, "computers are not available on this server", http.StatusServiceUnavailable)
		return
	}
	root, err := service.CleanDeveloperPath(req.RootPath)
	if err != nil {
		httpResponse(w, "root_path: "+err.Error(), http.StatusBadRequest)
		return
	}
	space, err := store.CreateDeveloperSpace(r.Context(), service.DeveloperSpace{
		Name: req.Name, Kind: req.Kind, MachineID: req.MachineID, RootPath: root,
		Image: req.Image, CPULimit: req.CPULimit, MemoryLimit: req.MemoryLimit, Config: req.Config,
	})
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	httpResponseJSON(w, s.developerSpaceResponse(space), http.StatusCreated)
}

// UpdateDeveloperSpaceMetaAPI handles PATCH /api/v1/developer-spaces/{id}:
// rename, or make the space the default.
func (s *Server) UpdateDeveloperSpaceMetaAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	var req struct {
		Name    string `json:"name"`
		Default bool   `json:"default"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	space, err := store.RenameDeveloperSpace(r.Context(), r.PathValue("id"), req.Name, req.Default)
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	httpResponseJSON(w, s.developerSpaceResponse(space), http.StatusOK)
}

// DeleteDeveloperSpaceAPI handles DELETE /api/v1/developer-spaces/{id}?confirm=true.
func (s *Server) DeleteDeveloperSpaceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	if r.URL.Query().Get("confirm") != "true" {
		httpResponse(w, "deleting a space removes it (and a container space's files); pass ?confirm=true", http.StatusBadRequest)
		return
	}
	space, err := store.GetDeveloperSpace(r.Context(), r.PathValue("id"))
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	s.deleteDeveloperSpace(w, r, store, space)
}

// developerToolSpaceInfo describes the space Chats works in, so the page can
// explain a stopped space or an offline computer.
func (s *Server) developerToolSpaceInfo(ctx context.Context, space *service.DeveloperSpace) map[string]any {
	info := map[string]any{
		"id": space.ID, "name": space.Name, "kind": space.Kind,
		"status": space.Status, "execution_suspended": space.ExecutionSuspended,
	}
	if space.IsMachine() {
		info["online"] = s.developerMachines != nil && s.developerMachines.Online(space.MachineID)
	}
	return info
}

// ─── Computers ───

func (s *Server) developerMachineStore(w http.ResponseWriter) service.DeveloperMachineStorer {
	if s.developerMachines == nil {
		httpResponse(w, "computers are not available on this server", http.StatusServiceUnavailable)
		return nil
	}
	store, ok := s.store.(service.DeveloperMachineStorer)
	if !ok || s.store == nil {
		httpResponse(w, "computers are not available on this server", http.StatusServiceUnavailable)
		return nil
	}
	return store
}

func developerMachineError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrDeveloperMachineNotFound):
		httpResponse(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, service.ErrDeveloperMachineConflict):
		httpResponse(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrAccessDenied):
		httpResponse(w, "access denied", http.StatusForbidden)
	default:
		httpResponse(w, err.Error(), http.StatusBadRequest)
	}
}

func (s *Server) developerMachineResponse(m *service.DeveloperMachine) *service.DeveloperMachine {
	m.Online = s.developerMachines != nil && s.developerMachines.Online(m.ID)
	return m
}

// newDeveloperSecret returns a random token and its stored hash.
func newDeveloperSecret(prefix string) (string, string) {
	var b [32]byte
	_, _ = rand.Read(b[:])
	token := prefix + base64.RawURLEncoding.EncodeToString(b[:])
	return token, hashDeveloperSecret(token)
}

func hashDeveloperSecret(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// developerMachinePairing is what the page shows after "Add computer": the
// one-time token and ready-to-paste commands.
func (s *Server) developerMachinePairing(r *http.Request, m *service.DeveloperMachine, token string) map[string]any {
	server := s.publicBaseURL(r)
	return map[string]any{
		"machine":    s.developerMachineResponse(m),
		"token":      token,
		"server":     server,
		"expires_at": m.PairingExpiresAt,
		"command":    fmt.Sprintf("at machine connect --server %s --token %s", server, token),
	}
}

// ListDeveloperMachinesAPI handles GET /api/v1/developer-machines.
func (s *Server) ListDeveloperMachinesAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerMachineStore(w)
	if store == nil {
		return
	}
	machines, err := store.ListDeveloperMachines(r.Context())
	if err != nil {
		developerMachineError(w, err)
		return
	}
	for i := range machines {
		s.developerMachineResponse(&machines[i])
	}
	httpResponseJSON(w, map[string]any{"machines": machines}, http.StatusOK)
}

// CreateDeveloperMachineAPI handles POST /api/v1/developer-machines: a new
// computer with a one-time pairing token.
func (s *Server) CreateDeveloperMachineAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerMachineStore(w)
	if store == nil {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	token, hash := newDeveloperSecret("atpair_")
	m, err := store.CreateDeveloperMachine(r.Context(), req.Name, hash, time.Now().Add(service.DeveloperMachinePairingTTL))
	if err != nil {
		developerMachineError(w, err)
		return
	}
	httpResponseJSON(w, s.developerMachinePairing(r, m, token), http.StatusCreated)
}

// PairDeveloperMachineAgainAPI handles POST /api/v1/developer-machines/{id}/pairing:
// a fresh token, e.g. after reinstalling the computer.
func (s *Server) PairDeveloperMachineAgainAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerMachineStore(w)
	if store == nil {
		return
	}
	token, hash := newDeveloperSecret("atpair_")
	m, err := store.RenewDeveloperMachinePairing(r.Context(), r.PathValue("id"), hash, time.Now().Add(service.DeveloperMachinePairingTTL))
	if err != nil {
		developerMachineError(w, err)
		return
	}
	httpResponseJSON(w, s.developerMachinePairing(r, m, token), http.StatusOK)
}

// UpdateDeveloperMachineAPI handles PATCH /api/v1/developer-machines/{id} (rename).
func (s *Server) UpdateDeveloperMachineAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerMachineStore(w)
	if store == nil {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	m, err := store.RenameDeveloperMachine(r.Context(), r.PathValue("id"), req.Name)
	if err != nil {
		developerMachineError(w, err)
		return
	}
	httpResponseJSON(w, s.developerMachineResponse(m), http.StatusOK)
}

// DeleteDeveloperMachineAPI handles DELETE /api/v1/developer-machines/{id}:
// the credential stops working and the live connection is closed at once.
func (s *Server) DeleteDeveloperMachineAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerMachineStore(w)
	if store == nil {
		return
	}
	id := r.PathValue("id")
	if err := store.DeleteDeveloperMachine(r.Context(), id); err != nil {
		developerMachineError(w, err)
		return
	}
	s.developerMachines.Disconnect(id)
	httpResponseJSON(w, map[string]any{"deleted": id}, http.StatusOK)
}

// ─── Agent endpoints (no session: the token is the proof) ───

// PairDeveloperMachineAPI handles POST /gateway/v1/developer-machines/pair:
// `at machine connect --token` trades the one-time pairing token for the
// computer's credential.
func (s *Server) PairDeveloperMachineAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.DeveloperMachineStorer)
	if !ok || s.store == nil || s.developerMachines == nil {
		httpResponse(w, "computers are not available on this server", http.StatusServiceUnavailable)
		return
	}
	if enabled, _ := s.isFeatureEnabled(r.Context(), service.FeatureDeveloperSpaces); !enabled {
		httpResponse(w, "Developer Spaces are disabled", http.StatusNotFound)
		return
	}
	var req struct {
		Token string                       `json:"token"`
		Info  service.DeveloperMachineInfo `json:"info"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	credential, credentialHash := newDeveloperSecret("atmach_")
	m, err := store.PairDeveloperMachine(r.Context(), hashDeveloperSecret(req.Token), credentialHash, req.Info)
	if err != nil {
		if errors.Is(err, service.ErrDeveloperMachinePairingInvalid) {
			httpResponse(w, err.Error(), http.StatusUnauthorized)
			return
		}
		httpResponse(w, "pairing failed", http.StatusInternalServerError)
		return
	}
	// A credential replaced by pairing again ends the old agent's session.
	s.developerMachines.Disconnect(m.ID)
	httpResponseJSON(w, map[string]any{"machine_id": m.ID, "name": m.Name, "credential": credential}, http.StatusOK)
}

// DeveloperMachineConnectAPI handles GET /gateway/v1/developer-machines/connect:
// the agent's long-lived WebSocket. The first text message is its Hello.
func (s *Server) DeveloperMachineConnectAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.DeveloperMachineStorer)
	if !ok || s.store == nil || s.developerMachines == nil {
		httpResponse(w, "computers are not available on this server", http.StatusServiceUnavailable)
		return
	}
	if enabled, _ := s.isFeatureEnabled(r.Context(), service.FeatureDeveloperSpaces); !enabled {
		httpResponse(w, "Developer Spaces are disabled", http.StatusNotFound)
		return
	}
	token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !found || strings.TrimSpace(token) == "" {
		httpResponse(w, "computer credential required", http.StatusUnauthorized)
		return
	}
	m, err := store.AuthenticateDeveloperMachine(r.Context(), hashDeveloperSecret(token))
	if err != nil {
		httpResponse(w, "unknown computer credential", http.StatusUnauthorized)
		return
	}
	upgrader := websocket.Upgrader{ReadBufferSize: 32 << 10, WriteBufferSize: 32 << 10, CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" }}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(4 << 20)
	_ = ws.SetReadDeadline(time.Now().Add(30 * time.Second))
	kind, data, err := ws.ReadMessage()
	var hello devmachine.Hello
	if err != nil || kind != websocket.TextMessage || json.Unmarshal(data, &hello) != nil {
		_ = ws.Close()
		return
	}
	if hello.Protocol != devmachine.Protocol {
		_ = ws.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "unsupported agent version; update at"))
		_ = ws.Close()
		return
	}
	_ = ws.SetReadDeadline(time.Time{})
	info := service.DeveloperMachineInfo{OS: hello.OS, Arch: hello.Arch, Hostname: hello.Hostname, AgentVersion: hello.AgentVersion, DefaultRoot: hello.DefaultRoot}
	touch := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		_ = store.TouchDeveloperMachine(ctx, m.ID, info)
	}
	touch()
	// The connection outlives the HTTP request's own deadline handling.
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	stopTouch := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-stopTouch:
				return
			case <-ticker.C:
				touch()
			}
		}
	}()
	_ = s.developerMachines.Serve(ctx, m.ID, hello, devmachine.NewWSConn(ws))
	close(stopTouch)
	touch()
}

// developerSpaceLabel describes the context's space for the model's prompt:
// empty for a container space (the default wording fits), otherwise the
// computer it runs on. /workspace stays the path the tools use either way.
func (s *Server) developerSpaceLabel(ctx context.Context) string {
	store, ok := s.store.(service.DeveloperSpaceStorer)
	if !ok || s.store == nil {
		return ""
	}
	space, err := resolveDeveloperSpace(ctx, store)
	if err != nil || !space.IsMachine() {
		return ""
	}
	label := fmt.Sprintf("the user's own computer (Developer Space %q", space.Name)
	if mstore, ok := s.store.(service.DeveloperMachineStorer); ok {
		if m, err := mstore.GetDeveloperMachine(ctx, space.MachineID); err == nil {
			label += fmt.Sprintf(", computer %q, %s/%s", m.Name, m.OS, m.Arch)
		}
	}
	return label + "; /workspace is the space's folder there, and commands run directly on that computer as the user"
}
