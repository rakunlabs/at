package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
	"github.com/rakunlabs/at/internal/service/workflow"
)

func agentConnectionsSchema() map[string]any {
	return map[string]any{
		"type": "object", "additionalProperties": map[string]any{"type": "string"},
		"description": "Optional connector slug to connection ID map. Full replacement when provided; omission preserves existing bindings and {} clears them. Per-skill connections override agent defaults.",
	}
}

func agentSkillsSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"description": "Skill IDs or names, or objects with id and optional connections. Full replacement when provided; omission preserves existing skills and [] clears them. Per-skill connections override agent defaults.",
		"items": map[string]any{"anyOf": []any{
			map[string]any{"type": "string"},
			map[string]any{"type": "object", "required": []string{"id"}, "properties": map[string]any{
				"id": map[string]any{"type": "string"}, "connections": agentConnectionsSchema(),
			}},
		}},
	}
}

// multiIDSchema describes an identifier argument that also accepts a list.
// Declaring the array form is what makes the multi-record call discoverable;
// the executors accept it either way (see multiGetIDs), because models were
// already sending arrays into a single-string read and getting told the
// argument was missing.
func multiIDSchema(description string) map[string]any {
	return map[string]any{
		"anyOf": []any{
			map[string]any{"type": "string"},
			map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1},
		},
		"description": description + " Pass an array to fetch several in one call; the reply is then a results envelope and a failing entry is reported per item instead of failing the call.",
	}
}

