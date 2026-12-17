package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
)

func developerContainerScope(space *service.DeveloperSpace) string {
	return "developer:" + space.WorkspaceID + ":" + space.OwnerUserID + ":" + space.ID
}

func developerContainerConfig(space *service.DeveloperSpace, home developerHome, runtime container.RuntimeCapabilities) container.Config {
	image := strings.TrimSpace(space.Image)
	if image == "" {
		image = service.DefaultDeveloperImage
	}
	cpu := strings.TrimSpace(space.CPULimit)
	switch {
	case cpu == "":
		cpu = "2"
	case service.IsDeveloperHostLimit(cpu):
		cpu = "" // no --cpus: the host's cores
	}
	memory := strings.TrimSpace(space.MemoryLimit)
	switch {
	case memory == "":
		memory = "4g"
	case service.IsDeveloperHostLimit(memory):
		memory = "" // no --memory: the host's memory
	}
	diskLimit := space.DiskLimitBytes
	if diskLimit <= 0 {
		diskLimit = 20 << 30
	}
	cfg := container.Config{
		Enabled: true, Image: image, CPU: cpu, Memory: memory,
		Network: true, PersistentVolume: true, PreferRootless: true, KeepAlive: true, RetainWhenIdle: true, DiskLimitBytes: diskLimit, PidsLimit: 256,
		CapAdd: container.PackageManagerCapabilities,
	}
	if home.Enabled {
		cfg.HomeScope, cfg.HomePath = developerHomeScope(space.OwnerUserID), home.path()
	}
	if space.Config.Isolation == service.DeveloperIsolationMicroVM || space.Config.Isolation == service.DeveloperIsolationSysbox {
		// Never fall back to a container when the runtime is missing: the
		// owner chose that boundary, and Docker inside depends on it. A
		// placeholder runtime makes Create fail with the reason instead.
		if space.Config.Isolation == service.DeveloperIsolationSysbox {
			cfg.Runtime = runtime.SysboxRuntime
			if cfg.Runtime == "" {
				cfg.Runtime = container.MissingSysboxRuntime
			}
		} else {
			cfg.Runtime = runtime.MicroVMRuntime
			if cfg.Runtime == "" {
				cfg.Runtime = container.MissingVMRuntime
			}
		}
		cfg.DockerInside = space.Config.DockerInside
		if cfg.DockerInside {
			// dockerd and the containers it starts need far more processes.
			cfg.PidsLimit = 4096
		}
	}
	return cfg
}

func developerCommandFailure(operation, stderr string, err error) error {
	detail := strings.TrimSpace(stderr)
	if err != nil && detail != "" {
		return fmt.Errorf("%s: %s: %w", operation, detail, err)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if detail != "" {
		return fmt.Errorf("%s: %w", operation, errors.New(detail))
	}
	return fmt.Errorf("%s failed", operation)
}

func developerRemoteHost(remote string) string {
	if strings.HasPrefix(remote, "git@") {
		host, _, _ := strings.Cut(strings.TrimPrefix(remote, "git@"), ":")
		return host
	}
	parsed, err := url.Parse(remote)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func developerRemoteAllowed(ctx context.Context, remote string) error {
	host := developerRemoteHost(remote)
	if host == "" || strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return errors.New("repository remote host is not allowed")
	}
	addresses, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve repository remote host: %w", err)
	}
	for _, address := range addresses {
		if address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.IsLinkLocalMulticast() || address.IsUnspecified() {
			return errors.New("repository remote resolves to a private or local address")
		}
	}
	return nil
}

// developerRuntimeHandle is everything one request needs to act inside the
// caller's space container.
type developerRuntimeHandle struct {
	store service.DeveloperSpaceStorer
	space *service.DeveloperSpace
	cfg   container.Config
	scope string
	// manager runs the space: the server's sandbox manager for a container
	// space, the computer's manager for a machine space.
	manager *container.Manager
	// machineOS is the computer's OS for a machine space ("" otherwise).
	machineOS string
}

// developerSpaceKey carries the space a request or a Chats turn works in.
// Empty means the caller's default space.
type developerSpaceKey struct{}

