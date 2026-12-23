package server

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rakunlabs/ada"
	"github.com/rakunlabs/ada/middleware/auth/identity"
	"github.com/rakunlabs/logi"

	"github.com/rakunlabs/at/internal/clientip"
	"github.com/rakunlabs/at/internal/cluster"
	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/devmachine"
	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
	"github.com/rakunlabs/at/internal/service/loopgov"
	"github.com/rakunlabs/at/internal/service/mailer"
	"github.com/rakunlabs/at/internal/service/workflow"

	mfolder "github.com/rakunlabs/ada/handler/folder"
	mlog "github.com/rakunlabs/ada/middleware/log"
	mrecover "github.com/rakunlabs/ada/middleware/recover"
	mrequestid "github.com/rakunlabs/ada/middleware/requestid"
	mserver "github.com/rakunlabs/ada/middleware/server"
	mtelemetry "github.com/rakunlabs/ada/middleware/telemetry"
)

//go:embed dist/*
var uiFS embed.FS

// uiFiles returns the built UI the server serves. Tests replace it with a
// stand-in when the UI was never built (CI runs go test without
// `make build-ui`), so routing tests do not depend on a build step.
var uiFiles = func() (fs.FS, error) { return fs.Sub(uiFS, "dist") }

// ProviderInfo holds a provider instance along with its metadata.
type ProviderInfo struct {
	provider          service.LLMProvider
	providerID        string
	providerType      string // "anthropic", "openai", "vertex", "gemini", "minimax"
	authType          string // "", "copilot", "chatgpt", "claude-code", ...
	defaultModel      string
	models            []string // all supported chat models; if empty, only defaultModel is advertised
	modelLimits       map[string]config.ModelLimit
	modelCapabilities map[string]config.ModelCapability

	// embeddingModels lists the embedding models this provider serves via
	// /gateway/v1/embeddings. Advertised by /gateway/v1/models; advisory.
	embeddingModels    []string
	embeddingMaxInputs int

	// disabled parks the provider: it stays in the registry (so availability
	// can be toggled without rebuilding it) but getProviderInfo refuses it, so
	// every gateway surface denies by default instead of per-call-site checks.
	disabled bool

	// retryAfterCap is the maximum time the agent retry loop will sleep
	// when the upstream API returns Retry-After. Resolved from
	// LLMConfig.RateLimit.RetryAfterCap() at provider build time:
	//   - 0 (zero) means "use built-in default 60s" — but we resolve it
	//     to that default here, so a zero value at this level means
	//     "no rate-limit config at all" which we treat the same.
	//   - -1 means "no cap" (sleep whatever upstream says).
	retryAfterCap time.Duration
}

// RetryAfterCap returns the duration to cap an upstream Retry-After at.
// A returned value of -1 means "do not cap".
func (p ProviderInfo) RetryAfterCap() time.Duration {
	return p.retryAfterCap
}

// ProviderFactory is a function that creates an LLMProvider from an LLMConfig.
// This is injected from main.go so the server can hot-reload providers.
type ProviderFactory func(cfg config.LLMConfig) (service.LLMProvider, error)

type Server struct {
	config              config.Server
	systemMu            sync.RWMutex
	systemApplyMu       sync.Mutex
	systemSettings      *service.SystemSettings
	systemSettingsStore service.SystemSettingsStorer
	nativeAuth          *nativeauth.Auth

	// authSettings owns the database-backed authentication policy and the
	// immutable per-version coordinator each request runs under. It is the
	// runtime replacement for the boot-time nativeAuth singleton: product
	// auth knobs live in the database, not YAML.
	authSettings *nativeauth.Settings

	// ctx is the server-level context used for long-lived goroutines (bots, etc.).
	ctx         context.Context
	chatStreams chatStreamRegistry
	// chatPresence records which tab answers a foreground Chats turn.
	chatPresence chatPresenceRegistry
	// chatWatch records which conversations a visible page shows, so a
	// background run that ends there sends no push notice.
	chatWatch chatWatchRegistry

	server *ada.Server

	// Provider registry for the gateway (protected by providerMu).
	providers  map[string]ProviderInfo
	providerMu sync.RWMutex

	// Store is the optional persistent store for provider CRUD.
	store service.ProviderStorer

	// tokenStore is the optional persistent store for API token management.
	tokenStore service.APITokenStorer

	// tokenUsageStore is the optional persistent store for per-token usage tracking.
	tokenUsageStore service.TokenUsageStorer

	// workflowStore is the persistent store for workflow definitions.
	workflowStore service.WorkflowStorer
	durableWake   chan struct{}

	// workflowVersionStore is the persistent store for workflow version history.
	workflowVersionStore service.WorkflowVersionStorer

	// triggerStore is the persistent store for workflow triggers.
	triggerStore service.TriggerStorer

	// skillStore is the persistent store for skill definitions.
	skillStore service.SkillStorer

	// variableStore is the persistent store for variables (secret and non-secret).
	variableStore service.VariableStorer

	// nodeConfigStore is the persistent store for node configurations (e.g. SMTP settings).
	nodeConfigStore service.NodeConfigStorer
	emailLimits     emailLimiter

	// agentStore is the persistent store for agent definitions.
	agentStore service.AgentStorer

	// chatSessionStore is the persistent store for chat sessions and messages.
	chatSessionStore service.ChatSessionStorer

	// mcpServerStore is the persistent store for general MCP server configurations.
	mcpServerStore service.MCPServerStorer

	// mcpSetStore is the persistent store for MCP set configurations (internal MCPs).
	mcpSetStore service.MCPSetStorer

	// botConfigStore is the persistent store for bot configurations.
	botConfigStore service.BotConfigStorer

	// marketplaceStore is the persistent store for Claude marketplace exports.
	marketplaceStore service.MarketplaceStorer

	// marketplaceSourceStore is the persistent store for marketplace source configurations.
	marketplaceSourceStore service.MarketplaceSourceStorer

	// userPrefStore is the persistent store for per-user preferences (timezone, location, tokens, etc.).
	userPrefStore service.UserPreferenceStorer

	// organizationStore is the persistent store for organizations (multi-tenant isolation).
	organizationStore service.OrganizationStorer

	// goalStore is the persistent store for goals (mission alignment hierarchy).
	goalStore service.GoalStorer

	// taskStore is the persistent store for tasks (ticket system with atomic checkout).
	taskStore service.TaskStorer

	// agentBudgetStore is the persistent store for agent budgets and cost tracking.
	agentBudgetStore service.AgentBudgetStorer

	// agentHeartbeatStore is the persistent store for agent heartbeat tracking.
	agentHeartbeatStore service.AgentHeartbeatStorer

	// projectStore is the persistent store for projects.
	projectStore service.ProjectStorer

	// issueCommentStore is the persistent store for issue comments.
	issueCommentStore service.IssueCommentStorer

	// labelStore is the persistent store for labels and task-label associations.
	labelStore service.LabelStorer

	// heartbeatRunStore is the persistent store for heartbeat run tracking.
	heartbeatRunStore service.HeartbeatRunStorer

	// wakeupRequestStore is the persistent store for wakeup requests with coalescing.
	wakeupRequestStore service.WakeupRequestStorer

	// agentRuntimeStateStore is the persistent store for agent runtime state.
	agentRuntimeStateStore service.AgentRuntimeStateStorer

	// agentTaskSessionStore is the persistent store for per-task agent sessions.
	agentTaskSessionStore service.AgentTaskSessionStorer

	// approvalStore is the persistent store for governance approvals.
	approvalStore service.ApprovalStorer

	// agentConfigRevisionStore is the persistent store for agent config revisions.
	agentConfigRevisionStore service.AgentConfigRevisionStorer

	// costEventStore is the persistent store for per-call cost tracking.
	costEventStore service.CostEventStorer

	// orgAgentStore is the persistent store for organization-agent memberships (join table).
	orgAgentStore service.OrganizationAgentStorer

	// marketplaceClient is used for outbound HTTP requests to marketplace APIs.
	marketplaceClient *http.Client

	// scheduler is the cron trigger scheduler (nil if triggerStore is nil).
	scheduler *workflow.Scheduler

	// providerFactory creates an LLMProvider from config (for hot reload).
	providerFactory ProviderFactory
	// providerAuthClientFactory optionally supplies the outbound OAuth client.
	// Nil uses the provider's proxy and TLS configuration.
	providerAuthClientFactory func(string, bool) (*http.Client, error)

	storeType string // "postgres" or "none"

	// cluster is the optional distributed coordination layer (alan).
	// nil when clustering is not configured (single-instance mode).
	cluster   *cluster.Cluster
	terminals *terminalManager

	// tokenLastUsed tracks when each token's last_used_at was last written to
	// the DB, so we can throttle updates to at most once per 5 minutes.
	tokenLastUsed sync.Map // map[string]time.Time

	// tokenLastUsedMu holds a per-token mutex so concurrent requests for the
	// same token don't fire redundant DB writes.
	tokenLastUsedMu sync.Map // map[string]*sync.Mutex

	// thoughtSigCache caches Gemini thought_signature tokens keyed by tool
	// call ID.  Many OpenAI-compatible clients (e.g. Vercel AI SDK) strip
	// unknown fields from tool calls when echoing them back.  Gemini 2.5+
	// thinking models require thought_signature on every functionCall part,
	// so the gateway caches signatures from outbound responses and restores
	// them on inbound requests when the client omits them.
	// map key: tool-call ID (string), value: thoughtSigEntry
	thoughtSigCache sync.Map

	// activeRuns tracks currently-running workflow executions.
	// map key: run ID (string), value: *activeRun
	activeRuns sync.Map

	// workflowRunsLive holds history rows this process heartbeats.
	workflowRunsLive workflowRunLive

	// activeDelegations tracks currently-running task delegation goroutines.
	// map key: task ID (string), value: *activeDelegation
	activeDelegations sync.Map

	// Active chat turns can be cancelled when their workspace is deleted.
	activeChatTurns sync.Map
	// liveChatRunCount counts background run handlers on this replica, so a
	// shutdown waits for them to save and release their receipt before the
	// process exits (waitChatRuns).
	liveChatRunCount atomic.Int64
	// Active native coding-session requests, keyed by session ID.
	// Messages added to running Sessions turns ("steer").
	steering *runSteering
	// Live channel delivery on this replica, and per channel/agent run order.
	channelHub   *channelHub
	channelLocks channelAgentLocks
	// channelJudgeOverride replaces the configured judge (tests).
	channelJudgeOverride channelJudge
	// channelDeveloperExec replaces executeDeveloperTool in channel runs and
	// Chats background runs
	// (tests, which have no container runtime).
	channelDeveloperExec func(ctx context.Context, name string, args map[string]any, project string) (developerToolResult, error)
	// Web Push delivery of channel notifications.
	channelPush *channelPusher
	// Questions MCP servers asked the person (elicitation), waiting for answers.
	elicitations *elicitationBroker
	// Browser tool calls of code_execute scripts, waiting for the Chats page.
	clientTools *clientToolBroker
	// MCP client sessions of the gateway endpoint, for elicitation relay.
	gatewayMCP *gatewayMCPSessions
	// mrtr holds modern (2026-07-28) tools/call runs waiting for input.
	mrtrOnce  sync.Once
	mrtrState *mrtrCalls

	// Ephemeral background subagents are process-local by design. They create
	// no durable organization task and disappear after a short terminal TTL.
	activeSubagents sync.Map
	// chatSubagentsLive holds the Chats subagents running on this replica.
	chatSubagentsLive sync.Map
	subagentMu        sync.Mutex
	// subagentSessions keeps finished subagent transcripts for continuation.
	subagentSessions          map[string]*subagentSession
	agentRuntimeSettingsStore service.AgentRuntimeSettingsStorer

	version   string
	commit    string
	buildDate string

	// idempotency caches responses for requests that carry an
	// Idempotency-Key header (5-minute TTL). Per-token scoped.
	idempotency *idempotencyCache

	// skillTemplates holds predefined skill templates loaded from embedded JSON.
	skillTemplates []SkillTemplate

	// mcpTemplates holds predefined MCP templates loaded from embedded JSON.
	mcpTemplates []MCPTemplate

	// integrationPacks holds predefined integration packs loaded from embedded JSON.
	integrationPacks []IntegrationPack

	// packSourceStore is the persistent store for Git pack sources.
	packSourceStore service.PackSourceStorer

	// guideStore is the persistent store for user-authored guides.
	guideStore service.GuideStorer

	// connectionStore is the persistent store for named external-service connections
	// (multi-instance OAuth/token credentials referenced by agents).
	connectionStore service.ConnectionStorer

	// routingProfileStore is the persistent store for named model chains that a
	// gateway request may name as its model instead of a provider/model pair.
	routingProfileStore service.RoutingProfileStorer

	// cooldown tracks which providers have told us they are exhausted, so chain
	// resolution can deprioritize them. In-memory and per replica by design; see
	// provider-availability.go.
	cooldown *providerCooldown

	// breaker parks providers after consecutive outage-class failures (5xx,
	// timeouts, connection errors), complementing cooldown, which only reacts
	// to rate-limit signals. In-memory and per replica, like cooldown.
	breaker *providerBreaker

	// routingRR holds the per-profile round-robin counters.
	routingRR routingRoundRobin

	// connectorStore is the persistent store for user-defined connector
	// definitions (external-service connection TYPES). Built-in connectors are
	// embedded JSON, merged with DB rows at read time (DB overrides by slug).
	connectorStore service.ConnectorStorer

	// featureStore is the persistent store for runtime feature toggles.
	featureStore service.FeatureSettingStorer

	// webhookListeners runs the dedicated webhook server ports.
	webhookListeners *webhookListenerManager
	// clientIPs resolves caller addresses behind configured trusted proxies.
	clientIPs clientip.Resolver

	// features caches the whole feature catalog's persisted state. Every gated
	// request and every built-in tool dispatch resolves through it, and a child
	// key additionally walks its ancestors, so a per-key SELECT would turn one
	// admission decision into several round-trips.
	features featureCache

	// llmCallStore is the persistent store for the LLM call audit log
	// (full request/response bodies, Langfuse-style tracing). Gated by
	// the llm_audit feature flag.
	llmCallStore       service.LLMCallStorer
	traceExportQueue   chan service.LLMCall
	traceExportDropLog atomic.Int64

	// llmAudit caches the llm_audit feature toggle so the per-call hot
	// path avoids a DB read on every gateway request.
	llmAudit llmAuditCache

	// tracePrivacy caches trace privacy rules and the traces suppressed by
	// them on this replica.
	tracePrivacy tracePrivacyRuntime
	// guardrails caches compiled guardrail policies.
	guardrails guardrailRuntime
	// exchanger verifies identity-provider tokens for the agent gateway.
	exchangerOnce sync.Once
	exchanger     *nativeauth.TokenExchanger

	// builtinConnectors holds the embedded connector definitions loaded at
	// startup from connectors/*.json. Merged with connectorStore rows at runtime.
	builtinConnectors []service.Connector

	// oauthPKCE caches PKCE code verifiers for in-flight OAuth2 authorization
	// flows (keyed by state for the callback flow, or by provider+connection for
	// the manual paste-code flow). Entries are single-use and TTL-bounded.
	oauthPKCE sync.Map

	// runningBots tracks currently-running bot instances.
	// map key: bot config ID (string), value: *runningBot
	runningBots sync.Map

	// telegramTaskChannels maps a Telegram-started root task ID to the chat
	// that receives its telegram_notify progress messages.
	telegramTaskChannels sync.Map
	// stdioManager manages stdio-based MCP subprocess lifecycles.
	stdioManager *service.StdioProcessManager

	// todos holds per-session todo lists for the todo_write/todo_read builtin tools.
	todos *todoStore

	// lspManager manages LSP server processes for the lsp_query builtin tool.
	lspManager *lspManager

	// pendingConfirmations tracks tool calls awaiting human approval.
	// Key: "{sessionID}:{toolCallID}", Value: chan confirmationResult.
	pendingConfirmations sync.Map

	// containerManager manages per-org and per-user Docker containers for isolated execution.
	containerManager *container.Manager

	// developerMachines tracks the people's own computers connected with
	// `at machine connect`; Developer Spaces of kind "machine" run on them.
	developerMachines *devmachine.Hub
	// developerMCP pools the clients of MCP servers inside spaces.
	developerMCP *developerMCPPool
	// developerSignIns tracks MCP sign-ins waiting on a connected computer.
	developerSignIns *developerSignIns

	// loopGov enforces context-window, iteration, and tool-result limits
	// on the three agentic loops (org delegation, chat sessions, the
	// workflow agent_call node). Always non-nil; pass-through mode is
	// entered by configuring loopgov.Config.Disabled = true.
	loopGov *loopgov.Governor
}

