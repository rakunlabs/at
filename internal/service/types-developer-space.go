package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const (
	// DefaultDeveloperImage is the base image of a space that has not chosen
	// one. It is a stock distribution image: the container manager derives a
	// runtime image from it that adds bash/git/python3/coreutils.
	DefaultDeveloperImage = "debian:13.8-slim"

	// DeveloperSpaceKindContainer runs on the server's sandbox backend;
	// DeveloperSpaceKindMachine runs on one of the account's own computers
	// through `at machine connect`.
	DeveloperSpaceKindContainer = "container"
	DeveloperSpaceKindMachine   = "machine"

	DeveloperSpacePending = "pending"
	DeveloperSpaceReady   = "ready"
	DeveloperSpaceStopped = "stopped"
	DeveloperSpaceError   = "error"
)

var (
	ErrDeveloperSpaceNotFound   = errors.New("developer space not found")
	ErrDeveloperSpaceBusy       = errors.New("developer space has an unresolved control operation")
	ErrDeveloperSpaceConflict   = errors.New("a developer space with this name already exists")
	ErrDeveloperMachineNotFound = errors.New("computer not found")
	ErrDeveloperMachineConflict = errors.New("a computer with this name already exists")

	developerMemoryPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[bkmgBKMG]?$`)
	containerImagePattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]*$`)
)

// ValidContainerImage accepts a Docker image reference (`debian:13.8-slim`,
// `ghcr.io/org/tool:1.2`, `repo@sha256:…`). It is deliberately strict: the
// value becomes a Dockerfile FROM line and a docker argument, so whitespace,
// a leading dash or any other syntax must never get through.
func ValidContainerImage(ref string) bool {
	return len(ref) <= 255 && containerImagePattern.MatchString(ref)
}

type DeveloperSpaceConfig struct {
	// DisableFormatter turns off formatting files after Developer Space tools
	// edit them from Chats.
	DisableFormatter bool `json:"disable_formatter,omitempty"`
	// Isolation is "" (a container sharing the host kernel), "microvm" (Kata
	// Containers: the space gets its own kernel) or "sysbox" (Sysbox: a user
	// namespace with virtualised procfs/sysfs, still the host kernel). Each is
	// available only when the sandbox backend reports that runtime.
	Isolation string `json:"isolation,omitempty"`
	// DockerInside lets the space run its own Docker daemon. It requires
	// microVM or Sysbox isolation, because dockerd needs privileges that would
	// apply to the host in an ordinary container.
	DockerInside bool `json:"docker_inside,omitempty"`
	// MCPServers run inside the space (stdio) or listen on its loopback
	// (http). Chats connects to them through the space itself, so no port is
	// opened and nothing outside the space is reachable.
	MCPServers []DeveloperMCPServer `json:"mcp_servers,omitempty"`
}

// DeveloperMCPServer is an MCP server that lives in a Developer Space.
type DeveloperMCPServer struct {
	// Name prefixes its tools (dev_mcp_<name>_<tool>) and identifies it.
	Name string `json:"name"`
	// Transport is "stdio" (AT starts Command in the space and talks over
	// its stdin/stdout), "http" (a Streamable HTTP server already
	// listening on 127.0.0.1:Port inside the space) or "remote" (any
	// Streamable HTTP server at URL, reached from inside the space, so it
	// uses the space's network: a computer's LAN or VPN, for example).
	Transport string   `json:"transport"`
	URL       string   `json:"url,omitempty"`
	Command   string   `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
	// Project is the folder the command starts in ("" = /workspace).
	Project string            `json:"project,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Port    int               `json:"port,omitempty"`
	Path    string            `json:"path,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// Auth signs a remote server in with OAuth 2.1 (the MCP authorization
	// spec). Discovery, registration, the code exchange and every refresh
	// travel through the space, like the MCP requests themselves; the
	// tokens are stored as the owner's personal connection, never in the
	// space configuration.
	Auth *DeveloperMCPAuth `json:"auth,omitempty"`
}

// DeveloperMCPAuth has the same shape as a local MCP server's OAuth block:
// optional scopes, a pre-registered public client and an issuer override.
type DeveloperMCPAuth = LocalMCPAuth

// DeveloperMCPProviderPrefix starts the connection provider key of a
// Developer Space MCP server's account. Those accounts are used and renewed
// only through their space, so MCP set upstreams may not claim the prefix.
const DeveloperMCPProviderPrefix = "devmcp-"

// NormalizeDeveloperMCPAuth canonicalizes a server's auth block in place.
func NormalizeDeveloperMCPAuth(m *DeveloperMCPServer) error {
	if m.Auth == nil {
		return nil
	}
	if m.Transport != "remote" {
		return errors.New("OAuth sign-in applies to remote (URL) MCP servers")
	}
	auth, err := normalizeLocalMCPAuth(m.Name, m.Auth, m.Headers)
	if err != nil {
		return err
	}
	m.Auth = auth
	return nil
}

var developerMCPNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,23}$`)