func contextWithDeveloperSpace(ctx context.Context, id string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, developerSpaceKey{}, id)
}

func developerSpaceFromContext(ctx context.Context) string {
	id, _ := ctx.Value(developerSpaceKey{}).(string)
	return id
}

// developerSpaceSetKey carries the other spaces a conversation attached next
// to its primary one. The model reaches them with the dev_* tools' space
// argument; the primary space stays in developerSpaceKey.
type developerSpaceSetKey struct{}

func contextWithDeveloperSpaceSet(ctx context.Context, ids []string) context.Context {
	var clean []string
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return ctx
	}
	return context.WithValue(ctx, developerSpaceSetKey{}, clean)
}

func developerSpaceSetFromContext(ctx context.Context) []string {
	ids, _ := ctx.Value(developerSpaceSetKey{}).([]string)
	return ids
}

// developerAttachedSpaces returns the caller's spaces the conversation may
// use, the primary one first, plus that primary space.
func (s *Server) developerAttachedSpaces(ctx context.Context) ([]service.DeveloperSpace, *service.DeveloperSpace, error) {
	store, ok := s.store.(service.DeveloperSpaceStorer)
	if !ok || s.store == nil {
		return nil, nil, &developerRuntimeError{status: http.StatusServiceUnavailable, message: "developer spaces unavailable"}
	}
	spaces, err := store.ListDeveloperSpaces(ctx)
	if err != nil {
		return nil, nil, err
	}
	primaryID := developerSpaceFromContext(ctx)
	allowed := map[string]bool{}
	for _, id := range developerSpaceSetFromContext(ctx) {
		allowed[id] = true
	}
	var primary *service.DeveloperSpace
	var others []service.DeveloperSpace
	for i := range spaces {
		space := spaces[i]
		switch {
		case primary == nil && (space.ID == primaryID || (primaryID == "" && space.IsDefault)):
			primary = &space
		case allowed[space.ID]:
			others = append(others, space)
		}
	}
	if primary == nil {
		return nil, nil, service.ErrDeveloperSpaceNotFound
	}
	return append([]service.DeveloperSpace{*primary}, others...), primary, nil
}

// developerCallSpace applies a dev_* call's space argument: the context then
// names that space, and primary reports whether it is the conversation's own
// (whose selected project is the default). Only spaces attached to the
// conversation are accepted; ownership is enforced again when the space is
// opened.
func (s *Server) developerCallSpace(ctx context.Context, args map[string]any) (context.Context, bool, error) {
	raw, _ := args["space"].(string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ctx, true, nil
	}
	attached, primary, err := s.developerAttachedSpaces(ctx)
	if err != nil {
		return ctx, false, err
	}
	var target *service.DeveloperSpace
	for i := range attached {
		if attached[i].ID == raw {
			target = &attached[i]
			break
		}
	}
	if target == nil {
		for i := range attached {
			if strings.EqualFold(attached[i].Name, raw) {
				target = &attached[i]
				break
			}
		}
	}
	if target == nil {
		return ctx, false, fmt.Errorf("no Developer Space %q is attached to this conversation; call dev_spaces to list the ones you can use (the user attaches more in the chat's Developer Space tab, or Spaces in a channel)", raw)
	}
	return contextWithDeveloperSpace(ctx, target.ID), target.ID == primary.ID, nil
}

// developerSpaceFromRequest reads the space a page request names: the
// X-AT-Developer-Space header, or ?space= (WebSockets and downloads cannot
// set headers).
func developerSpaceFromRequest(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("X-AT-Developer-Space")); id != "" {
		return id
	}
	return strings.TrimSpace(r.URL.Query().Get("space"))
}

// resolveDeveloperSpace finds the space named by the context (or the
// default one).
func resolveDeveloperSpace(ctx context.Context, store service.DeveloperSpaceStorer) (*service.DeveloperSpace, error) {
	return store.ResolveDeveloperSpace(ctx, developerSpaceFromContext(ctx))
}