func (s *Server) getUserEmail(r *http.Request) string {
	if id := identity.FromContext(r.Context()); id != nil {
		return id.Subject
	}
	return ""
}

// thoughtSigTTL is how long cached thought_signature entries are kept.
// Conversations rarely exceed this duration between tool-call turns.
const thoughtSigTTL = 30 * time.Minute

// thoughtSigEntry is a cache entry for a single thought_signature.
type thoughtSigEntry struct {
	signature string
	expiresAt time.Time
}

// cacheThoughtSignatures stores thought_signature values from outbound tool
// calls so they can be restored on subsequent inbound requests.
func (s *Server) cacheThoughtSignatures(toolCalls []service.ToolCall) {
	now := time.Now()
	for _, tc := range toolCalls {
		if tc.ThoughtSignature != "" && tc.ID != "" {
			s.thoughtSigCache.Store(tc.ID, thoughtSigEntry{
				signature: tc.ThoughtSignature,
				expiresAt: now.Add(thoughtSigTTL),
			})
		}
	}
}

// lookupThoughtSignature returns a cached thought_signature for a tool call ID,
// or "" if not found or expired.
func (s *Server) lookupThoughtSignature(toolCallID string) string {
	v, ok := s.thoughtSigCache.Load(toolCallID)
	if !ok {
		return ""
	}
	entry := v.(thoughtSigEntry)
	if time.Now().After(entry.expiresAt) {
		s.thoughtSigCache.Delete(toolCallID)
		return ""
	}
	return entry.signature
}

// sweepThoughtSigCache removes expired entries from the thought_signature cache.
// Called periodically from a background goroutine.
func (s *Server) sweepThoughtSigCache() {
	now := time.Now()
	s.thoughtSigCache.Range(func(key, value any) bool {
		if entry := value.(thoughtSigEntry); now.After(entry.expiresAt) {
			s.thoughtSigCache.Delete(key)
		}
		return true
	})
}

// loopgovConfigFromYAML maps the optional bootstrap-time
// `server.workspace` block onto a loopgov.Config. When the block is
// nil (most deployments) the resulting Config has the zero value and
// loopgov.fillDefaults applies its built-in defaults.
//
// We only override the workspace fields here. Other governor knobs
// (window sizes, iteration ceiling, byte caps) continue to come from
// loopgov defaults. Once they need per-deployment tuning we'll add a
// dedicated `loopgov:` YAML block; for now keeping the surface tight
// avoids accidentally exposing knobs we'd rather see managed from the
// database.
func loopgovConfigFromYAML(ws *config.Workspace) loopgov.Config {
	if ws == nil {
		return loopgov.Config{}
	}
	return loopgov.Config{
		WorkspaceRoot: ws.Root,
		WorkspaceTTL:  time.Duration(ws.TTLHours) * time.Hour,
	}
}