// builtinToolSchemas holds the wire schemas. The validated runtime registry
// joins these with explicit executors/classes and supplies the builtinTools view.
// Tool definitions are registered here; executors live in builtin-tools-*.go files;
// dispatch lives in builtin-tools-dispatch.go.
var builtinToolSchemas = []builtinToolDef{
	// ─── Original Tools ───
	{
		Name:        "http_request",
		Description: "Make an HTTP request. Supports GET, POST, PUT, DELETE, PATCH, HEAD methods. Returns the response status, headers, and body. Useful for calling APIs, fetching data, or testing endpoints.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"method": map[string]any{
					"type":        "string",
					"description": "HTTP method (GET, POST, PUT, DELETE, PATCH, HEAD)",
					"enum":        []string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD"},
				},
				"url": map[string]any{
					"type":        "string",
					"description": "The URL to send the request to",
				},
				"headers": map[string]any{
					"type":        "object",
					"description": "Optional HTTP headers. A secret variable may be used without revealing it as {\"$ref\":\"variable://KEY\",\"prefix\":\"Bearer \"}; the variable must explicitly allow http_request and the HTTPS destination host.",
				},
				"body": map[string]any{
					"type":        "string",
					"description": "Optional request body (for POST, PUT, PATCH)",
				},
				"timeout": map[string]any{
					"type":        "integer",
					"description": "Request timeout in seconds (default 30, max 120)",
				},
			},
			"required": []string{"method", "url"},
		},
	},
	{
		Name:        "bash_execute",
		Description: "Execute a bash command with daemon-UID host authority (/bin/bash -c). Requires an explicit platform-granted trusted-host workspace policy. This is not a tenant sandbox. Returns stdout.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"description": "The bash command to execute",
				},
				"timeout": map[string]any{
					"type":        "integer",
					"description": "Execution timeout in seconds (positive integer, max 3600). When omitted, uses the remaining enclosing context deadline up to 3600 seconds, or 60 seconds if there is no deadline. The enclosing deadline always takes precedence. Use timeout, not timeout_seconds.",
					"minimum":     1,
					"maximum":     3600,
				},
			},
			"required": []string{"command"},
		},
	},
	{
		Name:        "js_execute",
		Description: "Execute JavaScript code in a sandboxed Goja VM. Available globals: httpGet(url, headers?), httpPost(url, body?, headers?), httpPut(url, body?, headers?), httpDelete(url, headers?), jsonParse(v), toString(v), btoa(v), atob(s), JSON_stringify(v), log.info/warn/error/debug(msg, ...kvPairs). Return a value to produce the tool result.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code": map[string]any{
					"type":        "string",
					"description": "JavaScript code to execute. Use 'return <value>' to produce a result.",
				},
			},
			"required": []string{"code"},
		},
	},
	{
		Name:        "url_fetch",
		Description: "Fetch a URL and return its content. HTML pages are converted to Markdown by default (scripts, styles and navigation removed); use format \"text\" for plain text or \"html\" for the raw page. JSON, plain text and other text responses are returned as-is. Binary responses (images, PDFs, archives) are refused. Simpler than http_request for reading web pages, documentation or API responses.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"url": map[string]any{
					"type":        "string",
					"description": "The http(s) URL to fetch",
				},
				"format": map[string]any{
					"type":        "string",
					"enum":        []string{"markdown", "text", "html"},
					"description": "How to return HTML pages (default markdown). Ignored for non-HTML responses.",
				},
				"timeout": map[string]any{
					"type":        "integer",
					"description": "Timeout in seconds (default 30, max 120)",
				},
				"max_size": map[string]any{
					"type":        "integer",
					"description": "Maximum returned content in bytes (default 102400 = 100KB, max 1048576 = 1MB). Longer content is cut with a notice.",
				},
			},
			"required": []string{"url"},
		},
	},

	// ─── File Tools ───
	{Name: "file_read", Description: "Read file contents from the filesystem. Supports reading specific line ranges for large files. If the path is a directory, lists its contents. Each line is prefixed with its line number.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string", "description": "The absolute or relative path to the file or directory to read"}, "offset": map[string]any{"type": "integer", "description": "The line number to start reading from (1-indexed, default: 1)"}, "limit": map[string]any{"type": "integer", "description": "The maximum number of lines to read (default: 2000)"}}, "required": []string{"file_path"}}},
	{Name: "file_write", Description: "Create new files or overwrite existing ones. Automatically creates parent directories if they don't exist.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string", "description": "The absolute or relative path to the file to write"}, "content": map[string]any{"type": "string", "description": "The content to write to the file"}}, "required": []string{"file_path", "content"}}},
	{Name: "file_edit", Description: "Modify existing files using exact string replacement. Finds the old_string in the file and replaces it with new_string. Fails if old_string is not found or if multiple matches exist (unless replace_all is true).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string", "description": "The absolute or relative path to the file to modify"}, "old_string": map[string]any{"type": "string", "description": "The exact text to find and replace"}, "new_string": map[string]any{"type": "string", "description": "The replacement text (must be different from old_string)"}, "replace_all": map[string]any{"type": "boolean", "description": "Replace all occurrences of old_string (default: false)"}}, "required": []string{"file_path", "old_string", "new_string"}}},
	{Name: "file_multiedit", Description: "Perform multiple sequential string replacements on a single file. Each edit is applied in order. Useful for making several changes to one file in a single operation.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string", "description": "The absolute or relative path to the file to modify"}, "edits": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"old_string": map[string]any{"type": "string", "description": "The text to replace"}, "new_string": map[string]any{"type": "string", "description": "The replacement text"}, "replace_all": map[string]any{"type": "boolean", "description": "Replace all occurrences (default: false)"}}, "required": []string{"old_string", "new_string"}}, "description": "Array of edit operations to perform sequentially"}}, "required": []string{"file_path", "edits"}}},
	{Name: "file_patch", Description: "Apply a unified diff/patch to a file. Useful for applying diffs and patches. Requires the 'patch' command on the server.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string", "description": "The absolute or relative path to the file to patch"}, "diff": map[string]any{"type": "string", "description": "The unified diff content to apply"}}, "required": []string{"file_path", "diff"}}},
	{Name: "file_glob", Description: "Find files by glob pattern matching. Returns matching file paths sorted by modification time (newest first). Automatically skips hidden directories, node_modules, vendor, .git, etc.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"pattern": map[string]any{"type": "string", "description": "The glob pattern to match files against (e.g. '*.go', '*.ts', 'README*')"}, "path": map[string]any{"type": "string", "description": "The directory to search in (default: current directory)"}}, "required": []string{"pattern"}}},
	{Name: "file_grep", Description: "Search file contents using regular expressions. Returns file paths and line numbers with matching content, sorted by file modification time. Automatically skips binary files and common large directories.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"pattern": map[string]any{"type": "string", "description": "The regex pattern to search for in file contents"}, "path": map[string]any{"type": "string", "description": "The directory to search in (default: current directory)"}, "include": map[string]any{"type": "string", "description": "File pattern to include (e.g. '*.go', '*.ts')"}}, "required": []string{"pattern"}}},
	{Name: "file_list", Description: "List files and directories in a given path with details (type, size, modification date). Supports glob pattern filtering.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string", "description": "The directory path to list (default: current directory)"}, "pattern": map[string]any{"type": "string", "description": "Optional glob pattern to filter entries (e.g. '*.go')"}}}},

	{Name: "files_get", Description: "Read from workspace Files (the Files page, on whatever storage backend is configured). With a folder path (or empty for the root) it lists entries. With a file path it downloads the file into the run's work directory (AT_WORK_DIR) so other tools can use it, and returns the local path.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"path":        map[string]any{"type": "string", "description": "Path inside Files, e.g. 'references/fireplace.jpg' or a folder like 'references'. Empty lists the root."},
		"destination": map[string]any{"type": "string", "description": "Local file to write, relative to AT_WORK_DIR or absolute inside it. Default: the file's name in AT_WORK_DIR."},
	}}},
	{Name: "files_put", Description: "Copy a finished local file (under AT_WORK_DIR) into workspace Files at a chosen folder, so a person sees it on the Files page. Works for large media; the file must be completely written first. Refuses to replace an existing file unless overwrite is true.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"source":    map[string]any{"type": "string", "description": "Local file, relative to AT_WORK_DIR or absolute inside it."},
		"path":      map[string]any{"type": "string", "description": "Destination folder inside Files, e.g. 'quiet-before-the-light/2026-12-04-christmas'. Empty = the root."},
		"name":      map[string]any{"type": "string", "description": "File name in Files. Default: the source file's name."},
		"overwrite": map[string]any{"type": "boolean", "description": "Replace an existing file with the same path. Default false."},
	}, "required": []string{"source"}}},

	// ─── Task Management Tools ───
	{Name: "todo_write", Description: "Create or update a task/todo list to track progress during complex multi-step operations. Each item has content, status (pending/in_progress/completed/cancelled), and priority (high/medium/low).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"todos": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"content": map[string]any{"type": "string", "description": "Brief description of the task"}, "status": map[string]any{"type": "string", "description": "Current status: pending, in_progress, completed, cancelled", "enum": []string{"pending", "in_progress", "completed", "cancelled"}}, "priority": map[string]any{"type": "string", "description": "Priority level: high, medium, low", "enum": []string{"high", "medium", "low"}}}, "required": []string{"content", "status", "priority"}}, "description": "The complete todo list (replaces any existing list)"}}, "required": []string{"todos"}}},
	{Name: "todo_read", Description: "Read the current todo list state. Returns all todo items with their content, status, and priority.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "batch_execute", Description: "Execute multiple built-in tools in parallel. Each tool call runs concurrently and results are collected. Maximum 25 tool calls per batch. Cannot call batch_execute recursively.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"tool_calls": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string", "description": "The name of the built-in tool to execute"}, "arguments": map[string]any{"type": "object", "description": "Arguments for the tool"}}, "required": []string{"name"}}, "description": "Array of tool calls to execute in parallel"}}, "required": []string{"tool_calls"}}},
	codeModeToolDef,
	webSearchToolDef,
	{Name: "agent_run", Description: "Run one of this agent's configured subagents in a fresh isolated context, or continue an earlier run of it with session_id. Foreground returns the final result and a session_id; background returns a run ID for agent_run_status. Use durable organization tools for accountable task delegation.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"agent": map[string]any{"type": "string", "description": "Allowed subagent ID or name"}, "task": map[string]any{"type": "string", "description": "Self-contained task for the subagent"}, "context": map[string]any{"type": "string", "description": "Optional constraints or background needed to complete the task"}, "background": map[string]any{"type": "boolean", "description": "Run asynchronously and return a run ID"}, "session_id": map[string]any{"type": "string", "description": "Continue an earlier run of the same subagent: pass the session_id its result returned, and the subagent keeps that conversation (kept for an hour)"}}, "required": []string{"agent", "task"}}},
	{Name: "agent_run_status", Description: "Read the status and final result of an ephemeral background agent_run owned by this execution identity.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"run_id": map[string]any{"type": "string"}}, "required": []string{"run_id"}}},
	{Name: "agent_run_cancel", Description: "Cancel an ephemeral background agent_run owned by this execution identity. Cancellation automatically cascades to its background descendants.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"run_id": map[string]any{"type": "string"}}, "required": []string{"run_id"}}},

	// ─── Decision Tools ───
	{Name: "decide", Description: "Classify or score something with a decision model (provider type systemone, e.g. Laya or TypeSafe Jev, or an OpenAI API-key provider using gpt-6-luna) instead of reasoning it out yourself. One fast call returns typed answers with calibrated probabilities. Question types: choice (pick one criteria key), score (ordinal level from a criteria list), noul (probability the statement is true; also accepted as predicate). Always give instructions. Prefer a two-option choice over noul for yes/no questions. Answers listed in low_confidence should be verified or escalated.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"provider":       map[string]any{"type": "string", "description": "Key of a decision provider, optionally provider/model"},
		"model":          map[string]any{"type": "string", "description": "Checkpoint (systemone: auto, english, multilingual, typed-decisions; openai: gpt-6-luna). Omit for the provider default"},
		"state":          map[string]any{"description": "The text, or a JSON object, the questions are about"},
		"questions":      map[string]any{"type": "object", "description": "Map of question ID to {type: choice|score|noul, instructions: string, criteria: object (choice: key → description) | array (score: level descriptions)}", "additionalProperties": map[string]any{"type": "object"}},
		"min_confidence": map[string]any{"type": "number", "description": "Optional 0–1 threshold; answers below it are listed in low_confidence"},
	}, "required": []string{"provider", "state", "questions"}}},

	// ─── Image Tools ───
	{Name: "generate_image", Description: generateImageUsage, InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"provider":           map[string]any{"type": "string", "description": "Key of the image-capable provider, optionally provider/model (e.g. openai or openai/gpt-image-2.5-flare). May be omitted when only one image-capable provider exists; an error then lists the valid keys"},
		"prompt":             map[string]any{"type": "string", "description": "Detailed description of the image to create, or of the change to make when reference images are given"},
		"model":              map[string]any{"type": "string", "description": "Image model. Defaults to gpt-image-2 (works with ChatGPT/Codex and API keys); API keys also accept gpt-image-2.5-flare or gpt-image-2.5-sunburst, MiniMax uses image-01"},
		"size":               map[string]any{"type": "string", "description": "e.g. 1024x1024, 1536x1024 (landscape), 1024x1536 (portrait) or auto"},
		"quality":            map[string]any{"type": "string", "description": "low, medium, high or auto"},
		"background":         map[string]any{"type": "string", "enum": []string{"auto", "opaque", "transparent"}, "description": "transparent for cutouts, logos and stickers"},
		"n":                  map[string]any{"type": "integer", "minimum": 1, "maximum": generateImageMaxCount, "description": "Number of images (default 1)"},
		"reference_images":   map[string]any{"type": "array", "maxItems": generateImageMaxReferences, "items": map[string]any{"type": "string"}, "description": "Images to edit or combine (up to 5): a media_id or download_url from an earlier generate_image result, a public https URL, or a data:image/...;base64 URL. With references the call edits them according to prompt instead of generating from scratch. OpenAI providers only."},
		"expires_in_seconds": map[string]any{"type": "integer", "minimum": 60, "maximum": 604800, "description": "Lifetime of each download_url when called through an external MCP client (default 86400 = 24 hours, maximum 7 days)"},
	}, "required": []string{"prompt"}}},

	// ─── Speech Tools ───
	{Name: "generate_speech", Description: generateSpeechUsage, InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"text":               map[string]any{"type": "string", "description": "The exact words to speak (up to 20000 characters)"},
		"provider":           map[string]any{"type": "string", "description": "Key of a speech-capable provider (OpenAI with an API key, or MiniMax), optionally provider/model. May be omitted when only one exists; an error then lists the valid keys"},
		"model":              map[string]any{"type": "string", "description": "Speech model. OpenAI defaults to gpt-realtime-2.1-mini (Realtime API); gpt-4o-mini-tts and tts-1 work until OpenAI shuts them down on 2027-01-06. MiniMax defaults to speech-2.8-hd"},
		"voice":              map[string]any{"type": "string", "description": "OpenAI: alloy, ash, ballad, coral, echo, sage, shimmer, verse, marin (default) or cedar, or a custom voice ID voice_…; MiniMax: a voice ID"},
		"instructions":       map[string]any{"type": "string", "description": "How to speak: tone, emotion, pace, accent (OpenAI)"},
		"speed":              map[string]any{"type": "number", "minimum": 0.25, "maximum": 1.5, "description": "Playback speed multiplier, 0.25–1.5 (default 1)"},
		"format":             map[string]any{"type": "string", "enum": []string{"mp3", "wav", "opus", "aac", "flac"}, "description": "Audio format (default mp3)"},
		"expires_in_seconds": map[string]any{"type": "integer", "minimum": 60, "maximum": 604800, "description": "Lifetime of the download_url when called through an external MCP client (default 86400)"},
	}, "required": []string{"text"}}},

	// ─── User Preference Tools ───
	sendEmailToolDef,
	channelPostToolDef,
	{Name: "telegram_notify", Description: "Send a short progress notification to the Telegram chat that started the current task (for example 'Started', 'Topic selected: …', 'Uploaded privately: <url>'). The destination is the task's own chat and cannot be chosen; outside a Telegram-started task nothing is sent and the result says so. Keep messages short; at most 20 per task. The final result is delivered automatically, so do not repeat it here.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string", "description": "Plain text, at most 1500 characters"}}, "required": []string{"message"}}},
	{Name: "run_log", Description: "Record progress in the run log of the cron schedule that started this work, shown on the Cron schedules page. Call it at meaningful milestones (for example 'Topic selected: …', 'Video rendered', 'Uploaded: <url>') and once at the end with status completed, partial or failed plus a one-line summary of what was and was not done, so a person can tell from the log whether the run achieved its goal. The run is the current one and cannot be chosen; outside a scheduled run nothing is recorded and the result says so. At most 200 entries per run. telegram_notify messages are recorded here automatically, so do not repeat them.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"message": map[string]any{"type": "string", "description": "Plain text, at most 1500 characters"}, "status": map[string]any{"type": "string", "enum": []string{"completed", "partial", "failed"}, "description": "Only for the final report: the outcome of the whole run"}}, "required": []string{"message"}}},
	{Name: "current_time", Description: "Get the current date and time from the server clock, in UTC and an optional IANA timezone (for example Europe/Istanbul). Defaults to UTC; does not automatically read saved user preferences. Returns RFC3339 timestamps, Unix seconds and UTC offset seconds. Requires no host execution.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"timezone": map[string]any{"type": "string", "description": "IANA timezone name, e.g. Europe/Istanbul or America/New_York. Defaults to UTC."}}}},
	{Name: "whoami", Description: "Identify the signed-in user this conversation runs as: account ID, username, full name, verified email, current workspace and role, plus linked sign-in identities. Takes no arguments; the answer comes from the authenticated session and cannot be changed by the conversation.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "set_user_preference", Description: "Save timezone, location or language for the authenticated account this run executes as. Values persist across sessions. Application settings and secret preferences cannot be changed.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string", "enum": []string{"timezone", "location", "language"}, "description": "Personal preference key"}, "value": map[string]any{"description": "Preference value — can be a string or a JSON object (e.g. 'Europe/Istanbul' or {\"city\": \"Istanbul\", \"country\": \"Turkey\"})"}}, "required": []string{"key", "value"}}},
	{Name: "get_user_preferences", Description: "Retrieve non-secret timezone, location and language preferences for the authenticated account this run executes as. Application settings and credentials are excluded.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},

	// ─── Workflow & Trigger Management Tools ───
	{Name: "workflow_list", Description: "List all workflows in the system. Returns a summary of each workflow including ID, name, description, node/edge counts, and timestamps.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "workflow_get", Description: "Get a workflow's full details including its graph (nodes and edges). Use this to inspect an existing workflow's structure before modifying it.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The workflow ID.")}, "required": []string{"id"}}},
	{Name: "workflow_create", Description: "Create a new workflow: a DAG of nodes and edges shown on an infinite canvas the user reads. Handles (use these exact IDs in edges; an unknown handle is rejected with the valid list):\n- input: out \"data\" (legacy \"output\" also works)\n- output: in \"input\"\n- agent_call: data agent_id (stored agent) or provider/model/system_prompt, max_iterations; in \"prompt\", \"context\", \"attachments\", \"skills\", \"mcp\", \"agents\"; out \"response\", \"files\", \"image\"\n- skill_config / mcp_config / agent_config: resource nodes; out \"skills\" / \"mcp_urls\" / \"agent\" into the agent_call input of the same name (mcp_urls → \"mcp\", agent → \"agents\")\n- template: data template (Go text/template); in \"data\"; out \"text\"\n- conditional: data expression (JS); in \"data\"; out \"true\", \"false\"\n- loop: data expression (JS returning an array), concurrency 1-50 (default 10), on_item_error stop|continue; in \"data\"; out \"item\" (the next steps run once per item)\n- collect: closes the nearest loop; in \"item\" (from the last step of the loop); out \"data\" (all results in order), \"errors\", \"count\". Everything after it runs once\n- script: data code (JS); in \"data\"; out \"result\", \"true\", \"false\", \"always\"\n- exec: data command, language bash|python; in \"data\"; out \"true\", \"false\", \"always\"\n- http_request: in \"data\", \"values\"; out \"success\", \"error\", \"always\"\n- chat_reply: data session_id; in \"message\", \"data\"; out \"success\", \"error\", \"always\"\n- log: in \"data\"; out \"data\". gate: in \"data\", \"signal\"; out \"data\". wait/filter/edit_fields/aggregate: in/out \"data\". merge: in \"left\", \"right\"; out \"data\". switch: in \"data\"; out \"case_<id>\", \"fallback\"\n- email: in \"data\", \"values\", \"attachments\", \"inline_images\"; out \"success\", \"error\", \"always\"\n- channel_post: data channel (name), message (Markdown template, @name mentions; a mentioned agent starts working), thread; in \"data\", \"values\", \"attachments\"; out \"success\", \"error\", \"always\"\n- workflow_call: in \"inputs\"; out \"output\", \"files\". decision: in \"state\"; out \"decided\", \"escalate\"\n- http_trigger / cron_trigger: out \"output\" (prefer the Cron schedules page for schedules)\nAnnotations (no handles, never in edges): sticky_note {data: {text: markdown, color: \"#fef08a\"}, width, height} and group {data: {label, color}, width, height}. Explain the workflow with them: a title/summary note above the flow, a short note beside non-obvious steps (what it does, why, failure behaviour), and groups around stages. Layout: by default (layout=auto_if_needed) nodes left at the origin or stacked on each other are laid out automatically — left to right by dependency, branches in rows 300px apart, columns 400px apart, resource nodes under their agent — and notes that would cover a step are moved above the flow. Pass explicit positions with layout=keep to place everything yourself (cards are ~300x220; never overlap), or layout=auto to always re-lay the flow. Edges may not form a loop.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string", "description": "Workflow name"}, "description": map[string]any{"type": "string", "description": "Workflow description"}, "layout": map[string]any{"type": "string", "enum": []string{"auto_if_needed", "auto", "keep"}, "description": "auto_if_needed (default): lay out piled-up nodes; auto: always lay out the flow; keep: use the given positions"}, "graph": map[string]any{"type": "object", "description": "The workflow graph with nodes and edges arrays. Optional graph.settings: {parallel: true} runs independent steps at the same time, {timeout_seconds: n} limits the run, {durable: true} saves progress so runs survive a restart", "properties": map[string]any{"nodes": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Unique node ID"}, "type": map[string]any{"type": "string", "description": "Node type name"}, "position": map[string]any{"type": "object", "description": "Visual position {x, y}"}, "data": map[string]any{"type": "object", "description": "Node-type-specific configuration"}}, "required": []string{"id", "type"}}}, "edges": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Unique edge ID"}, "source": map[string]any{"type": "string", "description": "Source node ID"}, "target": map[string]any{"type": "string", "description": "Target node ID"}, "source_handle": map[string]any{"type": "string", "description": "Source output port name (default: output)"}, "target_handle": map[string]any{"type": "string", "description": "Target input port name (default: input)"}}, "required": []string{"id", "source", "target"}}}}, "required": []string{"nodes", "edges"}}}, "required": []string{"name", "graph"}}},
	{Name: "workflow_update", Description: "Update an existing workflow. You can update the name, description, and/or the graph. Only provided fields are changed. A new version is created and activated by default so the changes take effect. If activate is false, the update remains a draft and you MUST call workflow_activate with the returned version later.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The workflow ID to update"}, "name": map[string]any{"type": "string", "description": "New workflow name (optional)"}, "description": map[string]any{"type": "string", "description": "New workflow description (optional)"}, "graph": map[string]any{"type": "object", "description": "New workflow graph with nodes and edges (optional). Same node/handle rules as workflow_create; send the complete graph including existing sticky notes and groups, which are kept where they are."}, "layout": map[string]any{"type": "string", "enum": []string{"auto_if_needed", "auto", "keep"}, "description": "auto_if_needed (default): lay out piled-up nodes; auto: always re-lay the flow; keep: use the given positions"}, "activate": map[string]any{"type": "boolean", "description": "Activate the newly created version immediately so changes take effect (default: true)"}}, "required": []string{"id"}}},
	{Name: "workflow_activate", Description: "Activate a workflow version so its changes take effect. Always call this after workflow_update using the version returned by that tool.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The workflow ID"}, "version": map[string]any{"type": "integer", "description": "The workflow version to activate", "minimum": 1}}, "required": []string{"id", "version"}}},
	{Name: "workflow_delete", Description: "Delete a workflow and all its associated triggers.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The workflow ID to delete"}}, "required": []string{"id"}}},
	{Name: "workflow_run", Description: "Execute a workflow. Can run synchronously (waits for output) or asynchronously (returns immediately).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The workflow ID to run"}, "inputs": map[string]any{"type": "object", "description": "Input data to pass to the workflow (optional)"}, "sync": map[string]any{"type": "boolean", "description": "If true, wait for workflow completion and return outputs (default: false)"}}, "required": []string{"id"}}},
	{Name: "trigger_list", Description: "List workflow triggers. Optionally filter by workflow ID and/or scope (user identity). Shows trigger type (http/cron), config, alias, and enabled status.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"workflow_id": map[string]any{"type": "string", "description": "Filter triggers by workflow ID (optional — lists all if omitted)"}, "scope": map[string]any{"type": "string", "description": "Filter triggers by scope/owner (e.g., telegram chat_id). Only shows triggers created by this scope."}}}},
	{Name: "trigger_create", Description: "Create a cron or HTTP trigger. Target either a workflow (workflow_id) or, for cron only, an organization (organization_id): each tick then opens one task for the organization's head agent with task_title/task_description, like a Telegram /new. Set notify_bot_id + notify_chat_id to send the start message, telegram_notify progress and the result to that Telegram chat (must be an allowed user of the bot). A trigger only runs after a person approves its execution identity: the result carries binding_required, the user sees an approval prompt in chat (or uses the Cron schedules page), so ask them to approve it. Agents working on a scheduled run record milestones and the final outcome with run_log.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"workflow_id": map[string]any{"type": "string", "description": "Workflow ID to trigger (omit when organization_id is set)"}, "organization_id": map[string]any{"type": "string", "description": "Organization whose head agent receives a new task on each cron tick (omit when workflow_id is set)"}, "task_title": map[string]any{"type": "string", "description": "Organization schedules: task title; the run date is appended"}, "task_description": map[string]any{"type": "string", "description": "Organization schedules: the task brief given to the head agent"}, "max_iterations": map[string]any{"type": "number", "description": "Organization schedules: per-task iteration budget (0 = agent default)"}, "notify_bot_id": map[string]any{"type": "string", "description": "Organization schedules: Telegram bot config ID used for notifications"}, "notify_chat_id": map[string]any{"type": "string", "description": "Organization schedules: numeric Telegram user ID (private chat) that receives notifications"}, "type": map[string]any{"type": "string", "description": "Trigger type: 'cron' or 'http'", "enum": []string{"cron", "http"}}, "schedule": map[string]any{"type": "string", "description": "Cron expression (for cron type). Examples: '0 6 * * *' (daily 6 AM), '*/30 * * * *' (every 30 min), '0 9 * * 1-5' (weekdays 9 AM)"}, "timezone": map[string]any{"type": "string", "description": "IANA timezone for cron schedule. Default: UTC. Examples: 'Europe/Istanbul', 'America/New_York'"}, "payload": map[string]any{"type": "object", "description": "JSON payload to pass as workflow inputs when triggered"}, "entry_node_id": map[string]any{"type": "string", "description": "Optional: specific input node ID to trigger (for multi-entry workflows)"}, "alias": map[string]any{"type": "string", "description": "Optional human-friendly alias (must be unique)"}, "scope": map[string]any{"type": "string", "description": "Owner scope (e.g., telegram chat_id). Used to isolate triggers per user. ALWAYS set this from the user context."}, "enabled": map[string]any{"type": "boolean", "description": "Whether the trigger is active. Default: true"}}, "required": []string{"type"}}},
	{Name: "trigger_get", Description: "Get details of a specific trigger by ID.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("Trigger ID.")}, "required": []string{"id"}}},
	{Name: "trigger_update", Description: "Update a trigger's schedule, payload, enabled status or, for organization schedules, its task and notification fields.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Trigger ID to update"}, "task_title": map[string]any{"type": "string", "description": "Organization schedules: new task title"}, "task_description": map[string]any{"type": "string", "description": "Organization schedules: new task brief"}, "max_iterations": map[string]any{"type": "number", "description": "Organization schedules: per-task iteration budget"}, "notify_bot_id": map[string]any{"type": "string", "description": "Organization schedules: Telegram bot config ID (empty string clears)"}, "notify_chat_id": map[string]any{"type": "string", "description": "Organization schedules: Telegram user ID (empty string clears)"}, "schedule": map[string]any{"type": "string", "description": "New cron expression"}, "timezone": map[string]any{"type": "string", "description": "New timezone"}, "payload": map[string]any{"type": "object", "description": "New payload"}, "enabled": map[string]any{"type": "boolean", "description": "Enable or disable the trigger"}}, "required": []string{"id"}}},
	{Name: "trigger_delete", Description: "Delete a trigger by ID.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Trigger ID to delete"}}, "required": []string{"id"}}},

	// ─── Persistent Task (Issue Tracker) Tools ───
	{Name: "task_create", Description: "Create a persistent task/issue in the AT database. When called while working inside an existing task, this creates a CHILD task of the current task by default. To intentionally create an unrelated root task from task context, pass root=true and a reason.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"title": map[string]any{"type": "string", "description": "Task title"}, "description": map[string]any{"type": "string", "description": "Task description (markdown supported)"}, "organization_id": map[string]any{"type": "string", "description": "Organization ID. Required for the task to be runnable: task_process refuses a task with no organization. Omitted inside task context, where it is inherited from the current task."}, "assigned_agent_id": map[string]any{"type": "string", "description": "Agent ID to assign this task to"}, "priority_level": map[string]any{"type": "string", "description": "Priority: critical, high, medium, low", "enum": []string{"critical", "high", "medium", "low"}}, "parent_id": map[string]any{"type": "string", "description": "Parent task ID for sub-tasks. In task context this must be omitted or equal to the current task unless root=true is used."}, "status": map[string]any{"type": "string", "description": "Initial status (default: todo).", "enum": service.TaskStatuses}, "max_iterations": map[string]any{"type": "number", "description": "Per-task override of the agent's max iterations. 0 = use agent default."}, "root": map[string]any{"type": "boolean", "description": "Only in task context: create an unrelated root task instead of a child task. Requires reason."}, "reason": map[string]any{"type": "string", "description": "Required when root=true in task context; explains why this is not a child task."}}, "required": []string{"title"}}},
	{Name: "task_list", Description: "List tasks as compact summaries, newest first, with optional filtering. Returns at most `limit` rows; use `offset` to page. For one task's full detail use task_get.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"status": map[string]any{"type": "string", "description": "Filter by status.", "enum": service.TaskStatuses}, "organization_id": map[string]any{"type": "string", "description": "Filter by organization ID"}, "assigned_agent_id": map[string]any{"type": "string", "description": "Filter by assigned agent ID"}, "limit": map[string]any{"type": "number", "description": "Maximum rows to return (default 50, maximum 200)"}, "offset": map[string]any{"type": "number", "description": "Rows to skip, for paging (default 0)"}}}},
	{Name: "task_get", Description: "Get a task with its child-task summaries and recent comments. Long comment bodies are trimmed and internal state comments are omitted; the reply states when anything was elided.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The task ID.")}, "required": []string{"id"}}},
	{Name: "task_update", Description: "Update a task's fields. Only provided fields are changed. Use this to change status (e.g. mark as done), reassign, update description, or set the result.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The task ID to update"}, "title": map[string]any{"type": "string", "description": "New title"}, "description": map[string]any{"type": "string", "description": "New description"}, "status": map[string]any{"type": "string", "description": "New status.", "enum": service.TaskStatuses}, "priority_level": map[string]any{"type": "string", "description": "New priority.", "enum": []string{"critical", "high", "medium", "low"}}, "assigned_agent_id": map[string]any{"type": "string", "description": "New assigned agent ID"}, "result": map[string]any{"type": "string", "description": "Task result/output (typically set when completing a task)"}, "max_iterations": map[string]any{"type": "number", "description": "Per-task override of the agent's max iterations. 0 = use agent default."}}, "required": []string{"id"}}},
	{Name: "task_add_comment", Description: "Add a comment to a task/issue. Useful for providing feedback, requesting changes, or noting decisions.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string", "description": "The task ID to comment on"}, "body": map[string]any{"type": "string", "description": "Comment text (markdown supported)"}, "author_name": map[string]any{"type": "string", "description": "Name of the commenter (default: mcp-user)"}}, "required": []string{"task_id", "body"}}},
	{Name: "task_process", Description: "Trigger async organization delegation on a task. The task's assigned agent (or the org's head agent) will process the task using the LLM-driven delegation loop. Returns immediately (202 Accepted).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The task ID to process"}}, "required": []string{"id"}}},
	{Name: "task_wait", Description: "Wait for an asynchronously processed task to reach a terminal status and return its latest record. Use this immediately after task_process instead of shell sleep commands or repeated task_get polling. Terminal statuses are done, cancelled, and blocked.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The task ID to wait for"}, "timeout_seconds": map[string]any{"type": "number", "description": "Maximum time to wait in seconds (default 300). Capped by this agent's per-tool timeout, so a long wait may return early with timed_out=true; call task_wait again to keep waiting."}}, "required": []string{"id"}}},
	{Name: "task_current", Description: "Return the currently active task with its child-task summaries and recent comments, trimmed the same way as task_get. Only available while working inside a task context.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "task_children", Description: "List child tasks of the currently active task as compact summaries. Use this before creating duplicate follow-up work. Call task_get on a child for its full description and result.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "task_create_child", Description: "Create a child task under the currently active task. This is the correct tool for any new work item derived from the current task. This only records the task — it does NOT start it. Call task_process afterwards to run it, or delegate_to_* to hand the work to a teammate.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"title": map[string]any{"type": "string", "description": "Child task title"}, "description": map[string]any{"type": "string", "description": "Child task description or acceptance criteria"}, "assigned_agent_id": map[string]any{"type": "string", "description": "Agent ID to assign this child task to"}, "priority_level": map[string]any{"type": "string", "description": "Priority: critical, high, medium, low", "enum": []string{"critical", "high", "medium", "low"}}, "status": map[string]any{"type": "string", "description": "Initial status (default: todo).", "enum": service.TaskStatuses}, "max_iterations": map[string]any{"type": "number", "description": "Per-task override of the assigned agent's max iterations. 0 = use agent default."}}, "required": []string{"title"}}},
	{Name: "task_update_current", Description: "Update the currently active task only. Use this instead of task_update while working inside a task context.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"title": map[string]any{"type": "string", "description": "New title"}, "description": map[string]any{"type": "string", "description": "New description"}, "status": map[string]any{"type": "string", "description": "New status.", "enum": service.TaskStatuses}, "priority_level": map[string]any{"type": "string", "description": "New priority.", "enum": []string{"critical", "high", "medium", "low"}}, "assigned_agent_id": map[string]any{"type": "string", "description": "New assigned agent ID"}, "result": map[string]any{"type": "string", "description": "Task result/output"}, "max_iterations": map[string]any{"type": "number", "description": "Per-task override of the agent's max iterations. 0 = use agent default."}}}},
	{Name: "task_comment_current", Description: "Add a comment to the currently active task only.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"body": map[string]any{"type": "string", "description": "Comment text (markdown supported)"}, "author_name": map[string]any{"type": "string", "description": "Name of the commenter. Defaults to the current agent ID."}}, "required": []string{"body"}}},
	{Name: "task_complete", Description: "Finish the active task. For user-facing file delivery, save the final outputs under AT_WORK_DIR and pass artifact_paths so they are copied to workspace Files and linked in the result. Delivery failures block the task. In delegation runs this ends the run immediately.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"result":         map[string]any{"type": "string", "description": "Definitive output delivered to the delegator. Include any paths or findings needed by downstream agents."},
		"artifact_paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": maxTaskArtifacts, "description": "Only final files intended for workspace Files. Absolute paths under AT_WORK_DIR or paths relative to it. Use distinct filenames and finish writing each file before delivery. Omit for machine-readable handoffs that must stay byte-for-byte unchanged."},
	}, "required": []string{"result"}}},
	{Name: "task_block", Description: "Mark the currently active task as blocked with a clear reason or missing dependency. The reason you pass here is the definitive blocker report — include everything needed to unblock. In delegation runs this ends the run immediately; do not plan a follow-up response.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"reason": map[string]any{"type": "string", "description": "Why this task is blocked and what is needed to unblock it"}}, "required": []string{"reason"}}},

	// ─── LLM Trace & Observation Tools ───
	{Name: "llm_trace_list", Description: "List aggregated LLM traces newest-first. Filter by task, organization, agent, session, source, or status to find problematic agent runs.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"task_id": map[string]any{"type": "string", "description": "Filter by task ID"}, "organization_id": map[string]any{"type": "string", "description": "Filter by organization ID"}, "agent_id": map[string]any{"type": "string", "description": "Filter by agent ID"}, "session_id": map[string]any{"type": "string", "description": "Filter by session/root task ID"}, "source": map[string]any{"type": "string", "description": "Filter by source: agent, chat, workflow, gateway, responses"}, "status": map[string]any{"type": "string", "description": "Filter underlying observations by status: ok or error"}, "limit": map[string]any{"type": "number", "description": "Maximum traces to return (default 20, maximum 100)"}, "offset": map[string]any{"type": "number", "description": "Pagination offset"}}}},
	{Name: "llm_trace_get", Description: "Get observations for one LLM trace in chronological order. Returns compact observation metadata by default; set include_bodies=true for request/response and tool IO previews. Use llm_observation_get for one complete untruncated observation.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"trace_id": map[string]any{"type": "string", "description": "Trace ID"}, "include_bodies": map[string]any{"type": "boolean", "description": "Include clipped request/response bodies and tool input/output previews (default false)"}, "limit": map[string]any{"type": "number", "description": "Maximum observations to return (default 100, maximum 500)"}, "offset": map[string]any{"type": "number", "description": "Pagination offset"}}, "required": []string{"trace_id"}}},
	{Name: "llm_observation_get", Description: "Get one complete LLM observation by ID, including full request/response or tool input/output rehydrated from spill files when available.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("Observation ID from llm_trace_get.")}, "required": []string{"id"}}},

	// ─── Organization Management Tools ───
	{Name: "org_create", Description: "Create a new organization. Organizations group agents into teams with hierarchical delegation, budgets, and issue tracking.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string", "description": "Organization name"}, "description": map[string]any{"type": "string", "description": "Organization description"}, "issue_prefix": map[string]any{"type": "string", "description": "Prefix for issue identifiers (e.g. 'YTS' for YTS-1, YTS-2)"}, "head_agent_id": map[string]any{"type": "string", "description": "ID of the head agent who receives incoming tasks"}, "budget_monthly_cents": map[string]any{"type": "number", "description": "Monthly budget in cents (e.g. 5000 = $50)"}, "max_delegation_depth": map[string]any{"type": "number", "description": "Maximum depth of delegation chain (default: 3)"}, "require_board_approval": map[string]any{"type": "boolean", "description": "Require approval for new agent additions"}}, "required": []string{"name"}}},
	{Name: "org_list", Description: "List all organizations with their key details.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "org_get", Description: "Get an organization's full details including its agent roster (hierarchy).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The organization ID.")}, "required": []string{"id"}}},
	{Name: "org_add_agent", Description: "Add an agent to an organization's hierarchy, or create a pending hire_agent approval when the organization requires board approval. Set parent_agent_id to create reporting lines for delegation.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"organization_id": map[string]any{"type": "string", "description": "The organization ID"}, "agent_id": map[string]any{"type": "string", "description": "The agent ID to add"}, "role": map[string]any{"type": "string", "description": "Role in the org (e.g. head, member)"}, "title": map[string]any{"type": "string", "description": "Title/position (e.g. Content Director, Script Writer)"}, "parent_agent_id": map[string]any{"type": "string", "description": "The agent ID of the parent agent in this org's hierarchy (e.g. the Content Director's agent ID). This creates a reporting line from this agent to the parent."}}, "required": []string{"organization_id", "agent_id"}}},
	{Name: "org_task_intake", Description: "Submit a task to an organization for processing. The task is assigned to the org's head agent who delegates to specialist agents. Returns immediately with the task ID while delegation runs in the background. This is the primary way to trigger agent pipelines (e.g. 'create a YouTube Short about X').", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"organization_id": map[string]any{"type": "string", "description": "The organization ID to submit the task to"}, "title": map[string]any{"type": "string", "description": "Task title (e.g. 'Create a short about quantum computing')"}, "description": map[string]any{"type": "string", "description": "Additional context or requirements"}, "priority_level": map[string]any{"type": "string", "description": "Priority: critical, high, medium, low", "enum": []string{"critical", "high", "medium", "low"}}, "max_iterations": map[string]any{"type": "number", "description": "Per-task override of the head agent's max iterations. 0 = use agent default."}}, "required": []string{"organization_id", "title"}}},

	// ─── Agent Management Tools ───
	{Name: "agent_create", Description: "Create a new AI agent with LLM provider, model, system prompt, and tool configuration.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string", "description": "Agent name (unique identifier)"}, "provider": map[string]any{"type": "string", "description": "LLM provider key (configured in AT providers)"}, "model": map[string]any{"type": "string", "description": "Model identifier (e.g. gpt-4o, claude-sonnet-4-20250514)"}, "reasoning_effort": agentReasoningEffortSchema(), "system_prompt": map[string]any{"type": "string", "description": "System prompt that defines the agent's behavior and role"}, "description": map[string]any{"type": "string", "description": "Agent description"}, "skills": agentSkillsSchema(), "connections": agentConnectionsSchema(), "mcp_sets": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "MCP Set names (internal MCPs) to assign to the agent"}, "builtin_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Built-in tool names to enable for the agent"}, "subagents": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agent IDs or names this agent may launch with agent_run"}, "max_iterations": map[string]any{"type": "number", "description": "Maximum agentic loop iterations (default: 10)"}, "tool_timeout": map[string]any{"type": "number", "description": "Per-tool timeout in seconds (default: 60)"}}, "required": []string{"name"}}},
	{Name: "agent_list", Description: "List all AI agents with their key configuration details.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "agent_get", Description: "Get an agent's full details including its complete configuration (provider, model, system prompt, skills, tools).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The agent ID.")}, "required": []string{"id"}}},
	{Name: "agent_update", Description: "Update an agent's configuration. Only provided fields are changed.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The agent ID to update"}, "name": map[string]any{"type": "string", "description": "New agent name"}, "provider": map[string]any{"type": "string", "description": "New LLM provider key"}, "model": map[string]any{"type": "string", "description": "New model identifier"}, "reasoning_effort": agentReasoningEffortSchema(), "system_prompt": map[string]any{"type": "string", "description": "New system prompt"}, "description": map[string]any{"type": "string", "description": "New description"}, "skills": agentSkillsSchema(), "connections": agentConnectionsSchema(), "mcp_sets": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "New MCP set list (replaces existing)"}, "builtin_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "New built-in tools list (replaces existing)"}, "subagents": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "New agent_run allowlist (replaces existing)"}, "max_iterations": map[string]any{"type": "number", "description": "New max iterations"}, "tool_timeout": map[string]any{"type": "number", "description": "New tool timeout in seconds"}}, "required": []string{"id"}}},

	// ─── Skill Management Tools ───
	{Name: "skill_list", Description: "List installed skills and available skill templates. Shows both what's already installed and what templates can be installed.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"category": map[string]any{"type": "string", "description": "Filter templates by category (e.g. 'Content Creation', 'Development', 'Utilities')"}}}},
	{Name: "skill_get", Description: "Get a documentation skill by ID, including its Markdown instructions and resources.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The skill ID.")}, "required": []string{"id"}}},
	{Name: "skill_install_template", Description: "Install a skill from a built-in template. After installation, the skill can be assigned to agents. Check required variables in the response.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"slug": map[string]any{"type": "string", "description": "Template slug identifier (use skill_list to see available templates)"}}, "required": []string{"slug"}}},
	{Name: "skill_create", Description: "Create a reusable documentation skill with Markdown instructions. Skills never register executable tools; instruct the agent to use built-in, MCP, or workflow tools that are configured separately.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":          map[string]any{"type": "string", "description": "Skill name (unique). Lowercase letters, numbers, underscores recommended."},
			"description":   map[string]any{"type": "string", "description": "Short description shown in skill listings"},
			"category":      map[string]any{"type": "string", "description": "Optional category (e.g. 'Content Creation', 'Development', 'Utilities')"},
			"tags":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional tags for grouping/filtering"},
			"system_prompt": map[string]any{"type": "string", "description": "Markdown instructions loaded into the agent context. Code fences are documentation only."},
		},
		"required": []string{"name"},
	}},
	{Name: "skill_update", Description: "Update an existing documentation skill. The full metadata and Markdown instructions are replaced; fetch with skill_get before making a small edit.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":            map[string]any{"type": "string", "description": "The skill ID to update"},
			"name":          map[string]any{"type": "string", "description": "Skill name"},
			"description":   map[string]any{"type": "string", "description": "Short description"},
			"category":      map[string]any{"type": "string", "description": "Category"},
			"tags":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tags"},
			"system_prompt": map[string]any{"type": "string", "description": "Markdown instructions loaded into the agent context"},
			"version":       map[string]any{"type": "string", "description": "Skill version (kept from the existing skill when omitted)"},
			"author":        map[string]any{"type": "string", "description": "Author attribution (kept from the existing skill when omitted)"},
			"license":       map[string]any{"type": "string", "description": "License identifier (kept from the existing skill when omitted)"},
		},
		"required": []string{"id", "name"},
	}},
	{Name: "skill_delete", Description: "Delete a documentation skill by ID. Agents using it will lose its instructions on their next run.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The skill ID to delete"}}, "required": []string{"id"}}},
	{Name: "skill_export", Description: "Export a skill as a portable JSON document (no IDs/timestamps). Use the result as input to skill_import on another instance, or to back up a skill before editing.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The skill ID to export"}}, "required": []string{"id"}}},
	{Name: "skill_import", Description: "Import a skill from a portable JSON document (the shape produced by skill_export). Creates a new skill with a fresh ID. Pass the export object directly.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":          map[string]any{"type": "string", "description": "Skill name"},
			"description":   map[string]any{"type": "string", "description": "Description"},
			"system_prompt": map[string]any{"type": "string", "description": "Markdown instructions; code fences are documentation only"},
			"resources":     map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"}, "media_type": map[string]any{"type": "string"}}, "required": []string{"path", "content"}}, "description": "Text resources bundled beside SKILL.md"},
			"version":       map[string]any{"type": "string", "description": "Skill version declared by the author (semver recommended)"},
			"author":        map[string]any{"type": "string", "description": "Author attribution"},
			"license":       map[string]any{"type": "string", "description": "SPDX-style license identifier (e.g. MIT)"},
		},
		"required": []string{"name"},
	}},
	{Name: "skill_import_url", Description: "Import a single JSON/SKILL.md URL or one or more SKILL.md packages from any Git repository. Repository imports preserve bundled text references for on-demand reading.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string", "description": "File URL or Git clone URL"}, "repository": map[string]any{"type": "boolean", "description": "Treat URL as a Git repository"}, "ref": map[string]any{"type": "string", "description": "Optional Git branch or tag"}, "path": map[string]any{"type": "string", "description": "Optional directory inside the repository"}, "import_all": map[string]any{"type": "boolean", "description": "Import every skill found under path"}, "credential_id": map[string]any{"type": "string", "description": "Optional encrypted Git SSH credential ID"}}, "required": []string{"url"}}},
	{Name: "skill_import_skillmd", Description: "Import a skill by parsing raw Anthropic SKILL.md content. Frontmatter must contain at least `name` and `description`; the body becomes the skill's system_prompt.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"content": map[string]any{"type": "string", "description": "Raw SKILL.md content"}}, "required": []string{"content"}}},

	// ─── MCP Server / MCP Set Management Tools ───
	{Name: "mcp_server_list", Description: "List all general (gateway-facing) MCP servers. These expose composed tool sets (HTTP tools, upstream MCPs, builtins, workflows) over a gateway MCP endpoint. Endpoints require bearer auth unless public is true.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "mcp_server_get", Description: "Get full details of a gateway-facing MCP server, including its HTTP tools, upstream MCPs, builtins, and workflows.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The MCP server ID.")}, "required": []string{"id"}}},
	{Name: "mcp_server_create", Description: "Create a new gateway-facing MCP server. The `config` object can declare HTTP tools, upstream MCP servers (HTTP or stdio), enabled builtin tool names, and workflow IDs. Once created, agents and external MCP clients can call its tools after a person approves its Run as account (the result carries binding_required and the user is shown an approval prompt).", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":        map[string]any{"type": "string", "description": "MCP server name (unique, used in the public URL)"},
			"description": map[string]any{"type": "string", "description": "Description"},
			"public":      map[string]any{"type": "boolean", "description": "Allow unauthenticated MCP clients to access this server"},
			"config": map[string]any{
				"type":        "object",
				"description": "MCP server configuration",
				"properties": map[string]any{
					"description":           map[string]any{"type": "string"},
					"http_tools":            map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Custom HTTP tools: [{name, description, method, url, headers?, body_template?, input_schema}]"},
					"mcp_upstreams":         map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Upstream MCP servers to proxy: [{url, headers?} or {command, args?, env?}]"},
					"enabled_builtin_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Builtin tool names to expose (e.g. 'http_request', 'task_create')"},
					"workflow_ids":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Workflow IDs to expose as named tools"},
					"published_skills":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Skill IDs or names served to MCP clients through the MCP Skills extension (skills/list, skill:// resources), at most 100"},
					"proxy_upstream_skills": map[string]any{"type": "boolean", "description": "Also republish the skills of the MCP sets' upstream servers under skill://upstream.<server>/"},
					"fetch_mode":            map[string]any{"type": "string"},
					"default_num_results":   map[string]any{"type": "integer"},
					"token_variable":        map[string]any{"type": "string"},
					"token_user":            map[string]any{"type": "string"},
					"ssh_key_variable":      map[string]any{"type": "string"},
				},
			},
			"servers": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of upstream server names referenced by config"},
			"urls":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional list of public URLs"},
		},
		"required": []string{"name"},
	}},
	{Name: "mcp_server_update", Description: "Update a gateway-facing MCP server. Full replacement: pass the complete intended state. Fetch with mcp_server_get first, mutate, then submit.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":          map[string]any{"type": "string", "description": "The MCP server ID to update"},
			"name":        map[string]any{"type": "string", "description": "MCP server name"},
			"description": map[string]any{"type": "string"},
			"public":      map[string]any{"type": "boolean", "description": "Allow unauthenticated MCP clients to access this server"},
			"config":      map[string]any{"type": "object", "description": "Same shape as mcp_server_create.config"},
			"servers":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"urls":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required": []string{"id", "name"},
	}},
	{Name: "mcp_server_delete", Description: "Delete a gateway-facing MCP server by ID. Existing MCP clients pointed at its URL will start receiving 404 on their next request.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The MCP server ID to delete"}}, "required": []string{"id"}}},

	{Name: "mcp_set_list", Description: "List all MCP Sets — internal MCP configurations agents can be assigned via the `mcp_sets` field on agent_create/agent_update. Each set composes builtins, HTTP tools, upstream MCPs, and workflows.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "mcp_set_get", Description: "Get full details of an MCP Set by ID, including its config.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The MCP Set ID.")}, "required": []string{"id"}}},
	{Name: "mcp_set_create", Description: "Create a new MCP Set. Same config shape as mcp_server_create — the difference is that MCP Sets are consumed internally by agents (referenced by name in agent.mcp_sets) rather than exposed as a public gateway endpoint.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":        map[string]any{"type": "string", "description": "MCP Set name (unique; agents reference it by this name)"},
			"description": map[string]any{"type": "string"},
			"category":    map[string]any{"type": "string"},
			"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"config": map[string]any{
				"type":        "object",
				"description": "Same shape as mcp_server_create.config — see that tool's docs for fields.",
			},
			"servers": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"urls":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required": []string{"name"},
	}},
	{Name: "mcp_set_update", Description: "Update an MCP Set. Full replacement; fetch with mcp_set_get first, mutate, then submit.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":          map[string]any{"type": "string", "description": "The MCP Set ID to update"},
			"name":        map[string]any{"type": "string"},
			"description": map[string]any{"type": "string"},
			"category":    map[string]any{"type": "string"},
			"tags":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"config":      map[string]any{"type": "object"},
			"servers":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"urls":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required": []string{"id", "name"},
	}},
	{Name: "mcp_set_delete", Description: "Delete an MCP Set by ID. Agents currently referencing it by name will lose its tools on their next run.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The MCP Set ID to delete"}}, "required": []string{"id"}}},

	// ─── Provider Tools ───
	{Name: "provider_list", Description: "List all configured LLM providers with their available models. Use this to discover which providers and models are available when creating or updating agents. API keys are redacted.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "provider_get", Description: "Get detailed configuration for a specific LLM provider by key. Shows available models, default model, base URL, and auth type. API keys are redacted.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"key": multiIDSchema("The provider key (e.g. 'openai', 'anthropic', 'groq').")}, "required": []string{"key"}}},

	// ─── Approval Tools ───
	{Name: "approval_list_pending", Description: "List pending approval requests. Approvals are governance decisions like hiring agents, budget changes, or task escalations.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"organization_id": map[string]any{"type": "string", "description": "Filter by organization ID (optional)"}}}},
	{Name: "approval_decide", Description: "Approve or reject a pending approval request.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "The approval ID"}, "status": map[string]any{"type": "string", "description": "Decision: approved, rejected, revision_requested, cancelled", "enum": []string{"approved", "rejected", "revision_requested", "cancelled"}}, "decision_note": map[string]any{"type": "string", "description": "Reason or note for the decision"}}, "required": []string{"id", "status"}}},

	// ─── LSP Tool ───
	{Name: "lsp_query", Description: "Interact with Language Server Protocol (LSP) servers for code intelligence. Supports goToDefinition, findReferences, hover, documentSymbol, workspaceSymbol, goToImplementation. Automatically starts the appropriate LSP server based on file language (Go, TypeScript, JavaScript, Python, Rust, Java, C/C++).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string", "description": "The LSP operation to perform", "enum": []string{"goToDefinition", "findReferences", "hover", "documentSymbol", "workspaceSymbol", "goToImplementation"}}, "file_path": map[string]any{"type": "string", "description": "The absolute path to the file (required for all operations except workspaceSymbol)"}, "line": map[string]any{"type": "integer", "description": "Line number (0-indexed) for position-based operations"}, "character": map[string]any{"type": "integer", "description": "Character offset (0-indexed) within the line"}, "query": map[string]any{"type": "string", "description": "Search query (for workspaceSymbol operation)"}, "language": map[string]any{"type": "string", "description": "Programming language (auto-detected from file extension if omitted). Supported: go, typescript, javascript, python, rust, java, c, cpp"}}, "required": []string{"operation"}}},

	// ─── Bot Config Management Tools ───
	// Tokens are redacted in all responses; pass the real token only when
	// you intentionally need to update it. Most common use case: updating
	// the `custom_commands` array on a bot to add/edit slash commands like
	// /asmr or /silent without going through curl.
	{Name: "bot_list", Description: "List all bot configurations (Telegram, Discord). Tokens are redacted in the response — never returns raw bot tokens. Use this to discover bot IDs before calling bot_get or bot_update.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "bot_get", Description: "Get a single bot config by ID, including its current custom_commands list, allowed users/agents, and routing settings. Token is redacted.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The bot config ID (e.g. '01KQ3AGX7TQY275NBFH8A23751').")}, "required": []string{"id"}}},
	{Name: "bot_update", Description: "Update a bot configuration. PARTIAL update — only the fields you provide are changed; everything else is preserved. The most common use case is editing the `custom_commands` array to add/edit slash commands like /asmr, /silent on a Telegram bot. Pass `custom_commands` as a complete array (full replacement of the list). Each command entry is `{command: 'asmr', description?: 'short text', organization_id?: '01K...', agent_id?: '01K...', brief?: 'task description template, supports {args} substitution', title_prefix?: '[ASMR]', max_iterations?: 0}`. Either organization_id (routes via org head agent) OR agent_id (routes to a specific agent) — if neither is set, the bot's default_agent_id handles the command. Returns the updated config (token redacted).", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":                map[string]any{"type": "string", "description": "The bot config ID to update"},
			"name":              map[string]any{"type": "string", "description": "New bot display name"},
			"platform":          map[string]any{"type": "string", "description": "New platform: 'telegram' or 'discord'"},
			"token":             map[string]any{"type": "string", "description": "New bot token (e.g. Telegram BotFather token). Refused if you accidentally pass the redaction placeholder."},
			"default_agent_id":  map[string]any{"type": "string", "description": "Default agent that handles unknown commands and chat messages"},
			"allowed_agent_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agents the user can /switch to (full replacement of the list)"},
			"channel_agents":    map[string]any{"type": "object", "description": "chat_id → agent_id overrides (full replacement of the map)"},
			"custom_commands": map[string]any{
				"type":        "array",
				"description": "Full replacement of the bot's custom slash-command list. Each entry: {command, description?, organization_id?, video_template_id?, agent_id?, brief?, title_prefix?, max_iterations?}. Video templates require organization_id and ignore brief/title_prefix. The 'command' field is stored without leading slash (a leading '/' is auto-stripped if present).",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command":           map[string]any{"type": "string", "description": "Slash command name without the leading slash, e.g. 'asmr'"},
						"description":       map[string]any{"type": "string", "description": "Short text shown next to the command in /help"},
						"organization_id":   map[string]any{"type": "string", "description": "When set, the command creates a task assigned to this org's head agent (preferred for pipeline orgs)"},
						"agent_id":          map[string]any{"type": "string", "description": "When set (and organization_id is not), the command creates a task directly assigned to this agent"},
						"brief":             map[string]any{"type": "string", "description": "Task description template. The literal token '{args}' is replaced with whatever the user typed after the command."},
						"title_prefix":      map[string]any{"type": "string", "description": "Prefix prepended to the new task's title, e.g. '[ASMR]'"},
						"video_template_id": map[string]any{"type": "string", "description": "Telegram video template ID. Requires organization_id and an explicitly approved sender on a restricted bot. Uses an immutable template snapshot; brief and title_prefix are ignored. Arguments supply the topic."},
						"max_iterations":    map[string]any{"type": "number", "description": "Per-task override of the agent's max_iterations. 0 = use agent default."},
						"schedule":          map[string]any{"type": "string", "description": "Optional 5-field cron (Telegram only). The command then runs automatically as if schedule_chat_id typed it, so that chat gets the start message, telegram_notify progress and the result."},
						"schedule_timezone": map[string]any{"type": "string", "description": "IANA timezone for schedule, e.g. 'Europe/Amsterdam'. Default UTC."},
						"schedule_chat_id":  map[string]any{"type": "string", "description": "Numeric Telegram user ID (private chat) to run as; must be in allowed_users of an allowlist/pending bot."},
						"schedule_args":     map[string]any{"type": "string", "description": "Single-line text placed after the command, replacing {args} in the brief."},
					},
					"required": []string{"command"},
				},
			},
			"access_mode":      map[string]any{"type": "string", "description": "Access policy: 'public', 'allowlist', or 'pending'"},
			"pending_approval": map[string]any{"type": "boolean", "description": "Require admin approval for new users"},
			"allowed_users":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Allowlist of telegram/discord user IDs (full replacement)"},
			"pending_users":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Users waiting on approval (full replacement)"},
			"enabled":          map[string]any{"type": "boolean", "description": "Whether the bot polls/runs. Toggle to start/stop."},
			"user_containers":  map[string]any{"type": "boolean", "description": "Whether each user gets a sandboxed container"},
			"container_image":  map[string]any{"type": "string", "description": "Container image for user_containers mode"},
			"container_cpu":    map[string]any{"type": "string", "description": "CPU limit for user containers, e.g. '500m'"},
			"container_memory": map[string]any{"type": "string", "description": "Memory limit for user containers, e.g. '1Gi'"},
			"speech_to_text":   map[string]any{"type": "string", "description": "STT provider for voice messages: 'none', 'openai', 'whisper'"},
			"whisper_model":    map[string]any{"type": "string", "description": "Whisper model name when speech_to_text is set"},
		},
		"required": []string{"id"},
	}},

	// ─── Bot Lifecycle Tools (Phase 2) ───
	// These complement bot_list/get/update with the lifecycle ops the UI
	// exposes: create a brand-new bot from an external token, delete one,
	// and explicitly start/stop the polling goroutine. The token field is
	// REQUIRED on create — the caller must source a real Telegram/Discord
	// token from outside the system. Every response that echoes a bot
	// record redacts the token field via redactBotToken (same behaviour as
	// bot_get).
	{Name: "bot_create", Description: "Create a new bot configuration. Requires `platform` ('telegram' or 'discord') and `token`. The bot starts receiving messages once a person approves its Run as account: the result carries binding_required and the user is shown an approval prompt that also starts it. Returns the created record with the token redacted.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"platform":          map[string]any{"type": "string", "description": "'telegram' or 'discord'", "enum": []string{"telegram", "discord"}},
			"name":              map[string]any{"type": "string", "description": "Display name for the bot"},
			"token":             map[string]any{"type": "string", "description": "Bot token from Telegram BotFather or Discord developer portal. Required."},
			"default_agent_id":  map[string]any{"type": "string", "description": "Agent that handles unknown commands and chat messages"},
			"allowed_agent_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agents the user can /switch to"},
			"channel_agents":    map[string]any{"type": "object", "description": "chat_id → agent_id overrides (object with string values)"},
			"custom_commands":   map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Slash command list, same shape as bot_update.custom_commands"},
			"access_mode":       map[string]any{"type": "string", "description": "'public', 'allowlist', or 'pending'"},
			"pending_approval":  map[string]any{"type": "boolean"},
			"allowed_users":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"enabled":           map[string]any{"type": "boolean", "description": "Whether the bot polls. Defaults to true; if false, the bot is stored but not started."},
			"user_containers":   map[string]any{"type": "boolean"},
			"container_image":   map[string]any{"type": "string"},
			"container_cpu":     map[string]any{"type": "string"},
			"container_memory":  map[string]any{"type": "string"},
			"speech_to_text":    map[string]any{"type": "string"},
			"whisper_model":     map[string]any{"type": "string"},
		},
		"required": []string{"platform", "token"},
	}},
	{Name: "bot_delete", Description: "Delete a bot configuration by ID. Stops the polling goroutine first if running. Use this to permanently remove a bot — for a temporary stop without losing config, use bot_stop.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Bot config ID"}}, "required": []string{"id"}}},
	{Name: "bot_start", Description: "Start the polling goroutine for a bot. Returns 409-equivalent error if already running. Sets enabled=true on the stored record so the bot auto-starts on the next AT restart.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Bot config ID"}}, "required": []string{"id"}}},
	{Name: "bot_stop", Description: "Stop the polling goroutine for a bot. Returns 409-equivalent error if not running. Sets enabled=false on the stored record so the bot does NOT auto-start on the next AT restart.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Bot config ID"}}, "required": []string{"id"}}},
	{Name: "bot_status", Description: "Get the live runtime status of a bot. Returns {running, platform, started_at} when running, or {running:false} otherwise. This reflects the in-memory polling state, not the `enabled` flag in the DB.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Bot config ID"}}, "required": []string{"id"}}},

	// ─── Provider Write Tools (Phase 2) ───
	// Read-only provider_list / provider_get were already exposed; these
	// add full create/update/delete plus model discovery. Provider records
	// are keyed by `key` (string), NOT by ULID — the UI uses keys like
	// "openai-prod" or "anthropic-main". `api_key` and `refresh_token`
	// are auto-redacted to "***" in any response that echoes the config,
	// matching the HTTP API behaviour. On Update, empty `api_key` /
	// `refresh_token` preserve the existing stored secrets so a fetch +
	// edit + write round-trip can't accidentally clobber them.
	{Name: "provider_create", Description: "Register a new LLM provider. The provider is hot-reloaded into the live registry on success — no restart needed. The `config.type` field selects the adapter (openai, anthropic, gemini, minimax, vertex). API keys are encrypted at rest. Returns the created record with secrets redacted.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key": map[string]any{"type": "string", "description": "Provider key (unique). Used in agent.provider and the public /gateway/v1 routing."},
			"config": map[string]any{
				"type":        "object",
				"description": "LLMConfig",
				"properties": map[string]any{
					"type":     map[string]any{"type": "string", "description": "Adapter type", "enum": service.SupportedProviderTypes},
					"api_key":  map[string]any{"type": "string", "description": "Provider API key (stored encrypted)"},
					"base_url": map[string]any{"type": "string", "description": "Override base URL (e.g. for OpenAI-compatible self-hosted endpoints)"},
					"model":    map[string]any{"type": "string", "description": "Default model ID (returned as 'default_model' in read responses)"},
					"models":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Allowlist of model IDs"},
					"model_limits": map[string]any{
						"type":        "object",
						"description": "Per-model context and maximum output token metadata advertised through /gateway/v1/models. Keys must match an entry in models, or model when models is empty.",
						"additionalProperties": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"context": map[string]any{"type": "integer", "minimum": 1},
								"output":  map[string]any{"type": "integer", "minimum": 1},
							},
							"required": []string{"context", "output"},
						},
					},
					"model_capabilities": map[string]any{
						"type":        "object",
						"description": "Per-model client capability overrides advertised through /gateway/v1/models. Omit a model to use AT's automatic detection.",
						"additionalProperties": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"image_input": map[string]any{"type": "boolean", "description": "Whether the model accepts image input"},
							},
							"required": []string{"image_input"},
						},
					},
					"auth_type":     map[string]any{"type": "string", "description": "For Anthropic-style providers: e.g. 'oauth' or empty"},
					"extra_headers": map[string]any{"type": "object", "description": "Extra HTTP headers added on every request"},
					"proxy":         map[string]any{"type": "string", "description": "HTTP/HTTPS proxy URL"},
					"refresh_token": map[string]any{"type": "string", "description": "Refresh token (stored encrypted) for OAuth-based providers"},
					"rate_limit": map[string]any{
						"type":        "object",
						"description": "Per-provider rate limits (all >= 0; retry_after_cap_ms may be -1 = no cap)",
						"properties": map[string]any{
							"requests_per_minute":     map[string]any{"type": "integer"},
							"input_tokens_per_minute": map[string]any{"type": "integer"},
							"max_concurrent":          map[string]any{"type": "integer"},
							"wait_timeout_ms":         map[string]any{"type": "integer"},
							"retry_after_cap_ms":      map[string]any{"type": "integer", "description": "-1 = no cap, 0 = default, > 0 = explicit cap"},
						},
					},
					"insecure_skip_verify": map[string]any{"type": "boolean"},
				},
				"required": []string{"type"},
			},
		},
		"required": []string{"key", "config"},
	}},
	{Name: "provider_update", Description: "Update an existing LLM provider config. Empty `api_key` or `refresh_token` preserve the current stored secrets (so callers can edit other fields without re-supplying tokens). The provider is hot-reloaded on success.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key":             map[string]any{"type": "string", "description": "Provider key to update"},
			"config":          map[string]any{"type": "object", "description": "Same shape as provider_create.config. config.type is required. An omitted config.template_id keeps the provider's template link."},
			"detach_template": map[string]any{"type": "boolean", "description": "Unlink the provider from its template; it keeps its current values"},
			"reset_template":  map[string]any{"type": "boolean", "description": "Drop this provider's overrides and take every template-managed value (models, prices, limits, capabilities) from the template again"},
		},
		"required": []string{"key", "config"},
	}},
	{Name: "provider_set_model_limit", Description: "Set or clear the advertised context and maximum output token limits for one existing provider model without rewriting the rest of the provider config. The model must already be advertised by the provider. This metadata lets clients such as opencode compact at the correct context boundary; it is not a usage quota.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key":     map[string]any{"type": "string", "description": "Existing provider key"},
			"model":   map[string]any{"type": "string", "description": "Provider-local model ID"},
			"context": map[string]any{"type": "integer", "minimum": 1, "description": "Complete context window in tokens"},
			"output":  map[string]any{"type": "integer", "minimum": 1, "description": "Maximum generated tokens"},
			"clear":   map[string]any{"type": "boolean", "description": "Remove the stored limit for this model; context and output are then ignored"},
		},
		"required": []string{"key", "model"},
	}},
	{Name: "provider_set_model_capability", Description: "Set or clear client-facing capabilities for one existing provider model without rewriting the rest of the provider config. Supplied fields replace detection; omitted ones keep it. input_modalities decides which attachments (image, pdf, audio, video) Chats, OpenCode and other gateway clients may send, and the gateway refuses input outside it; reasoning_efforts lists accepted reasoning levels ([] = non-reasoning); features toggles tool_calling, parallel_tool_calls, structured_output, temperature, web_search and prompt_caching (null restores detection). clear restores automatic detection for the whole model.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key":               map[string]any{"type": "string", "description": "Existing provider key"},
			"model":             map[string]any{"type": "string", "description": "Provider-local model ID"},
			"input_modalities":  map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": service.InputModalities}, "description": "Accepted inputs; must include text"},
			"output_modalities": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": service.OutputModalities}, "description": "Produced outputs"},
			"reasoning_efforts": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": service.ReasoningEffortLevels}, "description": "Reasoning efforts the model accepts; [] means the model does not reason"},
			"features":          map[string]any{"type": "object", "additionalProperties": map[string]any{"type": []string{"boolean", "null"}}, "description": "Feature overrides keyed by " + strings.Join(service.ModelFeatures, ", ")},
			"image_input":       map[string]any{"type": "boolean", "description": "Legacy: add or remove image from the detected inputs. Prefer input_modalities."},
			"clear":             map[string]any{"type": "boolean", "description": "Remove every override for this model and restore automatic detection"},
		},
		"required": []string{"key", "model"},
	}},
	{Name: "model_pricing_list", Description: "List the effective model price table used for cost accounting, budgets and /gateway/v1/model/info. Prices are USD per 1M tokens. Optional provider_key (exact) and model (substring) filters.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"provider_key": map[string]any{"type": "string", "description": "Only rows for this provider key"},
			"model":        map[string]any{"type": "string", "description": "Case-insensitive model substring filter"},
		},
	}},
	{Name: "model_pricing_set", Description: "Set a manual price for one provider_key + model (USD per 1M tokens), like the Pricing page editor. Omitted prices and rules keep their stored value. The row is marked as a manual override, so catalog sync will not overwrite it unless asked; model_pricing_reset restores the synced source price.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"provider_key": map[string]any{"type": "string", "description": "Provider key as configured in AT"},
			"model":        map[string]any{"type": "string", "description": "Provider-local model ID"},
			"input":        map[string]any{"type": "number", "minimum": 0, "description": "Input (prompt) price per 1M tokens"},
			"output":       map[string]any{"type": "number", "minimum": 0, "description": "Output (completion) price per 1M tokens"},
			"cache_read":   map[string]any{"type": "number", "minimum": 0, "description": "Cache read price per 1M tokens"},
			"cache_write":  map[string]any{"type": "number", "minimum": 0, "description": "Cache write price per 1M tokens"},
			"rules": map[string]any{
				"type":        "array",
				"description": "Conditional rates that replace all four base prices for a whole request; the first match wins. Replaces the stored list, [] removes it. Each rule needs input_tokens_over (long context) and/or days/utc (peak hours), plus all four prices.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"input_tokens_over": map[string]any{"type": "integer", "minimum": 1, "description": "Applies above this many input tokens, cache reads and writes included"},
						"days":              map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}}, "description": "UTC weekdays; omit for every day"},
						"utc":               map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "UTC windows such as 01:00-04:00, by request start"},
						"except_dates":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "UTC dates (YYYY-MM-DD) on which the rule does not apply"},
						"input":             map[string]any{"type": "number", "minimum": 0},
						"output":            map[string]any{"type": "number", "minimum": 0},
						"cache_read":        map[string]any{"type": "number", "minimum": 0},
						"cache_write":       map[string]any{"type": "number", "minimum": 0},
					},
					"required": []string{"input", "output", "cache_read", "cache_write"},
				},
			},
		},
		"required": []string{"provider_key", "model"},
	}},
	{Name: "model_pricing_delete", Description: "Delete one stored model price by id, or by provider_key + model. The model then counts as unpriced.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":           map[string]any{"type": "string", "description": "Pricing row ID"},
			"provider_key": map[string]any{"type": "string", "description": "Provider key (with model)"},
			"model":        map[string]any{"type": "string", "description": "Model ID (with provider_key)"},
		},
	}},
	{Name: "model_pricing_reset", Description: "Drop the manual override on one model price (by id, or provider_key + model) and restore the price last synced from a catalog source.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":           map[string]any{"type": "string", "description": "Pricing row ID"},
			"provider_key": map[string]any{"type": "string", "description": "Provider key (with model)"},
			"model":        map[string]any{"type": "string", "description": "Model ID (with provider_key)"},
		},
	}},
	{Name: "model_pricing_sync", Description: "Match configured provider models against a pricing catalog source (default at-pricing: the reviewed AT catalog from GitHub, falling back to the copy bundled in this binary; or llm-prices). Without apply it is a dry run listing new/changed prices; apply=true stores the matches. Manual overrides are kept unless overwrite_overrides=true.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"source":              map[string]any{"type": "string", "enum": []string{"at-pricing", "llm-prices"}, "description": "Catalog source (default at-pricing)"},
			"provider_key":        map[string]any{"type": "string", "description": "Limit to one provider key"},
			"apply":               map[string]any{"type": "boolean", "description": "Store the matched prices (default false = dry run)"},
			"overwrite_overrides": map[string]any{"type": "boolean", "description": "Also replace manually overridden prices"},
		},
	}},
	{Name: "provider_delete", Description: "Delete an LLM provider by key. The provider is also removed from the in-memory registry; agents referencing it will fail until they're updated.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string", "description": "Provider key to delete"}}, "required": []string{"key"}}},
	{Name: "provider_discover_models", Description: "Discover available model IDs for a provider config by calling its model-listing API. Supported types: openai, anthropic, gemini, vertex, vertex-gemini, minimax. Pass an existing `key` to fall back to the stored API key if `config.api_key` is empty (useful when editing a provider whose key is redacted). Returns {models: [...]}.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"config": map[string]any{
				"type":        "object",
				"description": "LLMConfig — `type` is required, plus `api_key` / `auth_type` / `base_url` as needed",
				"properties": map[string]any{
					"type":          map[string]any{"type": "string"},
					"api_key":       map[string]any{"type": "string"},
					"base_url":      map[string]any{"type": "string"},
					"auth_type":     map[string]any{"type": "string"},
					"extra_headers": map[string]any{"type": "object"},
					"proxy":         map[string]any{"type": "string"},
				},
				"required": []string{"type"},
			},
			"key": map[string]any{"type": "string", "description": "Optional existing provider key to fall back to its stored api_key/auth_type"},
		},
		"required": []string{"config"},
	}},

	// ─── API Token Tools (Phase 2) ───
	// Gateway API tokens authenticate inbound `/gateway/v1/*` calls. The
	// raw token value is returned ONLY ONCE on create — subsequent reads
	// only show `token_prefix` (first 8 chars). Generation, hashing, and
	// validation mirror the HTTP handler at api-tokens.go:113-125.
	{Name: "apitoken_list", Description: "List all gateway API tokens. The raw token values are NEVER returned — only `token_prefix` (first 8 chars, e.g. 'at_xxxxx') and metadata. Use the prefix for display; the prefix alone cannot authenticate.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "apitoken_create", Description: "Create a new gateway API token. The raw token (`at_<64hex>`, 67 chars total) is returned ONCE in the response — store it immediately, it cannot be recovered later. The token is hashed (SHA-256) before storage; the plaintext never touches the DB. Allow-list modes: 'all' (default), 'none', 'list' (use the corresponding `allowed_*` array).", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":                   map[string]any{"type": "string", "description": "Human-readable name"},
			"allowed_providers_mode": map[string]any{"type": "string", "enum": []string{"all", "none", "list"}, "description": "default: all"},
			"allowed_providers":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Provider keys allowed when mode=list"},
			"allowed_models_mode":    map[string]any{"type": "string", "enum": []string{"all", "none", "list"}},
			"allowed_models":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"allowed_webhooks_mode":  map[string]any{"type": "string", "enum": []string{"all", "none", "list"}},
			"allowed_webhooks":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"allowed_mcps_mode":      map[string]any{"type": "string", "enum": []string{"all", "none", "list"}},
			"allowed_mcps":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"expires_at":             map[string]any{"type": "string", "description": "RFC3339 timestamp; omit for no expiry"},
			"total_token_limit":      map[string]any{"type": "integer", "description": "Max total LLM tokens; omit for unlimited"},
			"limit_reset_interval":   map[string]any{"type": "string", "description": "Duration string ('24h', '7d', '30d') or omit for manual reset"},
		},
		"required": []string{"name"},
	}},
	{Name: "apitoken_update", Description: "Update an existing gateway API token's metadata (name, allow lists, expiry, limits). The raw token value cannot be changed — to rotate, delete and create a new one.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":                     map[string]any{"type": "string", "description": "Token ID"},
			"name":                   map[string]any{"type": "string"},
			"allowed_providers_mode": map[string]any{"type": "string", "enum": []string{"all", "none", "list"}},
			"allowed_providers":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"allowed_models_mode":    map[string]any{"type": "string", "enum": []string{"all", "none", "list"}},
			"allowed_models":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"allowed_webhooks_mode":  map[string]any{"type": "string", "enum": []string{"all", "none", "list"}},
			"allowed_webhooks":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"allowed_mcps_mode":      map[string]any{"type": "string", "enum": []string{"all", "none", "list"}},
			"allowed_mcps":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"expires_at":             map[string]any{"type": "string"},
			"total_token_limit":      map[string]any{"type": "integer"},
			"limit_reset_interval":   map[string]any{"type": "string"},
		},
		"required": []string{"id", "name"},
	}},
	{Name: "apitoken_delete", Description: "Delete a gateway API token. Inbound calls using this token start failing with 401 immediately.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},
	{Name: "apitoken_get_usage", Description: "Get token usage records (requests, input/output tokens, costs) for an API token. Useful for auditing.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},
	{Name: "apitoken_reset_usage", Description: "Reset usage counters for an API token (zero out the rolling counters used by `total_token_limit`). Used to manually reopen a token that hit its limit.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},

	// ─── Variable Management Tools (Phase 2) ───
	// Variables are the key-value store backing controlled tool references and workflows.
	// Secret variables are encrypted at rest and always redacted from
	// model-facing list/get responses. Create is an upsert by key — if a variable with the
	// same key exists, it's updated instead of erroring (mirrors HTTP).
	{Name: "variable_list", Description: "List variable names, descriptions, use policies, and non-secret values. Secret values are always redacted to '***'. A permitted secret can be passed by reference to http_request without reading it.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "variable_get", Description: "Get variable metadata by ID. Secret values remain redacted; use an approved variable:// reference in a supported tool instead of reading the secret.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("Variable ID.")}, "required": []string{"id"}}},
	{Name: "variable_create", Description: "Create or upsert a variable. If a variable with the same `key` already exists, it's UPDATED instead of erroring (the value/description/secret flag are replaced). Use `secret: true` for tokens/passwords — these are encrypted at rest and redacted in list responses.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"key":           map[string]any{"type": "string", "description": "Variable key. Skills reference variables by key (case-sensitive)."},
			"value":         map[string]any{"type": "string", "description": "Variable value"},
			"description":   map[string]any{"type": "string", "description": "Optional description"},
			"secret":        map[string]any{"type": "boolean", "description": "If true, value is encrypted at rest and redacted in list responses"},
			"allowed_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"http_request"}}, "description": "Tools allowed to resolve this secret by reference. Omit or [] to deny model-driven use."},
			"allowed_hosts": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Exact HTTPS hosts or explicit wildcard subdomains allowed for http_request, for example api.example.com or *.example.com."},
		},
		"required": []string{"key", "value"},
	}},
	{Name: "variable_update", Description: "Update a variable by ID. Pass the full intended state (key + value at minimum). Use variable_create to upsert by key without knowing the ID.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":            map[string]any{"type": "string", "description": "Variable ID"},
			"key":           map[string]any{"type": "string"},
			"value":         map[string]any{"type": "string"},
			"description":   map[string]any{"type": "string"},
			"secret":        map[string]any{"type": "boolean"},
			"allowed_tools": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"http_request"}}},
			"allowed_hosts": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required": []string{"id", "key"},
	}},
	{Name: "variable_delete", Description: "Delete a variable by ID. Skills/workflows referencing the key will start failing on next access.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},

	// ─── Connection Management Tools (Phase 2) ───
	// Connections are named credential bundles for external services
	// (YouTube, Twitter, OpenRouter, etc.). Credentials are AES-256-GCM
	// encrypted at rest. Secret fields (client_secret, refresh_token,
	// api_key, extra) are redacted to "*_set: true" booleans in every
	// response by default; pass `reveal: true` to connection_get to
	// receive the actual values (use sparingly — they're returned in
	// plaintext to the agent's tool-result history). On Update, empty
	// secret fields preserve the existing stored secret so renames
	// don't clobber tokens.
	{Name: "connection_list", Description: "List all connections (or filter by `provider`). Secret fields are always redacted in this response (returned as `*_set: true` booleans). Use connection_get with reveal=true to get actual values.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"provider": map[string]any{"type": "string", "description": "Filter by provider (e.g. 'youtube', 'twitter', 'openrouter')"},
		},
	}},
	{Name: "connection_get", Description: "Get a connection by ID. By default secrets are redacted (only `*_set` booleans returned). Pass `reveal: true` to receive the actual `client_secret`, `refresh_token`, `api_key`, and `extra` values — use this only when the agent genuinely needs them, since the response is logged in tool history.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":     multiIDSchema("Connection ID."),
			"reveal": map[string]any{"type": "boolean", "description": "If true, return secret values unredacted. Default: false."},
		},
		"required": []string{"id"},
	}},
	{Name: "connection_create", Description: "Create a new connection (named credential bundle for an external service). Required: `provider` and `name` (unique within provider). Credentials are encrypted at rest. Use `metadata` for non-secret context like scopes or expires_at.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"provider":      map[string]any{"type": "string", "description": "Provider key (e.g. 'youtube', 'twitter', or a skill slug)"},
			"name":          map[string]any{"type": "string", "description": "Connection name (unique within provider, e.g. 'Main Channel')"},
			"account_label": map[string]any{"type": "string", "description": "Human-readable identity (channel title, email, etc.)"},
			"description":   map[string]any{"type": "string"},
			"credentials": map[string]any{
				"type":        "object",
				"description": "Secret bundle. All fields optional; populate the subset relevant to the provider.",
				"properties": map[string]any{
					"client_id":     map[string]any{"type": "string"},
					"client_secret": map[string]any{"type": "string"},
					"refresh_token": map[string]any{"type": "string"},
					"api_key":       map[string]any{"type": "string"},
					"extra":         map[string]any{"type": "object", "description": "Free-form bag for additional secrets, keyed by original variable names"},
				},
			},
			"metadata": map[string]any{"type": "object", "description": "Non-secret metadata (scopes, expires_at, etc.)"},
		},
		"required": []string{"provider", "name"},
	}},
	{Name: "connection_update", Description: "Update a connection by ID. Secret fields with empty/missing values PRESERVE the existing stored secret — so callers can rename or relabel without re-supplying tokens. Pass non-empty secret fields to overwrite them.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":            map[string]any{"type": "string", "description": "Connection ID"},
			"provider":      map[string]any{"type": "string"},
			"name":          map[string]any{"type": "string"},
			"account_label": map[string]any{"type": "string"},
			"description":   map[string]any{"type": "string"},
			"credentials":   map[string]any{"type": "object", "description": "Same shape as connection_create.credentials. Empty values preserve existing."},
			"metadata":      map[string]any{"type": "object"},
		},
		"required": []string{"id"},
	}},
	{Name: "connection_delete", Description: "Delete a connection by ID. By default fails (returns an error) if any agent references it; pass `force: true` to delete and atomically strip references from affected agents.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":    map[string]any{"type": "string", "description": "Connection ID"},
			"force": map[string]any{"type": "boolean", "description": "If true, strip references from agents and delete. Default: false."},
		},
		"required": []string{"id"},
	}},
	{Name: "connection_import_from_variables", Description: "Scan the variables table for known OAuth provider key triples (e.g. `youtube_client_id` + `youtube_client_secret` + `youtube_refresh_token`) and create a Connection named 'Imported' for each complete set. The original variables are left in place. Useful for migrating from variables-based credentials to the connections model.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "connector_list", Description: "List connection types (connectors): built-in and user-defined providers such as youtube, github, google, spotify. Each entry has slug, auth_kind (oauth2 | token | custom), OAuth endpoints/scopes and the credential fields its form asks for. No secrets.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "connector_save", Description: "Create or update a connection type (connector) so people can add accounts for a new service from the Connections page — e.g. a Twitch, Notion or Dropbox OAuth app. Saving a built-in slug creates a workspace override. Field keys must be `<slug>_client_id`, `<slug>_client_secret`, `<slug>_api_key` or another `<slug>_...` name: tools read credentials with getVar('<key>') and a bound connection answers those keys. The OAuth redirect URI to register at the provider is `<AT base URL>/api/v1/oauth/callback`. Holds no secrets; people enter their credentials on the Connections page.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug":        map[string]any{"type": "string", "description": "Lowercase identifier, also the provider key of connections and the variable prefix (e.g. 'twitch')"},
			"name":        map[string]any{"type": "string"},
			"description": map[string]any{"type": "string"},
			"icon":        map[string]any{"type": "string", "description": "Optional lucide icon name"},
			"auth_kind":   map[string]any{"type": "string", "enum": []string{"oauth2", "token", "custom"}},
			"oauth": map[string]any{"type": "object", "description": "Required for oauth2.", "properties": map[string]any{
				"auth_url":           map[string]any{"type": "string"},
				"token_url":          map[string]any{"type": "string"},
				"scopes":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"access_type":        map[string]any{"type": "string", "description": "e.g. 'offline' for Google"},
				"prompt":             map[string]any{"type": "string", "description": "e.g. 'consent' for Google"},
				"use_pkce":           map[string]any{"type": "boolean"},
				"userinfo_url":       map[string]any{"type": "string", "description": "Optional endpoint used to label the account"},
				"account_label_path": map[string]any{"type": "string", "description": "Dot path into the userinfo JSON, e.g. 'email' or 'items.0.snippet.title'"},
			}},
			"fields": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
				"key":         map[string]any{"type": "string"},
				"label":       map[string]any{"type": "string"},
				"type":        map[string]any{"type": "string", "enum": []string{"text", "secret"}},
				"required":    map[string]any{"type": "boolean"},
				"placeholder": map[string]any{"type": "string"},
				"help":        map[string]any{"type": "string"},
			}, "required": []string{"key"}}},
		},
		"required": []string{"slug", "auth_kind"},
	}},
	{Name: "connection_bind_agents", Description: "Bind a connection to agents (or unbind it) for its provider, so those agents' tools use that account instead of the global fallback variables. Reports per agent. A workspace agent cannot use a personal connection.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"connection_id": map[string]any{"type": "string"},
			"agent_ids":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Agent IDs (1-100)"},
			"unbind":        map[string]any{"type": "boolean", "description": "Remove the binding instead of setting it"},
		},
		"required": []string{"connection_id", "agent_ids"},
	}},

	// ─── Node Config Tools (Phase 2) ───
	// Node configs hold reusable per-node-type configuration (e.g. SMTP
	// settings for the email workflow node). The `data` field is a JSON
	// blob whose schema depends on `type`. Sensitive fields inside `data`
	// (currently: email→password) are redacted in list responses; Get
	// returns the full data for editing.
	{Name: "node_config_list", Description: "List node configs. Optional `type` filter (e.g. 'email'). Sensitive fields inside the `data` JSON blob (e.g. email passwords) are redacted to '***' in this response.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"type": map[string]any{"type": "string", "description": "Filter by config type (e.g. 'email')"},
		},
	}},
	{Name: "node_config_get", Description: "Get a node config by ID, including its full `data` blob with sensitive fields unredacted. Used for editing.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The node config ID.")}, "required": []string{"id"}}},
	{Name: "node_config_create", Description: "Create a new node config. The `data` field is a JSON-encoded string (NOT an object) whose internal schema depends on `type`. For an email server (type email) over SMTP: `{\"host\":\"smtp.example.com\",\"port\":587,\"username\":\"...\",\"password\":\"...\",\"from\":\"...\"}`, or over Nightmail: `{\"provider\":\"nightmail\",\"api_key\":\"...\",\"from\":\"...\"}`. `allow_agents: true` lets agents send through it with send_email; `allowed_recipients` limits them to addresses or @domains. Turn allow_agents on only when the user asks for it.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name": map[string]any{"type": "string", "description": "Node config name"},
			"type": map[string]any{"type": "string", "description": "Config type (e.g. 'email'). Selects which schema applies to `data`."},
			"data": map[string]any{"type": "string", "description": "JSON-encoded config data (a string containing JSON, not an object)"},
		},
		"required": []string{"name", "type"},
	}},
	{Name: "node_config_update", Description: "Update a node config by ID. Pass the full intended state (name + type required). A secret left out or sent as *** keeps its stored value while the server address is unchanged.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":   map[string]any{"type": "string"},
			"name": map[string]any{"type": "string"},
			"type": map[string]any{"type": "string"},
			"data": map[string]any{"type": "string", "description": "JSON-encoded config data"},
		},
		"required": []string{"id", "name", "type"},
	}},
	{Name: "node_config_delete", Description: "Delete a node config by ID. Workflow nodes referencing it (by config_id) will fail at run time.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},

	// ─── Guide Tools (Phase 2) ───
	// User-authored markdown documentation surfaced inside the AT UI. No
	// sensitive fields, no redaction.
	{Name: "guide_list", Description: "List user-authored markdown guides shown in the AT UI's docs section.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
	{Name: "guide_get", Description: "Get a guide by ID, including its full markdown content.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": multiIDSchema("The guide ID.")}, "required": []string{"id"}}},
	{Name: "guide_create", Description: "Create a new user-authored guide. `content` is raw markdown (rendered client-side). `icon` is a lucide-svelte icon name (e.g. 'BookOpen', 'Hammer', 'Sparkles').", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title":       map[string]any{"type": "string"},
			"description": map[string]any{"type": "string"},
			"icon":        map[string]any{"type": "string", "description": "lucide-svelte icon name"},
			"content":     map[string]any{"type": "string", "description": "Raw markdown body"},
		},
		"required": []string{"title"},
	}},
	{Name: "guide_update", Description: "Update a guide by ID. Pass the full intended state.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":          map[string]any{"type": "string"},
			"title":       map[string]any{"type": "string"},
			"description": map[string]any{"type": "string"},
			"icon":        map[string]any{"type": "string"},
			"content":     map[string]any{"type": "string"},
		},
		"required": []string{"id", "title"},
	}},
	{Name: "guide_delete", Description: "Delete a guide by ID.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},

	// ─── Agent / Org / Task Destructive + Lifecycle Tools (Phase 2) ───
	{Name: "agent_delete", Description: "Delete an agent by ID. WARNING: no cascade — referencing org memberships, connections, and chat sessions are NOT cleaned up by this tool. Use org_remove_agent first if the agent is in any organization.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},

	{Name: "org_update", Description: "Update an organization. Partial update: omitted fields are preserved; explicit empty `head_agent_id` clears the head agent. Setting a non-empty `head_agent_id` is validated: the agent must already be an active member of the org.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":                                    map[string]any{"type": "string", "description": "Organization ID"},
			"name":                                  map[string]any{"type": "string"},
			"description":                           map[string]any{"type": "string"},
			"issue_prefix":                          map[string]any{"type": "string"},
			"head_agent_id":                         map[string]any{"type": "string", "description": "Must be an active member of the org"},
			"budget_monthly_cents":                  map[string]any{"type": "number"},
			"budget_period":                         map[string]any{"type": "string", "enum": []string{"daily", "weekly", "monthly"}},
			"budget_reset_day":                      map[string]any{"type": "integer", "description": "Weekly: ISO weekday 1-7; monthly: day 1-31; daily: 0"},
			"budget_reset_time":                     map[string]any{"type": "string", "description": "Local reset time in HH:MM format"},
			"budget_timezone":                       map[string]any{"type": "string", "description": "IANA timezone, e.g. Europe/Istanbul"},
			"max_delegation_depth":                  map[string]any{"type": "integer"},
			"require_board_approval_for_new_agents": map[string]any{"type": "boolean"},
			"container_config": map[string]any{
				"type":        "object",
				"description": "Optional Docker container config for isolated agent execution",
				"properties": map[string]any{
					"enabled": map[string]any{"type": "boolean"},
					"image":   map[string]any{"type": "string"},
					"cpu":     map[string]any{"type": "string"},
					"memory":  map[string]any{"type": "string"},
					"network": map[string]any{"type": "boolean"},
				},
			},
		},
		"required": []string{"id"},
	}},
	{Name: "org_delete", Description: "Delete an organization by ID. WARNING: no cascade by default — child tasks, agent memberships, and goals/projects are NOT removed by this call.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},
	{Name: "org_list_agents", Description: "List the agent memberships of an organization (the join-table records, including role, title, parent_agent_id, status, etc.).", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"organization_id": map[string]any{"type": "string"}}, "required": []string{"organization_id"}}},
	{Name: "org_update_agent", Description: "Update an agent's membership in an organization (role, title, parent_agent_id, status, heartbeat_schedule). If `parent_agent_id` changes, the new hierarchy is cycle-checked; setting it to a non-member or creating a cycle returns an error. Empty `status` preserves existing.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"organization_id":    map[string]any{"type": "string"},
			"agent_id":           map[string]any{"type": "string"},
			"role":               map[string]any{"type": "string"},
			"title":              map[string]any{"type": "string"},
			"parent_agent_id":    map[string]any{"type": "string", "description": "Empty string = root node. Non-empty must be an existing member of the org and must not create a cycle."},
			"status":             map[string]any{"type": "string", "description": "e.g. 'active'. Empty preserves existing."},
			"heartbeat_schedule": map[string]any{"type": "string"},
		},
		"required": []string{"organization_id", "agent_id"},
	}},
	{Name: "org_remove_agent", Description: "Remove an agent from an organization (delete the org-agent membership record). The agent itself is not deleted; if it is the current head agent, the organization head_agent_id is cleared.", InputSchema: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"organization_id": map[string]any{"type": "string"},
			"agent_id":        map[string]any{"type": "string"},
		},
		"required": []string{"organization_id", "agent_id"},
	}},

	{Name: "task_delete", Description: "Delete a task by ID. WARNING: no cascade — comments, labels, child tasks, and cost events tied to this task are NOT removed by this call.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}, "required": []string{"id"}}},
	{Name: "task_cancel", Description: "Cancel a running task delegation. Sends a context-cancellation signal to the in-flight delegation goroutine for this task. Returns an error if no active delegation is running for the task.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "description": "Task ID"}}, "required": []string{"id"}}},
	{Name: "active_delegation_list", Description: "List all currently-running task delegations across the platform. Each entry has task_id, agent_id, org_id, started_at, and human-readable duration. Used for monitoring and debugging.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
}

// ─── Core Tool Executors ───

// execHTTPRequest executes the http_request built-in tool.
func (s *Server) execHTTPRequest(ctx context.Context, args map[string]any) (string, error) {
	method, _ := args["method"].(string)
	url, _ := args["url"].(string)

	if method == "" {
		return "", fmt.Errorf("method is required")
	}
	if url == "" {
		return "", fmt.Errorf("url is required")
	}

	method = strings.ToUpper(method)

	// Timeout: default 30s, max 120s.
	timeout := 30 * time.Second
	if t, ok := args["timeout"].(float64); ok && t > 0 {
		timeout = time.Duration(t) * time.Second
	}
	if timeout > 120*time.Second {
		timeout = 120 * time.Second
	}

	// Build request body.
	var bodyReader io.Reader
	if body, ok := args["body"].(string); ok && body != "" {
		bodyReader = strings.NewReader(body)
	}

	httpReq, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return "", fmt.Errorf("invalid request: %w", err)
	}

	// Apply headers. Secret references are resolved only at this execution
	// boundary and are retained solely for response redaction.
	var resolvedSecrets []string
	if headers, ok := args["headers"].(map[string]any); ok {
		for k, v := range headers {
			resolved, err := s.resolveHTTPHeaderValue(ctx, httpReq.URL, v)
			if err != nil {
				return "", fmt.Errorf("resolve HTTP header %q: %w", k, err)
			}
			httpReq.Header.Set(k, resolved.Value)
			if resolved.Secret != "" {
				resolvedSecrets = append(resolvedSecrets, resolved.Secret)
			}
		}
	}

	client := &http.Client{Timeout: timeout}
	if len(resolvedSecrets) > 0 {
		// A redirect could move an authenticated request outside the variable's
		// host allowlist. Refuse it rather than relying on client-specific header
		// forwarding rules.
		client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
			return fmt.Errorf("redirect refused for a request containing secret variable references")
		}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	// Read response body with 1MB size limit.
	const maxBody = 1048576
	limitReader := io.LimitReader(resp.Body, maxBody+1)
	body, err := io.ReadAll(limitReader)
	if err != nil {
		return "", fmt.Errorf("failed to read response: %w", err)
	}

	truncated := false
	if len(body) > maxBody {
		body = body[:maxBody]
		truncated = true
	}

	// Build response headers map.
	respHeaders := make(map[string]string)
	for k, v := range resp.Header {
		respHeaders[k] = redactResolvedSecrets(strings.Join(v, ", "), resolvedSecrets)
	}

	result := map[string]any{
		"status":      resp.StatusCode,
		"status_text": resp.Status,
		"headers":     respHeaders,
		"body":        redactResolvedSecrets(string(body), resolvedSecrets),
	}
	if truncated {
		result["truncated"] = true
	}

	data, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("failed to marshal response: %w", err)
	}

	return string(data), nil
}