// developerMachineConfig is the "container" configuration of a machine
// space. The computer's driver reads the space folder from Image.
func developerMachineConfig(space *service.DeveloperSpace) container.Config {
	return container.Config{Enabled: true, Image: space.RootPath, KeepAlive: true, RetainWhenIdle: true}
}

// developerManagerFor returns the manager that runs space.
func (s *Server) developerManagerFor(space *service.DeveloperSpace) (*container.Manager, error) {
	if space.IsMachine() {
		if s.developerMachines == nil {
			return nil, &developerRuntimeError{status: http.StatusServiceUnavailable, message: "computers are not available on this server"}
		}
		return s.developerMachines.Manager(space.MachineID), nil
	}
	if s.containerManager == nil {
		return nil, &developerRuntimeError{status: http.StatusServiceUnavailable, message: "container runtime unavailable"}
	}
	return s.containerManager, nil
}

// developerRuntimeError carries the HTTP status an admission failure maps to,
// so the page handlers and the Chats tools share one admission path.
type developerRuntimeError struct {
	status  int
	message string
	err     error
}

func (e *developerRuntimeError) Error() string { return e.message }
func (e *developerRuntimeError) Unwrap() error { return e.err }

var errDeveloperSpaceStopped = &developerRuntimeError{status: http.StatusConflict, message: "space stopped; use Start explicitly before accessing its runtime"}

// openDeveloperRuntime rebinds the live execution identity, checks
// execution.run, and resolves the caller's own space. There is no space ID in
// any request: a caller can only ever reach the space owned by its principal.
// control admits a suspended space (Start/Stop themselves).
func (s *Server) openDeveloperRuntime(ctx context.Context, control bool) (*developerRuntimeHandle, context.Context, error) {
	if s.store == nil {
		return nil, ctx, &developerRuntimeError{status: http.StatusServiceUnavailable, message: "store not configured"}
	}
	store, ok := s.store.(service.DeveloperSpaceStorer)
	if !ok {
		return nil, ctx, &developerRuntimeError{status: http.StatusServiceUnavailable, message: "developer spaces unavailable"}
	}
	space, err := resolveDeveloperSpace(ctx, store)
	if err != nil {
		return nil, ctx, err
	}
	if space.ExecutionSuspended && !control {
		return nil, ctx, errDeveloperSpaceStopped
	}
	bound, err := s.bindRuntimePrincipal(ctx, "developer_space")
	if err != nil {
		return nil, ctx, &developerRuntimeError{status: http.StatusForbidden, message: "file access denied", err: err}
	}
	if err := service.CheckExecution(bound, service.ExecutionAction{Kind: "resource", Name: "execution.run", ResourceID: space.ID}); err != nil {
		return nil, ctx, &developerRuntimeError{status: http.StatusForbidden, message: "file access denied", err: err}
	}
	manager, err := s.developerManagerFor(space)
	if err != nil {
		return nil, bound, err
	}
	h, err := s.developerHandleFor(bound, store, space, manager)
	return h, bound, err
}

// developerHandleFor builds the handle for an already admitted space.
func (s *Server) developerHandleFor(ctx context.Context, store service.DeveloperSpaceStorer, space *service.DeveloperSpace, manager *container.Manager) (*developerRuntimeHandle, error) {
	if space.IsMachine() {
		h := &developerRuntimeHandle{store: store, space: space, cfg: developerMachineConfig(space), scope: developerContainerScope(space), manager: manager}
		if session, ok := s.developerMachines.Session(space.MachineID); ok {
			h.machineOS = session.Hello.OS
		}
		return h, nil
	}
	home, err := s.loadDeveloperHome(ctx, space.OwnerUserID)
	if err != nil {
		return nil, &developerRuntimeError{status: http.StatusServiceUnavailable, message: "home settings unavailable", err: err}
	}
	return &developerRuntimeHandle{store: store, space: space, cfg: developerContainerConfig(space, home, manager.Capabilities()), scope: developerContainerScope(space), manager: manager}, nil
}

// developerRuntime is openDeveloperRuntime for page handlers: the bound
// context replaces the request's, and failures are answered on w.
func (s *Server) developerRuntime(w http.ResponseWriter, r *http.Request) (*developerRuntimeHandle, bool) {
	return s.developerRuntimeAdmission(w, r, false)
}