// New creates a new server instance.
//
// LLM providers, gateway auth tokens, bot adapters, and the loop
// governor are all configured at runtime through the UI / database;
// they are no longer accepted as YAML / env. The loop governor uses
// the defaults baked into `internal/service/loopgov`. The single
// exception is `server.workspace` in at.yaml — see
// loopgovConfigFromYAML — which lets operators point per-task workdirs
// at a mounted data disk so the boot disk doesn't fill up.
func New(ctx context.Context, cfg config.Server, providers map[string]ProviderInfo, store service.Storer, storeType string, factory ProviderFactory, cl *cluster.Cluster, version, commit, buildDate string) (*Server, error) {
	// Boot-time catalog enumeration (schedulers, bots, migrations, janitors)
	// runs under maintenance authority. It only permits discovery: every
	// discovered subject still resolves its own live workspace binding.
	ctx = service.WithExecutionMaintenance(ctx)
	system := initialSystemSettings(cfg)
	systemStore, _ := store.(service.SystemSettingsStorer)
	if systemStore != nil {
		stored, err := systemStore.GetSystemSettings(ctx)
		if err != nil {
			return nil, fmt.Errorf("load installation settings: %w", err)
		}
		if stored != nil {
			system = *stored
		}
	}
	sandboxes, sandboxErr := sandboxManager(&system.Sandbox)
	if sandboxErr != nil {
		// Fail closed for sandbox execution, but retain the UI for recovery.
		sandboxes = container.New()
		sandboxes.Suspend(sandboxErr)
		slog.Error("sandbox backend unavailable; correct Settings > System", "error", sandboxErr.Error())
	}
	if err := logi.SetLogLevel(system.LogLevel); err != nil {
		return nil, fmt.Errorf("apply installation log level: %w", err)
	}
	native, err := nativeauth.New(cfg, store)
	if err != nil {
		return nil, err
	}
	// Authentication policy is database-backed and enabled by default, so an
	// unclaimed installation still gates management behind first-run setup.
	runtimeAuth, err := nativeauth.NewSettings(ctx, cfg, store)
	if err != nil {
		return nil, err
	}
	// Configure the shared resolver before janitors, bots, or other consumers run.
	workspaceRoot := ""
	if cfg.Workspace != nil {
		workspaceRoot = cfg.Workspace.Root
	}
	assetsErr := workflow.ConfigureAssetsDir(workspaceRoot)
	assets := workflow.AssetsDir()
	if assetsErr == nil {
		assets, assetsErr = workflow.EnsureAssetsDirReady()
	}
	if assetsErr != nil {
		slog.Error("startup: persistent asset library unavailable; gateway remains available",
			"path", assets, "error", assetsErr.Error(),
			"hint", "set server.workspace.root to a writable persistent volume and ensure the service user can write its assets directory; unset root uses ./data/assets")
	} else {
		slog.Info("startup: persistent asset library ready", "path", assets)
	}
	// Persistent MCP program library: binaries / config files that stdio MCP
	// upstreams reference. Sibling of assets under the same workspace root,
	// reserved from the workspace janitor. Failure is non-fatal — the gateway
	// stays available; only UI binary uploads would fail.
	mcpDirErr := workflow.ConfigureMCPDir(workspaceRoot)
	mcpDir := workflow.MCPDir()
	if mcpDirErr == nil {
		mcpDir, mcpDirErr = workflow.EnsureMCPDirReady()
	}
	if mcpDirErr != nil {
		slog.Error("startup: persistent MCP program library unavailable; gateway remains available",
			"path", mcpDir, "error", mcpDirErr.Error(),
			"hint", "set server.workspace.root to a writable persistent volume; unset root uses ./data/mcps")
	} else {
		slog.Info("startup: persistent MCP program library ready", "path", mcpDir)
	}

	mux := ada.New()
	mux.Use(
		mrecover.Middleware(),
		mserver.Middleware(config.Service),
		corsMiddleware(cfg.BasePath),
		mrequestid.Middleware(),
		mlog.Middleware(),
		mtelemetry.Middleware(),
	)

	s := &Server{
		nativeAuth:                native,
		authSettings:              runtimeAuth,
		config:                    cfg,
		systemSettings:            &system,
		systemSettingsStore:       systemStore,
		ctx:                       ctx,
		server:                    mux,
		providers:                 providers,
		idempotency:               newIdempotencyCache(),
		store:                     store,
		tokenStore:                store,
		tokenUsageStore:           store,
		workflowStore:             store,
		workflowVersionStore:      store,
		triggerStore:              store,
		skillStore:                store,
		variableStore:             store,
		nodeConfigStore:           store,
		agentStore:                store,
		chatSessionStore:          store,
		mcpServerStore:            store,
		mcpSetStore:               store,
		botConfigStore:            store,
		marketplaceStore:          store,
		marketplaceSourceStore:    store,
		userPrefStore:             store,
		organizationStore:         store,
		goalStore:                 store,
		taskStore:                 store,
		agentBudgetStore:          store,
		agentHeartbeatStore:       store,
		projectStore:              store,
		issueCommentStore:         store,
		labelStore:                store,
		heartbeatRunStore:         store,
		wakeupRequestStore:        store,
		agentRuntimeStateStore:    store,
		agentTaskSessionStore:     store,
		approvalStore:             store,
		agentConfigRevisionStore:  store,
		costEventStore:            store,
		orgAgentStore:             store,
		packSourceStore:           store,
		guideStore:                store,
		connectionStore:           store,
		routingProfileStore:       store,
		cooldown:                  newProviderCooldown(),
		breaker:                   newProviderBreaker(),
		connectorStore:            store,
		featureStore:              store,
		agentRuntimeSettingsStore: store,
		llmCallStore:              store,

		marketplaceClient: &http.Client{Timeout: 10 * time.Second},
		providerFactory:   factory,
		storeType:         storeType,
		// Loop governor: bootstrap-time `server.workspace` block in
		// at.yaml (if present) overrides the package defaults for the
		// workspace root and TTL. Other governor knobs still come from
		// loopgov.fillDefaults; per-deployment tuning of those will
		// move to the database in a follow-up change.
		loopGov:          loopgov.New(loopgovConfigFromYAML(cfg.Workspace), nil),
		steering:         newRunSteering(),
		channelHub:       newChannelHub(),
		channelPush:      newChannelPusher(),
		elicitations:     newElicitationBroker(),
		clientTools:      newClientToolBroker(),
		gatewayMCP:       newGatewayMCPSessions(),
		cluster:          cl,
		version:          version,
		commit:           commit,
		buildDate:        buildDate,
		todos:            newTodoStore(),
		lspManager:       newLSPManager(),
		containerManager: sandboxes,

		developerMachines: devmachine.NewHub(),
		developerMCP:      newDeveloperMCPPool(),
		developerSignIns:  newDeveloperSignIns(),
	}
	if native != nil {
		native.OnUserDeleted = func(ctx context.Context, userID string) {
			s.removeDeveloperHome(ctx, userID)
			s.removeUserMemory(userID)
		}
	}
	// Validated at config load; an error here leaves the zero resolver, which
	// trusts no proxy.
	if resolver, err := clientip.New(cfg); err == nil {
		s.clientIPs = resolver
	}
	s.webhookListeners = newWebhookListenerManager(s)
	if mailStore, ok := store.(service.MailSettingsStorer); ok {
		mail := mailer.NewService(mailStore)
		mail.Start(ctx)
		runtimeAuth.SetMailer(mail)
	}

	// Wire the OAuth refresh persistence callback on every initially-loaded
	// provider. This is a no-op for providers that don't use an OAuth
	// token source. Done here (rather than in cmd/at/main.go) so the
	// callback can close over *Server and write back to the store.
	// The boot registry only holds installation-owned providers, which are
	// loaded under legacy workspace access in cmd/at/main.go.
	for key, info := range s.providers {
		s.wireClaudeOAuthCallback(key, info.provider, "legacy-default")
		s.wireChatGPTOAuthCallback(key, info.provider)
	}

	// Load predefined skill templates from embedded JSON files.
	s.loadSkillTemplates()
	// Load built-in connector definitions (external-service connection types).
	s.loadConnectors()
	// Sync untouched installed documentation skills with current templates.
	s.syncInstalledSkillTemplates(ctx)
	s.loadMCPTemplates()

	// One-shot migration: rewrite any agent_call.max_iterations == 0
	// (legacy "unlimited" sentinel) to the platform iteration ceiling.
	// Idempotent across restarts. See loop-migration.go.
	s.migrateAgentCallMaxIterations(ctx)

	// Load predefined integration packs from embedded JSON files.
	s.loadIntegrationPacks()

	// Initialize stdio MCP process manager.
	s.stdioManager = service.NewStdioProcessManager(ctx)

	// Close stdio MCP and LSP processes when the server context is cancelled.
	go func() {
		<-ctx.Done()
		s.stdioManager.Close()
		s.lspManager.close()
	}()

	// Start background sweep for expired thought_signature cache entries.
	go func() {
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.sweepThoughtSigCache()
			}
		}
	}()

	s.startTraceExport(ctx)

	// Start the workspace janitor (loopgov.WorkspaceRoot/<task-id> +
	// .at-tool-output/<run-id>). On a long-running deployment, the
	// video pipeline + tool-output dumps would otherwise fill /tmp.
	// TTL is loopgov.Config.WorkspaceTTL (default 24h, < 0 disables).
	s.startWorkspaceJanitor(ctx)
	s.startAuthJanitor(ctx)
	s.startMCPAuthJanitor(ctx)
	s.startTemporaryAccessJanitor(ctx)
	if listener, ok := store.(service.ChannelListener); ok {
		s.channelHub.start(ctx, listener)
	}
	s.startChannelRunSweeper(ctx)
	s.startChatSubagentSweeper(ctx)
	// Background runs a previous shutdown cut short continue now.
	s.resumeInterruptedChatRuns(ctx)
	s.startChannelFileSweeper(ctx)
	s.startChannelPush(ctx)

	// Start the LLM audit janitor: prunes llm_calls rows and spilled
	// request/response bodies older than LLMCallRetention (default 7d).
	s.startLLMAuditJanitor(ctx)
	s.startDurableWorkflows(ctx)
	s.startWorkflowRunHistory(ctx)

	// Initialize cron trigger scheduler if trigger store is available.
	{
		providerLookup := func(key string) (service.LLMProvider, string, error) {
			// getProviderInfo, not a raw map read: it also refuses disabled
			// providers, so a scheduled run cannot use a parked provider.
			info, ok := s.getProviderInfo(key)
			if !ok {
				return nil, "", s.providerUnavailableError(key)
			}
			return info.provider, info.defaultModel, nil
		}

		// Build a skill lookup for the scheduler (uses background context).
		var schedulerSkillLookup workflow.SkillLookup
		if store != nil {
			schedulerSkillLookup = func(nameOrID string) (*service.Skill, error) {
				sk, err := store.GetSkill(ctx, nameOrID)
				if err != nil {
					return nil, err
				}
				if sk != nil {
					return sk, nil
				}
				return store.GetSkillByName(ctx, nameOrID)
			}
		}

		// Build a variable lookup for the scheduler.
		var schedulerVarLookup workflow.VarLookup
		var schedulerVarLister workflow.VarLister
		if store != nil {
			schedulerVarLookup = nonSecretVariableLookup(ctx, store)
			schedulerVarLister = nonSecretVariableLister(ctx, store)
		}

		// Build a node config lookup for the scheduler.
		var schedulerNodeConfigLookup workflow.NodeConfigLookup
		if store != nil {
			schedulerNodeConfigLookup = func(id string) (*service.NodeConfig, error) {
				return store.GetNodeConfig(ctx, id)
			}
		}

		s.scheduler = workflow.NewScheduler(store, providerLookup, schedulerSkillLookup, schedulerVarLookup, schedulerVarLister, schedulerNodeConfigLookup, s.varSaveFunc(), s.dispatchBuiltinTool, s.builtinToolDefsForWorkflow(), s.chatMessageCreatorFunc(), s.chatSessionLookupFunc(), s.recordUsageFunc(), s.checkBudgetFunc(), s.recordObservationFunc(), s.goalAncestryFunc(), cl)
		s.scheduler.SetMCPSetTools(s.listExecutionMCPSetTools, s.callExecutionMCPSetTool)
		s.scheduler.SetSpaceMCPTools(s.spaceMCPToolset)
		s.scheduler.SetRunRegistrar(s.registerRun)
		s.scheduler.SetRunRecorder(func(ctx context.Context, runID, workflowID, source, triggerID string) func(*workflow.RunResult, error) {
			return s.startRunHistory(ctx, runID, workflowID, source, triggerID).finish
		})
		// Cron runs execute under the trigger's persisted workspace principal,
		// never an ambient installation-wide context.
		s.scheduler.SetExecutionContext(s.runtimeSchedulerContext)
		s.scheduler.SetScopedVarLister(s.runtimeVariableLister)
		s.scheduler.SetScopedProviderLookup(s.runtimeProviderLookup)
		s.scheduler.SetConnectionLookup(s.connectionLookupFunc())
		s.scheduler.SetWorkflowByNameLookup(s.workflowByNameLookupFunc())
		s.scheduler.SetWorkflowExecutor(s.workflowExecutorFunc())
		s.scheduler.SetLoopGov(s.loopGov)
		s.scheduler.SetDurableLauncher(func(ctx context.Context, id string, graph service.WorkflowGraph, inputs map[string]any, entries []string, source string) error {
			_, err := s.enqueueDurableWorkflow(ctx, id, graph, inputs, entries, source)
			return err
		})
		s.scheduler.SetOrganizationLauncher(s.launchScheduledOrganizationTask)
		s.scheduler.SetCronRunRecorder(s.startCronRun)
		s.scheduler.SetEnabledCheck(func(ctx context.Context) bool {
			enabled, err := s.isFeatureEnabled(ctx, service.FeatureCronTriggers)
			if err != nil {
				slog.Error("scheduler cron trigger feature check failed", "error", err)
				return true
			}
			return enabled
		})
		if err := s.scheduler.Start(ctx); err != nil {
			slog.Error("failed to start cron scheduler", "error", err)
			// Non-fatal: server can run without cron triggers.
		}
	}

	// ////////////////////////////////////////////

	if cfg.BasePath != "" {
		slog.Info("configuring server with base path", "base_path", cfg.BasePath)
	}

	baseGroup := mux.Group(cfg.BasePath)
	// The runtime manager owns every /auth/* route, including status, first-run
	// setup, policy settings, and the per-version native/external coordinators.
	// Registering native auth again here would bypass that runtime dispatch.
	runtimeAuth.Register(mux, cfg.BasePath)
	s.registerWorkspaceRoutes(mux, cfg.BasePath)
	s.registerRuntimeRoutes(mux, cfg.BasePath)

	// OpenAI-compatible gateway API (separate prefix so clients use /gateway/v1/ as base URL)
	gatewayGroup := mux.Group(cfg.BasePath + "/gateway")
	gatewayGroup.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Human session cookies must never reach a provider's raw
			// passthrough endpoint. Gateway credentials are separate.
			r.Header.Del("Cookie")
			next.ServeHTTP(w, withTraceLabels(r))
		})
	})
	gatewayGroup.POST("/v1/chat/completions", s.ChatCompletions)
	// `at machine connect`: pairing and the computer's own connection. The
	// pairing token or the computer credential is the proof, not a session.
	gatewayGroup.POST("/v1/developer-machines/pair", s.PairDeveloperMachineAPI)
	gatewayGroup.GET("/v1/developer-machines/connect", s.DeveloperMachineConnectAPI)
	// Run an agent on behalf of a person proven by an identity-provider token.
	gatewayGroup.POST("/v1/agents/{agent}/chat", s.AgentGatewayChatAPI)
	// Native Anthropic Messages. A client with its Anthropic base URL set to
	// <base>/gateway resolves /v1/messages here, so Claude Code, Cline, Roo and
	// Kilo reach routing, fallback, budgets and tracing unmodified.
	gatewayGroup.POST("/v1/messages", s.AnthropicMessages)
	gatewayGroup.GET("/v1/models", s.ListModels)
	// OpenAI SDKs' models.retrieve(). Gateway model IDs contain slashes
	// (provider/model), hence the wildcard.
	gatewayGroup.GET("/v1/models/*", s.GetModel)
	gatewayGroup.GET("/v1/model/info", s.ListLiteLLMModelInfo)
	gatewayGroup.POST("/v1/embeddings", s.Embeddings)
	gatewayGroup.POST("/v1/responses", s.Responses)
	gatewayGroup.POST("/v1/images/generations", s.Images)
	gatewayGroup.POST("/v1/audio/speech", s.AudioSpeech)
	gatewayGroup.POST("/v1/audio/transcriptions", s.AudioTranscriptions)
	gatewayGroup.POST("/v1/audio/translations", s.AudioTranslations)
	gatewayGroup.POST("/v1/moderations", s.Moderations)
	gatewayGroup.POST("/v1/rerank", s.Rerank)
	gatewayGroup.POST("/v1/decisions", s.Decisions)
	gatewayGroup.POST("/v1/scores", s.GatewayScoresAPI)
	gatewayGroup.GET("/v1/media/{id}", s.GatewayMediaAPI)
	gatewayGroup.GET("/v1/shared-files/{key}", s.SharedFileAPI)
	gatewayGroup.HEAD("/v1/shared-files/{key}", s.SharedFileAPI)
	gatewayGroup.GET("/v1/health", s.HealthOverall)
	gatewayGroup.GET("/v1/health/{provider}", s.HealthProvider)
	gatewayGroup.Handle("/v1/providers/{provider}/*", http.HandlerFunc(s.ProxyRequest))

	// Legacy unversioned proxy endpoint.
	gatewayGroup.Handle("/proxy/{provider}/*", http.HandlerFunc(s.ProxyRequest))

	// Webhook endpoint (top-level, like gateway — independent of browser auth).
	webhookGroup := mux.Group(cfg.BasePath + "/webhooks")
	webhookGroup.Use(s.featureGateMiddleware())
	webhookGroup.POST("/{id}", s.WebhookAPI)

	// General MCP gateway endpoint (external; auth-gated unless server public mode is enabled)
	gatewayGroup.POST("/v1/mcp/{name}", s.GatewayMCPHandler)
	gatewayGroup.POST("/v1/mcp/{name}/mcp", s.GatewayMCPHandler) // MCP clients append /mcp per spec
	gatewayGroup.GET("/v1/mcp/{name}", s.GatewayMCPSSEHandler)
	gatewayGroup.GET("/v1/mcp/{name}/mcp", s.GatewayMCPSSEHandler)
	gatewayGroup.GET("/v1/mcp/{name}/ws", s.GatewayMCPWSHandler) // raw WebSocket passthrough to config.ws_upstream

	// AT as the MCP authorization server. RFC 8414/9728 metadata lives at the
	// origin root with the deployment path appended, which is where clients
	// derive it from the issuer and the resource URL.
	s.registerMCPAuthServerRoutes(mux, cfg.BasePath)

	gatewayGroup.GET("/v1/claude-code/marketplace.json", s.ClaudeCodeMarketplaceAPI)
	gatewayGroup.GET("/v1/claude-code/marketplace.zip", s.ClaudeCodeMarketplaceZipAPI)
	gatewayGroup.GET("/v1/claude-code/marketplaces/{name}/plugin.zip", s.ClaudeCodeMarketplacePluginZipAPI)
	gatewayGroup.GET("/v1/claude-code/plugins/{name}/plugin.zip", s.ClaudeCodePluginZipAPI)

	// Anything else under /gateway is a client error, not a page. Without this
	// the SPA catch-all further down answers a mistyped base URL with HTTP 200
	// and index.html, which an OpenAI client reads as an empty gateway.
	gatewayGroup.Handle("/*", http.HandlerFunc(s.GatewayNotFound))
	// A trailing wildcard does not match its own slashless base, and the prefix
	// alone is a plausible copy/paste of the base URL, so register it too.
	gatewayGroup.Handle("", http.HandlerFunc(s.GatewayNotFound))

	// Dropping the /gateway prefix is the most common base URL mistake, and it
	// lands outside the group above. The SPA owns no /v1 path, so answer there
	// with the same explanation instead of a page.
	baseGroup.Handle("/v1/*", http.HandlerFunc(s.GatewayNotFound))

	// Internal MCP endpoint: installation administrators only. Serves tools
	// from MCP Sets (skills/HTTP/builtins). Not under /gateway/ so it's not
	// exposed through any external reverse proxy.
	internalGroup := mux.Group(cfg.BasePath + "/internal")
	internalGroup.Use(runtimeAuth.Require(true))
	internalGroup.POST("/v1/mcp/{name}", s.InternalMCPHandler)
	internalGroup.POST("/v1/mcp/{name}/mcp", s.InternalMCPHandler)

	// ////////////////////////////////////////////
	apiGroup := baseGroup.Group("/api")
	// Workspace-classified business routes admit scoped members; every other
	// management route stays installation-only until its whole path is scoped.
	apiGroup.Use(runtimeAuth.WithRuntime, s.workspaceBusinessAuthentication())
	apiGroup.Use(s.featureGateMiddleware())

	// Gateway info API
	apiGroup.GET("/v1/info", s.InfoAPI)
	apiGroup.GET("/v1/features", s.ListFeaturesAPI)
	s.initTerminals()
	apiGroup.GET("/v1/terminals", s.ListTerminalsAPI)
	apiGroup.POST("/v1/terminals", s.CreateTerminalAPI)
	apiGroup.PUT("/v1/terminals/preferences", s.TerminalPreferencesAPI)
	apiGroup.GET("/v1/terminals/targets/{target}/users", s.TerminalUsersAPI)
	apiGroup.PUT("/v1/terminals/{id}", s.UpdateTerminalAPI)
	apiGroup.DELETE("/v1/terminals/{id}", s.TerminalActionAPI)
	apiGroup.POST("/v1/terminals/{id}/start", s.TerminalActionAPI)
	apiGroup.GET("/v1/terminals/{id}/ws", s.TerminalWebSocketAPI)
	apiGroup.PUT("/v1/features", s.UpdateFeaturesAPI)
	apiGroup.POST("/v1/features/presets/{preset}", s.ApplyFeaturePresetAPI)
	apiGroup.PUT("/v1/features/{key}", s.UpdateFeatureAPI)

	// Provider management API
	apiGroup.GET("/v1/providers", s.ListProvidersAPI)
	apiGroup.POST("/v1/providers", s.CreateProviderAPI)
	apiGroup.POST("/v1/providers/discover-models", s.DiscoverModelsAPI)
	apiGroup.POST("/v1/providers/discover-embedding-models", s.DiscoverEmbeddingModelsAPI)
	apiGroup.POST("/v1/providers/device-auth", s.DeviceAuthAPI)
	apiGroup.GET("/v1/providers/device-auth-status", s.DeviceAuthStatusAPI)
	apiGroup.POST("/v1/providers/claude-auth", s.ClaudeAuthStartAPI)
	apiGroup.POST("/v1/providers/claude-auth/callback", s.ClaudeAuthCallbackAPI)
	apiGroup.POST("/v1/providers/claude-auth/token", s.ClaudeAuthTokenAPI)
	apiGroup.POST("/v1/providers/claude-auth/sync", s.ClaudeAuthSyncAPI)
	apiGroup.GET("/v1/providers/{key}", s.GetProviderAPI)
	apiGroup.PUT("/v1/providers/{key}", s.UpdateProviderAPI)
	apiGroup.PUT("/v1/providers/{key}/disable", s.SetProviderDisabledAPI)
	apiGroup.DELETE("/v1/providers/{key}", s.DeleteProviderAPI)
	apiGroup.GET("/v1/provider-budgets/{kind}/{id}", s.GetProviderBudgetAPI)
	apiGroup.PUT("/v1/provider-budgets/{kind}/{id}", s.SaveProviderBudgetAPI)
	apiGroup.DELETE("/v1/provider-budgets/{kind}/{id}", s.DeleteProviderBudgetAPI)
	apiGroup.GET("/v1/provider-budget-overrides/{policy_id}", s.ListProviderBudgetOverridesAPI)
	apiGroup.PUT("/v1/provider-budget-overrides/{policy_id}", s.SaveProviderBudgetOverrideAPI)
	apiGroup.DELETE("/v1/provider-budget-overrides/{policy_id}/{user_id}", s.DeleteProviderBudgetOverrideAPI)
	apiGroup.GET("/v1/virtual-providers", s.ListVirtualProvidersAPI)
	apiGroup.POST("/v1/virtual-providers", s.CreateVirtualProviderAPI)
	apiGroup.GET("/v1/virtual-providers/{id}", s.GetVirtualProviderAPI)
	apiGroup.PUT("/v1/virtual-providers/{id}", s.UpdateVirtualProviderAPI)
	apiGroup.DELETE("/v1/virtual-providers/{id}", s.DeleteVirtualProviderAPI)
	apiGroup.GET("/v1/virtual-providers/{id}/grants", s.ListVirtualProviderGrantsAPI)
	apiGroup.PUT("/v1/virtual-providers/{id}/grants", s.SaveVirtualProviderGrantAPI)
	apiGroup.DELETE("/v1/virtual-providers/{id}/grants/{workspace_id}", s.DeleteVirtualProviderGrantAPI)
	apiGroup.GET("/v1/personal-providers", s.ListPersonalProvidersAPI)
	apiGroup.GET("/v1/personal-providers/free-tier-catalog", s.FreeTierCatalogAPI)
	apiGroup.GET("/v1/personal-providers/policy", s.ProviderUsePolicyAPI)
	apiGroup.PUT("/v1/personal-providers/policy", s.ProviderUsePolicyAPI)
	apiGroup.GET("/v1/personal-providers/{id}/quota", s.ProviderQuotaUsageAPI)
	apiGroup.GET("/v1/providers/{key}/quota", s.ProviderQuotaUsageAPI)
	apiGroup.POST("/v1/personal-providers/routing-profiles", s.CreatePersonalRoutingProfileAPI)
	apiGroup.GET("/v1/personal-providers/routing-profiles", s.ListRoutingProfilesAPI)
	apiGroup.GET("/v1/personal-providers/routing-profiles/{id}", s.GetRoutingProfileAPI)
	apiGroup.PUT("/v1/personal-providers/routing-profiles/{id}", s.UpdateRoutingProfileAPI)
	apiGroup.DELETE("/v1/personal-providers/routing-profiles/{id}", s.DeleteRoutingProfileAPI)
	apiGroup.POST("/v1/personal-providers", s.CreatePersonalProviderAPI)
	apiGroup.GET("/v1/personal-providers/{id}", s.GetPersonalProviderAPI)
	apiGroup.PUT("/v1/personal-providers/{id}", s.UpdatePersonalProviderAPI)
	apiGroup.PUT("/v1/personal-providers/{id}/scope", s.SetPersonalProviderScopeAPI)
	apiGroup.PUT("/v1/personal-providers/{id}/disable", s.SetPersonalProviderDisabledAPI)
	apiGroup.POST("/v1/personal-providers/{id}/move-to-workspace", s.MovePersonalProviderToWorkspaceAPI)
	apiGroup.DELETE("/v1/personal-providers/{id}", s.DeletePersonalProviderAPI)
	apiGroup.POST("/v1/personal-providers/discover-models", s.DiscoverPersonalProviderModelsAPI)
	apiGroup.POST("/v1/personal-providers/discover-embedding-models", s.DiscoverPersonalProviderEmbeddingModelsAPI)
	apiGroup.POST("/v1/personal-providers/device-auth", s.DeviceAuthAPI)
	apiGroup.GET("/v1/personal-providers/device-auth-status", s.DeviceAuthStatusAPI)
	apiGroup.POST("/v1/personal-providers/claude-auth", s.ClaudeAuthStartAPI)
	apiGroup.POST("/v1/personal-providers/claude-auth/callback", s.ClaudeAuthCallbackAPI)
	apiGroup.POST("/v1/personal-providers/claude-auth/token", s.ClaudeAuthTokenAPI)
	apiGroup.POST("/v1/personal-providers/claude-auth/sync", s.ClaudeAuthSyncAPI)

	// API Token management
	apiGroup.GET("/v1/api-tokens", s.ListAPITokensAPI)
	apiGroup.POST("/v1/api-tokens", s.CreateAPITokenAPI)
	apiGroup.PUT("/v1/api-tokens/{id}", s.UpdateAPITokenAPI)
	apiGroup.PUT("/v1/api-tokens/{id}/pause", s.SetAPITokenPausedAPI)
	apiGroup.POST("/v1/api-tokens/{id}/rotate", s.RotateAPITokenAPI)
	apiGroup.DELETE("/v1/api-tokens/{id}", s.DeleteAPITokenAPI)
	apiGroup.GET("/v1/api-tokens/{id}/usage", s.GetTokenUsageAPI)
	apiGroup.GET("/v1/api-tokens/{id}/accounts", s.GetAPITokenAccountsAPI)
	apiGroup.POST("/v1/api-tokens/{id}/usage/reset", s.ResetTokenUsageAPI)

	// Provider templates
	apiGroup.GET("/v1/provider-templates", s.ListProviderTemplatesAPI)
	apiGroup.POST("/v1/provider-templates", s.CreateProviderTemplateAPI)
	apiGroup.PUT("/v1/provider-templates/{id}", s.UpdateProviderTemplateAPI)
	apiGroup.DELETE("/v1/provider-templates/{id}", s.DeleteProviderTemplateAPI)

	// Routing profile management
	apiGroup.GET("/v1/routing-profiles", s.ListRoutingProfilesAPI)
	apiGroup.POST("/v1/routing-profiles", s.CreateRoutingProfileAPI)
	apiGroup.GET("/v1/routing-profiles/{id}", s.GetRoutingProfileAPI)
	apiGroup.PUT("/v1/routing-profiles/{id}", s.UpdateRoutingProfileAPI)
	apiGroup.DELETE("/v1/routing-profiles/{id}", s.DeleteRoutingProfileAPI)

	// Workflow management
	apiGroup.GET("/v1/workflow-node-types", s.ListWorkflowNodeTypesAPI)
	apiGroup.GET("/v1/workflows", s.ListWorkflowsAPI)
	apiGroup.POST("/v1/workflows", s.CreateWorkflowAPI)
	apiGroup.POST("/v1/workflows/run/{id}", s.RunWorkflowAPI)
	apiGroup.POST("/v1/workflows/run-stream/{id}", s.RunWorkflowStreamAPI)
	apiGroup.GET("/v1/workflows/{id}/executions", s.ListWorkflowExecutionsAPI)
	apiGroup.GET("/v1/workflows/{id}/runs", s.ListWorkflowRunsAPI)
	apiGroup.GET("/v1/workflows/{id}/executions/{execution}", s.GetWorkflowExecutionAPI)
	apiGroup.POST("/v1/workflows/{id}/executions/{execution}/{action}", s.DecideWorkflowExecutionAPI)
	apiGroup.GET("/v1/workflows/{id}", s.GetWorkflowAPI)
	apiGroup.PUT("/v1/workflows/{id}", s.UpdateWorkflowAPI)
	apiGroup.DELETE("/v1/workflows/{id}", s.DeleteWorkflowAPI)
	apiGroup.POST("/v1/workflows/{id}/publish", s.PublishWorkflowAPI)
	apiGroup.POST("/v1/workflows/{id}/duplicate", s.DuplicateWorkflowAPI)

	// Workflow version management
	apiGroup.GET("/v1/workflows/{id}/versions", s.ListWorkflowVersionsAPI)
	apiGroup.GET("/v1/workflows/{id}/versions/{version}", s.GetWorkflowVersionAPI)
	apiGroup.PUT("/v1/workflows/{id}/active-version", s.SetActiveVersionAPI)

	// Trigger management
	apiGroup.GET("/v1/workflows/{id}/triggers", s.ListTriggersAPI)   // backward compat
	apiGroup.POST("/v1/workflows/{id}/triggers", s.CreateTriggerAPI) // backward compat
	apiGroup.GET("/v1/triggers", s.ListAllTriggersAPI)
	apiGroup.GET("/v1/triggers/cron-preview", s.PreviewCronAPI)
	apiGroup.POST("/v1/triggers", s.CreateTriggerGenericAPI) // generic create for any target
	apiGroup.GET("/v1/triggers/{id}", s.GetTriggerAPI)
	apiGroup.PUT("/v1/triggers/{id}", s.UpdateTriggerAPI)
	apiGroup.DELETE("/v1/triggers/{id}", s.DeleteTriggerAPI)
	apiGroup.GET("/v1/triggers/{id}/deliveries", s.ListWebhookDeliveriesAPI)
	apiGroup.POST("/v1/triggers/{id}/run", s.RunTriggerNowAPI)
	apiGroup.GET("/v1/triggers/{id}/runs", s.ListCronRunsAPI)
	apiGroup.GET("/v1/cron-runs/{id}", s.GetCronRunAPI)

	// Dedicated webhook listeners (installation administration).
	apiGroup.GET("/v1/webhook-servers", s.ListWebhookServersAPI)
	apiGroup.POST("/v1/webhook-servers", s.CreateWebhookServerAPI)
	apiGroup.POST("/v1/webhook-servers/reload", s.ReloadWebhookServersAPI)
	apiGroup.GET("/v1/webhook-servers/{id}", s.GetWebhookServerAPI)
	apiGroup.PUT("/v1/webhook-servers/{id}", s.UpdateWebhookServerAPI)
	apiGroup.DELETE("/v1/webhook-servers/{id}", s.DeleteWebhookServerAPI)

	// Skill management
	apiGroup.GET("/v1/skills", s.ListSkillsAPI)
	apiGroup.POST("/v1/skills", s.CreateSkillAPI)
	apiGroup.POST("/v1/skills/import", s.ImportSkillAPI)
	apiGroup.POST("/v1/skills/import-url", s.ImportSkillFromURLAPI)
	apiGroup.POST("/v1/skills/import-url/preview", s.PreviewImportURLAPI)
	apiGroup.POST("/v1/skills/import-skillmd", s.ImportSkillMDAPI)
	apiGroup.POST("/v1/skills/import-files", s.ImportSkillFilesAPI)
	apiGroup.GET("/v1/skills/{id}", s.GetSkillAPI)
	apiGroup.PUT("/v1/skills/{id}", s.UpdateSkillAPI)
	apiGroup.DELETE("/v1/skills/{id}", s.DeleteSkillAPI)
	apiGroup.POST("/v1/skills/{id}/publish", s.PublishSkillAPI)
	apiGroup.GET("/v1/skills/{id}/export", s.ExportSkillAPI)
	apiGroup.GET("/v1/skills/{id}/export-md", s.ExportSkillMDAPI)
	apiGroup.GET("/v1/skills/{id}/export-package", s.ExportSkillPackageAPI)
	apiGroup.GET("/v1/skills/{id}/files", s.ListSkillFilesAPI)
	apiGroup.PUT("/v1/skills/{id}/files", s.PutSkillFilesAPI)
	apiGroup.DELETE("/v1/skills/{id}/files", s.DeleteSkillFileAPI)
	apiGroup.GET("/v1/skills/{id}/update-check", s.CheckSkillUpdateAPI)
	apiGroup.POST("/v1/skills/{id}/update", s.ApplySkillUpdateAPI)

	// Skill templates (predefined / store)
	apiGroup.GET("/v1/skill-templates", s.ListSkillTemplatesAPI)
	apiGroup.GET("/v1/skill-templates/{slug}", s.GetSkillTemplateAPI)
	apiGroup.POST("/v1/skill-templates/{slug}/install", s.InstallSkillTemplateAPI)

	// Integration packs
	apiGroup.GET("/v1/integration-packs", s.ListIntegrationPacksAPI)
	apiGroup.POST("/v1/integration-packs", s.CreatePackAPI)
	apiGroup.GET("/v1/integration-packs/{slug}", s.GetIntegrationPackAPI)
	apiGroup.DELETE("/v1/integration-packs/{slug}", s.DeletePackAPI)
	apiGroup.POST("/v1/integration-packs/{slug}/install", s.InstallIntegrationPackAPI)
	apiGroup.POST("/v1/integration-packs/{slug}/skills", s.AddSkillToPackAPI)
	apiGroup.POST("/v1/integration-packs/{slug}/agents", s.AddAgentToPackAPI)
	apiGroup.POST("/v1/integration-packs/{slug}/mcp-sets", s.AddMCPSetToPackAPI)
	apiGroup.DELETE("/v1/integration-packs/{slug}/{type}/{name}", s.RemoveFromPackAPI)

	// Pack sources (Git repos)
	apiGroup.GET("/v1/pack-sources", s.ListPackSourcesAPI)
	apiGroup.POST("/v1/pack-sources", s.CreatePackSourceAPI)
	apiGroup.DELETE("/v1/pack-sources/{id}", s.DeletePackSourceAPI)
	apiGroup.POST("/v1/pack-sources/{id}/sync", s.SyncPackSourceAPI)

	// Guides (user-authored markdown docs)
	apiGroup.GET("/v1/guides", s.ListGuidesAPI)
	apiGroup.POST("/v1/guides", s.CreateGuideAPI)
	apiGroup.GET("/v1/guides/{id}", s.GetGuideAPI)
	apiGroup.PUT("/v1/guides/{id}", s.UpdateGuideAPI)
	apiGroup.DELETE("/v1/guides/{id}", s.DeleteGuideAPI)

	// Variable management
	apiGroup.GET("/v1/variables", s.ListVariablesAPI)
	apiGroup.POST("/v1/variables", s.CreateVariableAPI)
	apiGroup.GET("/v1/variables/{id}", s.GetVariableAPI)
	apiGroup.PUT("/v1/variables/{id}", s.UpdateVariableAPI)
	apiGroup.DELETE("/v1/variables/{id}", s.DeleteVariableAPI)

	// Node config management
	apiGroup.GET("/v1/node-configs", s.ListNodeConfigsAPI)
	apiGroup.POST("/v1/node-configs", s.CreateNodeConfigAPI)
	apiGroup.GET("/v1/node-configs/{id}", s.GetNodeConfigAPI)
	apiGroup.PUT("/v1/node-configs/{id}", s.UpdateNodeConfigAPI)
	apiGroup.DELETE("/v1/node-configs/{id}", s.DeleteNodeConfigAPI)
	apiGroup.POST("/v1/node-configs/{id}/test", s.TestNodeConfigAPI)

	// Agent management
	apiGroup.GET("/v1/agents", s.ListAgentsAPI)
	apiGroup.POST("/v1/agents", s.CreateAgentAPI)
	apiGroup.POST("/v1/agents/import", s.ImportAgentAPI)
	apiGroup.POST("/v1/agents/import/preview", s.PreviewImportAgentAPI)
	apiGroup.GET("/v1/agents/{id}", s.GetAgentAPI)
	apiGroup.PUT("/v1/agents/{id}", s.UpdateAgentAPI)
	apiGroup.DELETE("/v1/agents/{id}", s.DeleteAgentAPI)
	apiGroup.POST("/v1/agents/{id}/publish", s.PublishAgentAPI)
	apiGroup.GET("/v1/agents/{id}/export", s.ExportAgentAPI)
	apiGroup.GET("/v1/agents/{id}/export-json", s.ExportAgentJSONAPI)

	apiGroup.GET("/v1/agents/{id}/tasks", s.ListTasksByAgentAPI)
	apiGroup.GET("/v1/agents/{id}/budget", s.GetAgentBudgetAPI)
	apiGroup.PUT("/v1/agents/{id}/budget", s.SetAgentBudgetAPI)
	apiGroup.GET("/v1/agents/{id}/usage", s.GetAgentUsageAPI)
	apiGroup.GET("/v1/agents/{id}/spend", s.GetAgentSpendAPI)
	apiGroup.POST("/v1/agents/{id}/heartbeat", s.RecordHeartbeatAPI)
	apiGroup.GET("/v1/agents/{id}/heartbeat-status", s.GetHeartbeatAPI)
	apiGroup.GET("/v1/heartbeats", s.ListHeartbeatsAPI)

	// Organization management
	apiGroup.GET("/v1/organizations", s.ListOrganizationsAPI)
	apiGroup.POST("/v1/organizations", s.CreateOrganizationAPI)
	apiGroup.POST("/v1/organizations/import", s.ImportOrganizationBundleAPI)
	apiGroup.POST("/v1/organizations/import/preview", s.PreviewImportBundleAPI)
	apiGroup.GET("/v1/organizations/{id}", s.GetOrganizationAPI)
	apiGroup.GET("/v1/organizations/{id}/budget", s.GetOrganizationBudgetAPI)
	apiGroup.PUT("/v1/organizations/{id}", s.UpdateOrganizationAPI)
	apiGroup.DELETE("/v1/organizations/{id}", s.DeleteOrganizationAPI)
	apiGroup.GET("/v1/organizations/{id}/export", s.ExportOrganizationBundleAPI)

	// Organization–Agent membership
	apiGroup.GET("/v1/organizations/{id}/agents", s.ListOrganizationAgentsAPI)
	apiGroup.POST("/v1/organizations/{id}/agents", s.AddAgentToOrganizationAPI)
	apiGroup.PUT("/v1/organizations/{id}/agents/{agent_id}", s.UpdateOrganizationAgentAPI)
	apiGroup.DELETE("/v1/organizations/{id}/agents/{agent_id}", s.RemoveAgentFromOrganizationAPI)

	// Organization task intake (async)
	apiGroup.POST("/v1/organizations/{id}/tasks", s.IntakeTaskAPI)

	// Goal management
	apiGroup.GET("/v1/goals", s.ListGoalsAPI)
	apiGroup.POST("/v1/goals", s.CreateGoalAPI)
	apiGroup.GET("/v1/goals/{id}", s.GetGoalAPI)
	apiGroup.PUT("/v1/goals/{id}", s.UpdateGoalAPI)
	apiGroup.DELETE("/v1/goals/{id}", s.DeleteGoalAPI)
	apiGroup.GET("/v1/goals/{id}/children", s.ListGoalChildrenAPI)
	apiGroup.GET("/v1/goals/{id}/ancestry", s.GetGoalAncestryAPI)

	// Task management
	apiGroup.GET("/v1/tasks", s.ListTasksAPI)
	apiGroup.POST("/v1/tasks", s.CreateTaskAPI)
	apiGroup.GET("/v1/tasks/{id}", s.GetTaskAPI)
	apiGroup.PUT("/v1/tasks/{id}", s.UpdateTaskAPI)
	apiGroup.DELETE("/v1/tasks/{id}", s.DeleteTaskAPI)
	apiGroup.POST("/v1/tasks/{id}/checkout", s.CheckoutTaskAPI)
	apiGroup.POST("/v1/tasks/{id}/release", s.ReleaseTaskAPI)
	apiGroup.POST("/v1/tasks/{id}/process", s.ProcessTaskAPI)
	apiGroup.POST("/v1/tasks/{id}/cancel", s.CancelTaskDelegationAPI)
	apiGroup.POST("/v1/tasks/{id}/chat", s.CreateTaskChatAPI)
	apiGroup.GET("/v1/active-delegations", s.ListActiveDelegationsAPI)

	// Model pricing
	apiGroup.GET("/v1/model-pricing", s.ListModelPricingAPI)
	apiGroup.POST("/v1/model-pricing", s.SetModelPricingAPI)
	apiGroup.GET("/v1/model-pricing/catalog", s.ExportModelPricingCatalogAPI)
	apiGroup.POST("/v1/model-pricing/catalog/import", s.ImportModelPricingCatalogAPI)
	apiGroup.POST("/v1/model-pricing/agent/preview", s.PreviewModelPricingAgentAPI)
	apiGroup.GET("/v1/model-pricing/sync/sources", s.ListModelPricingSyncSourcesAPI)
	apiGroup.POST("/v1/model-pricing/sync/preview", s.PreviewModelPricingSyncAPI)
	apiGroup.POST("/v1/model-pricing/sync/apply", s.ApplyModelPricingSyncAPI)
	apiGroup.DELETE("/v1/model-pricing/{id}", s.DeleteModelPricingAPI)
	apiGroup.POST("/v1/model-pricing/{id}/reset", s.ResetModelPricingAPI)

	// Project management
	apiGroup.GET("/v1/projects", s.ListProjectsAPI)
	apiGroup.POST("/v1/projects", s.CreateProjectAPI)
	apiGroup.GET("/v1/projects/{id}", s.GetProjectAPI)
	apiGroup.PUT("/v1/projects/{id}", s.UpdateProjectAPI)
	apiGroup.DELETE("/v1/projects/{id}", s.DeleteProjectAPI)
	apiGroup.GET("/v1/goals/{id}/projects", s.ListProjectsByGoalAPI)
	apiGroup.GET("/v1/organizations/{id}/projects", s.ListProjectsByOrganizationAPI)

	// User-owned coding environments. Repository/worktree/session execution is
	// layered onto these opaque space IDs; callers never select host paths.
	// Developer space: one per account and workspace, so no space ID in paths.
	// Several spaces per account; /developer-space/* takes ?space= or the
	// X-AT-Developer-Space header and defaults to the account's default space.
	apiGroup.GET("/v1/developer-spaces", s.ListDeveloperSpacesAPI)
	apiGroup.POST("/v1/developer-spaces", s.CreateDeveloperSpaceAPI)
	apiGroup.PATCH("/v1/developer-spaces/{id}", s.UpdateDeveloperSpaceMetaAPI)
	apiGroup.DELETE("/v1/developer-spaces/{id}", s.DeleteDeveloperSpaceAPI)
	// The account's own computers (Developer Spaces → Computers).
	apiGroup.GET("/v1/developer-machines", s.ListDeveloperMachinesAPI)
	apiGroup.POST("/v1/developer-machines", s.CreateDeveloperMachineAPI)
	apiGroup.PATCH("/v1/developer-machines/{id}", s.UpdateDeveloperMachineAPI)
	apiGroup.DELETE("/v1/developer-machines/{id}", s.DeleteDeveloperMachineAPI)
	apiGroup.POST("/v1/developer-machines/{id}/pairing", s.PairDeveloperMachineAgainAPI)
	apiGroup.GET("/v1/developer-space", s.GetDeveloperSpaceAPI)
	apiGroup.PUT("/v1/developer-space", s.UpdateDeveloperSpaceAPI)
	apiGroup.POST("/v1/developer-space/reset", s.ResetDeveloperSpaceAPI)
	apiGroup.POST("/v1/developer-space/start", s.StartDeveloperSpaceAPI)
	apiGroup.POST("/v1/developer-space/stop", s.StopDeveloperSpaceAPI)
	apiGroup.GET("/v1/developer-space/home", s.DeveloperHomeAPI)
	apiGroup.PUT("/v1/developer-space/home", s.DeveloperHomeAPI)
	apiGroup.POST("/v1/developer-space/home/files", s.UploadDeveloperHomeFileAPI)
	apiGroup.POST("/v1/developer-space/home/reset", s.ResetDeveloperHomeAPI)
	apiGroup.GET("/v1/developer-space/terminal", s.DeveloperSpaceTerminalAPI)
	apiGroup.GET("/v1/developer-space/files", s.ListDeveloperFilesAPI)
	apiGroup.GET("/v1/developer-space/files/content", s.ReadDeveloperFileAPI)
	apiGroup.PUT("/v1/developer-space/files/content", s.WriteDeveloperFileAPI)
	apiGroup.GET("/v1/developer-space/files/raw", s.DownloadDeveloperFileAPI)
	apiGroup.GET("/v1/developer-space/files/archive", s.DownloadDeveloperFolderAPI)
	apiGroup.POST("/v1/developer-space/files", s.CreateDeveloperFileAPI)
	apiGroup.POST("/v1/developer-space/files/rename", s.RenameDeveloperFileAPI)
	apiGroup.POST("/v1/developer-space/files/copy", s.CopyDeveloperFileAPI)
	apiGroup.POST("/v1/developer-space/files/upload", s.UploadDeveloperFileAPI)
	apiGroup.DELETE("/v1/developer-space/files", s.DeleteDeveloperFileAPI)
	apiGroup.GET("/v1/developer-space/search", s.SearchDeveloperFilesAPI)
	apiGroup.POST("/v1/developer-space/clone", s.CloneDeveloperProjectAPI)
	apiGroup.GET("/v1/developer-space/git/status", s.DeveloperGitStatusAPI)
	apiGroup.GET("/v1/developer-space/git/diff", s.DeveloperGitDiffAPI)
	apiGroup.GET("/v1/developer-space/git/branches", s.DeveloperGitBranchesAPI)
	apiGroup.POST("/v1/developer-space/git/stage", s.DeveloperGitStageAPI)
	apiGroup.POST("/v1/developer-space/git/unstage", s.DeveloperGitUnstageAPI)
	apiGroup.POST("/v1/developer-space/git/discard", s.DeveloperGitDiscardAPI)
	apiGroup.POST("/v1/developer-space/git/commit", s.DeveloperGitCommitAPI)
	apiGroup.POST("/v1/developer-space/git/checkout", s.DeveloperGitCheckoutAPI)
	apiGroup.POST("/v1/developer-space/git/pull", s.DeveloperGitPullAPI)
	apiGroup.POST("/v1/developer-space/git/push", s.DeveloperGitPushAPI)
	// The coding agent runs in Chats; these are its Developer Space tools.
	// MCP servers inside the space, reached through the space itself.
	apiGroup.GET("/v1/developer-space/mcp-servers", s.DeveloperMCPServersAPI)
	apiGroup.GET("/v1/developer-space/publications", s.DeveloperMCPPublicationsAPI)
	apiGroup.POST("/v1/developer-space/publications", s.DeveloperMCPPublicationsAPI)
	apiGroup.DELETE("/v1/developer-space/publications/{id}", s.DeveloperMCPPublicationsAPI)
	apiGroup.PUT("/v1/developer-space/mcp-servers", s.SaveDeveloperMCPServerAPI)
	apiGroup.DELETE("/v1/developer-space/mcp-servers", s.DeleteDeveloperMCPServerAPI)
	apiGroup.POST("/v1/developer-space/mcp-servers/oauth/start", s.DeveloperMCPOAuthStartAPI)
	apiGroup.DELETE("/v1/developer-space/mcp-servers/oauth", s.DeveloperMCPOAuthSignOutAPI)
	apiGroup.GET("/v1/developer-space/mcp-servers/oauth/sign-ins/{id}", s.DeveloperMCPSignInAPI)
	apiGroup.DELETE("/v1/developer-space/mcp-servers/oauth/sign-ins/{id}", s.DeveloperMCPSignInAPI)
	apiGroup.GET("/v1/developer-space/tools", s.DeveloperToolListAPI)
	apiGroup.GET("/v1/memory/vaults", s.ListMemoryVaultsAPI)
	apiGroup.GET("/v1/memory/notes", s.ListMemoryNotesAPI)
	apiGroup.GET("/v1/memory/note", s.GetMemoryNoteAPI)
	apiGroup.PUT("/v1/memory/note", s.PutMemoryNoteAPI)
	apiGroup.DELETE("/v1/memory/note", s.DeleteMemoryNoteAPI)
	apiGroup.GET("/v1/memory/resolve", s.ResolveMemoryLinkAPI)
	apiGroup.POST("/v1/developer-space/tools/call", s.DeveloperToolCallAPI)

	// Issue comments
	apiGroup.GET("/v1/tasks/{id}/comments", s.ListCommentsByTaskAPI)
	apiGroup.POST("/v1/tasks/{id}/comments", s.CreateCommentAPI)
	apiGroup.GET("/v1/comments/{id}", s.GetCommentAPI)
	apiGroup.PUT("/v1/comments/{id}", s.UpdateCommentAPI)
	apiGroup.DELETE("/v1/comments/{id}", s.DeleteCommentAPI)

	// Label management
	apiGroup.GET("/v1/labels", s.ListLabelsAPI)
	apiGroup.POST("/v1/labels", s.CreateLabelAPI)
	apiGroup.GET("/v1/labels/{id}", s.GetLabelAPI)
	apiGroup.PUT("/v1/labels/{id}", s.UpdateLabelAPI)
	apiGroup.DELETE("/v1/labels/{id}", s.DeleteLabelAPI)
	apiGroup.GET("/v1/labels/{id}/tasks", s.ListTasksForLabelAPI)
	apiGroup.POST("/v1/tasks/{id}/labels/{label_id}", s.AddLabelToTaskAPI)
	apiGroup.DELETE("/v1/tasks/{id}/labels/{label_id}", s.RemoveLabelFromTaskAPI)
	apiGroup.GET("/v1/tasks/{id}/labels", s.ListLabelsForTaskAPI)

	// Heartbeat runs (execution tracking)
	apiGroup.GET("/v1/agents/{id}/runs", s.ListHeartbeatRunsAPI)
	apiGroup.POST("/v1/agents/{id}/runs", s.CreateHeartbeatRunAPI)
	apiGroup.GET("/v1/agents/{id}/active-run", s.GetActiveRunAPI)
	apiGroup.GET("/v1/heartbeat-runs/{id}", s.GetHeartbeatRunAPI)
	apiGroup.PUT("/v1/heartbeat-runs/{id}", s.UpdateHeartbeatRunAPI)

	// Wakeup requests
	apiGroup.POST("/v1/agents/{id}/wakeup", s.CreateWakeupRequestAPI)
	apiGroup.GET("/v1/agents/{id}/wakeup-requests", s.ListPendingWakeupRequestsAPI)
	apiGroup.POST("/v1/agents/{id}/wakeup-requests/promote", s.PromoteDeferredWakeupAPI)
	apiGroup.GET("/v1/wakeup-requests/{id}", s.GetWakeupRequestAPI)
	apiGroup.POST("/v1/wakeup-requests/{id}/dispatch", s.MarkWakeupDispatchedAPI)

	// Agent runtime state
	apiGroup.GET("/v1/agents/{id}/runtime-state", s.GetAgentRuntimeStateAPI)
	apiGroup.PUT("/v1/agents/{id}/runtime-state", s.UpsertAgentRuntimeStateAPI)
	apiGroup.POST("/v1/agents/{id}/runtime-state/accumulate", s.AccumulateUsageAPI)

	// Agent task sessions
	apiGroup.GET("/v1/agents/{id}/task-sessions", s.ListAgentTaskSessionsAPI)
	apiGroup.GET("/v1/agents/{id}/task-sessions/{task_key}", s.GetAgentTaskSessionAPI)
	apiGroup.PUT("/v1/agents/{id}/task-sessions/{task_key}", s.UpsertAgentTaskSessionAPI)
	apiGroup.DELETE("/v1/agents/{id}/task-sessions/{task_key}", s.DeleteAgentTaskSessionAPI)

	// Approvals
	apiGroup.GET("/v1/approvals", s.ListApprovalsAPI)
	apiGroup.POST("/v1/approvals", s.CreateApprovalAPI)
	apiGroup.GET("/v1/approvals/pending", s.ListPendingApprovalsAPI)
	apiGroup.GET("/v1/approvals/{id}", s.GetApprovalAPI)
	apiGroup.PUT("/v1/approvals/{id}", s.UpdateApprovalAPI)

	// Agent config revisions
	apiGroup.GET("/v1/agents/{id}/config-revisions", s.ListAgentConfigRevisionsAPI)
	apiGroup.GET("/v1/agents/{id}/config-revisions/latest", s.GetLatestAgentConfigRevisionAPI)
	apiGroup.GET("/v1/agent-config-revisions/{id}", s.GetAgentConfigRevisionAPI)

	// Cost events
	apiGroup.GET("/v1/cost-events", s.ListCostEventsAPI)
	apiGroup.POST("/v1/cost-events", s.RecordCostEventAPI)
	apiGroup.GET("/v1/cost-events/by-billing-code", s.GetCostByBillingCodeAPI)
	apiGroup.GET("/v1/agents/{id}/cost", s.GetCostByAgentAPI)
	apiGroup.GET("/v1/projects/{id}/cost", s.GetCostByProjectAPI)
	apiGroup.GET("/v1/goals/{id}/cost", s.GetCostByGoalAPI)
	apiGroup.GET("/v1/tasks/{id}/cost", s.GetCostByTaskAPI)

	// Usage dashboard (tokens, requests, latency, errors, budgets)
	apiGroup.GET("/v1/usage/summary", s.GetUsageSummaryAPI)
	apiGroup.GET("/v1/usage/grouped", s.GetUsageGroupedAPI)
	apiGroup.GET("/v1/usage/timeseries", s.GetUsageTimeSeriesAPI)
	apiGroup.GET("/v1/usage/budgets", s.GetUsageBudgetsAPI)

	// LLM call audit (full request/response bodies, Langfuse-style tracing)
	apiGroup.GET("/v1/llm-calls", s.ListLLMCallsAPI)
	apiGroup.GET("/v1/trace-export", s.TraceExportSettingsAPI)
	apiGroup.PUT("/v1/trace-export", s.TraceExportSettingsAPI)
	apiGroup.POST("/v1/trace-export/test", s.TraceExportSettingsAPI)
	apiGroup.GET("/v1/guardrails", s.ListGuardrailPoliciesAPI)
	apiGroup.POST("/v1/guardrails", s.CreateGuardrailPolicyAPI)
	apiGroup.POST("/v1/guardrails/test", s.TestGuardrailPolicyAPI)
	apiGroup.PUT("/v1/guardrails/{id}", s.UpdateGuardrailPolicyAPI)
	apiGroup.DELETE("/v1/guardrails/{id}", s.DeleteGuardrailPolicyAPI)
	apiGroup.GET("/v1/trace-privacy/rules", s.ListTracePrivacyRulesAPI)
	apiGroup.POST("/v1/trace-privacy/rules", s.CreateTracePrivacyRuleAPI)
	apiGroup.PUT("/v1/trace-privacy/rules/{id}", s.UpdateTracePrivacyRuleAPI)
	apiGroup.DELETE("/v1/trace-privacy/rules/{id}", s.DeleteTracePrivacyRuleAPI)
	apiGroup.POST("/v1/trace-privacy/rules/{id}/apply", s.ApplyTracePrivacyRuleAPI)
	apiGroup.GET("/v1/trace-privacy/settings", s.TracePrivacySettingsAPI)
	apiGroup.PUT("/v1/trace-privacy/settings", s.TracePrivacySettingsAPI)
	apiGroup.GET("/v1/trace-privacy/opt-out", s.TracePrivacyOptOutAPI)
	apiGroup.PUT("/v1/trace-privacy/opt-out", s.TracePrivacyOptOutAPI)
	apiGroup.GET("/v1/llm-calls/traces", s.ListLLMCallTracesAPI)
	apiGroup.GET("/v1/llm-calls/conversations", s.ListLLMCallConversationsAPI)
	apiGroup.GET("/v1/llm-calls/{id}", s.GetLLMCallAPI)
	apiGroup.GET("/v1/traces", s.ListTracesAPI)
	apiGroup.GET("/v1/traces/facets", s.GetTraceFacetsAPI)
	apiGroup.GET("/v1/traces/sessions", s.ListTraceSessionsAPI)
	apiGroup.GET("/v1/traces/sessions/{id}", s.GetTraceSessionAPI)
	apiGroup.DELETE("/v1/traces/scores/{id}", s.DeleteTraceScoreAPI)
	apiGroup.GET("/v1/traces/{id}", s.GetTraceAPI)
	apiGroup.POST("/v1/traces/{id}/scores", s.CreateTraceScoreAPI)
	apiGroup.PUT("/v1/traces/{id}/bookmark", s.SetTraceBookmarkAPI)

	// Chat session management
	s.registerChatSessionRoutes(apiGroup)

	// Bot config management
	apiGroup.GET("/v1/bots", s.ListBotConfigsAPI)
	apiGroup.GET("/v1/bots/video-templates", s.ListBotVideoTemplatesAPI)
	apiGroup.POST("/v1/bots", s.CreateBotConfigAPI)
	apiGroup.GET("/v1/bots/{id}", s.GetBotConfigAPI)
	apiGroup.PUT("/v1/bots/{id}", s.UpdateBotConfigAPI)
	apiGroup.DELETE("/v1/bots/{id}", s.DeleteBotConfigAPI)
	apiGroup.POST("/v1/bots/{id}/start", s.StartBotAPI)
	apiGroup.POST("/v1/bots/{id}/stop", s.StopBotAPI)
	apiGroup.GET("/v1/bots/{id}/status", s.GetBotStatusAPI)

	// Marketplace management
	apiGroup.GET("/v1/marketplaces", s.ListMarketplacesAPI)
	apiGroup.POST("/v1/marketplaces", s.CreateMarketplaceAPI)
	apiGroup.GET("/v1/marketplaces/{id}", s.GetMarketplaceAPI)
	apiGroup.PUT("/v1/marketplaces/{id}", s.UpdateMarketplaceAPI)
	apiGroup.DELETE("/v1/marketplaces/{id}", s.DeleteMarketplaceAPI)
	apiGroup.GET("/v1/marketplace/sources", s.ListMarketplaceSourcesAPI)
	apiGroup.POST("/v1/marketplace/sources", s.CreateMarketplaceSourceAPI)
	apiGroup.PUT("/v1/marketplace/sources/{id}", s.UpdateMarketplaceSourceAPI)
	apiGroup.DELETE("/v1/marketplace/sources/{id}", s.DeleteMarketplaceSourceAPI)
	apiGroup.GET("/v1/marketplace/sources/{id}/catalog", s.MarketplaceSourceCatalogAPI)
	apiGroup.GET("/v1/marketplace/sources/{id}/plugins/{plugin}", s.MarketplacePluginAPI)
	apiGroup.POST("/v1/marketplace/sources/{id}/install", s.MarketplaceInstallAPI)
	apiGroup.GET("/v1/marketplace/mcp-updates", s.MarketplaceMCPUpdatesAPI)
	apiGroup.POST("/v1/marketplace/mcp-updates", s.MarketplaceMCPApplyUpdatesAPI)

	// User preferences management
	// Kanban board layout (per workspace, governed by the task capabilities)
	apiGroup.GET("/v1/task-board", s.GetTaskBoardAPI)
	apiGroup.PUT("/v1/task-board", s.SaveTaskBoardAPI)
	apiGroup.DELETE("/v1/task-board", s.ResetTaskBoardAPI)

	apiGroup.GET("/v1/user-preferences", s.ListUserPreferencesAPI)
	apiGroup.GET("/v1/user-preferences/{user_id}/{key}", s.GetUserPreferenceAPI)
	apiGroup.PUT("/v1/user-preferences", s.SetUserPreferenceAPI)
	apiGroup.DELETE("/v1/user-preferences/{user_id}/{key}", s.DeleteUserPreferenceAPI)

	// OAuth2 flow (generic, provider in query param)
	apiGroup.GET("/v1/oauth/start", s.OAuthStartAPI)
	apiGroup.GET("/v1/oauth/callback", s.OAuthCallbackAPI)
	apiGroup.GET("/v1/oauth/manual-url", s.OAuthManualAuthURLAPI)
	apiGroup.GET("/v1/oauth/code-display", s.OAuthCodeDisplayAPI)
	apiGroup.POST("/v1/oauth/exchange", s.OAuthExchangeAPI)
	apiGroup.GET("/v1/oauth/connections", s.OAuthConnectionsAPI)
	apiGroup.DELETE("/v1/oauth/connections/{provider}", s.OAuthDisconnectAPI)

	// Named connections (multi-instance OAuth / token credential sets).
	apiGroup.GET("/v1/connections", s.ListConnectionsAPI)
	apiGroup.POST("/v1/connections", s.CreateConnectionAPI)
	apiGroup.GET("/v1/connections/overview", s.ConnectionOverviewAPI)
	apiGroup.POST("/v1/connections/import-from-variables", s.ImportConnectionsFromVariablesAPI)
	apiGroup.GET("/v1/connections/{id}", s.GetConnectionAPI)
	apiGroup.PUT("/v1/connections/{id}", s.UpdateConnectionAPI)
	apiGroup.DELETE("/v1/connections/{id}", s.DeleteConnectionAPI)
	apiGroup.POST("/v1/connections/{id}/test", s.TestConnectionAPI)
	apiGroup.POST("/v1/connections/{id}/agents", s.BindConnectionAgentsAPI)

	apiGroup.GET("/v1/git-credentials", s.ListGitCredentialsAPI)
	apiGroup.POST("/v1/git-credentials/scan-host", s.ScanGitHostAPI)
	apiGroup.POST("/v1/git-credentials", s.CreateGitCredentialAPI)
	apiGroup.POST("/v1/git-credentials/{id}/rotate", s.RotateGitCredentialAPI)
	apiGroup.POST("/v1/git-credentials/{id}/test", s.TestGitCredentialAPI)
	apiGroup.DELETE("/v1/git-credentials/{id}", s.DeleteGitCredentialAPI)

	// Connectors (data-driven external-service connection types).
	apiGroup.GET("/v1/connectors", s.ListConnectorsAPI)
	apiGroup.POST("/v1/connectors", s.CreateConnectorAPI)
	apiGroup.GET("/v1/connectors/{slug}", s.GetConnectorAPI)
	apiGroup.PUT("/v1/connectors/{slug}", s.UpdateConnectorAPI)
	apiGroup.DELETE("/v1/connectors/{slug}", s.DeleteConnectorAPI)

	// General MCP server management
	apiGroup.GET("/v1/mcp/servers", s.ListMCPServersAPI)
	apiGroup.POST("/v1/mcp/servers", s.CreateMCPServerAPI)
	apiGroup.POST("/v1/mcp/servers/import", s.ImportMCPServerAPI)
	apiGroup.POST("/v1/mcp/servers/import/preview", s.PreviewImportMCPServerAPI)
	apiGroup.GET("/v1/mcp/servers/{id}", s.GetMCPServerAPI)
	apiGroup.PUT("/v1/mcp/servers/{id}", s.UpdateMCPServerAPI)
	apiGroup.DELETE("/v1/mcp/servers/{id}", s.DeleteMCPServerAPI)
	apiGroup.GET("/v1/mcp/servers/{id}/export", s.ExportMCPServerAPI)
	apiGroup.GET("/v1/mcp/servers/{id}/stdio-status", s.MCPServerStdioStatusAPI)
	apiGroup.POST("/v1/mcp/servers/{id}/stdio-restart", s.MCPServerStdioRestartAPI)
	apiGroup.POST("/v1/mcp/servers/{id}/stdio-stop", s.MCPServerStdioStopAPI)

	// MCP set management (internal MCPs)
	apiGroup.POST("/v1/mcp/oauth/start", s.MCPOAuthStartAPI)
	apiGroup.GET("/v1/mcp/oauth/callback", s.MCPOAuthCallbackAPI)
	apiGroup.GET("/v1/mcp/oauth/accounts", s.MCPOAuthAccountsAPI)
	// AT as the MCP authorization server: consent, the account's own grants,
	// and pre-registered clients of an MCP server.
	apiGroup.GET("/v1/mcp-auth/authorize", s.MCPAuthConsentInfoAPI)
	apiGroup.POST("/v1/mcp-auth/authorize", s.MCPAuthConsentAPI)
	apiGroup.GET("/v1/mcp-auth/grants", s.ListMCPAuthGrantsAPI)
	apiGroup.DELETE("/v1/mcp-auth/grants/{id}", s.RevokeMCPAuthGrantAPI)
	apiGroup.DELETE("/v1/mcp-auth/grants/{id}/consent", s.ForgetMCPAuthConsentAPI)
	apiGroup.GET("/v1/mcp-auth/clients", s.ListAllMCPAuthClientsAPI)
	apiGroup.DELETE("/v1/mcp-auth/clients/{id}", s.AdminDeleteMCPAuthClientAPI)
	apiGroup.GET("/v1/mcp/servers/{id}/oauth-clients", s.ListMCPAuthClientsAPI)
	apiGroup.POST("/v1/mcp/servers/{id}/oauth-clients", s.CreateMCPAuthClientAPI)
	apiGroup.DELETE("/v1/mcp/servers/{id}/oauth-clients/{client}", s.DeleteMCPAuthClientAPI)
	apiGroup.GET("/v1/mcp/sets", s.ListMCPSetsAPI)
	apiGroup.POST("/v1/mcp/sets", s.CreateMCPSetAPI)
	apiGroup.POST("/v1/mcp/sets/import", s.ImportMCPSetAPI)
	apiGroup.POST("/v1/mcp/sets/import/preview", s.PreviewImportMCPSetAPI)
	apiGroup.GET("/v1/mcp/sets/{id}", s.GetMCPSetAPI)
	apiGroup.PUT("/v1/mcp/sets/{id}", s.UpdateMCPSetAPI)
	apiGroup.DELETE("/v1/mcp/sets/{id}", s.DeleteMCPSetAPI)
	apiGroup.POST("/v1/mcp/sets/{id}/publish", s.PublishMCPSetAPI)
	apiGroup.GET("/v1/mcp/sets/{id}/export", s.ExportMCPSetAPI)
	apiGroup.GET("/v1/mcp/sets/{id}/stdio-status", s.MCPSetStdioStatusAPI)
	apiGroup.POST("/v1/mcp/sets/{id}/stdio-restart", s.MCPSetStdioRestartAPI)
	apiGroup.POST("/v1/mcp/sets/{id}/stdio-stop", s.MCPSetStdioStopAPI)
	apiGroup.POST("/v1/mcp/sets/{id}/inspect-upstreams", s.MCPSetInspectUpstreamsAPI)

	// Stdio MCP process introspection + persistent program library
	// (binaries / config files referenced by stdio upstream commands).
	apiGroup.GET("/v1/mcp/stdio-processes", s.ListStdioProcessesAPI)
	apiGroup.GET("/v1/mcp/binaries", s.ListMCPBinariesAPI)
	apiGroup.POST("/v1/mcp/binaries", s.UploadMCPBinaryAPI)
	apiGroup.DELETE("/v1/mcp/binaries/{name}", s.DeleteMCPBinaryAPI)

	// MCP set tool resolution (for Chat UI)
	apiGroup.GET("/v1/mcp/set-tools/{name}", s.ListMCPSetToolsAPI)
	apiGroup.POST("/v1/mcp/set-tools/{name}/call", s.CallMCPSetToolAPI)
	apiGroup.POST("/v1/mcp/set-tools/{name}/prompt", s.GetMCPSetPromptAPI)
	apiGroup.GET("/v1/mcp/elicitations", s.ListMCPElicitationsAPI)
	apiGroup.POST("/v1/mcp/elicitations/{id}", s.AnswerMCPElicitationAPI)
	apiGroup.GET("/v1/mcp/client-tool-calls", s.ListClientToolCallsAPI)
	apiGroup.POST("/v1/mcp/client-tool-calls/{id}", s.AnswerClientToolCallAPI)

	// MCP templates (store)
	apiGroup.GET("/v1/mcp-templates", s.ListMCPTemplatesAPI)
	apiGroup.GET("/v1/mcp-templates/{slug}", s.GetMCPTemplateAPI)
	apiGroup.POST("/v1/mcp-templates/{slug}/install", s.InstallMCPTemplateAPI)

	// Browser workbench and shared assistant completions.
	s.registerChatWorkbenchRoutes(apiGroup)
	s.registerChannelRoutes(apiGroup)

	// Configurable media storage: administrator settings plus per-user,
	// owner-scoped image objects (Playground attachments).
	apiGroup.GET("/v1/storage/settings", s.StorageSettingsAPI)
	apiGroup.PUT("/v1/storage/settings", s.StorageSettingsAPI)
	apiGroup.POST("/v1/storage/settings/test", s.StorageSettingsTestAPI)
	apiGroup.POST("/v1/media", s.MediaUploadAPI)
	apiGroup.GET("/v1/media", s.MediaListAPI)
	apiGroup.GET("/v1/media/{id}", s.MediaObjectAPI)
	apiGroup.DELETE("/v1/media/{id}", s.MediaObjectAPI)

	// MCP proxy endpoints (used by Chat UI for tool-calling loop)
	apiGroup.POST("/v1/mcp/list-tools", s.MCPListToolsAPI)
	apiGroup.POST("/v1/mcp/call-tool", s.MCPCallToolAPI)

	// Built-in tools (server-side tools for Chat UI: http, bash, js, url_fetch)
	apiGroup.GET("/v1/mcp/builtin-tools", s.BuiltinToolListAPI)
	apiGroup.POST("/v1/mcp/call-builtin-tool", s.BuiltinToolCallAPI)

	// Workflow run management
	apiGroup.GET("/v1/runs", s.ListActiveRunsAPI)
	apiGroup.POST("/v1/runs/{id}/cancel", s.CancelRunAPI)

	// File browser and execution-policy routes are registered by
	// registerRuntimeRoutes so they run under scoped execution authority.

	// Audio transcription
	apiGroup.POST("/v1/audio/transcribe", s.TranscribeAudioAPI)

	// Settings API (protected by admin token)
	settingsGroup := apiGroup.Group("/v1/settings")
	settingsGroup.Use(s.adminAuthMiddleware())
	settingsGroup.POST("/rotate-key", s.RotateKeyAPI)
	settingsGroup.GET("/agent-runtime", s.AgentRuntimeSettingsAPI)
	settingsGroup.PUT("/agent-runtime", s.AgentRuntimeSettingsAPI)
	settingsGroup.GET("/system", s.SystemSettingsAPI)
	settingsGroup.PUT("/system", s.SystemSettingsAPI)
	settingsGroup.GET("/mail", s.MailSettingsAPI)
	settingsGroup.PUT("/mail", s.MailSettingsAPI)
	settingsGroup.POST("/mail/test", s.MailSettingsTestAPI)

	// ////////////////////////////////////////////

	f, err := uiFiles()
	if err != nil {
		return nil, err
	}

	folderM, err := mfolder.New(uiFolderConfig(cfg.BasePath))
	if err != nil {
		return nil, err
	}

	folderM.SetFs(http.FS(f))

	spa := nativeauth.SPAFrameProtection(http.Handler(folderM))
	baseGroup.Handle("/*", spa)
	if cfg.BasePath != "" {
		// A trailing wildcard does not match its own slashless base, so
		// "/at" would 404 while only "/at/" served the app. Everything the
		// SPA builds is relative — asset URLs, axios baseURL, the service
		// worker scope, the session cookie path — so the trailing slash is
		// load-bearing and the bare prefix must be redirected onto it rather
		// than served, which would resolve every relative URL one level too
		// high.
		target := cfg.BasePath + "/"
		baseGroup.Handle("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirect := target
			if r.URL.RawQuery != "" {
				redirect += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, redirect, http.StatusMovedPermanently)
		}))
	}

	// Start bot adapters from DB config (managed via the UI).
	s.startBotsFromDB(ctx)

	// MCP servers inside Developer Spaces: idle clients close themselves.
	go s.reapDeveloperMCP(ctx)

	// Cleanup containers on shutdown.
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.containerManager.CleanupIdle(ctx, 30*time.Minute)
			case <-ctx.Done():
				slog.Info("server: cleaning up containers")
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				if err := s.containerManager.Shutdown(shutdownCtx); err != nil {
					slog.Warn("server: sandbox controller shutdown failed", "error", err.Error())
				}
				cancel()
				return
			}
		}
	}()

	return s, nil
}

