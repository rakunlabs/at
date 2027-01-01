# AT — LLM Gateway + Workflow Engine

## What This Is

OpenAI-compatible LLM gateway that routes requests to multiple providers (OpenAI, Anthropic, Vertex AI, Gemini) through a single `/gateway/v1/chat/completions` endpoint. Includes a DAG-based workflow engine and Svelte admin UI.

Module: `github.com/rakunlabs/at` — Go 1.27

## Architecture

```
cmd/at/main.go              → bootstrap: config → store → providers → server.Start
internal/server/            → HTTP handlers (ada framework), middleware, static UI
internal/gateway/wire/      → gateway wire DTOs + OpenAI/Anthropic translation (pure, no *Server)
internal/clientip/          → trusted-proxy aware client address resolution
internal/nativeauth/        → native sign-in: sessions, passkeys, MFA, mobile, external OAuth2, auth settings
internal/httpx/             → shared JSON response helpers
internal/service/           → domain types + store interfaces (at.go)
internal/service/workflow/  → DAG engine: parse → topoSort → run (concurrent fan-out)
internal/service/workflow/nodes/ → node types registered via init()
internal/service/llm/       → provider adapters: openai/, antropic/, gemini/, vertex/
internal/store/             → store factory → postgres (the only backend; required)
internal/crypto/            → AES-256-GCM credential encryption, key rotation
_ui/                        → Svelte 5 + Vite 8 + TailwindCSS 4 SPA
```

## Build, Test, Lint

```sh
# Go
make run                # go run cmd/at/main.go
make test               # go test -v -race ./...
make lint               # golangci-lint run ./... (default config, no .golangci.yml)
make build              # goreleaser build --snapshot (builds UI first)

# Single test
go test -v -race -run TestName ./path/to/package
# Example: go test -v -race -run TestGenerateHash ./internal/crypto

# Package tests
go test -v -race ./internal/service/...

# UI
make install-ui         # pnpm install in _ui/
make run-ui             # vite dev server (localhost:3000, proxies api to :8080)
cd _ui && pnpm run check   # svelte-check (TypeScript + Svelte type checking)
cd _ui && pnpm run build   # production build

# Infrastructure
make env                # docker compose up (postgres for local dev)
make env-down           # docker compose down --volumes
```

## Loop Governor

### Organization collaboration and task ownership

Organization task runs expose `consult_agent` for brief advice/review from active,
execution-authorized teammates (peers and managers included), independently of
the report-to tree. It creates no task: the caller remains responsible for the
deliverable. `delegate_to_*` still creates and executes a child task for a distinct
deliverable under the existing direct-report/depth rules. Task prompts distinguish
the two and discourage duplicate task creation around delegation calls.

Role-specific production pipelines retain their required specialists and stage
order; consultation is never a replacement for research, artifact writes or media
generation. Successful delegation results stay byte-for-byte intact (JSON and
exact-path handoffs); unsuccessful results retain leading `[BLOCKED]`,
`[ITERATION_LIMIT]` and similar markers while also reporting task status. This
preserves the YouTube Shorts Director's stage-failure contract. Regression:
`production-delegation_test.go` exercises three sequential specialist stages.

Consultation (`internal/server/org-consultation.go`) is one text-only model call
using the target agent's system prompt/model and explicitly supplied context.
It receives no tools, files or conversation history and cannot recursively consult
or delegate. The whole delegation tree shares eight consultation attempts per run,
including background `task_process` children. Input is bounded at 16 KiB; calls
inherit the caller's tool deadline with a 90-second additional ceiling. Normal
execution authorization, live organization membership, provider access, spending
budgets and loopgov input windowing apply. Usage is charged to the consultant on
the existing task; generation/tool observations share its trace/session. Incomplete,
empty and refused answers become tool errors for the owner to handle.

Task intake, Process and `task_process` retain the initiating request's runtime
identity when detaching from HTTP/tool cancellation; using `Server.ctx` lost that
identity and failed after accepting the job. Reservations additionally inherit
server shutdown and, for background children, the owning delegation's cancellation
(not the short-lived tool call's deadline). Retry delays are cancellation-aware.
Missing agents/providers and execution failures are blocked, not successful;
explicit cancellation stays cancelled. Failed child runs persist terminal state
through a bounded uncancelled context, and delegation results include the child's
status so a blocker cannot masquerade as a completed deliverable. Regressions:
`org-consultation_test.go`, `task-launch_test.go`, `delegations_test.go`.

The agentic loops (`internal/server/org-delegation.go`, `internal/server/chat-sessions.go`, `internal/service/workflow/nodes/agent-call.go`) are governed by `internal/service/loopgov`, which enforces:

- A sliding-window message budget on every `provider.Chat` call (optional rolling-summary fallback; default is "drop oldest")
- A platform ceiling on iteration counts (clamps per-agent / per-task `max_iterations`)
- A single global byte cap on tool results before they enter the LLM message history; the full payload is dumped to the workspace as `.at-tool-output/<run-id>/<tool>-<seq>.txt` so the agent can read it on demand
- A `LIMIT` on `ListChatMessages` reads in the chat-session loop

Defaults are baked into `loopgov.fillDefaults` (no YAML / env knobs):

| Default | Value | Purpose |
|---|---|---|
| `WindowTokens` | 32768 | Input-token budget per Chat call |
| `SummaryTokens` | 2000 | Cap on rolling-summary message (when summarizer is wired) |
| `SummaryTimeout` | 10s | Bound on summarisation call |
| `MaxIterCeiling` | 240 | Finite platform ceiling; individual agent/task budgets remain opt-in |
| `ToolResultMaxBytes` | 65536 | Inline cap on every tool result; full payload spilled to dump file |
| `ChatHistoryLimit` | 200 | Messages reloaded per chat turn |
| `WorkspaceRoot` | `/tmp/at-tasks` | Where `.at-tool-output/<run-id>/...` dumps land |
| `WorkspaceTTL` | 24h | How long terminal-task workspaces and tool-output dumps are kept; the janitor (see below) sweeps anything older. Set `< 0` to disable. |

**No output-token cap.** Providers and agent configs already define per-model `max_tokens`. An earlier revision shipped a 4096-token platform cap; it broke structured outputs (e.g. multi-scene Script Writer JSON for video shorts) and was removed. `Governor.ChatOptions()` now always returns `nil`, the documented "no cap" sentinel for every provider adapter.

Anthropic requires a `max_tokens` field even when the governor supplies no cap.
Its adapter defaults to 32000 per request (matching OpenCode's default output
budget and Claude Code's unknown-model fallback; formerly 4096, which truncated
Shorts script tool calls). Recognized legacy Claude 3.5 models use 8192; Claude 3/2/Instant
use 4096. Explicit provider/request limits still override these defaults. This is
an output allowance per response, separate from gateway API-token usage quotas.

Long-form agents may opt into budgets up to 240; existing smaller agent defaults remain unchanged. Positive task/Telegram-command `max_iterations` overrides the agent, so use `0` there to inherit a revised agent budget. Workflow nodes using the legacy zero/unlimited migration adopt the current ceiling. Org delegation stops after three consecutive output-limit responses rather than burning the entire budget on incomplete tool arguments; no partial tool call is executed, and recovery guidance asks for small chapter/section artifact writes.

Built-in tool calls in all three agent loops inherit the configured per-tool deadline. `bash_execute` uses that remaining deadline when `timeout` is omitted (otherwise 60 seconds outside a bounded context); explicit `timeout` is in seconds, capped at 3600, and never extends an outer deadline. `timeout_seconds` is not a bash argument. Cancellation still kills the process group. Use bounded foreground chapter renders and validated artifacts rather than detached jobs with repeated sleep/poll calls.

**No per-tool / per-class byte caps.** Earlier revisions classified tools (`executable`, `structured`, `freeform`) and applied per-class caps with overrides for `task_get` / `task_list`. Those over-truncated structured tool outputs (notably the video-generation suite — FAL Veo, Sora, Runway — and the `delegate_to_*` channel that carries full script JSON between agents). We now use a single generous global cap and rely on the workspace dump file to preserve the original payload, which the agent can read via `file_read` or `bash_execute cat`.

When the shared input window overflows, the governor evicts oldest tool exchanges
before conversational text, replacing results with an explicit omission notice
and removing their paired calls while retaining assistant text. This prevents a
large result batch from displacing the user's request and then disappearing as
orphan results, leaving a system-only request. Full stored history is unchanged;
the model is told to retrieve smaller targeted results when necessary. Summary
space is reserved only when a summarizer is actually configured. Regression:
`internal/service/loopgov/conversation_test.go`.

**Automatic compaction.** `agentloop.CallProvider` / `CallProviderStream`
use `Governor.LimitCompacting` (`loopgov/compaction.go`) instead of plain
windowing: when the window overflows, the evicted prefix is summarised by the
loop's own provider and model (`LLMCompactor`, sections objective →
identifiers, ≤ `CompactionSummaryTokens` 4000, 2 min timeout) and replaced by
one `[CONVERSATION_SUMMARY]` message; about half the remaining room is kept as
a verbatim tail, cut so tool results keep their calls. Summaries are cached
per agent+task/run (several per key, LRU 2048, 6h) and matched by per-message
hashes, so a sliding chat-history reload still reuses them and later
overflows update the existing summary incrementally. Compaction tokens are
added to the call's usage, so budgets and cost events include them. Failure
falls back to the old dropping behaviour. A provider error recognised by
`IsContextOverflowError` ("prompt is too long", `context_length_exceeded`, …)
is retried once compacted to `OverflowBudget` (half of what was sent). Chats
in the browser does the same: on such an error `autoCompactAfterOverflow`
summarises a clipped transcript, stores it as a compaction message, and the
turn continues once; a second overflow is reported. Chats background runs
pass no governor and are unchanged. Regressions:
`loopgov/compaction_test.go`, `agentloop/compaction_test.go`, the overflow
cases in `_ui/tests/chat-runtime.test.mjs`.

To override, edit the constants in `internal/service/loopgov/config.go` or add UI-driven configuration in a follow-up change. The `Disabled` field exists in `loopgov.Config` as an in-code rollback switch but is not exposed via YAML.

**Breaking change**: workflow `agent_call` nodes no longer accept `max_iterations: 0` (legacy "unlimited" mode). Existing graphs are migrated to the platform ceiling on server startup.

### Shared agent-loop building blocks

Tool discovery and the policy-neutral pieces of the loops are shared rather than
copied per loop, so a tool an agent can use in Sessions is usable through org
delegation too:

- `internal/server/agent-tools.go` — `agentMCPTools` connects an agent's MCP sets
  (gateway loopback for MCP servers, set URLs, upstreams, server-side set tools)
  plus legacy `mcp_urls`, and dispatches them (`Owns` / `SetName` / `Call`).
  An optional `accept` hook may refuse tools (for example on a name collision).
  **Shared tool names** (`service/mcp-tool-names.go`, `PlanMCPToolNames`;
  server labels in `server/mcp-tool-names.go`): a name
  served by more than one distinct server is never left with the first one.
  Every copy becomes `<prefix>__<tool>` (sanitized, ≤64 chars, hash suffix like
  `developerMCPToolNameIn`), routed only to its own server; unshared names
  stay plain. Prefixes: MCP set name, gateway MCP server name, upstream
  marketplace server name / URL host / command package, numbered on a clash.
  `agentMCPTools` re-plans as each source connects, calls each name's own
  client (no fallback to another server) and `RemoteName` maps back for the
  call and for `mcp_tool` admission. A set with server-side tools already
  serves its upstreams' tools, so those upstreams are not listed twice, and
  the same endpoint or upstream reached twice is one server. In `mcpRuntime`
  tools the configuration defines (inline, HTTP, builtin, workflow) keep plain
  names and win; server tools are grouped by server (an upstream by its whole
  configuration, so the same upstream configured twice still fails over
  between its routes). Names are planned over the configured source order,
  counting sources not yet discovered, so discovery order does not move them;
  a call to a server-tool name discovers every lazy source first. The
  trade-off: a server name is plain only while no other *reachable* server
  serves it, so a plain name a client listed may later read "served by
  several MCP servers; call one of …" once the other server answers. Every
  server tool also answers to its `<prefix>__<tool>` form at all times, so
  qualified names stay valid when the other server is down.
  The `agent_call` workflow node plans its MCP URLs and sets the same way
  (each URL / set one source, dispatched to that source by its own name).
  **Chats page:** selected MCP sets are planned with the TS mirror
  (`_ui/src/lib/helper/mcp-tool-names.ts`, `mcpSetToolNames` in
  `chat-tools.ts`; set name = prefix, sets in sorted order); the source keeps
  `mcpToolName` for `/mcp/set-tools/{name}/call`. `code_execute` from the page
  connects each set as one source via its runtime
  (`agentMCPTools.ConnectSets`, sorted), so a script sees the page's names.
  Resource and skill tools (`list_mcp_resources`, …) stay plain, first wins.
  Both implementations are tested against
  `internal/service/testdata/mcp-tool-names.json`
  (`TestMCPToolNameVectors`, `_ui/tests/mcp-tool-names.test.mjs`); change
  the algorithm in both and regenerate the vectors together.
  `agentBuiltinTools` / `forkStatusBuiltinTools` build the admitted built-in
  definitions; `executionSkillLookup` (admission-checked) and
  `storeSkillLookup` (workflow registries) resolve skills by ID, then name.
- `internal/server/org-delegation.go` — `delegateToolDefinition` +
  `uniqueDelegateToolName` build `delegate_to_*` tools for org delegation and
  task-linked Sessions alike, so colliding agent names stay distinct in both.
- `internal/service/agentloop/history.go` — `SanitizeChatHistory` (stored rows),
  `SanitizeMessages` (in-memory messages), `IsToolPairingError` /
  `IsToolPairingMessage` (provider wording, also used by the Telegram bot) and
  `CallMCPTool`.

Loop lifecycle, confirmation, persistence and per-loop dispatch order remain in
each loop. Regressions: `agentloop/history_test.go`, `server/agent-tools_test.go`.

## Documentation-only skills and shell controls

Skills are Markdown instructions and resources. They never register or execute
tools, and code fences are inert. Legacy `Skill.Tools` payloads are converted to
Markdown references by `NormalizeDocumentationSkill`. Migration 82 recovers the
machine-readable payload preserved by migration 73 into a separate, paired MCP
set; new skill writes create/update the same MCP set transactionally. Agent loops
auto-attach that set from the existing skill reference, but execution still passes
MCP-set, handler and variable-resource admission. Only variables explicitly named
by a migrated handler are exposed to it; arbitrary shells never receive the whole
secret store. Ordinary external skills can describe tools supplied by any MCP set
already attached to the agent without gaining executable capability themselves.

Independently configured shell handlers (`internal/service/workflow/handler.go`)
still run under resource controls so a runaway workflow cannot peg the host:

1. **Process-group kill on cancel** — every bash handler is started in its own POSIX process group (`Setpgid: true`). When the surrounding context is cancelled (timeout, user Stop click, server shutdown), the watcher goroutine sends `SIGKILL` to the *entire group*, not just bash. This is what reaps long-running ffmpeg / python / curl children that would otherwise keep running after the agent task ended. Linux + Darwin only; Windows is a no-op stub (`handler_windows.go`).

2. **FFmpeg concurrency cap** — a process-wide `semaphore.Weighted` throttles bash handlers whose script body contains `ffmpeg` or `ffprobe`. The cap is `max(1, runtime.NumCPU()/2)`; on a 4 vCPU GCE box that's 2 concurrent encodes, with the rest queueing on `Acquire(ctx, 1)`. Auto-detected, not configurable today.

3. **Workspace janitor** — `internal/server/workspace-janitor.go` sweeps `WorkspaceRoot` once per hour and removes `<task-id>/` dirs whose owning task is in a terminal status (`done`, `completed`, `cancelled`, `blocked`) AND whose terminal timestamp is older than `loopgov.Config.WorkspaceTTL` (default 24h). Also sweeps `<WorkspaceRoot>/.at-tool-output/<run-id>/` dump dirs by mtime under the same TTL. Set `WorkspaceTTL: -1` to disable. Unknown task IDs (workspaces from a different deployment on shared FS) are *kept*, not nuked.

Arbitrary JS and Bash handlers receive only non-secret variables. Secret values
resolve only through typed references at controlled tool boundaries; initially,
HTTPS `http_request` headers with per-variable tool and host allowlists.

## Host terminals: watching and control

A host terminal is a tmux session in its own transient systemd unit
(`internal/service/terminal/host.go`); the browser WebSocket is only an
attachment, never the shell's owner. Each connection spawns its own `tmux
attach` client, so tmux already fans output out to every attached screen — AT
does not buffer or broadcast anything itself.

Several connections may attach at once. Exactly one holds **control** and is the
only one whose bytes are written into the PTY; the rest watch. The registry
(`terminalSeat` in `internal/server/terminals.go`) lives on the host that owns
the tmux socket, never on the node a browser happened to reach: two browsers can
arrive through two replicas, and a per-replica flag would hand out two writers.
Attaching never takes control from whoever is typing; `control` is an explicit
request. When the holder disconnects, the longest-waiting watcher is promoted, so
a shell is never left attached but unusable.

`attach-session` deliberately does **not** pass `-d` (which used to disconnect
everyone else) and does **not** pass `-r` for watchers. tmux cannot toggle a live
client between read-only and read-write, so `-r` would make every handover a
kill-and-reattach under a running output pump. It is unnecessary: the PTY master
fd is private to the AT process, the session has no prefix and only two
scroll keys (`tmuxScrollArgs`), and input is gated at the single point where AT writes to the
PTY. Regression: `TestTerminalSeatControl`.

Scrolling: the browser sends two private sequences (`ESC[57500~` / `ESC[57501~`)
for the wheel and for touch, bound as tmux user keys on every attach. tmux turns
them into arrow keys for a full-screen program and into copy-mode scrolling at a
shell; any other key leaves copy mode and is typed. Keep tmux `mouse` off: it
would take text selection from the browser, and mouse-aware programs already get
their wheel reports. Regression: `TestTerminalScrollKeys`.

Sizing uses `window-size manual` plus `resize-window` from the holder only, so a
phone watching a desktop shell cannot reflow it; watchers resize only their own
viewport and are letterboxed. Both are best effort — tmux before 3.1 lacks them
and keeps its own sizing. The browser is told its role on attach, on handover and
on its next call after losing control (`{"type":"role"}`), because a screen that
silently discards keystrokes is indistinguishable from a frozen shell. Local
connections are woken immediately; remote ones learn within one 10s heartbeat,
while enforcement is immediate either way.

Terminals are per administrator account: records are owner-scoped, so one admin
cannot see or attach to another's terminal. Cross-account sharing would need an
explicit, revocable, audited permission model — these are usually root shells and
a watcher sees every keystroke, including secrets.

## Gateway OpenAI compatibility

The `/gateway/v1/...` endpoints aim to be a drop-in replacement for the
OpenAI HTTP API. Endpoints exposed today:

| Endpoint | Notes |
|---|---|
| `POST /gateway/v1/chat/completions` | Full OpenAI shape. Supports `tool_choice`, `parallel_tool_calls`, `n`, `presence_penalty`, `frequency_penalty`, `logit_bias`, `user`, `logprobs`, `top_logprobs`, `store`, `metadata`, `service_tier`, `seed`, `response_format`, streaming with `stream_options.include_usage`, `system_fingerprint`, full `finish_reason` vocabulary (`stop` / `length` / `content_filter` / `tool_calls` / `function_call`), `usage.completion_tokens_details.reasoning_tokens`. AT extensions: `at_fallbacks`, `extra_body`, `mock_response`, `timeout_ms`, and `Idempotency-Key` header. |
| `POST /gateway/v1/agents/{agent}/chat` | Agent gateway: runs an agent as a person proven by an identity-provider token, for an `act_for_users` API token. SSE with client tools. See *Agent gateway* below and `docs/agent-gateway.md`. |
| `POST /gateway/v1/messages` | Native Anthropic Messages API, sync and streaming. Lets an unmodified Anthropic-native client (Claude Code, Cline, Roo, Kilo) point its base URL at `<base>/gateway` and get routing, fallback, budgets and tracing. Accepts `x-api-key` as well as `Authorization`. Bare model names resolve through routing profiles. Errors use the Anthropic envelope, not the OpenAI one. |
| `POST /gateway/v1/embeddings` | OpenAI-shape embeddings. Accepts string or `[]string` `input`. Backed by `service.EmbeddingProvider` (OpenAI, Cohere, Gemini). Providers can declare `embedding_models` (Provider UI: "Embedding Models" + discovery via `POST /api/v1/providers/discover-embedding-models`); these are advertised alongside chat models by `/gateway/v1/models` (advisory — unlisted models are still forwarded). |
| `POST /gateway/v1/responses` | OpenAI Responses API, sync and streaming (`gateway-responses.go`). Supports `input` (string or items: messages with text/image/file/audio parts, `function_call`/`custom_tool_call` and their outputs — string or content array —, encrypted `reasoning`), `instructions`, `tools` (`function` and `custom`; hosted OpenAI tools are not offered), `tool_choice` incl. `allowed_tools`, `reasoning.{effort,summary}`, `text.{format,verbosity}`, `parallel_tool_calls`, `metadata`, `service_tier`, `prompt_cache_key`, `safety_identifier`, `max_tool_calls`. Streaming follows OpenAI's event protocol: every event has `sequence_number`; `response.created` → `response.in_progress` → per item `output_item.added`/`done` with `content_part.*`, `output_text.*`, `reasoning_summary_part.*`/`reasoning_summary_text.*`, `function_call_arguments.*` or `custom_tool_call_input.*`; terminal `response.completed`, `response.incomplete` (with `incomplete_details`) or `response.failed`. Stateless: `previous_response_id`, `conversation`, `background: true` and `item_reference` inputs answer 400; hosted-tool call items in the input are skipped. |
| `POST /gateway/v1/images/generations` | OpenAI-shape image generation. Backed by `service.ImageProvider` (OpenAI, MiniMax). Forwards GPT Image `background`, `output_format`, `output_compression`, `moderation` and `safety_identifier` (`user` as fallback); `style` and `response_format` reach only retired `dall-e-*` models, which alone accept them. Responses carry GPT Image `usage` (`input_tokens`/`output_tokens`, also metered and priced — image calls were previously recorded as free) and the reported `output_format`/`size`/`quality`/`background`. `stream: true` answers 400 (partial images are not relayed). |
| `POST /gateway/v1/audio/speech` | OpenAI TTS. Returns raw audio bytes. Backed by `service.AudioProvider`. `voice` is a name or `{"id": "voice_…"}` (sent upstream as that object); `instructions` is forwarded. `gpt-realtime-*` models synthesize over the Realtime API (see *Speech after the Speech API shutdown*); the default is `gpt-realtime-2.1-mini` on api.openai.com and `gpt-4o-mini-tts` on other hosts. Realtime usage is metered. `stream_format: "sse"` answers 400. |
| `POST /gateway/v1/audio/transcriptions` | Multipart upload (`file`, `model`, `language?`, `prompt?`, `response_format?`). Every other text field (`languages[]`, `keywords[]`, `include[]`, `temperature`, `timestamp_granularities[]`, `chunking_strategy`, `known_speaker_*[]`) is forwarded unchanged (`AudioTranscribeRequest.Options`). An omitted `response_format` stays omitted (provider default `json`; `gpt-transcribe` accepts nothing else — it used to be forced to `verbose_json`). The provider's JSON is returned verbatim (`usage`, `languages`, `words`, speaker segments, `logprobs`); token usage is metered. `stream=true` answers 400. |
| `POST /gateway/v1/audio/translations` | Same multipart shape; English translation via the provider's `/audio/translations` (`AudioTranscribeRequest.Translate`). `language` is not forwarded. |
| `POST /gateway/v1/moderations` | OpenAI omni-moderation shape. Backed by `service.ModerationProvider`. |
| `POST /gateway/v1/rerank` | Cohere-shape rerank: `query`, `documents`, `top_n?`, `return_documents?`. Backed by `service.RerankProvider` (Cohere today). |
| `POST /gateway/v1/decisions` | System 1 typed decisions: `{model, state, questions}` plus any `/v1/systemone` control (`max_len`, `lang`, `min_confidence`, …), forwarded unchanged. Backed by `service.DecisionProvider` (`systemone` providers). The upstream body is returned verbatim (`answers`, `usage`, `routing`). See *System 1 decision services* below. |
| `POST /gateway/v1/scores` | Attach a quality score to a trace the same API token produced: `{trace_id, observation_id?, name, data_type?, value? \| bool_value? \| string_value?, comment?}`. See *Trace explorer*. |
| `GET /gateway/v1/media/{id}` | Download media the **same API token** produced through the gateway (e.g. `generate_image` over MCP), either with that token in `Authorization` or with the per-object `?key=` embedded in the returned `download_url` (expires after 24h, migration 93). Workspace- and token-scoped via `storage_objects.token_id` (migration 91); browser/agent media, other tokens' media and expired keys answer 404. Always `attachment` with `CSP: sandbox`. See *Image generation from any model*. |
| `GET /gateway/v1/health` | Liveness — returns `{status, providers{}, version}`. No auth required. |
| `GET /gateway/v1/health/{provider}` | Per-provider readiness check (without dialing upstream). |
| `GET /gateway/v1/models` | OpenAI-shape model list (chat + embedding models). |
| `GET /gateway/v1/models/{model}` | One entry of that list (`models.retrieve()`); the ID may contain slashes. Models the token cannot list answer 404 `model_not_found`. |
| `GET /gateway/v1/model/info` | LiteLLM-shape model metadata for discovery clients. Uses the same gateway-token model filtering as `/models`; includes context/capability metadata and configured input/output/cache prices. Models without pricing remain listed with cost fields absent, while an explicit zero-price row is advertised as free. The Documentation page's opencode (V2) snippet uses `opencode-models-discovery@latest` with `modelsDiscovery: {enabled, endpoint: "<deployment path>/gateway/v1/models", smartModelName: true, modelInfoFormat: "litellm", modelInfoEndpoint: "<deployment path>/gateway/v1/model/info", cache: {enabled: true, ttlSeconds: 86400}}`. V2 caches discovery responses and enrichment metadata in persistent plugin storage; a fresh cache avoids network discovery during startup. `/models-discovery-refresh` refreshes it manually; `/models-discovery-console` browses models, inspects/clears the cache and (2.0.0+) edits per-model overrides; the `models_discovery_status` tool inspects cache state. The plugin's `omniroute` format reads only limits/capabilities from `/models` and never prices, so it left opencode without cost data; `litellm` reads limits, reasoning variants and prices from this endpoint. |
| `/gateway/v1/providers/{provider}/*` | Native provider passthrough — bypasses the OpenAI envelope. Useful for SigV4-signed Bedrock URLs, Cohere internal endpoints, etc. |
| `GET /gateway/v1/mcp/{name}/ws` | Raw WebSocket passthrough. When the named MCP server's `config.ws_upstream` is set (`{url, headers?, pass_query_params?, pass_headers?}`, `ws://`/`wss://`, header values support `{{var:key}}`), the upgrade request is reverse-proxied and frames are tunneled untouched. Same auth as the MCP endpoint (Bearer / `public` flag) plus a `?token=` query fallback for browser WS clients; AT's `Authorization`/`Cookie` never leak upstream. `pass_query_params` allowlists client query params (empty = all except AT `token`), and `pass_headers` allowlists raw client headers while preserving WebSocket handshake headers. |

### Supported provider types

| Type | Notes |
|---|---|
| `openai` | OpenAI + any OpenAI-compatible (Groq, Together, Fireworks, DeepSeek, xAI, Cerebras, Baseten, Perplexity, Ollama, LM Studio…). `auth_type: copilot` for GitHub Copilot (device-auth or a fine-grained PAT; see *GitHub Copilot provider*); `auth_type: chatgpt` for ChatGPT Plus/Pro OAuth through the Codex Responses backend. |
| `azure` | Azure OpenAI. `api_key` becomes `api-key` header; `base_url` must include the full deployment + `api-version`. |
| `anthropic` | Anthropic Claude with prompt caching ON by default (markers on system block + last tool + last message). Disable via `extra_headers: {at-prompt-caching: off}`. `auth_type: claude-code` for OAuth. |
| `bedrock` | AWS Bedrock Converse API. Credentials from `api_key` (`ACCESS:SECRET[:SESSION]`) or env (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`). Region from `base_url` host or `AWS_REGION`. |
| `vertex` | OpenAI-compatible Vertex AI endpoint. `credentials_json` (service-account key) or host ADC — see *Google Cloud credentials* below. |
| `vertex-gemini` | Native Gemini API on Vertex (keeps `thinkingConfig`, `safetySettings`, grounding). Needs `extra_headers.vertex_project` (or a `credentials_json` carrying its `project_id`); `extra_headers.vertex_region` defaults to `us-central1`. |
| `gemini` | Native Google Generative Language API (aistudio key). Default `safetySettings: BLOCK_NONE` on every category. Synthetic tool name `__google_search` / `web_search` activates Gemini grounding. |
| `cohere` | Native Cohere chat (v2/chat) + rerank (v2/rerank) + embeddings (v2/embed). |
| `minimax` | MiniMax via the Anthropic-compatible chat API + native MiniMax image/TTS endpoints. |
| `systemone` | External System 1 decision service speaking `POST /v1/systemone` — self-hosted Laya (`laya-serve`) or TypeSafe Jev. Decisions only; chat answers 501. `api_key` optional (Bearer). |

Provider-specific compatibility notes:

- **`tool_choice`** is plumbed to every provider:
  - OpenAI / Vertex: forwarded verbatim
  - Anthropic: translated (`auto` → `{type:"auto"}`, `required` → `{type:"any"}`, `{type:"function",function:{name:"X"}}` → `{type:"tool",name:"X"}`)
  - Gemini: translated to `toolConfig.functionCallingConfig` (`AUTO` / `ANY` / `NONE` + `allowedFunctionNames`)
  - Bedrock: translated to Converse `toolChoice` (`auto` / `any` / `tool`); `"none"` is emulated by omitting `toolConfig` entirely
  - Cohere: translated to v2 `tool_choice` (`REQUIRED` / `NONE`); forcing a specific tool maps to `REQUIRED` (closest native behaviour)
- **`parallel_tool_calls`** maps to Anthropic's `disable_parallel_tool_use` (inverted)
- **`response_format`** is best-effort on non-OpenAI providers:
  - Gemini: `json_object` → `responseMimeType: application/json`; `json_schema` → adds `responseSchema`
  - Cohere: `json_object` / `json_schema` → v2 `response_format` (`{"type":"json_object","schema":{...}}`)
  - Anthropic: no native equivalent — we append a system-prompt instruction asking for JSON output (and embed the schema for `json_schema`). Strict structured-output guarantees require the tool-call grammar pattern instead.
- **`logprobs`/`top_logprobs`** are OpenAI/Vertex only; non-OpenAI providers ignore them.
- **`n`** currently supports only `1`. Other values return HTTP 400 before inference across all providers. The internal response/stream contract represents one choice; forwarding `n > 1` previously paid for extra candidates and silently discarded them. Multi-choice response support requires extending that contract end-to-end.
- **`seed`** is honoured by OpenAI/Vertex/Gemini/Cohere; Anthropic ignores it.
- **`verbosity`, `prompt_cache_key`, `safety_identifier`** (Chat Completions and Responses; `text.verbosity` on Responses) are forwarded by the `openai` adapter only when set. `prompt_cache_key` and `safety_identifier` follow the prompt-cache host rules (`applyRequestIdentity`, `prompt-cache.go`) because strict OpenAI-compatible servers refuse unknown fields: a caller's `prompt_cache_key` replaces the derived conversation key on allowlisted hosts, `safety_identifier` goes to `api.openai.com` only. `reasoning.summary` and `max_tool_calls` reach the Responses upstream. Other providers ignore them. Regression: `TestNewOpenAIRequestFields`.
- **Tools on GPT-5.6 / GPT-6 go to `/responses`.** On `api.openai.com` these models answer function tools on `/chat/completions` with 400 unless `reasoning_effort` is `none` (GPT-6 Astra, 6.1 Sol and 6.2 do not even accept `none`; GPT-6 also refuses an omitted effort, GPT-5.6 reasons by default and accepts it). With the automatic wire API, `usesResponsesFor` (`openai/responses.go`, `ChatToolsNeedResponses`) sends such a request to the Responses API, where tools and reasoning combine; requests without tools stay on Chat Completions. Explicit `compatibility.wire_api: chat` is honoured, and other hosts are never guessed at. Every agent loop sends tools, so this is what made GPT-6 agents work. Regression: `TestChatToolsNeedResponses`, `TestToolRequestsRouteToResponses`.
- **Anthropic structured outputs.** A `json_schema` `response_format` becomes native `output_config.format` on Claude models that support it (adaptive-thinking models, Opus 4.5, Haiku 4.5; `anthropicSupportsStructuredOutputs`), so the API guarantees schema-valid JSON. `output_config.effort` and `format` share the object (`outputConfig`). Older models, MiniMax and Copilot's Messages route (`WithoutNativeStructuredOutputs`) keep the system-prompt instruction; `json_object` always does. The inbound Messages endpoint maps `output_config.{effort,format}` and `service_tier` onto the portable options, so a fallback to another family keeps them; only Anthropic's own tiers (`auto`, `standard_only`) are sent to Anthropic. Regression: `TestBuildRequestBodyStructuredOutputs`, `TestAnthropicOutputConfigMapping`.
- **Compatibility** (`config.compatibility`, `config.ProviderCompatibility`, OpenCode's `compatibility`; Providers editor → *Compatibility*). All fields are opt-in and read by the `openai` type with API-key auth (`openai.Compatibility`, `compat.go`), except `cache_ttl`, which the `anthropic` adapter also honours on its default markers. `cache_format: "anthropic"` adds `cache_control: {type: ephemeral}` to the last tool definition, the last system message and the last two user/tool messages — on a tool message at message level, never on assistant messages, because gateways ignore markers there (opencode#57199) — for Claude served through OpenAI-compatible proxies that cache only marked prefixes. `cache_ttl` (`5m`/`1h`) adds `ttl` to the markers. `reasoning_field` is read first from responses (reasoning_content, `reasoning` and `reasoning_text` are always accepted as fallbacks) and is the field prior assistant reasoning is sent back in; `require_reasoning` (default on when a field is set) sends it as `""` when absent. `max_tokens_field` renames the output limit, `stream_usage: false` drops `stream_options`, `prompt_cache_key` forces the conversation key on/off (nil = host allowlist), `require_assistant_after_tool` inserts `{"role":"assistant","content":"Done."}` between a tool result and a user message. Messages are copied, never the caller's maps. Regressions: `openai/cache-format_test.go`, `openai/compat_test.go`. Usage reports cache writes as `prompt_tokens_details.cache_write_tokens`; Chats stores `at_usage.cache_read`/`cache_write` and the session sidebar shows a Cache section (last call and conversation, hit %).
- **Reasoning effort** (`service/reasoning.go`) uses the vocabulary `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`. Adapters express different subsets: OpenAI/Azure/Vertex forward all of them, Anthropic `low`–`max`, MiniMax `low`–`max`, and Gemini `minimal`–`xhigh`. Per-model lists come from the providers' published tables (`DetectModelReasoningEfforts`). Unrecognised models are reported as unknown, not guessed. `model_capabilities.<model>.reasoning_efforts` overrides detection, and `[]` marks a model as non-reasoning. Providers → Model capabilities → Reasoning edits this, and `provider_set_model_capability` accepts it. Claude 4.6+ receives `thinking: {type: adaptive}` plus `output_config.effort`, because 4.7+ rejects `{type: enabled}` with a 400. Earlier Claude models keep thinking budgets. An explicit `thinking.type` of `adaptive`, `between_tools` (Sonnet 5.5's no-up-front-thinking mode, rejected upstream at `xhigh`/`max`) or `disabled` is forwarded as-is; the first two keep `output_config.effort`. A type the model rejects is mapped to the closest accepted one instead of a 400 (`AnthropicAcceptsThinkingType`): always-thinking models (Fable, Mythos, Opus/Sonnet 5.5+, including Opus/Sonnet 5.6) get `adaptive` at `low` effort for `disabled`, Sonnet 5.5 gets `between_tools` for `disabled`, and older models get `disabled` for `between_tools` (`TestThinkingTypeFallsBackToAcceptedType`). Those same models (Fable/Mythos 5.1+, Opus/Sonnet 5.5+) reject a forced `tool_choice` (`any`/`tool`) on every thinking setting, so it is relaxed to `auto` (`AnthropicRejectsForcedToolUse`, `TestForcedToolChoiceRelaxedOnModelsThatRejectIt`). Claude 5+ and Mythos Preview omit thinking text unless `thinking.display: "summarized"`, so the stream was silent for minutes while the model thought; the adapter now sends `summarized` on those models (no cost difference) unless the caller sets `thinking.display` (accepted on both inbound shapes) or disables thinking (`AnthropicHidesThinkingByDefault`, `TestClaude5ThinkingDisplaySummarized`). Gemini `minimal` maps to `thinkingLevel: MINIMAL` on 3+ and to a 512-token budget on 2.5; `xhigh` maps to `thinkingLevel: XHIGH` (Gemini 4 Neon/Hydrogen) and is left unset on 2.5. MiniMax rides the Anthropic adapter: `MiniMax-M3.1-Flash` gets `thinking: {type: adaptive}` + `output_config.effort` (it rejects `none`/disabled thinking), `MiniMax-M3` only `thinking: {type: adaptive}` (no depth control, so no effort list is advertised), older models keep thinking budgets (`MiniMaxThinkingMode`). Grok models served over the `openai` type are detected from docs.x.ai (`grok-4.5`–`4.7`: `low`–`xhigh`; `grok-4.3` adds `none`; `grok-4.20` has no configurable effort and stays unknown). The effective per-model lists are returned as `reasoning_efforts` by `/api/v1/info` and provider reads, and they drive the Chats, Agents and agent-builder pickers. The gateway advertises them as `capabilities.reasoning` / `reasoning_efforts` on `/gateway/v1/models`. On `/gateway/v1/model/info` they appear as LiteLLM `supports_reasoning`, every `supports_<level>_reasoning_effort` flag and `supported_openai_params`, which is how `opencode-models-discovery` builds variants. All flags are explicit because the client treats unset low/medium/high as supported. Only models with a known list get these fields. Regression: `internal/service/reasoning_test.go`, `TestApplyGatewayReasoningCapabilities`, `antropic/reasoning_test.go`.
- **Web search**: a synthetic tool named `web_search` (or `__google_search` / `google_search` on Gemini, `__web_search` on Anthropic) activates the provider's native internet search — Gemini/vertex-gemini `googleSearch` grounding, Anthropic server-side `web_search_20250305`. OpenAI search-preview models take `web_search_options` (also forwarded by the vertex adapter). Note the tool name is consumed by the provider: a user-defined function tool with the same name will not be called on those providers.
- **Gemini thinking** is selected per model generation, because the two field names are mutually exclusive and sending the wrong one is a 400: Gemini 3+ (`gemini-3*`, and later majors) gets `thinkingLevel` (`MINIMAL`/`LOW`/`MEDIUM`/`HIGH`/`XHIGH`), Gemini 2.5 and earlier get `thinkingBudget` in tokens. `reasoning_effort` low/medium/high maps to 2048/8192/24576 tokens or the matching level; an explicit `thinking` block wins over it, and `thinking.budget_tokens: 0` is preserved (`thinkingBudget` is a pointer, so a zero budget is no longer erased by `omitempty`). Any enabled config also sets `includeThoughts`, which is what actually makes Gemini emit `thought` parts — without it `reasoning_content` was always empty. Requests that ask for no thinking still send no `thinkingConfig` at all. See `geminiThinkingConfig` in `internal/service/llm/gemini/openai_compat.go`.
- **Gemini tool-call correlation** uses `functionCall.id` / `functionResponse.id` when the model supplies one. Matching results to calls by function name alone is ambiguous whenever a single turn calls the same function more than once, which is the normal parallel-tool-call case. Upstream IDs are preserved into `service.ToolCall.ID` and echoed symmetrically on both the call and the response. IDs this adapter minted itself (`call_<ulid>`, used only when the model sent none) are never replayed upstream, since Gemini never issued them.
- **Gemini usage** folds `toolUsePromptTokenCount` into `PromptTokens`: server-side tool input (Google Search grounding, code execution) is billed as input but reported outside `promptTokenCount`, so ignoring it under-reported cost on every grounded request. `cachedContentTokenCount` is subtracted from `promptTokenCount` because the latter is the total effective prompt size and already includes the cached prefix. Explicit context caching (the `cachedContents` resource) is not managed by AT; a pre-created handle can be passed through as `extra_body.cachedContent`. Implicit caching needs no wiring and works today — the request prefix AT builds is byte-stable across calls.
- **Finish reason vs tool calls**: adapters call `common.ReconcileToolCallFinish` after collecting tool calls, so a response carrying pending calls is always `Finished: false` / `finish_reason: "tool_calls"`. OpenAI itself reports `tool_calls`, but many OpenAI-compatible servers (Ollama, LM Studio, vLLM, several hosted gateways) return `"stop"` with a populated `tool_calls` array; the agent loops gate execution on `resp.Finished || len(resp.ToolCalls) == 0`, so taking that at face value silently dropped the calls and ended the run on whatever text came with them. Truncated/filtered responses (`length` / `content_filter`) drop their partial calls *before* reconciliation, so those stop reasons are preserved. `wire.NormalizeFinishReason` / `wire.MapStreamFinishReason` (`internal/gateway/wire`) apply the same rule at the gateway edge. Regression: `internal/service/llm/openai/compat-regression_test.go`.
- **`refusal`** is a first-class field (`service.LLMResponse.Refusal`). OpenAI returns it *instead of* content, with `finish_reason: "stop"`, on structured-output and safety refusals — so dropping it made a refusal indistinguishable from an empty response. It is forwarded in the gateway's `message.refusal` (the wire field already existed but was never populated) and reported by org delegation as a `REFUSED` result instead of an unexplained `EMPTY_RESPONSE`.
- Upstream provider errors surface as real gateway errors (429/5xx envelopes), never as HTTP-200 responses with error text in `content`.
- Provider `type` strings are validated on create/update against `service.SupportedProviderTypes` (openai, anthropic, azure, bedrock, vertex, vertex-gemini, gemini, cohere, minimax, systemone).

Provider contract regressions are covered by `internal/service/llm/contracts_test.go`, per-adapter `contracts_test.go` files, and the gateway translation tests. Native JSON Schema providers use `service.CopyJSONSchema`; do not apply Gemini's restrictive filter to their tools (it removes referenced arguments and constraints). Gemini inlines acyclic local references before applying its schema subset. OpenAI/Vertex/Codex preserve explicit tool `strict` settings; Responses tools use their native flat shape and are normalized before adapter dispatch.

Streaming adapters relay through `common.StreamWithContext` so cancellation closes the upstream body and drains blocked parser sends, allowing limiter slots to be released. Missing completion signals are errors rather than successful EOFs. Shared `common.ParseToolArguments` rejects malformed/non-object arguments. OAuth proxy credentials are resolved before forwarding; caller bearer tokens/cookies are not fallback upstream credentials. Gemini remote-image requests explicitly suppress provider credential injection.

Error envelope conforms to OpenAI's shape including `param` where applicable:

```json
{"error":{"message":"...","type":"invalid_request_error","param":"model","code":"model_not_found"}}
```

A wrong base URL must not look like an empty gateway. Every unmatched path under
`/gateway`, the prefix itself, and `<base>/v1/*` (the `/gateway` segment dropped)
answer `404` with `code: unknown_endpoint` naming the correct base URL. Without
those routes the SPA catch-all (`baseGroup.Handle("/*", …)`) served `index.html`
with HTTP 200 and `text/html` for a trailing slash, a typo, a wrong method or a
truncated base URL, and an OpenAI client reported "no models" rather than a
configuration error. A trailing wildcard does not match its own slashless base in
ada, so `/gateway` is registered separately. `/gateway/v1/models` returns `data`
as `[]`, never `null` — clients iterate it without a nil check — sorted by model
ID, since Go map iteration order previously reshuffled pickers between restarts.
Regression: `internal/server/gateway-routing_test.go`.

### Speech after the Speech API shutdown

OpenAI shuts `/v1/audio/speech` (`tts-1`, `tts-1-hd`, `gpt-4o-mini-tts`) down on
2027-01-06; the replacement `gpt-realtime-2.1-mini` exists only on the Realtime
API. `openai.Provider.GenerateAudio` therefore routes `gpt-realtime-*` models
(`IsRealtimeSpeechModel`) to `realtime-speech.go`: a WebSocket to
`<api root>/realtime?model=…` (provider proxy, TLS setting, extra headers and
token source applied; a Developer Space transport refuses), one
`session.update` (instructions telling the model to read verbatim, plus the
caller's `instructions` as "How to speak", PCM 24 kHz, voice, speed, no turn
detection), then per chunk of ≤1200 runes (`speechChunks`, cut at sentence
ends) an out-of-band `response.create` (`conversation: none`) whose
`response.output_audio.delta` PCM is concatenated until `response.done`.
`error` events and non-completed responses fail the call. Output is `wav`/`pcm`
natively; `mp3`/`opus`/`aac`/`flac` are encoded with `ffmpeg` when it is on the
server's PATH (omitted format = mp3, or wav without ffmpeg; a requested format
that needs ffmpeg is refused before any audio is paid for). Realtime voices
exclude `fable`/`nova`/`onyx`; speed is 0.25–1.5; ≤20000 runes per request.
Token usage from `response.done` rides `AudioResponse.Usage` (not JSON) and is
settled by `budgetedProvider` and metered by the gateway. Other models keep
`/audio/speech`, which compatible hosts still serve. The model is chosen per
host (`speechModel`). ChatGPT/Copilot/Claude subscriptions include no speech
API, so speech needs an API-key OpenAI provider or MiniMax.

- **`generate_speech`** (non-host built-in, "Other" family;
  `builtin-tools-speech.go`): `text` plus optional `provider`, `model`, `voice`,
  `instructions`, `speed`, `format`. Like `generate_image` it never puts audio
  into the conversation: the file goes to the run's work directory or the
  caller's media (Chats attaches it as a player; gateway MCP calls get a
  `download_url`). Subscription providers are excluded from the automatic
  choice and refused by name.
- **Chats read aloud**: `POST /api/v1/chats/speech` (`models.use`,
  `chat-speech.go`) resolves the provider like a Chats completion
  (`chatProviderInfo`), meters to the account (`source: chats`) and returns the
  audio bytes. The page (`helper/read-aloud.ts`) adds `read` to each final
  answer, strips Markdown (`speakableText`: code blocks, images and links
  dropped), and plays either the browser's own speech synthesis (free,
  chunked utterances) or a server speech model; the source and voice are a
  per-device preference (ctrl+p → Read aloud voice). Leaving the conversation
  stops playback. Dictation was already in the composer (`VoiceInput`).
- The workflow `audio_generate` node and the bundled `openai-tts` skill
  template were updated to the Realtime model and to point at the built-in.

Regressions: `openai/realtime-speech_test.go` (fake Realtime server:
handshake, session, chunking, usage, errors, formats),
`TestGenerateSpeechTool*`, `TestChatSpeechAPI`, `_ui/tests/read-aloud.test.mjs`.

### GitHub Copilot provider

`auth_type: copilot` builds `internal/service/llm/copilot.Provider`, not a plain
OpenAI adapter. Copilot serves each model on its own API, and since GPT-5 and
the Codex family `/chat/completions` answers many of them with 400
`model_not_supported`. Routing follows the model catalog's
`supported_endpoints` (cached 30 min, failures retried after a minute): Messages
first, then Responses, then Chat Completions (`Model.Endpoint`, the order
GitHub's and OpenCode's clients use). Without an entry, `FallbackEndpoint`
routes Claude to Messages, GPT-5+ (except gpt-5-mini), Codex, Grok and MAI Code
to Responses, the rest to Chat. Messages reuse the Anthropic adapter
(`WithTransport`, `WithoutNativeWebSearch`, since Copilot has no Anthropic
server tools); gateway messages in OpenAI wire shape are translated to blocks
first. Responses reuse the OpenAI adapter's `/responses` path (below).

`copilot.Transport` authenticates every call. `Auth` exchanges the GitHub token
at `api.github.com/copilot_internal/v2/token` (cached to 5 min before expiry)
and, when GitHub refuses that with 403/404 (some Business/Enterprise seats;
data-residency hosts have no exchange at all), sends the GitHub token itself
for an hour before trying again. Fine-grained PATs (`github_pat_`, *Copilot
Requests* permission) skip the exchange. A 401 drops the cached token and
retries once. Requests to `api.githubcopilot.com` go to the account's host
(`endpoints.api` from the exchange or `copilot_internal/user`, only
`*.githubcopilot.com`/`*.ghe.com` https hosts accepted); any other base URL is
used as written. The preset now stores `https://api.githubcopilot.com`; older
`…/chat/completions?api-version=…` values still work (`APIRoot` strips the path
and query). Headers: editor identity plus `X-GitHub-Api-Version: 2026-08-01`,
`Openai-Intent`, `X-Initiator` (`agent` for tool-result follow-ups, which GitHub
does not bill as premium requests), `Copilot-Vision-Request` for images and
`X-Interaction-Id` from the upstream session. `extra_headers` override them,
except a saved `Accept`/`Content-Type`, which would break SSE. No
`prompt_cache_key` is sent. Bodies up to 32 MiB are buffered for the one 401
retry; larger ones stream unchanged without a retry. A failed account-host
lookup is not repeated for 5 minutes. On the Messages route consecutive wire
messages are translated together (parallel tool results share one user
message), and with no caller limit `max_tokens` is capped at the catalog's
`max_output_tokens` when that is below the adapter's 32000 default.
Regressions: `internal/service/llm/copilot/copilot_test.go`.

### OpenAI Responses API upstream

The `openai` adapter can call `/responses` (`internal/service/llm/openai/responses.go`)
next to the configured chat URL. `compatibility.wire_api` selects it: `""`
(automatic: Chat Completions, except Codex, `*-pro`, deep-research and
computer-use models on `api.openai.com`, which OpenAI serves only on
`/responses`), `"chat"` or `"responses"` (Providers → Compatibility → *Chat
API*). Requests are always streamed and stateless (`store: false`, full
history, no `previous_response_id`); reasoning settings and
`include: reasoning.encrypted_content` are sent only to reasoning models
(`responsesReasoningModel`), whose encrypted items replay with tool calls as on
the Codex path; a non-reasoning model gets the history without reasoning
items (a conversation may have switched models). An explicit effort other than
`none` also marks a model as reasoning, for catalog names the effort table does
not know. Request building and SSE parsing are shared with the ChatGPT
Codex provider (`buildResponsesRequest` with a Codex or API style,
`readResponsesStream`); the API style also maps `max_output_tokens`,
temperature, top_p, metadata and user. `response.incomplete` with
`max_output_tokens`/`content_filter` (and no pending tool call) is now a
`length`/`content_filter` stop rather than an error, on both paths. Errors are
typed `UpstreamError`/`RateLimitError`. Regressions: `responses_test.go`.

### Anthropic web search version

A synthetic `web_search` tool becomes Anthropic's server-side search on an
API-key `anthropic` provider. `compatibility.web_search` (Providers →
Compatibility → *Web search*) picks the version: `""` keeps
`web_search_20250305` (every platform, zero-data-retention eligible);
`"dynamic"` sends `web_search_20260318` with `response_inclusion: excluded`,
where Claude filters results with code before they enter the context. Dynamic
needs Claude 4.6+ on Anthropic-hosted platforms and is outside ZDR/HIPAA by
default, so it is opt-in. Claude Code OAuth and Copilot's Messages route keep
`web_search` a function tool. Server-tool result blocks are already dropped
from AT responses. Regression: `TestBuildRequestBodyDynamicWebSearch`.

### Gateway CORS

`/gateway/v1/*` answers cross-origin browser calls from any origin
(`internal/server/gateway-cors.go`), so another AT installation can use this one
as a Chats local provider (`https://<host>/gateway/v1` + an API token) with no
configuration. Opening it is safe because admission is a header token, never
ambient state: credentials are not allowed and the gateway group strips
`Cookie`. Preflights reflect the requested header names (`*` never covers
`Authorization`), answer Chrome's Private Network Access preflight, and responses
expose `x-at-*` / `retry-after`. The gateway MCP endpoints (public servers admit
anonymous requests) and plugin downloads keep the default ada policy, as does the
rest of the application. Browsers cannot skip certificate verification, so
local providers have no insecure option; the UI points untrusted-certificate
endpoints at a server-side provider with `insecure_skip_verify`. Regression:
`TestGatewayCORS`.

### Deployment sub-path (`server.base_path`)

`config.NormalizeBasePath` canonicalizes the value once at load: either `""`
(root) or a cleaned path with a leading slash and no trailing slash. This has to
be central because routes reach the table two ways — ada groups, which run
`path.Join` and tolerate `at` or `/at/`, and raw prefix concatenation for the
`/auth`, workspace and runtime route tables, which does not. Under `/at/` the
latter produced patterns like `/at//auth/*` whose empty segment no request can
match, so authentication and workspace endpoints silently disappeared while
`/gateway` and `/api` kept working. `..` segments are rejected rather than
resolved, because `path.Clean` would turn a typo into a prefix that serves
somewhere else.

The bare prefix (`GET /at`) redirects `301` to `/at/` instead of 404ing: a
trailing wildcard does not match its own slashless base, and the trailing slash
is load-bearing — asset URLs, the axios `baseURL`, the service-worker scope and
the session cookie path are all resolved relative to it, so serving the SPA at
`/at` would resolve every one of them a level too high.

UI code that shows an absolute URL for a server route (webhooks, MCP endpoints,
Claude Code marketplace links) must build it with `lib/helper/deployment-url.ts`
(`deploymentUrl` / `deploymentWsUrl` / `deploymentOrigin`), which resolves
against `document.baseURI`. `location.origin` and `location.host` drop the
prefix, and `location.pathname` yields the current SPA route rather than the
deployment root. Regression: `internal/config/base-path_test.go`,
`internal/server/gateway-routing_test.go`.

### AT extensions to `/chat/completions` and `/responses`

These are non-standard fields the gateway accepts in addition to the
OpenAI shape. **All are opt-in** — the gateway behaves exactly like
upstream OpenAI when none of them are present.

| Field | Default | Behaviour |
|---|---|---|
| `at_fallbacks: ["provider/model", ...]` | `[]` (off) | When set, the gateway retries on the next entry if the primary fails with a retryable upstream error (429 / 529 / 5xx / timeout / context cancel). 4xx other than 429 does NOT trigger fallback. The model that actually served the response is reported in the `x-at-model-used` response header. Streaming requests fall back too, bounded by the commitment boundary: nothing is written to the client until the upstream stream opens, so an open failure is recoverable and a failure after the first chunk is not. |
| `extra_body: {...}` | `{}` (off) | Merged into the upstream provider request body **after** AT's own field mapping. Keys collide-overwrite our own keys. Use it for provider-native fields we don't surface yet (Anthropic `cache_control`, Gemini `safetySettings`, Bedrock `additionalModelRequestFields`, …). |
| `mock_response: "..."` | `""` (off) | When non-empty, returns a synthesized response immediately with no upstream call. Works for both sync and streaming. Streaming emits `role` → `content` → `finish=stop` chunks. Response carries `x-at-mock-response: true`. |
| `timeout_ms: <int>` | `0` (off) | Per-call deadline applied via `context.WithTimeout` across the entire fallback chain. `0` inherits the request context (no extra cap). |
| `Idempotency-Key: <string>` (header) | unset (off) | When present, the gateway caches the response (status + body + headers) for 5 minutes scoped to `(token_id, path, key)`. Subsequent requests with the same key replay the cached response and add `x-at-idempotent-replay: true`. 5xx responses are not cached. |

### Agent gateway (embedding agents in a website)

Migration 113. `POST /gateway/v1/agents/{agent}/chat` (`internal/server/agent-gateway.go`)
runs an agent **as a person** for a website backend. Operator guide:
`docs/agent-gateway.md`. It needs two credentials; neither alone is enough:

- The Bearer API token must have `act_for_users` (`tokens.act_for_users`,
  with `allowed_agents_mode` / `allowed_agents` by ID or name). Only workspace
  administrators may create such a token or toggle the flag
  (`mayGrantActForUsers`, store-enforced on create and on update). Update
  requests that omit all three fields keep them (`APIToken.KeepAgentGateway`);
  sending only some of them is a 400.
- `subject_token` is a token the person's IdP issued. `nativeauth.TokenExchanger`
  (`internal/nativeauth/exchange.go`) verifies it locally with ada's bearer
  strategy: signature against the provider's JWKS, exact `issuer`, one of
  `audiences`, required `exp`, `nbf`. The provider must have
  `token_exchange` on; `validateExternalProvider` then requires a JWKS URL,
  an issuer and 1–16 audiences. Strategies are cached per provider version.
  The token itself is never stored.

The verified identity goes through `nativeauth.ExternalIdentityLink`, shared
with the browser callback, so the asserted roles/claims (and `roles_claims`)
are identical, and `AllowedEmails` is checked the same way. The account then
comes from `CompleteAuthExternalIdentity(..., account=nil, ...)`: no session
is created. Without `exchange_provisioning` an unknown subject is
`ErrExchangeUnknownUser`, checked through `HasAuthIdentityLink`.

`bindAgentGatewayUser` binds the run in the **token's workspace** as that
account: `ResolveWorkspaceAccess(…, "")`, which also runs claim admission,
so a mapped SSO group makes a first-time person a member. The provenance has
`ActorTokenID`, and `revalidateRuntimeExecution` gained a branch
(`revalidateAgentGatewayActor`): every action re-checks that the token still
exists in that workspace, is unpaused and unexpired and keeps
`act_for_users` (5s cache), and that the person is still a member. The request
never names the user. Agent lookup (`GetAgent`, then `GetAgentByName`) runs as
the person, so a personal agent of someone else is not reachable.
`withUserUsage("agent_gateway")`, `contextWithGuardrailToken` and the token's
pricing workspace are installed, so the person's allowance, guardrail
policies naming the token and token limits all apply. Token limits are
checked up front with `checkTokenLimits`.

Sessions are ordinary chat sessions owned by the person
(`config.gateway_token_id` records the token); continuing one requires the
same person, token, agent and workspace, and anything else is 404. They appear
in the person's own Sessions. The turn is `runAgenticLoopMessage` itself.

**Client tools.** `client_tools` (≤64, `[A-Za-z0-9_-]{1,64}`, schema ≤32 KiB)
ride the context (`contextWithClientTools`). The loop appends them after
server tools, and a name already used by a server tool is dropped. A call to
one is not executed: it emits `client_tool_call`; after the step's other
calls run and are stored, the loop emits `waiting` and returns. The gateway
answers `client_tool_calls` plus `done{status: requires_action}`. The next
request sends `tool_results` for exactly the open calls
(`openClientToolCalls` on the last assistant step; missing, extra or
duplicate results are 409). They are stored as tool rows (≤256 KiB each), and
a request with no new text is a continuation (`isClientToolContinuation`):
no user message is stored, and history ends with the results. A new
message while calls are open is 409. Tools listed in
`confirmation_required_tools` are refused at once in gateway runs
(`isAgentGatewayRun`), since nobody can approve them.

SSE frames all carry event names: `session`, `message{content, final}`,
`tool_call`, `tool_progress`, `tool_result`, `client_tool_calls`,
`tool_confirm`, `error`, `done{status: completed|requires_action|failed}`.
Pre-stream errors use the OpenAI envelope with codes `act_for_users_required`,
`invalid_subject_token`, `unknown_user`, `no_workspace_access`,
`agent_not_found`, `invalid_session`, `tool_results_required`,
`invalid_tool_results`, `token_limit_exceeded`.

UI: Authentication settings → provider → *Token exchange (agent gateway)*;
API tokens → *Act for users* (`TokenActForUsers.svelte`). Regressions:
`internal/nativeauth/exchange_test.go` (signature, issuer, audience, expiry,
missing exp, disabled provider/exchange, allowed emails, provisioning),
`internal/server/agent-gateway_test.go` (end to end against a JWKS IdP and
Postgres: refusals, claim admission, run as the person, client tool round
trip, session isolation, pause; revalidation after the flag is turned off),
`internal/store/postgres/agent-gateway-token_test.go` (administration and
field preservation).

### Routing profiles

`at_fallbacks` is read from the request body, which the clients that most need it
cannot write: Claude Code, Cursor, Cline and Roo send a fixed body shape, so the
fallback engine was unreachable for them. A **routing profile** is a stored,
workspace-scoped name bound to an ordered list of `provider/model` targets. A
request whose `model` is that name expands to the chain and routes through the
same machinery.

Resolution lives in `chatCallChain` (`internal/server/gateway-extensions.go`) and
fires only when the request carries no `at_fallbacks` **and** the model contains
no `/`. Explicit beats implicit, and a qualified model is never looked up, so no
request that works today changes meaning. The absence of `/` is the whole
discriminator, which is why a profile name may not contain one — enforced in
`service.ValidateRoutingProfile`, the HTTP handler and a schema CHECK, because a
stored name with a slash would be permanently unreachable.

Expansion happens *before* `resolveModel`, so every target still passes the
unchanged token model-access and provider-allowlist checks: a profile grants
routing, never authorization. Targets the token cannot use are skipped; a profile
whose every target is denied reports against the profile rather than naming
models the caller may not enumerate. The serving name is reported in
`x-at-routing-profile`, and profiles are advertised by `GET /gateway/v1/models`
with `at_routing_profile: true` (as `object: "model"`, because a client with a
fixed model picker is the reason they exist). Managed at
`/api/v1/routing-profiles` under the `providers.read`/`.write` capability —
deliberately reusing it rather than introducing a kind no existing permission
bundle would carry. Migration `55`; feature key `routing_profiles`.

**Strategies** (migration 107, `strategy` + `weights` columns, default
`priority` so existing profiles are unchanged) only *order* the resolved chain
(`orderRoutingTargets`, `internal/server/routing-strategy.go`); the request
still falls back through every remaining target, and cooled/circuit-open
targets are moved back afterwards. `round_robin` rotates the first target with
an in-memory per-profile counter (per replica). `weighted` samples the order
without replacement by weight (missing = 1, 0 = fallback only, ≤1000, keys must
be targets). `least_cost` sorts by configured input+output price per 1M
(`modelPricingFor`); unpriced targets follow in listed order, because unknown is
not free. `sticky` ranks by rendezvous hash of the request's session ID
(`withRoutingAffinity`, same sources as trace sessions) or, without one, the
API token, so one conversation keeps hitting the same provider prompt cache.
Regression: `routing-strategy_test.go`, `TestRoutingProfileStrategyRoundTrip`.

**`x-at-route-decision`** (all chat-shaped endpoints, CORS-exposed) explains the
pick: `profile=…; strategy=…; served=…; attempt=N/M; order=…; deferred=<model>:cooldown|circuit_open`.
Entries of `order` before `attempt` failed. It is set per streaming attempt
before the first byte and on the final sync response.

### Personal free-tier setup and provider quotas

Providers includes **Free-tier setup and workspace policy** (`FreeTierSetup.svelte`).
The shipped `service.FreeTierCatalog` is documentation (official endpoints,
signup/limits links, review date and privacy notes), never an entitlement or a
token grant. The wizard creates personal providers, a private workspace-bound
priority profile and, only with `tokens.write`, an optional 30-day personal token
restricted to those targets (no MCP/webhooks). Paid fallback is explicit and last.
It never guesses zero prices, pools users' keys, fetches a paid catalog feed or
automatically retries writes. Partial success is retained and named for recovery.

Migrations 108–110 add durable `config.quota` accounting (day/month UTC request
and token pools, plus optional model subpools), personal routing-profile
`owner_user_id`, and per-workspace `provider_use_policy`. Quotas ride the existing
`budgetedProvider` boundary with physical provider IDs, using row-locked
reservation/settlement. Missing usage and crashed calls retain conservative
reservations until rollover. A quota refusal is fallback-eligible 429
`provider_quota_exceeded`, never outage evidence. Counters are local to AT, not
upstream balances: separate rows for one upstream account are not pooled, and
out-of-AT calls are invisible. No output cap is injected; admission reserves
requested output (32000 when absent). Opaque calls without an estimate must use
request ceilings, not token ceilings.

Policy reads ride `workspace.read`, writes `workspace.write` with version CAS
and execution-policy bump. It can block catalog free-tier personal providers
(known hosts too, including paid accounts on those hosts) and restrict all personal
providers to exact HTTPS hosts. `null` allowlist is unrestricted; `[]` refuses
all. Creation, updates, catalog reads and live runtime resolution enforce it;
other workspaces retain their own policy. This is not a network sandbox or DLP:
trusted-host tools, browser-local providers and relays need separate controls.

Private profiles are visible only to their owner in the selected workspace; only
live personal-token owners can resolve/list them through the gateway. Existing
workspace profiles keep their behaviour. APIs for private profiles live beneath
`/personal-providers/routing-profiles`, with store ownership guards for every
read/write. Account deletion sweeps them. See `docs/free-tier-providers.md` for
limits, recovery and regression paths.

### Provider templates

Migration 126 (`provider_templates`, `provider-templates.go` in server and
store). Administrators save a provider form as a template (*Save as template*
in the provider editor); everyone sees it first in Providers → *From Template*
and gets the form prefilled (`fillFormFromConfig`), then fills the rest (API
key) and creates the provider through the normal, fully admitted endpoints. A
template is presentation only: nothing is locked and it grants nothing.
`workspace_id` NULL = every workspace (platform administrators only); workspace
templates need `providers.write`. Listing rides `workspace.read`.
`SanitizeProviderTemplateConfig` drops `api_key`, `credentials_json`, OAuth
tokens, `disabled`, global sharing and template links on write and read; header
values are kept and readable by members. Regression:
`TestProviderTemplatesScopeAndSecrets`.

**Linked providers** (no migration; `config.template_id` /
`config.template_overrides` in the provider JSON). A provider created from a
template is linked by default (*Keep in sync with this template*). The template
owns `model`, `models`, `embedding_models` and the per-model `model_pricing`,
`model_limits` and `model_capabilities`; credentials, endpoint, headers and
availability stay with the provider. Every provider save recomputes the
overrides in the store (`linkProviderTemplate`): the managed keys whose value
differs from the template (`models`, `model`, or per model such as
`model_pricing:gpt-5`), so an edit makes that value the person's own. A
template update rewrites every linked provider in the same transaction
(`propagateProviderTemplate`, `service.ApplyProviderTemplateRaw`, which edits
only the managed JSON keys so encrypted credentials are untouched); overridden
keys are kept, new models and prices arrive. Propagation is on write rather
than merge on read because model lists and prices are read by many SQL paths
(`ProviderModelPrices`, catalog, quotas). Default-workspace providers are
reloaded into the gateway registry (`refreshTemplateLinkedProviders`); others
resolve through the execution cache's config digest. A workspace template can
be linked only from its workspace (personal providers of its members
included); a global one from anywhere. Updates omitting `config.template_id`
keep the link; `detach_template` unlinks (values kept), `reset_template` drops
the overrides. Deleting a template unlinks its providers. Admin-set
installation Pricing rows still win over template prices.

Three guards keep links correct. `config.template_version` (the template's
`updated_at`) is stamped on every sync; a save echoing an older revision is
refused with 409 (`ErrProviderTemplateChanged`), because a form opened before
a template update would otherwise turn every stale value into an override.
Writers that omit it (agents) skip the check, and `ReconcileProviderTemplate`
still treats a value resent unchanged from the stored row as following the
template. Price, limit and capability entries for models the provider no
longer serves are pruned with their override keys, so a removed model never
leaves a config the provider validators refuse. Template writes run those
validators too. The provider built-ins now hot-reload through
`reloadWorkspaceProvider`; they used `reloadProvider`, which put another
workspace's provider into the Default gateway registry under the same key.
Built-ins:
`provider_template_list/get/create/update/delete`,
`provider_create_from_template`; `provider_update` takes
`detach_template`/`reset_template`. Regressions:
`TestProviderTemplateLinkPropagation`, `TestProviderTemplateOverridesAndMerge`,
`TestApplyProviderTemplateRawKeepsOtherFields`,
`TestReconcileProviderTemplateKeepsOnlyChanges`,
`TestMergeProviderTemplatePrunesRemovedModels`.

### Personal tokens reach their owner's providers

The gateway registry (`s.providers`) holds only Default-workspace providers by
bare key. A **personal** API token (`owner_user_id` set) additionally resolves
its owner as a live workspace principal (`gatewayTokenPrincipal`,
`internal/server/gateway-token-providers.go`): `/gateway/v1/models` (and
`/model/info`) list the owner's workspace catalog — personal providers as
`provider:<id>/<model>`, plus the token workspace's own providers — and
`resolveModel` falls back to `ResolveWorkspaceProviderRoute` for a key the
registry lacks. Previously such a token saw none of them, although Chats
offered them to the same account. Token allowlists, model grants, disabled
state and personal grants still apply; shared workspace tokens (no owner) keep
the registry-only behaviour. Regression: `TestGatewayPersonalTokenReachesOwnerProviders`.

### Provider governance: budgets and virtual providers

Migration 77. Settings page `/virtual-providers` ("Provider governance"),
feature key `provider_setup`, admission `providers.read` / `.write`.

**Budgets** (`provider_budget_policies`, one per real provider or virtual
provider) carry a period total, a default per-user allowance and the optional
`enforce_unpriced` switch ("Require model pricing"). When on, a model without
pricing is refused with `provider_pricing_required`; when off it is admitted
and settles at zero cost. Migration 86 made it opt-in (column default and UI
default `false`) because unpriced models — System 1 decision services report no
price at all — were blocked by default; policies saved earlier keep their
stored value.
Overrides per user are `custom`, `unlimited` or `blocked`; absence inherits the
default, and `unlimited` exempts only the user allowance, never the total. The
user is the authenticated principal (Chats, Sessions, execution) or the owner of
a personal API token, so an account's usage and all of its personal tokens share
one allowance — minting another token does not reset it. Shared workspace tokens
are charged to the provider total only; the request `user` / `metadata` fields
are never an identity.

Enforcement is `budgetedProvider` (`internal/server/provider-budget-runtime.go`),
applied wherever a route resolves: gateway chat/responses/embeddings/media/
passthrough, Chats, and `getExecutionProviderInfo` (Sessions, org delegation,
consultation, workflow nodes). Check order is real provider → virtual provider →
user → the existing API-token limit. Each call reserves its priced estimate
atomically under row locks (`ReserveProviderBudget`), so concurrent calls cannot
overshoot, then settles the actual cost. Streams without reported usage settle
the input estimate; passthrough settles from the adapter's proxy observation.
Reservations older than one hour are released by the next reservation, so a
crash cannot consume a budget permanently. Budget refusals are fallback-eligible
(`shouldFallback`), so an `at_fallbacks` chain or routing profile moves on;
without one the gateway answers 429 `provider_budget_exceeded` /
`provider_user_budget_exceeded`, 403 `provider_user_blocked` or 409
`provider_pricing_required`.

**Virtual providers** are *not* routing: each alias names exactly one
`provider/model` in the owning workspace and never substitutes another. They
reference only non-personal providers of their own workspace, and their key may
not collide with a physical provider key there. A grant
(`virtual_provider_grants`) exposes model aliases matching `model_patterns` to
another workspace, which uses them as `<key>/<alias>` without ever seeing the
underlying credentials. With `allow_user_overrides`, the recipient's
`providers.write` holders may set overrides for **their own active members
only**, capped by `max_user_limit_cents` (a positive ceiling also forbids
`unlimited`); the policy itself stays owner-only. Recipient override management
is enforced in the store but has no UI yet. Regression:
`internal/store/postgres/provider-governance_test.go`,
`internal/server/provider-governance_test.go`.

### Conditional model prices

Migration 142 (`model_pricing.rules`, `source_rules`). A price row can carry
rules (`pricing.Rule`, `pricing/rules.go`) that replace all four base prices for
a whole request: `input_tokens_over` (long context) and/or `days` / `utc` /
`except_dates` (peak hours). The first match wins. `estimateUsageCost` takes the
request's start time (`callStartedAt(latency)` where only the latency is known)
and `Usage.PricedInputTokens`, which includes cache tokens but not history
compaction (`RequestInputTokens`, set by `agentloop.addUsage`). The AT catalog
ships the rules (`pricing/README.md`), sync stores and compares them, and the
Pricing page and `model_pricing_set` edit them. `pricingVendor` recognises
DeepSeek, xAI and OpenCode Go (`opencode.ai` with a `go` path segment) by API
host, since they run on a compatible adapter; scheduled prices never match
another host, and neither do OpenCode Go's (`pricing/import_opencode_go.py`). Budget reservations apply the rules;
`least_cost` routing and `/gateway/v1/model/info` use base prices only. Provider-declared prices (below) have no rules. Tests:
`pricing/rules_test.go`, `internal/server/pricing-rules_test.go`,
`TestModelPricingRules`, `_ui/tests/pricing-rules.test.mjs`.

### Provider-declared model prices

Whoever manages a provider can price its models in the provider editor
(*Model pricing*), stored as `config.model_pricing.<model>` =
`{input, output, cache_read?, cache_write?}` in USD per 1M tokens (plain JSON
in the existing config, no migration; the keys must be the provider's chat or
embedding models). This is what lets an account price a **personal** provider:
the installation Pricing table is administrator-only and keyed by provider key.

`modelPricingFor` (`cost_helpers.go`) appends these prices after the
installation table, so the order is: installation row for the provider+model,
then the provider's own price, then an installation-wide (`""`) row. An
administrator therefore always overrides a self-declared price, which matters
because a shared personal provider's price is what other members' allowances are
charged at. All-zero means free; an empty row means unpriced. Lookup is
`ProviderModelPrices` (store, no principal — prices are not credentials):
personal providers by `provider:<id>`, bare keys in the caller's workspace with
fallback to Default, where a selected-workspace provider shadows Default's even
when it declares no prices. The workspace comes from the token, execution or
principal (`pricingWorkspaceID`).

`budgetedProvider` prices under `pricingKey` — the personal reference for a
personal provider. It previously used the bare key, so a personal provider
named like an installation provider reserved budget at that provider's price.
Cost events, Chats cost, budgets and `/gateway/v1/model/info` all use the same
lookup. Regressions: `internal/server/provider-pricing_test.go`,
`internal/store/postgres/provider-prices_test.go`,
`_ui/tests/model-pricing.test.mjs`.

### System 1 decision services

A decision model (Laya, TypeSafe Jev) answers typed questions about a state —
`choice` (a criteria key), `score` (an ordinal level), `noul` (probability the
statement holds) — in one forward pass with calibrated probabilities, and never
generates text. AT does not run one: it attaches a service that runs elsewhere
(a GPU box, a sidecar, the hosted Jev API) as a provider of type `systemone`
with a base URL and optional bearer key. Both implementations share the
`POST /v1/systemone` protocol, so one adapter (`internal/service/llm/systemone`)
covers them and any future compatible service.

The capability is `service.DecisionProvider` (`types-decision.go`), wrapped by
`budgetedProvider` and the scoped `executionProvider` like every other media
interface, so provider budgets, workspace admission and execution policy apply
unchanged. Request/answer payloads stay `map[string]any` on purpose: the
question vocabulary and per-answer fields belong to the upstream protocol, and
forwarding them means a new upstream field reaches callers without a code
change. AT validates only what every consumer relies on (non-empty state, 1–64
questions, known type, criteria on `choice`). Model `auto` (the default) omits
`model` upstream so the service routes; hook arguments are never forwarded.
Error mapping: 422/413 → 400 (`invalid_question` / `request_too_large`), 429/503
→ `RateLimitError` with Retry-After (laya-serve's busy signal), upstream 401/403
→ 502 `upstream_auth_failed` (the caller authenticated to AT fine), unreachable →
502 so fallback and cooldown treat it as an outage.

Three consumers:

- `POST /gateway/v1/decisions` — gateway auth, token model access, usage and a
  `decisions` trace observation. Decision models are **not** advertised by
  `/gateway/v1/models`, which would put them in chat pickers where they can only
  fail.
- Workflow node `decision` (`nodes/decision.go`, non-host capability): `state`
  in, `decided` / `escalate` out. Any answer the upstream flags
  `low_confidence` or whose `answer_confidence` (falling back to `confidence`)
  is below `min_confidence` selects `escalate`; an answer reporting no
  confidence is never escalated by the threshold. Both ports carry
  `{answers, model, low_confidence, state, usage, routing}`, read downstream
  with pointers such as `/answers/department/choice`.
- Built-in tool `decide` (non-host, "Other" family): lets an agent classify with
  one cheap call instead of a reasoning turn.

Shipped Laya checkpoints are weak zero-shot on domain decisions and
over-confident until temperature-fitted; the UI says so, and thresholds must be
fit on the operator's own labelled data.

**OpenAI Decisions API.** An `openai` provider with an API key also
implements `DecisionProvider` (`internal/service/llm/openai/decisions.go`):
`POST <api root>/decisions` with `gpt-6-luna` (also used when the model is
empty, `auto` or the provider's chat default). The keyed AT question map is
translated to OpenAI's named array (`noul` → `predicate`, choice `criteria`
object → `choices`, score `criteria` list → `levels`; native
`predicate`/`choices`/`levels` pass through) and every question needs
`instructions`. String state is `input`; object/array state becomes an
`input_json` user part. System 1 controls (`max_len`, `lang`, …) are dropped;
other options (`prompt_cache_key`, …) are forwarded. Answers are re-keyed by
`name` (position as fallback); predicates gain `noul`, refusals
`low_confidence: true`; the original array stays in `answers_list`. Usage
splits cached and cache-write tokens out of `input_tokens`. ChatGPT/Copilot
auth (`CodexProvider`) does not implement it. Regressions:
`internal/service/llm/openai/decisions_test.go`. Others:
`internal/service/llm/systemone/systemone_test.go`,
`internal/server/gateway-decisions_test.go`,
`internal/server/builtin-tools-decide_test.go`,
`internal/service/workflow/nodes/decision_test.go`.

### Passthrough metering

`ProxyRequest` enforces auth, token spend limits, provider-disabled fail-closed,
token model access and the provider allowlist — but it used to record nothing.
`checkTokenLimits` gates on the accumulated `cost_events` sum that passthrough
never wrote to, so passthrough spend was invisible to budgets and to Traces, and
every adapter's `Proxy` took its rate-limiter slot with weight `0`, contributing
nothing to input-TPM.

It now records a cost event and an observation (`source: gateway_passthrough`,
its own conversation family) on success and failure alike. Usage carries an
explicit `usage_source`: `parsed`, `stream_parsed`, or `unavailable` when the
body is binary, unrecognised, or over the 256 KB inspection bound. **Token counts
are never estimated** — an estimate in the column real counts use would corrupt
budgets and the Usage dashboard — so an unreadable response records a zero-token
row rather than nothing, which is what made the gap invisible. Recording an empty
row is opt-in via `recordUsage(..., recordEmpty: true)`; the OpenAI-shape
endpoints keep the nothing-to-record shortcut, where a successful response always
reports usage. The estimate is used only for the limiter weight
(`common.ProxyInputWeight`), which is a self-imposed throttle and the one place
an approximation is the intended semantic. Observation happens through
`service.ContextWithProxyObserver`, which rides the context rather than the
`Proxy` signature that seven adapters implement and the gateway asserts
structurally; the response is never buffered.

**Upgrade note**: previously-uncounted passthrough spend now accumulates, so a
token close to its `SpendLimitCents` may begin failing. That is the defect being
fixed, but it is behaviour-visible.

### Provider cooldown

Upstream rate-limit headers were captured into `LLMResponse.Header`, forwarded to
the client, and never read, so a provider that had just reported an empty bucket
was still first in line on the next request. `internal/server/provider-availability.go`
parses the Anthropic (`anthropic-ratelimit-*-remaining`/`-reset`), OpenAI-family
(`x-ratelimit-remaining-*`/`-reset-*`) and `Retry-After` conventions into a
per-provider deadline. A typed 429/529 or a zero-remaining bucket enters
cooldown; a successful call reporting headroom clears it; a malformed header is
ignored rather than guessed at. Deadlines are clamped to `[1s, 15m]` because they
are upstream-controlled strings.

Chain resolution **stable-partitions** cooled targets to the back and never drops
them, so a single cooled target — or an all-cooled chain — is still attempted.
That is the fail-open property: a stale cooldown costs one wasted attempt,
whereas removal would turn bad cache state into a hard 503. State is in-memory
and per replica, deliberately not shared: a database write on the request path
for information that expires in seconds, and that each replica re-learns from its
own next 429, is a permanent cost for a benefit that evaporates. Health reports
`cooling` distinctly from `disabled`. `providerCooldownDisabled` is the in-code
rollback switch.

### Provider circuit breaker

Cooldown ignores 5xx by design (a 500 says nothing about quota), so a provider
that was *down* stayed first in every chain and each request paid a failed
attempt. `providerBreaker` (`provider-availability.go`) counts consecutive
outage-class failures (`isProviderOutage`: upstream 5xx/408 and untyped
transport errors; never caller cancellation/deadline, budgets, 4xx, disabled or
unsupported) fed by `noteProviderError`. At 5 it opens for 30s, doubling per
trip up to 5m; failures while open are ignored, the first request after the
window is the probe, a failed probe reopens immediately, and any success
(`noteProviderResponse` / `noteProviderSuccess`) closes it and forgets the
streak. `partitionCooledTargets` moves open targets back exactly like cooled
ones (stable, never removed, fail-open). In-memory, per replica;
`providerBreakerDisabled` is the rollback switch. Regression:
`TestProviderBreaker`, `TestCircuitBreakerDefersFailingProviderAndReportsDecision`.

### Inbound shapes and the translation matrix

`buildProviderMessages` has always branched on provider family; there is no
OpenAI "pivot" to reuse. `[]OpenAIMessage` is an *inbound DTO*, and
`service.ContentBlock` is modelled on Anthropic's block shape (`Source` is
commented "Anthropic format"). Anthropic inbound therefore translates directly
per target rather than round-tripping through the OpenAI DTO, which would be a
lossy detour back to where the input started:

| | OpenAI-family target | Anthropic-family target |
|---|---|---|
| **OpenAI inbound** | `wire.TranslateOpenAIMessages` | `wire.TranslateOpenAIToAnthropic` |
| **Anthropic inbound** | `wire.TranslateAnthropicToOpenAI` | `wire.TranslateAnthropicMessages` (near-identity) |

The branch is evaluated per fallback attempt from the original request, so a
chain spanning provider families never derives one attempt from another's form.
This is attractive at two inbound shapes and bad at three (3×3 = 9 cells), which
is the usual argument for a pivot; Gemini and Ollama inbound are explicit
non-goals, and if a third is ever added the right pivot is `ContentBlock`, not
the OpenAI DTO.

**`ContentBlock.Content` is `any`** (string or `[]ContentBlock`), not a string.
A tool result may carry an image — a browser tool's screenshot is the ordinary
case — and the string field discarded every non-text part regardless of route.
Use `ContentText()` where a flat string is correct (token estimation,
OpenAI-shape output, Gemini `functionResponse`, Codex `function_call_output`) and
`ContentBlocks()` where the provider can carry structure (Anthropic native block
arrays, Bedrock Converse image/document tool-result blocks). The JSON tag is
unchanged and a string marshals identically, so persisted history stays readable
and no migration is needed. Regression: `internal/service/content-block_test.go`
asserts the string wire form byte-for-byte.

### Streaming fallback and the commitment boundary

Streaming used to take `chain[0]` and return, on the stated grounds that SSE
headers had already been flushed. That is not true where the decision is made:
`w.Header().Set` only populates the header map, and the upstream stream is opened
before any `Write`/`Flush`, so an open failure leaves the response completely
unwritten. Since every coding CLI streams, `at_fallbacks` was effectively dead
even for clients that could set it.

`handleStreamingChat` now returns `(committed bool, err error)`. `committed` is
set at exactly one place — immediately before the first chunk is written — so the
invariant "committed implies bytes may have reached the client" cannot drift. The
caller loops the chain on `shouldFallback(err)` while uncommitted, clearing the
headers a failed attempt staged (`clearStreamHeaders`), and renders a real status
code if every target fails. A mid-stream failure after commitment is reported on
the open stream and never advances. `handleStreamingResponses` got the same
treatment, which required emitting `response.created` lazily instead of before
the upstream open — the event carries no upstream information, so deferring it
costs nothing and is what makes the failure recoverable.


## Cron schedules: manual runs and run log

Migration 98. The settings page `/crons` is labelled **Cron schedules** and has
two tabs: *Schedules* (list with a ▶ **Run now** button per row) and *Runs*
(history per schedule, expandable log, polled every 10s while a run is live).

`POST /api/v1/triggers/{id}/run` → `Scheduler.RunNow` re-reads the trigger under
its **bound execution identity** and fires it exactly like a tick (same
authority checks, Telegram notifications, run history) in the background. No
binding answers 409 ("set Run as first"). Scheduled ticks and manual runs share
`Scheduler.fire`.

Approving the Run as account is one step wherever it comes up. The Crons,
Webhooks, Bots and MCP Servers create forms bind the signed-in account by
default (*Run as my account*, `RunAsSelf.svelte` + `bindToSelf`; a new enabled
bot is then started). Run now turns the 409 into an *Approve and run* dialog.
`trigger_create`, `bot_create`, `mcp_server_create` and an unbound `bot_start`
return `binding_required: {kind, subject_id}` (`withBindingRequired`), which
Chats and Sessions render as an approval card (`BindingApproval.svelte`,
`helper/binding-approval.ts`; approving a bot also starts it). Every path saves
through the existing `POST …/execution-binding` with the person's own session,
so an agent can request approval but never grant it. Regressions:
`TestTriggerCreateResultRequestsBinding`, `_ui/tests/binding-approval.test.mjs`.

Every firing writes a `cron_runs` row (`source` schedule|manual, `triggered_by`)
plus `cron_run_logs` entries (`system`/`milestone`/`report`/`error`, ≤200 per
run, ≤200 runs per trigger; deleted with the trigger/workspace). Writes are bound
to the execution provenance's workspace (`service.CronRunStorer`); reads follow
trigger visibility (`GET /triggers/{id}/runs`, `GET /cron-runs/{id}`). Workflow
runs close when the engine returns and link `workflow_run_id`; organization runs
link the created task and stay `running` until the task finishes
(done→completed, blocked, cancelled, failed). The open run rides the context
(`workflow.ContextWithCronRun`) into the launcher.

Agents write to the log with the non-host built-in **`run_log`**
(`message`, optional final `status` completed|partial|failed, feature
`cron_triggers`). The run is resolved from the context or the task tree root,
never from arguments. A `status` stores `reported_status`/`reported_summary`,
shown next to — never instead of — the system status, because it is the
agent's claim. `telegram_notify` milestones are mirrored into the same log, so
a schedule without a Telegram chat still records them. Regression:
`internal/store/postgres/cron-runs_test.go`.

## Webhook servers (dedicated webhook ports)

Migration 92. A **webhook server** (`service.WebhookServer`, Webhooks → Servers)
is an extra listener, e.g. `:5050`, whose whole surface is `GET /healthz` plus
the webhooks bound to it — no UI, `/api`, `/auth` or `/gateway`
(`internal/server/webhook-listeners.go`). Servers are installation
administration (store checks `PlatformAdmin`); `all_workspaces` or
`webhook_server_workspaces` decides whose webhooks may be published on it.
Members list only servers open to their workspace, without TLS material, CIDRs
or other workspaces. Narrowing the audience deletes the excluded workspaces'
routes in the same transaction. TLS key and other settings live in an
encrypted `config` blob that rotates with the installation key; ports below
1024 and the main port are refused. Feature key `webhook_servers` (child of
`automation`); toggling it reloads listeners via `afterFeatureChange`.

A trigger's `webhook_routes` (`trigger_webhook_routes`) bind it to any number
of servers, each with an optional custom path (unique per server; empty means
"by alias or ID"). `hide_from_main` makes `/webhooks/{id}` answer 404 and
requires at least one route. On trigger update, nil `webhook_routes` /
`signature` preserve the stored values, so older clients cannot erase them.
`config.methods` selects accepted methods on servers (default POST).

Both entry points resolve routing metadata without a principal
(`ResolveMainWebhookRoute` / `ResolveWebhookRoute`, the gateway-MCP pattern)
and share `serveWebhook`: body bound → optional HMAC signature (`github`,
`stripe` with 5-minute tolerance, or custom `hmac_sha256`; secret encrypted in
`triggers.webhook_secret`, write-only `***`) → token check, where a token from
another workspace is now refused → the trigger's execution binding → the
trigger re-read under that identity. Note the main route previously failed
with 500 before reaching the binding because `GetTrigger` had no principal.
Triggers need an execution identity to run, now bindable from the webhook
editor (`GET/POST/DELETE /api/v1/triggers/{id}/execution-binding`).

Every request reaching a trigger is logged to `webhook_deliveries` (latest
100 per trigger, `GET /api/v1/triggers/{id}/deliveries`). Listeners are per
replica like the main port; a bind failure is reported as status `error` and
never stops the process (`POST /api/v1/webhook-servers/reload` retries). The
CIDR allowlist and per-client rate limit use the trusted-proxy client address.
Regressions: `internal/store/postgres/webhook-servers_test.go`,
`internal/server/webhook-servers_test.go` (binds a real port),
`_ui/tests/webhook-servers.test.mjs`.

## Runtime configuration

### Empty collections and independent page loading

Collection reads return 200 even when empty. `service.ListResult.MarshalJSON`
normalizes nil `data` to `[]`; `ListMeta` always includes total/offset/limit,
including zero. `httpResponseJSON` additionally normalizes nil bare slices and
slice-valued `items`/`data` map envelopes on 200 responses. It does not rewrite
optional records, nested configuration, byte payloads or custom marshalers.
Individual missing/foreign resources and unknown endpoints remain 404; store
failures remain errors. An existing agent without a configured budget returns
200/null from `/agents/{id}/budget`, after checking the parent agent exists.
Feature-disabled routes retain 404 and now include `code: feature_disabled` and
`feature`, so callers can distinguish admission from an empty result.

`_ui/src/lib/helper/page-load.svelte.ts` commits independent page resources as
they arrive, retains prior data on failure, reports per-section issues and skips
requests for known-disabled features. `LoadIssues.svelte` renders persistent
availability messages and retry. Use DataTable's `error`/`onretry` props for a
failed primary list, rather than presenting "No items" after a failed request.
Agent, Bot, Marketplace, Connection, Schedule, Webhook, Usage, Task and Token
surfaces use this pattern. The labels API intentionally returns a bare array;
`api/labels.ts` adapts it to the frontend's ListResult interface.
Regressions: `collection-contract_test.go`, `list-result_test.go`,
`_ui/tests/page-load.test.mjs`.

### Feature catalog

Settings → Features is a two-level tree of ~38 keys. The catalog
(`internal/server/features-catalog.go`) is hardcoded; `feature_settings` stores
only overrides, so a missing row means *enabled* and a fresh installation has no
rows.

The seven original coarse keys (`provider_setup`, `chat_workbench`, `agents`,
`automation`, `files`, `connections_integrations`, `organization_workflows`) were
kept as **parents** rather than renamed when the catalog was split. A child is
only reachable when its whole ancestor chain is enabled
(`featureEnabledIn`), so an installation that had disabled `chat_workbench` keeps
Playground, Sessions, Bots and transcription off without a data migration, and
turning the parent back on restores each child to its own stored switch. The
converse does not hold: disabling every child leaves the parent enabled, because
a parent also owns surfaces its children do not. The API reports both `enabled`
(own switch) and `effective` (after the chain), plus `blocked_by`.

Resolution goes through a whole-catalog snapshot cached for 10s
(`internal/server/features-gate.go`), not a per-key `SELECT`: a child walks its
ancestors, so the previous per-key read turned one admission decision into
several round-trips. Writes on the replica invalidate immediately and also reset
the longer-lived `llmAudit` cache, which a toggle previously left stale for up to
30s. A refresh that fails serves the last snapshot rather than failing every
gated request.

Route → feature matching is on **path segments**, not prefixes
(`featureKeyForRoute`): `/agents/{id}/runs` belongs to `agent_heartbeats` while
`/agents` belongs to `agents`, and a prefix rule for `/runs` would also claim a
future `/runs-export`. Each route names the most specific owner; the ancestor
walk supplies the rest. Runtime routes (`registerRuntimeRoutes`) are wrapped
individually because they sit outside `apiGroup` — the `files` routing entry
existed but nothing enforced it. `/gateway/v1/*` is never feature-gated.

Behaviour worth knowing:

- `webhook_triggers` / `cron_triggers` gate **execution**, not management. The
  Webhooks and Schedules pages stay editable (they map to `workflow_builder`)
  while their triggers do not fire; disabling `cron_triggers` stops the scheduler
  immediately and schedules resume on re-enable.
- `llm_audit` is now a child of `llm_traces` and controls **body capture only**;
  `/api/v1/llm-calls` is gated by `llm_traces`. Previously `llm_audit` gated both,
  so turning off body capture also 404'd the Traces API while the UI kept showing
  the page.
- `builtin_tools` is a real master switch: `dispatchBuiltinTool` checks it for
  every tool, including the ones no specific feature owns (`todo_*`,
  `batch_execute`, user preferences), which would otherwise stay usable.
- `builtin_other` independently gates all built-ins outside Shell, Script and
  HTTP. Resource features remain additional dependencies: Files may be enabled
  while its tools are off. Discovery and dispatch use `builtinToolFeatureKeys`;
  runtime revalidation and per-iteration tool lists also respect disabling.
  The configuration-only `include_disabled=true` option on the built-in catalog
  supplies family/group and `disabled_by` metadata for Chat/Agent pickers; those
  entries must never be sent as runnable tools. `BuiltinToolPicker.svelte` groups
  individual selections and preserves unavailable saved choices with an explicit
  explanation. Gateway + chat presets leave Other off; agent platform and full
  include it. Missing overrides preserve existing installations' behavior.
- `provider_setup` deliberately leaves `GET /api/v1/providers` open; model
  pickers across the UI need the list when management is closed.
- `guides` is presented as **Documentation** and owns the whole `/docs` surface —
  the API reference, the built-in guides, the user-authored guide library and the
  `guide_*` tools. It used to gate only `/api/v1/guides`, while the page and its
  sidebar link were exempt, so disabling it left a reachable page whose guide
  list answered 404 and raised a load-error toast. The route now sits in
  `routeFeatures`, `routes.ts` wraps it in `guarded()` and the sidebar's bottom
  nav filters the link, the same as any other page. Its key stays `guides`:
  `feature_settings` is keyed by name and a missing row means *enabled*, so
  renaming would have silently re-enabled the surface wherever it was off. Every
  preset enables it — a gateway-only installation is the one that most needs the
  API reference to configure a client.
- `workspace_management` is presented as **Workspaces** and is the only feature
  that changes *admission* rather than just hiding a surface. Disabling it gates
  creating/renaming/archiving/deleting a workspace, membership, invitations and
  `POST /auth/invitations/accept`, and additionally pins every request to
  `service.DefaultWorkspaceID`: `workspaceAuthentication` refuses an
  `X-AT-Workspace-ID` naming any other workspace, and `ListWorkspacesAPI`
  returns only the default one so the switcher cannot offer an entry that would
  then 403. Selection is **refused, not rewritten** — silently substituting the
  default would serve one workspace's data under another's identity. The
  Default workspace's members stay manageable (`/workspaces/legacy-default/members*`
  is ungated, and Settings → Workspace shows only that section), because
  single-workspace mode still needs someone to give people roles there.
  Nothing is
  deleted: the other workspaces' records are untouched and reappear the moment
  it is re-enabled. `GET /api/v1/workspaces`, `GET /api/v1/workspaces/{id}`,
  `/auth/workspaces/*` and the `provider-grants` / `execution-policy`
  sub-resources stay open, because the application resolves its workspace
  through them and those two sub-resources configure other features. Execution
  identities (`execution_service_bindings` for bots and gateway MCP) resolve
  outside this middleware and are deliberately unaffected, so a bot bound to a
  non-default workspace keeps running. `/settings/workspace` is **not** in
  `routeFeatures`: it is the join-a-workspace and sign-in-preference escape
  hatch, so the page stays reachable and hides its own sections instead.
  Regression: `TestWorkspaceManagementDisabledPinsDefault`.
- Nothing gates `/api/v1/features`, `/api/v1/info`, `/auth/*` or the Settings
  shell, so any combination is reversible from the Features page. The one
  exception is `/auth/invitations/*`, which belongs to `workspace_management`.
- `GET /api/v1/features` is a **shared platform route**
  (`sharedPlatformRoutes`), so every signed-in account may read the catalog. It
  had no `BusinessRoutePolicy`, which meant `requireWorkspacePlatform(true)` —
  installation administrator only. Because `isFeatureEnabled` reports *enabled*
  until the catalog arrives, a non-administrator's 403 left the store unloaded
  and every disabled feature visible and linked, for exactly the accounts that
  cannot change it. The response is installation configuration, not workspace
  data, and it is already the answer to "which pages does this deployment have"
  that the sidebar has to know. Writes (`PUT /features`, `PUT /features/{key}`,
  the presets) keep the default admission. Regressions:
  `TestFeatureCatalogReadIsShared`, plus the feature cases in
  `TestSharedPlatformRoutesAdmitNonAdministrators`.

Bulk writes exist because the catalog is fine-grained: `PUT /api/v1/features`
takes `{"features": {"<key>": bool}}` and `POST /api/v1/features/presets/{preset}`
applies a named target state (`minimal`, `gateway_traced`, `gateway_chat`,
`agent_platform`, `full`). A preset writes an explicit row for **every** key —
enabled for the listed ones plus their ancestors, disabled for the rest — so
applying one is deterministic rather than a diff against whatever was there.
Both answer with the whole refreshed catalog, because a parent toggle changes
what every descendant resolves to. Long-running subsystems (cron scheduler, bot
adapters) are resynchronised once per write from the *effective* state, not from
"which key was written", so a parent toggle and a child toggle converge.

Adding a feature: a constant in `internal/service/types-feature.go`, an entry in
`featureDefinitions` (parents before children, same group as the parent — asserted
by `TestFeatureCatalogIntegrity`), a segment arm in `featureKeyForRoute`, the TS
constant in `_ui/src/lib/api/features.ts`, and a route entry in
`_ui/src/lib/helper/feature-routes.ts`. No migration: the table is key-agnostic.

The UI keeps **one** route → feature map (`feature-routes.ts`), read by the
sidebar, the router guards and both settings indexes. They previously held
separate copies that drifted — the Traces link stayed visible while its API
answered 404, and Settings offered pages whose guard bounced straight back to
Home. `isFeatureEnabled` reads the *effective* flag and returns `true` until the
catalog loads, so a slow or failed request never hides the application.
Regression: `internal/server/features_test.go`.

### Password login lockout

Native password login locks an account after five consecutive incorrect passwords
for 15 minutes. Successful password verification resets the counter; expiry starts
a fresh budget. Blocked attempts never extend the deadline. Counters and deadlines
live in the existing `auth_security.data` record and verification runs under the
account row lock, so restarts and concurrent replicas cannot reset or overrun it.
Existing source/account admission limits and process-wide hashing slots still apply.
The lock covers password sign-in; existing sessions and passkey/SSO flows retain
their own admission controls.

The installation-admin Users list exposes only active `password_locked_until`
metadata. **Unlock sign-in** calls POST `/auth/users/{id}/unlock-login`, clears the
password counter/deadline and logs the actor and target. It does not enable disabled
accounts or revoke sessions. No migration is required: absent JSON fields default
to zero. Regression coverage: `TestPasswordLoginLockoutPostgres`.

Migration 51 adds `auth_login_events` and persistent `auth_users.last_login_at` /
`last_login_ip`. Password failures, lock/blocked attempts, completed sign-ins,
administrator unlocks and session revocations are recorded with the resolved
client IP (see *Client address behind a reverse proxy*), bounded client
User-Agent and actor ID for administrator actions. Users displays
last sign-in and an expandable **Sign-in history** (latest 50 events, retained for
90 days by the bounded auth janitor); **Sign out all sessions** uses the existing
session-version revocation. GET `/auth/users/{id}/login-events` is installation-
admin-only. Audit storage failures are logged explicitly; last successful
sign-in metadata survives event retention. History begins at deployment.

### Sign-in hardening (required 2FA, step-up, email notices)

Migration 143. `AuthSettings.MFARequired` (`mfa_required`, default false) makes
every account enrol an authenticator. Enforcement is `Auth.AdmitMFA`
(`nativeauth/mfa-policy.go`), called by `Auth.Require` and
`workspaceAuthentication`; **any new session check must call it**. Only
`mfaSetupRoute` paths stay open, and `/auth/me`, `/auth/session`, login and
refresh carry `claims.mfa_setup_required`, which makes the app render
`MFASetup.svelte`. API tokens and service bindings are not affected. Turning it
on needs an encryption key and the administrator's own authenticator; turning it
off needs a `settings.mfa` proof.

A passkey sign-in skips the authenticator code: AT enforces user verification,
so the assertion is already two factors. `passkeyFinish` records the verified
result in `nativePasskeyVerifiedContextKey`, which `finishPrimaryLogin` and
`createCompletedSession` check; nothing else may set it. Password and external
sign-ins still ask, and `mfa_required` still makes passkey users enrol.
Regression: `TestSecurityPasskeyRecentAuthPostgres`.

Step-up (`/auth/reauth/*`): with an authenticator, password and passkey
verification answer `mfa_required` and finish at `POST /auth/reauth/mfa`.
`totp.*` purposes skip that, because their requests carry a code themselves.
`current_password` requests are refused for such accounts
(`verifyCurrentPassword`). Every password check shares the five-failure lockout
(`attemptPassword`). Resetting another password needs a `user.password` proof
and creating an administrator a `user.admin` proof. TOTP secrets need
`store.encryption_key`; without one enrolment answers 409 and `/auth/totp/status`
reports `available: false`.

`SourceLimiter` (`login-limit.go`) limits sign-in per client address (IPv6 per
/64), in memory per replica. New passwords are refused when they are in the
embedded common-password list or derived from the username
(`password-policy.go`); sign-in never applies this.

**Email.** Notices use `internal/service/mailer` (see *Email servers* below).
Settings live encrypted in `mail_settings` (`/api/v1/settings/mail`, `/test`;
UI Settings → Email); masked secrets are never reused for another server. The
queue is in memory and best effort. Notices (`nativeauth/notifications.go`) go to
`auth_users.notify_email`, confirmed with an emailed code, else to the verified
address of a linked identity. A new browser is recognised by a random `_device`
cookie whose hash is in `auth_known_devices` (dropped after 365 unused days).
Regressions: `nativeauth/hardening_test.go`, `totp_test.go`,
`mailer/mailer_test.go`, `postgres/mail_test.go`.

### Installation accounts (Users)

`/settings/users` is the installation-admin account directory. Three properties
of it are load-bearing:

**New OAuth accounts take the provider's username.** Just-in-time provisioning
(`auth-external.go:CompleteAuthExternalIdentity`) seeds `auth_users.username`
from the normalized `ClaimUsername` value (`preferred_username` first). A unique
constraint conflict adds an eight-character random suffix and retries, never
adopts the conflicting account; absent names fall back to
`external-<lowercased ULID>`. Subsequent sign-ins refresh link metadata but keep
the account username stable. Existing accounts retain their names. Migration 59
adds `auth_users.externally_provisioned`, backfills the previously counted
`external-%` rows, and moves the 1000-account JIT ceiling to that durable marker,
so renaming or removing an identity link cannot bypass the ceiling.
`ListAuthUserIdentities` still
joins `auth_identity_links` for the page and the row is labelled from the link
(`authUserLabel` in `_ui/src/lib/api/auth.ts`) in decreasing order of what a
person recognises: the username the provider reports, then a verified email,
then any email, then the upstream subject. The stored username is unchanged and
still shown as secondary metadata: it is the unique key the account signs in
with, and rewriting it would collide in the one `username` column both local and
external accounts share.

Migration 56 adds `auth_identity_links.username`, filled from the token at every
sign-in by `service.ClaimUsername` — `preferred_username` first, then `nickname`
/ `name`, then ada's already-resolved `Identity.Name`. It is **display metadata,
never an identity**: the link stays keyed on provider ID plus subject, the value
is refreshed on each login (so an upstream rename follows), and a provider that
reassigns a handle therefore renames a row and grants nothing. The value is
normalized rather than refused — whitespace collapsed, control characters
dropped, truncated at 128 runes on a rune boundary, because a provider chooses
this string and an odd one must not be able to fail a sign-in or store an
invalid UTF-8 tail. Absent columns read as `''`, so nothing changes for accounts
that predate it until their next sign-in.

Migration 85 adds `auth_identity_links.display_name`, the person's full name
(`service.ClaimDisplayName`: OIDC `name`, else `given_name` + `family_name`; no
handle fallback). Same rules as `username`: normalized, refreshed at every
sign-in, searchable, never an identity. Existing links fill in on next sign-in.

The built-in `whoami` tool reports the account a run executes as (ID, username,
name, verified email, workspace, role, linked identities). It takes no
arguments and reads only the bound execution identity and the stored account,
so a conversation cannot make it describe someone else. Under a bot/MCP service
binding it reports the run-as account and marks `service`. Regression:
`TestWhoamiReportsBoundAccount`, `TestExternalPostgresDisplayName`.

The Users detail panel lays its identity block out on a
`grid-cols-[5.5rem_minmax(0,1fr)]`, not a flex row with a fixed-width term. The
term used to be the provider's raw ULID in a `w-20 shrink-0` box with no
wrapping, so it overflowed its own column and ran over the value beside it —
two opaque IDs rendered on top of each other. Grid columns cannot overlap and
`minmax(0,1fr)` is what lets the value wrap instead of widening the track. Each
link is now its own labelled sub-block titled with the provider's configured
label (from the public `/auth/login-providers` list, which reports enabled
providers only, so a link left by a disabled one falls back to its raw ID), and
every value under it is named rather than implied.

**Search is a store predicate, not a filter over the page.** `AuthUserQuery`
matches the account ID, the local username, and the identity link's email and
provider-reported username, with LIKE metacharacters escaped so a pasted address
is matched literally. The provider's username is searchable because it is often
the only name a provider that releases no email ever reports. The list
handler's query allowlist accepts `q` alongside `limit`/`after` and still 400s
on anything else. Without it an SSO installation is unnavigable: the only way to
find one of a thousand `external-…` rows is to page 50 at a time.

**Deletion is a real delete, and narrower than disable.** `DELETE
/auth/users/{id}` → `DeleteAuthUser` refuses the caller's own account and the
last active administrator, takes the same `auth_bootstrap` lock as
`InvalidateAuthUser` so two administrators cannot remove each other
concurrently, and maps the deferred `auth_settings_primary_guard` trigger's
23514 at COMMIT to a 409 — deleting the last external administrator while local
sign-in is off is refused by the database, not by the handler. Most references
cascade; `authUserDeletionTables` sweeps the ones that do not (workspace
membership and the permission/deny rows keyed on it, invitations the account
issued, execution service bindings, recovery events, mobile requests, Playground
history). Media entries in `storage_objects` are deliberately left: their rows
only point at backend blobs that the account-deletion transaction cannot delete,
so removing them would strand the blobs instead of freeing them. Disable remains
the reversible option and is what the UI still offers first.

`GET /auth/users/{id}` returns the same row plus its identities and *all* its
workspace memberships, revoked ones included — "revoked" is the answer to "why
does this account see nothing", and claim admission never restores one, so
hiding it would hide the explanation. The page renders it in an expandable row
together with recovery and sign-in history. Regressions:
`TestNativeAuthUserSearchDirectoryAndDeletion` (store),
`TestNativeAuthUserDetailAndDeletion` and the search cases in
`TestNativeAuthUserListing` (handlers).

### Navigation for an account with no workspace

A signed-in account that is a member of no workspace resolves nothing: every
workspace-scoped API answers 403, Documentation's guide API included. The shell
used to replace *every* route except `/settings/account` with the waiting
screen, so the Settings link was visible and unclickable, Documentation was
offered and dead, and Home looked like it did nothing because it rendered the
screen the user was already looking at.

`routeAllowed` (`_ui/src/lib/helper/navigation.ts`) now answers the admission
question first: with no membership and no platform role, only `/`, `/settings`,
`/settings/account` and `/settings/workspace` are allowed. That one predicate
drives the sidebar, the settings indexes and the shell, so the three cannot
disagree. `/` stays allowed deliberately — it is where the shell explains the
situation, names the account ID to hand to a workspace owner, and offers the
invitation form; a hidden Home would remove the explanation rather than the
confusion. `settingsLayout` is now just `settingsArea && routeAllowed(...)`,
which is what makes Settings open instead of being intercepted.

Two related trims: the Documentation link is filtered on `routeAllowed` as well
as its feature, and `settingsLinkVisible` shows `/settings/workspace` while `workspace_management`
is off only to accounts that can manage Default's members (`members.manage` or
installation administrator); for everyone else it would hold one preference
that cannot vary. The route itself stays unguarded — it is still the join-a-workspace escape hatch when the
feature comes back. `/` renders the dashboard for everyone now; it previously
rendered Workspace settings for non-administrators, which meant Home and a
settings page were the same screen while that page was being hidden elsewhere.

### Capability routes vs administration surfaces

`navigation.ts` classifies every page twice over: `capabilityRoutes` names the
workspace capability that admits it, and `platformRoutes` marks it installation
administration. No API reports which of the two a route is, so the lists are
hardcoded — and that is exactly what drifts.

The rule is mechanical: a route belongs in `capabilityRoutes` **only** when its
API is capability-admitted, meaning it has an entry in
`workspaceBusinessPolicies()` (or in `workspaceRoutePolicies` /
`registerRuntimeRoutes`, which admit on capabilities from outside `apiGroup`).
Everything else registered on `apiGroup` falls through to
`requireWorkspacePlatform(true)` and is administrator-only. Eleven routes
claimed a capability their API never reads — Sessions, Skills,
Marketplaces, Integrations, Variables, Node configurations, Webhooks, Schedules,
Connections, MCP servers and MCP sets — so a member was shown the
link, opened the page, and every request it made answered 403. The capability
the UI named had no bearing on the decision, which made the map look like an
authorization model rather than the presentation registry it is.

The Playground, Usage and Traces moved out of that set by scoping their APIs.
The Playground rides `models.use` (rank 2): its history and media objects are
owner-scoped in the handlers, so the capability only gates entry, and the
playground chat endpoint resolves a **workspace member's** provider through
`workspaceProviderInfo` (workspace catalog, model grants, disabled state)
rather than the global gateway registry — an installation administrator keeps
the registry, which is what the endpoint always served. Usage and Traces ride
`usage.read` / `traces.read`, which the role ladder now hands out at **admin
rank** (they were installation-only surfaces, and trace bodies carry full
prompts), so a member reaches them only through a bundle. Row scoping follows:
`GetUsageSummary/Grouped/TimeSeries` and `ListAgentBudgets` bound a scoped
non-platform principal to their workspace while the installation administrator
keeps the installation-wide dashboard; `GetLLMCall`, `ListLLMCallTraces` and
`ListLLMCallConversations` bound any scoped principal to their workspace,
matching what `ListLLMCalls` already derived from `businessReadScope`, so one
Traces page cannot mix scopes. Below workspace admin rank, every Usage and
Traces read is additionally limited to the caller's own rows (`user_id`;
unattributed rows hidden), even when a bundle grants `usage.read` /
`traces.read` (`AccessPrincipal.AnalyticsOwnOnly`, `analyticsUserScope`);
workspace admins/owners and platform administrators see the whole workspace.
Regression: `TestWorkspacePostgresAnalyticsScope`
and `TestWorkspaceAnalyticsCapabilityRank`
(`internal/store/postgres/analytics-scope_test.go`).

Because `<img src>` cannot send `X-AT-Workspace-ID`, the workspace query
selector that `fileServeUrl` pins for `/api/v1/files/serve` also applies to
workspace-and-owner-scoped `GET /api/v1/media/{id}` (`nativeBlobReadPath`;
`mediaImageURL` takes the selected workspace as its second argument). Migration
70 originally added `media_objects.workspace_id`; migration 78 moves those rows
into the generic `storage_objects` catalog under namespace `media`, preserving
IDs and chat-share references. Historically ambiguous objects were backfilled
to Default and known chat-share workspaces were preserved. New backend
keys are `<workspace>/<owner>/<ulid>.<ext>`, so both the database lookup and
object namespace are partitioned. Durable backend configuration lives at
`/storage/settings*` and remains installation administration; media object
routes keep their separate workspace and owner scoping.

Google Cloud Storage is the third backend (`backend: gcs`,
`internal/service/blob/gcs.go`), modelled on turna's filemanager GCS backend
but over the JSON API with no SDK. Settings: bucket, prefix, an optional
service-account / authorized_user key (`gcs.credentials_json`, write-only like
the S3 secret: redacted on read, `""` keeps it, `clear_gcs_credentials: true`
removes it) and an optional emulator `endpoint`. Without a key the server's
Application Default Credentials are used (`gcp.TokenSource`, cached per key);
an endpoint without a key sends no credentials. `MediaSettings.ObjectPrefix()`
is the one place the S3/GCS prefix is applied to keys. Test connection lists
one object, so `storage.objects.list` suffices. Empty folders are `<folder>/`
objects, compatible with turna and the cloud consoles. Regression: `TestGCSStoreRoundTrip`,
`TestGCSStorageCredentialsAreWriteOnly`.

S3-compatible media storage defaults a blank SigV4 region to `us-east-1`, which
is MinIO's default region. The UI selects path-style addressing for a fresh S3
configuration because MinIO and most local gateways require it. A MinIO server
configured with a custom region still needs that exact value; an arbitrary
region is part of the signature and normally produces HTTP 400.

`/studio` and `/files` stay capability-gated because their data plane is
`/api/v1/files/*`, which `registerRuntimeRoutes` admits on `files.read`; only
Studio's one-click setup reaches administration APIs.

Files has a **Chat media** tab (`?view=media`, shown while `playground` is
enabled). Media keys (`<workspace>/<owner>/<ulid>.<ext>`) live outside the
Files tree (`workspaces/<ws>/files/`), so the tab lists the catalog instead of
browsing a folder: `GET /api/v1/media?before=&limit=` (`models.use`, ≤200,
newest first by ULID, `next_before` cursor) returns only the caller's own
objects in the selected workspace, the same scope as `GET /media/{id}`.
Regression: `TestMediaListHTTPContract`.

Sessions later moved out the same way — see *Per-user chat sessions and agent
tiers* below.

### Per-user chat sessions and agent tiers

Sessions → New can target an agent or an organization. An organization chat
stores `config.organization_chat` and `organization_id`, resolves the active head
on each turn, and uses a conversational copy of its prompt with only three scoped
tools: `organization_start_task`, `organization_task_status`, and
`organization_task_feedback`. The original production agent/config is unchanged;
requesting actual work launches its normal organization pipeline. Ordinary chat
does not create a task or expose production tools. The selected work is persisted
in `config.active_task_id`, not `task_id`, so discussion never overwrites a
production result or acquires task-linked delegation tools. Feedback records a
comment; it does not silently restart production. New work requires explicit
`new_task=true` once the previous job is terminal. The task link is shown in the
session header after a turn completes.

`CreateOrganizationChatTask` locks the session row and atomically creates the
task, execution provenance and active-task link, so concurrent requests across
replicas select the same job. Browser updates cannot retarget an organization
chat or forge its active task. Organization membership, head availability,
workspace execution authority and feature admission are checked again at use.
No migration: the mode and link use existing session JSONB. Regressions:
`internal/server/organization-chat_test.go`,
`internal/store/postgres/organization-chat_test.go`.

Chat sessions (`/sessions`, `/api/v1/chat/sessions*`) are **per-account**.
Migration 58 adds `chat_sessions.owner_user_id`; the HTTP handlers stamp it
from the authenticated principal on create (never from the request body) and
every read/write goes through `chatSessionForRequest`
(`internal/server/chat-sessions.go`): a scoped principal reaches only sessions
it owns in its selected workspace, a platform administrator additionally
reaches **ownerless** rows (bot/platform sessions and pre-existing data, whose
`owner_user_id` is `''`), and foreign sessions answer 404 exactly like unknown
ones so ownership cannot be probed (Playground precedent). `ListChatSessions`
applies the same rule as a SQL predicate. Bot adapters keep using the shared
store methods under execution identities — enforcement deliberately lives in
the handlers plus the list predicate, not in `GetChatSession`, because the
agentic loop and the Telegram/Discord paths load sessions the browser never
owns. Route admission moved from installation-administrator to
`agents.read` (look) / `agents.execute` (create, send, confirm, delete) in
`workspaceBusinessPolicies`, so `/sessions` now sits in `capabilityRoutes`.
Answering a pending tool confirmation is ownership-checked too.

Agents come in **three tiers**, decided at creation by the `scope` request
field (`workspace` | `personal` | `global`, no tier conversion afterwards):

- **workspace** (`owner_user_id = ''`) — unchanged: shared inside its
  workspace, writable by anyone with `agents.write`.
- **personal** (`owner_user_id = <account>`) — visible and resolvable only for
  its owner (platform administrators also see them); only the owner or an
  administrator may update/delete. The owner is always the authenticated
  account, never a client-supplied ID.
- **global** — a Default-workspace agent carrying
  `config.shared_with_all_workspaces` (the provider sharing pattern, so no
  extra column). Readable/usable from every workspace via the visibility
  union in `agentVisibilityScope` (`internal/store/postgres/agents.go`);
  writable only by a platform administrator in the Default workspace
  (`agentOwnershipWriteGuard`, re-checked against the *stored* row under a
  row lock in `lockAgentForWrite`). Personal ⊕ global is enforced. A global
  agent should reference a shared provider, or execution fails resolving the
  provider key in the caller's workspace.

Agent management follows the personal-resource publication model used by Skills
and MCP Sets. Anyone with `agents.read` may create, import, update and delete
their own personal agents; workspace-owned creation/updates/deletes still require
`agents.write`. `POST /api/v1/agents/{id}/publish` also requires `agents.write`
and creates an independent workspace-owned copy rather than transferring or
mutating the personal source. Publication revalidates provider, skill, MCP set,
workflow and connection references in workspace scope, so an unshared personal
dependency cannot be exposed through a workspace agent. The Agents UI defaults
new/imported agents to Personal and offers **Copy to workspace** to the owner
when their effective access includes `agents.write`. No migration is required.

`GetAgent` uses the same visibility scope, which is what lets the chat loop
run a personal or global agent; `service.DeriveAgentScope` reports the tier on
every read (`scope` field). Deleting an account sweeps its personal agents and
chat sessions (`authUserDeletionTables`; messages cascade on the session FK).
Regression: `TestAgentOwnershipTiersPostgres`,
`TestChatSessionOwnerScopePostgres`
(`internal/store/postgres/agent-ownership_test.go`),
`TestChatSessionForRequestOwnership`
(`internal/server/chat-session-ownership_test.go`).

### The Playground as an agent workbench

Playground transcripts were already per-account (`playground_conversations.owner_user_id`,
owner resolved from the authenticated subject, foreign rows answer 404). Three
things were not, and they are what made the surface unusable for anyone but an
installation administrator:

**Its tool plane was administration-only.** `/chats` is admitted at
`models.use`, but every endpoint its browser-side loop dispatches through had no
`BusinessRoutePolicy` and fell through to `requireWorkspacePlatform(true)`, so a
member got chat and no tools. They now ride the same entry capability
(`models.use` for built-ins and documentation skills, `mcp.read`/`mcp.use` for MCP sets),
with the read-only catalogs they need to offer a choice — `GET /skills`,
`GET /mcp/sets`, `GET /connections` — opened at the capability the store already
enforces on those tables. `ListConnections` blanks credentials without
`credentials.manage`, so the list carries no secret. Skills and Connections
management remains installation administration. MCP Sets are workspace
configuration: `mcp.read` opens the page/list/export, `mcp.write` admits CRUD,
import and template installation, and `mcp.use` governs Chat discovery and tool
calls. A writer receives the current full set configuration so saving cannot
erase redacted upstreams; read-only callers still need `credentials.manage` to
see credential-bearing fields. Upstream inspection is an `mcp.use` execution
action and revalidates the workspace execution policy before loading the
unredacted runtime config. Host binaries and stdio lifecycle remain installation
administration.

**Runtime calls bind an execution identity.** `CallMCPSetToolAPI` binds the
caller's runtime principal the way `dispatchBuiltinTool` does, and the set is
additionally gated by `mcp.use` against its own record. What a caller may
actually run is therefore decided by the workspace execution policy
(tool/inline_tool class, trusted-host for host tools, `platform.files` for the
legacy host-path file tools) rather than by route configuration. Admission says
"may use the workbench"; the policy says "may run this".

**Settings lived only on the conversation.** `GET/PUT /api/v1/chats/defaults`
stores a per-account preset in the existing `user_preferences` table (no
migration) and seeds a *new* conversation only — an opened conversation keeps
its own persisted config, because applying a preset over it would rewrite saved
history. The owner is the authenticated subject; the installation-wide
`/user-preferences` endpoints, which take a `user_id` from the caller, stay
administration.

**Named presets** (`GET/PUT /api/v1/chats/presets`, `models.use`) are the same
payload under a name, so the server shares one struct — `playgroundDefaults` is
an *alias* of `service.ChatWorkbenchSetup`, which `service.ChatPreset` embeds.
A preset is a default with a name; if the two wire shapes could drift, a setup
saved through one surface would come back incomplete through the other. They
live in `user_preferences` under `playground_presets` (no migration; the
historical `playground_` prefix is kept because the table is keyed by name and
renaming would orphan written rows).

Unlike the singleton default, a preset is applied **deliberately, to the
conversation already open** — switching setups mid-session is the reason for
having more than one — and it writes the conversation's own `config`, so a
reload keeps it. The transcript is never touched. PUT replaces the whole list
rather than patching one entry (the local-MCP registry shape): add, rename,
overwrite and delete are one call, at the cost of last-writer-wins between two
tabs, which for a personal picker beats a version column on a preference row.
Identity is server-assigned — a submitted `id` matching nothing stored becomes
a new entry with a minted one, so a client cannot claim an id it observed
elsewhere or backdate `created_at`. Names are unique case-insensitively: the
list is a picker, and two entries a reader cannot tell apart are a defect.

**Start preset** (`GET/PUT /api/v1/chats/start-preset`, `models.use`,
`user_preferences` key `playground_start_preset`) decides which setup a NEW
chat starts with: `last` (default — the preset applied most recently, kept in
`last_preset_id`), `default` (the account setup, which always asks before
shell commands) or `preset` with `preset_id`. Picking Build or Plan once must
not have to be repeated in every new chat. A start preset applies whole,
**including its shell approval mode** (the owner chose this deliberately; the
composer shows `allow all` in red), while the account default still never
carries a mode. Ids naming a deleted preset fall back to the account setup;
an opened conversation keeps its own config.

Migration 65 adds `workspace_chat_presets` for the shared half of the same
picker (`/api/v1/chats/workspace-presets`). Every member admitted to Chats may
list and apply workspace presets or publish a new one; `owner_user_id` is stamped
from the authenticated principal, and only that immutable creator may update or
delete the row. Applying somebody else's preset prepares a separately named
personal copy in the editor rather than pointing Overwrite at their row; the
reader may instead choose Workspace and publish that derived setup under a new
workspace-unique, case-insensitive name. Personal presets remain in
`user_preferences` unchanged and the toolbar groups both sources.

The toolbar switcher is controlled by a **derived** id: once
any selection diverges from the applied preset it reports "No preset" rather
than a stale name, and selecting "No preset" is a state, not an action — it
clears the claim, never the reader's selections. The applied id itself is kept
(`modifiedPreset`), so a changed preset shows as `Name*` with **Save changes**
(overwrite it under its own name and scope, whatever the name box says),
**Save as new…** and **Discard**; clicking the changed preset again asks before
reloading it, because that would drop the edits. Presets also carry the shell
approval mode (`developer_mode`) — see Developer Spaces below. A preset naming an unavailable
model drops that reference and says so, because silently rewriting the model
pair would be worse than a toast. `frontend_tools` is the one selection where
nil and `[]` differ (shipped defaults vs. explicitly none), so normalization
preserves an empty non-nil list. Regressions:
`internal/server/chat-presets_test.go`, the preset cases in
`_ui/tests/playground.test.mjs`.

**The workbench is a dialog.** The setup used to be two collapsible strips
under the toolbar — system prompt and tools — each capped inside the chat
column at `max-h-80`, so together they took a third of the page while still
scrolling their own contents: the setup was cramped and the transcript was
too. They are one modal now (`showWorkbench`), because they answer one
question — what this conversation runs with. The top-aligned panel grows down
within the viewport; its body scrolls only after reaching the available height.
The system prompt leads it, followed by a dedicated Skills tab and the remaining
tool catalogues; the discovered-tool summary and **Clear my selections**
sit in a footer outside the scrolling body, since that summary is the answer to
"did that work?" and the reader who has scrolled to the bottom of the
catalogues is exactly who needs it. The toolbar keeps only the model select and
the preset switcher — the two controls worth one click — and its Workbench
button carries a dot when a system prompt is set, because the prompt is
otherwise no longer visible from the page. Escape, the backdrop and **Done**
all close it, and the panel is focused on open since Escape is handled there.

**Transcript timestamps.** `playground_messages.created_at` always existed and
the browser discarded it; worse, `persistPending()` ran only *after* the
completion, and the store stamps one `clock_timestamp()` per append, so a
question and its answer were recorded as having happened at the same instant —
the moment the answer finished. `sendMessage` now persists the user message
**before** running the completion, which costs one same-origin request per turn
and buys a server-authoritative send time plus a question that survives a turn
that never finishes. `MessageMeta.created_at` is set optimistically from the
browser clock and replaced by the stored value the moment the append returns,
so a reload shows the same stamp as the live transcript. An assistant entry is
stamped when its response *finishes* (including a turn that goes on to call
tools, and including an interrupted response that kept partial text); it stays
`''` while streaming, because showing a start time under a growing answer would
date it minutes early. `formatMessageTime` (`_ui/src/lib/helper/format.ts`)
renders the clock time alone for today and prefixes the date once the entry is
older — a bare `09:14` on a conversation resumed days later is actively
misleading — and returns `''` rather than a placeholder when there is nothing
to show.

Chats is an agent-independent workbench: its model, editable system prompt,
skills, MCP sets, built-in tools and browser tools are selected directly and
stored with the conversation/preset. Agents remain the reusable execution unit
for Sessions, bots and automation; Chats does not read or write `agent_id`.
Tool discovery waits for catalogs and discards stale results. Regression:
`_ui/tests/chat-workbench.test.mjs`.

**Step budget** (`ChatWorkbenchSetup.MaxIterations`, `max_iterations`;
workbench → Assistant tools → *Max tool steps per answer*). It is part of the
setup, so it is saved in the conversation config, presets and account
defaults. `0` (an empty field) means `service.ChatDefaultMaxIterations` (60).
Entering `0` in the field stores `-1` (`ChatUnlimitedMaxIterations`): no step
limit, for set-ups meant to run overnight; the turn ends when the model
answers or on Stop (background runs have no time limit). Subagents of
an unlimited turn still get the 240 ceiling (`ChatSubagentMaxIterations`).
Values above
`ChatMaxIterationsCeiling` (240, the loopgov ceiling) are refused on save and
clamped at use. The browser loop snapshots the value per turn, background runs
read it from the stored config, and the workflow builder's chat panel uses the
account default. Regressions: `TestChatMaxIterations`, the `max_iterations`
case in `_ui/tests/chat-workbench.test.mjs`.

**Artifacts (canvas).** Three browser Chat tools (`artifact_create`,
`artifact_update`, `artifact_read`; `helper/chat-artifacts.ts`) let a model
write a document beside the conversation: `html`, `svg`, `mermaid`,
`markdown` or `code`. They have no storage: every version is a tool call or
a canvas edit in the transcript, rebuilt by `collectArtifacts`, so reloads,
forks, shares and imports keep them. The executor and the rebuild share
`applyArtifactCall`; failed and unanswered calls change nothing. Updates take
a full replacement or `edits` (`old_text` must match exactly once, applied in
order; ≤512 KiB). `ArtifactPanel.svelte` previews in iframes without
`allow-same-origin` (HTML runs scripts but cannot reach the app's origin; SVG
gets an empty sandbox), shows versions, copies and downloads. A reader's edit
is held in `pendingArtifactEdits` and prepended to the next user message as an
`<at-artifact-edit id="…">` block (`artifactEditPreamble`), which is how the
model learns of it; the transcript shows it as an "edited" label. Editing is
disabled while a turn runs. Background runs offer them too:
`chat-run-artifacts.go` ports `applyArtifactCall` / `collectArtifacts`
(results byte-identical; keep the two in step), rebuilds the state from the
stored transcript (canvas edits included) and the page opens an artifact as
its row arrives. Regressions: `_ui/tests/chat-artifacts.test.mjs`,
`TestChatBackgroundRunArtifacts`, `TestChatArtifactStateMatchesThePage`.

**Edit, retry and branches** (migration 127). Retry and editing a sent user
message no longer delete the tail: `DELETE …/messages?from_sequence=N&archive=true`
(`ArchivePlaygroundMessages`) moves it into `playground_branches` /
`playground_branch_messages`. The active path stays linear in
`playground_messages`, so model requests, shares, forks, compaction and
background runs are unchanged. Archiving also re-parents branches that
started inside the tail (`parent_branch_id`), so a subtree travels with its
tail. `GET …/branches` lists those hanging off the active path;
`POST …/branches/{branch}/activate` archives the current tail at the branch
point and restores the branch with its original IDs and sequences (refused
with 409 unless the transcript ends right before it). The message at a branch
point shows `‹ k/n ›` (`helper/chat-branches.ts`, ordered by first-write time
at second precision). Clear (no `archive`) also deletes branches at or after
the cut. Writes take the conversation lock and refuse during a background
run. ≤500 branches per conversation; older ones are dropped. Regressions:
`internal/store/postgres/playground-branches_test.go`,
`_ui/tests/chat-branches.test.mjs`.

**Conversation search.** `GET /api/v1/chats/conversations?q=` filters the
owner's conversations by title (case-insensitive `ILIKE`, LIKE metacharacters
literal, ≤200 bytes) with the same `before` cursor paging, so the sidebar finds
conversations that were never paged in. The page keeps search results beside
the browsing list (which keeps its pages and cursor), shows already loaded
matches at once and debounces the request by 250ms; stale responses are
dropped by a generation counter. Regression: `TestPlaygroundConversationSearch`,
the search case in `_ui/tests/playground.test.mjs`.

**Past chats as a tool.** `chat_history_search` / `chat_history_read`
(non-host, "Other" family, feature `playground`;
`builtin-tools-chat-history.go`) search the run account's own saved Chats
messages (user and assistant text, every word, case-insensitive, LIKE
metacharacters literal, newest first, current conversation excluded via the
session ID) and read a window of one conversation. Only the active path is
searched. Runs whose answers other people see are refused: service bindings
(bots, schedules, MCP servers), the agent gateway and channel runs.
Regression: `internal/server/builtin-tools-chat-history_test.go`.

**Slash commands and compaction.** Typing `/` on an empty composer lists
commands (↑↓ select, Enter run, Tab fill, Esc close); `/name args` on Enter
runs one, and an unknown name is sent as ordinary text so a message that only
starts with a slash is never swallowed. Built-ins (`/compact [focus]`, `/new`,
`/clear`, `/model`, `/preset`, `/effort`, `/tools`, `/share`, `/commands`) are
reserved names. Custom commands are prompt templates (`$ARGUMENTS`, `$1`..`$9`,
quotes group words; without a placeholder the arguments are appended) and may
pin a `provider/model` for that one message. They expand in the browser into an
ordinary user message, so a command grants nothing a typed message could not.
Personal commands live in `user_preferences` under `playground_commands`
(`GET`/`PUT /api/v1/chats/commands`, whole-list replace, server-assigned IDs);
workspace commands are rows in `workspace_chat_commands` (migration 94,
`/api/v1/chats/workspace-commands`), listed and run by every Chats member and
changed only by their creator — the preset model. All are `models.use`.

`/btw <question>` asks the selected model a side question with the context
it currently sees (same request building as a turn, tools off) and shows the
answer in a dialog; nothing is stored or sent with later messages, and it can
run beside a turn (`askSideQuestion`; not offered for local providers).

`/compact` asks the current model (tools off) to summarise what the model
currently sees, stores the answer as an assistant message with
`data.compaction: true`, and every later model call starts at the latest such
message (`buildRequestMessages`). Nothing is deleted: earlier rows stay on
screen, in storage, in shares and in forks. When older history is unloaded,
the server's `at_history_before` prefix expansion also starts at the latest
summary, and the browser omits the prefix entirely once a summary is loaded.
Compaction is manual; there is no automatic threshold. Regressions:
`internal/server/chat-commands_test.go`, `_ui/tests/chat-commands.test.mjs`,
the compaction cases in `_ui/tests/chat-runtime.test.mjs`.

**Conversation cost.** On the browser Chats endpoint only, the streamed usage
chunk carries `usage.at_cost_cents`, priced from installation model pricing by
the same `estimateGatewayUsageCost` that writes `cost_events`; it is absent for
an unpriced model, and gateway clients never receive the field
(`chatsStreamUsage`). The page stores each call's usage on its assistant row
(`data.at_usage: {prompt, completion, cost_cents?}`) so the session sidebar's
running cost survives reloads; calls without a price are counted as
"unpriced" rather than as zero. The total covers the loaded messages.
The sidebar's Context heading shows the latest prompt's share of the selected
model's context window (`context_windows` on `/api/v1/info`, from the
provider's `model_limits`); models without a configured limit show nothing.
Regression: `TestChatsStreamUsageCarriesCost`.

**Prompt cache warming** (OpenCode's `warming`; workbench → Chat tools →
*Keep the prompt cache warm while I am idle*, stored as `config.warm_cache`,
off by default, never carried by presets or account defaults). After a turn
finishes, `createCacheWarmer` (`_ui/src/lib/helper/cache-warmer.ts`) sends a
warm request every 4 minutes without a real request, for up to 30 minutes
after the last one; warm requests do not extend the window and real activity
resets it. A warm request is the turn's prefix (system prompt, tools with
`tool_choice: none`, saved transcript by reference) plus a one-line prompt and
`max_tokens: 1`; nothing is stored, and it is billed and traced like any
request (`x-at-trace-name: chats cache warming`). It runs only for a saved
conversation on a server model, while idle, not in a background run, and
while the tab is visible. Regression: `_ui/tests/cache-warmer.test.mjs`.

**Background runs.** A conversation can opt in (workbench → Chat tools →
*Keep running when I leave this page*, stored as `config.background`, off by
default, never carried by presets or account defaults). The page then saves
the question and calls `POST /api/v1/chats/conversations/{id}/run`
(`chat-background-runs.go`), which answers the **saved** transcript on the
server through the replay transport (`replayChatRun` kind), so closing the tab
detaches without cancelling. The run reads model, prompt and setup from the
stored conversation, resolves providers like `/chats/completions`, loads
history from the latest compaction summary (any number of rows), and offers
MCP sets, built-ins, agent-bound skills, a server-side `todo_write`/
`todo_read` and `question`; local MCP, local providers and extensions do not
exist there and the workbench names what is lost. Each step is appended as it
happens (SSE `message` events carry the stored row), with usage, traces
(source `chats`) and cost events like the browser loop. Interrupted calls
earlier in the history are answered in the request; trailing ones in storage.

`question` does not block a server goroutine: the run executes the step's
other calls, leaves the question as the transcript's unanswered call, emits
`question` and ends with `done` + `waiting: true`, releasing its receipt. The
page rebuilds the prompt from the transcript (`pendingStoredQuestion`), so it
survives reloads, other devices and restarts; answering appends the tool
result (`{"answer": …}`, the browser loop's shape) and starts the next run. A
new message instead closes it as "did not answer" — server and page alike.

Migration 103 adds a per-conversation receipt
(`playground_conversations.active_run_*`, `PlaygroundRunStorer`). Acquisition
is under the conversation row lock and refuses a live receipt; runs renew
every 15s and a receipt older than 60s is stale and may be taken over. While
live, browser appends/truncate/delete answer 409 and only the owning run ID
(`ContextWithPlaygroundRun`) may append, so a superseded run is fenced out.
`GET .../run` reports the receipt and local replay ID; `DELETE .../run`
(optionally `?run_id=`, so a late Stop cannot hit the next run) sets
`cancel_requested`, which the owner sees within 5s on any replica (a local
stream is cancelled at once). Transient database errors do not stop a run;
only a lost receipt or a requested cancellation does. The model is re-admitted
before every call (`chatProviderInfo`), like a browser completion. At most four
runs per account and workspace may be live on a replica. A run's replay that
reaches 8 MiB ends with a `truncated` event instead of cancelling the run; the
page then follows the receipt and reloads saved rows. Replay is replica-local
like Sessions; a page that lands on another replica polls the receipt and
reloads when it clears.
Feature key `chat_background_runs` (sibling of `playground`). Regressions:
`internal/server/chat-background-runs_test.go`,
`internal/store/postgres/playground-runs_test.go`,
`_ui/tests/chat-background.test.mjs`.

**Shared durable-run runtime.** Chats background runs use
`internal/server/agent-runs.go` — `runEventStream` (SSE writer and
keep-alive), `holdRunReceipt` (renewal, optional cancellation polling,
idempotent release before the terminal event) and the scoped replay helpers
(`activeReplayStream`, `cancelReplayStreams`, `replayRunStream`) — and the UI
client `_ui/src/lib/helper/run-events.ts` (`followRunStream`,
`consumeRunEvents`). A surface keeps its own records, admission and stale
policy; Chats takes over a stale receipt after 60s because its writes are
fenced by run ID. Add a new durable surface by supplying a `runReceipt` and a
`replayKind`, not by copying a loop. Regressions: `internal/server/agent-runs_test.go`,
`_ui/tests/run-events.test.mjs`.

A background run has no time limit (`replayStreamCeiling` is 0 for
`replayChatRun`; a browser completion keeps 30 minutes): it may be meant to
work through the night, and ends when the model answers, on Stop, at the step
budget (unless 0 = unlimited), on lost ownership or at shutdown. A server
shutdown (deploy) is reported as such rather than as a Stop.

Runs survive a restart (`internal/server/chat-run-resume.go`, migration 134).
Every background run records `resume_run_id` (its execution provenance run
ID) on the conversation when it starts and clears it when it ends on its own
(answer, waiting question/approval, Stop, error), so a run cut short by a
deploy, restart or crash — even a killed process — leaves the request behind.
At startup `resumeInterruptedChatRuns` takes the requests (one UPDATE …
FROM … RETURNING with SKIP LOCKED, so one replica each; older than 24 h are
dropped), loads the provenance, requires its session to be still valid
(`ResolveWorkspaceAccess` with the session ID: a logged-out or expired
session does not resume), installs the auth runtime
(`Settings.WithRuntimeContext`) and identity, and starts the run with
`trigger: "resume"` as that person; admission runs again from scratch. The
resumed run appends `chatRunResumeNote` and continues from the saved
transcript. A tool call still open when the restart hit (typically the very
command that ran the deploy) is closed with `chatRunRestartInterruptedResult`
— a resumed run never takes it for a question waiting for the person, since a
run that stops to wait ends normally and leaves no resume request (this was
the bug that made the deploying chat go silent after the swap). The old
process usually still holds the conversation's run receipt when the new one
takes the request: `into` cancels the context and returns, the store closes,
and the cancelled run never gets to release it. Starting the resumed run then
was refused as busy, yet logged as "resumed" — the request was already taken,
so the run was silently lost (seen on the server after 2a3d7b5's own deploy).
Now `Server.Start` waits up to `chatRunShutdownWait` for run handlers
(`liveChatRunCount`) to save and release before returning, and each resume
waits (`waitResumableRun`, up to `chatRunResumeWait`) until the receipt is
released or stale; a receipt that keeps renewing belongs to a run alive on
another replica and is left alone. A page
left open re-attaches to it (`followResumedRun`). Regressions:
`TestChatBackgroundRunResumesAfterRestart`, `TestChatBackgroundRunResumesMidToolCall`,
`TestChatBackgroundRunResumeWaitsForReceipt`, `TestChatBackgroundRunStopIsNotResumed`,
`TestPlaygroundRunResume`.

Messages written while a background run works are queued on the server
(`chat_queued_messages`, migration 133, `POST/GET/DELETE
/chats/conversations/{id}/queue`, `internal/server/chat-queued.go`). The run
claims them (`ClaimChatQueuedMessages`, exactly once) at start, before every
model call and before ending, so a message written while the model was
finishing continues the same run. One that arrives after the run's last look
(or with no run) makes the server start a run with `trigger: "queued"`
(`resumeChatForQueued` after every run that was not stopped, and on every
queue POST) as the person, admitted again; the page may be closed. Stop and
shutdown leave the queue waiting. The page shows the server queue
("queued on the server") and can take a message back until a run took it.
Messages with attachments still wait in the page. Limit: 50 per conversation.
When the page loses the event stream (network, proxy, reconnect budget)
while the receipt is still live, it keeps the run shown as running and polls
saved steps (`runStillLive`, `waitForRunToEnd`) instead of looking stopped.
Regressions: `TestChatBackgroundRunCeiling`, `TestChatBackgroundRunServerShutdown`,
`TestChatBackgroundRunQueuedMessages`, `TestChatQueuedMessages`.

**Parallel tool calls.** Neighbouring independent calls of one model step run
at the same time, at most 8 (`helper/chat-tool-batch.ts` in the page,
`chat-tool-batch.go` in background runs, shared vectors in
`internal/server/testdata/chat-tool-batches.json`; change both together).
Classes never mix, so a read cannot overtake an earlier write: reads (listed
built-ins, `*_list`/`*_get`, GET `http_request`, read-only `dev_*`, MCP tools
whose server sets `annotations.readOnlyHint`), `dev_bash` with distinct
`session` names (without one, commands share a terminal and run in order), and
subagents/skills. Calls waiting for the reader run alone, as does everything
else. Results are stored in call order; Stop keeps finished ones.
`readOnlyHint` is untrusted and only schedules. An empty answer is asked again
once per turn. `/export [md|json]` downloads the whole chat
(`helper/chat-export.ts`, loads older pages). *Clear my selections* restores
`initialWorkbenchSetup`, not an empty tool list. dev_bash runs with
non-interactive defaults (`developerShellQuiet`). Regressions:
`chat-tool-batch_test.go`, `_ui/tests/chat-tool-batch.test.mjs`,
`_ui/tests/chat-export.test.mjs`.

**Goals.** `/goal <text>` stores `config.goal` (`{text, status, note}`; per
conversation, never in presets) and sends the text. While it is `active` every
turn gets the goal in its system prompt and the `goal_update` tool, and an
answer that leaves it open is followed by a `<goal-reminder>` user message
instead of ending the turn. It ends on `complete` / `blocked`; it pauses on
Stop, after 3 reminders without a tool call, or at the step budget (500 when
the chat sets none). Mirrored in `helper/chat-goal.ts` and `chat-goal.go`;
with background runs on it goes on with the page closed and after restarts.

**Long conversations.** The page saves after every tool step, in batches of
≤900 KB (`TRANSCRIPT_BATCH_BYTES`, below usual proxy limits). A message over
800 KB is shortened rather than refused, since a refusal blocks every later
one. A failed save is retried automatically (never while an answer is being
written) and leaving the page asks first. Payload size is counted without HTML
escaping and NUL characters are dropped (JSONB refuses them). Compaction
follows the model's context, never the number of messages: when less than
15% (at least 16k tokens) of the window in the provider's `model_limits` is free
(`helper/chat-context.ts`,
`chat-context.go`; last reported usage plus an estimate of what was added),
or, when the window is unknown, once the provider refuses the request. The
pending request is kept word for word after the summary. It works like
OpenCode's (`helper/chat-compaction.ts`, `chat-compaction.go`, shared vectors
`testdata/chat-compaction.json`, prompts `chat-compaction-prompts.json`): a
structured summary that updates the previous one, plus the newest ≤15k tokens
as text, stored as one `<conversation-checkpoint>` row (role assistant, sent as
user). The request reuses the conversation's prefix and tools for the prompt
cache; when it does not fit, a transcript is shortened oldest first. A reply
without the template's headings gets one reminder, then fails. One request loads at
most 64 MiB of saved text (server memory). The unloaded prefix is read from
the latest summary on. Attachments
follow OpenCode (`chat-media-budget.go`): when images pass 25 MiB (base64),
audio/video pass 4 items or everything passes 48 MiB, the oldest are replaced
by a note down to 15 MiB / 2 / 24 MiB at once, so the prompt cache survives
until the next cut; the newest is always kept. A provider refusing the count
or the request size gets fewer attachments (≤4 retries, remembered per
conversation and model on the replica) before compaction is tried. Regressions: `chat-goal_test.go`,
`chat-long-history_test.go`, `playground-prefix_test.go`,
`_ui/tests/chat-persistence.test.mjs`, `_ui/tests/chat-runtime.test.mjs`.

**Agent-bound skills in Chats.** A selected skill with `context: fork` is not
pasted into the prompt: Chats exposes the same `load_skill` (`skill_name`,
`task`, `context`, `run_mode`) and `agent_run_status` tools as the Sessions
loop, so a skill behaves identically wherever it is selected. They call
`POST /api/v1/chats/skill-runs` and long-poll
`GET /api/v1/chats/skill-runs/{id}?wait=` (≤25s per request, so no proxy
idle limit is hit), reusing the Sessions subagent runner and its
`skills.use` / `agents.run` checks. The browser tracks each turn's background
runs; if the model answers without collecting them, the loop waits, appends
their results and asks again, so a started run always reports back.

**Run artifacts.** Each Chats skill run gets its own directory
(`<execution root>/chat-runs/<ulid>`) exposed to its tools as `AT_WORK_DIR`,
and the agent is told to save deliverables there. When the run ends
(including failed/cancelled background runs) every regular, non-hidden file
there is stored in the caller's media storage and reported as `artifacts:
[{media_id, name, content_type, size_bytes}]`; the directory is removed once
all files are delivered. Any number and size of files is accepted, bounded only
by the configured media backend's capacity. Artifacts stream from the run
directory to media storage instead of being buffered in memory. The type is sniffed from the bytes; the file name refines
only generic sniffs and can never promote a file into an inline type.
`GET /api/v1/media/{id}` serves images, PDF, audio and video `inline` and
everything else as an `attachment`, so HTML/SVG never renders on the
application origin (the existing `CSP: sandbox` and `nosniff` still apply).
The browser attaches the turn's artifacts to the final answer as `image` or
`file` parts, persisted with the transcript and carried into chat shares; a
`file` part reaches the model only as a short text reference. If storage is
disabled or rejects an upload, `artifacts_note` names what was not
delivered instead of dropping it silently. Without the run directory, skill
tools wrote to the server's `/tmp` and nothing reached the user.
Regression: `internal/server/chat-skill-runs_test.go`,
`internal/server/chat-artifacts_test.go`.

Direct MCP URLs were removed from the Playground: tools come from registered MCP
sets, which carry credentials, stdio processes and execution admission with
them. The `/mcp/list-tools` and `/mcp/call-tool` proxy endpoints are untouched
and remain installation administration. A conversation that stored `mcp_urls`
keeps the record — it is shown as a notice naming the URLs, never silently
dropped, and is only cleared when the reader dismisses it. Regression:
`internal/server/playground-defaults_test.go`, `_ui/tests/playground.test.mjs`.

Scoping one of those APIs backend-side is what moves its route back.
`TestUICapabilityRoutesAreCapabilityAdmitted` and `TestUIPlatformOnlySurfaces`
(`internal/server/ui-navigation_test.go`) read the two lists out of
`navigation.ts` and check each entry against the real admission tables, in both
directions, so neither a newly scoped API nor a newly added page can leave the
UI describing an authorization decision the server does not make. A route with
no probe fails rather than being skipped.

This is presentation only. `AccessPrincipal.Allows` plus the store's row
scoping remain the boundary; hiding a link has never been what stops a request.

### Client address behind a reverse proxy

The socket peer is the only address the process observes directly, and behind a
reverse proxy it is the proxy. Everything keyed on the caller's address —
`auth_login_events.source_ip`, `auth_users.last_login_ip`, the lockout audit log
line, the durable `AdmitAuthSecuritySource` bucket and the in-process mobile
`begin` limiter — therefore collapsed onto one address for the whole
installation, which makes the sign-in history useless and turns one abusive
client into a rate limit on everybody.

`server.trusted_proxies` (bootstrap YAML/env, default empty) lists the proxies
whose forwarded header is believed: CIDR blocks, single IPs, or the aliases
`loopback` / `private` — the aliases exist because an ingress pod's address is
assigned from a pool and cannot be enumerated. `server.trusted_proxy_header`
selects `X-Forwarded-For` (default), `X-Real-IP` or `Forwarded` (RFC 7239).
Both are validated at load, because a typo would degrade into "trust nothing",
whose symptom is identical to not configuring the feature at all.

This is deliberately **not** a runtime/workspace setting. Whoever sets it decides
whether callers may choose their own recorded IP, which is a property of the
network the process is deployed in. For `X-Forwarded-For`, only list proxies that
append their observed socket peer or replace the header with it; passing through
client input unchanged is unsafe. The right-to-left walk below makes appending
safe. A same-host Turna service proxy needs `trusted_proxies: ["loopback"]`:
`private` does not include `127.0.0.1` or `::1`. Prefer `X-Forwarded-For` over
Turna's legacy `X-Real-IP`, which can preserve a caller-supplied value.

Resolution (`clientip.Resolver`, `internal/clientip`) reads the header
only when the peer is trusted, then walks the chain **right to left** and returns
the first hop that is not itself a trusted proxy. That is what makes the result
unforgeable — a client may prepend anything to `X-Forwarded-For`, but its own
connection appends the one entry it cannot choose, and everything left of the
trusted suffix is ignored. An obfuscated or malformed hop ends the verifiable
chain and the peer is reported instead of a guess; the walk is bounded at 64
hops because the header is caller-influenced. `X-Real-IP` is single-valued, so a
comma list there is malformed rather than a chain. Addresses are normalized
(port dropped, IPv4-mapped IPv6 unmapped, zone removed) so one client is one key.

An address that cannot be parsed is recorded as `""` rather than a placeholder —
an audit column must not be able to lie. The two limiters differ on purpose:
durable admission keeps the raw form (one odd transport must not rate-limit every
other one with it), while the entry-capped in-process map collapses them into one
bucket (there the unbounded key space is the risk). With the default empty
configuration behaviour is byte-for-byte what it was before. Regression:
`internal/clientip/clientip_test.go`, `internal/config/trusted-proxies_test.go`,
plus the trusted-proxy cases in `TestPasswordLoginLockoutPostgres` and
`TestMobileBeginTrustedProxySources`.

### Sign-in screen presentation

`AuthSettings.LocalLoginCollapsed` (`local_login_collapsed`, Authentication
settings → *Hide the local sign-in form until it is requested*) makes the sign-in
screen lead with the configured identity providers and keep the username/password
form behind a **Local sign-in** disclosure in the card header. It lives in the
existing `auth_settings.config` JSONB, so absent keys read as `false` and no
migration is needed.

It is **presentation, not admission**: every local account can still sign in, and
`/auth/login` is unaffected. The access control remains `LocalLoginEnabled`, which
a database trigger (migration 37) refuses to turn off without a usable external
administrator. `GET /auth/status` therefore reports the collapse flag only while
local sign-in is actually enabled, so a stale value cannot describe a form the
browser is not allowed to show. Regression:
`TestAuthSettingsLocalLoginCollapsedPostgres`.

### Turning off passkey sign-in

`AuthSettings.PasskeyLoginDisabled` (`passkey_login_disabled`, Authentication
settings → *Allow passkey sign-in*) removes the passkey button from the sign-in
screen **and** refuses `/auth/passkeys/login/*`, next to the existing
`LocalLoginEnabled` check in `nativeAuthSettings.ServeHTTP` — hiding the button
alone would be a decorative switch. It lives in the existing `auth_settings.config`
JSONB and is stored inverted, so absent keys read as `false` and no installation
loses passkey sign-in on upgrade.

Scope is the **first factor only**: enrolment, listing, deletion and passkey
step-up (`/auth/reauth`) keep working, so an account can still manage its keys
and verify sensitive changes with one while the installation does not accept
them to sign in. `/auth/status` therefore reports two flags — `passkeys` (the
subsystem is usable at all, which Account security and `RecentAuth` depend on)
and `passkey_login_enabled` (it is accepted as a first factor). Collapsing them
into one would hide the passkey list behind a switch that does not govern it; a
UI talking to an older server treats the missing field as enabled.

No lockout guard is needed, unlike `LocalLoginEnabled` with its database
trigger: passkey sign-in is already gated on `LocalLoginEnabled`, so wherever
this switch can matter, password sign-in is available too. Regression:
`TestAuthSettingsPasskeyLoginDisabledPostgres`.

### Passkey sign-in is usernameless

`POST /auth/passkeys/login/begin` accepts an empty username and then issues a
discoverable ceremony: empty `allowCredentials`, so the authenticator offers the
accounts it holds for this RP and the asserted credential ID — `UNIQUE` in
`auth_passkeys` — identifies the account at `login/finish`
(`GetAuthPasskeyByCredential`). Typing a name the browser already knows was
pointless ceremony, and it made the button useless while the local form was
collapsed. The sign-in button therefore lives outside the password form and
forwards a username only when one happens to have been typed, which preserves
the username-first path for non-resident security keys whose credentials can
only be asserted from an explicit allow list.

Such a ceremony has no account to record, so migration 54 makes
`auth_challenges.user_id` nullable (NULL, not `''`: the column references
`auth_users`). The session version is read at finish rather than at begin, where
it was not knowable; the sign-counter CAS still refuses to commit if it changed
underneath. Per-account admission (`admitSecurityAccount`) also moves to finish —
until the credential arrives there is no account to rate-limit, so an anonymous
begin is bounded only by the global login limiter and the existing challenge
pool caps. Unlike the username-first path, it reads no account state and so
reveals nothing about which usernames exist. Regression:
`TestNativePasskeyDiscoverableLoginPostgres`.

### Google Cloud credentials (`vertex`, `vertex-gemini`)

Both Vertex types resolve credentials through `internal/service/llm/gcp`, in one
of two ways:

1. **`config.credentials_json`** — a service-account key file pasted or uploaded
   in the Providers editor ("Service account"). It is encrypted at rest with the
   rest of the provider config, so it belongs to one provider row and one
   workspace, and it can be rotated from the UI without touching the host.
2. **Application Default Credentials** when that field is empty — the previous
   and still supported behaviour. ADC is resolved from the *server process*
   (`GOOGLE_APPLICATION_CREDENTIALS`, the gcloud well-known file, or the
   GCE/Cloud Run/GKE metadata server) and is therefore installation-wide: every
   workspace authenticates as the same host identity.

The token exchange honours the provider's `proxy` and `insecure_skip_verify`.
This is not cosmetic: a network that can only reach Google through a proxy
cannot reach `oauth2.googleapis.com` either, and without it such a deployment
fails while *fetching the token* rather than while calling the model — an error
that does not mention the proxy. ADC discovery deliberately runs unproxied,
because on GCE it probes the link-local metadata server; only the file-based ADC
case (`FindDefaultCredentials` returns the key material, the metadata case
returns none) is rebuilt on the proxied context.

`ParseCredentials` accepts only `service_account` and `authorized_user`, and
this is a security boundary rather than a compatibility gap. `external_account`,
`external_account_authorized_user` and `impersonated_service_account` describe
*where to go and get* a credential — a URL the server fetches, or a command it
runs — and the file is submitted by a workspace administrator, who in AT's model
is not necessarily the platform operator. Accepting one would turn provider
configuration into server-side request forgery against the host's own metadata
server. Workload identity federation is still supported where it belongs: as the
host's ADC, which this package does not type-restrict because it came from the
host's own configuration. Construction uses
`google.CredentialsFromJSONWithType`, not the deprecated `CredentialsFromJSON`,
so the kind AT vetted is the kind oauth2 builds. The parser is also stricter
than oauth2 diagnostically — an OAuth *client secret* file (`installed`/`web`)
is the usual wrong download and is named as such.

`base_url` is optional for both types now. Left empty it is derived from the
project and region (`gcp.ChatCompletionsEndpoint` / `gcp.RegionalHost`), with the
project falling back to the `project_id` inside the stored key. The
`vertex-gemini` preset had always told operators to leave Base URL empty while
the factory rejected exactly that; an explicit `base_url` still wins.

`vertex.New` resolves ADC only when no `WithTokenSource` was supplied —
resolving it unconditionally failed provider construction on a host that has no
ADC, even for a provider carrying its own key.

Model discovery for both types (`internal/server/discover-vertex.go`) pages
Model Garden (`GET <regional host>/v1beta1/publishers/google/models`) with the
provider's own key or ADC, through its proxy, and keeps `gemini*` chat models.
Embedding discovery is `vertex-gemini` only and keeps `*embedding*` models;
the OpenAI-compatible `vertex` endpoint has no embeddings. Vertex does not
serve `batchEmbedContents`, so the gemini adapter's Vertex path (non-empty
path prefix) calls `:predict` with one instance per input, as
`gemini-embedding-001` requires. Regression:
`internal/server/discover-vertex_test.go`,
`TestCreateEmbeddingVertexUsesPredict`.

Writes: the field is redacted to `***` on read like `api_key`, and an omitted or
sentinel value preserves the stored key, because every writer (UI, the
`provider_update` MCP tool, scripts) submits the whole config and would
otherwise wipe a secret it never saw. Removal is an explicit
`clear_credentials_json: true` on the PUT body, and is deliberately not exposed
to the MCP tool. Regressions: `internal/service/llm/gcp/credentials_test.go`
(including a stub forward proxy that must see the token exchange),
`internal/service/llm/vertex/credentials_test.go`,
`internal/server/provider-credentials_test.go`.

### Provider claims, permission bundles and claim-driven admission

Workspace authorization is roles → permission bundles → provider-qualified
mappings → denies (`workspace-access.go:resolveWorkspaceAccess`). A bundle
(`service.PermissionBundle`, keyed per workspace) is the reusable "key"; a
mapping binds one immutable provider ID plus a claim kind/value to a bundle.

External login records the claims it may later match in
`auth_identity_links.asserted_permissions`, never in the local identity's roles.
Reading only top-level `roles` / `groups` / `permissions` / `scope` claims made
nested role sets invisible — Keycloak puts realm roles under
`realm_access.roles` and per-client roles under `resource_access.<client>.roles`.
A provider therefore declares `roles_claims` (Authentication settings → *Role
claim paths*): dot paths where a `*` segment matches every key of an object and
every element of an array. Their values are folded into the roles assertion that
mappings already match with claim kind `roles`, so no new claim kind and no
migration are needed, and a provider without declared paths behaves exactly as
before (opt-in: the same token asserts nothing extra). `service.HarvestClaimValues`
bounds depth (8 segments), fan-out (512 nodes), value count (64) and total bytes
(3072) because the assertion document is rejected past 8 KB and the claim shape
belongs to the provider. Values are whitespace-split, so a role containing a
space is not addressable this way. Provider-reported roles are never truncated —
they already worked without paths. Regression:
`internal/service/auth-claims_test.go`, plus the `nested_roles` case in
`TestExternalOAuth2LoginAndReplicaFlow`.

### Identity providers are explicit OAuth2 clients

An identity provider (`service.AuthIdentityProvider`, Authentication settings →
*Identity providers*) is a plain OAuth2 authorization-code client. There is no
protocol selector and no issuer URL: `auth_url`, `token_url`, `userinfo_url` and
`jwks_url` are each entered by hand. Discovery turned one stored string into
four endpoints fetched over the network — twice per sign-in, since `adapter`
runs at both `begin` and `callback` — so a provider's effective configuration
was whatever the remote document said that minute, a login could not start while
it was unreachable, and an IdP that publishes no document could not be used at
all. `no_discovery` in `TestExternalOAuth2LoginAndReplicaFlow` asserts that
neither leg fetches one.

This is also why `oauth2.Config.IssuerURL` stays empty rather than being kept
"for claim checking": in ada a non-empty issuer *is* the instruction to discover,
and `RequireIDToken` refuses to initialise without a discovered issuer and key
set. What survives is most of the value: `userinfo_url` and `jwks_url` are the
two claim sources and **at least one is required**, enforced by
`validateExternalProvider` and mirrored in the form. Userinfo is read with the
access token. JWKS instead verifies the `id_token`'s signature, audience
(ada defaults `Audience` to `ClientID`), expiry and nonce — every OIDC check
except `iss`, which nothing declares. Configuring both additionally binds them:
ada rejects a userinfo subject that disagrees with the `id_token` subject. Each
of those checks has its own subtest.

`subject_claim` is mandatory, because with no strict-OIDC mode ada would
otherwise fall back to `preferred_username` / `email` — claims an IdP may
reassign between people, which eventually hands one person another's account.

The identity namespace is `service.AuthIdentityNamespace(providerID)` —
`"oauth2:" + id`, stored in `auth_identity_links.issuer` and re-derived by the
store rather than trusted from the caller. It used to be the issuer URL for OIDC
providers, so an installation that had linked accounts through one **must not be
upgraded in place without rewriting that column**; there is no migration,
because the feature had no deployed OIDC users. The provider row's immutability
guard consequently narrows to `client_id` and `subject_claim`, the two fields
that still decide which upstream account a stored link belongs to.

### Restricting an identity provider to named addresses

`AuthIdentityProvider.AllowedEmails` (Authentication settings → *Allowed email
addresses*) is the answer to "only these people may sign in". An entry is either
one address (`ada@example.com`) or a domain (`@firma.com`); the list lives in the
existing `config` JSONB, so **no migration is needed** and an absent key reads as
*empty*, which admits everyone exactly as before. It is opt-in for a reason:
without it any successful ceremony against an enabled provider provisions an
account, which is correct for an IdP that already holds only your own people and
wrong for a public one, where the provider admits the world.

Three properties carry the design:

**It is checked on every sign-in, not at provisioning.** Enforcement sits in
`callbackResult` immediately before `CompleteAuthExternalIdentity`, and covers
`link` and `reauth` as well as `login`. Gating account creation alone would leave
every identity that has already signed in — precisely the ones an administrator
removes an entry to cut off — able to keep doing so, which makes the control
unable to revoke anything. The address checked is the one about to be written to
the link, so the decision cannot disagree with the record it admits.

**A non-empty list requires a verified address.** The strategy preserves reported
emails even without `email_verified: true`, storing the address and its
verification flag together on the identity link and refreshing both at sign-in.
`AuthEmailAdmits` requires both a non-empty address and verified status, because the
value of an allowlist is entirely in what it refuses: an address a provider hands
to whoever claims it is not an identity, and accepting one would let anybody who
can type a listed address into a public IdP's unverified profile walk in. The
practical consequence is a real limit — a provider that reports no verified email
(GitHub's user endpoint) cannot be restricted this way at all, and refuses every
sign-in while the list is non-empty. `ErrAuthEmailUnverified` is therefore a
*distinct* error from `ErrAuthEmailNotAllowed` and the UI says so, because
otherwise the administrator goes looking for a typo that is not there. Refusals
answer `403` (a decision, not the retryable `409`/`503` the rest of this path
uses) and are logged with provider, subject and reported address.

**Matching is lowercased and exact.** Both sides go through
`NormalizeAuthEmailAllowlist` (trim, lowercase, dedup) and the list is stored
canonicalized by `saveProvider`, so a difference in case or spacing is never the
reason a sign-in fails. This deliberately deviates from RFC 5321's
case-sensitive local part: no IdP treats `Ali@x.com` and `ali@x.com` as two
people, while the mismatch here is a lockout. Domain entries match that domain
only — `@firma.com` admitting `mail.firma.com` would silently widen the rule to
every name the provider's operator can create. A `*` is refused at validation
rather than stored as an address with the local part `*` that matches nobody.
Bounds: 256 entries, 320 bytes each.

`refuseSelfLockout` refuses a save whose list excludes the saving
administrator's own link on that provider — the one mistake that is not
reversible from the UI, since with local sign-in disabled the next refused
sign-in is theirs. It is a convenience guard, not a boundary, and fails open when
no browser account resolves; it cannot cover *another* administrator, whose links
this endpoint has no business enumerating. **Recovery from a self-inflicted
lockout is local sign-in, or clearing `allowed_emails` from the provider's
`config` JSONB.**

This is admission, not authorization: it decides whether an account exists and
grants nothing once it does. Workspace access still comes only from memberships
and permission mappings, which remain the right tool when the restriction should
follow a group or role claim instead of an address. Regression:
`internal/service/auth-email-allowlist_test.go`, the `allowed_*` / `denied_*`
subtests in `TestExternalOAuth2LoginAndReplicaFlow`, and the allowlist cases in
`TestExternalProviderValidation`.

Mappings are editable in place (POST `/api/v1/permission-mappings` with `id`),
which keeps the row identity that delete-and-recreate discarded; the Permissions
page offers the enabled identity providers as a dropdown and falls back to the
raw ID when a mapping names a disabled one.

Migration 53 adds `workspace_permission_mappings.admit_role`
(`'' | viewer | member | admin`, default `''`). A non-empty value makes a
matching external identity a member of that workspace when it has **no
membership row at all**; empty keeps the historical behaviour, where a mapping
only grants capabilities to somebody who is already a member. Limits are
deliberate and asserted by `TestWorkspacePostgresClaimAdmissionAndMappingEdit`:
`owner` is refused (schema CHECK plus `service.ValidWorkspaceAdmissionRole`), a
`revoked` membership is never resurrected and an existing role is never
rewritten, archived workspaces and disabled providers never admit, and
configuring an admitting mapping needs `members.manage` at or above the admitted
role — admission is membership authority, not permission authority, so
`permissions.manage` alone cannot grant it. Admission runs in
`ensureMappedMemberships` on two paths: the denied path of
`ResolveWorkspaceAccess` (so a member's request pays nothing, and the read
transaction's share lock is released before admission takes the row
exclusively), and `ListWorkspaces`, because a first-time single sign-on user has
no workspace to name yet. Each insert is logged with workspace, user, role,
provider and mapping ID.

The Permissions page presents admission as a **role select** covering all four
stored values. It was a checkbox that always wrote `viewer`, on the reasoning
that the bundle already says what a matching identity may do — but the role is
not the same question as the bundle. `WorkspaceRoleGrants` is a real grant source
and role *rank* additionally bounds `workspaceMayGrantRole`, invitation issue,
owner-membership edits and archive, none of which a bundle can reach. Admitting
an SSO group as `admin` was therefore expressible in the store and unreachable
from the UI. The select offers all three admissible roles unfiltered: the rank
ceiling is the store's (`SavePermissionMapping`), and `members.manage` already
sits at rank 3, so every actor who can reach the control can set every option a
client-side rank check would have left enabled.

Migration 57 makes the bundle **optional** for a mapping: `permission_id` is
nullable (NULL, not `''` — the composite foreign key is relaxed only by a NULL
member), a partial unique index keeps duplicate bundle-less rows off one claim
(the base UNIQUE treats NULLs as distinct), and a CHECK refuses a mapping with
neither a bundle nor an admission role, which would match claims and do
nothing. The role a mapping admits is itself a grant source, so requiring a
bundle only forced placeholder bundles into existence. A bundle-less mapping
grants nothing to existing members; `resolveWorkspaceAccess` skips it for
grants and `ensureMappedMemberships` still admits on it.

Nothing offers the read-only role presets (`GET /api/v1/permissions/presets`) in
the bundle dropdown, and the page no longer lists them: their IDs are synthetic
(`role:<name>`), so `workspacePermission` answers `ErrAccessResourceNotFound` for
one. The endpoint is kept — it is the only machine-readable projection of
`WorkspaceRoleGrants`.

### Temporary access

Migration 128 (`workspace_temporary_grants`, `store/postgres/temporary-access.go`).
A member can be given a higher role (`viewer`/`member`/`admin`, never `owner`)
or a permission bundle until `expires_at` (5 minutes – 90 days, ≤20 active per
member). The stored membership role is never rewritten: `resolveWorkspaceAccess`
adds unexpired grants (database clock), sets `AccessPrincipal.Role` to the
highest, `BaseRole` to the stored role and `TemporaryAccess`, and reports the
sources as `temporary_role:<role>` / `temporary` with `expires_at`. Expiry is
therefore immediate for new requests; `startTemporaryAccessJanitor` deletes
expired rows every minute and bumps the membership version, so runs started
under a grant stop at their next check. Every change bumps it too.

Rules (store-enforced): role grants need `members.manage` and
`workspaceMayGrantRole`, bundles `permissions.manage` and a delegable bundle;
the elevation must exceed the member's role; nobody grants or extends their own;
the holder may end their own. Temporary authority cannot become permanent:
writes whose result outlives the grant (memberships, invitations, bundle
definitions and assignments, denies, mappings) go through `permanentActor` /
`permanentAuthority`, which delegate only from `PermanentGrants` and the
`BaseRole`; an actor holding any temporary grant also cannot change their own
membership, bundles or denies (`temporarilyElevatedSelf`). Temporary grants to
others may still use the full current authority, since they expire too.
Listing needs `permissions.read` or `members.read`. Grants, changes,
revocations and expiries are logged. Routes: `GET /api/v1/temporary-access[?user_id=]`,
`GET …/mine`, `POST`, `PUT …/{id}` (`expires_at` or `duration_seconds`),
`DELETE …/{id}`. Listed grants carry `permission_name`, so a holder who
cannot read bundles still sees what they hold. UI: Permissions → *Temporary
access* (`TemporaryAccess.svelte`); the holder sees their own grants and can
give them up under Account security (`MyTemporaryAccess.svelte`). Regressions: `TestTemporaryAccessPostgres`,
`TestTemporaryAccessExpiry`, `_ui/tests/temporary-access.test.mjs`.

### External sign-in returns through a popup bridge

`GET /auth/external/{provider}/callback` is a **top-level navigation** inside the
popup `_ui/src/lib/helper/auth-popup.ts` opened, not an XHR. It used to answer
with the login JSON, which left the browser parked on a page of JSON while the
opener waited for a `postMessage` that never came — external sign-in completed
on the server and hung in the UI at its last step.

`callback` now runs the real handler (`callbackResult`) into a recorder and
`deliverCallback` converts the finished response into the popup document. A
recorder rather than a streaming wrapper, because the decision needs the whole
response: a 3xx with `Location` is a ceremony step ada staged and is replayed
untouched; a 2xx JSON body becomes `{"type":"at-auth-result","result":…}`;
anything else — a refusal, a non-JSON body — becomes `{"error":true,"message":…}`
so the opener reports it instead of waiting out its five-minute timeout. Set-Cookie
survives (it is the entire point of the callback); `X-AT-Auth-Continue` is
consumed into the message's `continue` field rather than forwarded as a header
nobody read.

The document posts to the exact configured origin, never `*`: the payload can
carry an MFA challenge, and the wildcard would hand it to whatever page happens
to be the opener. It is `X-Frame-Options: DENY` with
`default-src 'none'; script-src 'nonce-…'`, and the payload rides a
`<script type="application/json">` block escaped with `json.HTMLEscape` so an
upstream error message cannot close the element it sits in. With no opener (the
popup reused as a tab) it navigates to the continuation or the app root, since
the session cookies are already set; a pending second factor says so instead.

ada's own flow (used by pika) answers `<script>window.close()</script>` and lets
the opener re-check `/auth/me`. That does not work here: AT's callback can return
`mfa_required` with a challenge the main window must continue with, so the result
has to travel back as data. Regression:
`internal/nativeauth/external-bridge_test.go` plus the bridge assertions
in `TestExternalOAuth2LoginAndReplicaFlow`.

### Selected-workspace provider catalog and workflows

`GET /api/v1/info` is workspace-admitted. Its provider/model list comes from
`ListWorkspaceProviderCatalog`, not the process-wide gateway registry; it includes
local providers and explicitly shared providers, without decrypting credentials.
Default-workspace providers may set `config.shared_with_all_workspaces` through
the Providers editor's **Make available to all workspaces** checkbox. Only a
platform administrator may create or modify globally shared providers. Sharing
applies to existing and future workspaces; local keys take precedence, explicit
per-workspace model grants remain restrictive, and runtime model-use checks still
apply. The management CRUD list remains the selected workspace's owned providers.

Providers can be parked instead of deleted. The Providers list exposes a power
toggle behind PUT `/api/v1/providers/{key}/disable` (`{disabled: bool}`,
selected-workspace `providers.write`, plus the shared-provider platform-admin
guard). `config.disabled` lives in the existing config JSONB, so no migration is
needed and absent keys read as enabled; `SetProviderDisabled` patches it with
`jsonb_set` without decrypting or rewriting credentials, and ordinary config
saves preserve it (`preserveProviderAvailability`) so an edit cannot silently
resume a provider somebody stopped. A disabled provider disappears from
`ListWorkspaceProviderCatalog` (so `/api/v1/info` model pickers do not offer it)
and from `/gateway/v1/models`, and is refused by `ResolveWorkspaceProviderForUse`
/ `ExecutionProviderDefaultModel` with `service.ErrProviderDisabled` (which wraps
`ErrAccessDenied`), covering agents, chat sessions and workflow nodes in one
place. On the gateway, `getProviderInfo` reports it as absent so chat,
responses, embeddings, media, passthrough and admin chat fail closed by default
rather than through per-call-site checks; the error message still names the real
reason and chat answers 404 (administratively unavailable is deterministic, not a
retryable outage) via the typed `providerDisabledError`. Health reports
`disabled` rather than hiding the provider, and model discovery returns 409
because it spends the same credentials a request would. Credentials, model lists
and OAuth state survive disabling. Regression:
`internal/server/provider-disable_test.go`.

A personal provider's **Workspace scope** only grants model use; the credential
stays account-owned and the row stays in the owner's Personal list. Choosing
Workspace while editing a personal provider instead calls POST
`/api/v1/personal-providers/{id}/move-to-workspace`
(`MovePersonalProviderToWorkspace`), which converts the row in place (same ID,
config and OAuth state; `owner_user_id` cleared, `workspace_id` set), drops its
personal grants, and rewrites that workspace's `provider:<id>` references in
agents and workflow graphs/versions to the bare key in one
transaction. It needs `personal_providers.manage`, `providers.write` and
`credentials.manage`; only the owner can move it, and an existing workspace
provider with the same key is a 409 with nothing moved. References in other
workspaces or in Chats conversations are not rewritten. Chats for an
installation administrator used to consult only the Default-workspace gateway
registry, so a `provider:<id>` reference or a non-default workspace's provider
answered "provider not found"; `chatProviderInfo` now falls back to the
workspace catalog. Regression: `TestMovePersonalProviderToWorkspace`,
`TestChatProviderInfoResolvesScopedProvidersForAdministrators`.

Workflow CRUD, versions, activation, nested triggers, run/run-stream, and active
run listing/cancellation use selected-workspace admission. Active runs capture
their workspace at registration; one workspace cannot list or cancel another's
run. Existing workflows remain in their persisted workspace (legacy data in
Default); switching workspace changes visibility rather than moving records.

**Personal workflows** (migration 125, `workflows.owner_user_id`) follow the
skills/agents model. `POST /workflows` with `scope: "personal"` stamps the
owner from the signed-in account; without `scope` a workflow is a workspace
workflow, so existing clients, built-in tools and packs are unchanged. Anyone
with `workflows.read` creates and changes their own; workspace workflows still
need `workflows.write` (`beginWorkflowWrite`). Another account's personal
workflow, its versions and triggers read as not found
(`workflowVisibilityScope`, `businessReadScope` for `workflow_versions` /
`triggers`); platform administrators can list them. Names are unique per scope;
`GetWorkflowByName` prefers the caller's own, then the workspace's. References
follow ownership: workspace agents, workflows and MCP servers may name only
workspace workflows, personal ones also the writer's own
(`workflowOwnedReference`). Runs, durable executions and triggers are admitted
for the owner. `POST /workflows/{id}/publish` (`workflows.write`) copies a
personal workflow into the workspace; `POST /workflows/{id}/duplicate` copies
any visible workflow as `<name> N` (`NextWorkflowCopyName`), into the caller's
personal workflows when they cannot write the workspace. Copies drop trigger
IDs and aliases, so their triggers are created on first save, and carry no
versions. Account deletion removes personal workflows with their versions and
triggers. UI: Workflows page tabs All / Personal / Workspace, "Visible to" on
create, duplicate and copy-to-workspace row actions. Regression:
`TestWorkflowOwnershipPostgres`, `TestNextWorkflowCopyName`.

Bots CRUD/start/stop/status and API token CRUD/usage/reset also use selected-
workspace admission. Bot lifecycle helpers check the persisted workspace before
touching the global adapter map, including MCP builtin calls. Token management
usage access has its own ownership guard, separate from gateway accounting.
Workspace switching preserves the current hash route and reloads it to clear
the previous workspace's cached data.

API Tokens exposes **Pause / Resume**, persisted as `tokens.paused` (migration
50, default false). PUT `/api/v1/api-tokens/{id}/pause` accepts `{paused: bool}`
under selected-workspace `tokens.write` admission and changes only availability
and the update actor. Ordinary token edits preserve pause. Authentication rejects
paused tokens before usage tracking with HTTP 401 and an actionable message;
MCP requests presenting a paused token cannot fall back to public admission.
Pause blocks new authenticated requests; already admitted requests/streams continue.

API Tokens also exposes **Rotate**, a confirmed row action behind POST
`/api/v1/api-tokens/{id}/rotate` (selected-workspace `tokens.write`). It replaces
the secret in place: the row id, name, restrictions, limits, pause state and
accumulated usage rows survive, and only `token_hash` / `token_prefix` change, so
references to the token and its budget accounting stay intact — the alternative
was delete-and-recreate, which discards all of it. No migration is needed.
Generation is shared with creation through `generateAPITokenSecret`
(`internal/server/api-tokens.go`), which owns the `at_` + hex(32 crypto/rand
bytes) format and sha256-only storage for both the HTTP handlers and the
`apitoken_create` MCP tool. The plaintext is returned exactly once, as on create.
The superseded secret dies on commit — gateway auth resolves the bearer by hash
per request and keeps no hash cache, so rotation is immediate and cluster-wide —
while already admitted requests finish. `last_used_at` is cleared and the
in-memory `tokenLastUsed` throttle entry dropped, because both described the old
secret and a stale throttle would hide the new secret's first use for up to five
minutes. A paused token stays paused: pause is a separate availability decision
and rotating must not silently reopen a closed token. Regression:
`internal/server/token-rotate_test.go`.

API Tokens creation offers **Workspace / Personal** ownership (`scope` on POST).
Migration 62 adds `tokens.owner_user_id`; empty preserves existing workspace
tokens. Personal ownership is stamped from the authenticated principal, never a
submitted owner ID, and is immutable after creation. Existing `tokens.read` /
`tokens.write` admission still applies (members can receive write via a permission
bundle). Personal tokens are visible/manageable only by their owner, workspace
admins/owners, and platform administrators within the selected workspace. The
store applies ownership before pagination/counting, on resource resolution, and
under the write transaction for edit/delete/pause/rotate; usage and reset use the
same management guard. Gateway hash lookup remains independent of management
visibility. Account deletion removes personal tokens. Regressions:
`token-ownership_test.go` in server and postgres.

Workspace startup selection is account-configurable under **Settings → Workspace
→ Workspace on sign-in**: Default (the shipped default), last used, or a specific
accessible workspace. Migration 49 stores `workspace_preferences`; GET/PUT
`/auth/workspaces/preferences` and PUT `/auth/workspaces/selection` are self-scoped.
Tab selection is keyed by user and nonsecret session-family ID so another login
does not inherit it. Default is explicitly preferred over newly created ULIDs.
Deleted/revoked selections fall back to Default or the oldest accessible workspace.

POST `/api/v1/workspaces/{workspace}/delete` permanently deletes a non-default
workspace after an exact-name confirmation. The store revalidates owner/admin
authority and `workspace.archive`, locks the workspace, and deletes all owned
records in one transaction (the inventory is schema-tested). The handler cancels
local workflows/chat turns/delegations/bots and removes that workspace's execution
directory. Cleanup failures are reported separately after record deletion.
`legacy-default` is protected. The older DELETE endpoint remains archive-only.
Owner-scoped Playground conversations/media and installation-wide assets are not
workspace records and are not deleted by this operation.

Sessions use the wide Playground-style message layout, a 256–288px desktop sidebar with compact search and session rows
and a 40px header. Tool activity is expandable rather than replacing the transcript.
The chat agent loop reserves its last available iteration (after a tool step) for
a text-only final response, repairs one empty response within its existing budget,
and persists final/interruption text before sending `done`. A persistence failure
emits an error so the UI retains the received answer. Task-chat imports expose the
task result as an assistant message, including task_complete-only delegation runs.

**Steering a running turn.** While a Sessions turn runs,
the composer stays open: sending calls `POST /api/v1/chat/sessions/{id}/steer`
(`{content}`), `agents.execute` with the usual ownership check. `runSteering`
(`run-steering.go`) queues the text in memory for the run registered on that
replica (≤20 messages, 64 KiB each); 409 means no run of that session is
active here (finished, or another replica), and the page asks to resend. The
loop drains the queue at every step boundary — before each model call, and
when the model has answered, in which case the turn continues — and stores
each message as a user message (Sessions also emit `user_message`).
Messages that arrive after the last step are stored when the run ends, so
nothing is dropped. Subagent runs are not steerable. Chats already delivers
queued messages at step boundaries in the browser. Regression:
`run-steering_test.go`.

Subagents launched from a Sessions turn (`agent_run`, or `load_skill` on a
`context: fork` skill) report back within that turn. Foreground `agent_run` is a
whole agentic loop, so it is exempt from the per-tool deadline (default 60s),
which used to cancel the child mid-run; the turn and the child's own iteration
budget still bound it. Background runs are recorded on the turn
(`turnBackgroundRuns`); when the model tries to finish while any has not been
reported, the loop waits for them and feeds their results back before the final
answer, since a result arriving after `done` had nowhere to go. A run already
read via `agent_run_status` is not reported twice. Progress streams as
`tool_progress` SSE events and the stream sends a `: ping` comment every 15s so
proxies do not drop a quiet connection. Regression:
`internal/server/chat-subagent-wait_test.go`.

**Chats subagents** (migration 131, OpenCode's `subagent` tool). Chat tools
→ `subagent` lets the model start children: `agent` (`general` = the
chat's model, skills, MCP sets and server tools in a fresh context, unable to
start more subagents; or a workspace agent the caller may run, without
confirmation-required tools), `description`, `prompt`, `session_id`
(continue an earlier child; its transcript is stored on the run) and
`background`, plus optional `timeout_seconds` (0/omitted = no time limit,
≤7 days) and `max_steps` (the child's step budget; still clamped to the
loopgov ceiling, 240). Each child is `chat_subagent_runs` + `chat_subagent_events`
(text, tool calls with arguments, results, errors; ≤20000 stored steps, later
ones run but are only counted; 64 KiB each)
owned by account and workspace, linked to the conversation (deleted with
it; runs from an unsaved chat are linked when it is saved). It runs as a
transient agentic loop on the server (`chat-subagents.go`;
`subagentRuntimeContext.Agent`/`Provider` let the general agent skip the
stored-agent lookup and resolve its model like Chats does), detached from the
request, with no time limit unless the caller set one. Concurrent children
per account and replica follow Settings → Execution's background-subagent
limit (shared with `agent_run`, default 16, up to 128). Stop
(`DELETE /chats/subagents/{id}`) sets `cancel_requested`, seen by the run's
5 s heartbeat on any replica; rows without a heartbeat for 90 s are failed
by a sweeper. Foreground calls wait for the final reply; background calls
return at once and do not hold the turn open: the turn may end. When a child
finishes, its report is a `<subagent-report …>` user message (shown as a
compact "Agent finished" line, listing children still running) that the model
continues from (OpenCode's session notification). Reports are taken with
`POST /chats/subagents/claim` / `ClaimChatSubagentReports`, one UPDATE …
RETURNING that marks finished, unreported runs reported, so each report
reaches the conversation exactly once whoever asks first. The page claims at
every step of a running turn and, when no turn runs, starts a turn with the
report (its follower sees the child finish; a reload claims leftovers). The page shows each
child as a row that opens it in place of the transcript (breadcrumb, live
steps, Stop, ←/→ between children, Esc back); ↓ on an empty prompt opens
the subagent picker (Enter open, Ctrl+D stop), and the session sidebar lists
them. Routes `/api/v1/chats/subagents*` (`models.use`). Background runs offer
the tool as well (`chat-run-subagents.go`): children are the same rows
(`startChatSubagent`, built from the stored setup), foreground calls wait
(`waitChatSubagent`; Stop stops the child), and background children are
watched (`watchChatSubagentReport`, process-local): when one finishes and no
run holds the conversation (still in background mode), the server starts a run
with `trigger: "subagent"` as the person who started the turn
(`launchReplayStream`, admitted again from scratch). That run only claims and
delivers reports, ends at once when there are none, and never answers an open
question or command approval. Every run also claims finished reports at start
and before its final answer. The page attaches to that run, or starts it after
a server restart lost the watcher. The workbench tab is "Assistant tools"
(formerly "Chat tools"): these tools work in the page and in background runs.
Result texts mirror `helper/chat-subagents.ts`. Regressions:
`TestChatBackgroundRunSubagents` (the turn ends while the child runs; the
report run follows), `TestChatRunWaitsForReader`, `internal/server/chat-subagents_test.go`,
`internal/store/postgres/chat-subagents_test.go`,
`_ui/tests/chat-subagents.test.mjs`.

Spending per child (migration 146, `chat_subagent_runs.model_calls`,
`unpriced_calls`, `input_tokens`, `output_tokens`, `cost_cents`):
`runChatSubagent` puts a `usageMeter` (`usage-meter.go`) on the run's context
and `recordUsageFunc` reports every model call to it, agents the child starts
included. The session sidebar shows it per child and as a *subagents* line and
total under the conversation's own cost, which never contains it; the child's
header shows it too. Calls without a price are counted, never shown as free.
Runs from before the migration show nothing.

Chats list activity and agent messages (`internal/server/chat-agents.go`,
`internal/store/postgres/chat-agents.go`, migration 132). The list polls
`GET /chats/activity` (4 s while anything runs, 20 s otherwise, only while the
page is visible): `running` are conversations a live background run holds
(spinner, peach edge), `unread` are ones whose run finished
(`ReleasePlaygroundRun` sets `last_run_finished_at`) after the person last
opened them (`POST /chats/conversations/{id}/seen` sets `last_seen_at`;
green tint), `inbox` counts undelivered agent messages. Conversations with the
Developer Space tools get `chat_agents` (other chats of the same owner with
`developer_tools` on and the same `developer_project`) and `chat_send`; a
message is claimed (`ClaimChatAgentMessages`, one UPDATE … RETURNING, SKIP
LOCKED) as one `[message from chat "…" (id)]` user message before the
recipient's next model call, in the page (`POST …/inbox`) and in background
runs (`deliverAgentMessages`). It does not wake an idle chat. Limits: 20
undelivered per recipient, 30 sent per sender in 10 minutes, 16 KiB each.
`chat_agents` reports a state per peer: `running` (live background-run
receipt), `active` (changed in the last 10 minutes — page turns hold no
receipt, so this is a heuristic) or `idle`; working peers are listed first
with a relative "last change", and idle peers older than 24 h are hidden
behind a count unless the model passes `all: true`. `chat_send` to an idle
peer says it will not be read until the user runs that chat, so models do
not wait on finished chats (`renderChatAgentPeers`).
Regressions: `TestChatAgentMessages`, `TestPlaygroundActivity`,
`TestChatAgentMessagesText`, `TestRenderChatAgentPeers`.

`code_execute` reaches the dev_* tools when the conversation has them
(`developer-code-mode.go`, `codeModeSelection.developer` from the page, the
run's setup in background runs). The conversation's approval mode applies:
`ask` offers no shell, and a command that would ask is refused in the script
(the model calls dev_bash directly to get the approval). Regression:
`TestDeveloperCodeMode`.

`agent_run` results carry a `session_id`; passing it back (`session_id`
argument) continues that subagent's conversation instead of starting fresh
(OpenCode's subagent `sessionID`). Transcripts (without the system prompt)
are kept in memory on the replica for an hour (≤512, LRU), bound to the
account, workspace and agent; another agent's or account's session reads as
not found / belongs to another agent. Background runs report it once
completed. Regression: `TestExecAgentRunContinuesSession`.

The Sessions composer has aligned 40px controls, agent grouping by `config.group`,
and file picker / drag-and-drop / paste attachments. All file types are accepted
within 4 files, 5 MiB each and 8 MiB total; the message JSON is capped at 12 MiB.
Attachments are base64 payloads in the workspace-owned message JSON (not personal
Playground media). Standard-library MIME sniffing normalizes types without image
processing dependencies. Small UTF-8 text is sent as text, common images as image
blocks, and other files as native document blocks with their original filenames
where the adapter supports them. Model/provider format limitations still apply
and surface as errors. History replay and Retry preserve the files; the transcript
offers image previews and download actions. No attachment migration is required.

Files uses the shared `fileServeUrl` helper, which pins a nonsecret `workspace_id`
query selector to native media/download URLs. Only GET/HEAD `/api/v1/files/serve`
(and the durable Files page's `/api/v1/storage/files/serve`, which
`storageFileServeUrl` builds the same way) accept this alternative to `X-AT-Workspace-ID`; ambiguous query/header selections
are rejected and session, membership, execution policy and rooted path admission
still run on every request (including Range). The media service worker leaves
explicitly scoped URLs alone, so previews/downloads work without its intervention.
Files has neutral theme tokens, wrapping controls, always-visible touch actions
and a full-width mobile preview. Navbar account menus display the verified role /
username; the opaque account ID is copyable under Settings → Account security.

Model discovery endpoints retain the selected workspace when resolving stored
credentials. Anthropic discovery uses `/v1/models`, refreshes/persists Claude
OAuth credentials when needed, normalizes `/v1` and `/v1/messages` base URLs,
and reports upstream failures instead of returning `models: null`.
GitHub Copilot discovery reads `GET <root>/models` through the same
`internal/service/llm/copilot` client as inference (see *GitHub Copilot
provider*). The catalog labels each entry's capability, so chat and embedding
discovery filter on `capabilities.type`; duplicate IDs collapse; `policy.state:
disabled` entries are dropped while unaccepted ones stay listed (they can be
enabled in GitHub). An account without Copilot chat (`copilot_internal/user`
`chat_enabled: false`) is reported as such. Discovery is routed by `auth_type:
copilot` or a `githubcopilot.com` base URL.
Pricing previews and AI pricing targets use the workspace provider catalog;
the price-reference dropdown is the external pricing catalog, not the user's
provider-model list. Price records themselves remain installation-wide.

Claude, Copilot and ChatGPT first-authorization routes use the same workspace
admission as provider CRUD. PKCE/device-flow state is keyed by workspace, provider
ID and initiating user/session. Token-save helpers retain the initiating context;
workspace-local authorizations never overwrite the global gateway registry.
`provider-auth-workspace_test.go` exercises the Providers page's create → OAuth
start → callback/token-paste flow through real native HTTP auth and PostgreSQL.

Bots' optional Long Video picker calls the installation-admin-only
`GET /api/v1/bots/video-templates` catalog. It returns validated template IDs/names
from the fixed Studio library used by Telegram dispatch, rather than requiring
arbitrary host-file browse permission to configure ordinary custom commands.

### Bot and gateway MCP execution identities

Bot dispatch and gateway MCP execution use revocable `execution_service_bindings`
(`bot` / `mcp` / `trigger`), independent of browser sessions. Bots and MCP Servers
editors expose **Execution identity → Run as**: select an active workspace member
or a platform administrator (administrator identities may only be bound by a
platform administrator). The current administrator is listed even without an
explicit workspace membership row. Configure the workspace's execution policy
first: **Allow all tools and node types** selects trusted-host mode and persists
`allow_all_tools` / `allow_all_nodes`, including future registered implementations
and dynamic skill/MCP/delegation tools. Individual permissions use registry-backed
checkbox lists. These options retain live resource, membership and policy checks.
A binding records only *who* the service runs as. `ResumeRuntimeSubject` starts
every run from the account's current membership version and the workspace's
current policy version (`liveServiceBindingVersions`), so changing the policy
or a member's role applies to the next bot message, schedule tick or MCP call
without renewing anything; a run already in progress still stops at its next
`CheckExecution` when either changes. Removing the member, revoking the binding
or rebinding (service version bump) still refuses the service. The editor
(`ExecutionBinding.svelte`, labelled **Run as**) defaults to the signed-in
account, so a new bot/schedule/MCP server is one click. **Save & start bot**
starts a bot. Regression: `TestRuntimeServiceBindingRenewalAcrossReplicas`.

Gateway MCP admission resolves routing metadata using the authenticated token's
persisted `workspace_id`; anonymous requests can resolve only a uniquely named
public server. It then resumes the server's `mcp` service binding and retains that
context through initialize/list/call. Private token MCP allowlists still apply.
Missing/stale bindings return actionable 403s; ambiguous public names return 409.
Machine credential accessors in `postgres/execution-machine.go` check the exact
service subject/version before returning executable configuration or bot tokens,
so human secret DTO redaction does not break bot startup. The scoped gateway
runtime supports builtins, skills, workflows and referenced MCP Sets; legacy
custom HTTP templates, pooled stdio and unowned URL routing remain outside that
scoped runtime.

Regression coverage: `internal/server/machine-admission_test.go` uses real
PostgreSQL for gateway initialize/list/tool-call, token workspace scoping,
browser logout, identity revocation, bot message persistence/reply, binding UI
APIs and credential redaction. Set `AT_TEST_POSTGRES_DSN` or run `make env` so
these tests execute rather than skip. Migration 48 adds the `mcp` binding kind.

Claude Code OAuth requests advertise a Claude CLI version (`claudeCodeCLIVersion`
in `antropic.go`, User-Agent and billing block); Anthropic refuses models newer
than it ("Claude Code X does not support this model; version Y or newer is
required"). Such a refusal is parsed, Y is adopted process-wide and the request
is retried once (`adoptRequiredClaudeCodeVersion`), so a new model works before
the constant is bumped; `ANTHROPIC_CLI_VERSION` still overrides. Keep the constant
at the latest `@anthropic-ai/claude-code` release. Regression:
`TestOAuthRetriesWithRequiredClaudeCodeVersion`.

Claude Code OAuth refreshes use `ClaudeOAuthTokenStorer.WithClaudeOAuthTokens`: a
workspace-owned provider row lock covers credential reload, the single-use OAuth
exchange and encrypted save. Anthropic invalidates the previous refresh token on
every exchange, so a source refreshing from a purely in-memory copy can replay a
credential another source already consumed and get `400 invalid_grant`. Every
token source for a provider — boot/gateway registry, the workspace execution
cache, model discovery and other replicas — goes through the same coordinator and
adopts a stored credential that is still fresh instead of exchanging again.
Rotation is encrypted, transactional and rejects stale credentials; failed saves
retain the exchanged credentials for an idempotent, previous-token checked retry
rather than rotating again. `wireClaudeOAuthCallback` takes an explicit workspace:
a silent default persisted rotations against the wrong row, which consumed the
stored credential without saving the replacement. An already-invalid refresh token
still requires reauthorization; a restart cannot recover a rotated token that an
earlier version never persisted. Regression coverage:
`internal/service/llm/antropic/auth-refresh_test.go`.

ChatGPT/Codex refresh uses `CodexOAuthTokenStorer`: a workspace-owned provider row
lock covers credential reload, the single-use OAuth exchange and encrypted save,
so inference and model discovery across instances do not race the same refresh
token. Failed saves retain the new credentials for an idempotent, previous-token
checked retry. Both gateway and scoped runtime providers wire the coordinator;
discovery uses the workspace+provider-ID cache, never a key-only global lookup.
The Codex model catalog uses `openai.CodexClientVersion`, independent of AT's
release version. The catalog hides every model whose `minimal_client_version`
exceeds it, so a stale value silently drops the newest models from discovery;
keep it aligned with the latest `openai/codex` release. Standard OpenAI preset URLs are normalized to the Codex Responses
endpoint for ChatGPT auth; custom relay URLs remain explicit overrides. Empty
Codex catalogs are reported as errors rather than silently returning no models.
ChatGPT/Codex auth does not support embeddings: embedding discovery returns an
explicit 400 after resolving stored auth, and the Providers editor explains that
a separate API-key OpenAI provider is required instead of offering an empty Fetch.

LLM providers, gateway API tokens, and bot adapters are configured at runtime through the UI (`/api/v1/providers`, `/api/v1/api-tokens`, `/api/v1/bots`) and persisted in the database. They are NOT accepted via YAML or env. The only YAML / env knobs are bootstrap-only: log level, server bind, store backend, telemetry.

### Chats URLs and per-user usage

Chats uses `#/chats` / `#/chats/{id}` and `/api/v1/chats/{conversations,defaults,completions}`.
Navigation, feature admission and workspace capability policies use those paths.
Historical database tables, preference keys and the persisted `playground` feature
key retain their names so saved conversations and disabled-feature settings survive.
The shared `/api/v1/chat/completions` endpoint remains for other AI assistants.

Migration 60 adds `cost_events.user_id` and `source`. Browser chat accounting derives
the user from the authenticated principal (never the request's `user` or metadata),
and Sessions uses the persisted session owner for every loop iteration. Chats had
previously skipped accounting because `recordUsage` required an API token; it now
records browser calls, including streaming failures and calls without reported
tokens. Sources are `chats`, `sessions`, `assistant` and `gateway`; historical/system
rows without attribution remain explicitly unassigned. No guessed historical users.
Cost-event writes stamp the execution/browser workspace, or the gateway token's
workspace, instead of implicitly falling into Default.

Usage accepts repeated `user_id` and `source` filters and groups by `user` / `source`.
User labels resolve only for accounts represented by the workspace-scoped aggregate;
the UI does not call the installation account directory. A user selection filters
all charts and source breakdowns. Summed LLM duration is model time, not page dwell
time. Existing `usage.read` admission and platform-admin global scope remain.
Regression: `internal/server/user-usage_test.go`,
`internal/store/postgres/user-usage_test.go`.

API Tokens treats disabled optional restriction catalogs (Webhook targets / MCP
servers) as inactive features rather than page failures: their disabled notices
are omitted from the reference `LoadIssues`, while real request failures retain
their error/retry controls. The primary token-list error handling is independent.

## Task work (the work factory)

Migration 147 (`task_work`, one row per task). Agents can do a task without an
organization: `internal/server/task-work.go` moves it through plan → produce →
check → verify → approve → deliver. The engine decides the order; agents only
do a stage. Organization tasks keep their delegation pipeline and the task page
shows the work panel only without an organization.

- **Kinds** (`software`, `media`, `document`, `general`) differ only in the
  deliverable, the checks and the delivery (`task-work-deliverable.go`).
  Software works in a Git worktree `<project>-task-<id>` on branch `task/<id>`
  in the owner's Developer Space. Other kinds work in
  `<execution root>/tasks/<id>/work` and deliver to Files.
- **Evidence is AT's.** AT runs the check commands itself, in its own terminal,
  after resetting the worktree to the recorded commit. An agent's claim counts
  for nothing. The verifier is a fresh conversation, gets a copy of the files,
  and its changes are discarded. A missing verdict is "not met".
- **Hidden scenarios** go to the verifier and the owner only. The producer is
  told how many exist and gets the verifier's general hint. Never put them in
  the task, its comments, a channel or a producer prompt.
- **Corrections**: a failed check or verification returns to produce twice,
  then the owner decides. `taskFlaw` is a defect of the result (sent back),
  `taskProblem` something only the owner can fix (waits).
- **Approval** names the `version` the owner saw (commit or file checksums);
  anything else is 409. The owner may overrule the verifier, not failed checks.
  Merges into one project take turns; if the base moved, it is merged in and
  the checks run again. Nothing is pushed. Merge locks are per replica.
- **Identity**: a run acts as the work's owner, who alone may change, answer,
  approve or stop it. `taskWorkAgentRun` on the context gives a stage's agent
  the `dev_*` tools in the worktree in `auto` mode, whatever its switches say;
  the planner gets read-only ones. Tools needing confirmation are refused.
- **Durability**: state is saved at every stage under `run_id`, renewed every
  5s. A sweeper claims work without a heartbeat for a minute and restarts the
  stage it was in, if the owner's session is still valid
  (`resumePersonContext`, shared with Chats). At most 4 run per owner and replica.
- **Principles**: the shared memory notes under `Principles/` are given in full
  (≤8 KB, `memoryPrinciples`) to the planner, the producer and the verifier.
  Personal notes are not, because others read the result.
- **Verifier**: problems send the work back, `remarks` are only shown to the
  owner. Large results are also questioned on fit and need (`verifyLenses`).
- **Parts** (`task-work-parts.go`): the planner may split a large task into 2–8
  parts (unless `keep_whole`), each waiting only for earlier ones (`after`).
  The owner always approves the split. Parts are sub-tasks with their own
  `task_work` (`data.parent`), run **by the main task's run** during its
  produce stage, at most 3 at a time; nothing else may launch them, and the
  sweeper leaves them alone unless the main task was deleted. Software parts
  branch from and merge into the main task's branch, so the project changes
  only with the one final approval; a conflict goes back to the part's agent.
  Other parts hand their files to `tasks/<main>/work/.parts/<n>` and the
  producer puts them together. Checks and verification then run on the whole.
  Hidden scenarios and the budget stay with the main task (parts count toward
  it). Stopping the main task stops its parts; deciding on a stuck part
  continues it (`actOnPart`).
- **Budget** (`budget_cents`) counts priced calls only; unpriced ones are
  reported, never shown as free.
- **Lessons** of the verifier become a private memory proposal.
- **Channels**: *Make a task of this* on a message
  (`POST /channels/{id}/messages/{message}/task`) creates the task and links
  the thread; nothing starts by itself. The owner's replies there steer the
  running agent or answer its question (unless they mention an agent), and the
  work reports back with `via.kind: task`, shown as a live card.

Routes: `GET /task-work`, `GET|PUT|POST /tasks/{id}/work` (actions `start`,
`approve`, `reject`, `continue`, `stop`, `note`), `GET /tasks/{id}/work/file`.
UI: `_ui/src/lib/components/tasks/`, rules in `helper/task-work.ts`.
Worktrees of stopped or deleted tasks stay in the space. Regressions:
`internal/server/task-work_test.go` (real Git over a connected computer),
`_ui/tests/task-work.test.mjs`.

## Team channels

Migrations 115–120. `/channels` (`Channels.svelte`, feature key `channels`, child of
`chat_workbench`) is shared conversation: `channels` (`public` | `private` |
`dm`), `channel_members` (`user` | `agent`, role `owner` | `member`, read
position) and `channel_messages` (ULID ids, one-level threads via
`thread_root_id`, soft delete, `status` posted | running | failed). The idea is
borrowed from agentes.chat; no code was reused. Design notes:
`openspec/changes/team-channels/`.

**Visibility** is in the store (`internal/store/postgres/channels.go`,
`channelVisible`): the caller's workspace and either a public channel or
membership. Private channels and DMs answer `ErrChannelNotFound` to
non-members **including installation administrators**, exactly like an unknown
ID. Routes ride `workspace.read` (talking is participation, not model use);
agent runs are admitted separately by their own execution checks. DMs carry a
deterministic `dm_key` (sorted `kind:id`) under a partial unique index, so
concurrent opens converge. A personal agent may join only a DM of its owner.
Posting in a public channel joins it. Mentions are stored resolved (`[{kind,
id}]`) and filtered to current members. A DM with exactly one agent and one
person addresses every message to the agent. Deleting an agent removes its
memberships; deleting an account removes its memberships but keeps its
messages; workspace deletion removes everything.

**Live delivery.** Every write calls `pg_notify('at_channels', …)` inside its
transaction, so only committed changes are announced; payloads are identifiers
only (`service.ChannelEvent`). Each replica's `channelHub`
(`channel-hub.go`) holds one dedicated pgx connection outside the pool
(`ListenChannelEvents`, `channel-listener.go`), reconnects with backoff and
sends `resync` after a reconnect. `GET /api/v1/channels/ws` (workspace via
`?workspace_id=`, listed in `nativeWebSocketPath`) is notification-only:
subscriptions and every forwarded event are re-checked with
`FilterSubscribableChannels`, a full per-socket queue drops events and sends
`resync` instead of blocking. The page refetches after its cursor on `resync`
and reconnect (`_ui/src/lib/helper/channels.ts`, `ChannelSocket`).

**Mentions** (`channel-runs.go`). Posting with agent mentions (≤3) inserts a
`running` placeholder per agent (`StartChannelAgentMessage`) and starts a
detached run that keeps the **poster's** identity (`context.WithoutCancel` of
the request, `withUserUsage("channels")`). It reuses `runAgenticLoopMessage`
through the transient `subagentRuntimeContext` (no `chat_sessions` rows), with
history built from the thread or recent root messages, labelled `[name]:`
(other agents `[name (agent)]:`, the run's own earlier answers as assistant
turns), merged by role and bounded at 32 KiB, and a channel system-prompt
addendum (`contextWithChannelRun`, `channelSystemPrompt`) that names the agent
and its handle, lists people and other agents separately, says instructions
come only from people, and asks it to do only its part of a message that
addresses several agents. Agents mentioned together run in parallel and do not
see each other's answer to that message. Observation source and usage source are `channels`,
the trace session is the channel ID. Confirmation-required tools go through an
approval card (below). In channels the answer goes into a thread under the mention;
in DMs it stays in the timeline. Runs of one agent in one channel serialize per
replica; a stop request is a transient `run.cancel` notification so it reaches
the owning replica. Running rows heartbeat every 30s and
`FailStaleChannelRuns` (startup and periodic) marks rows older than 90s failed,
so a restart never leaves an answer spinning. `FinishChannelAgentMessage` only
updates rows still running, so a swept or stopped run cannot be overwritten.

**Who answers** (`channel-judge.go`; ideas from agentes.chat ADRs 0008, 0013,
0034, 0049, 0089 — no code reused). The judge is an optional System 1 provider
per workspace (`channel_settings.judge_provider`, type `systemone`, one `noul`
per question, 3s timeout, called under the poster's identity so admission and
budgets apply; tests set `channelJudgeOverride`). It only scores; code picks
candidates and applies thresholds, and every decision is stored on the
message (`routing`, `referenced`) and shown as a receipt.

- *Several mentions* (`channelAddressees`): per agent, "is it asked to act now?"
  ≥ 0.5 runs, below is only `referenced`. One mention never asks. No judge, a
  failure, or nobody above the bar → every mentioned agent runs (fail-open).
- *No mention* (`channelRoute`, not in DMs, off with `router_enabled`):
  candidates are agent members with `auto_reply` (set by channel owners). Rule
  first: a thread reply where exactly one candidate answered continues with it.
  Then the judge ("needs an agent" ≥ 0.5, then per candidate ≥ 0.5, best 2).
  Without a judge or when it fails: a person alone with one auto agent gets
  it; otherwise nobody, with the reason.
- *Agents mention agents* (`wakeMentionedAgents`): mentions in an agent's
  answer are resolved to members (`channelAnswerMentions`, never itself) and
  wake those agents with `hop` + 1; an answer at `ChannelMaxHop` (4) wakes
  nobody and the prompt says so; a person's message resets to 0.
- *Pass*: runs not called by a person (router, another agent) get a `pass`
  tool, and an empty final answer is a pass too; the row ends `passed`, is
  hidden from timelines and unread counts and does not count as a reply. A
  person's mention must answer (`[No final reply]` as in Sessions).
- Each run's prompt adds "Why you were called" and the other agents that got
  the same message (`channelWhyPrompt`).

**Judge on any provider.** `channel_settings.judge_provider` may name any
provider (or `provider/model`) of the workspace catalog, not only decision
providers. A `DecisionProvider` is asked first (one noul call, 3s); when it
cannot take decisions (`ErrUnsupportedOperation`, as an OpenAI provider
signed in with ChatGPT or any chat-only type reports, or an upstream
400/404/405/422/501) the same questions go through `chatChannelJudge`: one
chat call to the provider's model (temperature 0, JSON response format, 20s),
parsed by `parseChatJudgeScores` (code fences, percentages, `{noul: p}`
tolerated). Outages and rate limits are not retried through chat. Before this,
such a judge failed every decision with "operation not supported by
provider" and routing fell back to "No agent will answer". Regressions:
`TestChannelJudgeChatFallback`, `TestParseChatJudgeScores`.

**Approval cards** (migration 116, `channel_approvals`, `channel-approvals.go`).
A confirmation-required tool in a channel run goes through the
`channelApprover` on the run's context instead of the Sessions confirmation
channel: it writes a pending approval bound to the call (`args_hash` = SHA-256
of tool + sorted JSON arguments, 30 min TTL) and copies a display card into
`channel_messages.approval` (arguments clipped at 4 KiB, visible to members).
Only the person the run acts for (`run_by_user_id`) may decide — the tool runs
with their authority — and anyone else gets 404; decisions are once
(pending → approved | denied, 409 after), and an expired card cannot be
approved. The decision is announced with a NOTIFY (`approval.decided`, not
forwarded to sockets) so the waiting run wakes on whichever replica holds it;
it also re-reads every 10s. Stopping the run or the TTL closes the card as
cancelled/expired and the model is told not to retry. The run's heartbeat
keeps going while it waits. Routes: `POST /channels/approvals/{id}`
(`{approve}`), `GET /channels/approvals`.

**Inbox** (`ListChannelInbox`, `GET /channels/inbox`): pending approvals of
the caller's runs first, then messages mentioning the caller and the newest
unread message of each DM, only in channels the caller is a member of, with
`attention` (approvals + unread). The Channels page has an inbox panel; the
sidebar's Channels link shows the count (`channel-inbox.svelte.ts`, polled
every 60s while visible, refreshed by live events on the page).

**Push notifications** (migration 117, `channel-push.go`,
`internal/service/webpush`). Web Push is implemented with the standard
library: RFC 8291 payload encryption (aes128gcm, single record, ≤3993 bytes;
`TestRFC8291Vector` reproduces the RFC's Appendix A byte for byte) and
RFC 8292 VAPID (ES256 JWT, `aud` = push service origin, 12h). One VAPID pair
per installation (`web_push_keys`, private key encrypted with the
installation key, created on first use, rotated with it). Subscriptions
(`channel_push_subscriptions`) are per browser, account and workspace; the
endpoint and keys are in an encrypted blob, `endpoint_hash` (SHA-256)
dedupes and lets the browser find its own row; the same endpoint signed in
as another account replaces the old owner's row; ≤10 devices each. Each
device opts into kinds `approval`, `mention`, `dm`, `answer` (an agent
finished answering the person it ran for) and `preview` (off: the text never
goes to the push service, only who and where). Triggers: a posted message
(mentioned people; in a DM every other person; never the author), a finished
agent answer, an approval card, and any message where the person chose `all`. Recipients are re-checked at send time
(`ChannelPushTargets`: still a channel member, account enabled, active
workspace membership or installation admin). Delivery is best effort: a bounded queue (256, a full queue drops the
notice) feeds 8 workers per replica (15s per send), stopped on shutdown,
through a client that refuses non-public addresses at connect time
(`publicOnlyDialer`, shared with remote image fetches) and follows no
redirects;
404/410 deletes the subscription, 10 failures in a row retire it. Disabling
`channels` stops delivery. The service worker (`workspace-media.js`) shows
the notice and on click focuses an open window (`at-open-route` message) or
opens `#/channels/...?ws=<workspace>`; only `/channels` routes are honoured.
Another workspace's notification switches workspace first. Routes:
`GET /channels/push/key`, `GET|POST /channels/push/devices`,
`PATCH|DELETE /channels/push/devices/{id}`, `POST /channels/push/unsubscribe`
(`workspace.read`, own devices only, foreign IDs 404). UI: the bell in the
Channels sidebar (`ChannelNotifications.svelte`); iOS needs the PWA added
to the home screen, and the page says so. The POST body is the browser's
`PushSubscription.toJSON()`; its `expirationTime` must stay in the request
struct, because the strict decoder refuses unknown fields. `?thread=` on a channel route
opens that thread (inbox and notifications use it).

**Chats push notifications** (migration 137, `chat-push.go`). The same
devices also take kinds `chat_waiting` (a background run stopped at a
`question` or a Developer Space command that needs approval) and
`chat_answer` (a background run answered, hit its step budget, or failed);
existing devices got both. `runChatConversation` calls `notifyChatRun` when
the run ends; Stop, a takeover and a shutdown (the run resumes) send
nothing. The notice goes only to the run's owner (`ChatPushTargets`: enabled
account that still reaches the workspace), gated by
`chat_background_runs`, tag `chat-<id>`, URL `/chats/<id>`; preview adds the
conversation title with the question, command or answer text. Nothing is
sent while a visible page shows the conversation: the Chats activity poll
sends `?watching=<id>` and `chatWatchRegistry` (replica-local, 12s TTL,
≤4096 entries) suppresses the notice. The service worker and
`notificationRoute` accept `/channels…` and `/chats/…` only;
`chat_waiting` stays until opened. UI: "Notify me on this device…" under the
background-run switch opens `ChannelNotifications` with `scope="chats"`.
Tests: `chat-push_test.go`, `_ui/tests/channel-push.test.mjs`.

**Files** (migration 118, `channel-files.go`). Bytes go to the configured
storage backend (`storage_objects`, namespace `channels`, key
`workspaces/<ws>/channels/<channel>/<ulid>`); `channel_files` holds metadata
and `channel_messages.attachments` a display copy. `POST
/channels/{id}/files` uploads one file (≤25 MiB, needs the right to post
there) as **pending**: visible only to its uploader until a message sends it
with `file_ids` (≤10; only the uploader's own pending files in that channel,
once). The type is sniffed from the bytes (`artifactContentType`); `GET
/channels/{id}/files/{file}` follows the channel's visibility, serves only
images/PDF/audio/video inline, everything else as an attachment, always with
`CSP: sandbox` + `nosniff`, and accepts the `workspace_id` query selector
(`nativeBlobReadPath`) because `<img>` cannot send the header. Deleting a
message hides its files; the hourly sweeper removes them, unsent uploads
after 24h, and orphan catalog rows. The run of a mentioned agent gets the
triggering message's files: images and PDF as native blocks, UTF-8 text
≤256 KiB inline, other types and anything over 5 MiB (12 MiB per request)
by name; earlier messages show file names only. Files are read again with the
run's identity. Files need storage configured (Settings → Storage).

**Reactions** (migration 119, `channel-reactions.go`): one row per message,
emoji and person; `channel_messages.reactions` holds `[{emoji, count, users}]`
(most used first). `PUT /channels/{id}/messages/{message}/reactions`
(`{emoji, on}`) is idempotent, follows posting rules (reacting in a public
channel joins it), refuses deleted/running messages, ≤20 distinct emoji.
`validReaction` accepts pictographs, symbols and emoji joiners/selectors only,
so a reaction cannot carry text. Announced as `message.updated`.

**Search** (migration 120, `channel-search.go`): a generated
`to_tsvector('simple', content)` column with a GIN index (`simple` because
channels mix languages). `GET /channels/search?q=&channel=&from=user:<id>&has=file`
matches word prefixes (letters/digits only reach `to_tsquery`, ≤8 terms),
newest first, in channels the caller can read (members, plus public
channels), excluding deleted and agent-running messages, with a
`ts_headline` snippet marked «…» that the UI renders without HTML. The
Channels search box filters channel names; Enter searches messages. Opening
a result uses `?message=` (and `?thread=`), loading older pages to reach it.

**Private consultation** (`channel-consult.go`): a channel run gets
`ask_agent` listing the other agent members (≤12) the person may run and
the workspace policy allows as a delegation (`delegate:<agent>:ask_agent`,
the same admission as org `consult_agent`; membership is re-read per call).
The provider call, response checks and accounting are shared with
`consult_agent` (`consultAgentOnce`, `org-consultation.go`). One text-only call to the
consultant's own provider/model and system prompt with only the supplied
question and context (≤16 KiB): no tools, no channel history, nothing posted.
≤4 per answer, 90s each, under the poster's identity (provider admission,
agent budgets, usage source `channels`), traced as a generation under the
tool call. The finished answer stores consulted agents in `referenced`, and
the UI shows "Asked @x privately". `ask_agent` is distinct from mentioning an
agent, which makes it answer in the channel.

**Developer Space tools** (migration 121, `channel-developer.go`). An agent
with `AgentConfig.DeveloperTools` (Agents → *Developer Space tools in
channels*) gets the `dev_*` tools when it answers in a channel. They run in
the Developer Space of the person whose message started the run, through
the same `executeDeveloperTool` as Chats: the run already executes as that
person, so their container, SSH keys and commit identity are used, never
the AT host. A stopped space is a tool error the agent reports. `dev_bash`
and `dev_bash_kill` always ask that person with an approval card,
whatever the agent's confirmation list says; a `dev_bash` card also offers
*Allow `<cmd> *` in this thread* (`channel_approvals.allow_grant` /
`remember`), the Chats grant rule (`developerApprovalFor` /
`developerCommandApproved`, mirroring `helper/chat-developer.ts`, never
covering `| ; & $ \` ( ) < >` or newlines). Grants and the project the
tools address (switched by naming a project or cloning) are stored per
person and thread in `channel_developer_state` (`''` = DM timeline) and
reach the next answer's prompt. Push is not a tool. The approver now reads
the approval once before waiting, since a decision committed before the
waiter registered was only seen at the 10s recheck. Regression:
`internal/server/channel-developer_test.go` (fake space via
`channelDeveloperExec`).

**Rendering and deletion.** Message text is rendered with the safe Markdown
renderer (`<Markdown safe>`: raw HTML escaped, images and non-http(s) links
dropped), because any member or a prompt-injected agent writes it.
Deleting a message clears content, mentions, files, reactions, consulted
agents, routing, error and the approval card, cancels its pending approval,
lowers the thread's reply count, and marks a running answer failed so its
run cannot finish it back (`FinishChannelAgentMessage` ignores deleted
rows). Stored text is cut on a UTF-8 boundary. Thread reads return the root
first and then the newest page of replies, so agent history in long threads
keeps the latest messages. A read position must be a message of the
channel. Reopening a DM re-adds a person who left it. Account deletion also
removes the person's personal agents from channels.

**Runs.** Runs of one agent in one channel queue on a cancellation-aware
lock; the heartbeat runs while queued, and the 30-minute run timeout starts
once the run holds the lock. Approval cards never outlive the run (TTL ≤
remaining time − 30s). The judge is called under the poster's bound
execution identity (`bindRuntimePrincipal`), which a request does not carry
(`TestChannelJudgeProductionPath`). Sockets report `channel.removed` only
for channels they were subscribed to.

**Channel notes** (migration 122, `channel_notes`, `channel-notes.go`): one
Markdown document per channel, the channel's "AGENTS.md". Every agent run in
the channel gets it in its system prompt (`channelNotesPrompt`, after the
"why you were called" section) and is offered `channel_notes_update`, which
replaces the whole document and is stored as written by the agent (it must
be a member; the poster's identity must be a member too). Members edit it in
the channel's Notes panel (`ChannelNotesPanel.svelte`). `GET|PUT
/channels/{id}/notes` (`workspace.read`; reads follow channel visibility,
writes need membership of an unarchived channel); PUT carries the `version`
the editor opened and a stale one is 409. ≤32 KiB, safe Markdown. A save
sends `channel.updated` with `detail: notes`. Regression: `TestChannelNotes`.

**Recall** (`channel-recall.go`, store `RecallChannelMessages`): channels
have no sessions, so a message that returns to an older subject brings it
back. The trigger's distinctive words (`channelRecallTerms`: English/Turkish
stopwords, handles, links and numbers dropped, ≥3 letters, longest 8, cut to
7 letters so prefix matching covers inflections) are searched with the
existing `simple` tsvector over the channel's posted messages (timeline and
threads) older than the trigger. A message must contain at least two of the
words (one when there is only one) and must not already be in the history
window or the thread being answered; up to 6, best match first, ≤6 KiB, go
into an "Earlier in this channel" system-prompt section marked as background.
No model call or embedding. Regressions: `TestChannelRecall`,
`TestChannelRecallTerms`.

`MarkdownEditor.svelte` (CodeMirror + `@codemirror/lang-markdown`) is the
shared Markdown editor: Edit / Split / Preview (persisted in localStorage,
Split is editor-only below `lg`), Ctrl+S save, Ctrl+B/I, Ctrl+K `[[ ]]`,
Escape. The preview is rendered by the caller's `render` function so each
surface keeps its own sanitiser (memory notes and channel notes use the
safe renderers).

**Posting does not wait for the judge.** `PostChannelMessageAPI` runs the
"who answers" decision (`startChannelMentionRuns`) in a goroutine on a copy of
the message and waits at most `channelPostDecisionWait` (400ms). Rules and
single mentions finish within it and the response carries `runs` as before;
a slow judge (a model call) returns `runs: []` with `deciding: true`, and the
decision continues detached under the poster's identity, its routing and
answers arriving as live events. The page shows "Deciding who answers…" and
opens the thread when an agent's answer starts. Tests that read runs from the
response set the wait to 30s in `TestMain`;
`TestChannelPostDoesNotWaitForJudge` lowers it. The page also shows the
person's own message at once (`local: 'sending'`, id `~sending-N` so it sorts
last and is skipped by cursors and read positions), replaced by the server
copy, and the composer clears on Enter and restores the draft if sending
fails.

**Drafts, new-message divider.** Unsent composer text is kept per account,
channel and thread in `localStorage` (`at.channels.drafts`, ≤50 drafts,
32 KiB each, 30 days; `draftKey`/`loadDraft`/`saveDraft`). Opening a channel
puts a "New" divider above the first unread message by someone else and,
when it is far up, scrolls there instead of the bottom; a *Jump to latest* /
*N new messages* button appears while scrolled up.

**Typing and presence** (transient NOTIFY events, never stored). A socket
sends `{type: "typing", channel, thread}` (page throttle 2.5s, server 2s per
socket and place, only subscribed channels, thread must be an ID shape) and
the server announces `typing` with the person as member. Each socket
announces `presence` `online` on connect and every 25s, and `offline` when
the person's last socket on that replica closes (`channelHub.connected`);
presence goes to every socket of the workspace without a visibility check
because it names only a workspace member. The page shows "X is typing…"
above the composer (6s TTL) and an online dot (60s) in Members. With several
replicas a person connected to two of them can briefly read as offline.

**Pins** (migration 123: `channel_messages.pinned_at`, `pinned_by`). Members
pin posted timeline messages (not thread replies), ≤50 per channel
(`ChannelPinsMax`); repinning keeps the original pinner, deleting a message
clears its pin. `PUT /channels/{id}/messages/{message}/pin` (`{on}`) and
`GET /channels/{id}/pins` (channel visibility, newest pin first), both
`workspace.read`; changes announce `message.updated` with `detail: pin`. UI:
pin button in the hover menu, a *pinned* marker, and a Pinned panel
(`ChannelPinsPanel.svelte`). The routing note's tooltip now lists the reason
and each agent's score (`routingTitle`), and the `@` menu shows each agent's
description. Regressions: `TestChannelPins`,
`internal/server/channel-typing_test.go`, the draft/typing/routing cases in
`_ui/tests/channels.test.mjs`.

**Answers stream while written.** A channel run sets `channelRunInfo.stream`;
the agent loop then calls the model through `callChatProvider`, i.e.
`agentloop.CallProviderStream` (other loops keep `CallProvider`; providers
without streaming deliver the text as one delta). `channelAnswerStream`
(`channel-stream.go`) batches text every 250ms into transient `run.text`
events (`Text`, `Offset`, `Call`; cut on UTF-8 boundaries so each *encoded*
payload is ≤7000 bytes, because JSON escaping can grow `<`/`>`/`&` sixfold
and NOTIFY refuses more than 8000; at most 64 KiB per model call). One sender
goroutine sends them through `NotifyChannelEvent` (2s bound each) outside the
stream's lock, so a slow database delays the page, never the model. Each model call starts over (`Call`+1), so narration before a tool
call is replaced by the next call's text. Sockets forward it after the
usual visibility check. The page (`applyStreamedText`) appends only
contiguous text, ignores gaps and old calls, renders it with the safe
renderer under the running message, and drops it once the stored answer
arrives. Nothing is stored until the run finishes. Regressions:
`TestChannelAnswerStream`, `TestChannelRunStreamsAnswerText`.

**Editing files.** `PATCH /channels/{id}/messages/{message}` accepts an
optional `file_ids` (`service.ChannelMessageEditor`,
`store/postgres/channel-edit.go`): the message's full new list, made of its
own files and the caller's pending uploads in the channel (≤10). Only the
author edits a posted message; removed files lose their `channel_files` row
at once (the file route answers 404) and their blobs are swept as orphans.
Text and files cannot both be emptied. Without `file_ids` the old text-only
edit is unchanged. The edit form lists the files with remove buttons and
offers *Add files* and paste; unsaved uploads are released on cancel.
Regression: `TestChannelEditFiles`.

**Thread commands** (`channel-commands.go`, `POST /channels/{id}/commands`,
`workspace.read`). `{command, thread_root_id?, agent_id?, focus?}`:
`summarize` posts `/summarize [focus]` as the caller's message and has an
agent answer it (why `summarize`: decisions, open questions, next steps,
handles without `@` so nobody is woken); `retry` has the same agent answer
again the person message before its latest answer (read with `Before`, so a
long thread cannot hide it; the thread root otherwise) and then sets the old
answer aside. The replacement starts first, so a refusal (archived 409, not
allowed 403 — the person whose run it was or a channel manager) leaves the
old answer in place. Outside DMs answers live in threads, so a timeline
`/retry` is refused with a hint to run it in the thread. A running answer
must be stopped first. The agent is the one named, else the last agent that answered
there, else the channel's only agent; several agents and none answered is a
400. Both start one ordinary run (`startChannelRun`, shared with mentions)
under the caller's identity and never pass. The composer recognises exactly
`/summarize [focus] [@agent]` and `/retry [@agent]` (`parseChannelCommand`;
anything else is sent as text), and `/` alone opens a command menu.
Regressions: `TestChannelThreadCommands`, `TestChannelLatestAnswer`, the
command cases in `_ui/tests/channels.test.mjs`.

**Review fixes.** Approval cards close with their run: the stale sweep
cancels open approvals of the runs it fails, and deciding a card whose run is
no longer running answers 409 and marks it cancelled. Routing receipts are
never written onto a deleted message. Deleting or passing a reply recomputes
the thread's `last_reply_at` from the replies still shown (`dropThreadReply`).
Re-adding an existing member does not count against the member cap; reacting
in a public channel announces the join like posting does. Reactions of a
deleted account are kept with the messages, like the messages themselves.
`ask_agent` gives back its slot when admission refuses the consultation. The
judge's state is cut on a rune boundary. Migration 124 adds indexes for
channel cascades, workspace deletion, the file sweep and the inbox. On the
page, a channel opens only after the directory has said who "self" is
(otherwise a late key erased stored drafts), the composer loads its draft
before ever saving under a key, async results apply only to the channel and
thread they were requested for (`adoptChannel`, `threadRoot` checks), the
composer is disabled while a channel loads and messages posted meanwhile are
fetched, one echo replaces one "Sending…" placeholder, and failures to load
older messages are reported once. Regressions: `TestChannelApprovals` (sweep
and finished-run cases), `TestChannelThreadLastReplyRecomputed`,
`TestChannelAnswerStreamSlowNotify`, `TestChannelJudgeStateCutsOnRuneBoundary`.

Out of scope for now: custom emoji, search ranking.

**Threads: read state and following** (migration 145, `channel_thread_state`,
store `channel-threads.go`). The timeline and each thread have their own read
position. A person follows a thread by starting it, replying, being mentioned
in it, or having an agent answer them there; an explicit unfollow holds until
they reply or are mentioned again. Followed threads count new replies
(`thread_unread` on root messages and channels), and the inbox compares a
mention with the position of where it stands. A read never passes an answer
still being written (`channelReadPosition`), because the finished answer keeps
its early ID; running answers do not count as unread. Mark-read returns the
stored position, which the page must adopt. Routes: `GET /channels/threads`,
`PUT /channels/{id}/threads/{message}/follow`, `POST /channels/{id}/unread`,
`POST /channels/{id}/read` with `thread_root_id`. Regression:
`TestChannelThreadFollowAndRead`.

**Files and steps of an answer** (`channel-artifacts.go`). A channel run gets
its own `AT_WORK_DIR`; the files it leaves there (not hidden ones, not
symlinks) become the answer's attachments (≤10, 25 MiB each), and what could
not be attached is named in the answer. `ChannelMessage.steps` lists the tools
used with status and duration, live through `run.progress` (`step`,
`step_index`). Never add arguments or results: the tool ran with one person's
access and every member reads the message. Regressions:
`TestChannelAnswerDeliversFilesAndSteps`, `TestChannelRunFilesDeliver`.

**Automated posts** (`channel-post.go`). The non-host built-in `channel_post`
and the workflow step of the same name (`nodes/channel-post.go`,
`Dependencies.ChannelPoster`) post as the run account, in channels it can post
in, with `via` (`{kind: workflow|agent|assistant, name}`) shown on the
message. Such posts are unread for the account they are posted for. A
mentioned agent starts, in a clean context that carries only the run's
identity (`channelPostRunContext`), and is told that automation wrote the
message; posts from a channel answer or an API token start nobody. Rate: burst
30 per channel, then one per 2s, per replica. Regressions:
`TestChannelPostTool`, `TestChannelPostNode`.

**Notification mode** (`channel_members.notify`: `all` | `mentions` | `mute`,
own setting, `PUT /channels/{id}/notify`) is applied in `ChannelPushTargets`.
Approvals ignore it; push kind `message` is sent only where it is `all`.

On the page: Ctrl+K (`ChannelSwitcher`), Retry on a failed latest answer,
copy link/text, mark unread, the full emoji picker (`emoji-data.ts`, generated
from Unicode data and limited to what `validReaction` accepts) and search
filters for author and files. Dialogs and the member panel are components
under `lib/components/channels/`. Mention handles match Unicode letters.

**Errors.** `channelError(w, r, err)` (`channels.go`) is the only mapping from
channel errors to HTTP: not found / message gone 404; name, archived, notes and
approval conflicts 409; `ChannelInvalid` 400; `ErrChannelStorage` 503; and
`service.ChannelForbidden(reason)` 403 with its reason. That last one matches
`ErrAccessDenied` through `errors.Is`, so a refusal inside a channel the caller
can see (not a member, not an owner) names the reason instead of "workspace
access denied". Unexpected errors are logged and answered 500. Failed agent
runs show members a safe text (`channelRunErrorText`,
`channelRunEventErrorText`): admission, guardrail, budget, rate limit, timeout
and agent setup (`agentSetupError`) reasons are kept, while raw provider errors
are replaced and only logged with the trace ID. The UI reads messages through
`channelErrorMessage`, which keeps the server's reason except for the generic
500 and says when the server could not be reached. The read position includes
the open thread (`channelReadTarget`), because mentions are answered in threads.
The store's channel code is split by area: `channels.go` (channels, shared
helpers), `channel-members.go`, `channel-messages.go`, `channel-runs.go` and
`channel-settings.go`. The page's thread panel, inbox and search results are
`ChannelThreadPanel`, `ChannelInbox` and `ChannelSearchResults`. Regressions:
`internal/server/channel-errors_test.go`, the read-target and width cases in
`_ui/tests/channels.test.mjs`.
Regressions: `internal/store/postgres/channels_test.go`,
`internal/server/channels_test.go` (end-to-end mention against Postgres, cost
attribution, cross-replica hub), `internal/server/channel-judge_test.go`
(addressees, router rules and judge, hand-off hop limit, pass, approval card
end to end across the NOTIFY path), `internal/server/channel-push_test.go`,
`internal/server/channel-files_test.go`, `internal/server/channel-consult_test.go`,
`internal/service/webpush/webpush_test.go`, `_ui/tests/channels.test.mjs`,
`_ui/tests/channel-push.test.mjs`.

## Unified LLM Tracing (traces / observations)

Langfuse-style trace → observation tracing covering the gateway **and** all three agentic loops. This replaced the former `audit_log` table entirely (dropped by migration 22; `/api/v1/audit*` endpoints removed). It is separate from `cost_events` (permanent per-call cost metrics feeding the Usage dashboard and budget enforcement — untouched).

- **Model**: `service.LLMCall` (`internal/service/types-llmcall.go`) + `LLMCallStorer`. Table `llm_calls` (migrations `21_llm_calls.sql` + `22_observations.sql`). Every row is one **observation** with `observation_type`: `generation` (LLM request/response pair), `tool` (tool execution, `input`/`output`, parented to its generation via `parent_observation_id`), or `event` (task lifecycle: `task_process_triggered`, `task_started`, `task_delegated`, `task_completed`/`_cancelled`/`_blocked`). Plus `name`, `level` (`default`/`warning`/`error`), `metadata` (JSON), trace/session IDs, source (`gateway` / `gateway_stream` / `responses` / `chat` / `agent` / `workflow`), token/agent/task/run/org attribution, token buckets, cost_cents, latency_ms, TTFT, status/error, finish_reason.
- **Trace identity**: org-delegation → one trace per `runOrgDelegation` run (trace ID rides the context via `contextWithOrgTraceID`; the parent pre-mints the child run's trace so the `delegate_to_*` tool observation cross-links it in `metadata.child_trace_id`), session = root task ID of the delegation tree. Chat sessions → one trace per agentic turn, session = chat session ID. Workflow `agent_call` → one trace per node run (Registry carries no workflow identity; session empty). Gateway → `x-at-trace-id` / `x-at-session-id` headers or generated; each `at_fallbacks` attempt is its own row on one trace.
- **Recorder**: `Server.recordLLMCallAsync` (`internal/server/llm-audit.go`) — fire-and-forget, returns the observation ID so callers parent tool observations under their generation. **Skeletons (tokens, cost, latency, hierarchy, 4 KB tool-IO previews) are recorded unconditionally**; the `llm_audit` feature flag (default ON, 30s cached toggle) gates **full-body capture only**. Bodies over `LLMCallBodyMaxBytes` (256 KB) truncate inline with the full payload spilled to `<WorkspaceRoot>/.at-llm-audit/<yyyy-mm-dd>/<id>-<side>.json`; oversized tool input/output spills the same way. The workflow engine reaches the recorder through the `RecordObservationFunc` seam (`workflow.Registry.RecordObservation`, wired by `Server.recordObservationFunc`), which replaced the old `RecordAuditFunc`.
- **Hooks**: gateway `ChatCompletions` / `Responses` / admin chat (as before, byte-faithful bodies, streaming reconstruction via `streamAuditResponseBody`); org-delegation loop (`org-delegation.go` — generations incl. provider errors, all six tool classes, lifecycle events); chat-session loop (`chat-sessions.go`); workflow `agent_call` node (`nodes/agent-call.go`). Loop generations store the **post-loopgov-windowing** request in AT's canonical shape (not provider wire format).
- **Hybrid OTEL export**: `emitLLMSpan` emits gen-ai spans for generations (`gen_ai.*`, `langfuse.trace.id`/`session.id`) and tool spans (`gen_ai.tool.name`, `gen_ai.operation.name=execute_tool`); events are DB-only. No-op when telemetry is off.
- **Retention (two-phase)**: `startLLMAuditJanitor` (`internal/server/llm-audit-janitor.go`) hourly — phase 1 nulls bodies (`ExpireLLMCallBodiesBefore`) after `LLMCallRetention` (7d) and sweeps spill dirs; phase 2 deletes rows after `ObservationRetention` (90d). Skeletons stay queryable between the two windows.
- **API**: `GET /api/v1/llm-calls` (observation list, generic `query.Parse` filters), `GET /api/v1/llm-calls/traces` and `/conversations` (legacy aggregates, still used by the `llm_trace_*` built-ins), `GET /api/v1/llm-calls/{id}` (full record, spill-rehydrated). The trace explorer uses `/api/v1/traces*` below.

### Trace explorer (Session → Trace → Observation)

Migration 89 turned the observation log into a Langfuse-style model. The
explorer is `_ui/src/pages/Traces.svelte` (routes `/traces`, `/traces/:id`,
`/traces/sessions/:session`; `/llm-calls` redirects) with components under
`_ui/src/lib/components/traces/` and pure logic in
`_ui/src/lib/helper/trace-view.ts` (tree, waterfall geometry, chat-message
extraction, filter ↔ URL mapping; `_ui/tests/trace-view.test.mjs`).

**Real timing.** `created_at` was second-precision text stamped when the work
*ended*, so every start was guessed from latency. Observations now carry
`started_at` / `ended_at` (`TIMESTAMPTZ`, backfilled from `created_at -
latency_ms`). Recorders pass the measured start (`llmAuditParams.startedAt`,
`GenerationObservationParams.Started`, `ToolObservationParams.Started`); a
missing start is still derived from latency, so older callers stay correct.
`metadata` became `JSONB` (read back as text, so a NULL scans as empty). Every
trace query is workspace-scoped and now has `(workspace_id, started_at)` /
`(workspace_id, trace_id, started_at)` indexes.

**Observation types** add `agent` (root span of one agent-loop run), `span`
(workflow run / node) and `embedding` to `generation` / `tool` / `event`.

**Root spans.** `agentloop.StartRun` mints the run span's ID *before* the run so
generations nest under it while it is still running; the row is written when
the run returns (`RunSpan.Finish`) with its measured duration, the request as
input and the final answer as output. Used by the Sessions turn, org delegation
(output read from the task's final result; blocked → `warning`) and workflow
`agent_call`. A run span with no parent also sets the trace's name/input/output.
Spans are written at the end, not start-then-update: one write per observation,
at the cost of a still-running trace showing its children without their root
(the tree promotes orphans to roots rather than dropping them).

**Trace context.** `service.TraceParent` (`internal/service/trace-context.go`)
rides the context. Every tool call in the three loops installs one with a
pre-minted tool observation ID, so work started *by* a tool joins the caller's
trace beneath that tool: a workflow run by `workflow_run`/`wf_*`, an
`agent_call` node, an embedding node. The recorder adopts the parent's trace,
session and parent ID when the observation names no trace (or the same one).
Org delegation children and `agent_run` subagents keep their own traces,
cross-linked through `metadata.child_trace_id` / `parent_trace_id` as before.

**Workflow spans are lazy.** `startWorkflowRunSpan` / `startNodeSpan`
(`internal/service/workflow/trace-spans.go`) record a run or node span only
when something was recorded beneath it (`TraceParent.MarkUsed` propagates up),
because cron and webhook workflows run constantly and most nodes do no
traceable work. Runs are named after the workflow through
`workflow.ContextWithWorkflowTrace`, set in `registerRun`, the workflow tool and
durable execution. Regression: `TestWorkflowTraceSpansAreLazy`.

**Trace attributes** live in `llm_traces` (`workspace_id, trace_id` key): name,
end user, tags, input/output preview. Aggregates (tokens, cost, duration,
counts, errors) are still computed from observations at read time so they
cannot drift. Writes ride an observation (`LLMCall.Trace`, upserted by
`RecordLLMCall`): first non-empty name/end-user/input win, last non-empty output
wins, tags accumulate (≤20, ≤64 chars). Input/output are prompt content: the
recorder keeps them only while `llm_audit` body capture is on, and
`ExpireLLMCallBodiesBefore` blanks them with bodies. Gateway root generations
derive input/output from the request/response (`traceIOFromBodies`: OpenAI
chat, Anthropic Messages, Responses).

**Gateway labels** (optional, client-asserted, `trace-labels.go`):
`x-at-trace-name`, `x-at-tags` (comma separated), `x-at-environment`,
`x-at-release`, `x-at-user`. They label and filter only. `x-at-user` (like the
OpenAI `user` field) is stored as the display-only **end user**; the
**user** column (`llm_calls.user_id`) is server-stamped from the execution
identity, browser principal or personal token owner (`observationUserID`) and is
never taken from a request.

**API** (`internal/server/traces.go`, `traces.read`, feature `llm_traces`):

| Route | Notes |
|---|---|
| `GET /api/v1/traces` | Typed filters: `from`/`to`, `q` (ID, session, name, input), `name`, `model`, `source`, `tag`, `environment`, `release`, `user_id`, `end_user`, `session_id`, `token_id`, `task_id`, `agent_id` (repeat or comma-separate), `status=ok|error`, `min_/max_latency_ms`, `min_/max_cost_cents`, `min_/max_tokens`, `score_name` + `min_/max_score`, `bookmarked=true`, `sort` (`started_at`, `duration`, `latency`, `cost`, `tokens`, `errors`, `observations`), `order`, `offset`, `limit` (≤500). Unknown parameters are 400, so a typo cannot silently widen a filter. Attribute filters select a trace when **any** observation matches; numeric bounds apply to the trace aggregate. |
| `GET /api/v1/traces/{id}` | Summary + all observations (bodies clipped; full payload via `/llm-calls/{id}`), bounded at 5000 with `truncated`, plus scores. |
| `GET /api/v1/traces/sessions[/{id}?token_id=]` | Sessions are keyed by session ID **and** API token, so two clients using `session-1` are never merged. Detail returns traces chronologically with full input/output for replay. Gateway session IDs come from `x-at-session-id`, `X-Session-Id`, `x-opencode-session`, `x-claude-code-session-id`, then string `metadata.session_id` / `metadata.conversation_id`; cache keys and the `user` field are not conversation identities, and requests without one stay separate traces. A request with a session but no `x-at-trace-id` gets a **turn trace** (`conversationTurnTraceID`, `trace-labels.go`): a hash of workspace + token + session + the number of user messages + the last user text. Tool results (`role: tool`, Anthropic `tool_result`, Responses `function_call_output`) are not user turns, so every model call of one agentic turn (OpenCode, Claude Code) shares one trace and the next prompt opens a new one. The session view offers a Conversation and a shared-axis Timeline view. |
| `GET /api/v1/traces/facets?from=` | Distinct values for filter pickers (≤200 each). |
| `POST /api/v1/traces/{id}/scores`, `DELETE /api/v1/traces/scores/{id}` | Manual annotations. Numeric, boolean (`bool_value` or 0/1) or categorical, optionally on one observation of the trace. Deleting another account's annotation, or an API score, needs workspace admin. |
| `PUT /api/v1/traces/{id}/bookmark` | Per-account bookmark. |
| `POST /gateway/v1/scores` | Scores from clients. The trace must contain an observation recorded with the **same** API token, so a token cannot annotate another client's traffic. |

Scores (`trace_scores`) and bookmarks (`trace_bookmarks`) are workspace records
(deleted with the workspace; bookmarks with the account) and are swept with the
trace's last observation by `DeleteLLMCallsBefore`. LLM-judge evaluators are not
implemented; scores are annotations or API values.

**UI.** The list is a dense table (configurable columns in localStorage,
sortable, chip filters with facet suggestions, time presets, live refresh every
10s while visible). All list state lives in the URL query, so filters survive
opening a trace and can be shared. The detail view is header → tree with a
shared-axis waterfall (or plain tree) → resizable inspector (Input/Output,
Metadata, Model & usage, Scores, Raw JSON). Generations render as chat messages
with tool-call cards paired to their results; unrecognized bodies fall back to a
collapsible, searchable JSON viewer. `?obs=` deep-links an observation (its
ancestors are expanded). Keyboard: ↑↓/j k select, ←→ collapse, Esc back, r
refresh. The Generations tab is the per-call view (it is also where Usage
drill-downs land: `provider` / `error_code`). TaskDetail Events links each row
to its trace.

**OTEL / trace export** use the real start/end. Per-workspace export maps
`agent` / `span` / `embedding` to Langfuse observation types and adds
`langfuse.environment` / `langfuse.release`; the global `emitLLMSpan` skips
structural rows (events, spans, agent runs), as it carries no hierarchy.

Regressions: `internal/store/postgres/traces_test.go`,
`internal/server/traces_test.go`, `TestChatSessionLoop_RecordsObservations`,
`TestAgentCall_RecordsObservations`, `TestWorkflowTraceSpansAreLazy`,
`_ui/tests/trace-view.test.mjs`.

## Stdio MCP processes & the MCP program library

### HTTP MCP upstream URLs are used verbatim

**Breaking change.** `NewHTTPMCPClient` used to run the configured URL through a
normalizer that appended `/mcp` to anything whose path did not already end in
it. A base URL was the historical storage form, so the rewrite was meant as
compatibility — but it also rewrote URLs a person had typed in full:
`https://host/mcp/api` was dialled as `/mcp/api/mcp` and `https://host/sse` as
`/sse/mcp`. A server whose endpoint path is anything other than `…/mcp` was
therefore unaddressable, and the only symptom was a 404 from a URL that appears
correct in the editor.

`mcpEndpointURL` (`internal/service/client.go`) now only trims whitespace. The
URL stored on an `MCPUpstream`, an MCP set's `urls` or an agent's legacy
`mcp_urls` is the URL that is dialled.

**Upgrade note**: an upstream stored as a bare base URL (`http://host:8787`,
no path) previously worked because `/mcp` was appended; it now hits the root
path and must be corrected to the full endpoint. AT's own gateway is unaffected
— both `POST /gateway/v1/mcp/{name}` and `…/{name}/mcp` are registered, so the
loopback URLs built in `org-delegation.go` and `chat-sessions.go` keep resolving.
Execution-policy resource IDs are unchanged: they were always keyed on the
configured URL, never the normalized one. Regression:
`TestMCPEndpointURLIsVerbatim`, `TestHTTPMCPClientDialsConfiguredPath`.

Loopback upstreams are not special-cased either. `NewExecutionHTTPMCPClient`
used to refuse `localhost`/`127.0.0.1` unless the exact URL was listed under
Settings → Execution (migration 96, `trusted_local_mcp`). Dialling any MCP
upstream already requires Trusted host execution, which grants arbitrary
network access through other tools, and the check was trivially bypassed
(`0.0.0.0`, DNS names resolving to loopback, private addresses), so it only
forced people to move servers to a listed port. Migration 104 drops the column
and the setting. Regression: `TestExecutionMCPLoopbackNotRefused`.

### Local MCP servers in Chats

Every other MCP path in the product dials from the server process, so
`localhost` in an upstream URL is the *server's* loopback and an MCP server
running on a person's own computer is unreachable. Chats is the one surface
where that is fixable without a new distribution artifact: its agentic loop
already runs in the browser (`executeToolCall` in `_ui/src/pages/Chat.svelte`),
and the browser sits on the user's machine.

A **local MCP server** is a per-account record (name, URL, optional headers)
stored in `user_preferences` under `local_mcp_servers` with `Secret: true`, so
the blob is encrypted by the existing path and no migration is needed. Managed
at `GET`/`PUT /api/v1/chats/local-mcp-servers` plus
`POST /api/v1/chats/local-mcp-servers/{id}/reveal`, all owner-scoped through
`playgroundAccess` and admitted on `models.use`. Feature key `chat_local_mcp`
(a sibling of `playground` under `chat_workbench`, because the catalog nests
two levels).

**The server stores these and never dials one.** The record type has no
conversion into an `MCPUpstream` and no MCP runtime reads the preference key,
because a server-side dial to an address any account chose would be a request
from AT into AT's own network.

`service.ValidateLocalMCPURL` checks only the shape (`http`/`https`, a host,
no credentials in the URL). Any host is accepted — loopback, private network,
a public MCP or another AT's gateway MCP endpoint — because the browser makes
the request and the address is the user's choice; an earlier host allowlist
only made people move servers between ports. The control is the
`chat_local_mcp` feature switch (on by default). Calls from the page are not
subject to workspace execution policy; they are reported as client-asserted
observations. The URL is dialled verbatim. A remote AT gateway MCP endpoint
still applies its own token admission, Run-as identity and policy; on that
side `gatewayMCPCORS` (`gateway-cors.go`) opens the JSON-RPC POST routes
cross-origin only for requests carrying `authorization`/`x-api-key`, and
`authorizeGatewayMCPServer` refuses the public fallback for a cross-origin
request whose credential was rejected. Regression: `TestGatewayCORS`,
`TestGatewayMCPHandler_BrowserRejectedTokenNoPublicFallback`,
`TestValidateLocalMCPURL`.

Header values are redacted to `***` on ordinary reads, the sentinel preserves
the stored value on write, and real values come only from the per-record
reveal, called at the point the browser is about to dial — so the page does not
hold every credential for the whole session.

**Approval is per device** (`localStorage`, `at.local-mcp.approved`), not part
of the record. `http://127.0.0.1:3000/mcp` is a different program on a laptop
and on a desktop, so a synced approval would authorize, on the second machine,
a server inspected on the first. A record arriving on a new device lists as
*not enabled here*; the approval dialog connects first and shows the tool names
and descriptions, because a name and a URL are not enough to decide with. It is
**one approval per server, not per call** — the accepted cost is that a
prompt-injected page can make the model call a local tool with arguments the
user never sees, countered by visibility rather than interruption: the tool
list at approval time, local calls rendered in the transcript, an
always-present "local tools active" strip above the composer naming each
server, a one-click per-device disable, and tools added since approval labelled
as new.

Local tools are registered **last** in `refreshTools` and yield the name on
collision: a program on somebody's laptop must not be able to take over the
name of a built-in or MCP-set tool the conversation relies on. Names are planned
over all active servers at once (`planLocalMCPToolNames`): a server any of whose
tools collides with an existing tool or another active server exposes **all**
its tools as `<server>__<tool>` (numbered on a prefix clash), so no server keeps
a shared plain name and which instance answers never depends on load order.
A `tools/call` result with `isError: true` is a tool failure (`Error: …`).
Results are bounded at 64 KiB in the browser, because
Chats is not governed by `loopgov` — that governs the three server-side loops —
and there is no workspace to spill the remainder into, so the notice asks for a
narrower result instead of naming a file.

Each call is reported to `POST /api/v1/chats/tool-observations` as a `tool`
observation with `metadata.origin: browser_local` and `client_asserted: true`.
The marking is load-bearing: every other observation is written by the process
that did the work, and a reader comparing a local tool's reported duration
against a provider's has to know which is which. Owner, workspace, source and
timestamps are stamped server-side; content is included only when the
`llm_audit` body-capture feature is on, which is stricter than server-executed
tools (whose previews are unconditional) because a local tool's input and
output never passed through this process. A failed report never fails the turn.
The Chats client now also sends a per-turn `x-at-trace-id`, which is what lets
a browser-run tool share the generation's trace — and incidentally makes Chats
turns group in Traces at all.

**Two browser constraints are inherent, not bugs.** The MCP server must send
`Access-Control-Allow-Origin` for AT's origin and
`Access-Control-Expose-Headers: Mcp-Session-Id` (without the latter the session
cannot be read, so a stateful server is used statelessly rather than failing as
a protocol error), and a page on a public origin reaching a private address
needs `Access-Control-Allow-Private-Network: true` on the preflight in current
Chrome. A browser reports a refused connection and a refused cross-origin
request identically, so the error names both causes and lists the required
headers rather than repeating "failed to fetch".

**stdio MCP servers are out of scope**: a browser cannot spawn a process. That
needs a local bridge, which is a separate change. Local tools are Chats-only —
Sessions, org delegation, workflow nodes and the gateway have no browser.

Regressions: `internal/service/types-local-mcp_test.go`,
`internal/server/chat-local-mcp_test.go`, `_ui/tests/local-mcp.test.mjs`.

**Workspace local MCP servers** (migration 129,
`workspace_local_mcp_servers`, `chat-workspace-local-mcp.go`): the editor's
*Share with workspace* stores a server for the whole workspace instead of the
personal preference. Every Chats member lists it (headers redacted), reveals
its headers (`POST …/{id}/reveal`, since their browser dials it) and enables
it per device with the same approval dialog; only the creator edits or
deletes it (`can_edit`). Routes `/api/v1/chats/workspace-local-mcp-servers`
(`models.use`, feature `chat_local_mcp`); header map encrypted with the
installation key and rotated with it. Shared headers are deliberately visible
to every member. Regression: `TestWorkspaceLocalMCPServerSharing`.

**OAuth sign-in for local MCP servers** (migration 136, `chat-local-mcp-oauth.go`,
`_ui/src/lib/helper/local-mcp-oauth.ts`). A record may carry `auth`
(`service.LocalMCPAuth`: `type: oauth2`, optional `scopes`, `client_id` of a
pre-registered *public* client, `authorization_server` issuer override) instead
of a static token; the editor offers *Headers / API token* or *OAuth sign-in*.
`auth` holds no secret, so a workspace record stores it in plain JSON (column
`auth`) and every member signs in with their own account. An `Authorization`
header beside `auth` is refused; other headers are still sent.

The whole ceremony runs in the browser, like every request to a local MCP
server: 401 challenge → protected-resource metadata (resource must match) →
authorization-server metadata (issuer must match, PKCE S256 required) →
dynamic registration (`token_endpoint_auth_method: none`; a previous
`client_id` for the same issuer and redirect URI is reused) → popup with PKCE,
`resource` and `state` → static `mcp-oauth-callback.html` (served beside the
app, `no-cache`), which only hands `{state, code}` back to the opener tab
(postMessage to its own origin + a state-scoped BroadcastChannel) and strips
the code from history → code exchange. The verifier never leaves the tab. The
token is refreshed in the browser before expiry or after a 401 (the client
retries once with the renewed token); `invalid_grant` marks the sign-in
`needs_reauth`. The MCP server and its authorization server must allow AT's
origin (CORS); failures say so (`OAUTH_CORS_HINT`).

AT stores the tokens per account in `user_preferences` key `local_mcp_oauth`
(`Secret: true`): `GET /chats/local-mcp-oauth` (status only, never tokens),
`PUT|DELETE /chats/local-mcp-oauth/{id}`, `POST …/{id}/reveal` (tokens, at dial
time), all `models.use` + feature `chat_local_mcp`. PUT requires a server the
caller can use (own personal entry or a workspace entry of the selected
workspace) that has `auth`, and a credential whose `mcp_url` is that server's
current URL (`SameMCPResource`). Removing a personal server or turning its OAuth
off drops the sign-in. The server never sends a request with these tokens.
Regressions: `TestLocalMCPOAuthSignIns`, `TestWorkspaceLocalMCPOAuthPerMember`,
`TestLocalMCPOAuthAdmission`, `_ui/tests/local-mcp-oauth.test.mjs`.

### Local providers in Chats

A **local provider** (`service.LocalChatProvider`) is a per-account
OpenAI-compatible endpoint the browser calls directly from Chats: a model
server on the user's machine or a hosted API with their own key. Same position
as local MCP: the server stores it and **never sends a request to one**. Stored
in `user_preferences` under `local_chat_providers` (`Secret: true`, no
migration); managed at `GET`/`PUT /api/v1/chats/local-providers` plus
`POST .../{id}/reveal` (returns `api_key` + `headers`), owner-scoped through
`playgroundAccess`, admitted on `models.use`, feature key
`chat_local_providers` (sibling of `chat_local_mcp`). The API key and header
values are redacted to `***` on reads; the sentinel preserves on write. Plain
`http` is accepted only for local hosts (`LocalMCPHostAllowed`); public
endpoints must be `https`. Names are lowercase `[a-z0-9._-]{1,32}` because
they form the model reference `local:<name>/<model>`.

The browser lists `<base>/models` and adds the models to the picker under
`<name> · This device`; enabling is per device (`at.local-providers.enabled`
in `localStorage`). A turn on a `local:` model calls `<base>/chat/completions`
with `streamChatCompletion` and dispatches tools unchanged. Saved messages are
sent inline (the provider cannot resolve `at_message_id`); a partially loaded
conversation is refused rather than sent with a shortened context. Missing tool
call IDs are minted client-side. No reasoning effort is sent (capabilities are
unknown).

Each call is reported to `POST /api/v1/chats/generation-observations` as a
`generation` with `origin: browser_local`, `client_asserted: true` and
`noCostEstimate`, so installation pricing is never applied. Nothing is written
to `cost_events`: provider budgets, per-user allowances, API-token limits,
Usage and the loop governor do not apply. No resumable stream. Chats-only. The
user-facing explanation is the built-in guide `local-providers` (Documentation).
Regressions: `internal/server/chat-local-providers_test.go`,
`_ui/tests/local-providers.test.mjs`, the local cases in
`_ui/tests/chat-runtime.test.mjs`.

### Browser extensions in Chats

The Chat tools panel has a per-page **Web connection** switch (off on initial
load). Only while on does it create `ExtensionBridge`, discover extensions and
advertise this chat as an agent destination. On construction and in response to
`{channel:"at.extension.bridge", v:1, dir:"agent", event:"discover"}`, the bridge
posts `{channel, v, dir:"agent", event:"announce", name:"AT Chat"}`. Disposal
posts the corresponding `goodbye` and cancels pending calls. This lets extensions
list live chats before origin approval, including already-open chats after an
extension reload. Presence grants no tool access. The extension user selects a
chat and connects a source tab; AT's existing per-device tool approval still
applies. Async scans are generation-guarded so disabling or rescanning cannot
restore stale extension lists.

A local MCP server at least has an address. A **browser extension** has none:
it cannot be dialled by AT, and it cannot be dialled by this page either. The
only channel a page and an extension already share is `window.postMessage`
through the extension's content script — so that is what
`_ui/src/lib/helper/extension-bridge.ts` speaks, and why this is the one tool
source with no URL anywhere in it. What it buys is the set of things a server
categorically cannot reach: the person's other tabs, their session in them,
`chrome.tabs` / `downloads` / `debugger`.

**The discovery is generic, not a handshake with one vendor.** The page
broadcasts `describe` and every extension implementing the protocol answers
with its own `{id, name, version, capabilities, description, notice}`; tools
are then listed and called per id. A second extension needs no change in AT.
That generality is the whole reason a discovery step exists at all — a
hardcoded exchange with one extension would have been half the code.

The envelope is flat JSON on `channel: "at.extension.bridge"`, `v: 1`:

| Direction | Shape |
|---|---|
| page → extension | `{channel, v, dir:"request", id, extension?, method, params?}` |
| extension → page | `{channel, v, dir:"response", id, extension, result?, error?}` |
| extension → page | `{channel, v, dir:"event", extension, event}` |

Methods are `describe`, `tools/list` and `tools/call` (`{name, arguments}`),
with `tools` the only capability defined today. Events are `announce`,
`tools_changed` and `goodbye`. A request carrying no `extension` is a broadcast;
everything else is addressed. `tools/call` may answer with an MCP content block
array, `{isError:true, …}`, or a bare string — the protocol has to be cheap to
implement or nobody implements it — and `isError` becomes a tool error rather
than text that reads like success.

**Silence is a defined answer.** An extension is expected not to reply until
its user has connected it to this origin, so "no extension answered" covers
both "none installed" and "none connected here". The page says exactly that and
never claims to know which, because an unconditional reply would make this a
fingerprinting probe for every site the extension runs on. The same reasoning
is already visible in mcp-page-bridge, which marks `<html>` only on loopback
origins. `announce` is what makes the connect flow feel immediate: the person
connects the extension from its own popup and the open Chats tab updates
without a reload, which is why the bridge is constructed when the feature is on
rather than at the first scan.

**This is not a security boundary between extensions.** Any content script on
the page can post anything, including another extension's id. What actually
gates it is that the person installed the extension, that the extension answers
only origins its user connected it to, and the per-device approval — held in
`localStorage` under `at.extensions.approved`, deliberately a separate key
space from the local-MCP approvals so revoking one does not revoke the other.
As with local MCP the approval dialog lists the tools first, later additions
are labelled, and one click disables an extension mid-conversation.

Extension tools are registered **last**, after local MCP, and yield the name on
collision (`planLocalMCPToolNames`, planned over all approved extensions): an extension must not be able to take
over the name of a built-in the conversation already relies on. Results are
clipped by `clipLocalToolResult` — Chats is not governed by `loopgov` and there
is no workspace to spill into — and every call is reported to
`POST /api/v1/chats/tool-observations` with the extension as `server`, so a
trace does not show the generations with an unexplained gap between them.
Descriptors and tool lists are clamped on arrival (8 extensions, 128 tools,
bounded names and descriptions): the strings are chosen by third-party code and
would otherwise be spent on the model's context.

AT stores **nothing** about extensions — no record, no endpoint, no credential;
the server is not involved in a call and never learns one happened beyond the
observation row. Feature key `chat_extensions` (a sibling of `chat_local_mcp`
under `chat_workbench`) gates the surface, and turning it off also disposes the
live channel rather than only hiding the section. Chats-only: Sessions, org
delegation, workflow nodes and the gateway have no browser.

Regression: `_ui/tests/extension-bridge.test.mjs`.

### Trace privacy

Settings → Trace privacy (`/settings/trace-privacy`) keeps chosen users, API
tokens, providers, models or sources out of traces. Migration 90 adds
`trace_privacy_rules` (NULL `workspace_id` = installation rule) and the
single-row `trace_privacy_settings`. A rule's set fields are ANDed; empty
fields match everything; `model` is a case-insensitive glob (`*`, `?`), and a
pattern with `/` matches `provider/model`. Actions: `skip` (default — nothing
is written, spilled, exported or emitted as an OTEL span) and `redact` (the
skeleton is kept; bodies, input/output, error text and trace input/output are
cleared and `metadata.redacted` is set). The strictest matching action wins.

Matching uses only server-stamped attributes (`user_id` from
`observationUserID`, the token ID, provider/model, source), never request
content. The decision runs in `recordLLMCallAsync`
(`internal/server/trace-privacy.go`) before anything touches disk, so all
recorders are covered. Rules are cached for 10s per replica and invalidated on
local writes. **The trace is the unit**: tool, agent and span rows carry no
model, so the first matching observation puts its trace in an in-memory
suppression map (30 min TTL, renewed on each matching observation, bounded at 20k), later
observations inherit the action, and rows already written are cleaned up
asynchronously (`ApplyTracePrivacyToTrace`) after a 2s delay. The map is per
replica; agent loops run on one replica, so this is sufficient in practice.
**Cost events, budgets and Usage are never affected** — suppressing traces is
not a way around spending limits.

Workspace rules need `workspace.write` in the selected workspace; installation
rules and settings need a platform administrator (enforced in the store;
foreign rules answer 404). `POST /api/v1/trace-privacy/rules/{id}/apply`
applies a rule to stored traces (`?dry_run=true` only counts): `skip` deletes
every matching trace with its observations, attributes, scores, bookmarks and
spill files in batches; `redact` clears the content of every observation of
matching traces. It is irreversible and logged with actor and counts.

Personal opt-out: with `allow_user_opt_out` on, Account security shows "Do not
record traces of my activity", stored as the non-secret preference
`trace_opt_out` (`GET/PUT /api/v1/trace-privacy/opt-out`, owner = signed-in
subject). It is ignored while the installation setting is off. Regressions:
`internal/service/types-trace-privacy_test.go`,
`internal/server/trace-privacy_test.go`,
`internal/store/postgres/trace-privacy_test.go`.

### Guardrails

Settings → Guardrails (`/settings/guardrails`, migration 111
`guardrail_policies`) applies input filters, prompt-injection detection,
sensitive-value masking and output filters to model calls. Enforcement sits
in `budgetedProvider` (`internal/server/guardrails.go`), the wrapper every
resolved route already passes through, so the gateway (chat, Messages,
Responses), Chats, Sessions, org delegation and workflow
nodes are covered by one implementation. Policies match on server-stamped
attributes exactly like trace privacy rules (workspace, user, API token,
provider, model glob, source; empty = all, set = AND) and every matching
policy applies. Pure detection lives in `internal/service/guardrail`.

- **Mode**: `monitor` records findings and never blocks or modifies;
  `enforce` blocks, masks and withholds. New policies default to monitor
  in the UI.
- **Input filter** (`max_chars`, RE2 `deny` patterns) and **injection** on
  user text check only the newest turn (the last message carrying user
  text), so a refused message left in history does not block the rest of
  the conversation. Injection heuristics are English and Turkish, run on
  NFKC-folded text with zero-width/bidi/tag characters stripped, and return
  only rule names, never matched text. An optional classifier
  (`provider/model`) is asked only when patterns find nothing, under the
  caller's identity and budgets (`guardrailBypassKey` prevents recursion);
  `fail_closed` blocks when it is unreachable.
- **Tool results** (`tool_results`: withhold | block | warn | off) are
  checked only after the last assistant message, i.e. once, on the call
  that first carries them. *Withhold* replaces the result with
  `guardrailWithheldNotice` and lets the turn continue; this is the default
  because Jira/Confluence/web content is where injections arrive.
- **Masking** replaces built-in entities (`email`, `phone`, `credit_card`
  with Luhn, `iban` with mod-97, `tr_id` with TCKN checksum, `ipv4`,
  `api_key`, `jwt`) and custom patterns with `[ENTITY_<hmac>]` in every
  message (history, system, tool results, tool-call arguments, OpenAI wire
  maps). Placeholders are HMACs under a per-process key, so the same value
  keeps its placeholder across calls. With `restore`, response text,
  reasoning and tool-call arguments get the real values back: the caller and
  tools see them, the provider never does. The caller's message slice is
  never modified (copies are edited).
- **Output filter** blocks or redacts matches. With output patterns a stream
  is held until it finishes, because text already sent cannot be withdrawn;
  without them a stream only holds back a possible partial placeholder
  (`guardrail.MaxHolderLen`).
- **Native passthrough** is refused while an *enforcing* policy matches,
  since its body cannot be inspected.

A block is `service.GuardrailError` (wraps `ErrGuardrailBlocked`): HTTP 400
`code: guardrail_blocked` with the policy name and check, never the matched
content. It is not fallback-eligible and never counts toward the circuit
breaker. Every finding is one `guardrail` event observation with
`metadata.findings` (level error on block, warning otherwise).

Gateway handlers place the API token on the context for matching only
(`contextWithGuardrailToken`), deliberately not through
`contextWithGatewayToken`, which would change pricing and media scoping.
Policies are cached 10s per replica and invalidated on local writes; a failed
refresh keeps the last known set. Admission and scope follow trace privacy:
workspace policies need `workspace.write`, installation policies a platform
administrator (store-enforced, foreign IDs 404). `POST /api/v1/guardrails/test`
evaluates an unsaved policy on sample text without any model call (the
classifier is skipped). Regressions: `internal/service/guardrail/guardrail_test.go`,
`internal/server/guardrails_test.go`, `internal/store/postgres/guardrails_test.go`.

### Workspace trace export

Settings → Trace export (`/settings/trace-export`) configures a separate OTLP
destination per selected workspace. GET/PUT `/api/v1/trace-export` and POST
`/api/v1/trace-export/test` require `workspace.write` (workspace admin rank).
Migration 61 stores a versioned config blob in `trace_export_settings`; it uses
the installation encryption key when configured, participates in key rotation,
and is removed with its workspace. Reads redact header values and the Langfuse
secret to `***`; replaying that sentinel preserves the stored value, while
clearing a secret/removing a header removes it. Version CAS refuses stale saves.

HTTP uses the complete trace URL (collector `/v1/traces`, Langfuse
`/api/public/otel/v1/traces`); gRPC takes `http://host:4317` for plaintext or
`https://host:4317` for TLS. Langfuse is HTTP/protobuf-only, with Basic auth from
its keys and `x-langfuse-ingestion-version: 4` by default. Test connection sends
a real synthetic Export request using unsaved form values, including saved
masked credentials, and returns acceptance, latency and its OTEL trace ID.
HTTP redirects, HTML successes, partial rejections and RPC failures do not pass.
Acceptance proves ingestion at that endpoint, not downstream collector delivery.

`internal/service/traceexport` builds OTLP directly so global SDK/environment
exporter settings cannot redirect a workspace destination. Trace IDs are stable
hashes of workspace + token + AT trace ID; span/parent IDs hash observation IDs.
The recorder stamps workspace identity from gateway tokens or execution/browser
contexts into writes and delivery. Four workers share a bounded 256-observation
queue, collect batches of up to 32 and read current settings at delivery time
(cross-replica changes require no restart). Delivery has a 10s deadline and one
retry for transient failures; shutdown cancels delivery, and queue overflow or
final failures are logged. This is best-effort live export, not a durable outbox
or historical backfill. Local trace retention and bootstrap OTEL remain separate.
Prompt/response/tool/error content requires both `include_content` and the
installation `llm_audit` body-capture feature, with bounded inline content.
Regressions: `internal/service/traceexport/export_test.go`,
`internal/server/trace-export_test.go`, `internal/store/postgres/trace-export_test.go`.

Stdio MCP upstreams (`command`/`args`/`env` in `mcp_upstreams`) run in a
process-wide lazy pool (`service.StdioProcessManager`, keyed by resolved
command+args). Three lifecycle properties are load-bearing:

- **Crash reaping**: every `StdioMCPClient` owns a reaper goroutine calling
  `cmd.Wait()` the moment the child exits, so `Alive()` reflects a self-crashed
  process (previously it only flipped after an explicit `Close()`, and a dead
  client kept being handed out). `Close()` kills and waits on the reaper.
- **Env-change respawn**: the cache key excludes env, so `GetOrCreate` compares
  the requested (var-resolved) env against the running process's snapshot and
  replaces it on mismatch — an env edit or a rotated `{{var:...}}` secret takes
  effect on the next acquisition instead of surviving until server restart.
- **Explicit lifecycle**: `GET /api/v1/mcp/stdio-processes` (global list;
  args/env omitted because resolved args can carry secrets), and per record
  `GET .../mcp/{servers|sets}/{id}/stdio-status`, `POST .../stdio-restart`
  (optional `{"index": N}`), `POST .../stdio-stop`. Status/restart resolve
  `{{var:...}}` the same way tool execution does, so they address the process a
  tool call would reach; responses echo *stored* command/args, never resolved
  ones. Restart failures are per-upstream entries, not a 500. All are
  installation-admin (no `BusinessRoutePolicy`) and gated by `mcp_servers`.
  UI: the MCP page shows an `x/y running` chip + restart per set, and
  per-upstream status/restart/stop in the editor. Regression:
  `internal/service/stdio-manager_test.go`, `internal/server/mcp-processes_test.go`.

The **MCP program library** (`workflow.MCPDir()`, `internal/service/workflow/mcpdir.go`)
is `<server.workspace.root>/mcps` (or `./data/mcps` when root is unset) — the
durable home for binaries a stdio `command` references and config files an env
var points at. Like `assets` it is reserved in the workspace janitor and never
swept; `/api/v1/info` reports it as `mcp_root`. Managed from the MCP page's
**Binaries** tab via `GET/POST /api/v1/mcp/binaries` and
`DELETE /api/v1/mcp/binaries/{name}` (installation-admin; flat names only, no
separators or dot-prefixes). Uploads land atomically (temp + rename), default
0755 (`executable=false` → 0644 for config files). Archives
(`.tar.gz`/`.tgz`/`.tar`) are extracted server-side into
`<library>/<archive base name>/` unless `extract=false`: entry paths are
traversal-checked, symlinks/hardlinks/devices skipped, bounded at 10k files /
1 GiB decompressed, tar exec bits normalized to 0755/0644, and re-uploading the
same archive replaces the directory (the upgrade path). Delete removes a file
or a whole extracted directory. AT still installs nothing itself — `npx`/`uvx`
caches remain host concerns. Regression: `internal/server/mcp-binaries_test.go`.

## Connections & Connectors

External-service credentials are modeled in two layers:

- **Connectors** (`internal/service/types-connector.go`, `internal/server/connectors-registry.go`) — data-driven definitions of a connection *type* (the provider catalog). A connector carries an `auth_kind` (`oauth2` | `token` | `custom`), an optional OAuth2 block (`auth_url`, `token_url`, `scopes`, `use_pkce`, `userinfo_url`, `account_label_path`, …), and a `fields[]` credential schema that drives the UI form. Connectors hold **no secrets**, so the `connectors` table is unencrypted. The catalog is the merge of built-in JSON definitions (`internal/server/connectors/*.json`, embedded) and user-defined / override rows in the `connectors` table — **a DB row overrides a built-in by slug**. CRUD: `/api/v1/connectors` (+ inline "Manage providers" UI on the Connections page). This replaced the formerly hardcoded `google`/`youtube` OAuth map — new providers (GitHub, Spotify, …) are added by shipping a JSON file or creating one in the UI, no code change.
- **Connections** (`internal/service/types-connection.go`, `internal/server/connections.go`) — named, AES-256-GCM-encrypted credential *instances* bound to a connector by its slug (`Connection.Provider == Connector.Slug`). Multiple accounts per provider; executable integrations reference them independently from documentation skills. The connection create/update API accepts a dynamic `fields` map (keyed by full var name, e.g. `spotify_client_id`); `connectorCredentialsFromValues` folds well-known suffixes (`_client_id` / `_client_secret` / `_refresh_token` / `_api_key`) onto the struct and the rest into `Extra`.

The OAuth2 flow (`internal/server/oauth.go`) is fully connector-driven and **supports PKCE** (verifier cached on `Server.oauthPKCE`, keyed by state for the callback flow or `provider+connection` for the manual paste-code flow). Token exchange sends `Accept: application/json` (so GitHub-style endpoints return JSON), omits `client_secret` for PKCE public clients, and no longer hard-requires a refresh token — when a provider returns only an access token it is stored under `<slug>_access_token`. Account labels are fetched generically via the connector's `userinfo_url` + `account_label_path` (a dot-path supporting array indices, e.g. `items.0.snippet.title`).

Built-in skill templates may declare a connector, which is upserted into the
registry on install. This is setup metadata only: loading the skill does not
grant credential access or create an executable handler.

**Which account a tool uses** (`inlineToolVariables`, `mcp-inline-tools.go`): a
tool reading `getVar('<provider>_…')` resolves, in order, the skill's
connection override, the agent's binding, then — new — the **run account's own
personal connection** for that provider (`withPersonalConnectionBindings`;
newest-updated row that actually holds a refresh token / API key, MCP OAuth
rows excluded), and only then the installation's global variables. This is
what makes "connect my own YouTube and use it from Chats" work: Chats has no
agent, so it previously always fell through to the globals.

**Members authorize their own connections.** The legacy `/oauth/*` endpoints
stay installation administration when they carry no connection (they write
global variables), but `connectionOAuthPolicy` (`connection-oauth.go`) admits
`start`/`manual-url`/`exchange` with a `connection_id` and the callbacks with a
workspace-scoped state on `connections.use`; the store still decides on save
(owner for personal, `connections.write` + `credentials.manage` for workspace).
Popups cannot send `X-AT-Workspace-ID`, so starts take `?workspace_id=` and
`NewScopedOAuthState` prefixes the state with the workspace (session-bound,
like MCP OAuth). Scoped requests without a connection, or with a `user_id`
state, are refused.

**Overview, test, bind.** `GET /connections/overview` joins agents, skills
whose tool handlers read `<provider>_*` (`skillCredentialProviders`, from the
documentation copy) and global-variable presence, so the page shows per
provider which agents are bound to which account and which fall back.
`POST /connections/{id}/test` does a real refresh-token grant, adopts a rotated
refresh token, refreshes the account label and records
`oauth_status`/`oauth_checked_at`/`oauth_error` (the access token is never
returned or stored). `POST /connections/{id}/agents` (`{agent_ids, unbind?}`)
sets or removes the agent-level binding per agent with per-agent results;
personal connections cannot be bound to workspace agents (also enforced by
`connectionReference`). Built-ins `connector_list`, `connector_save` (field
keys must start with `<slug>_`, or tools never receive them) and
`connection_bind_agents` let an agent add a new service type and wire it up.
**Adding a second account reuses the app.** `POST /connections` accepts
`copy_app_from` (create only): the client ID and secret are copied from that
connection of the same provider, never its refresh token or API key; explicit
fields win. The source is read with normal visibility, so an app whose secret
the caller cannot read is refused (403) rather than copied. Add account
preselects the first such app ("Same app as …", or "Use a different app…").
Regression: `TestConnectionAPI_CopyAppFrom`.
Regressions: `internal/server/connection-oauth_test.go`.

## MCP OAuth (per-account MCP credentials)

HTTP MCP upstreams (GitHub, GitLab, any spec-compliant server) can authenticate
with OAuth 2.1 per the MCP authorization spec, so different people and agents
use different external accounts with the same MCP set. An upstream opts in with
`auth` (`service.MCPUpstreamAuth`; MCP set editor → upstream → *Authentication*).

**Personal connections.** `connections.owner_user_id` (migration 97) makes a
connection personal; `scope` (`personal` | `workspace`) is derived and returned.
The owner is stamped from the authenticated principal on create and is
immutable. A personal connection is visible and usable only by its owner —
platform administrators may list (and delete) it but never read its
credentials or use it at runtime (`connectionOwnershipPredicate` for reads,
`connectionUsePredicate` for runtime/`ResolveConnectionForUse`, applied before
pagination). Members create/update/delete their own on `connections.use`;
workspace connections still need `connections.write` + `credentials.manage`.
Connectors, variable import and the legacy `/oauth/*` flow stay installation
administration. A workspace agent may bind only workspace connections; a
personal agent also its owner's personal ones. Account deletion sweeps
personal connections and pending ceremonies. Runtime revalidation of
`connections.use` now checks `connections.use` (it checked `.read`), and
`connectionLookupFunc` resolves through `ResolveConnectionForUse` when a run is
bound (the redacting DTO broke bound skills for members).

**Account selection.** `auth.accounts` is an ordered fallback list over `user`
(the run's account; for a *personal* gateway API token, the token owner,
resolved live and used only to read the owner's own connection), `agent` (the
running agent's binding for `auth.provider`) and `shared`
(`auth.shared_connection_id`, which must be a workspace connection — enforced in
the store on every set/server write). Empty means `["user"]`. A source that is
not listed is never consulted. A candidate must also have been authorized for
the same canonical MCP URL (`service.SameMCPResource`): a provider key is a
label any set writer chooses, a token is audience-bound. No usable account is a
tool error naming the provider (`ErrMCPAccountMissing`), never a fallback to
static headers; `auth` with a static `Authorization` header is refused.

**Flow.** `POST /api/v1/mcp/oauth/start` (`mcp.use`; a shared target also needs
`connections.write` + `credentials.manage`) reads the upstream through the
execution plane, runs `mcpauth.Discover`, reuses `auth.client_id` or the
connection's registered client, else dynamic registration, and stores the PKCE
verifier, client and pinned endpoints in `mcp_oauth_pending` keyed by
`sha256(state)`. `GET /api/v1/mcp/oauth/callback` is a cross-site top-level
navigation (allowed in `nativeauth.SameOrigin`); its state is
`<workspace>.<nonce>`, and the workspace prefix only selects which workspace
admits the request — the pending row is bound to that workspace, account and
session and consumed once. The redirect URI must be byte-identical to the one
stored. The popup posts `{type: at-mcp-oauth-result}` to the exact configured
origin; no tokens or provider error descriptions are shown. Renewal
(`connection_id`) keeps the row and every agent binding.

**Tokens.** Stored in `ConnectionCredentials.MCPOAuth` (encrypted with the
credential blob; API responses expose only status). `WithMCPOAuthTokens` holds
`SELECT … FOR UPDATE` across reload → refresh → save, adopts a token another
replica already rotated, and pins token endpoint/client/resource/MCP URL.
`invalid_grant` sets `needs_reauth` and fails with a reconnect error. The token
source (`mcpOAuthTokenSource`) closes over the connection ID and re-admits on
every request. All HTTP upstream constructions go through
`mcpUpstreamClientOptions`; an OAuth upstream always uses the scoped execution
client when a run is bound. Sessions and workflow `agent_call` now install agent
connection bindings *before* connecting MCP. Tool observations get an
`mcp_oauth_account` event (provider, source, connection ID — never tokens).
Stdio upstreams never take OAuth.

**Connecting from Connections.** A member who cannot edit a set gets a
redacted upstream list, so the set editor's *Connect my account* is only
reachable for writers. `GET /api/v1/mcp/oauth/accounts` (`mcp.use`,
`mcp-oauth-accounts.go`) lists the OAuth upstreams of every set the caller may
use (resolved through `ResolveMCPSetForUse` after the `mcp.use` execution
check), with the caller's own matching personal connection (same provider and
`SameMCPResource`). It returns only the server origin, provider and account
sources — no path, headers or tokens. The Connections page shows these as
*MCP servers* with Connect/Reconnect/Disconnect, which start the existing
`/mcp/oauth/start` flow by `set_id` + `upstream_index`. That page also hides
connectors without accounts behind *Show all providers*, so built-in
connector definitions (Google, Spotify, …) no longer look like installed
integrations.

Regressions: `internal/store/postgres/mcp-oauth-connections_test.go`
(isolation, owner immutability, deletion sweep, concurrent refresh),
`internal/server/mcp-oauth_test.go` (fake MCP + AS: start → callback → call →
401 → refresh → invalid_grant → reconnect), `mcp-oauth-resolver_test.go`
(fallback order, unlisted shared, gateway personal vs workspace token,
validation), `_ui/tests/mcp-oauth.test.mjs`.

## MCP upstream proxy and TLS settings

HTTP MCP upstreams have an optional `proxy` URL (MCP Sets → External MCP →
Proxy URL) and opt-in `insecure_skip_verify` (off by default), used for MCP initialization/list/call/shutdown and OAuth discovery,
dynamic registration, code exchange and refresh. HTTP/HTTPS/SOCKS5/SOCKS5H
forward proxies are supported; embedded credentials, paths, queries and
fragments are refused because MCP configuration is readable by its writers.
Blank preserves existing transport behavior. OAuth never uses ambient proxy
environment variables: `mcpauth.ClientWithTransport` accepts only this explicit
setting, retains endpoint and redirect validation and trusts the configured
proxy for destination DNS/routing. Network overrides require trusted-host execution
when bound; OAuth start enforces it too. The browser's authorization navigation
still uses the device network. The pending ceremony pins the proxy through
callback, the connection retains it for reconnect, and runtime refresh uses
the current upstream network settings. TLS opt-out applies to HTTPS proxies too,
never the browser, and the editor warns of credential interception. No migration (existing JSON config/credentials).
Regressions: `mcpauth/proxy_test.go`, `mcp-proxy-config_test.go`, the proxy
variant of `TestMCPOAuthEndToEnd`, `_ui/tests/mcp-oauth.test.mjs`.

## AT as an MCP authorization server

Migration 99. A gateway MCP server can let MCP clients (Claude Code, Cursor,
ChatGPT, the MCP SDKs) **sign in with an AT account** instead of carrying an
API token: `config.oauth` (`service.MCPServerOAuth`, MCP Servers editor →
*Sign-in*) with `enabled`, `dynamic_clients`, `redirect_patterns` and
`chain_upstreams`. It lives in the config JSON; API tokens keep working.

**Flow** (`internal/server/mcp-auth-server.go`). A token-less request to an
OAuth-enabled server answers 401 with `WWW-Authenticate: Bearer
resource_metadata=".../.well-known/oauth-protected-resource<base>/gateway/v1/mcp/<name>"`.
RFC 9728/8414 metadata sit at the origin root with the deployment path
appended (where clients derive them from the resource and the issuer =
`publicBaseURL`). `POST <base>/oauth/mcp/register` is RFC 7591 (rate-limited
per client address; the store caps dynamic clients at 5000 and prunes unused
ones first). `GET <base>/oauth/mcp/authorize` validates client and redirect
first (never redirecting on those errors), then everything else (redirected
with `error`, `state`, `iss`), and hands the browser to the SPA consent page
`#/oauth/mcp/authorize` (`McpAuthorize.svelte`, rendered outside the shell
like mobile approval) with `at_workspace` = the server's workspace. The page
calls `GET`/`POST /api/v1/mcp-auth/authorize?at_workspace=` — a cookie-
authenticated, `mcp.use`-admitted API; `at_workspace` replaces the tab's
`X-AT-Workspace-ID` for those two calls only and membership is still
resolved. `POST <base>/oauth/mcp/token` does `authorization_code` (PKCE S256
required, code single-use — a failed exchange still burns it) and rotating
`refresh_token`; `POST <base>/oauth/mcp/revoke` is RFC 7009. Codes live 10
minutes, access tokens (`atm_…`) an hour, refresh tokens (`atr_…`) 30 days;
all secrets are stored as SHA-256 only. These endpoints strip cookies and
share the gateway's token-only CORS policy.

**Identity.** An `atm_` bearer on `/gateway/v1/mcp/{name}` is resolved in
`admitMCPAuthAccess` before API-token auth: the token is audience-bound (same
server ID, workspace and resource URL, and sign-in still enabled), and the run
is bound as the **grant's account** (`bindMCPAuthGrant`,
`ExecutionProvenance.GrantID`, source `mcp-oauth`) under its live membership
and the workspace policy — the server's *Run as* binding is not used.
Revalidation re-reads the grant (5s cache, cleared on revoke) and membership,
so revoking the grant or disabling the account stops access at the next
action. Upstreams with the *Signed-in user* source then use that account's own
connections — the "everyone reaches GitLab as themselves" case.

**Clients.** Dynamic clients are installation-wide (`workspace_id` NULL) and
admitted only by servers with `dynamic_clients`, subject to
`redirect_patterns` (exact URIs or `*` prefixes; empty = any https or loopback
redirect). Pre-registered clients (`/api/v1/mcp/servers/{id}/oauth-clients`,
`mcp.write`) are bound to one server; a confidential one's secret is shown
once. Loopback redirects match on any port (RFC 8252).

**Chained upstream accounts.** With `chain_upstreams`, approval returns
`pending_accounts` — the server's MCP sets' OAuth upstreams that list the
*Signed-in user* source and that the account has not connected — and the
consent page offers *Connect* for each (existing `/mcp/oauth/start` popup)
before returning to the client.

The account's sign-ins are listed on Connections → *Apps with MCP access*
(`GET`/`DELETE /api/v1/mcp-auth/grants`). Grants are workspace records and are
deleted with the account. Regressions: `internal/server/mcp-auth-server_test.go`
(AT's own MCP OAuth client as the consumer: challenge, discovery,
registration, foreign redirect, deny, PKCE, code replay, account identity,
audience binding, refresh rotation, revocation, disabled account, dynamic
clients off; pre-registered confidential client; chaining),
`internal/service/types-mcp-auth-server_test.go`, `_ui/tests/mcp-auth.test.mjs`.

### Client registration, remembered consent and client administration

Migration 112 extends the authorization server
(`internal/server/mcp-auth-metadata.go`, the rest in `mcp-auth-server.go`):

- **Client ID Metadata Documents** (draft-ietf-oauth-client-id-metadata-document,
  the MCP 2025-11-25 default). A `client_id` that passes
  `service.MCPAuthMetadataClientID` (https, non-root path, no query, fragment,
  credentials or dot segments) is the URL of a JSON document describing the
  client. `resolveMCPAuthClient` fetches it through `publicImageClient`
  (https only; private, loopback, link-local and CGNAT addresses refused at
  connect time, so redirects and DNS rebinding are covered), requires
  `application/json`, ≤16 KiB, 5s, and validates it with
  `ValidateMCPAuthClientMetadata`: `client_id` must equal the URL, no
  `client_secret` and only `token_endpoint_auth_method: none` (the document
  is public), 1–10 redirect URIs under the usual rules. The row is cached
  (`metadata_document`, `metadata_expires_at` from `Cache-Control: max-age`,
  bounded 5m–24h); fetches are singleflighted, failures are cached for a
  minute and new URLs are rate-limited per client address, so a `client_id`
  cannot make AT fetch on every request. A failed refresh keeps serving a
  copy that expired less than a day ago. Errors are shown to the person and
  never redirected, because the redirect URIs come from the failed document.
  Metadata clients are dynamic clients for server policy
  (`dynamic_clients`, `redirect_patterns`); the consent page shows their host
  as the verified publisher. Advertised as
  `client_id_metadata_document_supported: true`. Settings → System can turn
  this off (`mcp_client_metadata_disabled`: not advertised, metadata
  `client_id`s refused, clients fall back to `/register`) or send the fetch
  through a forward proxy (`mcp_client_metadata_proxy`; the proxy resolves
  the host, so the public-address dial check does not apply) for servers
  without internet access.
- **Registration reuse.** A public RFC 7591 registration with the same name
  and the same set of redirect URIs returns the existing client
  (`FindDynamicMCPAuthClient`), because CLI clients register on every start.
  Confidential registrations are never reused: their secret is shown once.
- **Remembered consent** lives on the grant (`remembered_redirect`,
  `remembered_until`, 90 days). The consent page first POSTs `check: true`;
  the server issues a code without asking only for the same account, client,
  server, resource and *exact* redirect URI (a loopback client on another
  port asks again) while the account still has `mcp.read` on the server.
  Otherwise the page asks, offering *Don't ask again for this app*.
  Connections → *Apps with MCP access* shows it and offers *Ask again*
  (`DELETE /api/v1/mcp-auth/grants/{id}/consent`, tokens stay valid);
  revoking the grant ends it too.
- **Client administration.** Settings → *MCP OAuth clients*
  (`/settings/mcp-clients`, installation administrators, store-enforced)
  lists every client (dynamic, metadata document, pre-registered) with
  sign-ins, accounts, server and last use (`GET /api/v1/mcp-auth/clients`)
  and deletes any client with all grants issued to it
  (`DELETE /api/v1/mcp-auth/clients/{id}`).
- **Cleanup.** `startMCPAuthJanitor` runs hourly: expired codes and tokens,
  and dynamic or metadata clients older than a day that never obtained a
  grant (`SweepMCPAuthClients`). Pre-registered clients are never swept.
- **Discovery compatibility.** `/.well-known/openid-configuration` answers
  the RFC 8414 document plus `jwks_uri` (`/oauth/mcp/jwks`, an empty key
  set; no ID tokens are issued) and the fields some clients' schema
  validation requires. Under `server.base_path: /at` both documents answer
  at all three locations clients use: `/.well-known/<doc>/at` (RFC 8414
  §3.1 path insertion, what MCP clients derive from the issuer),
  `/at/.well-known/<doc>` (OIDC Discovery appending) and the bare
  `/.well-known/<doc>`. The first and third sit outside the base path, so a
  reverse proxy that forwards only `/at/*` must also route
  `/.well-known/oauth-authorization-server/at`,
  `/.well-known/openid-configuration/at` and
  `/.well-known/oauth-protected-resource/at` (operator guide with Traefik and
  nginx examples: `docs/reverse-proxy.md`).
  `TestMCPAuthDiscoveryUnderBasePath` pins this.
  `/register`, `/authorize`, `/token` and `/revoke` are also served at the
  issuer root for clients that skip discovery (MCP 2025-03-26 fallback).

Regressions: `internal/server/mcp-auth-clients_test.go` (metadata document
end to end with cache and stale-if-error, validation, private-address
refusal, remembered consent per redirect, registration reuse, root
fallbacks, admin list and deletion, sweep).

## Persistent Assets & Avatar Studio

Reusable media (character portraits, cloned-voice manifests, series state and rendered episodes) live in a **persistent asset library** (`workflow.AssetsDir()`, `internal/service/workflow/assets.go`). A nonblank explicit `server.workspace.root` selects absolute `<root>/assets`; unset or blank preserves shipped `./data/assets`, resolved against the process working directory. Unlike per-task workspaces it is NOT swept by the workspace janitor: `assets` is reserved before task lookups, and symlink entries are skipped. Approved workflow/shell handlers receive it as `AT_ASSETS_DIR` (alongside `AT_WORK_DIR`); `GET /api/v1/info` reports it as `assets_root`; `POST /api/v1/files/upload` (multipart `file` + optional `path`/`name`, 256 MB cap) writes into it (default target when `path` omitted). `EnsureAssetsDir` creates the conventional roots: `avatars/`, `voices/`, `uploads/`, and `series/`.

`Server.New` calls the thread-safe `ConfigureAssetsDir` before starting janitors/bots. `EnsureAssetsDirReady` checks creation and actual writability with temporary probe files; startup errors include the path and `server.workspace.root` guidance but leave the gateway available. No temporary fallback or automatic migration is performed. Configure `server: {workspace: {root: /mnt/at-workspace}}` and mount that root on a persistent volume writable by the service user; `/tmp` does not guarantee reboot persistence. Existing installations leaving root unset must keep their `./data` mount. Moving an old `data/assets` library is manual: back it up, stop media producers, and review manifests/records for absolute path references before resuming; setting root never moves, copies, or deletes old media.

### Provider-neutral Studio and the toolkit

The Studio does not depend on a generation vendor. Its agents get generation
tools from the **Studio toolkit**: `<assets-root>/studio.json`
(`{capabilities: {image|video|speech|lipsync|stock: {mcp_sets, skills,
builtin_tools, notes}}, notes, applied}`), edited on the Studio **Toolkit** tab
(`StudioToolkit.svelte`, pure logic in `_ui/src/lib/helper/studio-toolkit.ts`).
Any MCP set (FAL, Replicate, Runway, a self-hosted server), skill or built-in
tool can serve a capability; credentials stay with that source. *Save and
apply* attaches every selected source to each studio production agent (an agent
carrying the `studio_library` skill) and detaches sources it attached earlier
(`applied`), leaving the agent's own selections alone; `applied` advances only
when every agent update succeeded. Agents call the `studio_toolkit` tool first,
then use the real tool names and schemas; an unconfigured capability is a
blocker they must report rather than improvise. The UI disables actions whose
capability is missing (stills → image, shots → video, talking video → speech +
lipsync).

- **Skill templates**: `studio-library` (local only) provides `studio_toolkit`,
  the character bible (`character_list/get/save/add_reference/update` over
  `avatars/<slug>.json`; `reference_files` are absolute image paths to hand to
  any reference-image tool), the voice registry (`voice_list/save` over
  `voices/<slug>.json`, provider voice IDs), `media_fetch` (URL → workspace
  file) and `extract_last_frame`. `series-library`, `video-composer` and
  `ffmpeg-guide` complete the set. The former vendor templates (`fal-avatar`,
  `fal-cinema`, `fal-image`, `fal-video`, `ltx-video`, `elevenlabs-voice`,
  `elevenlabs-music`) were removed. **Upgrade note**: already installed copies
  of those skills stay in the database and keep working where they are
  attached; teams installed before this change still reference them and do not
  receive the toolkit, which the Studio reports with a banner. Delete those
  organizations and use *Sync studio* to install the current teams. Manifest
  fields (v2 bible, `sora_character_id` and similar) remain readable.
- **Integration packs** `avatar-studio` (Studio Director → Avatar Designer +
  Video Producer), `video-series` and `long-form-video` (v2.0.0) declare no
  vendor variables and reference only the embedded studio skills.
  `TestStudioPacksAreProviderNeutral` rejects vendor names in pack/agent text;
  `TestStudioLibraryHandlers` runs the library handlers against a temporary
  asset root.
- **Studio UI** (`_ui/src/pages/Studio.svelte`, route `/studio`): setup installs
  the four templates and three packs, assigns a provider/model, and opens the
  Toolkit when nothing is assigned. Tabs: Characters, Series, Long Videos,
  Productions, Toolkit.

## Series Studio

Episodic production is filesystem-backed so production workflows and the UI share one durable contract without new REST endpoints:

```
<assets-root>/series/<series-slug>/
  series.json                       # cast + style lock + model policy
  episodes/<NN>/
    episode.json                    # script + shots[] + per-shot provenance
    stills/<shot-id>.png
    shots/<shot-id>.mp4
    final.mp4
```

- **`series-library` skill** (`internal/server/skill_templates/series-library.json`): pure-local tools `series_create/get/list/update`, `episode_create/get/update`, `shots_set`, `shot_update`. Writes are atomic; workspace still/clip/final paths are copied into the persistent episode tree. Episode statuses: `draft|scripted|generating|assembled|published`; shot statuses: `planned|still_ready|generated|approved|failed`. `style.draft_model` / `style.final_model` are free-text preferences naming a configured tool or model (empty = best available). The UI reads `final_video` from this manifest — free-text task regex is only a legacy fallback.
- **Integration pack `video-series`** (`internal/server/integration_packs/video-series/`): org "Series Studio" with Showrunner (head) → Script Writer + Character Designer + Scene Director + Episode Editor. Agents ship with empty provider/model; the Studio setup assigns them. Every stage reads/writes `series_library` state instead of carrying the production only in LLM history, and generation goes through the toolkit.

Note: `internal/server/workflow_seeds/` is legacy/unreferenced — Integration Packs are the supported install mechanism.

## Non-host built-in bookkeeping tools

`builtin-tools-registry.go` owns the validated runtime registry: each entry joins
its wire definition with an executor and an explicit execution class (non-host,
host, or host plus platform host-file admission). API/MCP/workflow discovery,
known-name checks, dispatch and service capability registration derive from that
registry. Schema payloads remain in `builtinToolSchemas` for readability; missing
schemas/executors, duplicates and unset classes invalidate the whole registry
instead of guessing authority or silently returning an empty successful result.
Registry initialization logs failures and disables built-ins. Core service-only
class fallbacks remain, but attached runtime registrations take precedence.
Regression: `internal/server/builtin-tools-registry_test.go`.

`current_time`, `whoami`, `todo_read`, `todo_write`, `get_user_preferences`,
`set_user_preference`, `guide_list` and `guide_get` support Restricted execution
without `execution.host`. Explicit workspace tool permission, feature switches,
live execution identity and existing resource admission still apply.

`current_time` reads the server clock once and returns `datetime`, `utc`
(RFC3339Nano), `timezone`, `unix_seconds` and `utc_offset_seconds`. Optional
`timezone` accepts an IANA name, default UTC; saved preferences are not applied
implicitly. `Local` is refused to avoid depending on host configuration. Embedded
`time/tzdata` keeps zones available in minimal images. Regression:
`internal/server/builtin-tools-current-time_test.go`.

Todo keys include the bound workspace/account and session; sessionless calls use
the run ID, never a shared empty/default key. Chats sends its active turn's
conversation/scratch session ID on server built-in calls via `X-Session-ID`.
Chats exposes todos only as browser Chat tools (the visible todo panel); server
todo entries are hidden there but remain available to other execution surfaces.
Legacy server todo selections in conversations/defaults/presets migrate to Chat
tools via `normalizeChatToolSelections`, including preset equality checks.
Regressions: `_ui/tests/chat-tool-selections.test.mjs`,
`internal/server/builtin-tools-todo-session_test.go`.
Preference tools use the bound run-as account
(not tool arguments or chat-channel metadata). They expose only non-secret
`timezone`, `location` and `language`; application settings and arbitrary keys
are excluded. Sessions automatic prompt injection uses the same filter in
`personal-preferences.go`, so application settings cannot hitchhike into model
requests. Regression: `internal/server/personal-preferences_test.go`, including
a real agent-loop provider request. Public writes atomically refuse to overwrite secret preferences
through `PublicUserPreferenceStorer`. Existing other preference rows are preserved
but no longer exposed or writable through these tools. Guide reads retain the
store's resource scope; guide mutations and unreviewed management tools stay host-only.
Regressions: `builtin-tools-non-host_test.go`, `builtin-tools-whoami_test.go`,
`internal/store/postgres/user-preferences_test.go`.

## Image generation from any model

ChatGPT's web app generates images by having the chat model call a hosted
image tool; a bare model reached through the API does not. AT exposes the same
capability as the built-in `generate_image` tool (non-host, "Other" family), so
an agent on any provider — Claude included — can create images through a
provider that implements `service.ImageProvider`:

- `openai` with an API key → `/v1/images/generations` (`gpt-image-*`, default
  `gpt-image-2.5-flare` when the request names no model; DALL-E and
  `gpt-image-1` are retired upstream, `response_format` is still sent only to
  `dall-e-*` names, which GPT Image models reject).
- `openai` with `auth_type: chatgpt` → `CodexProvider.GenerateImage`, which posts
  to `<codex root>/images/generations` — the endpoint the Codex CLI's
  `image_gen.imagegen` tool uses — with model `gpt-image-2` by default. Usage is
  billed to the ChatGPT subscription and unavailable on Free plans; this is an
  unofficial endpoint and may change. The same method serves
  `/gateway/v1/images/generations` for Codex providers.
- `minimax`.

Image bytes never enter the conversation. With a run work directory (Chats
skill runs, org delegation, Telegram tasks) files are written there and
delivered by the existing artifact collector; otherwise (Chats calling the tool
directly) they are stored as media owned by the caller and returned as
`artifacts`, which the Chats page attaches to the answer. Only PNG/JPEG/GIF/WebP
(sniffed from the bytes) are accepted, and URL results must be HTTPS.
Anthropic has no image-generation model; Claude uses this tool with another
provider. Regressions: `internal/server/builtin-tools-image_test.go`,
`internal/service/llm/openai/codex-images_test.go`.

**Over the gateway MCP endpoint** (OpenCode, Claude Code, any MCP client) the
tool is useful outside AT too. `gwGenMCPCallTool` installs a
`service.ToolContentCollector` and the calling API token rides the context
(`contextWithGatewayToken`). `generate_image` then (1) attaches a **preview**
of each image as MCP `image` content (`imagePreview`, stdlib only: longest side
768 px, JPEG unless the image has transparency, ≤ 8 MiB total), so the calling
model sees what it made without a ~1 MB full-resolution base64 PNG riding in
its context on every later turn, and (2) records `storage_objects.token_id`
on the stored media and returns a `download_url` for
`GET /gateway/v1/media/{id}?key=…`. The key exists because the agent's shell
never sees the API token configured in its MCP client, so the earlier
Authorization-only link was unusable to exactly the agent that asked for the
image. It is 256 random bits per object, only its SHA-256 is stored
(migration 93: `download_key_hash`, `download_expires_at`), and it expires
after 24h; the producing token may still download with `Authorization`.
Responses carry `Referrer-Policy: no-referrer`. The collector is generic:
upstream MCP servers' `image`/`audio` blocks are forwarded through it as well,
and both MCP clients now join all text blocks instead of returning only the
first one. Agent loops have no collector and keep their text-only behaviour.

**Long tool calls over the gateway MCP endpoint.** AT sets no deadline on a
gateway `tools/call`; the request context (client disconnect) is the only
bound. Because a response that writes nothing for minutes is cut by reverse
proxies (nginx 60s, Cloudflare 100s) and by clients' request timeouts,
`serveMCPCall` answers plain JSON when the call finishes within 10s and
otherwise, if the client accepts `text/event-stream`, switches to an SSE
response: a `: keep-alive` comment every 10s, `notifications/progress` when the
request carried `_meta.progressToken` (clients that reset their timeout on
progress then wait indefinitely), and the JSON-RPC result as the final event.
JSON-only clients still get JSON. Gateway HTTP tools no longer carry a 60s
client timeout. Agent loops keep their per-agent `tool_timeout`. Regression:
`TestServeMCPCallKeepsSlowCallsAlive`.

**Using the result** (modelled on fal's MCP, where the result is a durable
URL and display is the client's job). Each gateway artifact also carries
`width`/`height` (header-only decode; WebP parsed by hand to stay stdlib-only),
`expires_at` and a ready `markdown` image, and images are now served
`inline` (still `CSP: sandbox` + `nosniff`) so `![](download_url)` renders in
Claude Desktop, Cursor and similar clients. `expires_in_seconds` sets the key
lifetime per call (clamped to 1 minute .. 7 days, default 24h;
`contextWithGatewayMediaTTL`). Clients that negotiated MCP `2025-06-18`
(the `MCP-Protocol-Version` header) also get one `resource_link` per image;
older clients do not, since an unknown content type can fail their result.
The tool description (`generateImageUsage`) tells the model all of this,
including that an external user does not see the image until it shows the
markdown or saves the file. Work-directory runs keep `files` as paths and add
`images` with dimensions.

**Editing.** `reference_images` (≤5) turns the call into an edit:
`ImageGenerateRequest.ReferenceImages` → Codex `POST <codex root>/images/edits`
(JSON, data: URLs — the Codex CLI's contract) or the API's multipart
`/images/edits` (`image[]` for several). MiniMax returns
`ErrUnsupportedOperation`. References resolve in `image-references.go`: a
media_id visible to the run's account or produced by the calling token, this
installation's own `download_url` (resolved locally with the key check, no
network round trip), a `data:image/…;base64` URL, or a public `https` URL
fetched through a dialer that refuses private, loopback, link-local and CGNAT
addresses at connect time (so redirects and DNS rebinding are covered).
Bounded at 32 MiB per image and 64 MiB total. Regressions:
`internal/server/image-references_test.go`,
`internal/service/llm/openai/image-edit_test.go`.

**Placing media in Chats answers.** Calls from the Chats page (built-in and
MCP-set tool calls send `media_refs: true`; skill runs always do) give each
artifact a `markdown` snippet such as `![name](media:<media_id>)`
(`service.MediaRefMarkdown`, `contextWithChatMediaRefs`). The model copies it
where the image belongs; `MessageContent.svelte` resolves `media:` targets to
the workspace-scoped `api/v1/media/{id}` URL at render time
(`helper/media-ref.ts`) and does not render the same stored part again below
the text. Unplaced artifacts are still attached after the answer. Raw view is
text only: every non-text part is printed as a one-line descriptor
(`[image · name · media:<id> · size]`, inline data URLs never printed) instead
of being rendered. The stored part keeps the media in history, shares and
copies; share/import rewrite `media:` references in text along with
`media_id` (`service.ReplaceMediaRefs`). Shares resolve only media in their
snapshot, otherwise the label is kept. Skill runs write into a server
directory (`<execution root>/chat-runs/<ulid>`); the run is told to name files
only, and `chatArtifactCollection.rewriteText` rewrites any delivered file's
server path left in its answer (foreground result and background status) — a
Markdown target becomes its `media:` reference, a bare mention its file name.
Background summaries in the browser list each file's `markdown`. Before this, the tool description told
every model to "put its markdown in your answer" while Chats results carried
no URL, so models invented broken image links. Regressions:
`internal/service/media-ref_test.go`, `TestChatSkillRunDeliversProducedFiles`,
`_ui/tests/media-ref.test.mjs`, `_ui/tests/chat-message-content.test.mjs`.

**Choosing the provider.** `provider` is optional. When omitted, the tool uses
the only image-capable provider (`openai`/`minimax` type) in the caller's
workspace catalog; with several it fails with an error listing the valid keys
rather than leaving the model to guess one. The default model follows the
provider type (`gpt-image-2`, or `image-01` for MiniMax). A gateway MCP server
or MCP set can pin it: `config.image_generation` (`service.ImageGenerationConfig`,
the *Image generation* panel in both the MCP Sets and MCP Servers editors —
`ImageGenerationSettings.svelte` + `helper/image-generation.ts` — shown once
`generate_image` is enabled) with `provider`, `model` and default
`size`/`quality`/`background`. A set's setting applies wherever the set is
used (agents, Chats, a gateway MCP server listing it); a gateway server's own
setting overrides it for tools that server exposes.

The MCP Servers editor is set-first: the **MCP sets** panel (with a per-set
summary and an edit link to `#/mcps?edit=<id>`, which `Mcps.svelte` opens once
and drops from the URL) is where a server's tools come from. Tools configured
directly on a server (builtin tools, image generation, workflows) and the
WebSocket passthrough sit under a collapsed **Advanced** section, which opens
automatically when an existing server already uses any of them. Nothing changed
in storage: `servers` (set names) and `config` are the same fields.
Pinned provider/model are removed from the advertised schema
(`generateImageToolForConfig`) and enforced on every call
(`applyImageGenerationConfig`); the defaults fill only empty arguments. It
lives in the config JSON, so no migration. Regressions:
`internal/server/gateway-media-download_test.go`,
`internal/server/builtin-tools-image_test.go`,
`internal/service/tool-content_test.go`, `TestGatewayMediaObjectTokenScoping`,
`TestGatewayMediaObjectDownloadKey`.

## `files_get` / `files_put`: agents and workspace Files

Workspace Files (the Files page) live in the storage backend
(`workspaces/<ws>/files/`, filesystem or S3), while tools run in the
execution directory, so before these tools an agent could neither read what
a person uploaded nor publish anywhere but `task_complete`'s
`tasks/<task-id>/`. Both are non-host, feature `files`, and use the same
`files.read`/`files.write` execution checks and storage catalog as the Files
page (`builtin-tools-files.go`):

- `files_get(path, destination?)`: a folder (or empty) lists entries; a file
  is streamed into the run's work directory (relative paths resolve against
  `AT_WORK_DIR`; the write goes through `OpenExecutionRoot`, so it cannot leave
  the execution root).
- `files_put(source, path?, name?, overwrite?)`: copies a finished local file
  into a chosen Files folder through `storeTaskArtifact` (streamed, size and
  mtime rechecked). An existing path is refused unless `overwrite`.

They are backend-neutral: changing storage from filesystem to S3 needs no
agent change. Regression: `TestFilesGetPutRoundTrip` (Linux only, like the
other rooted file tests).

**Files page: folders, bulk upload, share links** (migration 130). Upload
takes several files or a drop onto the list (sequential, per-file errors).
*New folder* uses `blob.FolderStore`: a real directory on the filesystem, and
on S3/GCS the zero-byte `<folder>/` object their consoles and turna also use
(listings skip it; deleting an empty folder removes it, whoever created it). *Share* (`FileShareDialog.svelte`) creates a credential-free link
`<base>/gateway/v1/shared-files/<key>` (`files.write`; 5 minutes – 30 days,
≤20 live per file, key shown once, only its SHA-256 in `file_shares`).
The public route needs no account, always serves `attachment` with
`CSP: sandbox`, counts downloads, and answers 404 for unknown, expired or
revoked keys and while `files` is disabled. Deleting the file removes its
links. Regression: `TestStorageFoldersAndShareLinks`.

## Email servers (`send_email`, Email workflow step)

`internal/service/mailer` is the only sender: `mailer.Send(ctx, MailServer,
Message)` over `smtp` or `nightmail` (files go to `/v1/attachments/upload`
first; stable `Idempotency-Key`). SMTP never sends a password unencrypted except
to loopback. A new provider is a constant, a settings block and validation in
`service/types-mail.go` and a case in `mailer.Send`.

Workspace servers are **node configs of type `email`**
(`service.EmailServerConfig`; any number per workspace; UI Settings → Node
configurations, `POST /node-configs/{id}/test`). `password` and `api_key` are
encrypted; an update that omits one or sends `***` keeps the stored value only
while the server address is unchanged (`keepNodeConfigSecrets`), and `""`
removes it. The installation's notice server (`mail_settings`) is separate and
not reachable by agents.

`send_email` (non-host, "Other" family; `builtin-tools-email.go`) uses only
servers with `allow_agents`, resolved through the run account's
`node_configs.use`. Recipients (to, cc, bcc) are reduced to bare addresses and
checked against `allowed_recipients` (addresses or exact `@domain`; empty =
anyone). Attachments are local files, `files:<path>` or `media:<id>`; local paths
outside the execution root are refused even with host file authority, so server
files cannot be mailed out. Limit: a burst of 60 per server, then one per minute,
per replica. The body is Markdown with raw HTML dropped.

`RotateEncryptionKey` also covers secret variables, secret user preferences and
node configs (`rotate-secrets.go`); it used to skip them, which made them
unreadable. Values the current key cannot open are logged and left unchanged.
Regressions: `builtin-tools-email_test.go`, `mailer/mailer_test.go`,
`postgres/mail_test.go`, `nodes/email-attachments_test.go`.

## `url_fetch` returns readable text

`url_fetch` (host tool, `builtin_http`) converts HTML to Markdown by default
(`html-markdown.go`, stdlib + `x/net/html`: prefers `<main>`/`<article>`,
drops scripts, styles, nav, footer, forms, media and hidden elements, resolves
relative links against the final URL), or to plain text / raw HTML with
`format`. Other text types (JSON, XML, plain) pass through; binary responses
are refused with their type instead of returning mojibake. Charsets are
decoded, non-2xx answers become errors carrying a 500-byte body snippet,
redirects are reported, `timeout` is seconds (default 30, max 120) and
`max_size` caps the returned text (default 100 KB, max 1 MB; the body is read
up to 5 MiB before conversion). It still reaches any address the server can,
like `http_request`. Regression: `internal/server/url-fetch_test.go`.

## `search_web`: hosted web search for any model

`search_web` (host tool, `builtin_http`; named so it never collides with the
`web_search` name provider adapters turn into native search) queries Tavily,
Exa, Brave or Firecrawl with a key read from the workspace variables
`tavily_api_key`, `exa_api_key`, `brave_api_key`, `firecrawl_api_key`
(through `variables.use` when a run is bound). Every provider with a key is
tried in that order; `web_search_provider` names one to try first or `random`.
A 429 puts the provider in an in-memory cooldown (`Retry-After`, default 60s,
1s–15m, per replica) and the next one is tried; all cooling down is an error.
Results are title, URL and a ≤1200-char snippet; reading a result is
`url_fetch`. Regression: `internal/server/builtin-tools-web-search_test.go`.

## Built-in "get" tools take one identifier or a list

Every record-fetching built-in (`agent_get`, `task_get`, `org_get`,
`workflow_get`, `trigger_get`, `skill_get`, `mcp_server_get`, `mcp_set_get`,
`provider_get`, `bot_get`, `variable_get`, `connection_get`, `node_config_get`,
`guide_get`, `llm_observation_get`) goes through `multiGet`
(`internal/server/builtin-tools-multiget.go`).

The failure it fixes: the argument was read as `args["id"].(string)`, so a model
asking for several records in one call sent an array into a single-string read,
got the zero value, and was told **"id is required"** — an argument that was
present and understood by the person reading the call. The same happened for a
comma-separated list and for the plural `ids` key, both of which models produce
unprompted. `multiGetIDs` accepts all of those, trims, drops blanks and
de-duplicates with first-seen order preserved. Splitting is on commas and
newlines only, **never on interior spaces**: several of these arguments accept a
name where an identifier is expected, and names contain spaces.

`multiIDSchema` declares the array form as `anyOf: [string, array<string>]`,
which is what makes the multi-record call discoverable rather than merely
tolerated. That branch has to survive the restrictive Gemini schema subset —
`collapseGeminiAnyOf` keeps a genuine two-branch union — so the tool never
advertises a shape the adapter has stripped.

Response shape is deliberately asymmetric:

- **one identifier** → the fetcher's own JSON and its own error, byte-for-byte
  what the tool returned before. Nothing that works today changes meaning.
- **several** → `{requested, found, failed, results:[{<key>, ok, data|error}]}`
  in the requested order, with each record embedded as JSON rather than a
  re-encoded string. A missing or failing entry is reported **per item**: one
  unknown ID in a list of five must not discard the four that resolved, and a
  single error string would not say which one was at fault.

Bounded at `multiGetLimit` (25, the ceiling `batch_execute` already uses) and
cancellation-checked between entries. Regression:
`internal/server/builtin-tools-multiget_test.go`.

## Code mode (`code_execute`)

`code_execute` (non-host, "Other" family, enabled per agent/MCP server/Chats
setup like any built-in) runs an async JavaScript body in goja whose only
host bindings are `tools["name"](args)`, `searchTools(query)` and `console`,
so a model can chain or fan out several tool calls (built-ins and MCP tools)
and return one composed result instead of routing every intermediate result
through its context. Modelled on OpenCode V2's `execute`.

The toolset is the calling surface's own (`service.ContextWithCodeModeTools`,
built by `codeModeProvider` in `builtin-tools-code-mode.go`): Sessions, org
delegation and Chats background runs pass
their built-ins and `agentMCPTools`; the Chats page sends its selected
built-ins and MCP sets (`code_mode` on `/mcp/call-builtin-tool`), and
browser-side tools (local MCP, extensions, Chat tools) are not reachable.
Without a recorded toolset only built-ins in `BuiltinToolInScope` are offered.
Nested calls use the same dispatch as direct calls (`dispatchBuiltinTool`,
`AuthorizeMCPSetTool`), so execution policy and features still apply.
Excluded: `code_execute`, `batch_execute`, `question`, `ask_user`,
`task_complete`, `task_block`, tools the agent marks as needing confirmation,
and Developer container tools. Tool results that are JSON reach the script as
data, others as strings; failures reject with `Error(message)`. Limits: 256
calls per script, 16 concurrent, 256 KiB code, 256 KiB console output. The
script's deadline is the surface's per-tool deadline but at least 15 minutes
(`codeModeTimeout`, applied where each loop creates the tool context, since a
child context cannot extend it); each nested call keeps the per-tool deadline,
and the result still passes the loopgov 64 KiB cap with spill. The VM is single-threaded: calls run on goroutines
and are settled back on the script goroutine. Nested calls are traced as
`tool` observations under the `code_execute` call when a trace parent exists.
Regression: `internal/server/builtin-tools-code-mode_test.go`.

**Browser tools in Chats scripts** (`code-mode-client-tools.go`). Local MCP
servers and extensions are dialled only by the page, so a Chats
`code_execute` call may send `code_mode.client` (`{id, tools}`: a fresh ID
and the page's browser tools). A script calling one parks it in
`clientToolBroker` (in memory, per replica, owned by account, workspace and
that ID); the page long-polls `GET /api/v1/mcp/client-tool-calls?client=&wait=`
while the call runs, executes the tool like a direct call (per-device
approval, observation) and answers with
`POST …/client-tool-calls/{id}` (`{result}` or `{error}`). For scripts a local
tool's `structuredContent` is sent as JSON when present, and nothing is
clipped: a result over 256 KiB (`SCRIPT_TOOL_RESULT_MAX` = `clientToolMaxResult`)
becomes an error naming the size, in the page and again on the server, since
a JSON document cut mid-way reaches a script as a broken string. Both
`models.use`, feature `builtin_tools`; foreign calls read as 404. A call not
picked up within 30s fails (page gone); the script's own context bounds the
rest. Browser tools never shadow server tools. In MCP code mode the page
hides local MCP tools behind `code_execute` like set tools; extensions stay
listed. Background runs have no page and offer neither. Regressions:
`TestClientCodeModeTools`, `_ui/tests/mcp-feature-tools.test.mjs`.

**MCP code mode** (`mcp_code_mode`, OpenCode's default for MCP): an agent
(`AgentConfig.MCPCodeMode`, Agents → MCP Servers checkbox) or a Chats setup
(`ChatWorkbenchSetup.MCPCodeMode`, workbench → MCP checkbox, on unless explicitly `false`; stored with the
conversation, presets and defaults; also honoured by background runs) can keep
its MCP tools out of the model's tool list. The loop then adds `code_execute`
and appends `mcpCodeModePrompt` to the system prompt: tool names plus the first
sentence of each description (≤200 entries), with schemas available through
`searchTools`. The MCP tools stay dispatchable, so scripts reach them with the
same admission as direct calls. Applied in Sessions, org delegation, Developer
Spaces, Chats background runs and the Chats page. If `code_execute` itself is
not admitted (`mcpCodeModeTool`), the tools are listed normally rather than
hidden out of reach. Regression: `internal/server/mcp-code-mode_test.go`.

**Every surface records a toolset.** Calling `code_execute` through an
`mcpRuntime` (a gateway MCP server, an MCP set) installs the runtime itself
as the toolset (`mcpRuntime.codeModeProvider`) unless the caller already
recorded one: every lazy source is discovered first, and nested calls go
through `CallTool`, i.e. the same routes and admission as a direct
`tools/call` — set tools, upstreams, workflows, inline and HTTP tools and
built-ins. Before this the gateway fell back to its built-ins only. The
workflow `agent_call` node records its built-ins, attached workflows and MCP
tools (`nodes/code-mode.go`; workflow calls re-run `AuthorizeToolHandler`,
`agent_run*` stay out because the node runs them through `AgentRunner`), and
honours `AgentConfig.MCPCodeMode` there too. The shared pieces
(`CodeModeTimeout`, `CodeModeExcludedTools`, `SplitMCPCodeModeTools`,
`MCPCodeModePrompt`) live in `service/code-mode.go`; `code_execute` is a
non-host class in the core fallback of `ExecutionToolClass`.

**Structured results.** MCP clients keep a tool's `outputSchema` and a
result's `structuredContent`/`isError`. Nested script calls carry
`ContextPreferStructuredResults`, so they receive `structuredContent` as JSON
and a result flagged `isError` is returned as `*service.ToolResultError` (its
text as the message), so the script's call rejects instead of resolving to
the failure text. Route fallbacks (`mcpRuntime`, `agentloop.CallMCPTool`)
treat it as settled and do not try another server. The model's own calls
still get the text blocks, errors included.
`outputSchema` never reaches model providers, and the gateway strips it from
`tools/list` because it answers text only. `searchTools(words, {limit})`
ranks by matched words (name over description, default 20) and returns
`output_schema` when declared.

**Gateway accounting.** Over `/gateway/v1/mcp/{name}` a `code_execute` call is
a `tool` observation (source `gateway_mcp`, the API token attached) opening
its own trace, and nested calls are recorded beneath it. Every gateway tool
call, and each nested call of a script, re-checks the token's token/spend
budget (`gatewayMCPTokenLimit`), so a script cannot spend past it. Regressions:
`code-mode-runtime_test.go`, `nodes/agent-call-code-mode_test.go`,
`TestToolResultTextStructured`.

## MCP server instructions, resources and prompts

Both MCP clients (`HTTPMCPClient`, `StdioMCPClient`) keep the initialize
result's `instructions` and `resources` / `prompts` capabilities and implement
`service.MCPServerFeatures` (`internal/service/mcp-features.go`: paginated
`resources/list`, `resources/templates/list`, `resources/read`,
`prompts/list`, `prompts/get`); the execution-bound client re-checks
`mcp.use` on each call. `mcpFeatureSet` (`internal/server/mcp-resources.go`)
collects them per tool surface — `agentMCPTools` (Sessions, org delegation,
Chats background runs) and `mcpRuntime` (Chats, gateway MCP
servers):

- **Instructions** are appended to the system prompt as
  `<mcp_instructions server="…">` blocks (≤8 KiB each); for Chats the set
  tool listing returns them as `instructions`.
- **Resources**: when any connected server declares the capability, two tools
  appear — `list_mcp_resources` (`server?`) and `read_mcp_resource`
  (`server?`, `uri`). Text is returned (≤256 KiB), blobs are described, not
  inlined. Servers are named by their reported name (deduplicated), else URL
  host / command.
- **Prompts** become Chats slash commands `/server:prompt [args]`
  (`GET /mcp/set-tools/{name}` returns `prompts`;
  `POST /mcp/set-tools/{name}/prompt` with `{server, prompt, arguments}`
  renders one, `mcp.use`). Typed words map onto declared arguments in order,
  the last taking the rest; missing required ones are reported. The rendered
  text is sent as a normal user message.

Regression: `internal/server/mcp-resources_test.go`, the MCP prompt case in
`_ui/tests/chat-commands.test.mjs`.

**Elicitation** (protocol `2025-11-25`, now the clients' requested version).
Both clients declare `capabilities.elicitation: {form, url}` and handle
server-initiated messages that arrive while one of their requests is open
(`internal/service/mcp-elicitation.go`): over Streamable HTTP a request on
the response's SSE stream is answered with a separate POST (same session
headers), over stdio by writing to stdin before reading on. `ping` is
answered; other methods get -32601. JSON-RPC errors from servers are now
`*service.MCPError` values (code, message, data) inspectable with
`errors.As`; the message text is unchanged.

- **Form mode** validates the restricted schema (an object of string /
  number / integer / boolean / string-enum properties) and the answer against
  it.
- **URL mode** (`mode: url`, `url`, `elicitationId`) accepts absolute
  http(s) URLs without credentials; AT never fetches them. Accept means the
  person opened the page. `notifications/elicitation/complete` is passed to
  the listener on the context (`ContextWithElicitationComplete`).
- **-32042 URLElicitationRequiredError** on `tools/call`: the client asks
  the person to open every listed URL (`Required`) and, when all are
  confirmed finished, retries the call once (`callToolWithURLElicitation`);
  a decline returns the original error. A completion notification for a
  waiting required URL counts as confirmation.

Every elicitation goes through the `service.Elicitor` on the call's
context. With none installed the answer is `cancel`, so a server never
waits on nobody; an answer that does not fit, a 10-minute timeout or a
stopped run also become `cancel`.

People are reached through `elicitationBroker` (`internal/server/
mcp-elicitation.go`): questions wait in memory on the replica running the
call, owned by the run's account and workspace (≤16 open per account) and
tagged with a scope — `chats`, `session:<id>`. It is
installed for Chats MCP-set and built-in (`code_execute`) calls, Sessions
turns; org delegation clears it, and workflows,
schedules and background runs never have one. `GET /api/v1/mcp/elicitations
?wait=` (≤25 s long-poll) lists the caller's questions and `POST
/api/v1/mcp/elicitations/{id}` answers `{action, content?}`; both
`models.use`, owner-checked, foreign IDs read as 404, content is validated
against the schema. `McpElicitation.svelte` polls while a turn runs and
renders above the composer in Chats and Sessions: a form
(`helper/mcp-elicitation.ts`) with Send / Decline / Cancel and a warning not
to type secrets, or for URL mode the full URL with the host highlighted, a
Punycode warning, and an explicit *Open <host>* button that opens a
`noopener,noreferrer` tab (nothing is opened or prefetched without the
click; required URLs then offer *I finished, continue*).

**Relay through the gateway MCP endpoint** (`gateway-mcp-elicitation.go`).
`initialize` on `/gateway/v1/mcp/{name}` now returns an `Mcp-Session-Id`
and records the client's elicitation modes for it, bound to the server and
the credential (API token or MCP OAuth grant; ≤10k sessions, 24 h). During a
`tools/call` from a session that declared elicitation and accepts SSE, an
upstream's question is sent to that client on the call's SSE response as
`elicitation/create` (id `at-elicit-<ulid>`, mode the client declared;
others are answered cancel) and the client's POSTed JSON-RPC response is
handed back upstream; responses from another session or credential are
refused. Completion notifications are forwarded, and for clients that
declared URL mode a -32042 error is returned to them intact (with its data)
so they open the URL and retry themselves. `ping` and
`notifications/cancelled` are now answered. Sessions are per replica, so
the relay needs sticky routing; without a known session nothing changes.
Regressions: `internal/service/mcp-elicitation_test.go` (HTTP form + URL +
-32042, stdio), `internal/server/mcp-elicitation_test.go`,
`internal/server/gateway-mcp-elicitation_test.go`,
`_ui/tests/mcp-elicitation.test.mjs`.

## MCP Skills extension (SEP-2640)

`io.modelcontextprotocol/skills`: servers publish Agent Skills as resources
(`skill://<path>/SKILL.md` plus sibling files), enumerate them with
`skills/list`, describe one with `skills/get` (also for skills a partial
listing omits) and optionally list directories with
`resources/directory/read` (`directoryRead`). Each entry carries the verbatim
frontmatter and a complete `{uri, digest, size}` manifest, or
`"resources": "dynamic"`. Types and checks are in
`internal/service/mcp-skills.go` (`MCPSkillEntry.Validate`: URI ends in
`/SKILL.md`, last segment = `name`, manifest complete and inside the skill,
`sha256:` digests, ≤512 files and ≤16 MiB; `VerifyMCPSkillFile`;
`ParseSkillFrontmatter` / `SameSkillFrontmatter`). AT's clients declare the
extension and parse it into `MCPServerCapabilities.Skills` / `.DirectoryRead`
(only together with `resources`).

**Host side** (`internal/server/mcp-skills.go`, inside `mcpFeatureSet`, so
Sessions, org delegation, Chats, background runs and gateway servers all get
it): the system prompt names the servers that publish skills;
`list_mcp_skills` lists them (colliding names get `qualified_name`, nothing is
fetched); `read_mcp_skill(server, uri)` is the only loading path: entry from
the listing or `skills/get`, SKILL.md read and verified (size, digest,
frontmatter field by field; one refresh through `skills/get` on mismatch),
then the entry is **held** for the run. `read_mcp_resource` inside a held
skill is answered only from its manifest: listed files are verified (cached
by digest), directories are listed from the manifest, unlisted files are
refused, and verified files that are not UTF-8 are described as blobs.
A file that fails verification is retried once with the entry from
`skills/get` (`readRefreshed`), since the usual cause is a skill updated
after it was listed: a changed supporting file is served under the new
manifest, which replaces the held one, while a changed SKILL.md drops the
held entry and tells the model to load the skill again (the reload uses the
refreshed entry). Without the refresh, a listing taken before the update
kept failing every read and every reload.
Identity is always (server, URI). Attaching the MCP set is the approval;
there is no per-skill prompt. Dynamic skills load unverified. Frontmatter
strings that parse as the same instant compare equal, because YAML
timestamps (`date: 2024-01-01`) are rendered differently by each server's
YAML library and a strict comparison refused valid skills.

Reads of a `skill://` file that no loaded skill holds are verified too
(`resolveSkillForFile`): the innermost parent directory whose SKILL.md the
server answers `skills/get` for (≤8 levels, hits and misses cached per
feature set) is the owner, and a file its manifest lists is checked by size
and digest. Files the manifest does not list stay ordinary resource reads.
This is what makes verification the same on surfaces that keep no state
between tool calls (Chats builds a runtime per call, gateway requests); it
is not a load and holds nothing.

MCP code mode keeps the four resource and skill tools in the tool list
(`isMCPFeatureTool` / `splitMCPCodeModeTools`; `MCP_FEATURE_TOOLS` in
`_ui/src/lib/helper/chat-tools.ts` for the Chats page) and out of the
`code_execute` catalog: they read instructions rather than act, and the
system prompt tells the model to call them directly. Applied in Sessions,
org delegation, Chats background runs and the Chats page.

**Server side** (`internal/server/gateway-mcp-skills.go`): a gateway MCP
server publishes AT skills listed in `config.published_skills` (IDs or names,
≤100, `validatePublishedSkills`) as `skill://<slug>/…` (slug =
`slugifyClaudeName`, which becomes the frontmatter `name`; resource paths
that escape the folder are dropped) and, with
`config.proxy_upstream_skills`, its MCP sets' upstream `skill://` skills
under `skill://upstream.<server>/…` byte for byte (digests stay valid; reads
and dynamic directory listings go to the upstream). Skills resolve per
request under the server's execution identity (`skills.use`); a missing one
is skipped. It answers `resources/list|read|templates/list`,
`resources/directory/read`, `skills/list|get` and advertises `resources` +
the extension in `initialize` and `server/discover`. UI: MCP Servers editor
→ *Skills*. Regressions: `internal/service/mcp-skills_test.go`,
`internal/server/mcp-skills_test.go`,
`TestGatewayPublishesSkillsEndToEnd` (AT's client through AT's gateway),
`TestMCPSkillsStatelessVerification`, `TestChatSessionCodeModeKeepsSkillTools`,
`TestMCPSkillsSupportingFileUpdatedAfterListing`,
`TestMCPSkillsChangedInstructionsNeedReload`,
`_ui/tests/mcp-feature-tools.test.mjs`.

## MCP protocol 2026-07-28 (dual era)

Shared code: `internal/service/mcp-modern.go`. The 2026-07-28 revision drops
`initialize`/sessions: every request carries
`_meta.io.modelcontextprotocol/{protocolVersion,clientInfo,clientCapabilities}`,
servers implement `server/discover`, results carry `resultType`, cacheable
ones `ttlMs`/`cacheScope`, and server questions use Multi Round-Trip
Requests (`resultType: "input_required"` with `inputRequests` +
`requestState`; the client retries with `inputResponses`).

**Clients** (`HTTPMCPClient`, `StdioMCPClient`) open with legacy
`initialize`, so the existing servers cost no extra round trip. If it fails
with a JSON-RPC error or HTTP 400/404/405 (`shouldTryModern`), they call
`server/discover` in the modern shape and switch to modern mode only when
`supportedVersions` contains 2026-07-28; otherwise the original error
stands. Modern mode (`rpc` → `callModern`): `_meta` on every request, no
session headers, `Mcp-Method` / `Mcp-Name` / `Mcp-Param-*` headers (Base64
sentinel encoding, `x-mcp-header` paths from `tools/list`; tools with
invalid annotations are dropped, as the spec requires), JSON-RPC errors read
from 4xx bodies, and an MRTR loop (≤8 rounds) that answers
`elicitation/create` input requests through the installed elicitor (cancel
when none) and echoes `requestState`. Close sends nothing.

**Gateway** (`gateway-mcp-protocol.go`, `gateway-mcp-mrtr.go`): a request
with modern `_meta` is served statelessly (`admitModernMCP`); headers are
validated against the body (`-32020` HeaderMismatch, HTTP 400), unknown
modern versions get `-32022` with `supported`, unknown or legacy-only methods
(`initialize`, `ping`, `logging/setLevel`) HTTP 404 `-32601`. Results get
`resultType` and `_meta.serverInfo`; lists `ttlMs` (60s) and `cacheScope:
private`. `server/discover` and `subscriptions/listen` (acknowledges an
empty filter, since nothing is pushed; keep-alive comments; graceful
completion on shutdown) are served. JSON-RPC string ids are echoed
(`MCPRequest.RPCID`). `x-mcp-header` annotations are stripped from
re-advertised tool schemas (AT's own client sends them upstream). Requests
without `_meta` keep the legacy behaviour unchanged, including
`Mcp-Session-Id` and the SSE elicitation relay. Modern `tools/call`
elicitation uses MRTR: the call runs detached (≤30 min), an upstream
question becomes an `input_required` result whose `requestState` is a random
256-bit handle bound to server, credential and tool (15 min TTL counted
only while no request waits on the call, ≤2000 waiting), the retry delivers
`inputResponses`, a missing answer is asked again, and closing the response cancels the call. State is per replica
(sticky routing, like the legacy relay). Regressions:
`internal/service/mcp-modern_test.go` (modern-only HTTP and stdio servers,
headers, MRTR), `TestGatewayModernProtocol`,
`TestGatewayModernElicitationMRTR`, `TestGatewayModernSubscriptionsListen`,
`TestModernClientAgainstGateway` (AT's client forced into modern mode
against AT's gateway: discover, headers, skills, MRTR).

Not implemented: the Tasks extension, sampling and roots (deprecated), and
`resources/subscribe` change notifications.

## Large images are shrunk before attaching

Chats and Sessions composers pass PNG/JPEG/WebP attachments
through `attachableFile` (`_ui/src/lib/helper/image-resize.ts`): an image
whose longest edge exceeds 2000 px or that is over ~3.75 MiB (~5 MiB base64)
is redrawn on a canvas at the largest size that fits (aspect ratio kept) and
encoded as JPEG, or PNG when it has transparency, lowering quality and then
size until it fits. GIF (animation) and anything the browser cannot decode
are attached unchanged, so this can only make an attachment smaller.
Regression: `_ui/tests/image-resize.test.mjs`.

## Collapsed pastes in composers

Chats and Sessions composers show a multi-line (≥3 lines)
or long (≥400 chars) text paste as `[Pasted ~N lines]`
(`_ui/src/lib/helper/paste-collapse.ts`, `PastedText`). One Backspace after
it (or Delete before it) removes the whole placeholder; the stored text is
substituted when the message is sent or queued. Placeholders are matched only
against the composer's own stored entries, so typing the same text literally
sends it unchanged. File pastes still become attachments. Regression:
`_ui/tests/paste-collapse.test.mjs`.

## Remote marketplaces (install skills and MCP servers)

Migration 106. Marketplaces → *Install from remote* (the default tab; *Published*
is the Claude Code export described above). A `marketplace_sources` row is a
remote **Claude Code plugin marketplace**: `type: url` (an https
`marketplace.json`) or `type: git` (a repository; `owner/repo[@ref]` expands to
GitHub, optional `ref`, `path` and SSH deploy key `credential_id`). A git
repository with no `.claude-plugin/marketplace.json` is shown as one plugin of
its `SKILL.md` folders, so plain skill repositories work. Legacy `generic`
search sources stay as rows but are not browsable; the old
`/marketplace/{search,top,preview,import}` endpoints and the Skills
*Community* tab were removed (Skills links to the Marketplaces page).

Logic is in `internal/server/remote-marketplace.go` (fetch/parse/materialize)
and `remote-marketplace-api.go` (handlers):
`GET /marketplace/sources/{id}/catalog`, `GET …/plugins/{plugin}` (skills,
MCP servers, installed/update markers), `POST …/install`, and
`GET|POST /marketplace/mcp-updates?set_id=`. Plugin sources supported:
relative (git marketplaces only), `github`, `url`, `git-subdir`, `archive`
(sha256 verified); `npm`/`command` are listed as not installable. Skills come
from `skills/**/SKILL.md` (`selectSkillPackages`, shared with git skill
import); MCP servers from `plugin.json` `mcpServers` (inline or file path),
`.mcp.json`, or the marketplace entry when there is no `plugin.json`.

Provenance: skills get `source_type: marketplace`, `source_url` = source ID,
`source_ref` = plugin, `source_path` = package dir, and the existing
update-check/apply routes refetch through the marketplace
(`fetchSkillSourcePackage`). MCP servers become upstreams of a new or chosen
**MCP set**, carrying `MCPUpstream.origin` (source, plugin, server, published
checksum, variable mapping); the UI keeps `origin` on save. `${VAR}`
placeholders are mapped at install to `{{var:key}}` (resolved per call, the
secret is never copied) or literals; unmapped ones fall back to their
`${VAR:-default}`. Updates replace the published config but keep local
auth/proxy/TLS and the mapping.

Safety: remote content is untrusted. Fetches go through the public-address
dialer (`publicImageClient`: https only, no private/loopback/link-local, also
on redirects), with size bounds; git URLs must be https/ssh/scp-like (no local
paths, `file://` or `-` options); relative sources and archive entries cannot
leave their root and symlinks are skipped. stdio servers need
`allow_stdio: true` (an explicit UI confirmation), and servers that run files
shipped inside the plugin (`${CLAUDE_PLUGIN_ROOT}`) are refused because AT does
not install plugin files. A marketplace deploy key is reused only for plugin
repositories on the same host. The routes remain installation administration
(no business policy). Regressions: `internal/server/remote-marketplace_test.go`,
`internal/store/postgres/marketplace-sources_test.go`,
`_ui/tests/remote-marketplace.test.mjs`.

## Memory

Agents get long-term memory from the built-in `memory_*` tools
(`internal/server/builtin-tools-memory.go`, logic in
`internal/service/memoryvault`): an Obsidian-style vault of Markdown notes
under `<assets>/memory/<workspace>/`, so it is never swept by the janitor and
can be opened as a vault in Obsidian itself. Tools: `memory_write`
(replace/append/prepend; frontmatter merged, tags and aliases accumulate,
`created`/`updated` kept), `memory_read`, `memory_search` (all words over
title, name, aliases, tags and text; `#tag` terms filter, nested tags match),
`memory_list`, `memory_links` (outgoing, unresolved and backlinks; without a
note: broken links and orphans), `memory_daily` (timestamped lines in
`daily/YYYY-MM-DD`, in the person's saved timezone) and `memory_delete`.
All are non-host, "Other" family, feature `memory` (child of `agents`).

Scopes are folders: `self` is `agents/<agent-id>/` for the running agent
(from `agentIDFromContext`, which Chats takes from the request, so the agent
must be readable by the run) or `users/<user-id>/` with no agent;
`shared` is `shared/`, read and written by everyone in the workspace. Reads
default to both, links resolve in the note's own scope first, then the other,
then by the shortest path; `shared/Name` names the scope. Every file operation
goes through an `os.Root` at the scope, so names (and symlinks) cannot leave
it; names refuse `..`, hidden segments and Obsidian's forbidden characters.
Writes are atomic (temp + rename) and serialised per scope on the replica;
there is no cross-replica lock, so concurrent writes to one note from two
replicas are last-writer-wins. Bounds: 256 KiB per note, 10k notes per
scope. Search reads the scope on every call (no index), which is fine at
these sizes. Deleting a workspace removes its vault; deleting an account
removes its `users/<id>` folders (shared notes stay). Agent folders survive
agent deletion. External memory MCPs still work through MCP Sets as before.

**Learning loop** (`memory-learn.go`; idea from poteto/brainmaxxing, no code
reused). Every loop whose run has `memory_read` gets an index of note names in
its prompt (`memoryIndexPrompt`, ≤60 notes, sorted by name so an unchanged vault
keeps the prompt cache; Chats fetches `GET /memory/index`). Scope `me` is the
person's own folder from an agent run and is refused where others read the
answer (`memoryRunIsPrivate`). `/reflect` in Chats (`POST /memory/reflect`) has
the conversation's model propose notes from user and assistant text (tool output
is left out): additions to the person's own notes are written, everything else
(shared notes, rewrites) becomes a proposal. In channels everything is a
proposal. *Tidy* in Files → Memory (`POST /memory/meditate`) only proposes.
Notes holding keys or tokens are dropped. Proposals are files under
`proposals/<user>/`, private to that account; approving checks write access
again and refuses (409) a note that changed since, except for appends. Agents
use `memory_propose`. *Learn from past chats* (`POST /memory/ruminate`, own vault)
reads what the person wrote in up to 40 chats per call, newest first (`before`
continues), and only proposes notes for that person. Reflect never runs by itself. Regressions:
`memory-learn_test.go`.

**Files → Memory** (`?view=memory`, `MemoryLibrary.svelte`, API
`internal/server/memory-api.go`) browses vaults: `me` (the caller's
`users/<id>`), `shared` and `agent:<id>` for every agent the store shows the
caller (`ListAgents`/`GetAgent` scoping, so another account's personal agent
is 404). Each vault is read with `shared` so links resolve. Routes:
`GET /memory/vaults` (agents with notes; `?all=true` for every agent),
`GET /memory/notes?vault=&q=&tag=&folder=`, `GET|PUT|DELETE /memory/note`,
`GET /memory/resolve` (where a `[[link]]` points). Reads need
`agents.read`, PUT/DELETE `agents.execute`; an agent's notes additionally need
`agents.write` on it (or being its personal owner), own and shared notes do
not. A PUT stores the edited file verbatim (`Vault.PutRaw`, so removing a tag
removes it) and carries `expect`, the content the editor opened (`""` for a
new note); a mismatch is 409, so a save cannot overwrite an agent's update.
Notes render through `helper/memory-markdown.ts` (raw HTML escaped, no
images, http(s) links only, `[[wikilinks]]` and `#tags` clickable).
Regressions: `TestMemoryAPI`, `_ui/tests/memory-markdown.test.mjs`.
Regressions: `internal/service/memoryvault/vault_test.go`,
`internal/server/builtin-tools-memory_test.go`.

**Channel history.** A channel run's history also contains, under each
earlier timeline message, the newest two agent answers of its thread
(`withChannelThreadReplies`, store `ListChannelAgentReplies`), because a
mention in a channel is answered in a thread and the agent otherwise never
saw its own earlier answers. The 32 KiB history budget counts what is sent
(labels and file notes included); a newest message over the budget is
shortened with `[… message shortened]` instead of leaving the history empty.
Regression: `TestChannelHistoryIncludesThreadAnswers`.

## Developer Spaces

A Developer Space is **a persistent coding environment owned by an account in
a workspace** (`/api/v1/developer-space*`, UI `#/developer-spaces`). An account
may keep **several spaces** (migration 135, no limit); exactly one is its
**default** (partial unique index `WHERE is_default`). The `/developer-space/*`
routes take the space from the `X-AT-Developer-Space` header or `?space=` (the
terminal WebSocket and downloads) and fall back to the default space, which
`EnsureDeveloperSpace` creates on first use; `ResolveDeveloperSpace` is the
single lookup, always scoped to the caller. `GET/POST /developer-spaces`,
`PATCH/DELETE /developer-spaces/{id}` list, create, rename / make default and
delete. Deleting the default promotes the oldest remaining space. Chats stores
the conversation's space as `config.developer_space` ('' = default) and sends
it with every tool call (`developerToolCallRequest.Space`, code mode
`codeModeDeveloper.Space`, background runs `chatRunSetup.DeveloperSpace` →
`contextWithDeveloperSpace`).

**One conversation, several spaces.** Besides its own space
(`developer_space`), a Chats conversation may attach more of the caller's
spaces (`config.developer_spaces`, workbench → Developer Space → *Spaces to work
in*, one tick list with a *main* space, `DeveloperSpacePicker.svelte`; per conversation, never in presets). Every dev_* tool takes an
optional `space` (ID or name); `dev_spaces` lists the own space first, then the
attached ones, with where each runs and whether it is usable.
`developerCallSpace` accepts only attached spaces (an unattached one, even the
caller's own, is a tool error) and ownership is checked again when the space
opens. In another space the conversation's project is not a default, a clone
does not switch the conversation's project, and the result carries `space`
(stored in the `<at-developer-diff>` block so file links open that space).
The page sends `spaces` with each call, background runs and code mode read
`developer_spaces`; the approval mode applies to every space.

MCP servers of attached spaces are offered too, as
`dev_mcpx_<tag>_<server>__<tool>` (`developerMCPToolNameIn`, tag =
`developerSpaceTag`, 6 hex of the space ID's SHA-256), so they never collide
with the own space's `dev_mcp_*` tools. `developerMCPToolsFor` lists each
attached space's servers in parallel (info carries `space`/`space_name`);
`callDeveloperMCPTool` routes a tag back to the attached space and refuses it
once detached. `GET /developer-space/tools?spaces=` passes the set.

Channels: each person picks their own spaces per channel (migration 138:
`channel_developer_state.space` / `spaces` on the `thread_root_id = ''`
row; `GET|PUT /channels/{id}/developer-spaces`, `workspace.read`, only the
caller's own spaces accepted; UI: Channels header → *Spaces*,
`ChannelDeveloperSpacesPanel.svelte`). A channel run puts them on its
context (`channelDeveloper.withSpaces`), so dev_* and MCP tools default to
that main space and reach the attached ones; every shell command still asks
with a card. Spaces deleted since they were chosen are dropped at run time
(`liveDeveloperSpaces`; a deleted main space falls back to the default one). Regressions: `TestDeveloperToolsAcrossAttachedSpaces` (incl.
an attached space's MCP server), `TestChannelDeveloperSpaces`, the
attached-space cases in `_ui/tests/chat-developer.test.mjs`.

**Spaces on the person's own computer** (kind `machine`). `at machine connect`
(`cmd/at/machine.go`, `internal/devmachine`) shares one folder (default
`~/at-workspace`) of any Linux/macOS/Windows computer. The agent dials out
(`GET /gateway/v1/developer-machines/connect`, WebSocket + yamux; AT is the
yamux client, so only AT opens streams), so no port is opened. Pairing: the
page creates a computer with a one-time token (15 min, `POST
/api/v1/developer-machines`), the agent trades it at `POST
/gateway/v1/developer-machines/pair` for a credential (only its SHA-256 is
stored, saved owner-only in `~/.config/at/machine.json`). `--insecure-skip-verify`
(opt-in, saved in that file, `=false` clears it) skips TLS verification for
both pairing and the WebSocket, for self-signed test servers; each start
warns while it is on. Deleting the
computer closes its session at once. Computers belong to the account, not a
workspace (`developer_machines`). A machine space is `machine_id` + `root_path`
(a folder inside the shared one); `devmachine.Driver` implements
`container.Driver`, one `container.Manager` per computer (`Hub.Manager`), so
every tool, the terminal and Git run unchanged: the agent maps `/workspace`
in work dirs, argv and env onto the space folder, runs the embedded devfs
helper in-process (`at-devfs` argv[0]), and refuses roots outside the shared
folder. Commands run as the account that started the agent, in a process
group killed on timeout. Remove/Stop/Purge never delete files on a computer.
An offline computer fails tools at once with an error the model reads.
A command AT gives up on (timeout, cancelled call, lost stream) is killed
with its process group and reported as an error, not an exit status. The
terminal is a real PTY on Linux/macOS/BSD and a ConPTY pseudo console on
Windows 10 1809+ (`agent_windows.go`, pipes only as a fallback), so vim and
other full-screen programs work. dev_bash needs `sh`: on Windows that is Git
for Windows, and its absence is reported as such. `/tmp/at-shells` and
`/tmp/at-jobs` map onto the computer's own temp folder.
Regressions: `internal/devmachine/devmachine_test.go` (real agent over
httptest: exec, stdin, mapping, helper containment, PTY), store
`TestDeveloperSpacesSeveralAndMachines`, `_ui/tests/developer-machines.test.mjs`.

**MCP management and selection.** MCP → My MCPs / Workspace MCPs keeps
ownership separate from runtime (`McpRuntimes.svelte`). Browser servers use
the existing local MCP APIs, OAuth and per-device approval in Chats. Copying
a browser template starts a new record without headers, query or sign-in;
the existing Share with workspace action still shares static headers.
Chats → Tools (`/tools`) groups server sets, built-ins, Developer Space MCPs,
Developer Space tools, assistant tools, browser MCP and extensions. When the
MCP page is unavailable, the management panels open within Tools.

`local_mcp` (browser record IDs) and `developer_mcp` (`spaceID/name` or
`shared:publicationID`) are optional selections on chats, presets and defaults.
An absent field follows the legacy device approvals or attached spaces; []
means none. Explicit selection filters before starting servers and on calls,
independently of `developer_tools`. MCP-only spaces are never attached for file
or shell access. Code mode, browser turns and background runs share the selection;
browser-local servers still need a live tab.

Migration 140: `developer_mcp_publications`, `/developer-space/publications`.
Templates omit env, headers, OAuth and URL queries; command arguments and paths
are explicitly previewed. Review & install opens the recipient's own editor.
Live publications allow selected tools only (no personal OAuth), run with the
publisher's server credentials in a fresh client, and check workspace, caller,
publisher access and server definition on each call. Removal or a config change
revokes the live publication. See `TestDeveloperSpaceMCPServers`,
`TestDeveloperCodeMode`, `_ui/tests/chat-workbench.test.mjs`.

**Space MCPs outside Chats.** The Agents editor, Channels → Spaces & MCP and
Workflows → MCP Config share `SpaceMcpPicker`. An agent's `developer_mcp`
references follow it into Sessions, organization runs and workflow Agent Call.
Personal agents and workflows may name their owner's space servers; workspace
ones may only name live publications (`spaceMCPReferences`). Runtime lookup is
always under the run identity. `spaceMCPToolset` supplies only selected MCP
tools, including to code mode. A workflow accepts `developer_mcp` from a
direct MCP Config edge, intersected with its static configuration so JSON
input cannot add servers. Browser-local MCPs require Chats.

Migration 141 adds `mcp_sets` and `developer_mcp` to the per-person channel
state. The former extends the responding agent's sets; the latter overrides
its space servers (null inherits, [] disables). An override never adds shell
or file tools. Legacy channel agents with Developer Space tools and no MCP
selection still discover the person's attached spaces. Tests:
`TestChannelDeveloperSpaces`, `TestSpaceMCPOwnership`,
`TestAgentCallSpaceMCPWiring`, `TestDeveloperSpaceMCPServers`.

**Agents outside channels** (`agent-developer-tools.go`). With
`AgentConfig.DeveloperRuns` next to `DeveloperTools`, an agent gets the dev_*
tools in Sessions, organization tasks and workflow `agent_call` too, in the
default space of the account the run executes as. The account's own personal
agent follows Chats' auto mode; a shared agent asks for every command, since
somebody else wrote it. Sessions asks with its confirmation dialog, runs nobody
watches refuse. Bots, webhooks, gateway MCP, MCP sign-ins and the agent gateway
never get the tools; schedules do. They stay out of MCP code mode. Regressions:
`agent-developer-tools_test.go`.

**Skills of space MCP servers** (`developer-mcp-features.go`): the selected
servers' instructions, resources and MCP skills reach every agent loop through
`addSpaceFeatures`; each request is admitted again by `withDeveloperMCPClient`.
Shared publications expose tools only. Workflow `agent_call` gets MCP resource
and skill tools (of sets, URLs and spaces) plus dev_* through
`Dependencies.AgentExtras`, one connection set per run so a loaded skill stays
held. Chats does not offer space skills yet. Regression:
`TestSpaceMCPSkillsReachAgents`, `TestWorkflowAgentExtrasLoadSkills`.

**MCP servers inside a space** (`config.mcp_servers`, `developer-mcp.go`,
UI: MCP → My MCPs → Developer Space MCPs). A server is
`stdio` (AT starts `command args…` in the space through `sh -c 'PATH… exec
"$@"'`, in `project`, with `env`, via `container.Manager.StartProcess`, and
speaks MCP over its stdin/stdout with `service.NewStreamMCPClient`) or
`http` (a Streamable HTTP server already listening on the space's
`127.0.0.1:port/path`, reached by `developerHTTPRelay`, an http.RoundTripper
that runs each request inside the space with the devfs `http` operation).
The network path is always the space's own exec channel: no port is
published, the relay dials only 127.0.0.1, never follows redirects and
stops an SSE answer at its JSON-RPC response. It works the same for Docker,
Kubernetes and connected computers. Clients are pooled per space+server
(`developerMCPPool`: one start shared by concurrent callers, restarted when
the definition changes or the process died, closed after 15 min idle or
when the space stops/is deleted; a timed-out call ends the process).
Tools are `dev_mcp_<server>__<tool>` (hash-shortened past 64 chars), routed
by `executeDeveloperTool`, so the page, background runs, channels and code
mode all get them; they need no approval. Header values are stored but
never returned to the page. Routes: `GET/PUT/DELETE
/api/v1/developer-space/mcp-servers` (`?check=true` starts and lists
tools). Regressions: `TestDeveloperSpaceMCPServers` (real agent, stdio and
SSE-answering http servers built from `testdata/mcpecho`), `TestHTTPRelay`,
`TestStartProcessStreamsAndCounts`, `_ui/tests/developer-mcp.test.mjs`.

A third transport, `remote` (`url` + `headers`), reaches any http(s) MCP
server **from inside the space** (devfs `http-url`, proxy variables of the
space apply, ≤5 redirects), so a computer space uses that computer's LAN/VPN
and a container its own network — never the AT server's. https needs CA
certificates in the image. Chats → Tools → Developer Space tools shows the space the
chat works in (server/computer and state) with its servers, attached spaces'
servers labelled by space, and the session sidebar has a *Developer Space*
section. `developer_space` / `developer_spaces` are part of
`ChatWorkbenchSetup` (presets and account defaults carry them;
`NormalizeChatDeveloperSpaces` drops them without the tools); applying a
setup keeps only the reader's own spaces (`ownedDeveloperSpaces`), so a
workspace preset naming its creator's space falls back to the default one.
Regressions: `TestHTTPURLRelay`, the `far` server in
`TestDeveloperSpaceMCPServers`, `TestNormalizeChatDeveloperSpaces`, the space
case in `_ui/tests/chat-workbench.test.mjs`.

A remote server may carry `auth` (`DeveloperMCPAuth` = `LocalMCPAuth`:
scopes, public client ID, issuer override; no static `Authorization` header
beside it) for OAuth sign-in (`developer-mcp-oauth.go`). It is the MCP set
flow with one difference: discovery, dynamic registration, the code exchange
and every refresh go through the space (`developerRelayClient`, devfs
`http-url`), so a server on a computer's LAN/VPN can be signed in to and the
AT host never contacts it; only the browser opens the sign-in page.
`POST /developer-space/mcp-servers/oauth/start {name}` stores the usual
`mcp_oauth_pending` row with `developer_space`/`developer_server`; the shared
`/mcp/oauth/callback` exchanges through that space (re-admitted) and drops the
pooled client. Tokens are the owner's personal connection with provider
`devmcp-<space tag>-<server>` (reserved: MCP set upstreams may not use the
prefix, and the host reconnect flow refuses it); `developerMCPTokenSource`
reads it under the row lock per request. Server lists report `auth_status`
(`signed_in` / `sign_in_required` / `reauth_required`);
`DELETE …/mcp-servers/oauth?name=` signs out, and removing the server deletes
the account. Regression: `TestDeveloperSpaceMCPOAuth`.

Start takes `mode`: `browser` (default, above) or `computer` for spaces on a
connected computer (`developer-mcp-oauth-computer.go`). Then devfs
`oauth-loopback` runs on the computer: it listens on its own `127.0.0.1`,
reports the port, receives `{state, open}` and opens the URL in that
computer's default browser (`xdg-open` / `open` / `rundll32`; only http(s);
`devfs.OpenURL` is swappable for tests), accepts only `/callback` with that
state, and prints the code (RFC 8252 loopback). AT never sees the redirect:
it registers a client for that loopback URI (no reuse, the port changes),
keeps the ceremony in memory (`developerSignIns`, per account, one per
space+server, replica-local like the helper's stream) and exchanges the code
through the space. The page polls `GET …/oauth/sign-ins/{id}` (`DELETE`
cancels), and offers the link to copy when the computer has no browser
opener. For people who can reach the computer but not the sign-in page from
this browser. Regressions: `TestDeveloperSpaceMCPOAuthOnComputer`,
`TestOAuthLoopback`.

**Providers inside a space** (`config.developer_space`, `developer-provider.go`,
UI: Providers → personal OpenAI-compatible provider → *Runs in*). A personal
`openai` provider without an OAuth auth type may name one of its owner's
spaces; its `base_url` is then a model server on that space's own loopback
(`http://127.0.0.1:<port>/…`, http only, port required — Ollama, vLLM,
llama.cpp, LM Studio). `developerProviderTransport` (an http.RoundTripper set
through `config.LLMConfig.HTTPTransport` → `openai.WithTransport`, never
stored) runs each request inside the space with the devfs `http-stream`
operation: one JSON head line `{status, headers}`, then the raw body as it
arrives, so the token stream is live (32 MiB request, 256 MiB answer, 60 min).
Closing the body ends the relay. Unlike browser-local providers this is an
ordinary server-side provider: background runs, channels, agents and the
gateway use it, and usage/budgets apply. Rules: the save stamps the space's
workspace (`DeveloperSpaceRoute.WorkspaceID`) after `GetDeveloperSpace`
finds it among the *caller's* spaces; each request resolves the record owner
live in that workspace (`ResolveWorkspaceAccess`), refuses a context whose
principal is another account, and fails with a readable error when the space
was deleted, is stopped or the feature `developer_spaces` is off. Such a
provider stays personal: scope changes, move-to-workspace, workspace
providers and the provider built-in tools refuse it. `providerFactoryConfig`
attaches the relay where stored providers are built (`cachedWorkspaceProvider`,
`workspaceProviderInfo`); the factory and the discovery client refuse a
config naming a space without its relay, so its 127.0.0.1 is never the
server's. Proxy/TLS settings are cleared (the space is the whole path).
Regressions: `TestDeveloperSpaceProvider` (real agent, discovery and a
chunk-by-chunk stream, sharing and foreign-space refusals),
`TestValidateDeveloperProviderURL`, `TestHTTPStreamRelay`,
`_ui/tests/developer-provider.test.mjs`.

**Managing a space's servers from Chats** (`developer-mcp-tools.go`).
`dev_list_mcp`, `dev_add_mcp` and `dev_remove_mcp` (never named `dev_mcp_*`,
which routes to a server) edit `config.mcp_servers` of the call's space. Add
and remove ask in `ask` *and* `auto` mode, once per call, because the server's
tools then run without asking. Secret values are not arguments: the model
names them in `secret_env` / `secret_headers`, the server is saved without
starting, and the person enters the values on the MCP page. Entered values
survive another `dev_add_mcp` only while the command or address is unchanged.
After a change the conversation's `developer_mcp` selection follows
(`mcp_added` / `mcp_removed` on the result) and the running turn's MCP tools
are rebuilt for its next model call, in the page (`followSpaceMCPChange`) and
in background runs (`developerMCPChanged`). Not offered in channels or inside
`code_execute`. Regressions: `developer-mcp-tools_test.go`,
`_ui/tests/chat-developer.test.mjs`.

**dev_bash keeps a terminal per conversation.** Without `session`, every call
of a conversation (and project) shares one terminal: the working directory
and exported variables carry over, so the model `cd`s once. State lives in
`/tmp/at-shells/<hash of conversation>/`, so conversations never share a
terminal (`developerShellScope`: Chats session ID, channel thread, else
`shared`). A result ends with `[cwd: …]` when the command left the project
folder; `reset: true` starts over; background jobs start in the terminal's
directory. Regression: `TestDeveloperDefaultTerminal`. Migration 83 replaced the old space → repository → worktree model:
each account keeps its oldest space, the repository/worktree tables are dropped,
**Upgrade note**: the dropped rows are gone; files already in the kept volume
stay.

Feature key `developer_spaces` is a child of `agents`. Disabling it hides the
page, every `/api/v1/developer-space*` route and the Chats Developer Space
tools without deleting spaces or volumes; re-enabling restores them.

**Projects are folders**, not records. `/workspace` is a Docker-managed volume;
each top-level folder is a project (created empty or by `POST .../clone`). The
page is laid out like an editor: a lazily-loaded file tree on the left (under
a *Work on <project> in Chats* link), tabs in the middle (CodeMirror files with
Ctrl+S and version-checked saves, diffs), source control on the right, and one
or more terminals at the bottom. Layout and the open project persist in localStorage.

**Every path goes through one containment helper.** `internal/devfs` runs
inside the container for the browser file API and the Chats tools alike:
paths are resolved (following symlinks) and
must remain under the project root, delete removes a link rather than its
target, and content travels on stdin (`ExecArgsInput`) — base64 in argv was
silently capped by the kernel's 128 KiB per-argument limit. Writes carry the
version returned by the read, so a save over a file a Chats tool or the terminal
changed answers 409 and the page offers reload or overwrite. Server-side,
`service.CleanDeveloperPath` refuses absolute paths, backslashes and `..`
before anything reaches the container.

The helper is a static stdlib-only binary (`cmd/at-devfs`, ~3 MB) built for
linux/amd64 and linux/arm64 by `make build-devfs` (run by `make build`,
`make run` and the goreleaser `before` hook) and embedded through
`internal/devfs/devfsbin`. On first file operation per container the Manager
copies it to `/usr/local/bin/at-devfs` (`Manager.EnsureFile` over the optional
`container.FileInstaller` driver interface; Docker uses `docker cp` of a tar
stream, so the image needs no shell or tar) after matching the image platform.
It lives outside `/workspace`, so it is neither user data nor quota. A binary
built without helpers (`go build`/`go test` alone), an unmatched platform or a
failed copy falls back to `devfs.PythonScript` through the image's python3.
Reading files from the volume's host mountpoint was rejected: it breaks with
remote/rootless daemons and would follow user-created symlinks on the host.
`TestPythonParity` runs both implementations on one tree and requires
identical JSON; `TestHelperInStockImage` runs the helper in python-less debian.

**The terminal attaches to the user's own container** (`GET
.../developer-space/terminal?cwd=`), one shell per WebSocket; closing a tab
never stops the container. WebSockets cannot send `X-AT-Workspace-ID`, so this
single endpoint accepts the `workspace_id` query selector
(`nativeWebSocketPath`), with the same admission as a header.

**No chat here: the coding agent is Chats** (migration 114). Developer
Spaces used to carry its own agent loop (sessions, profiles, run receipts,
undo snapshots, steering). It duplicated Chats, so it was removed: the page is
an editor (files, terminal, source control, settings, home), and AI work in a
space is an ordinary Chats turn with the **Developer Space** tool source on.
Migration 114 drops `developer_sessions`, `developer_session_messages`,
`developer_session_snapshots` and `developer_pending_tools`, deletes the
`snapshots`-namespace catalog rows under `developer-sessions/`, and keeps only
`disable_formatter` in `developer_spaces.config`. **Upgrade note**: old
transcripts are gone; snapshot blobs stay in the storage backend under
`workspaces/<ws>/snapshots/developer-sessions/` (SQL cannot reach it), and
`/workspace/.at-snapshots` remains in volumes until removed by hand. Files and
spaces are untouched. Drain old processes first: a run started by an older
version writes to the dropped tables.

**Developer Space tools** (`developer-chat-tools.go`) are `dev_projects`,
`dev_clone`, `dev_read_file`, `dev_glob`, `dev_search`, `dev_write_file`,
`dev_edit_file`, `dev_patch`, `dev_git_status`, `dev_git_diff`,
`dev_git_commit`, `dev_bash`, `dev_bash_output` and `dev_bash_kill`. The
`dev_` prefix keeps them from shadowing host built-ins (`file_read`,
`bash_execute`), and they are not registered as built-ins. `GET
/api/v1/developer-space/tools` (`agents.read`) lists them with the space state,
and `POST /api/v1/developer-space/tools/call` (`agents.execute`) runs one call.
Both use `openDeveloperRuntime`, the context-only admission the page handlers
also use: the caller's own space, live execution identity, `execution.run`.
Tools never start a stopped space. A space that is not running is a tool error
the model reads. `project` (a top-level folder) defaults to the conversation's
project (`config.developer_project`). Each call is recorded as a `tool`
observation on the turn's trace (`origin: developer_space`).

- **Edits** (write, edit, patch) run without asking, are formatted
  (`disable_formatter`), and return `changed` plus a diff against HEAD, or
  `--no-index` for new files. The diff is bounded at 32 KiB. Chats stores the
  diff in the tool result as a marked `<at-developer-diff>` block
  (`helper/chat-developer.ts`) and renders it under the tool row, with file
  links into the Developer Spaces editor (`?project=&file=`).
- **Commands** (`dev_bash`, `dev_bash_kill`) ask in the page first: an inline
  Allow / *Always allow `<cmd> *` in this chat* / Deny card
  (`developerCallNeedsApproval`). Grants live in `config.developer_approvals`
  of that conversation, never in presets. A prefix grant never covers a
  command containing `| ; & $ \` ( ) < >` or a newline. Background runs
  (`chat-background-runs.go`, kind `developer`) offer every tool; a command
  the conversation's mode and grants do not allow (`developer-approval.go`,
  a port of `developerCallNeedsApproval`/`developerCommandRisk`) is left as
  an open call, the run emits `approval` and ends `waiting` like a question.
  The page rebuilds the cards from the transcript (`pendingStoredApprovals`)
  and starts the next run with `approvals: {call_id: once|always|deny}`,
  which executes or refuses them in call order and stores `always` grants
  (and a clone's project) in the conversation config. A new message instead
  closes them as not approved.
  **Approval modes** (`config.developer_mode`, per conversation; named
  presets carry it as `developer_mode` with the Developer Space tools on, the
  account default never does — `PlaygroundDefaultsAPI` drops it and
  `newWorkbenchSetup` resets it, so a new chat starts at `ask`;
  workbench → Developer Space, or the `ask`/`auto`/`allow all`
  label in the composer status line, which cycles): `ask` is the above;
  `auto` runs commands unless `developerCommandRisk`
  (`helper/chat-developer.ts`) names a reason — push/publish, Git history
  rewrites and discarding changes, sudo, `rm` reaching absolute/home/parent
  paths or `rm -r *`, downloads piped into a shell, ssh/scp/rsync to a host,
  raw disk writes, credential files, `eval` — and then asks, offering only an
  exact-command grant; `all` never asks (confirmed when chosen, shown in red).
  The rules are a guard against the obvious, not a sandbox: the container's
  limits remain the boundary. Regressions: `_ui/tests/chat-developer.test.mjs`,
  `TestChatBackgroundRunDeveloperApprovals`, `TestDeveloperCommandRiskMatchesThePage`.
- **Commits** use the repository's `user.name`/`user.email` when set.
  Otherwise they use the run account's name and verified email from `whoami`,
  passed as `GIT_AUTHOR_*`/`GIT_COMMITTER_*`. The identity always comes from
  the bound execution identity, never from arguments. **Push is not a tool**:
  the model is told to ask the user to push from Developer Spaces, where the
  branch is confirmed.
- **Clone** uses the same remote validation as the page, and SSH keys and
  credentials from the persistent home. A successful clone switches the
  conversation's project.

Chats: workbench tab *Developer Space* (`developer_tools` in
`ChatWorkbenchSetup`, so presets and defaults carry the switch; project and
grants are per conversation). Developer Spaces links to
`#/chats?developer=1&project=<p>` (a new chat with the tools on). Opening the
page attaches to an already-running space without starting it. Regressions:
`developer-chat-tools_test.go` (project resolution, names, no push,
`TestDeveloperCommitUsesAccountIdentityInDocker`),
`TestDeveloperSpaceChatRemovalMigration`, `_ui/tests/chat-developer.test.mjs`.

Migration 101's Start/Stop/Reset control receipts and execution suspension
remain (`developer-control.go`): one control owner per space across replicas,
and Stop/Reset close admission before runtime effects. Update and Delete refuse
while another control is open (`ErrDeveloperSpaceBusy`). Regressions:
`developer-control_test.go`, `container/activity_test.go`.

**File management in the explorer.** The tree shows dotfiles by default
(eye toggle, remembered in the layout; `projects` still skips them), filters
names as you type (folders stay while something loaded below matches;
`subtreeMatches`), and creates/renames inline (`TreeDraft`, Enter/blur commit,
Esc cancels). Cut/copy/paste, duplicate (`copyName`: "a copy.go"), drag to
move, copy path, upload of files or whole folders (drop or
`webkitdirectory`; `developer-upload.ts` walks dropped folders, refuses `..`
segments, ≤5000 files, folders created shallowest first, progress strip with
Cancel), "Download as zip" and a details footer. Keys on the tree: arrows,
Enter, F2, Delete, Ctrl+C/X/V/D; Ctrl+Shift+E focuses it. Pure logic is in
`helper/developer-space.ts` (`visibleEntries`, `flattenTree`, `fileKind`,
`previewKind`, `uploadFolders`, `safeRelativePath`).

New helper operations (Go helper and `PythonScript` kept identical, see
`TestPythonParity`): `copy` (links copied as links, never followed; no copy
into itself) and the streamed `cat` / `zip` (`internal/devfs/stream.go`: one
JSON head line, then raw bytes). `cat` takes an offset/length, so
`GET /developer-space/files/raw` answers HTTP Range requests (206,
`Accept-Ranges`) and streams through `StartProcess` instead of buffering;
videos seek, and large downloads use a plain link. Python spaces fall back
to the old buffered read (16 MiB). `GET /developer-space/files/archive`
streams a folder as a zip (links stored as links, ≤50000 files, ≤4 GiB;
needs the helper, else 501). Both raw and archive accept the `workspace_id`
query selector (`nativeBlobReadPath`) because `<video>` and links cannot send
headers. Served types are limited to images (not SVG), video, audio, PDF and
plain text; everything else is `application/octet-stream`, always sandboxed
(`developerContentType`). The editor area previews images (with pixel size),
video, audio and PDF. Computer spaces never need python3: the agent runs the
helper in-process. Regressions: `internal/devfs/stream_test.go`,
`TestParseByteRange`, `TestDeveloperContentTypeNeverServesScript`, the
raw/archive/copy steps in `TestDeveloperMachineEndToEnd`,
`_ui/tests/developer-space.test.mjs`.

**Source control** works on the selected project: NUL-separated
`git status --porcelain=v2` (paths with spaces are safe), per-file diff (untracked
files via `--no-index`), stage/unstage, confirmed discard, commit, branch
switch/create, `pull --ff-only`, and push of the *current* branch only after the
caller confirms that exact name. Pull and push re-validate the origin remote
(no credentials in the URL, no private/loopback hosts), as clone does.

`dev_bash` runs `bash -c` (or `sh` when the image has no bash) with stderr
merged, its own timeout (default 2 min, max 10 min, `timeout -s KILL`) and
head+tail clipping at 30 KB; the command travels in an env var. With
`background: true` it starts detached (`setsid`/`nohup`), logging to
`/tmp/at-jobs/<ulid>.log`, and `dev_bash_output`/`dev_bash_kill` read and stop
it. `session` (a name like `api`) makes `dev_bash` act like a terminal tab:
`developerSessionScript` restores the session's working directory and
exported variables from `/tmp/at-shells/<name>.{cwd,env}` before the command
and saves them after it (also on failure; the exit code is kept), so the model
`cd`s once per session instead of in every command. Sessions are separate; a
background job started with a session runs in its directory
(`developerSessionPrelude`) without changing it. Regression:
`TestDeveloperShellSession` (bash and sh). `dev_patch` applies a multi-file `*** Begin Patch` document
(`developer-patch.go`). It checks every operation first, so a hunk that does
not apply changes nothing. Formatters: gofmt, rustfmt, ruff, project-local
prettier or biome, shfmt, terraform, and clang-format when a `.clang-format`
exists. A missing formatter is skipped. Regressions: `developer-patch_test.go`,
`TestDeveloperPatchJobsAndFormatInDocker`, `TestDeveloperBashInDocker`.

Every `/developer-space/*` route — including reads, because they start the
container — requires `agents.execute`, rebinds the live execution identity and
checks `execution.run`; `GET /developer-space` and the tool list only need
`agents.read`. Containers keep their existing limits (capabilities dropped,
`no-new-privileges`, PID/CPU/RAM/disk quotas). Developer spaces re-add only
`container.PackageManagerCapabilities` (CHOWN, DAC_OVERRIDE, FOWNER, FSETID,
KILL, SETGID, SETUID — a subset of Docker's defaults). With none of them, apt
could download packages but dpkg failed in maintainer scripts. For example,
openssh-client's `groupadd _ssh` could not write `/etc/gshadow`. After 30 minutes idle, or on
Stop, the container is **stopped, not deleted** (`RetainWhenIdle`), so what
the user installed in it survives. Rootless Docker is recommended but not
required: a rootful daemon only logs a warning at container creation, because
AT often runs as a host binary talking to the system daemon. **Reset** deletes
the space and its volume after an explicit confirmation.

The toolbar's settings button edits the space's base image, CPU, memory and
disk limit and the formatter switch (`PUT /developer-space`). Empty CPU/memory
means 2 cores / 4g; `host` means no limit (Docker gets no `--cpus`/`--memory`;
the Kubernetes driver keeps its default). An empty image means
`service.DefaultDeveloperImage` (`debian:13.8-slim`). **AT installs nothing
into a space and checks for no tools.** The image and anything added from the
terminal are the user's responsibility. File explorer and Chats file tools
need nothing in the image (the embedded `at-devfs` helper is copied in; only a
build without helpers falls back to `python3`), while without
`git` source control fails and reports the plain command error. AT does three
things so that any image works:
- `KeepAlive` sets `--entrypoint sleep … infinity`, because stock images exit
  immediately under `docker run -d`.
- The terminal falls back from `bash -l` to `sh -l`.
- A one-line `APT::Sandbox::User "root"` file is written into
  `/etc/apt/apt.conf.d` when that directory exists. With every capability
  dropped, apt cannot switch to its `_apt` user, and downloads die with
  "Method http has died unexpectedly". apk and dnf need nothing.

An image reference is validated strictly (`service.ValidContainerImage`, plus a
flag/whitespace refusal in the driver). Containers carry an `at.config` label
hashing their configuration. A leftover or stopped container is resumed only
when that label matches; changing the image or limits replaces it. That loses
the installed packages, while `/workspace` survives.

**Isolation and Docker inside (opt-in, per space).** Space settings →
*Isolation*: `container` (default, shares the host kernel), `sysbox`
(`config.isolation: "sysbox"`, runtime `sysbox-runc`: root inside maps to an
unprivileged host user through a user namespace and procfs/sysfs are
virtualised; still the host kernel, no hardware virtualization needed) or
`microVM` (`"microvm"`, a Kata Containers runtime, so it gets its own guest
kernel; needs `/dev/kvm`). The runtime is passed as `--runtime`
(`container.Config.Runtime`). The Docker driver reads `docker info` runtimes
once (`isolationRuntimes`; cached, misses re-checked each minute) and reports
`MicroVMRuntime`/`MicroVMNotice` (matched against `KataRuntimeNames`, or the
`containerd-shim-kata-v2` shim with `/dev/kvm`) and
`SysboxRuntime`/`SysboxNotice`; an unavailable option is disabled with its
reason (`helper/developer-isolation.ts`). Choosing one is refused (409) when the
runtime is not reported; an existing space whose runtime disappears refuses to
start (`MissingVMRuntime` / `MissingSysboxRuntime`) rather than silently
becoming a container. *Docker inside* (`config.docker_inside`) requires Sysbox
or microVM (validated in the service type and again in the driver,
`IsIsolatingRuntime`): it drops `no-new-privileges`, raises the PID limit to
4096 and mounts a persistent `at-docker-<hash>` volume at `/var/lib/docker`
(removed by Purge/Reset). With Kata it also adds `DockerDaemonCapabilities`, a
private cgroup namespace and unconfined seccomp/AppArmor (the guest kernel is
the boundary). With Sysbox none of that is passed, and `--cap-drop ALL` /
`--cap-add` are omitted too: Sysbox gives root every capability scoped to the
container's user namespace and ignores AppArmor/custom seccomp. Never
`--privileged`, never the host socket. Sysbox CE maps every container's root to
the same host ID range, so container-to-container isolation is weaker than
container-to-host. AT installs no Docker; the user installs it and runs
`dockerd`. Kubernetes reports neither per-space option (use the sandbox
RuntimeClass in Settings → System for all spaces) and refuses both fields.
These widen the sandbox configuration, so `at.config` changes and the
container is recreated (`/workspace` and home survive). Regression:
`developer-isolation_test.go`, `TestDockerCreateRejectsDockerInsideWithoutVM`,
`TestDockerInsideArgsKeepTheirVolume`, `_ui/tests/developer-isolation.test.mjs`.

**Persistent home (opt-in, per account).** Space settings → *Persistent home*
mounts a second Docker volume (`at-home-<hash of "developer-home:<user>">`) at a
chosen path (default `/root`) and sets `$HOME` to it, so SSH keys, `.gitconfig`
and tool settings survive container rebuilds. It is keyed by account only, so
one home is shared by the account's spaces in every workspace. The settings live
in `user_preferences` (`developer_home`), so no migration is needed. The mount
path must be absolute and outside `/workspace` and system directories
(`container.ValidHomePath`). Home settings are part of `container.Config`, so
enabling or moving the home recreates the container; they are empty when off,
so existing containers keep their `at.config` label. `POST
.../home/files` copies an upload in with `docker cp` (default mode 600), because
exec-based file tools are confined to `/workspace`. `POST .../home/reset`
removes the volume and every managed container mounting it. Deleting an account
does the same (`nativeauth.Auth.OnUserDeleted`). Storage is **not encrypted by AT**:
it relies on the host disk. Chats commands run as the same user and can read
the home, which the UI states. Regression: `internal/service/container/home_test.go`
(including `TestDockerPersistentHome` against real Docker).

Sandboxes run through a backend-neutral `container.Manager` over a
`container.Driver` (`internal/service/container/driver.go`). The Manager owns
what does not depend on the backend: live scopes, activity and idle expiry
(stop vs delete), the `/workspace` boundary, quota checks (`du` run inside the
sandbox) and terminal bookkeeping. The driver owns create/resume, running,
exec, attach, stop, remove and purge. The default driver is `docker.go`,
which uses the host's docker CLI: `DOCKER_HOST` or the docker context selects
a local, rootless or remote daemon. Experimental `internal/service/sandboxkube`
is selected through Settings → System with installation-owned sandbox settings
persisted in PostgreSQL (migration 102). Live backend changes require single-replica
confirmation, cancel/drain local sandbox activity, stop the old backend without
purging persistent storage and apply the new driver. Failed drains suspend execution
until explicit retry; invalid stored credentials leave the UI available for recovery.
Server name, public URL, log level and workspace retention share that versioned
System configuration; bootstrap values are initial defaults only. Other replicas
load saved values on restart. It requires a dedicated
namespace, a built helper image (`ci/Dockerfile.sandbox-helper`), declared CNI/PID
guarantees and **one AT replica**. Kubernetes Stop deletes the pod, preserving
PVCs but not installed system packages; runtime capabilities drive the UI
warning. Static init helpers provide exec supervision, terminals and file
operations without Python/tar. Distributed ownership/activity fencing and
durable run/replay coordination remain unimplemented; `single_replica: true`
remains required. A namespace-wide `at-sandbox-controller` Kubernetes Lease
rejects a second controller at sandbox admission, checks its UID/holder per
operation and renews every 5s. Loss cancels active streams and refuses new work;
clean shutdown drains before clearing the holder. Stale Leases are never stolen
automatically: stop the former controller and inspect orphan Pods before operator
deletion/restart. This is single-controller exclusion, not distributed
fencing/failover. After acquiring the Lease, the first operation stops previous
managed Pods before admitting new work (bounded recovery, UID checks, no PVC
deletion). Shutdown drains streams, stops managed Pods, then releases ownership;
failures keep the Lease held. AT restarts therefore recreate root filesystems
while keeping workspace/home PVCs. See
`docs/developer-spaces-kubernetes.md` and `deploy/kubernetes/sandbox-rbac.yaml`.
Driver/fake API regressions live in `internal/service/sandboxkube/driver_test.go`;
launcher/PTY tests in `internal/sandboxruntime`. Opt-in real kind tests are in
`sandboxkube/integration_test.go`, run by `bash ci/test-sandbox-kubernetes.sh`
(isolated kubeconfig, disposable cluster). They cover exec/PVC/home/TTY and both
stream transports; kindnet does not enforce policy, so this is transport/storage
smoke coverage, not an isolation certification. Fixtures use an administrator,
but sandbox calls impersonate a service account with the shipped Role; negative
checks refuse Secrets, other namespaces and unrelated Leases. Recovery/shutdown
tests verify workload replacement, PVC retention and active-command draining.
Actual cluster CNI/CSI and
multi-node guarantees still need verification. A terminal is a `Terminal` interface rather
than a PTY file, because a Kubernetes exec stream has no local PTY. Adding a
backend means writing a new Driver and choosing it at construction
(`container.NewWithDriver`). Callers do not change. Scope state is still in
process memory, so two AT replicas do not share it. Regressions:
`manager_driver_test.go` (fake driver) and `TestDockerStockImageSandbox` (real
Docker with network: no tools preinstalled, apt install works, install survives
stop, config change starts fresh but keeps `/workspace`; skipped without
Docker). Other regressions:
`developer-spaces_test.go` (store + HTTP, including the migration),
`developer-git_test.go`, `_ui/tests/developer-space.test.mjs`.

## Go Code Style

### Formatting & Imports
- Run `gofmt` on all files. No extra formatter config.
- Group imports in order, separated by blank lines:
  1. Standard library (`"fmt"`, `"context"`, `"net/http"`)
  2. Third-party (`"github.com/rakunlabs/types"`, `"github.com/doug-martin/goqu/v9"`)
  3. Internal (`"github.com/rakunlabs/at/internal/..."`)

### Naming Conventions
- **Files**: lowercase with hyphens (`api-tokens.go`, `http-request.go`)
- **Interfaces**: `-er` suffix (`ProviderStorer`, `KeyRotator`, `EncryptionKeyUpdater`)
- **Structs/Functions**: PascalCase exported, camelCase unexported
- **Variables**: short and descriptive (`ctx`, `err`, `cfg`, `req`, `w`, `r`)
- **JSON tags**: snake_case (`json:"api_key"`, `json:"created_at"`)
- **DB tags**: snake_case on private row structs (`db:"organization_id"`)
- **Config tags**: `cfg:"name"` with flags like `no_prefix`, `default:"value"`

### Types & Data Structures
- **Nullables**: `types.Null[T]` from `github.com/rakunlabs/types` for optional DB fields
- **Slices**: `types.Slice[T]` when custom JSON marshaling is needed, otherwise `[]T`
- **IDs**: generated with `ulid.Make().String()`
- **Timestamps**: `time.Now().UTC().Format(time.RFC3339)`
- **Context**: always first param for I/O functions: `func Foo(ctx context.Context, ...) error`

### Error Handling
- **Always wrap** with context: `fmt.Errorf("failed to create provider: %w", err)`
- **Not-found**: `errors.Is(err, sql.ErrNoRows)` → return `nil, nil` (not an error)
- **No panics** except in Goja JS VM layer (`vm.NewTypeError`)

### Logging
- `slog.Info`, `slog.Error`, etc. with structured fields
- Use `logi.Ctx(ctx)` for contextual logger
- Error values use key `"error"`: `slog.String("error", err.Error())`

### HTTP Handlers (ada framework)
- Signature: methods on `*Server` — `func (s *Server) ListFooAPI(w http.ResponseWriter, r *http.Request)`
- Path params: `r.PathValue("id")` (Go 1.22+ stdlib routing)
- Query parsing: `query.Parse(r.URL.RawQuery)` from `rakunlabs/query` — generic filtering
- Request body: `json.NewDecoder(r.Body).Decode(&req)` with inline struct
- Responses: `httpResponse(w, "message", statusCode)` or `httpResponseJSON(w, data, statusCode)`
- Nil store guard: `if s.store == nil { httpResponse(w, "store not configured", 503); return }`

### Store Pattern
- Single backend (`postgres/`) implements interfaces from `service/at.go`
- Private `fooRow` struct with `db:"..."` tags, converted via `fooRowToRecord(row)`
- SQL built with `goqu` query builder
- Updates re-fetch after write; `RowsAffected() == 0` → return `nil, nil`
- Factory: `store.New(ctx, cfg)` requires `store.postgres.datasource`; startup fails with a descriptive error when unset. Store tests run against a real postgres resolved by `internal/store/postgres/pgtestdb`: `AT_TEST_POSTGRES_DSN`, else the `make env` instance on `localhost:5432`, else a `postgres:15-alpine` testcontainer started once per test process (`AT_TEST_POSTGRES_CONTAINER=1` forces the container). They skip only when none is available; `AT_TEST_POSTGRES_REQUIRED=1` (set in CI) turns that into a failure. Each test gets a private database copied from a per-process template via `internal/store/postgres/postgrestest` (see *Test suite cost* below)

### Tests
- Standard `testing` package, table-driven with `t.Run`
- Pattern: `tests := []struct{name string; ...}{}` → `for _, tt := range tests { t.Run(tt.name, ...) }`
- Hand-written mock structs (no mock framework)
- HTTP tests: `httptest.NewRequest` + `httptest.NewRecorder`, call handler directly
- `t.Helper()` in test helpers
- No `go:generate` directives

#### Test suite cost

`make test` is `go test -v -race ./...`. Two structural costs used to dominate it
(212s → 33s once both were removed); keep them in mind before adding fixtures.

**Password hashing.** The `TestMain` of both `internal/server` and
`internal/nativeauth` calls `nativeauth.LowerPasswordCostForTests`, which lowers
`nativePasswordIterations` to 1000. An encoded PBKDF2 hash is verified with
*its own* iteration count, so a fixture storing `password.Dummy` — built by the
library at the 600k default — paid full production cost on every sign-in (~1.5s
under `-race`). Fixture accounts therefore store `nativeauthtest.PasswordHash`
and sign in with `nativeauthtest.Password`; the same call lowers the
unknown-user comparison target `nativePasswordDummy`. Production keeps the
library default for both, because the dummy must cost what a real hash costs or
the unknown-user path is timeable. A new test package that signs in must do the
same in its own `TestMain`.

**Database fixtures.** `internal/store/postgres/pgtemplate` migrates one
template database per process and hands each test a copy
(`CREATE DATABASE ... TEMPLATE`, ~40ms) instead of running the migration set
(~360ms) and dropping ~80 tables (~165ms). `postgrestest.New` and the store
package's `newTestStore` both use it; `TestMain` calls `Release()` to drop the
template, and a crashed run's leftovers are swept by ULID age on the next run.
Isolation is stronger than the previous per-test table prefix, which remains as
the fallback when the DSN is not URL-shaped or the role lacks `CREATEDB`.
`TestWorkspacePostgresLegacyOwnershipMigration` and `TestAuthRefreshMigrationFrom26`
deliberately keep their own prefixes: they replay historical migration sets.

Deadlines derived from `clock_timestamp()` must be asserted against that clock,
not `time.Now()` — a few milliseconds of skew between the test process and
postgres is normal and says nothing about the behaviour under test
(`TestAuthRefreshCleanupAndDeviceRevocation`).

### Middleware
- Chain: recover → server → CORS → requestid → log → telemetry → [forward-auth] → [admin-token]
- Middleware imports aliased with `m` prefix: `mcors`, `mlog`, `mrecover`, `mrequestid`

## UI Code Style (_ui/)

### PWA

The mobile client is the `_ui/` PWA; the separate Flutter project has been removed.
`public/manifest.webmanifest` uses relative URLs for prefix deployments. The existing
`public/workspace-media.js` owns both workspace media and network-first app navigation
with a public offline fallback. Only `offline.html` is cached; never cache API/auth,
chat or media responses. Bump its offline cache version when updating that page.
Worker activation does not reload pages. `pwa.svelte.ts` captures installation and
online events; Settings exposes installation guidance. The phone navigation uses a
modal dialog; the shell uses dynamic viewport height and safe-area padding.
See `_ui/README.md` for install, deployment and device verification instructions.

### Stack
- **Svelte 5** (runes mode), **Vite 8**, **TailwindCSS 4** (CSS-based config), **TypeScript**
- **Router**: `svelte-spa-router` (hash-based, `#/path`), eager imports
- **HTTP**: `axios` per-domain files, each with `axios.create({ baseURL: 'api/v1' })` (relative, same-origin)
- **Icons**: `lucide-svelte`
- **Package manager**: pnpm

### Component Patterns
- Always `<script lang="ts">` — TypeScript everywhere
- Runes: `$state()`, `$derived()`, `$props()`, `$effect()`, `$bindable()`
- Props: `interface Props { ... }` then `let { items, loading = false }: Props = $props()`
- Events: `onclick={handler}` (Svelte 5 style, not `on:click`)
- Snippets: `{#snippet name(args)}...{/snippet}` and `{@render name(args)}`
- Generic components: `<script lang="ts" generics="T">`
- Conditional classes: `class={["base", condition ? "active" : ""]}`

### API Layer (`src/lib/api/`)
- One file per domain (providers.ts, agents.ts, tasks.ts, etc.)
- Each file: `const api = axios.create({ baseURL: 'api/v1' })`, interface defs, async CRUD functions
- Types: `interface` (not `type`), `snake_case` fields matching backend JSON
- Shared: `ListResult<T>`, `ListParams`, `ListMeta` in `types.ts`
- Error handling in callers: `try/catch` → `addToast(e?.response?.data?.message || 'fallback', 'alert')`
- Streaming: native `fetch` with `ReadableStream` (not axios)

### Styling
- TailwindCSS 4 utility classes inline — almost no `<style>` blocks
- Single dark theme, no light mode and no theme switch. `.dark` is always on
  `<html>` (set in `index.html` and `store.svelte.ts`), so legacy `dark:`
  variants still resolve; write new classes without the prefix.
- Palette (`@theme` in `global.css`, modelled on the OpenCode TUI): `dark-base`
  #0f0d0d ground, `dark-surface` / `dark-elevated` / `dark-highest` for raised
  blocks, `dark-border` / `dark-border-subtle` for rules, `dark-text` /
  `-secondary` / `-muted` / `-faint` for type, `accent` #5c9cf5 (blue), plus
  `oc-peach` (running/selected), `oc-violet`, `oc-green`, `oc-red`. The gray
  scale is remapped onto the same tones; prefer the named tokens.
- Type is JetBrains Mono everywhere (`--font-sans` and `--font-mono`).
- Page backgrounds (`html`, `body`, `.grain-background`) and the app sidebar/
  navbar carry a 2px dither grain (`--grain` in `global.css`, the omp.sh
  texture). `bg-dark-base` alone stays flat; bordered boxes and settings
  sections mask the underlying grain with a flat base-layer fill, which explicit
  background utilities may override. Grain is dropped under `prefers-contrast: more`.
- Solid `bg-accent` fills carry dark ink (`text-dark-base`), never white.
- When `<style>` needs Tailwind: `@reference` the relative path to
  `src/style/global.css` (not `"tailwindcss"`, and not the `@/` alias, which CSS
  does not resolve), so the theme tokens exist inside `@apply`
- `:global()` for styling `{@html}` rendered content or third-party library elements
- Path alias: `@/` maps to `src/`

The app style is square (no `rounded*` on cards, inputs, buttons, badges or
modals), compact (`text-xs`/`text-sm`, `px-3 py-1.5`) and flat: a panel is a
`border border-dark-border` block on the ground (no raised fill) with a
`px-4 py-3 border-b` header strip and a `p-4` body. Table and field labels are
sentence case, never `uppercase tracking-wider`. Raised `bg-dark-surface` is
reserved for things that float (dialogs, menus, popovers, sticky bars) and for
row hover. The shell (sidebar, navbar, settings nav) sits on `dark-base`; the
active nav entry is `bg-dark-elevated` with a peach icon. `DataTable` pins its
last (actions) column while the table scrolls horizontally.
Providers, Agents, Secrets, Features and Tokens are the reference pages.

The `.settings-*` classes in `src/style/global.css` (`@layer components`) exist
only to reproduce that system for the settings and auth surfaces without
repeating long utility strings. They previously defined a *second* design system
— rounded, airier, `text-2xl` titles, top-rules instead of cards — so a single
sidebar click between Permissions and API tokens visibly changed styles. Keep
them in sync with the reference pages; do not let them drift again. Note that
inline utilities beat `@layer components`, so a page that hardcodes `text-2xl`
overrides `.settings-title` — use the shared classes instead.

The full-screen auth gates render outside the app shell (sign-in, first setup,
account recovery, backup codes, mobile approval, the connection splash), so they
carried their own layout — a bare centred column, `text-2xl` heading, rounded
panels — and were the first screen a user saw. They now share
`lib/components/AuthShell.svelte`: a single reference card (header strip with
title/subtitle plus the brand mark on its right, sized to the two title lines,
then a `p-4` `settings-form` body). The mark used to sit in a separate wordmark
block above the card, which only repeated what the title already says. Add a new
gate by rendering `AuthShell` with `title` / `subtitle` /
`width` (`sm` forms, `md` setup, `lg` review screens) rather than a new layout.
Primary/secondary actions in these gates are full-width with
`min-h-11 sm:min-h-0`, the established touch-target pattern, because sign-in is
the one screen that must work on a phone.

### File Naming
- Components: PascalCase (`TaskDetail.svelte`, `KanbanBoard.svelte`)
- TypeScript files: kebab-case (`api-tokens.ts`, `heartbeat-runs.ts`)
- Store files: `*.svelte.ts` with module-level `$state()` exports
- Routes defined in `src/routes.ts` as plain object mapping paths to components

### Checking & Linting
- `pnpm run check` — runs `svelte-check` for type errors
- `oxlint` available as devDep (Rust-based linter, works without config)
- `stylelint` configured for CSS/SCSS with standard + sass-guidelines
- No ESLint or Prettier config