func (s *Server) developerRuntimeAdmission(w http.ResponseWriter, r *http.Request, control bool) (*developerRuntimeHandle, bool) {
	h, ctx, err := s.openDeveloperRuntime(contextWithDeveloperSpace(r.Context(), developerSpaceFromRequest(r)), control)
	*r = *r.WithContext(ctx)
	if err != nil {
		var runtimeErr *developerRuntimeError
		if errors.As(err, &runtimeErr) {
			httpResponse(w, runtimeErr.message, runtimeErr.status)
		} else {
			developerSpaceError(w, err)
		}
		return nil, false
	}
	return h, true
}

func (h *developerRuntimeHandle) exec(ctx context.Context, s *Server, workDir string, command string, args ...string) (string, string, int, error) {
	return h.manager.ExecArgs(ctx, h.scope, h.cfg, workDir, nil, command, args...)
}

// GetDeveloperSpaceAPI returns (creating on first use) the caller's space.
func (s *Server) GetDeveloperSpaceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	space, err := store.ResolveDeveloperSpace(r.Context(), developerSpaceFromRequest(r))
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	httpResponseJSON(w, s.developerSpaceResponse(space), http.StatusOK)
}

// UpdateDeveloperSpaceAPI edits the image, resource limits and formatter
// switch. The owner, workspace and identity come from the stored row, never
// the body.
func (s *Server) UpdateDeveloperSpaceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	current, err := store.ResolveDeveloperSpace(r.Context(), developerSpaceFromRequest(r))
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	var req service.DeveloperSpace
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpResponse(w, fmt.Sprintf("invalid request body: %v", err), http.StatusBadRequest)
		return
	}
	req.ID, req.WorkspaceID, req.OwnerUserID, req.Name = current.ID, current.WorkspaceID, current.OwnerUserID, current.Name
	req.Kind, req.MachineID, req.RootPath, req.IsDefault = current.Kind, current.MachineID, current.RootPath, current.IsDefault
	// MCP servers have their own routes; a settings save that does not
	// mention them keeps them.
	if req.Config.MCPServers == nil {
		req.Config.MCPServers = current.Config.MCPServers
	}
	if err := req.Validate(); err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Choosing an isolation runtime needs a backend that offers it; keeping an
	// existing choice is allowed so a later outage does not block other edits.
	if iso := req.Config.Isolation; iso != "" && iso != current.Config.Isolation {
		var caps container.RuntimeCapabilities
		if s.containerManager != nil {
			caps = s.containerManager.Capabilities()
		}
		available, notice, label := caps.MicroVMRuntime, caps.MicroVMNotice, "microVM"
		if iso == service.DeveloperIsolationSysbox {
			available, notice, label = caps.SysboxRuntime, caps.SysboxNotice, "Sysbox"
		}
		if available == "" {
			reason := label + " isolation is not available on this server"
			if notice != "" {
				reason += ": " + notice
			}
			httpResponse(w, reason, http.StatusConflict)
			return
		}
	}
	record, err := store.UpdateDeveloperSpace(r.Context(), req)
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	httpResponseJSON(w, s.developerSpaceResponse(record), http.StatusOK)
}

// ResetDeveloperSpaceAPI permanently deletes the space and its volume. The
// next visit provisions a fresh, empty space.
func (s *Server) ResetDeveloperSpaceAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Confirm {
		httpResponse(w, "resetting a space deletes all of its files; send {\"confirm\": true}", http.StatusBadRequest)
		return
	}
	space, err := store.ResolveDeveloperSpace(r.Context(), developerSpaceFromRequest(r))
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	s.deleteDeveloperSpace(w, r, store, space)
}