// NewProviderInfo creates a ProviderInfo from a provider and its config.
func NewProviderInfo(provider service.LLMProvider, cfg config.LLMConfig) ProviderInfo {
	cap := time.Duration(0)
	if cfg.RateLimit != nil {
		cap = cfg.RateLimit.RetryAfterCap()
	}
	return ProviderInfo{
		provider:           provider,
		providerType:       cfg.Type,
		authType:           cfg.AuthType,
		defaultModel:       cfg.Model,
		models:             cfg.Models,
		modelLimits:        cfg.ModelLimits,
		modelCapabilities:  cfg.ModelCapabilities,
		embeddingModels:    cfg.EmbeddingModels,
		embeddingMaxInputs: cfg.EmbeddingMaxInputs,
		disabled:           cfg.Disabled,
		retryAfterCap:      cap,
	}
}

// capabilityConfig is the slice of the provider configuration capability
// resolution reads.
func (p ProviderInfo) capabilityConfig() config.LLMConfig {
	return config.LLMConfig{Type: p.providerType, Model: p.defaultModel, Models: p.models, ModelCapabilities: p.modelCapabilities}
}

// resolvedCapabilities resolves detection plus overrides for one model.
func (p ProviderInfo) resolvedCapabilities(model string) service.ModelCapabilities {
	return service.ProviderModelCapabilities(p.capabilityConfig(), model)
}

