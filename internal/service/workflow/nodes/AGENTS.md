# internal/service/workflow/nodes — Node Type Registry

## Purpose

Built-in node types. Each file defines one node type and registers it via `init()` → `workflow.RegisterNodeType(typeName, factory)`.

## Adding a New Node Type

1. Create `my-node.go` in this directory
2. Define struct implementing `workflow.Noder` (Type, Validate, Run)
3. Add `init()` calling `workflow.RegisterNodeType("my_node", factory)`
4. The blank import in `register.go` ensures auto-registration

## Node Registry

| File | Type Name | Purpose |
|---|---|---|
| `input.go` | `input` | Passes workflow trigger inputs downstream |
| `output.go` | `output` | Collects final results into Registry outputs; named field ports; sync HTTP response as JSON, file or multipart |
| `llm-call.go` | `llm_call` | Legacy: sends prompt to LLM provider via ProviderLookup. Hidden from the palette; saved graphs still run |
| `agent-call.go` | `agent_call` | Runs a stored agent (`agent_id`: system prompt, model, skills, MCP sets, built-in tools, workflows, connections) or an inline agentic loop; node provider/model override, node system prompt is appended |
| `conditional.go` | `conditional` | JS expression → NodeResultSelection (port routing) |
| `loop.go` | `loop` | JS expression → NodeResultFanOut (parallel branches) |
| `script.go` | `script` | Arbitrary JS execution, 3-port output routing |
| `http-request.go` | `http_request` | HTTP client node with Go templates, selection routing |
| `http-trigger.go` | `http_trigger` | HTTP webhook trigger, passes request body downstream |
| `cron-trigger.go` | `cron_trigger` | Cron schedule trigger, merges static payload + metadata |
| `exec.go` | `exec` | Sandboxed shell execution (`/bin/sh -c`) |
| `email.go` | `email` | Email via a NodeConfig email server (SMTP or Nightmail, `service/mailer`) |
| `channel-post.go` | `channel_post` | Posts in a team channel as the run account (`Dependencies.ChannelPoster`); a mentioned agent starts working |
| `template.go` | `template` | Go text/template rendering with mustache conversion |
| `log.go` | `log` | Log data at configurable level, pass through unchanged |
| `skill-config.go` | `skill_config` | Resource node: outputs skill names for agent_call |
| `mcp-config.go` | `mcp_config` | Resource node: selects registered MCP sets and space MCPs for agent_call; emits `{mcp_sets, urls, developer_mcp?}` on the historical `mcp_urls` port. Space references require a direct config edge and are bounded by its saved selection. Raw `mcp_urls` are honoured for saved graphs but no longer editable |
| `edit-fields.go` | `edit_fields` | Project/set top-level fields on one object or each object in an array |
| `filter.go` | `filter` | Typed AND/OR predicates over items; always emits an array |
| `switch.go` | `switch` | First/all matching rules; stable `case_<id>` handles + fallback |
| `merge.go` | `merge` | Append, zip or scalar-key join over two inputs in one invocation |
| `aggregate.go` | `aggregate` | Collect/count/sum/average/min/max over an array |
| `wait.go` | `wait` | Durable timer/approval boundary; returns NodeResultWait, never sleeps |
| `gate.go` | `gate` | In-run barrier: passes `data` only when the `signal` branch delivered; otherwise stops its branch |
| `decision.go` | `decision` | System 1 typed decision via a `systemone` provider; routes `decided` / `escalate` on confidence |

## Files between nodes (`run-files.go`)

