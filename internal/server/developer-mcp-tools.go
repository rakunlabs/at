package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// Tools that manage the MCP servers of a Developer Space from Chats. Their
// names stay clear of the dev_mcp_ prefix, which belongs to the servers' own
// tools. Adding and removing ask the person first (developerToolShell): a
// server's tools run without asking afterwards. Secret values are never
// arguments: the model names the variable or header and the person fills the
// value in on the MCP page.

const (
	developerListMCPTool   = "dev_list_mcp"
	developerAddMCPTool    = "dev_add_mcp"
	developerRemoveMCPTool = "dev_remove_mcp"
)

// developerMCPEdits change a space's servers. They work only as direct Chats
// calls: the conversation's MCP selection and tool list follow them, which a
// script or a channel run cannot do.
var developerMCPEdits = map[string]bool{developerAddMCPTool: true, developerRemoveMCPTool: true}

func isDeveloperMCPManageTool(name string) bool {
	return name == developerListMCPTool || developerMCPEdits[name]
}

func developerMCPManageDefs() []service.Tool {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	names := func(description string) map[string]any {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": description}
	}
	return []service.Tool{
		{Name: developerListMCPTool, Description: "List the MCP servers configured in the Developer Space, whether each one answers, its sign-in state and its tools. Stdio servers are started to check them.", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{"space": developerSpaceProperty()},
		}},
		{Name: developerAddMCPTool, Description: "Add an MCP server to the Developer Space, or replace the one with the same name, then connect to it and report its tools. The tools can be called from your next step on, as dev_mcp_<name>__<tool>. " +
			"transport stdio: AT starts command with args in the space. http: a Streamable HTTP server already listening on the space's 127.0.0.1 at port and path. remote: any http(s) URL, requested from inside the space. " +
			"A server must answer within a minute, so install packages with dev_bash first. Never pass tokens or passwords: name them in secret_env or secret_headers and the user enters the values on the MCP page. Calling it again with the same definition restarts the server. The user approves each call.",
			InputSchema: developerToolSchema(map[string]any{
				"name":           text("1-24 lowercase letters, digits, '-' or single '_'"),
				"transport":      map[string]any{"type": "string", "enum": []string{"stdio", "http", "remote"}},
				"command":        text("stdio: the program to run, without arguments"),
				"args":           names("stdio: the program's arguments, one per item"),
				"env":            map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "stdio: environment variables that are not secret"},
				"secret_env":     names("stdio: names of environment variables whose values the user must enter"),
				"port":           map[string]any{"type": "integer", "description": "http: port on the space's 127.0.0.1"},
				"path":           text("http: request path (default /mcp)"),
				"url":            text("remote: the server's full URL, without credentials"),
				"secret_headers": names("http and remote: names of headers whose values the user must enter, e.g. Authorization"),
				"oauth":          map[string]any{"type": "boolean", "description": "remote: the server uses OAuth; the user signs in on the MCP page"},
			}, "name", "transport")},
		{Name: developerRemoveMCPTool, Description: "Remove an MCP server from the Developer Space. Its process is stopped and the user's sign-in to it is forgotten; files are not touched. The user approves each call.", InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{"name": text("The server's name"), "space": developerSpaceProperty()}, "required": []string{"name"},
		}},
	}
}