// WithProviderID attaches the immutable database identity used by provider
// budget policies. It intentionally leaves the public provider key unchanged.
func (p ProviderInfo) WithProviderID(id string) ProviderInfo {
	p.providerID = id
	return p
}

func (s *Server) Start(ctx context.Context) error {
	// Boot self-check: ensure the task workspace base dir exists and is writable.
	// /tmp is tmpfs on most Linux deployments and is wiped on reboot, so the dir
	// won't exist on a fresh boot. If creation fails (e.g. when running under a
	// non-root systemd User= and the dir was previously created by another user),
	// every subsequent task delegation logs a per-task warning and every
	// bash_execute fails with `chdir: no such file or directory` until the LLM
	// burns its iteration budget. Catch that here, loudly, at startup.
	ensureTaskWorkspaceBase(s.taskWorkspaceBase())

	// Dedicated webhook ports open alongside the main one and close with it.
	s.webhookListeners.Reload(ctx)
	context.AfterFunc(ctx, s.webhookListeners.Close)

	err := s.server.StartWithContext(ctx, net.JoinHostPort(s.config.Host, s.config.Port))
	// Background runs are detached from their requests; the shutdown has
	// cancelled them. Let them save and release their receipt while the
	// store is still open, so the next process can resume them at once.
	s.waitChatRuns(chatRunShutdownWait)
	return err
}