Binary content travels by **reference**, never as bytes in the JSON payload. A
file lives in the run workspace `runs/<run_id>` (exec's `AT_WORK_DIR`) and is
read/written through `service.OpenExecutionRoot`, so containment and
`files.read`/`files.write` admission match the file tools. Paths are refused,
not normalised, when absolute or containing `..`.

- `http_request` with `save_response` streams a 2xx body (≤100 MB) to
  `save_path` (template; default: `Content-Disposition` / URL file name) and
  outputs `file: {path, workspace_path, name, content_type, size_bytes}`.
  Non-2xx bodies are still read inline, so error responses stay inspectable.
- `email` attaches files from its `attachments` field (template, one path per
  line) plus its `attachments` input port, which accepts a file ref, a path, a
  list, `{name, content_base64}` items from Script, or an object wrapping them
  under `file`/`attachments`. ≤20 files / 25 MB total. Attachments are resolved
  **before** dialling SMTP, so a missing file fails the node and sends nothing.
- `email` **inline images** (`inline_images` field + port, same shapes, HTML
  bodies only) are embedded as `multipart/related` parts with a Content-ID —
  the only form mail clients reliably display, since they block `data:` URIs
  and remote images. The body places one with `{{cid "name.png"}}` / `{{cid 0}}`;
  any image the body does not reference is appended, so wiring an image is
  enough. Non-image files are refused. `{{markdown .data}}` renders upstream
  model Markdown to HTML with raw HTML dropped (the text comes from a model,
  not from the template author). Inline images and attachments share the
  20-file / 25 MB bounds per field.
- `llm_call` and `agent_call` emit what they produce as files
  (`run-outputs.go`), each invocation in its own `llm-*` / `agent-*`
  directory so fan-out branches never collide:
  - `llm_call`: images returned in `LLMResponse.InlineImages` (Gemini image
    models) → `files` (`[]` when none) + `image` (first).
  - `agent_call`: the directory is the tools' working directory
    (`ContextWithWorkDir`, i.e. `AT_WORK_DIR` for bash) and the prompt names it;
    inline model images are saved there too. On finish every regular,
    non-hidden file (≤100) is emitted as `files` plus the first image as
    `image`. Without a run workspace the agent still runs and reports `[]`.
  Only known image types (png/jpeg/webp/gif) are stored under image names.
- `llm_call` and `agent_call` take an **`attachments`** input
  (`model-inputs.go`): file refs, run paths, `{name, content_base64}` items or
  `data:` URLs, sent to the model as native `image` / `document` / `audio` /
  `video` content blocks after the prompt (small UTF-8 files as text). ≤10
  files / 20 MB. Types come from the bytes, not the claimed name. Remote
  http(s) URLs are **refused**, not fetched: both nodes are non-host, and a
  fetch would let a restricted workflow reach the server's network — download
  with HTTP Request (`save_response`) and connect its `file`. With nothing
  connected the user message stays a plain string, so existing graphs send
  exactly what they did before.
- **Removed node types**: `image_generate` and `vision_analyze`. Generation
  is an image-output model on LLM Call or an image tool on Agent Call; analysis
  is the `attachments` input. Saved graphs that still contain them fail
  validation with `unknown type` and must be edited. Execution policies that
  list them stay readable, and saving one drops the names
  (`retiredExecutionNodes`). The gateway's `/images/generations` and the
  `ImageProvider` adapters are unaffected.
  Regression: `media-files_test.go`.

### Files in and out of a workflow (webhooks, sync runs, Workflow Call)

The run-file primitives (`RunFile`, `WriteRunFile`, `CleanRunPath`,
`FileContentType`, `SafeFileName`) live in `workflow/run-files.go` so the HTTP
layer shares them; `nodes/run-files.go` keeps short aliases.

- **Inbound** (`server/workflow-files.go: storeWebhookUploads`): a webhook's
  `multipart/form-data` parts are stored under `uploads/` in the run workspace
  and handed on as `files` (refs, with `field`), `file` (first) and `form`
  (text fields). Any other non-text body (PDF, image, octet-stream) becomes
  `file`, named by `Content-Disposition` / `X-File-Name`, else `upload`.
  Duplicate names get a `2-` prefix. JSON/text/urlencoded bodies are untouched
  and the raw `body` input is always kept, so existing workflows are
  unchanged. A storage failure (e.g. no `files.write`) is logged and exposed as
  `upload_error`; it does not fail the delivery. Durable (Wait) webhooks
  enqueue before this step and keep their text body.
- **Outbound**: Output `response_mode` = `json` (default) | `file` |
  `multipart`, with `file_path` (JSON Pointer into the Output's inputs; empty =
  every file ref found, ≤20) and `disposition` (`attachment`/`inline`). The
  Output node resolves and stats the files, so a missing file fails the step,
  then records an `OutputResponse` in a slot shared with fan-out branches
  (first wins, like the early output). `EarlyOutput.Response` /
  `RunResult.Response` carry it to `writeWorkflowSyncResponse`, used by
  webhooks and `POST /api/v1/workflows/run/{id}?sync=true`. File mode streams
  the first file with its own type, `Content-Disposition`, `CSP: sandbox` and
  `nosniff`; multipart mode sends `multipart/mixed` with a `result` JSON part
  (the normal envelope) then one part per file. Both add `X-AT-Run-ID`. Files
  are opened before headers are written, so a vanished file is a 500, not a
  truncated 200. Stored files are opened through the execution root of the
  Output node's context (detached from run cancellation, since the response
  streams after the node returns).
