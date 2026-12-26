package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// Developer Space tools in channels. An agent with AgentConfig.DeveloperTools
// gets the dev_* tools when it answers in a channel. They run in the
// Developer Space of the person whose message started the run (the run
// already executes with that person's identity, so openDeveloperRuntime
// resolves their own container and SSH keys), never on the AT host.
//
// Shell commands (dev_bash, dev_bash_kill) ask the same person with an
// approval card. A dev_bash card can be approved once or "in this thread",
// which stores a command grant like Chats' "Always allow `go *`". The project
// the tools address and those grants are remembered per person and thread
// (channel_developer_state), so a follow-up in the thread continues where the
// previous answer left off.

type channelDeveloperKey struct{}

// channelDeveloper is the per-run state the loop reads.
type channelDeveloper struct {
	channelID string
	// threadID is where the answer is posted ("" for a DM timeline).
	threadID string
	store    service.ChannelDeveloperStorer
	project  string
	grants   []string
	// space and spaces are the person's Developer Spaces for this channel
	// (space '' is their default one).
	space  string
	spaces []string
	mcp    []string
	sets   []string
}

// withSpaces puts the person's spaces for this channel on ctx.
func (d *channelDeveloper) withSpaces(ctx context.Context) context.Context {
	return contextWithDeveloperSpaceSet(contextWithDeveloperSpace(ctx, d.space), d.spaces)
}

func contextWithChannelDeveloper(ctx context.Context, d *channelDeveloper) context.Context {
	return context.WithValue(ctx, channelDeveloperKey{}, d)
}

func channelDeveloperFromContext(ctx context.Context) *channelDeveloper {
	d, _ := ctx.Value(channelDeveloperKey{}).(*channelDeveloper)
	return d
}

// newChannelDeveloper loads the thread's state for an agent that has the
// Developer Space tools. nil means the run offers none.
func (s *Server) newChannelDeveloper(ctx context.Context, agent *service.Agent, channelID, threadID string) *channelDeveloper {
	if agent == nil {
		return nil
	}
	if enabled, err := s.isFeatureEnabled(ctx, service.FeatureDeveloperSpaces); err != nil || !enabled {
		return nil
	}
	store, ok := s.store.(service.ChannelDeveloperStorer)
	if !ok {
		return nil
	}
	d := &channelDeveloper{channelID: channelID, threadID: threadID, store: store}
	if state, err := store.GetChannelDeveloperState(ctx, channelID, threadID); err == nil {
		d.mcp = state.DeveloperMCP
		d.sets = state.MCPSets
		if !agent.Config.DeveloperTools && d.mcp == nil && len(d.sets) == 0 {
			return nil
		}
		d.project, d.grants = state.Project, state.Approvals
		d.space, d.spaces = s.liveDeveloperSpaces(ctx, state.Space, state.Spaces)
	} else {
		slog.Warn("channel developer: load state", "channel_id", channelID, "error", err)
		d.mcp = []string{}
	}
	return d
}

// channelDeveloperTools are the dev_* definitions offered to the model.
func channelDeveloperTools() []service.Tool {
	// Which servers a channel uses is each person's own choice (Spaces & MCP),
	// so an answer does not change them.
	out := slices.DeleteFunc(slices.Clone(developerToolDefs), func(t service.Tool) bool { return developerMCPEdits[t.Name] })
	for i, tool := range out {
		if tool.Name == "dev_bash" {
			out[i].Description = developerBashDescription + " The person you act for approves each command in the channel, unless they allowed it for this thread."
		}
	}
	return out
}

// channelDeveloperPrompt tells the model where the tools work and how
// commands are approved here.
func channelDeveloperPrompt(d *channelDeveloper) string {
	where := "the whole space (/workspace)"
	if d.project != "" {
		where = "the project \"" + d.project + "\" (/workspace/" + d.project + ")"
	}
	var b strings.Builder
	b.WriteString("## Developer Space\n")
	b.WriteString("You have Developer Space tools (dev_*). They work in the persistent Linux container of the person whose message you are answering, with their SSH keys and Git credentials, currently on " + where + ". ")
	b.WriteString("Pass project to address another one and use dev_projects to list them. Use dev_clone to bring a Git repository in, dev_glob/dev_search/dev_read_file to read it, dev_edit_file/dev_write_file/dev_patch to change it, dev_lsp to check a change for errors or follow definitions and references, and dev_git_commit to commit. ")
	b.WriteString("Commits are made as that person. Every dev_bash command shows them an approval card in the channel and waits, so keep commands few and purposeful. ")
	b.WriteString("Pushing is not a tool: when the work is committed, say which project and branch it is on and ask the person to push it from the Developer Spaces page. ")
	b.WriteString("If a tool reports that the Developer Space is stopped or not running, ask the person to start it on the Developer Spaces page; do not try to work around it.")
	if len(d.spaces) > 0 {
		b.WriteString(" The person also attached other Developer Spaces (other containers or their computers) to this channel: dev_spaces lists them, and the space argument runs any dev_* tool there; each space has its own projects, and the project above belongs to the first space.")
	}
	if len(d.grants) > 0 {
		b.WriteString(" Commands already allowed in this thread without asking: " + strings.Join(d.grants, ", ") + ".")
	}
	return b.String()
}