// ensureTaskWorkspaceBase makes sure the per-task workspace root exists and is
// writable by the current process. Failures are logged at ERROR level but do
// not abort startup — the server can still serve API/UI traffic; only org
// delegation tasks will be degraded.
func ensureTaskWorkspaceBase(base string) {
	if err := os.MkdirAll(base, 0o755); err != nil {
		slog.Error("startup: cannot create task workspace base — org delegation will fail",
			"path", base, "error", err.Error())
		return
	}
	// Best-effort chmod in case the dir already existed with a tighter mode.
	if err := os.Chmod(base, 0o755); err != nil {
		slog.Warn("startup: cannot chmod task workspace base", "path", base, "error", err.Error())
	}
	// Smoke-test write access by creating and removing a sentinel file.
	probe := filepath.Join(base, ".at-startup-probe")
	if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
		slog.Error("startup: task workspace base is not writable — org delegation will fail",
			"path", base, "error", err.Error(),
			"hint", "ensure the service user owns this directory; on systemd consider RuntimeDirectory= or chown the path")
		return
	}
	_ = os.Remove(probe)
	slog.Info("startup: task workspace base ready", "path", base)
}

// ─── Hot Reload ───

// reloadProvider creates a new LLMProvider from config and updates the
// in-memory provider registry. Called after DB create/update operations.
func (s *Server) reloadProvider(key string, cfg config.LLMConfig) error {
	if s.providerFactory == nil {
		return fmt.Errorf("no provider factory configured")
	}

	provider, err := s.providerFactory(cfg)
	if err != nil {
		return fmt.Errorf("create provider %q: %w", key, err)
	}

	// Wire the OAuth refresh persistence callback so rotated tokens are
	// saved back to the store. No-op for non-OAuth providers.
	// reloadWorkspaceProvider admits only legacy-default into this registry.
	s.wireClaudeOAuthCallback(key, provider, "legacy-default")
	s.wireChatGPTOAuthCallback(key, provider)

	info := NewProviderInfo(provider, cfg)

	s.providerMu.Lock()
	s.providers[key] = info
	s.providerMu.Unlock()

	slog.Info("provider hot-reloaded", "key", key, "type", cfg.Type)

	return nil
}