// deleteDeveloperSpace removes a space. A container space loses its volume;
// a space on a computer only loses its record: the files stay on the
// computer, which AT never deletes.
func (s *Server) deleteDeveloperSpace(w http.ResponseWriter, r *http.Request, store service.DeveloperSpaceStorer, space *service.DeveloperSpace) {
	finish, ok := s.developerSpaceControl(w, r, space.ID, "reset")
	if !ok {
		return
	}
	defer finish(true) //nolint:errcheck
	manager, err := s.developerManagerFor(space)
	if err != nil && !space.IsMachine() {
		httpResponse(w, "container runtime unavailable; space retained", http.StatusServiceUnavailable)
		return
	}
	s.developerMCP.dropSpace(space.ID)
	// A machine space on a server without computer support has nothing
	// running, so only its record is removed.
	if manager != nil {
		if err := manager.RemoveScope(r.Context(), developerContainerScope(space)); err != nil {
			httpResponse(w, fmt.Sprintf("could not reset the runtime; space retained: %v", err), http.StatusServiceUnavailable)
			return
		}
	}
	if err := store.DeleteDeveloperSpace(r.Context(), space.ID); err != nil {
		developerSpaceError(w, err)
		return
	}
	httpResponseJSON(w, map[string]any{"deleted": space.ID}, http.StatusOK)
}

func (s *Server) StartDeveloperSpaceAPI(w http.ResponseWriter, r *http.Request) {
	h, ok := s.developerRuntimeAdmission(w, r, true)
	if !ok {
		return
	}
	finish, ok := s.developerSpaceControl(w, r, h.space.ID, "start")
	if !ok {
		return
	}
	released := false
	defer func() {
		if !released {
			_ = finish(true)
		}
	}()
	if _, err := h.manager.EnsureContainer(r.Context(), h.scope, h.cfg); err != nil {
		_, _ = h.store.SetDeveloperSpaceRuntime(r.Context(), h.space.ID, service.DeveloperSpaceError, err.Error())
		httpResponse(w, fmt.Sprintf("could not start the space: %v", err), http.StatusServiceUnavailable)
		return
	}
	updated, err := h.store.SetDeveloperSpaceRuntime(r.Context(), h.space.ID, service.DeveloperSpaceReady, "")
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	if err := finish(false); err != nil {
		developerSpaceError(w, err)
		return
	}
	released = true
	updated.ExecutionSuspended = false
	updated.ActiveControlID = ""
	httpResponseJSON(w, s.developerSpaceResponse(updated), http.StatusOK)
}

func (s *Server) StopDeveloperSpaceAPI(w http.ResponseWriter, r *http.Request) {
	h, ok := s.developerRuntimeAdmission(w, r, true)
	if !ok {
		return
	}
	finish, ok := s.developerSpaceControl(w, r, h.space.ID, "stop")
	if !ok {
		return
	}
	defer finish(true) //nolint:errcheck
	s.developerMCP.dropSpace(h.space.ID)
	if err := h.manager.StopContainer(r.Context(), h.scope); err != nil {
		httpResponse(w, fmt.Sprintf("could not stop the space: %v", err), http.StatusInternalServerError)
		return
	}
	updated, err := h.store.SetDeveloperSpaceRuntime(r.Context(), h.space.ID, service.DeveloperSpaceStopped, "")
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	if err := finish(true); err != nil {
		developerSpaceError(w, err)
		return
	}
	updated.ActiveControlID = ""
	httpResponseJSON(w, s.developerSpaceResponse(updated), http.StatusOK)
}

func (s *Server) developerSpaceControl(w http.ResponseWriter, r *http.Request, id, operation string) (func(bool) error, bool) {
	store, ok := s.store.(service.DeveloperSpaceControlStorer)
	if !ok {
		httpResponse(w, "durable space admission store unavailable", http.StatusServiceUnavailable)
		return nil, false
	}
	controlID := ulid.Make().String()
	if err := store.AcquireDeveloperSpaceControl(r.Context(), id, controlID, operation); err != nil {
		developerSpaceError(w, err)
		return nil, false
	}
	*r = *r.WithContext(service.ContextWithDeveloperSpaceControl(r.Context(), controlID))
	return func(suspended bool) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		defer cancel()
		if err := store.ReleaseDeveloperSpaceControl(ctx, id, controlID, suspended); err != nil {
			slog.Error("developer space control release failed", "space_id", id, "operation", operation, "error", err.Error())
			return err
		}
		return nil
	}, true
}