// needsApproval reports whether a call must ask the person first.
func (d *channelDeveloper) needsApproval(name string, args map[string]any) bool {
	switch name {
	case "dev_bash_kill":
		return true
	case "dev_bash":
		command, _ := args["command"].(string)
		return !developerCommandApproved(d.grants, command)
	}
	return false
}

// grantFor is the standing grant an "allow in this thread" approval adds.
// Only dev_bash offers one; stopping a job is always asked.
func (d *channelDeveloper) grantFor(name string, args map[string]any) string {
	if name != "dev_bash" {
		return ""
	}
	command, _ := args["command"].(string)
	return developerApprovalFor(command)
}

// remember stores a grant the person approved for the thread.
func (d *channelDeveloper) remember(ctx context.Context, grant string) {
	if grant == "" {
		return
	}
	for _, g := range d.grants {
		if g == grant {
			return
		}
	}
	d.grants = append(d.grants, grant)
	if err := d.store.AddChannelDeveloperApproval(context.WithoutCancel(ctx), d.channelID, d.threadID, grant); err != nil {
		slog.Warn("channel developer: save grant", "channel_id", d.channelID, "error", err)
	}
}

// approve asks the person for one dev_* call with an approval card. The card
// carries the grant "in this thread" would add, so the person sees exactly
// what it covers.
func (d *channelDeveloper) approve(ctx context.Context, name string, args map[string]any) (bool, string) {
	ask := channelApproverFromContext(ctx)
	if ask == nil {
		return false, "Error: This command needs approval, which is not available here. Do not retry it; tell the person what you wanted to run."
	}
	grant := d.grantFor(name, args)
	decision := ask(ctx, name, args, grant)
	if !decision.approved {
		return false, decision.refusal
	}
	if decision.remember {
		d.remember(ctx, grant)
	}
	return true, ""
}

// call runs one dev_* tool and keeps the thread's project current: naming a
// project or cloning one switches the thread to it, as in Chats.
func (s *Server) channelDeveloperCall(ctx context.Context, d *channelDeveloper, name string, args map[string]any) string {
	if developerMCPEdits[name] {
		return "Error: MCP servers cannot be changed from a channel. Ask the person to do it in Chats or on the MCP page."
	}
	run := s.executeDeveloperTool
	if s.channelDeveloperExec != nil {
		run = s.channelDeveloperExec
	}
	result, err := run(ctx, name, args, d.project)
	if err != nil {
		return "Error: " + err.Error()
	}
	if result.Error == "" && name != "dev_projects" {
		_, explicit := args["project"].(string)
		if (explicit || name == "dev_clone") && result.Space == "" && result.Project != d.project {
			d.project = result.Project
			if err := d.store.SetChannelDeveloperProject(context.WithoutCancel(ctx), d.channelID, d.threadID, d.project); err != nil {
				slog.Warn("channel developer: save project", "channel_id", d.channelID, "error", err)
			}
		}
	}
	return developerToolResultText(result)
}

// developerApprovalFor is the standing grant for one command: `<first word> *`,
// or the exact command when its first word is shell syntax. It mirrors
// helper/chat-developer.ts so a grant means the same thing in Chats and here.
func developerApprovalFor(command string) string {
	command = strings.TrimSpace(command)
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	if strings.ContainsAny(fields[0], "|;&$`()<>") {
		return command
	}
	return fields[0] + " *"
}

// developerCommandApproved reports whether a grant covers the command. A
// prefix grant never covers a command that chains, pipes, substitutes or
// redirects, so `go *` does not allow `go test && rm -rf /`.
func developerCommandApproved(grants []string, command string) bool {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return false
	}
	for _, grant := range grants {
		if !strings.HasSuffix(grant, " *") {
			if grant == trimmed {
				return true
			}
			continue
		}
		if strings.ContainsAny(trimmed, "|;&$`()<>\n") {
			continue
		}
		prefix := strings.TrimSuffix(grant, " *")
		if trimmed == prefix || strings.HasPrefix(trimmed, prefix+" ") {
			return true
		}
	}
	return false
}