- **Named Output fields**: `fields` (strings or `{name}`) add input ports to
  Output; each connected port is a top-level workflow output. Names must be
  identifiers other than `input`/`output`/`files`; older graphs stored free
  display tags here, which now simply get no port.
- **Workflow Call** adds a `files` port (every file ref in the child's
  outputs) and one port per `output_fields` entry (copied by the editor from
  the child's Output fields), carrying that key alone — so one call returns
  text and a file on separate wires. Children inherit the parent's execution
  context and run workspace, so the refs resolve in the parent unchanged.

Regressions: `output-response_test.go`, server `workflow-files_test.go`,
`_ui/tests/workflow-output-fields.test.mjs`.

`gate` differs from `wait`: it never persists or sleeps, so it needs no durable
launch and works inside Loop. Topological execution means both inputs have
settled when it runs; an inactive or skipped signal branch stops the gate's
branch (reported as `skipped`). Regression: `email-attachments_test.go`.

The five data-operation nodes are registered as non-host execution capabilities in
their own `init()` functions. They use no JS VM, network, secrets or shell. Explicit
workspace node grants still apply. `data-values.go` shares typed literals, predicates
and collection helpers; paths use `workflow.ResolveJSONPointer` / `ValidateJSONPointer`.
Missing, null, false and zero are distinct. Configuration literals store
`value_type` plus a string `value`; only JSON/number/boolean types parse that string.

Input/output is `data` except Merge's `left`/`right` inputs and Switch's named outputs.
Edit Fields preserves object/array shape and reads assignments from the original
item independently. Filter always emits `[]` when nothing matches (it does not stop
the branch). Switch routes the unchanged payload. Merge emits an array; zip/key-join
rows are `{left,right}` pairs so fields cannot collide. Join keys are non-null scalars,
typed and exact; duplicate keys produce all matching pairs in stable input order.
Aggregate emits `data: {value,count}`; empty collect/count/sum are `[]`/0/0 and empty
average/min/max are null. Missing/non-numeric aggregate values fail, never disappear
from a total. Inputs/results are bounded at 10,000 collection items; assignments at
64, conditions at 32, Switch rules at 16 and literals at 32 KiB. Long loops check ctx.

These are per-invocation array operations, **not global fan-out collectors**.
`validateDataNodeInputs` enforces one producer per declared input and rejects a Merge
whose upstream Loop contexts are independent. Nested Loop contexts and static inputs
can merge within each invocation. Existing arbitrary-node OR-join behavior is unchanged.
Regression: `data-nodes_test.go`.

## Patterns

- JS nodes (conditional, loop, script) use `ExecuteJSHandler` from `handler.go` with Goja VM
- Nodes access providers via `reg.ProviderLookup`, skills via `reg.SkillLookup`
- External configs (email SMTP) resolved via `reg.NodeConfigLookup`
- Error prefix convention: `"node_type: detail"` (e.g. `"http_request: failed to execute"`)
- `register.go` is package doc only — no code, just the blank import trigger point
