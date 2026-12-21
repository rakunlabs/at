package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// DeveloperToolListAPI handles GET /api/v1/developer-space/tools: the tool
// definitions Chats offers when a conversation enables the Developer Space
// source, plus the space's state so the page can explain an unusable space.
// With ?project= it also returns that project's AGENTS.md (or CLAUDE.md) as
// "instructions", which the page adds to the system prompt.
func (s *Server) DeveloperToolListAPI(w http.ResponseWriter, r *http.Request) {
	store := s.developerSpaceStore(w)
	if store == nil {
		return
	}
	// ?spaces= (comma separated) are the conversation's attached spaces:
	// their MCP servers join the list.
	ctx := contextWithDeveloperSpaceSet(contextWithDeveloperSpace(r.Context(), developerSpaceFromRequest(r)),
		strings.Split(r.URL.Query().Get("spaces"), ","))
	if r.URL.Query().Has("mcp") {
		ctx = withDeveloperMCPSelection(ctx, strings.Split(r.URL.Query().Get("mcp"), ","))
	}
	*r = *r.WithContext(ctx)
	space, err := resolveDeveloperSpace(ctx, store)
	if err != nil {
		developerSpaceError(w, err)
		return
	}
	tools := make([]map[string]any, 0, len(developerToolDefs))
	mcpOnly := r.URL.Query().Get("mcp_only") == "true"
	if !mcpOnly {
		for _, tool := range developerToolDefs {
			tools = append(tools, map[string]any{
				"name": tool.Name, "description": tool.Description, "input_schema": tool.InputSchema,
				"confirm": developerToolShell[tool.Name], "edits": developerToolEdits[tool.Name],
			})
		}
	}
	out := map[string]any{
		"tools": tools,
		"space": s.developerToolSpaceInfo(ctx, space),
		// The machine wording for the system prompt; empty for containers.
		"environment": s.developerSpaceLabel(ctx),
	}
	usable := (space.Status == service.DeveloperSpaceReady || space.IsMachine()) && !space.ExecutionSuspended
	if project := strings.TrimSpace(r.URL.Query().Get("project")); !mcpOnly && project != "" && usable {
		if in := s.readDeveloperInstructions(ctx, project); in != nil {
			out["instructions"] = in
		}
	}
	// The space's MCP servers: their tools join the list, and a server that
	// could not start is reported so the page can show why.
	if len(space.Config.MCPServers) > 0 || len(developerSpaceSetFromContext(ctx)) > 0 || r.URL.Query().Has("mcp") {
		mcpTools, mcpServers := s.developerMCPToolsFor(ctx)
		for _, tool := range mcpTools {
			tools = append(tools, map[string]any{
				"name": tool.Name, "description": tool.Description, "input_schema": tool.InputSchema,
				"confirm": false, "edits": false, "mcp": true,
			})
		}
		out["tools"] = tools
		out["mcp_servers"] = mcpServers
	}
	httpResponseJSON(w, out, http.StatusOK)
}

type developerToolCallRequest struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	// Project is the conversation's selected project; an explicit project
	// argument wins over it.
	Project string `json:"project"`
	// Space is the conversation's Developer Space; empty is the default.
	Space string `json:"space"`
	// Spaces are the other spaces the conversation attached; the model
	// addresses them with the tools' space argument.
	Spaces    []string `json:"spaces,omitempty"`
	MCP       []string `json:"mcp"`
	MCPOnly   bool     `json:"mcp_only"`
	TraceID   string   `json:"trace_id"`
	SessionID string   `json:"session_id"`
}

// DeveloperToolCallAPI handles POST /api/v1/developer-space/tools/call: one
// Developer Space tool call from a Chats turn. Approval of shell commands is
// asked in the page before this request is sent; the server runs only for
// the caller's own space under its live execution identity.
func (s *Server) DeveloperToolCallAPI(w http.ResponseWriter, r *http.Request) {
	var req developerToolCallRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, developerWriteMaxBytes*2+(1<<20)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		httpResponse(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if (!isDeveloperTool(req.Name) || req.MCPOnly) && !isDeveloperMCPTool(req.Name) {
		httpResponse(w, "unknown Developer Space tool", http.StatusBadRequest)
		return
	}
	if req.Arguments == nil {
		req.Arguments = map[string]any{}
	}
	started := time.Now()
	// The conversation's ID keeps its dev_bash terminals apart from other
	// conversations' (developerShellScope).
	ctx := contextWithDeveloperSpaceSet(contextWithDeveloperSpace(r.Context(), req.Space), req.Spaces)
	ctx = withDeveloperMCPSelection(ctx, req.MCP)
	if id := strings.TrimSpace(req.SessionID); id != "" {
		ctx = contextWithSessionID(ctx, id)
	}
	result, err := s.executeDeveloperTool(ctx, req.Name, req.Arguments, strings.TrimSpace(req.Project))
	if err != nil {
		var runtimeErr *developerRuntimeError
		switch {
		case errors.As(err, &runtimeErr) && runtimeErr.status != http.StatusConflict:
			httpResponse(w, runtimeErr.message, runtimeErr.status)
			return
		case errors.Is(err, service.ErrAccessDenied), errors.Is(err, service.ErrExecutionDenied):
			httpResponse(w, "Developer Space access denied", http.StatusForbidden)
			return
		}
		// Anything else (space stopped, feature off) is the model's to read.
		result = developerToolResult{Error: err.Error()}
	}
	s.recordDeveloperToolObservation(r, req, result, time.Since(started))
	httpResponseJSON(w, result, http.StatusOK)
}

func (s *Server) recordDeveloperToolObservation(r *http.Request, req developerToolCallRequest, result developerToolResult, elapsed time.Duration) {
	if req.TraceID == "" {
		return
	}
	input, _ := json.Marshal(req.Arguments)
	params := llmAuditParams{
		id: ulid.Make().String(), source: "chat", endpoint: r.URL.Path, obsType: service.ObservationTool,
		name: req.Name, traceID: req.TraceID, sessionID: req.SessionID,
		input: string(input), output: developerToolResultText(result), latencyMs: elapsed.Milliseconds(), status: "success",
		metadata: map[string]any{"origin": "developer_space", "project": result.Project, "space": result.Space, "changed": result.Changed},
	}
	if result.Error != "" {
		params.status, params.level, params.errMsg = "error", service.ObservationLevelError, result.Error
	}
	s.recordLLMCallAsync(r.Context(), params)
}