// removeProvider removes a provider from the in-memory registry.
// Called after DB delete operations.
func (s *Server) removeProvider(key string) {
	s.providerMu.Lock()
	delete(s.providers, key)
	s.providerMu.Unlock()

	slog.Info("provider removed from registry", "key", key)
}

// adminAuthMiddleware requires an installation administrator session. Missing
// authentication fails closed; bearer tokens and user headers are not identities.
func (s *Server) adminAuthMiddleware() func(http.Handler) http.Handler {
	if s.authSettings != nil {
		return s.authSettings.Require(true)
	}
	if s.nativeAuth != nil {
		return s.nativeAuth.Require(true)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpResponse(w, "administrator sign-in required", http.StatusForbidden)
		})
	}
}

// connectionLookupFunc returns a workflow.ConnectionLookup that resolves a
// named Connection by ID. Returns nil when the connection store is not
// configured (in which case agent_call nodes resolve only against global
// variables, preserving pre-connections behavior).
func (s *Server) connectionLookupFunc() workflow.ConnectionLookup {
	if s.connectionStore == nil {
		return nil
	}
	return func(ctx context.Context, id string) (*service.Connection, error) {
		// Runtime use needs the unredacted record behind connections.use,
		// not the management DTO, which blanks credentials for callers
		// without credentials.manage and so silently broke bound skills.
		if resolver, ok := s.store.(service.WorkspaceCredentialStorer); ok {
			if _, _, bound := service.ExecutionFromContext(ctx); bound {
				return resolver.ResolveConnectionForUse(ctx, id)
			}
		}
		return s.connectionStore.GetConnection(ctx, id)
	}
}