// resolveBashTimeout takes now explicitly so deadline resolution is deterministic.
func resolveBashTimeout(ctx context.Context, args map[string]any, now time.Time) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, ok := args["timeout_seconds"]; ok {
		return 0, fmt.Errorf("unsupported argument timeout_seconds: use timeout in seconds")
	}
	timeout := 60 * time.Second
	deadline, bounded := ctx.Deadline()
	if bounded {
		timeout = min(deadline.Sub(now), time.Hour)
		if timeout <= 0 {
			return 0, context.DeadlineExceeded
		}
	}
	if raw, ok := args["timeout"]; ok {
		seconds, ok := raw.(float64)
		if !ok || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 || math.Trunc(seconds) != seconds {
			return 0, fmt.Errorf("timeout must be a positive integer number of seconds")
		}
		// Clamp before converting to Duration to avoid overflow on large inputs.
		timeout = time.Duration(min(seconds, 3600)) * time.Second
		if bounded {
			timeout = min(timeout, deadline.Sub(now))
		}
	}
	return timeout, nil
}

// execBash executes the bash_execute built-in tool.
// If the context has a container scope and the org/bot has containers enabled,
// the command is executed inside the corresponding Docker container.
func (s *Server) execBash(ctx context.Context, args map[string]any) (string, error) {
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "tool", Name: "bash_execute"}); err != nil {
		return "", err
	}
	command, _ := args["command"].(string)
	if command == "" {
		return "", fmt.Errorf("command is required")
	}

	timeout, err := resolveBashTimeout(ctx, args, time.Now())
	if err != nil {
		return "", fmt.Errorf("bash execution timeout: %w", err)
	}

	// Check if we should route to a container.
	if scope, ok := workflow.ContainerScopeFromContext(ctx); ok && s.containerManager != nil {
		cfg := s.resolveContainerConfig(ctx, scope)
		if cfg != nil && cfg.Enabled {
			// Build env vars for the container
			env := make(map[string]string)
			env["PIP_BREAK_SYSTEM_PACKAGES"] = "1"
			env["UV_SYSTEM_PYTHON"] = "1"
			if workDir := workflow.WorkDirFromContext(ctx); workDir != "" {
				env["AT_WORK_DIR"] = "/workspace"
			}
			// Never inject an unscoped global variable listing into a child.

			execCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()

			containerCfg := container.Config{
				Enabled: true,
				Image:   cfg.Image,
				CPU:     cfg.CPU,
				Memory:  cfg.Memory,
				Network: cfg.Network,
			}

			// Determine container ID based on scope
			containerID := scope.OrgID
			if scope.UserID != "" {
				containerID = "user-" + scope.UserID
			}
			provenance, _, _ := service.ExecutionFromContext(ctx)
			containerID = provenance.WorkspaceID + "-" + containerID

			stdout, stderr, exitCode, err := s.containerManager.Exec(execCtx, containerID, containerCfg, command, env)
			if err != nil {
				return "", fmt.Errorf("container exec: %w", err)
			}

			if exitCode != 0 {
				if stderr != "" {
					return "", fmt.Errorf("bash handler failed: exit status %d: %s", exitCode, stderr)
				}
				return "", fmt.Errorf("bash handler failed: exit status %d", exitCode)
			}

			result := strings.TrimSpace(stdout)
			if stderr != "" {
				slog.Debug("container bash: stderr", "stderr", stderr[:min(500, len(stderr))])
			}
			return result, nil
		}
	}

	// No container — execute on host (default behavior).
	var varLister workflow.VarLister

	return workflow.ExecuteBashHandler(ctx, command, nil, varLister, timeout)
}

