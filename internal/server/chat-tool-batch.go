package server

import (
	"slices"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// Which tool calls of one model step a Chats background run executes at the
// same time. Mirrors _ui/src/lib/helper/chat-tool-batch.ts (the page's
// loop); both are tested against testdata/chat-tool-batches.json.

// chatToolBatchLimit is how many calls of one step run at the same time.
const chatToolBatchLimit = 8

var chatBatchReadBuiltins = map[string]bool{
	"url_fetch": true, "search_web": true, "file_read": true, "file_glob": true, "file_grep": true, "lsp_query": true,
	"current_time": true, "whoami": true, "memory_read": true, "memory_search": true, "memory_links": true,
	"chat_history_search": true, "chat_history_read": true, "get_user_preferences": true, "decide": true,
	"generate_image": true, "generate_speech": true,
}

var chatBatchReadDeveloper = map[string]bool{
	"dev_spaces": true, "dev_projects": true, "dev_read_file": true, "dev_glob": true, "dev_search": true,
	"dev_lsp": true, "dev_git_status": true, "dev_git_diff": true, "dev_bash_output": true, developerListMCPTool: true,
}

// chatToolBatchClass returns the call's class and the resource it holds;
// class "" means it runs alone. Only neighbouring calls of one class share a
// batch, so a read never overtakes a write the model placed before it, and
// two calls holding the same key (one terminal, one subagent conversation)
// never overlap.
func chatToolBatchClass(source chatRunTool, name string, args map[string]any) (class, key string) {
	switch source.kind {
	case "builtin":
		switch name {
		case "agent_run":
			return "agent", strings.TrimSpace(stringArg(args, "session_id"))
		case "http_request":
			if slices.Contains([]string{"", "GET", "HEAD"}, strings.ToUpper(strings.TrimSpace(stringArg(args, "method")))) {
				return "read", ""
			}
			return "", ""
		case "files_get":
			// Writes a local file that the next call may read.
			return "", ""
		}
		if chatBatchReadBuiltins[name] || strings.HasSuffix(name, "_list") || strings.HasSuffix(name, "_get") {
			return "read", ""
		}
	case "mcp":
		if source.readOnly || isMCPFeatureTool(name) {
			return "read", ""
		}
	case "developer":
		if chatBatchReadDeveloper[name] {
			return "read", ""
		}
		// Commands without a session share the conversation's one terminal.
		if session := strings.TrimSpace(stringArg(args, "session")); name == "dev_bash" && session != "" {
			return "shell", session
		}
	case "subagent":
		return "agent", strings.TrimSpace(stringArg(args, "session_id"))
	case "skill":
		return "agent", ""
	}
	return "", ""
}

// chatToolBatchSize is how many calls, from the first on, run together (at
// least 1). alone names calls that wait for the reader.
func chatToolBatchSize(calls []service.ToolCall, sources map[string]chatRunTool, alone func(service.ToolCall) bool) int {
	first, key := chatToolBatchClass(sources[calls[0].Name], calls[0].Name, calls[0].Arguments)
	if first == "" || alone(calls[0]) {
		return 1
	}
	keys := map[string]bool{key: true}
	size := 1
	for size < len(calls) && size < chatToolBatchLimit {
		call := calls[size]
		class, key := chatToolBatchClass(sources[call.Name], call.Name, call.Arguments)
		if class != first || alone(call) || (key != "" && keys[key]) {
			break
		}
		keys[key] = true
		size++
	}
	return size
}

// parallelToolsPrompt tells the model which calls overlap, so it can ask for
// several at once.
func parallelToolsPrompt(tools []service.Tool) string {
	if len(tools) < 2 {
		return ""
	}
	has := func(name string) bool {
		return slices.ContainsFunc(tools, func(t service.Tool) bool { return t.Name == name })
	}
	out := "Tool calls that do not depend on each other should be made together in one step: neighbouring reads, searches, fetches, image generations and subagents of a step run at the same time. Other calls run one after another, in order."
	if has("dev_bash") {
		out += " To run several dev_bash commands at the same time, call dev_bash once per command in one step, each with its own session name."
	}
	if has("batch_execute") {
		out += " batch_execute runs only built-in tools."
	}
	return out
}