// varSaveFunc returns a workflow.VarSaveFunc that creates or updates a variable
// by key. Returns nil when variable store is not configured.
func (s *Server) varSaveFunc() workflow.VarSaveFunc {
	if s.variableStore == nil {
		return nil
	}
	return func(ctx context.Context, key, value string) error {
		existing, err := s.variableStore.GetVariableByKey(ctx, key)
		if err != nil {
			return fmt.Errorf("lookup variable %q: %w", key, err)
		}
		if existing != nil {
			// Update existing variable.
			existing.Value = value
			_, err = s.variableStore.UpdateVariable(ctx, existing.ID, *existing)
			if err != nil {
				return fmt.Errorf("update variable %q: %w", key, err)
			}
			return nil
		}
		// Create new variable.
		_, err = s.variableStore.CreateVariable(ctx, service.Variable{
			Key:   key,
			Value: value,
		})
		if err != nil {
			return fmt.Errorf("create variable %q: %w", key, err)
		}
		return nil
	}
}

// recordUsageFunc returns a workflow.RecordUsageFunc that records agent token
// usage with cost estimation. It writes to both agent_usage (legacy) and
// cost_events (dashboard-ready). Returns nil when the budget store is not configured.
func (s *Server) recordUsageFunc() workflow.RecordUsageFunc {
	if s.agentBudgetStore == nil && s.costEventStore == nil {
		return nil
	}
	return func(ctx context.Context, event workflow.UsageEvent) error {
		// A cancelled turn may already have consumed tokens. Preserve attribution
		// and workspace scope while allowing a bounded accounting write to finish.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		// Look up model pricing to estimate cost.
		var costCents float64
		var costAvailable bool
		if s.agentBudgetStore != nil {
			pricingList, err := s.modelPricingFor(ctx, pricingWorkspaceID(ctx), event.Provider)
			if err == nil {
				fullModel := event.Model
				if event.Provider != "" && !strings.Contains(event.Model, "/") {
					fullModel = event.Provider + "/" + event.Model
				}
				costCents, costAvailable = estimateUsageCost(pricingList, event.Provider, event.Model, fullModel, event.Usage, callStartedAt(event.LatencyMs))
			}
		}

		// Dollar-denominated for agent_usage (historic), cents for cost_events.
		estimatedCost := costCents / 100

		// cost_events is authoritative for both budget enforcement and dashboards.
		if s.costEventStore != nil {
			status := event.Status
			if status == "" {
				status = "ok"
			}
			if err := s.costEventStore.RecordCostEvent(ctx, service.CostEvent{
				UserID:           event.UserID,
				Source:           event.Source,
				OrganizationID:   event.OrganizationID,
				AgentID:          event.AgentID,
				TaskID:           event.TaskID,
				ProjectID:        event.ProjectID,
				GoalID:           event.GoalID,
				BillingCode:      event.BillingCode,
				RunID:            event.RunID,
				Provider:         event.Provider,
				Model:            event.Model,
				InputTokens:      int64(event.Usage.PromptTokens),
				OutputTokens:     int64(event.Usage.CompletionTokens),
				CacheReadTokens:  int64(event.Usage.CacheReadTokens),
				CacheWriteTokens: int64(event.Usage.CacheWriteTokens),
				CostCents:        costCents,
				CostAvailable:    costAvailable,
				LatencyMs:        event.LatencyMs,
				Status:           status,
				ErrorCode:        event.ErrorCode,
				ErrorMessage:     event.ErrorMessage,
			}); err != nil {
				return fmt.Errorf("record authoritative cost event: %w", err)
			}
		}

		// Keep the legacy agent_usage feed best-effort for compatibility. It no
		// longer drives budget decisions.
		if s.agentBudgetStore != nil {
			if err := s.agentBudgetStore.RecordAgentUsage(ctx, service.AgentUsageRecord{
				AgentID:          event.AgentID,
				TaskID:           event.TaskID,
				WorkflowRunID:    event.RunID,
				Model:            event.Model,
				PromptTokens:     int64(event.Usage.PromptTokens),
				CompletionTokens: int64(event.Usage.CompletionTokens),
				TotalTokens:      int64(event.Usage.TotalTokenCount()),
				EstimatedCost:    estimatedCost,
			}); err != nil {
				slog.Warn("record legacy agent usage failed", "agent_id", event.AgentID, "error", err)
			}
		}

		return nil
	}
}

// checkBudgetFunc returns a workflow.CheckBudgetFunc that checks whether an
// agent has exceeded its spending budget. Returns nil when the budget store
// is not configured.
func (s *Server) checkBudgetFunc() workflow.CheckBudgetFunc {
	if s.agentBudgetStore == nil || s.costEventStore == nil {
		return nil
	}
	return func(ctx context.Context, agentID string) error {
		budget, err := s.agentBudgetStore.GetAgentBudget(ctx, agentID)
		if err != nil {
			return fmt.Errorf("check budget for agent %s: %w", agentID, err)
		}
		if budget == nil {
			// No budget set — unlimited.
			return nil
		}
		if budget.MonthlyLimit <= 0 {
			return nil
		}
		budget, err = s.deriveAgentBudget(ctx, budget, time.Now())
		if err != nil {
			return fmt.Errorf("get current spend for agent %s: %w", agentID, err)
		}
		if budget.CurrentSpend >= budget.MonthlyLimit {
			return fmt.Errorf("agent %s has exceeded budget (%.2f / %.2f USD)", agentID, budget.CurrentSpend, budget.MonthlyLimit)
		}
		return nil
	}
}

// recordObservationFunc returns a workflow.RecordObservationFunc that
// records a trace observation through the async LLM-call recorder.
// Returns nil when the llm-call store is not configured.
func (s *Server) recordObservationFunc() workflow.RecordObservationFunc {
	if s.llmCallStore == nil {
		return nil
	}
	return func(ctx context.Context, obs service.LLMCall) string {
		fullModel := ""
		if obs.Provider != "" || obs.Model != "" {
			fullModel = obs.Provider + "/" + obs.Model
		}
		return s.recordLLMCallAsync(ctx, llmAuditParams{
			source:              obs.Source,
			endpoint:            obs.Endpoint,
			traceID:             obs.TraceID,
			sessionID:           obs.SessionID,
			userField:           obs.UserField,
			obsType:             obs.ObservationType,
			parentObservationID: obs.ParentObservationID,
			name:                obs.Name,
			input:               obs.Input,
			output:              obs.Output,
			level:               obs.Level,
			metadata:            obs.Metadata,
			requestBody:         []byte(obs.RequestBody),
			responseBody:        []byte(obs.ResponseBody),
			requestedModel:      obs.RequestedModel,
			fullModel:           fullModel,
			usage: service.Usage{
				PromptTokens:     int(obs.InputTokens),
				CompletionTokens: int(obs.OutputTokens),
				CacheReadTokens:  int(obs.CacheReadTokens),
				CacheWriteTokens: int(obs.CacheWriteTokens),
				ReasoningTokens:  int(obs.ReasoningTokens),

				RequestInputTokens: int(obs.RequestInputTokens),
			},
			costCents:    obs.CostCents,
			latencyMs:    obs.LatencyMs,
			streamed:     obs.Streamed,
			status:       obs.Status,
			errCode:      obs.ErrorCode,
			errMsg:       obs.ErrorMessage,
			finishReason: obs.FinishReason,
			agentID:      obs.AgentID,
			taskID:       obs.TaskID,
			runID:        obs.RunID,
			orgID:        obs.OrganizationID,
			id:           obs.ID,
			startedAt:    parseObservationTime(obs.StartedAt),
			endedAt:      parseObservationTime(obs.EndedAt),
			trace:        obs.Trace,
		})
	}
}

func parseObservationTime(v string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}
	}
	return t
}

// goalAncestryFunc returns a workflow.GoalAncestryFunc that retrieves the
// full goal chain from a given goal up to the root mission. Returns nil
// when the goal store is not configured.
func (s *Server) goalAncestryFunc() workflow.GoalAncestryFunc {
	if s.goalStore == nil {
		return nil
	}
	return func(ctx context.Context, goalID string) ([]service.Goal, error) {
		return s.goalStore.GetGoalAncestry(ctx, goalID)
	}
}

// versionLookupFunc returns a VersionLookupFunc that resolves a workflow's
// active version graph. Returns nil if the required stores are not configured.
func (s *Server) versionLookupFunc() workflow.VersionLookupFunc {
	if s.workflowStore == nil || s.workflowVersionStore == nil {
		return nil
	}
	return func(ctx context.Context, workflowID string) (*service.WorkflowGraph, error) {
		wf, err := s.workflowStore.GetWorkflow(ctx, workflowID)
		if err != nil {
			return nil, fmt.Errorf("get workflow %s: %w", workflowID, err)
		}
		if wf == nil || wf.ActiveVersion == nil {
			return nil, nil
		}
		ver, err := s.workflowVersionStore.GetWorkflowVersion(ctx, workflowID, *wf.ActiveVersion)
		if err != nil {
			return nil, fmt.Errorf("get workflow version %s v%d: %w", workflowID, *wf.ActiveVersion, err)
		}
		if ver == nil {
			return nil, nil
		}
		return &ver.Graph, nil
	}
}