// DeveloperMCPMaxServers bounds a space's list; each one is a process or a
// connection per conversation.
const DeveloperMCPMaxServers = 16

// ValidateDeveloperMCPURL accepts the address of a remote MCP server: http
// or https, a host, no credentials (they belong in headers) and no fragment.
// Any host is allowed — the request is made from inside the space, so it
// reaches what the space's own network reaches.
func ValidateDeveloperMCPURL(raw string) error {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, " \r\n\t\x00") {
		return errors.New("a remote MCP server needs its URL, e.g. https://mcp.example.com/mcp")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" {
		return errors.New("url must be an http:// or https:// address, e.g. https://mcp.example.com/mcp")
	}
	if u.User != nil {
		return errors.New("url must not carry credentials; put a token in the headers")
	}
	if u.Fragment != "" || u.Opaque != "" {
		return errors.New("url must not have a fragment")
	}
	return nil
}

func (m DeveloperMCPServer) Validate() error {
	if !developerMCPNamePattern.MatchString(m.Name) || strings.Contains(m.Name, "__") {
		return errors.New("MCP server name must be 1-24 lowercase letters, digits, '-' or single '_'")
	}
	switch m.Transport {
	case "stdio":
		if strings.TrimSpace(m.Command) == "" || strings.ContainsRune(m.Command, 0) {
			return errors.New("a stdio MCP server needs a command")
		}
		if len(m.Args) > 64 {
			return errors.New("too many arguments")
		}
		if m.Port != 0 || m.Path != "" || m.URL != "" || len(m.Headers) > 0 {
			return errors.New("port, path, url and headers belong to http and remote MCP servers")
		}
	case "remote":
		if err := ValidateDeveloperMCPURL(m.URL); err != nil {
			return err
		}
		if m.Port != 0 || m.Path != "" || m.Command != "" || len(m.Args) > 0 || m.Project != "" || len(m.Env) > 0 {
			return errors.New("a remote MCP server takes only a url and headers")
		}
	case "http":
		if m.URL != "" {
			return errors.New("url belongs to remote MCP servers")
		}
		if m.Port < 1 || m.Port > 65535 {
			return errors.New("an http MCP server needs its port inside the space (1-65535)")
		}
		if m.Path != "" && (!strings.HasPrefix(m.Path, "/") || strings.HasPrefix(m.Path, "//") || strings.ContainsAny(m.Path, " \r\n\x00")) {
			return errors.New("path must start with a single /, e.g. /mcp")
		}
		if m.Command != "" || len(m.Args) > 0 {
			return errors.New("command and args belong to stdio MCP servers")
		}
	default:
		return errors.New(`transport must be "stdio", "http" or "remote"`)
	}
	if _, err := CleanDeveloperPath(m.Project); err != nil || strings.Contains(m.Project, "/") {
		return errors.New("project must be a top-level folder of the space")
	}
	if len(m.Env) > 64 || len(m.Headers) > 32 {
		return errors.New("too many environment variables or headers")
	}
	if m.Auth != nil {
		if m.Transport != "remote" {
			return errors.New("OAuth sign-in applies to remote (URL) MCP servers")
		}
		for k := range m.Headers {
			if strings.EqualFold(strings.TrimSpace(k), "Authorization") {
				return errors.New("remove the Authorization header to sign in with OAuth")
			}
		}
	}
	for k := range m.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.HasPrefix(k, "AT_") {
			return fmt.Errorf("invalid environment variable name %q", k)
		}
	}
	return nil
}

