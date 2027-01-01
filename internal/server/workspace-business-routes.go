package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/rakunlabs/ada"
	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
)

func workspaceBusinessError(w http.ResponseWriter, err error) bool {
	if errors.Is(err, service.ErrAccessDenied) || errors.Is(err, service.ErrWorkspaceRequired) || errors.Is(err, service.ErrWorkspaceConflict) {
		workspaceError(w, err)
		return true
	}
	return false
}

// BusinessRoutePolicy declares admission only after the complete handler/store
// path is scoped. Unlisted routes retain installation-only admission.
type BusinessRoutePolicy struct{ Method, Pattern, Capability, Kind, IDParam string }

func workspaceBusinessPolicies() []BusinessRoutePolicy {
	routes := []BusinessRoutePolicy{
		{"GET", "/info", "workspace.read", "", ""},
		// Every /developer-space/* route starts or uses the caller's container, so
		// even reads require execute; agents.read only lists the space and history.
		{"GET", "/developer-space", "agents.read", "", ""},
		{"PUT", "/developer-space", "agents.execute", "", ""},
		{"POST", "/developer-space/reset", "agents.execute", "", ""},
		{"POST", "/developer-space/start", "agents.execute", "", ""},
		{"POST", "/developer-space/stop", "agents.execute", "", ""},
		{"GET", "/developer-space/home", "agents.read", "", ""},
		{"PUT", "/developer-space/home", "agents.execute", "", ""},
		{"POST", "/developer-space/home/files", "agents.execute", "", ""},
		{"POST", "/developer-space/home/reset", "agents.execute", "", ""},
		{"GET", "/developer-space/terminal", "agents.execute", "", ""},
		{"GET", "/developer-space/files", "agents.execute", "", ""},
		{"GET", "/developer-space/files/content", "agents.execute", "", ""},
		{"PUT", "/developer-space/files/content", "agents.execute", "", ""},
		{"GET", "/developer-space/files/raw", "agents.execute", "", ""},
		{"GET", "/developer-space/files/archive", "agents.execute", "", ""},
		{"POST", "/developer-space/files", "agents.execute", "", ""},
		{"POST", "/developer-space/files/rename", "agents.execute", "", ""},
		{"POST", "/developer-space/files/copy", "agents.execute", "", ""},
		{"POST", "/developer-space/files/upload", "agents.execute", "", ""},
		{"DELETE", "/developer-space/files", "agents.execute", "", ""},
		{"GET", "/developer-space/search", "agents.execute", "", ""},
		{"POST", "/developer-space/clone", "agents.execute", "", ""},
		{"GET", "/developer-space/git/status", "agents.execute", "", ""},
		{"GET", "/developer-space/git/diff", "agents.execute", "", ""},
		{"GET", "/developer-space/git/branches", "agents.execute", "", ""},
		{"POST", "/developer-space/git/stage", "agents.execute", "", ""},
		{"POST", "/developer-space/git/unstage", "agents.execute", "", ""},
		{"POST", "/developer-space/git/discard", "agents.execute", "", ""},
		{"POST", "/developer-space/git/commit", "agents.execute", "", ""},
		{"POST", "/developer-space/git/checkout", "agents.execute", "", ""},
		{"POST", "/developer-space/git/pull", "agents.execute", "", ""},
		{"POST", "/developer-space/git/push", "agents.execute", "", ""},
		{"GET", "/developer-space/mcp-servers", "agents.execute", "", ""},
		{"GET", "/developer-space/publications", "agents.execute", "", ""},
		{"POST", "/developer-space/publications", "agents.execute", "", ""},
		{"DELETE", "/developer-space/publications/{id}", "agents.read", "", ""},
		{"PUT", "/developer-space/mcp-servers", "agents.execute", "", ""},
		{"DELETE", "/developer-space/mcp-servers", "agents.execute", "", ""},
		{"POST", "/developer-space/mcp-servers/oauth/start", "agents.execute", "", ""},
		{"DELETE", "/developer-space/mcp-servers/oauth", "agents.execute", "", ""},
		{"GET", "/developer-space/mcp-servers/oauth/sign-ins/{id}", "agents.execute", "", ""},
		{"DELETE", "/developer-space/mcp-servers/oauth/sign-ins/{id}", "agents.execute", "", ""},
		{"GET", "/developer-space/tools", "agents.read", "", ""},
		{"POST", "/developer-space/tools/call", "agents.execute", "", ""},
		{"GET", "/developer-spaces", "agents.read", "", ""},
		{"POST", "/developer-spaces", "agents.execute", "", ""},
		{"PATCH", "/developer-spaces/{id}", "agents.execute", "", ""},
		{"DELETE", "/developer-spaces/{id}", "agents.execute", "", ""},
		// Computers belong to the account; the store scopes them by owner.
		{"GET", "/developer-machines", "agents.read", "", ""},
		{"POST", "/developer-machines", "agents.execute", "", ""},
		{"PATCH", "/developer-machines/{id}", "agents.execute", "", ""},
		{"DELETE", "/developer-machines/{id}", "agents.execute", "", ""},
		{"POST", "/developer-machines/{id}/pairing", "agents.execute", "", ""},
		// Memory notes: agents.read reads, agents.execute changes; which
		// vaults may be read or changed is decided per agent in memory-api.go.
		{"GET", "/memory/vaults", "agents.read", "", ""},
		{"GET", "/memory/index", "agents.read", "", ""},
		{"POST", "/memory/reflect", "agents.execute", "", ""},
		{"POST", "/memory/meditate", "agents.execute", "", ""},
		{"POST", "/memory/ruminate", "agents.execute", "", ""},
		{"GET", "/memory/proposals", "agents.read", "", ""},
		{"POST", "/memory/proposals/{id}", "agents.execute", "", ""},
		{"GET", "/memory/notes", "agents.read", "", ""},
		{"GET", "/memory/note", "agents.read", "", ""},
		{"PUT", "/memory/note", "agents.execute", "", ""},
		{"DELETE", "/memory/note", "agents.execute", "", ""},
		{"GET", "/memory/resolve", "agents.read", "", ""},
		{"GET", "/trace-export", "workspace.write", "", ""},
		{"PUT", "/trace-export", "workspace.write", "", ""},
		{"POST", "/trace-export/test", "workspace.write", "", ""},
		// Guardrails: workspace policies need workspace.write; installation
		// policies additionally need a platform administrator (store).
		{"GET", "/guardrails", "workspace.write", "", ""},
		{"POST", "/guardrails", "workspace.write", "", ""},
		{"POST", "/guardrails/test", "workspace.write", "", ""},
		{"PUT", "/guardrails/{id}", "workspace.write", "", ""},
		{"DELETE", "/guardrails/{id}", "workspace.write", "", ""},
		// Trace privacy: workspace rules need workspace.write; installation
		// rules and settings additionally need a platform administrator,
		// enforced by the store. Opt-out is per account.
		{"GET", "/trace-privacy/rules", "workspace.write", "", ""},
		{"POST", "/trace-privacy/rules", "workspace.write", "", ""},
		{"PUT", "/trace-privacy/rules/{id}", "workspace.write", "", ""},
		{"DELETE", "/trace-privacy/rules/{id}", "workspace.write", "", ""},
		{"POST", "/trace-privacy/rules/{id}/apply", "workspace.write", "", ""},
		{"GET", "/trace-privacy/settings", "workspace.write", "", ""},
		{"PUT", "/trace-privacy/settings", "platform.manage", "", ""},
		{"GET", "/trace-privacy/opt-out", "workspace.read", "", ""},
		{"PUT", "/trace-privacy/opt-out", "workspace.read", "", ""},
		{"GET", "/bots/video-templates", "platform.manage", "", ""},
		{"POST", "/bots/{id}/start", "bots.write", "bots", "id"},
		{"POST", "/bots/{id}/stop", "bots.write", "bots", "id"},
		{"GET", "/bots/{id}/status", "bots.read", "bots", "id"},
		{"GET", "/api-tokens", "tokens.read", "", ""},
		{"POST", "/api-tokens", "tokens.write", "", ""},
		{"PUT", "/api-tokens/{id}", "tokens.write", "tokens", "id"},
		{"PUT", "/api-tokens/{id}/pause", "tokens.write", "tokens", "id"},
		{"POST", "/api-tokens/{id}/rotate", "tokens.write", "tokens", "id"},
		{"DELETE", "/api-tokens/{id}", "tokens.write", "tokens", "id"},
		{"GET", "/api-tokens/{id}/usage", "tokens.read", "tokens", "id"},
		{"GET", "/api-tokens/{id}/accounts", "tokens.read", "tokens", "id"},
		{"POST", "/api-tokens/{id}/usage/reset", "tokens.write", "tokens", "id"},
		// Provider templates are presentation only: everyone may list them,
		// saving one is provider configuration.
		{"GET", "/provider-templates", "workspace.read", "", ""},
		{"POST", "/provider-templates", "providers.write", "", ""},
		{"PUT", "/provider-templates/{id}", "providers.write", "", ""},
		{"DELETE", "/provider-templates/{id}", "providers.write", "", ""},
		// A routing profile is provider configuration, so it reuses the provider
		// capability rather than a new kind every existing bundle would lack.
		{"GET", "/routing-profiles", "providers.read", "", ""},
		{"POST", "/routing-profiles", "providers.write", "", ""},
		{"GET", "/routing-profiles/{id}", "providers.read", "routing_profiles", "id"},
		{"PUT", "/routing-profiles/{id}", "providers.write", "routing_profiles", "id"},
		{"DELETE", "/routing-profiles/{id}", "providers.write", "routing_profiles", "id"},
		{"GET", "/workflow-node-types", "workflows.read", "", ""},
		// Personal workflows: members with workflows.read create and change
		// their own; workspace workflows still need workflows.write, which
		// the store enforces per record.
		{"POST", "/workflows", "workflows.read", "", ""},
		{"PUT", "/workflows/{id}", "workflows.read", "workflows", "id"},
		{"DELETE", "/workflows/{id}", "workflows.read", "workflows", "id"},
		{"POST", "/workflows/{id}/publish", "workflows.write", "workflows", "id"},
		{"POST", "/workflows/{id}/duplicate", "workflows.read", "workflows", "id"},
		{"POST", "/workflows/run/{id}", "workflows.execute", "workflows", "id"},
		{"POST", "/workflows/run-stream/{id}", "workflows.execute", "workflows", "id"},
		{"GET", "/workflows/{id}/executions", "workflows.read", "workflows", "id"},
		{"GET", "/workflows/{id}/runs", "workflows.read", "workflows", "id"},
		{"GET", "/workflows/{id}/runs/{run}", "workflows.read", "workflows", "id"},
		{"GET", "/workflows/{id}/executions/{execution}", "workflows.read", "workflows", "id"},
		{"POST", "/workflows/{id}/executions/{execution}/{action}", "workflows.execute", "workflows", "id"},
		{"GET", "/workflows/{id}/versions", "workflows.read", "workflows", "id"},
		{"GET", "/workflows/{id}/versions/{version}", "workflows.read", "workflows", "id"},
		{"PUT", "/workflows/{id}/active-version", "workflows.read", "workflows", "id"},
		{"GET", "/workflows/{id}/triggers", "workflows.read", "workflows", "id"},
		{"POST", "/workflows/{id}/triggers", "workflows.read", "workflows", "id"},
		{"GET", "/runs", "workflows.read", "", ""},
		{"POST", "/runs/{id}/cancel", "workflows.execute", "", ""},
		{"GET", "/providers", "providers.read", "", ""},
		{"POST", "/providers", "providers.write", "", ""},
		{"POST", "/providers/claude-auth", "credentials.manage", "", ""},
		{"POST", "/providers/claude-auth/callback", "credentials.manage", "", ""},
		{"POST", "/providers/claude-auth/token", "credentials.manage", "", ""},
		{"POST", "/providers/claude-auth/sync", "platform.manage", "", ""},
		{"POST", "/providers/device-auth", "credentials.manage", "", ""},
		{"GET", "/providers/device-auth-status", "credentials.manage", "", ""},
		{"POST", "/providers/discover-models", "credentials.manage", "", ""},
		{"POST", "/providers/discover-embedding-models", "credentials.manage", "", ""},
		{"POST", "/model-pricing/sync/preview", "platform.manage", "", ""},
		{"POST", "/model-pricing/sync/apply", "platform.manage", "", ""},
		{"POST", "/model-pricing/agent/preview", "platform.manage", "", ""},
		{"GET", "/providers/{key}", "providers.read", "providers", "key"},
		{"PUT", "/providers/{key}", "providers.write", "providers", "key"},
		{"PUT", "/providers/{key}/disable", "providers.write", "providers", "key"},
		{"DELETE", "/providers/{key}", "providers.write", "providers", "key"},
		{"GET", "/provider-budgets/{kind}/{id}", "providers.read", "", ""},
		{"PUT", "/provider-budgets/{kind}/{id}", "providers.write", "", ""},
		{"DELETE", "/provider-budgets/{kind}/{id}", "providers.write", "", ""},
		{"GET", "/provider-budget-overrides/{policy_id}", "providers.read", "", ""},
		{"PUT", "/provider-budget-overrides/{policy_id}", "providers.write", "", ""},
		{"DELETE", "/provider-budget-overrides/{policy_id}/{user_id}", "providers.write", "", ""},
		{"GET", "/virtual-providers", "providers.read", "", ""},
		{"POST", "/virtual-providers", "providers.write", "", ""},
		{"GET", "/virtual-providers/{id}", "providers.read", "", ""},
		{"PUT", "/virtual-providers/{id}", "providers.write", "", ""},
		{"DELETE", "/virtual-providers/{id}", "providers.write", "", ""},
		{"GET", "/virtual-providers/{id}/grants", "providers.read", "", ""},
		{"PUT", "/virtual-providers/{id}/grants", "providers.write", "", ""},
		{"DELETE", "/virtual-providers/{id}/grants/{workspace_id}", "providers.write", "", ""},
		{"GET", "/personal-providers", "personal_providers.manage", "", ""},
		{"GET", "/personal-providers/free-tier-catalog", "personal_providers.manage", "", ""},
		{"GET", "/personal-providers/policy", "workspace.read", "", ""},
		{"PUT", "/personal-providers/policy", "workspace.write", "", ""},
		{"GET", "/personal-providers/{id}/quota", "personal_providers.manage", "", ""},
		{"GET", "/providers/{key}/quota", "providers.read", "", ""},
		{"GET", "/personal-providers/routing-profiles", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/routing-profiles", "personal_providers.manage", "", ""},
		{"GET", "/personal-providers/routing-profiles/{id}", "personal_providers.manage", "", ""},
		{"PUT", "/personal-providers/routing-profiles/{id}", "personal_providers.manage", "", ""},
		{"DELETE", "/personal-providers/routing-profiles/{id}", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers", "personal_providers.manage", "", ""},
		{"GET", "/personal-providers/{id}", "personal_providers.manage", "", ""},
		{"PUT", "/personal-providers/{id}", "personal_providers.manage", "", ""},
		{"PUT", "/personal-providers/{id}/scope", "personal_providers.manage", "", ""},
		{"PUT", "/personal-providers/{id}/disable", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/{id}/move-to-workspace", "personal_providers.manage", "", ""},
		{"DELETE", "/personal-providers/{id}", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/discover-models", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/discover-embedding-models", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/device-auth", "personal_providers.manage", "", ""},
		{"GET", "/personal-providers/device-auth-status", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/claude-auth", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/claude-auth/callback", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/claude-auth/token", "personal_providers.manage", "", ""},
		{"POST", "/personal-providers/claude-auth/sync", "personal_providers.manage", "", ""},
		{"GET", "/approvals/pending", "approvals.read", "", ""},
		{"GET", "/goals/{id}/children", "goals.read", "goals", "id"},
		{"GET", "/goals/{id}/ancestry", "goals.read", "goals", "id"},
		{"GET", "/goals/{id}/projects", "goals.read", "goals", "id"},
		{"GET", "/organizations/{id}/projects", "organizations.read", "organizations", "id"},
		{"GET", "/organizations/{id}/agents", "organizations.read", "organizations", "id"},
		{"POST", "/organizations/{id}/agents", "organizations.write", "organizations", "id"},
		{"PUT", "/organizations/{id}/agents/{agent_id}", "organizations.write", "organizations", "id"},
		{"DELETE", "/organizations/{id}/agents/{agent_id}", "organizations.write", "organizations", "id"},
		// Agents follow the same personal-to-workspace publication model as
		// Skills and MCP Sets. Personal CRUD rides read admission; the store
		// keeps workspace-owned writes and publication behind agents.write.
		{"GET", "/agents", "agents.read", "", ""},
		{"POST", "/agents", "agents.read", "", ""},
		{"POST", "/agents/import", "agents.read", "", ""},
		{"POST", "/agents/import/preview", "agents.read", "", ""},
		{"GET", "/agents/{id}", "agents.read", "agents", "id"},
		{"PUT", "/agents/{id}", "agents.read", "", ""},
		{"DELETE", "/agents/{id}", "agents.read", "", ""},
		{"POST", "/agents/{id}/publish", "agents.write", "", ""},
		{"GET", "/agents/{id}/export", "agents.read", "agents", "id"},
		{"GET", "/agents/{id}/export-json", "agents.read", "agents", "id"},
		{"GET", "/agents/{id}/tasks", "agents.read", "agents", "id"},
		{"GET", "/tasks/{id}/comments", "tasks.read", "tasks", "id"},
		{"POST", "/tasks/{id}/comments", "comments.write", "tasks", "id"},
		{"GET", "/tasks/{id}/labels", "tasks.read", "tasks", "id"},
		{"GET", "/labels/{id}/tasks", "labels.read", "labels", "id"},
		{"POST", "/tasks/{id}/labels/{label_id}", "tasks.write", "tasks", "id"},
		{"DELETE", "/tasks/{id}/labels/{label_id}", "tasks.write", "tasks", "id"},
		{"POST", "/tasks/{id}/checkout", "tasks.write", "tasks", "id"},
		{"POST", "/tasks/{id}/release", "tasks.write", "tasks", "id"},
		{"GET", "/task-board", "tasks.read", "", ""},
		{"GET", "/task-work", "tasks.read", "", ""},
		{"GET", "/tasks/{id}/work", "tasks.read", "tasks", "id"},
		{"GET", "/tasks/{id}/work/file", "tasks.read", "tasks", "id"},
		{"PUT", "/tasks/{id}/work", "tasks.write", "tasks", "id"},
		{"POST", "/tasks/{id}/work", "tasks.execute", "", ""},
		{"PUT", "/task-board", "tasks.write", "", ""},
		{"DELETE", "/task-board", "tasks.write", "", ""},
		// The Playground is the per-account model workbench. History and media
		// are owner-scoped in the handlers, so models.use only gates entry —
		// the same rank as every other execution surface, so members keep it
		// and viewers do not.
		{"POST", "/chat/completions", "models.use", "", ""},
		{"GET", "/chats/conversations", "models.use", "", ""},
		{"POST", "/chats/completions", "models.use", "", ""},
		{"POST", "/chats/speech", "models.use", "", ""},
		{"GET", "/chats/streams/{stream}", "models.use", "", ""},
		{"DELETE", "/chats/streams/{stream}", "models.use", "", ""},
		{"GET", "/chat/sessions/{id}/streams/{stream}", "agents.execute", "", ""},
		{"DELETE", "/chat/sessions/{id}/streams/{stream}", "agents.execute", "", ""},
		{"POST", "/chats/conversations", "models.use", "", ""},
		{"GET", "/chats/conversations/{id}", "models.use", "", ""},
		{"PATCH", "/chats/conversations/{id}", "models.use", "", ""},
		{"DELETE", "/chats/conversations/{id}", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/fork", "models.use", "", ""},
		{"GET", "/chats/conversations/{id}/messages", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/messages", "models.use", "", ""},
		{"DELETE", "/chats/conversations/{id}/messages", "models.use", "", ""},
		{"GET", "/chats/conversations/{id}/branches", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/branches/{branch}/activate", "models.use", "", ""},
		// Background runs execute tools server-side; the execution policy
		// still decides each tool, skill and MCP set like the browser loop.
		{"POST", "/chats/conversations/{id}/run", "models.use", "", ""},
		{"GET", "/chats/conversations/{id}/run", "models.use", "", ""},
		{"DELETE", "/chats/conversations/{id}/run", "models.use", "", ""},
		{"GET", "/chats/conversations/{id}/streams/{stream}", "models.use", "", ""},
		{"DELETE", "/chats/conversations/{id}/streams/{stream}", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/shares/preview", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/shares", "models.use", "", ""},
		{"GET", "/chats/conversations/{id}/share", "models.use", "", ""},
		{"GET", "/chats/shares/{id}", "models.use", "", ""},
		{"PUT", "/chats/shares/{id}", "models.use", "", ""},
		{"DELETE", "/chats/shares/{id}", "models.use", "", ""},
		{"POST", "/chats/shares/{id}/import", "models.use", "", ""},
		{"GET", "/chats/shares/{id}/media/{media}", "models.use", "", ""},
		{"GET", "/chats/defaults", "models.use", "", ""},
		{"PUT", "/chats/defaults", "models.use", "", ""},
		// Named setups are the same per-account payload as the singleton
		// default, so they ride the same entry capability.
		{"GET", "/chats/presets", "models.use", "", ""},
		{"PUT", "/chats/presets", "models.use", "", ""},
		// Which preset a new chat starts with: the same per-account choice.
		{"GET", "/chats/start-preset", "models.use", "", ""},
		{"PUT", "/chats/start-preset", "models.use", "", ""},
		// Team channels: talking is workspace participation; the store scopes
		// every channel by membership, and agent runs are admitted by the
		// run's own execution checks (agents.run, providers.use, budgets).
		{"GET", "/channels", "workspace.read", "", ""},
		{"POST", "/channels", "workspace.read", "", ""},
		{"POST", "/channels/dm", "workspace.read", "", ""},
		{"GET", "/channels/ws", "workspace.read", "", ""},
		{"GET", "/channels/directory", "workspace.read", "", ""},
		{"GET", "/channels/approvals", "workspace.read", "", ""},
		{"GET", "/channels/inbox", "workspace.read", "", ""},
		{"GET", "/channels/threads", "workspace.read", "", ""},
		{"PUT", "/channels/{id}/threads/{message}/follow", "workspace.read", "", ""},
		{"POST", "/channels/{id}/unread", "workspace.read", "", ""},
		{"PUT", "/channels/{id}/notify", "workspace.read", "", ""},
		{"GET", "/channels/search", "workspace.read", "", ""},
		{"GET", "/channels/push/key", "workspace.read", "", ""},
		{"PUT", "/channels/{id}/messages/{message}/reactions", "workspace.read", "", ""},
		{"PUT", "/channels/{id}/messages/{message}/pin", "workspace.read", "", ""},
		{"POST", "/channels/{id}/commands", "workspace.read", "", ""},
		{"POST", "/channels/{id}/messages/{message}/task", "tasks.write", "", ""},
		{"GET", "/channels/{id}/pins", "workspace.read", "", ""},
		{"POST", "/channels/{id}/files", "workspace.read", "", ""},
		{"GET", "/channels/{id}/files/{file}", "workspace.read", "", ""},
		{"DELETE", "/channels/{id}/files/{file}", "workspace.read", "", ""},
		{"GET", "/channels/push/devices", "workspace.read", "", ""},
		{"POST", "/channels/push/devices", "workspace.read", "", ""},
		{"PATCH", "/channels/push/devices/{id}", "workspace.read", "", ""},
		{"DELETE", "/channels/push/devices/{id}", "workspace.read", "", ""},
		{"POST", "/channels/push/unsubscribe", "workspace.read", "", ""},
		{"POST", "/channels/approvals/{id}", "workspace.read", "", ""},
		{"GET", "/channels/settings", "workspace.read", "", ""},
		{"PUT", "/channels/settings", "workspace.read", "", ""},
		{"GET", "/channels/{id}", "workspace.read", "", ""},
		{"PATCH", "/channels/{id}", "workspace.read", "", ""},
		{"GET", "/channels/{id}/developer-spaces", "workspace.read", "", ""},
		{"PUT", "/channels/{id}/developer-spaces", "workspace.read", "", ""},
		{"GET", "/channels/{id}/notes", "workspace.read", "", ""},
		{"PUT", "/channels/{id}/notes", "workspace.read", "", ""},
		{"POST", "/channels/{id}/join", "workspace.read", "", ""},
		{"POST", "/channels/{id}/members", "workspace.read", "", ""},
		{"DELETE", "/channels/{id}/members/{kind}/{member}", "workspace.read", "", ""},
		{"PUT", "/channels/{id}/agents/{agent}/auto-reply", "workspace.read", "", ""},
		{"POST", "/channels/{id}/read", "workspace.read", "", ""},
		{"GET", "/channels/{id}/messages", "workspace.read", "", ""},
		{"POST", "/channels/{id}/messages", "workspace.read", "", ""},
		{"GET", "/channels/{id}/messages/{message}", "workspace.read", "", ""},
		{"PATCH", "/channels/{id}/messages/{message}", "workspace.read", "", ""},
		{"DELETE", "/channels/{id}/messages/{message}", "workspace.read", "", ""},
		{"POST", "/channels/{id}/messages/{message}/stop", "workspace.read", "", ""},
		{"GET", "/chats/workspace-presets", "models.use", "", ""},
		{"POST", "/chats/workspace-presets", "models.use", "", ""},
		{"PUT", "/chats/workspace-presets/{id}", "models.use", "", ""},
		{"DELETE", "/chats/workspace-presets/{id}", "models.use", "", ""},
		{"GET", "/chats/commands", "models.use", "", ""},
		{"PUT", "/chats/commands", "models.use", "", ""},
		{"GET", "/chats/workspace-commands", "models.use", "", ""},
		{"POST", "/chats/workspace-commands", "models.use", "", ""},
		{"PUT", "/chats/workspace-commands/{id}", "models.use", "", ""},
		{"DELETE", "/chats/workspace-commands/{id}", "models.use", "", ""},
		// The personal local-MCP registry and the client-asserted tool
		// observations a local tool call produces. Both are owner-scoped in
		// the handler and ride the Chats entry capability.
		{"GET", "/chats/local-mcp-servers", "models.use", "", ""},
		{"PUT", "/chats/local-mcp-servers", "models.use", "", ""},
		{"POST", "/chats/local-mcp-servers/{id}/reveal", "models.use", "", ""},
		{"GET", "/chats/workspace-local-mcp-servers", "models.use", "", ""},
		{"POST", "/chats/workspace-local-mcp-servers", "models.use", "", ""},
		{"PUT", "/chats/workspace-local-mcp-servers/{id}", "models.use", "", ""},
		{"DELETE", "/chats/workspace-local-mcp-servers/{id}", "models.use", "", ""},
		{"POST", "/chats/workspace-local-mcp-servers/{id}/reveal", "models.use", "", ""},
		{"GET", "/chats/local-mcp-oauth", "models.use", "", ""},
		{"PUT", "/chats/local-mcp-oauth/{id}", "models.use", "", ""},
		{"DELETE", "/chats/local-mcp-oauth/{id}", "models.use", "", ""},
		{"POST", "/chats/local-mcp-oauth/{id}/reveal", "models.use", "", ""},
		{"POST", "/chats/tool-observations", "models.use", "", ""},
		// The personal local-provider registry and the generations the
		// browser reports after calling one; same ownership model.
		{"GET", "/chats/local-providers", "models.use", "", ""},
		{"PUT", "/chats/local-providers", "models.use", "", ""},
		{"POST", "/chats/local-providers/{id}/reveal", "models.use", "", ""},
		{"POST", "/chats/generation-observations", "models.use", "", ""},
		// Agent-bound (context: fork) skills run their agent server-side for
		// the browser loop. Entry rides Chats; the skill and agent are each
		// re-checked by the execution policy (skills.use, agents.run).
		{"POST", "/chats/skill-runs", "models.use", "", ""},
		{"GET", "/chats/skill-runs/{id}", "models.use", "", ""},
		// Chats subagents: owner-scoped child runs. The child's agent,
		// provider and tools are re-checked by the execution policy.
		{"GET", "/chats/subagents", "models.use", "", ""},
		{"POST", "/chats/subagents", "models.use", "", ""},
		{"GET", "/chats/subagents/agents", "models.use", "", ""},
		{"POST", "/chats/subagents/link", "models.use", "", ""},
		{"POST", "/chats/subagents/reported", "models.use", "", ""},
		{"POST", "/chats/subagents/claim", "models.use", "", ""},
		{"GET", "/chats/subagents/{id}", "models.use", "", ""},
		{"DELETE", "/chats/subagents/{id}", "models.use", "", ""},
		// List activity and agent messages between one owner's chats: the
		// handlers scope every read and write by the conversation's owner.
		{"GET", "/chats/activity", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/seen", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/inbox", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/agent-tool", "models.use", "", ""},
		{"GET", "/chats/conversations/{id}/queue", "models.use", "", ""},
		{"POST", "/chats/conversations/{id}/queue", "models.use", "", ""},
		{"DELETE", "/chats/conversations/{id}/queue", "models.use", "", ""},
		// Which tab answers a foreground turn; owner-scoped in the handler.
		{"GET", "/chats/conversations/{id}/presence", "models.use", "", ""},
		{"PUT", "/chats/conversations/{id}/presence", "models.use", "", ""},
		{"DELETE", "/chats/conversations/{id}/presence", "models.use", "", ""},
		// The Playground's tool plane. These endpoints dispatch server-side
		// tools for a browser-driven loop, so they ride the same `models.use`
		// entry capability as the Playground itself; what a caller may actually
		// run is decided one layer down by the workspace execution policy
		// (CheckExecution: tool/inline_tool class, trusted-host for host tools,
		// `platform.files` for the legacy host-path file tools). Admission and
		// execution are deliberately separate: the capability says "may use the
		// workbench", the policy says "may run this".
		{"GET", "/mcp/builtin-tools", "models.use", "", ""},
		{"POST", "/mcp/call-builtin-tool", "models.use", "", ""},
		{"GET", "/mcp/set-tools/{name}", "mcp.use", "", ""},
		{"POST", "/mcp/set-tools/{name}/call", "mcp.use", "", ""},
		{"POST", "/mcp/set-tools/{name}/prompt", "mcp.use", "", ""},
		// Elicitation questions are owner-scoped in the handler.
		{"GET", "/mcp/elicitations", "models.use", "", ""},
		{"POST", "/mcp/elicitations/{id}", "models.use", "", ""},
		// Browser tool calls of code_execute scripts; owner-scoped in the handler.
		{"GET", "/mcp/client-tool-calls", "models.use", "", ""},
		{"POST", "/mcp/client-tool-calls/{id}", "models.use", "", ""},
		// MCP Sets can be personal or workspace-owned. Personal CRUD rides
		// mcp.read; publishing and workspace-owned writes require mcp.write.
		// Using the tools remains a separate
		// mcp.use decision above. Host-level binaries and stdio process lifecycle
		// routes intentionally remain installation administration.
		{"GET", "/mcp/sets", "mcp.read", "", ""},
		{"POST", "/mcp/sets", "mcp.read", "", ""},
		{"POST", "/mcp/sets/import", "mcp.read", "", ""},
		{"POST", "/mcp/sets/import/preview", "mcp.read", "", ""},
		{"GET", "/mcp/sets/{id}", "mcp.read", "", ""},
		{"PUT", "/mcp/sets/{id}", "mcp.read", "", ""},
		{"DELETE", "/mcp/sets/{id}", "mcp.read", "", ""},
		{"POST", "/mcp/sets/{id}/publish", "mcp.write", "", ""},
		{"GET", "/mcp/sets/{id}/export", "mcp.read", "", ""},
		{"POST", "/mcp/sets/{id}/inspect-upstreams", "mcp.read", "", ""},
		{"GET", "/mcp-templates", "mcp.read", "", ""},
		{"GET", "/mcp-templates/{slug}", "mcp.read", "", ""},
		{"POST", "/mcp-templates/{slug}/install", "mcp.read", "", ""},
		// Read-only catalogs the capability-admitted surfaces depend on: the
		// Playground tool picker and the Agents editor both need to enumerate
		// skills, MCP sets and connections to configure an agent. Management of
		// connections stays installation administration. Skills and MCP Sets have
		// personal CRUD plus explicit workspace publication.
		// `ListConnections` blanks credentials for a caller without
		// `credentials.manage`, so the list carries no secret.
		{"GET", "/skills", "skills.read", "", ""},
		{"POST", "/skills", "skills.read", "", ""},
		{"POST", "/skills/import", "skills.read", "", ""},
		{"POST", "/skills/import-url", "skills.read", "", ""},
		{"POST", "/skills/import-url/preview", "skills.read", "", ""},
		{"POST", "/skills/import-skillmd", "skills.read", "", ""},
		{"POST", "/skills/import-files", "skills.read", "", ""},
		{"GET", "/skills/{id}", "skills.read", "", ""},
		{"PUT", "/skills/{id}", "skills.read", "", ""},
		{"DELETE", "/skills/{id}", "skills.read", "", ""},
		{"POST", "/skills/{id}/publish", "skills.write", "", ""},
		{"GET", "/skills/{id}/export", "skills.read", "", ""},
		{"GET", "/skills/{id}/export-md", "skills.read", "", ""},
		{"GET", "/skills/{id}/export-package", "skills.read", "", ""},
		{"GET", "/skills/{id}/files", "skills.read", "", ""},
		{"PUT", "/skills/{id}/files", "skills.read", "", ""},
		{"DELETE", "/skills/{id}/files", "skills.read", "", ""},
		{"GET", "/skills/{id}/update-check", "skills.read", "", ""},
		{"POST", "/skills/{id}/update", "skills.read", "", ""},
		{"GET", "/skill-templates", "skills.read", "", ""},
		{"GET", "/skill-templates/{slug}", "skills.read", "", ""},
		{"POST", "/skill-templates/{slug}/install", "skills.read", "", ""},
		// Connections: reading is open to the workspace; members manage their
		// own personal connections (MCP OAuth accounts among them) on
		// connections.use. The store keeps workspace-owned writes behind
		// connections.write + credentials.manage and hides other accounts'
		// personal rows. Connectors, variable import and the legacy OAuth
		// endpoints remain installation administration.
		{"GET", "/connections", "connections.read", "", ""},
		{"POST", "/connections", "connections.use", "", ""},
		{"GET", "/connections/overview", "connections.read", "", ""},
		{"GET", "/connections/{id}", "connections.read", "", ""},
		{"PUT", "/connections/{id}", "connections.use", "", ""},
		{"DELETE", "/connections/{id}", "connections.use", "", ""},
		// Testing writes the refreshed token back, so it needs the same
		// authority as editing; the store enforces ownership on save.
		{"POST", "/connections/{id}/test", "connections.use", "", ""},
		// Binding edits agents; the agent store applies the personal/workspace
		// agent write rules per agent, and the reference check refuses a
		// personal connection on a workspace agent.
		{"POST", "/connections/{id}/agents", "agents.read", "", ""},
		{"GET", "/connectors", "connections.read", "", ""},
		// MCP OAuth: authorizing an account for an MCP upstream the caller may
		// use. A shared (workspace) target is re-checked in the handler, and
		// the callback is bound to the starting account/session by the store.
		{"POST", "/mcp/oauth/start", "mcp.use", "", ""},
		{"GET", "/mcp/oauth/callback", "mcp.use", "", ""},
		// The OAuth upstreams of usable sets with the caller's own account
		// status; no URLs beyond the origin, headers or tokens.
		{"GET", "/mcp/oauth/accounts", "mcp.use", "", ""},
		// AT as the MCP authorization server. Consent and the account's own
		// grants ride mcp.use (the store re-checks the server and binds the
		// grant to the authenticated account); pre-registered clients are MCP
		// server management.
		{"GET", "/mcp-auth/authorize", "mcp.use", "", ""},
		{"POST", "/mcp-auth/authorize", "mcp.use", "", ""},
		{"GET", "/mcp-auth/grants", "mcp.use", "", ""},
		{"DELETE", "/mcp-auth/grants/{id}", "mcp.use", "", ""},
		{"DELETE", "/mcp-auth/grants/{id}/consent", "mcp.use", "", ""},
		{"GET", "/mcp/servers/{id}/oauth-clients", "mcp.write", "", ""},
		{"POST", "/mcp/servers/{id}/oauth-clients", "mcp.write", "", ""},
		{"DELETE", "/mcp/servers/{id}/oauth-clients/{client}", "mcp.write", "", ""},
		// Chat sessions are per-account: rows are owner-scoped in the handlers
		// and the list predicate (an administrator additionally sees ownerless
		// bot/legacy rows), so the capability only gates entry — agents.read
		// to look, agents.execute to create sessions and drive the agentic
		// loop. No Kind/IDParam: the resource decision is ownership, which the
		// admission middleware cannot express.
		{"GET", "/chat/sessions", "agents.read", "", ""},
		{"POST", "/chat/sessions", "agents.execute", "", ""},
		{"GET", "/chat/sessions/{id}", "agents.read", "", ""},
		{"PUT", "/chat/sessions/{id}", "agents.execute", "", ""},
		{"DELETE", "/chat/sessions/{id}", "agents.execute", "", ""},
		{"GET", "/chat/sessions/{id}/messages", "agents.read", "", ""},
		{"POST", "/chat/sessions/{id}/messages", "agents.execute", "", ""},
		{"POST", "/chat/sessions/{id}/steer", "agents.execute", "", ""},
		{"DELETE", "/chat/sessions/{id}/messages", "agents.execute", "", ""},
		{"POST", "/chat/sessions/{id}/confirm", "agents.execute", "", ""},
		{"POST", "/media", "models.use", "", ""},
		{"GET", "/media", "models.use", "", ""},
		{"GET", "/media/{id}", "models.use", "", ""},
		{"DELETE", "/media/{id}", "models.use", "", ""},
		// Usage and traces are workspace data (cost_events and llm_calls carry
		// workspace_id), so they ride their registry capabilities. The role
		// ladder places both at admin rank: they were installation-only
		// surfaces, and trace bodies carry full prompts.
		{"GET", "/usage/summary", "usage.read", "", ""},
		{"GET", "/usage/grouped", "usage.read", "", ""},
		{"GET", "/usage/timeseries", "usage.read", "", ""},
		{"GET", "/usage/budgets", "usage.read", "", ""},
		{"GET", "/llm-calls", "traces.read", "", ""},
		{"GET", "/llm-calls/traces", "traces.read", "", ""},
		{"GET", "/llm-calls/conversations", "traces.read", "", ""},
		{"GET", "/llm-calls/{id}", "traces.read", "", ""},
		// Scores and bookmarks are a reader's annotations on data they can
		// already see, so they ride the read capability. Deleting another
		// account's annotation is refused by the store unless the caller
		// is a workspace admin.
		{"GET", "/traces", "traces.read", "", ""},
		{"GET", "/traces/facets", "traces.read", "", ""},
		{"GET", "/traces/sessions", "traces.read", "", ""},
		{"GET", "/traces/sessions/{id}", "traces.read", "", ""},
		{"GET", "/traces/{id}", "traces.read", "", ""},
		{"POST", "/traces/{id}/scores", "traces.read", "", ""},
		{"DELETE", "/traces/scores/{id}", "traces.read", "", ""},
		{"PUT", "/traces/{id}/bookmark", "traces.read", "", ""},
	}
	for _, kind := range []string{"organizations", "agents", "goals", "projects", "tasks", "labels", "approvals", "workflows", "bots"} {
		routes = append(routes, BusinessRoutePolicy{"GET", "/" + kind, kind + ".read", "", ""}, BusinessRoutePolicy{"POST", "/" + kind, kind + ".write", "", ""}, BusinessRoutePolicy{"GET", "/" + kind + "/{id}", kind + ".read", kind, "id"}, BusinessRoutePolicy{"PUT", "/" + kind + "/{id}", kind + ".write", kind, "id"})
		if kind != "approvals" {
			routes = append(routes, BusinessRoutePolicy{"DELETE", "/" + kind + "/{id}", kind + ".write", kind, "id"})
		}
	}
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		cap := "comments.write"
		if method == "GET" {
			cap = "comments.read"
		}
		routes = append(routes, BusinessRoutePolicy{method, "/comments/{id}", cap, "comments", "id"})
	}
	return routes
}

// sharedPlatformRoutes are installation-wide routes that every signed-in
// member may reach, not just administrators. Guides are the in-product
// documentation surface: `/docs` is open to all authenticated users, so gating
// its content behind the admin role only produced a broken page for everyone
// else.
//
// Reading the feature catalog is the other one. It is how the UI decides which
// surfaces exist at all, and `isFeatureEnabled` reports *enabled* until the
// catalog arrives so a slow request never blanks the application. Admin-only
// admission therefore inverted the switch for exactly the accounts that cannot
// change it: a non-administrator's request answered 403, the catalog never
// loaded, and every disabled feature stayed visible and linked. The response is
// installation configuration, not workspace data, and it is already the answer
// to "which pages does this deployment have" that the sidebar must know.
// Writing it (`PUT /features`, `PUT /features/{key}`, the presets) stays
// administration and keeps the default admission.
func sharedPlatformRoutes() []BusinessRoutePolicy {
	return []BusinessRoutePolicy{
		{"GET", "/features", "", "", ""},
		{"GET", "/guides", "", "", ""},
		{"POST", "/guides", "", "", ""},
		{"GET", "/guides/{id}", "", "", ""},
		{"PUT", "/guides/{id}", "", "", ""},
		{"DELETE", "/guides/{id}", "", "", ""},
	}
}

func isSharedPlatformRoute(method, path string) bool {
	for _, route := range sharedPlatformRoutes() {
		if route.Method == method && matchesBusinessPattern(route.Pattern, path) {
			return true
		}
	}
	return false
}

func matchesBusinessPattern(pattern, path string) bool {
	want, got := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(want) != len(got) {
		return false
	}
	for i, part := range want {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			if got[i] == "" {
				return false
			}
			continue
		}
		if part != got[i] {
			return false
		}
	}
	return true
}

// Parent wiring: replace apiGroup's blanket native gate with this middleware.
// Runtime authentication remains a separate inner boundary for execution routes.
func (s *Server) workspaceBusinessAuthentication() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, scoped := service.AccessPrincipalFromContext(r.Context())
			if !scoped && service.LegacyWorkspaceAccessFromContext(r.Context()) && nativeauth.RuntimeFromRequest(r, s.nativeAuth) == nil {
				if len(r.Header.Values("X-AT-Workspace-ID")) > 0 {
					nativeError(w, 400, "workspace selection requires native authentication")
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			// The path as the router matched it: r.URL.Path turns %2F into a
			// separator, which would select another route's policy.
			path := strings.TrimPrefix(ada.RoutingPath(r), strings.TrimSuffix(s.config.BasePath, "/")+"/api/v1")
			var policy *BusinessRoutePolicy
			for _, candidate := range workspaceBusinessPolicies() {
				if candidate.Method == r.Method && matchesBusinessPattern(candidate.Pattern, path) {
					copy := candidate
					policy = &copy
					break
				}
			}
			if policy == nil {
				policy = connectionOAuthPolicy(r, path)
			}
			if policy == nil {
				s.requireWorkspacePlatform(!isSharedPlatformRoute(r.Method, path))(next).ServeHTTP(w, r)
				return
			}
			s.workspaceAuthentication(true, "")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				principal, ok := service.AccessPrincipalFromContext(r.Context())
				if !ok {
					workspaceError(w, service.ErrAccessDenied)
					return
				}
				resource := service.AccessResource{WorkspaceID: principal.WorkspaceID}
				if policy.IDParam != "" {
					if policy.Kind == "providers" {
						if s.store == nil {
							nativeError(w, 503, "provider store unavailable")
							return
						}
						v, err := s.store.GetProvider(r.Context(), r.PathValue(policy.IDParam))
						if err != nil {
							workspaceError(w, err)
							return
						}
						if v == nil {
							workspaceError(w, service.ErrAccessResourceNotFound)
							return
						}
						resource = service.AccessResource{Kind: "providers", ID: v.ID, WorkspaceID: v.WorkspaceID}
					} else {
						store, ok := s.store.(service.WorkspaceResourceStorer)
						if !ok {
							nativeError(w, 503, "workspace resource store unavailable")
							return
						}
						v, err := store.GetWorkspaceAccessResource(r.Context(), policy.Kind, r.PathValue(policy.IDParam))
						if err != nil {
							workspaceError(w, err)
							return
						}
						resource = *v
					}
				}
				if !principal.Allows(policy.Capability, resource) {
					workspaceError(w, service.ErrAccessDenied)
					return
				}
				next.ServeHTTP(w, r)
			})).ServeHTTP(w, r)
		})
	}
}