// developerMCPToolArgs are dev_add_mcp's arguments.
type developerMCPToolArgs struct {
	Name          string            `json:"name"`
	Transport     string            `json:"transport"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           map[string]string `json:"env"`
	SecretEnv     []string          `json:"secret_env"`
	Port          int               `json:"port"`
	Path          string            `json:"path"`
	URL           string            `json:"url"`
	SecretHeaders []string          `json:"secret_headers"`
	OAuth         bool              `json:"oauth"`
	Project       string            `json:"project"`
	Space         string            `json:"space"`
}

// manageDeveloperMCP runs one of the tools above in the opened space. primary
// tells whether it is the conversation's own space, which decides the names
// the server's tools get.
func (s *Server) manageDeveloperMCP(ctx context.Context, h *developerRuntimeHandle, name string, args map[string]any, defaultProject string, primary bool) (developerToolResult, error) {
	tag := ""
	if !primary {
		tag = developerSpaceTag(h.space.ID)
	}
	switch name {
	case developerListMCPTool:
		return developerToolResult{Output: s.listDeveloperMCP(ctx, h, tag)}, nil
	case developerRemoveMCPTool:
		server := strings.TrimSpace(stringArg(args, "name"))
		found, err := s.removeDeveloperMCPServer(ctx, h, server)
		if err != nil {
			return developerToolResult{}, err
		}
		if !found {
			return developerToolResult{}, fmt.Errorf("no MCP server %q in this Developer Space", server)
		}
		return developerToolResult{Output: fmt.Sprintf("Removed the MCP server %q. Its tools are gone.", server), MCPRemoved: h.space.ID + "/" + server}, nil
	}
	return s.addDeveloperMCP(ctx, h, args, defaultProject, tag)
}

func (s *Server) addDeveloperMCP(ctx context.Context, h *developerRuntimeHandle, args map[string]any, defaultProject, tag string) (developerToolResult, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return developerToolResult{}, err
	}
	var in developerMCPToolArgs
	// Unknown arguments are refused, so a value passed as "headers" is not
	// silently dropped.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return developerToolResult{}, fmt.Errorf("invalid arguments: %w", err)
	}
	m := service.DeveloperMCPServer{
		Name: in.Name, Transport: in.Transport, Command: in.Command, Args: in.Args,
		Port: in.Port, Path: in.Path, URL: in.URL, Env: map[string]string{}, Headers: map[string]string{},
	}
	if m.Transport == "stdio" {
		if m.Project, err = developerToolProject(args, defaultProject); err != nil {
			return developerToolResult{}, err
		}
	}
	if in.OAuth {
		m.Auth = &service.DeveloperMCPAuth{Type: service.LocalMCPAuthOAuth2}
	}
	for _, name := range in.SecretEnv {
		m.Env[strings.TrimSpace(name)] = ""
	}
	for _, name := range in.SecretHeaders {
		m.Headers[strings.TrimSpace(name)] = ""
	}
	// Trimmed here, before it is compared with the stored definition.
	if err := normalizeDeveloperMCPServer(&m); err != nil {
		return developerToolResult{}, err
	}
	note := ""
	if old := findDeveloperMCPServer(h.space, m.Name); old != nil {
		if sameDeveloperMCPTarget(*old, m) {
			// Values the person entered stay with the program or address they
			// were entered for.
			for k, v := range old.Env {
				m.Env[k] = v
			}
			for k, v := range old.Headers {
				m.Headers[k] = v
			}
			if m.Auth != nil && old.Auth != nil {
				m.Auth = old.Auth
			}
		} else if len(old.Env) > 0 || len(old.Headers) > 0 {
			note = " The command or address changed, so the previous environment and header values were dropped."
		}
	}
	for k, v := range in.Env {
		m.Env[k] = v
	}
	if err := s.storeDeveloperMCPServer(ctx, h, m); err != nil {
		return developerToolResult{}, err
	}
	key, ref := developerMCPKey(h.space, m.Name), h.space.ID+"/"+m.Name
	result := developerToolResult{MCPAdded: ref}
	saved := fmt.Sprintf("Saved the MCP server %q.%s", m.Name, note)

	var missing []string
	for _, name := range in.SecretEnv {
		if name = strings.TrimSpace(name); m.Env[name] == "" {
			missing = append(missing, "environment variable "+name)
		}
	}
	for name, value := range m.Headers {
		if value == "" {
			missing = append(missing, "header "+name)
		}
	}
	const page = "MCP → My MCPs → Developer Space MCPs"
	if len(missing) > 0 {
		slices.Sort(missing)
		result.Output = fmt.Sprintf("%s It was not started: the user must first enter the value of %s (%s, edit %q). Ask them to do that, not to paste it here.", saved, strings.Join(missing, ", "), page, m.Name)
		return result, nil
	}
	if auth := s.developerMCPAuthState(ctx, h.space, m); auth != nil && auth.State != "signed_in" {
		result.Output = fmt.Sprintf("%s The user must sign in to it before its tools work (%s, Sign in on %q).", saved, page, m.Name)
		return result, nil
	}

	s.developerMCP.closeOne(key)
	checkCtx, cancel := context.WithTimeout(ctx, developerMCPInitTime+5*time.Second)
	defer cancel()
	checked := s.developerMCPTools(withDeveloperMCPSelection(checkCtx, []string{ref}), h)
	if err := ctx.Err(); err != nil {
		return result, err
	}
	switch {
	case len(checked) == 0:
		return result, errors.New("the server was saved but is no longer in the space")
	case checked[0].Error != "":
		result.Output = fmt.Sprintf("%s It did not answer: %s\nFix the cause and call %s again, or remove it with %s.", saved, checked[0].Error, developerAddMCPTool, developerRemoveMCPTool)
	default:
		result.Output = fmt.Sprintf("%s It answers with %d tools, callable from your next step:\n%s", saved, len(checked[0].Tools), developerMCPToolLines(tag, m.Name, checked[0].Tools))
	}
	return result, nil
}

// listDeveloperMCP reports every server of the space, also those the
// conversation did not select. Environment and header values are left out.
func (s *Server) listDeveloperMCP(ctx context.Context, h *developerRuntimeHandle, tag string) string {
	if len(h.space.Config.MCPServers) == 0 {
		return "This Developer Space has no MCP servers. Add one with " + developerAddMCPTool + "."
	}
	selected := map[string]bool{}
	for _, m := range selectedDeveloperServers(ctx, h.space) {
		selected[m.Name] = true
	}
	refs := make([]string, 0, len(h.space.Config.MCPServers))
	for _, m := range h.space.Config.MCPServers {
		refs = append(refs, h.space.ID+"/"+m.Name)
	}
	checkCtx, cancel := context.WithTimeout(withDeveloperMCPSelection(ctx, refs), developerMCPInitTime+5*time.Second)
	defer cancel()
	var b strings.Builder
	for _, srv := range s.developerMCPTools(checkCtx, h) {
		m := srv.Server
		var target string
		switch m.Transport {
		case "stdio":
			target = strings.Join(append([]string{m.Command}, m.Args...), " ")
		case "http":
			target = fmt.Sprintf("127.0.0.1:%d%s", m.Port, m.Path)
		default:
			target = m.URL
		}
		fmt.Fprintf(&b, "%s (%s) %s\n", m.Name, m.Transport, target)
		if !selected[m.Name] {
			b.WriteString("  not enabled in this conversation; the user enables it under Tools\n")
		}
		if auth := s.developerMCPAuthState(ctx, h.space, m); auth != nil {
			fmt.Fprintf(&b, "  sign-in: %s\n", strings.ReplaceAll(auth.State, "_", " "))
		}
		if srv.Error != "" {
			fmt.Fprintf(&b, "  does not answer: %s\n", srv.Error)
			continue
		}
		b.WriteString(developerMCPToolLines(tag, m.Name, srv.Tools))
	}
	return b.String()
}

func developerMCPToolLines(tag, server string, tools []service.Tool) string {
	var b strings.Builder
	for _, tool := range tools {
		fmt.Fprintf(&b, "  %s\n", developerMCPToolNameIn(tag, server, tool.Name))
	}
	return b.String()
}

// sameDeveloperMCPTarget reports whether two definitions run the same program
// or reach the same address.
func sameDeveloperMCPTarget(a, b service.DeveloperMCPServer) bool {
	path := func(m service.DeveloperMCPServer) string {
		if m.Transport == "http" && m.Path == "" {
			return "/mcp"
		}
		return m.Path
	}
	return a.Transport == b.Transport && a.Command == b.Command && slices.Equal(a.Args, b.Args) &&
		a.Project == b.Project && a.Port == b.Port && path(a) == path(b) && a.URL == b.URL
}

// updateDeveloperMCPSelection applies an added or removed server to a
// conversation's selection. nil follows every server and stays nil.
func updateDeveloperMCPSelection(refs []string, result developerToolResult) []string {
	if refs == nil || (result.MCPAdded == "" && result.MCPRemoved == "") {
		return refs
	}
	out := make([]string, 0, len(refs)+1)
	for _, ref := range refs {
		if ref != result.MCPRemoved && ref != result.MCPAdded {
			out = append(out, ref)
		}
	}
	if result.MCPAdded != "" {
		out = append(out, result.MCPAdded)
	}
	return out
}