// DeveloperIsolationMicroVM gives a space its own kernel (Kata Containers).
const DeveloperIsolationMicroVM = "microvm"

// DeveloperIsolationSysbox runs a space under Sysbox: root inside maps to an
// unprivileged host user, without hardware virtualization.
const DeveloperIsolationSysbox = "sysbox"

func (c DeveloperSpaceConfig) Validate() error {
	if len(c.MCPServers) > DeveloperMCPMaxServers {
		return fmt.Errorf("a space can hold at most %d MCP servers", DeveloperMCPMaxServers)
	}
	seen := map[string]bool{}
	for _, m := range c.MCPServers {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("MCP server %q: %w", m.Name, err)
		}
		if seen[m.Name] {
			return fmt.Errorf("two MCP servers are named %q", m.Name)
		}
		seen[m.Name] = true
	}
	switch c.Isolation {
	case "", DeveloperIsolationMicroVM, DeveloperIsolationSysbox:
	default:
		return errors.New(`config.isolation must be empty, "microvm" or "sysbox"`)
	}
	if c.DockerInside && c.Isolation == "" {
		return errors.New("docker inside a space needs microVM or Sysbox isolation")
	}
	return nil
}

type DeveloperSpace struct {
	ID                 string               `json:"id"`
	WorkspaceID        string               `json:"workspace_id"`
	OwnerUserID        string               `json:"owner_user_id"`
	Name               string               `json:"name"`
	Status             string               `json:"status"`
	ExecutionSuspended bool                 `json:"execution_suspended"`
	ActiveControlID    string               `json:"active_control_id,omitempty"`
	Image              string               `json:"image,omitempty"`
	CPULimit           string               `json:"cpu_limit,omitempty"`
	MemoryLimit        string               `json:"memory_limit,omitempty"`
	DiskLimitBytes     int64                `json:"disk_limit_bytes,omitempty"`
	Config             DeveloperSpaceConfig `json:"config"`
	// Kind is "container" (the default) or "machine". A machine space runs
	// on MachineID, in RootPath relative to the folder the computer shares.
	Kind      string `json:"kind"`
	MachineID string `json:"machine_id,omitempty"`
	RootPath  string `json:"root_path,omitempty"`
	// IsDefault marks the space used when a request names none.
	IsDefault    bool   `json:"is_default"`
	Error        string `json:"error,omitempty"`
	LastActiveAt string `json:"last_active_at,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// IsMachine reports whether the space runs on one of the account's computers.
func (v DeveloperSpace) IsMachine() bool { return v.Kind == DeveloperSpaceKindMachine }

func (v DeveloperSpace) Validate() error {
	switch v.Kind {
	case "", DeveloperSpaceKindContainer:
	case DeveloperSpaceKindMachine:
		if strings.TrimSpace(v.MachineID) == "" {
			return errors.New("machine_id is required for a space on a computer")
		}
		if _, err := CleanDeveloperPath(v.RootPath); err != nil {
			return errors.New("root_path must be a folder relative to the computer's shared folder")
		}
	default:
		return errors.New(`kind must be "container" or "machine"`)
	}
	if name := strings.TrimSpace(v.Name); len(name) > 64 {
		return errors.New("name must be at most 64 characters")
	}
	if v.DiskLimitBytes < 0 {
		return errors.New("disk_limit_bytes must not be negative")
	}
	if err := v.Config.Validate(); err != nil {
		return err
	}
	if image := strings.TrimSpace(v.Image); image != "" && !ValidContainerImage(image) {
		return errors.New("image must be a Docker image reference such as debian:13.8-slim")
	}
	if cpu := strings.TrimSpace(v.CPULimit); cpu != "" && !IsDeveloperHostLimit(cpu) {
		if value, err := strconv.ParseFloat(cpu, 64); err != nil || value <= 0 || value > 256 {
			return errors.New("cpu_limit must be a positive number of cores, e.g. 2 or 0.5, or host")
		}
	}
	if memory := strings.TrimSpace(v.MemoryLimit); memory != "" && !IsDeveloperHostLimit(memory) && !developerMemoryPattern.MatchString(memory) {
		return errors.New("memory_limit must be a size such as 512m or 4g, or host")
	}
	return nil
}

// DeveloperHostLimit as a CPU or memory limit sets no limit: the sandbox may
// use as much as the host offers. An empty value keeps the default limit.
const DeveloperHostLimit = "host"

func IsDeveloperHostLimit(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), DeveloperHostLimit)
}

type DeveloperSpaceStorer interface {
	// EnsureDeveloperSpace returns the caller's default space in the selected
	// workspace, creating it on first use.
	EnsureDeveloperSpace(ctx context.Context) (*DeveloperSpace, error)
	// ResolveDeveloperSpace returns the caller's space with id, or the
	// default space (EnsureDeveloperSpace) when id is empty.
	ResolveDeveloperSpace(ctx context.Context, id string) (*DeveloperSpace, error)
	ListDeveloperSpaces(ctx context.Context) ([]DeveloperSpace, error)
	// CreateDeveloperSpace adds a space; owner and workspace come from the
	// caller. It is never the default: the default space is created first.
	CreateDeveloperSpace(ctx context.Context, space DeveloperSpace) (*DeveloperSpace, error)
	// RenameDeveloperSpace changes the name and, when makeDefault is set,
	// makes the space the default one.
	RenameDeveloperSpace(ctx context.Context, id, name string, makeDefault bool) (*DeveloperSpace, error)
	GetDeveloperSpace(ctx context.Context, id string) (*DeveloperSpace, error)
	UpdateDeveloperSpace(ctx context.Context, space DeveloperSpace) (*DeveloperSpace, error)
	SetDeveloperSpaceRuntime(ctx context.Context, id, status, runtimeError string) (*DeveloperSpace, error)
	DeleteDeveloperSpace(ctx context.Context, id string) error
}

// DeveloperWorkspaceRoot is the persistent volume mount inside a space.
const DeveloperWorkspaceRoot = "/workspace"

// CleanDeveloperPath canonicalizes a path relative to the space root. The
// empty string is the root itself. Absolute paths, backslashes and parent
// segments are refused rather than resolved, so a typo cannot address a
// different location than the one displayed.
func CleanDeveloperPath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimSuffix(raw, "/")
	if raw == "" || raw == "." {
		return "", nil
	}
	if strings.HasPrefix(raw, "/") || strings.ContainsRune(raw, '\\') || strings.ContainsRune(raw, 0) {
		return "", errors.New("path must be relative to the space")
	}
	for _, part := range strings.Split(raw, "/") {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("path contains an invalid segment")
		}
	}
	if len(raw) > 4096 {
		return "", errors.New("path is too long")
	}
	return raw, nil
}

// DeveloperAbsolutePath joins a cleaned relative path onto the space root.
func DeveloperAbsolutePath(rel string) string {
	if rel == "" {
		return DeveloperWorkspaceRoot
	}
	return path.Join(DeveloperWorkspaceRoot, rel)
}

// ValidDeveloperRemote accepts https, ssh, git and scp-style remotes without
// embedded credentials. Host reachability is checked separately at clone time.
func ValidDeveloperRemote(remote string) error {
	remote = strings.TrimSpace(remote)
	if remote == "" {
		return errors.New("remote URL is required")
	}
	if strings.HasPrefix(remote, "-") {
		return errors.New("remote URL is invalid")
	}
	if strings.HasPrefix(remote, "git@") && strings.Contains(remote, ":") {
		return nil
	}
	parsed, err := url.Parse(remote)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "ssh" && parsed.Scheme != "git") {
		return errors.New("remote URL must be an https, ssh, git, or git@host remote")
	}
	if parsed.User != nil {
		return errors.New("remote URL must not contain credentials")
	}
	return nil
}

// ValidDeveloperBranch applies Git's safety-relevant ref-name constraints
// before a value reaches checkout or push argv. Git remains the authority for
// less common repository-specific restrictions.
func ValidDeveloperBranch(branch string) bool {
	if branch == "" || branch == "@" || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, ".") ||
		strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, "/") || strings.Contains(branch, "..") ||
		strings.Contains(branch, "@{") || strings.Contains(branch, "//") || strings.Contains(branch, "/.") ||
		strings.ContainsAny(branch, "\x00\r\n ~^:?*[\\") {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