// resolveContainerConfig looks up the container config for the given scope.
func (s *Server) resolveContainerConfig(ctx context.Context, scope workflow.ContainerScope) *service.ContainerConfig {
	// Check org container config
	if scope.OrgID != "" && s.organizationStore != nil {
		org, err := s.organizationStore.GetOrganization(ctx, scope.OrgID)
		if err == nil && org != nil && org.ContainerConfig != nil && org.ContainerConfig.Enabled {
			return org.ContainerConfig
		}
	}

	// Check bot/user container config (for per-user isolation)
	if scope.UserID != "" && s.botConfigStore != nil {
		// For now, return a default container config for user-scoped execution
		// Bot-level config is checked by the caller
		return nil
	}

	return nil
}

// execJS executes the js_execute built-in tool.
func (s *Server) execJS(ctx context.Context, args map[string]any) (string, error) {
	code, _ := args["code"].(string)
	if code == "" {
		return "", fmt.Errorf("code is required")
	}

	// Build variable lookup (if variable store available).
	var varLookup workflow.VarLookup
	if s.variableStore != nil {
		baseLookup := nonSecretVariableLookup(ctx, s.variableStore)
		varLookup = func(key string) (string, error) {
			if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "variables.read", ResourceID: key}); err != nil {
				return "", err
			}
			return baseLookup(key)
		}
	}

	return workflow.ExecuteJSHandlerContext(ctx, code, nil, varLookup)
}