// ChannelDeveloperSpacesAPI handles GET and PUT
// /api/v1/channels/{id}/developer-spaces: the caller's own Developer Spaces
// for agent runs in this channel. Only the caller's spaces are accepted; the
// runs act as the caller, so these are never anyone else's.
func (s *Server) ChannelDeveloperSpacesAPI(w http.ResponseWriter, r *http.Request) {
	store, ok := s.store.(service.ChannelDeveloperStorer)
	spaceStore, ok2 := s.store.(service.DeveloperSpaceStorer)
	if !ok || !ok2 {
		nativeError(w, http.StatusServiceUnavailable, "developer spaces unavailable")
		return
	}
	if enabled, err := s.isFeatureEnabled(r.Context(), service.FeatureDeveloperSpaces); err != nil || !enabled {
		nativeError(w, http.StatusNotFound, "Developer Spaces are disabled")
		return
	}
	channelID := r.PathValue("id")
	if r.Method == http.MethodPut {
		var req struct {
			Space  string   `json:"space"`
			Spaces []string `json:"spaces"`
			MCP    []string `json:"developer_mcp"`
			Sets   []string `json:"mcp_sets"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			nativeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		own, err := spaceStore.ListDeveloperSpaces(r.Context())
		if err != nil {
			developerSpaceError(w, err)
			return
		}
		mine := func(id string) bool {
			return slices.ContainsFunc(own, func(sp service.DeveloperSpace) bool { return sp.ID == id })
		}
		req.Space = strings.TrimSpace(req.Space)
		if req.Space != "" && !mine(req.Space) {
			nativeError(w, http.StatusBadRequest, "unknown Developer Space")
			return
		}
		for _, id := range req.Spaces {
			if !mine(strings.TrimSpace(id)) {
				nativeError(w, http.StatusBadRequest, "unknown Developer Space")
				return
			}
		}
		if len(req.MCP) > 128 {
			nativeError(w, 400, "too many MCP servers")
			return
		}
		available := map[string]bool{}
		for _, sp := range own {
			for _, srv := range sp.Config.MCPServers {
				available[sp.ID+"/"+srv.Name] = true
			}
		}
		if slices.ContainsFunc(req.MCP, func(ref string) bool { return strings.HasPrefix(ref, "shared:") }) {
			if pubs, ok := s.store.(service.DeveloperMCPPublisher); ok {
				items, err := pubs.ListDeveloperMCPPublications(r.Context(), "")
				if err != nil {
					developerSpaceError(w, err)
					return
				}
				for _, item := range items {
					if item.Kind == "live" {
						available["shared:"+item.ID] = true
					}
				}
			}
		}
		for _, ref := range req.MCP {
			if !available[ref] {
				nativeError(w, 400, "unknown Developer Space MCP server")
				return
			}
		}
		if len(req.Sets) > 64 {
			nativeError(w, 400, "too many MCP sets")
			return
		}
		for _, name := range req.Sets {
			if s.mcpSetStore == nil {
				nativeError(w, 503, "MCP sets unavailable")
				return
			}
			set, err := s.mcpSetStore.GetMCPSetByName(r.Context(), name)
			if err != nil || set == nil {
				nativeError(w, 400, "unknown MCP set")
				return
			}
		}
		if err := store.SetChannelDeveloperSpaces(r.Context(), channelID, req.Space, req.Spaces, req.MCP, req.Sets); err != nil {
			channelError(w, r, err)
			return
		}
	}
	state, err := store.GetChannelDeveloperState(r.Context(), channelID, "")
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, map[string]any{"space": state.Space, "spaces": state.Spaces, "developer_mcp": state.DeveloperMCP, "mcp_sets": state.MCPSets}, http.StatusOK)
}

// liveDeveloperSpaces drops spaces the person has deleted since choosing
// them: a deleted main space falls back to their default one instead of
// failing every dev_* call in the channel.
func (s *Server) liveDeveloperSpaces(ctx context.Context, space string, spaces []string) (string, []string) {
	if space == "" && len(spaces) == 0 {
		return "", nil
	}
	store, ok := s.store.(service.DeveloperSpaceStorer)
	if !ok {
		return space, spaces
	}
	own, err := store.ListDeveloperSpaces(ctx)
	if err != nil {
		return space, spaces
	}
	exists := func(id string) bool {
		return slices.ContainsFunc(own, func(sp service.DeveloperSpace) bool { return sp.ID == id })
	}
	if space != "" && !exists(space) {
		space = ""
	}
	var live []string
	for _, id := range spaces {
		if exists(id) {
			live = append(live, id)
		}
	}
	return space, live
}