// execURLFetch executes the url_fetch built-in tool.
func (s *Server) execURLFetch(ctx context.Context, args map[string]any) (string, error) {
	return fetchURLContent(ctx, urlFetchClient, args)
}

// execSetUserPreference saves a per-user preference.
func (s *Server) execSetUserPreference(ctx context.Context, args map[string]any) (string, error) {
	if s.userPrefStore == nil {
		return "", fmt.Errorf("user preference store not configured")
	}

	userID, err := builtinPreferenceUserID(ctx)
	if err != nil {
		return "", err
	}

	key, _ := args["key"].(string)
	if key == "" {
		return "", fmt.Errorf("key is required")
	}
	if !builtinPersonalPreferenceKey(key) {
		return "", fmt.Errorf("unsupported personal preference key %q: use timezone, location or language", key)
	}

	value := args["value"]
	if value == nil {
		return "", fmt.Errorf("value is required")
	}

	// Marshal the value to JSON.
	var valueJSON json.RawMessage
	switch v := value.(type) {
	case string:
		// Store strings as JSON strings.
		data, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("marshal value: %w", err)
		}
		valueJSON = data
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("marshal value: %w", err)
		}
		valueJSON = data
	}

	writer, ok := s.userPrefStore.(service.PublicUserPreferenceStorer)
	if !ok {
		return "", fmt.Errorf("public user preference writes not supported by store")
	}
	if err := writer.SetPublicUserPreference(ctx, service.UserPreference{
		UserID: userID,
		Key:    key,
		Value:  valueJSON,
	}); err != nil {
		return "", fmt.Errorf("save user preference: %w", err)
	}

	result := map[string]any{
		"status": "saved",
		"key":    key,
		"value":  value,
	}
	data, _ := json.Marshal(result)
	return string(data), nil
}

func builtinPreferenceUserID(ctx context.Context) (string, error) {
	prov, _, ok := service.ExecutionFromContext(ctx)
	if !ok || prov.UserID == "" {
		return "", fmt.Errorf("no authenticated user is bound to this run")
	}
	return prov.UserID, nil
}

// execGetUserPreferences retrieves non-secret personal preferences for the bound account.
func (s *Server) execGetUserPreferences(ctx context.Context, _ map[string]any) (string, error) {
	if s.userPrefStore == nil {
		return "", fmt.Errorf("user preference store not configured")
	}

	userID, err := builtinPreferenceUserID(ctx)
	if err != nil {
		return "", err
	}

	prefs, err := s.userPrefStore.ListUserPreferences(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("list user preferences: %w", err)
	}

	result := make(map[string]any, len(prefs))
	for _, p := range personalUserPreferences(prefs) {
		var val any
		if err := json.Unmarshal(p.Value, &val); err != nil {
			val = string(p.Value)
		}
		result[p.Key] = val
	}

	data, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("marshal preferences: %w", err)
	}
	return string(data), nil
}
