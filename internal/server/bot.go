package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"

	"github.com/rakunlabs/at/internal/config"
	"github.com/rakunlabs/at/internal/service"
)

// findOrCreateBotSession looks up an existing chat session by platform identifiers
// scoped to the BotConfig that received the message, or creates a new one if none
// exists. Returns the session ID and the session's actual agent ID (which may
// differ from defaultAgentID if the user switched agents).
//
// botConfigID is the ID of the BotConfig that received this message. Without it,
// two bots talking to the same Telegram/Discord chat would share a single session
// row and conversation history.
func (s *Server) findOrCreateBotSession(ctx context.Context, platform, botConfigID, userID, channelID, defaultAgentID string) (string, string, error) {
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "bots.use", ResourceID: botConfigID}); err != nil {
		return "", "", err
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: defaultAgentID}); err != nil {
		return "", "", err
	}
	if s.chatSessionStore == nil {
		return "", "", fmt.Errorf("chat session store not configured")
	}

	store, ok := s.store.(service.ExecutionChatStorer)
	if !ok {
		return "", "", fmt.Errorf("scoped bot session store unavailable: %w", service.ErrExecutionDenied)
	}
	session, err := store.GetExecutionBotSession(ctx, platform, userID, channelID, botConfigID)
	if err != nil {
		return "", "", fmt.Errorf("lookup platform session: %w", err)
	}
	if session != nil {
		if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "chats.run", ResourceID: session.ID}); err != nil {
			return "", "", err
		}
		// Return the session's current agent — respect /switch choices.
		return session.ID, session.AgentID, nil
	}

	// Create new session with the bot's default agent.
	name := fmt.Sprintf("%s-%s", platform, channelID)
	if channelID == "" {
		name = fmt.Sprintf("%s-%s", platform, userID)
	}

	newSession, err := store.CreateExecutionBotSession(ctx, service.ChatSession{
		AgentID: defaultAgentID,
		Name:    name,
		Config: service.ChatSessionConfig{
			Platform:          platform,
			PlatformUserID:    userID,
			PlatformChannelID: channelID,
			BotConfigID:       botConfigID,
		},
		CreatedBy: platform + "-bot",
		UpdatedBy: platform + "-bot",
	})
	if err != nil {
		return "", "", fmt.Errorf("create platform session: %w", err)
	}

	slog.Info("created bot chat session", "platform", platform, "bot_config_id", botConfigID, "session_id", newSession.ID, "agent_id", defaultAgentID)
	return newSession.ID, defaultAgentID, nil
}

// botForAction admits the persisted workspace resource before consulting the
// process-wide adapter map. Shared HTTP/MCP lifecycle operations must never use
// an arbitrary bot ID as authority to stop or inspect an adapter.
func (s *Server) botForAction(ctx context.Context, id, capability string) (*service.BotConfig, error) {
	if s.botConfigStore == nil {
		return nil, fmt.Errorf("bot config store unavailable")
	}
	bot, err := s.botConfigStore.GetBotConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, service.ErrAccessResourceNotFound
	}
	if actor, ok := service.AccessPrincipalFromContext(ctx); ok {
		if store, ok := s.store.(service.WorkspaceStorer); ok {
			actor, _, err = store.ResolveWorkspaceAccess(ctx, actor.WorkspaceID, actor.UserID, actor.SessionID)
			if err != nil {
				return nil, err
			}
		}
		if !actor.Allows(capability, service.AccessResource{WorkspaceID: bot.WorkspaceID, ID: bot.ID}) {
			return nil, service.ErrAccessDenied
		}
	}
	return bot, nil
}

// collectAgenticResponse runs the agentic loop and returns its terminal text.
// Intermediate content often narrates an upcoming tool call and should not be
// prefixed to the final message sent by bot adapters.
func (s *Server) collectAgenticResponse(ctx context.Context, sessionID, content string) (string, error) {
	var response string

	err := s.RunAgenticLoop(ctx, sessionID, content, func(ev AgenticEvent) {
		response = collectBotResponseEvent(response, ev)
	})
	if err != nil {
		return "", err
	}

	return response, nil
}

func collectBotResponseEvent(response string, ev AgenticEvent) string {
	switch ev.Type {
	case "content":
		if ev.Final {
			return ev.Content
		}
	case "error":
		return "[Error: " + ev.Error + "]"
	}

	return response
}

// startBotsFromDB loads enabled bot configs from the database and starts them.
func (s *Server) startBotsFromDB(ctx context.Context) {
	if s.botConfigStore == nil {
		return
	}
	enabled, err := s.isFeatureEnabled(ctx, service.FeatureBots)
	if err != nil {
		slog.Error("failed to check bots feature before starting bots", "error", err)
	} else if !enabled {
		slog.Info("bots not started because the bots feature is disabled")
		return
	}

	services, ok := s.store.(service.ExecutionServiceLister)
	if !ok {
		slog.Warn("bot service binding catalog unavailable")
		return
	}
	bindings, err := services.ListExecutionServiceBindings(ctx, "bot")
	if err != nil {
		slog.Warn("bot service enumeration requires boot maintenance authority", "error", err)
		return
	}
	for _, binding := range bindings {
		bound, err := s.ResumeRuntimeSubject(ctx, "bot", binding.SubjectID, nil)
		if err != nil {
			slog.Warn("bot execution identity unavailable at startup", "bot_id", binding.SubjectID, "error", err)
			continue
		}
		bot, err := s.botConfigStore.GetBotConfig(bound, binding.SubjectID)
		if err != nil || bot == nil {
			continue
		}
		if !bot.Enabled || bot.Token == "" {
			continue
		}
		s.startBotWithRetry(ctx, bound, bot)
	}
}

// errBotConnect marks a failure to reach the platform (Telegram, Discord)
// while starting a bot, as opposed to a refused token or a missing binding.
var errBotConnect = errors.New("platform unreachable")

// telegramAPIEndpoint is the Bot API address (tests point it at a stub).
var telegramAPIEndpoint = tgbotapi.APIEndpoint

// botConnectError wraps a platform connection error so startup can tell a
// transient outage from a credential the platform refused. Telegram reports
// a bad token as 401 and a deleted bot as 404; those are not retried.
func botConnectError(err error) error {
	// The Telegram client returns *Error; accept the value form as well.
	code := 0
	var ptr *tgbotapi.Error
	var val tgbotapi.Error
	switch {
	case errors.As(err, &ptr) && ptr != nil:
		code = ptr.Code
	case errors.As(err, &val):
		code = val.Code
	}
	if code == 401 || code == 404 {
		return err
	}
	return fmt.Errorf("%w: %w", errBotConnect, err)
}

// botStartRetries are the waits before each new attempt to start a bot the
// platform could not be reached for at startup (about 10 minutes in all). A
// brief outage (a 502 from Telegram during a deploy) used to leave the bot
// stopped until someone pressed Start.
var botStartRetries = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 3 * time.Minute, 3 * time.Minute}

// startBotWithRetry starts a bot at startup. A platform outage is retried in
// the background; other failures (no Run as account, refused token) are
// logged once, as before. A retry stops when the server shuts down, the bot
// was started some other way, or it was disabled meanwhile.
func (s *Server) startBotWithRetry(ctx, bound context.Context, bot *service.BotConfig) {
	err := s.startBotFromConfig(bound, bot)
	if err == nil {
		return
	}
	if !errors.Is(err, errBotConnect) {
		slog.Error("failed to start bot", "bot_id", bot.ID, "error", err)
		return
	}
	slog.Warn("bot start failed, retrying", "bot_id", bot.ID, "error", err)
	go func() {
		for i, wait := range botStartRetries {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if s.isBotRunning(bot.ID) {
				return
			}
			current, err := s.botConfigStore.GetBotConfig(bound, bot.ID)
			if err != nil || current == nil || !current.Enabled || current.Token == "" {
				return
			}
			err = s.startBotFromConfig(bound, current)
			if err == nil {
				slog.Info("bot started after retry", "bot_id", bot.ID, "attempt", i+2)
				return
			}
			if !errors.Is(err, errBotConnect) {
				slog.Error("failed to start bot", "bot_id", bot.ID, "error", err)
				return
			}
			if i == len(botStartRetries)-1 {
				slog.Error("failed to start bot; press Start on the Bots page once the platform is reachable", "bot_id", bot.ID, "attempts", i+2, "error", err)
				return
			}
			slog.Warn("bot start failed, retrying", "bot_id", bot.ID, "attempt", i+2, "error", err)
		}
	}()
}

// runningBot tracks a running bot instance with its cancel function.
type runningBot struct {
	cancel    context.CancelFunc
	platform  string
	startedAt string
	runID     string
	// telegram is the live API client, set once the adapter connects; used
	// to deliver workflow chat_reply messages to the session's chat.
	telegram atomic.Pointer[tgbotapi.BotAPI]
}

// stopBot stops a running bot by cancelling its context.
func (s *Server) stopBot(botID string) bool {
	if v, ok := s.runningBots.LoadAndDelete(botID); ok {
		rb := v.(*runningBot)
		rb.cancel()
		slog.Info("bot stopped", "id", botID, "platform", rb.platform)
		return true
	}
	return false
}

func (s *Server) stopAllBots() {
	s.runningBots.Range(func(key, _ any) bool {
		if id, ok := key.(string); ok {
			s.stopBot(id)
		}
		return true
	})
}

// isBotRunning checks if a bot is currently running.
func (s *Server) isBotRunning(botID string) bool {
	_, ok := s.runningBots.Load(botID)
	return ok
}

// getBotRunningInfo returns running info for a bot, or nil if not running.
func (s *Server) getBotRunningInfo(botID string) *runningBot {
	if v, ok := s.runningBots.Load(botID); ok {
		return v.(*runningBot)
	}
	return nil
}

// startBotFromConfig starts a single bot based on its DB configuration.
func (s *Server) startBotFromConfig(ctx context.Context, bot *service.BotConfig) error {
	// Stop any existing instance first.
	bound, err := s.ResumeRuntimeSubject(ctx, "bot", bot.ID, nil)
	if err == nil {
		err = service.CheckExecution(bound, service.ExecutionAction{Kind: "resource", Name: "bots.use", ResourceID: bot.ID})
	}
	if err != nil {
		slog.Warn("bot execution binding unavailable", "bot_id", bot.ID, "error", err)
		return fmt.Errorf("bot cannot run: choose a Run as account on the Bots page, or check that the account is still an active workspace member: %w", err)
	}
	ctx = bound
	if store, ok := s.botConfigStore.(service.ExecutionBotConfigStorer); ok {
		bot, err = store.GetExecutionBotConfig(ctx, bot.ID)
		if err != nil {
			return fmt.Errorf("load bot credentials: %w", err)
		}
		if bot == nil {
			return fmt.Errorf("bot no longer exists")
		}
	}
	if bot.Token == "" || bot.Token == "***" {
		return fmt.Errorf("bot token is unavailable")
	}
	s.stopBot(bot.ID)

	// Create per-bot cancellable context.
	botCtx, cancel := context.WithCancel(ctx)

	provenance, _, _ := service.ExecutionFromContext(botCtx)
	rb := &runningBot{
		cancel:    cancel,
		platform:  bot.Platform,
		startedAt: time.Now().UTC().Format(time.RFC3339),
		runID:     provenance.RunID,
	}
	s.runningBots.Store(bot.ID, rb)
	switch bot.Platform {
	case "discord":
		err = s.startDiscordBot(botCtx, bot.ID, &config.DiscordBotConfig{
			Token:           bot.Token,
			DefaultAgentID:  bot.DefaultAgentID,
			ChannelAgents:   bot.ChannelAgents,
			AllowedAgentIDs: bot.AllowedAgentIDs,
			AccessMode:      bot.AccessMode,
			PendingApproval: bot.PendingApproval,
			AllowedUsers:    bot.AllowedUsers,
		})
	case "telegram":
		err = s.startTelegramBot(botCtx, bot.ID, &config.TelegramBotConfig{
			Token:           bot.Token,
			DefaultAgentID:  bot.DefaultAgentID,
			ChatAgents:      bot.ChannelAgents,
			AllowedAgentIDs: bot.AllowedAgentIDs,
			AccessMode:      bot.AccessMode,
			PendingApproval: bot.PendingApproval,
			AllowedUsers:    bot.AllowedUsers,
		})
	default:
		err = fmt.Errorf("unknown bot platform %q", bot.Platform)
	}
	if err != nil {
		cancel()
		s.runningBots.CompareAndDelete(bot.ID, rb)
		return err
	}
	go func() {
		<-botCtx.Done()
		s.runningBots.CompareAndDelete(bot.ID, rb)
	}()
	return nil
}

// listAllowedAgents returns the agents a user may switch to.
// It resolves agent names from the store for display purposes.
// The returned slice contains (id, name) pairs.
func (s *Server) listAllowedAgents(ctx context.Context, botID string, allowedAgentIDs []string) []service.Agent {
	// For DB bots, fetch current config for dynamic updates.
	if botID != "" && s.botConfigStore != nil {
		dbCfg, err := s.botConfigStore.GetBotConfig(ctx, botID)
		if err == nil && dbCfg != nil {
			allowedAgentIDs = dbCfg.AllowedAgentIDs
		}
	}

	if len(allowedAgentIDs) == 0 || s.agentStore == nil {
		return nil
	}

	var agents []service.Agent
	for _, id := range allowedAgentIDs {
		if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: id}) != nil {
			continue
		}
		agent, err := s.agentStore.GetAgent(ctx, id)
		if err != nil || agent == nil {
			continue
		}
		agents = append(agents, *agent)
	}

	return agents
}

// switchBotAgent switches the session to a different agent and clears conversation history.
// It returns the agent name on success, or an error message on failure.
func (s *Server) switchBotAgent(ctx context.Context, botID, sessionID, targetAgent string, allowedAgentIDs []string) (string, error) {
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "chats.run", ResourceID: sessionID}); err != nil {
		return "", err
	}
	// For DB bots, fetch current config for dynamic updates.
	if botID != "" && s.botConfigStore != nil {
		dbCfg, err := s.botConfigStore.GetBotConfig(ctx, botID)
		if err == nil && dbCfg != nil {
			allowedAgentIDs = dbCfg.AllowedAgentIDs
		}
	}

	if len(allowedAgentIDs) == 0 {
		return "", fmt.Errorf("agent switching is not enabled for this bot")
	}

	// Find the agent by name or ID.
	if s.agentStore == nil {
		return "", fmt.Errorf("agent store not configured")
	}

	var matchedAgent *service.Agent
	for _, id := range allowedAgentIDs {
		if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: id}) != nil {
			continue
		}
		agent, err := s.agentStore.GetAgent(ctx, id)
		if err != nil || agent == nil {
			continue
		}
		if strings.EqualFold(agent.Name, targetAgent) || agent.ID == targetAgent {
			matchedAgent = agent
			break
		}
	}

	if matchedAgent == nil {
		return "", fmt.Errorf("agent %q not found in the allowed list", targetAgent)
	}

	// Load session and update agent ID.
	session, err := s.chatSessionStore.GetChatSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("load session: %w", err)
	}
	if session == nil {
		return "", fmt.Errorf("session not found")
	}

	session.AgentID = matchedAgent.ID
	if _, err := s.chatSessionStore.UpdateChatSession(ctx, sessionID, *session); err != nil {
		return "", fmt.Errorf("update session: %w", err)
	}

	// Clear conversation history.
	if err := s.chatSessionStore.DeleteChatMessages(ctx, sessionID); err != nil {
		slog.Warn("failed to clear messages on agent switch", "session_id", sessionID, "error", err)
	}

	return matchedAgent.Name, nil
}

// restartBotAfterIdentityChange starts a bot again from its stored config
// under a freshly resolved identity. The message that hit the stale identity
// is dropped; the next one is handled by the restarted adapter.
func (s *Server) restartBotAfterIdentityChange(botID string) {
	if s.botConfigStore == nil || s.ctx == nil || s.ctx.Err() != nil {
		return
	}
	bound, err := s.ResumeRuntimeSubject(s.ctx, "bot", botID, nil)
	if err != nil {
		slog.Warn("bot stopped: execution identity no longer valid", "bot_id", botID, "error", err)
		return
	}
	bot, err := s.botConfigStore.GetBotConfig(bound, botID)
	if err != nil || bot == nil || !bot.Enabled || bot.Token == "" {
		return
	}
	if err := s.startBotFromConfig(s.ctx, bot); err != nil {
		slog.Warn("bot restart after identity change failed", "bot_id", botID, "error", err)
		return
	}
	slog.Info("bot restarted with current permissions", "bot_id", botID)
}

// checkBotAccess checks if a user is allowed to use the bot.
// Returns: allowed bool, wasPending bool (true if pending_approval is on and user was added to pending).
func (s *Server) checkBotAccess(ctx context.Context, botID, userID, accessMode string, allowedUsers []string) (bool, bool) {
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "bots.use", ResourceID: botID}); err != nil {
		slog.Warn("bot message denied by execution identity", "bot_id", botID, "error", err)
		if p, _, ok := service.ExecutionFromContext(ctx); ok {
			if rb := s.getBotRunningInfo(botID); rb != nil && rb.runID == p.RunID && s.runningBots.CompareAndDelete(botID, rb) {
				rb.cancel()
				// The adapter's identity is pinned to the policy and membership
				// it started with. When those changed, a fresh start picks up
				// the current ones; a revoked binding or removed member fails
				// to start and the bot stays stopped.
				go s.restartBotAfterIdentityChange(botID)
			}
		}
		return false, false
	}
	// For DB bots, fetch current config for dynamic updates.
	if botID != "" {
		if s.botConfigStore == nil {
			return false, false
		}
		dbCfg, err := s.botConfigStore.GetBotConfig(ctx, botID)
		if err == nil && dbCfg != nil {
			accessMode = dbCfg.AccessMode
			pendingApproval := dbCfg.PendingApproval
			allowedUsers = dbCfg.AllowedUsers

			if accessMode == "allowlist" || accessMode == "pending" {
				if slices.Contains(allowedUsers, userID) {
					return true, false
				}
				if pendingApproval || accessMode == "pending" {
					// Add to pending if not already there.
					if !slices.Contains(dbCfg.PendingUsers, userID) {
						dbCfg.PendingUsers = append(dbCfg.PendingUsers, userID)
						if _, err := s.botConfigStore.UpdateBotConfig(ctx, botID, *dbCfg); err != nil {
							slog.Error("failed to update pending users", "bot_id", botID, "error", err)
						}
					}
					return false, true
				}
				return false, false
			}
			return true, false
		}
		return false, false
	}

	// Static config (YAML) or fallback.
	if accessMode == "allowlist" || accessMode == "pending" {
		return slices.Contains(allowedUsers, userID), false
	}
	return true, false // open mode
}

// TaskDoneCallback is called when a bot-created task finishes (success or failure).
type TaskDoneCallback func(identifier, status, result string)

func (s *Server) botTaskDoneCallback(taskID, identifier string, callbacks []TaskDoneCallback) delegationRunDoneFunc {
	if len(callbacks) == 0 {
		return nil
	}
	return func(ctx context.Context, runErr error) {
		if runErr != nil {
			result := fmt.Sprintf("delegation failed: %v", runErr)
			for _, cb := range callbacks {
				cb(identifier, "failed", result)
			}
			return
		}

		if s.taskStore != nil {
			if updated, err := s.taskStore.GetTask(ctx, taskID); err == nil && updated != nil {
				for _, cb := range callbacks {
					cb(identifier, updated.Status, updated.Result)
				}
				return
			}
		}
		for _, cb := range callbacks {
			cb(identifier, "done", "")
		}
	}
}

// BotTaskOptions are optional knobs for createBotTask. A zero value is fine —
// every field is optional and falls back to the same behaviour as before.
type BotTaskOptions struct {
	// MaxIterations overrides the agent's max_iterations for this task only.
	// 0 = use the agent's default.
	MaxIterations int
	// Title overrides the derived task title. When empty, the title is
	// derived from the topic (first line, capped at 100 chars).
	Title string
}

// deriveBotTaskTitle turns a free-form bot message into a short single-line
// task title: first line only, capped at 100 chars.
func deriveBotTaskTitle(topic string) string {
	title := strings.TrimSpace(topic)
	if idx := strings.IndexAny(title, "\n\r"); idx > 0 {
		title = strings.TrimSpace(title[:idx])
	}
	if len(title) > 100 {
		title = title[:100] + "..."
	}
	return title
}

// createBotTaskWithOptions is like createBotTask but lets callers pass per-task
// overrides such as max_iterations. Kept as a separate function so existing
// call sites (other bots, slash commands, etc.) don't need to change.
func (s *Server) createBotTaskWithOptions(ctx context.Context, agentID, topic string, opts BotTaskOptions, onDone ...TaskDoneCallback) (string, string, error) {
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: agentID}); err != nil {
		return "", "", err
	}
	if s.orgAgentStore == nil || s.organizationStore == nil || s.taskStore == nil {
		return "", "", fmt.Errorf("task/org stores not configured")
	}

	// Find which org this agent belongs to — check memberships first, then head agent.
	var org *service.Organization

	// Check org memberships
	orgMemberships, err := s.orgAgentStore.ListAgentOrganizations(ctx, agentID)
	if err == nil && len(orgMemberships) > 0 {
		org, _ = s.organizationStore.GetOrganization(ctx, orgMemberships[0].OrganizationID)
	}

	// If not found via membership, search all orgs for this agent as head
	if org == nil {
		allOrgs, err := s.organizationStore.ListOrganizations(ctx, nil)
		if err == nil {
			for _, o := range allOrgs.Data {
				if o.HeadAgentID == agentID {
					org = &o
					break
				}
			}
		}
	}

	if org == nil {
		return "", "", fmt.Errorf("agent is not a member or head of any organization; add the agent to an organization first")
	}

	// The head agent of the org handles task delegation
	if org.HeadAgentID == "" {
		return "", "", fmt.Errorf("organization has no head agent configured")
	}

	// Generate identifier
	counter, err := s.organizationStore.IncrementIssueCounter(ctx, org.ID)
	if err != nil {
		return "", "", fmt.Errorf("generate identifier: %w", err)
	}

	prefix := org.IssuePrefix
	if prefix == "" {
		prefix = org.ID
		if len(prefix) > 4 {
			prefix = prefix[:4]
		}
	}
	identifier := fmt.Sprintf("%s-%d", prefix, counter)

	// Title/description split: the user's full message is preserved in the
	// task description (visible in the UI and used to seed the task's
	// Activity chat), while the title stays a short single line.
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = deriveBotTaskTitle(topic)
	}
	description := ""
	if strings.TrimSpace(topic) != title {
		description = topic
	}

	// Create task
	task := service.Task{
		OrganizationID:  org.ID,
		AssignedAgentID: org.HeadAgentID,
		Title:           title,
		Description:     description,
		Status:          service.TaskStatusTodo,
		Identifier:      identifier,
		RequestDepth:    0,
		MaxIterations:   opts.MaxIterations,
		CreatedBy:       "telegram-bot",
	}

	record, err := s.createRuntimeTask(ctx, task)
	if err != nil {
		return "", "", fmt.Errorf("create task: %w", err)
	}

	completion := s.botTaskDoneCallback(record.ID, identifier, onDone)
	if err := s.startDelegationRun(context.WithoutCancel(ctx), org, record, org.HeadAgentID, 0, completion); err != nil {
		return "", "", fmt.Errorf("start delegation: %w", err)
	}

	return record.ID, identifier, nil
}

// createBotSubtask creates a subtask under a parent task and runs it in background.
func (s *Server) createBotSubtask(ctx context.Context, parentTask *service.Task, title, description string, onDone ...TaskDoneCallback) (string, string, error) {
	if parentTask == nil {
		return "", "", service.ErrExecutionDenied
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "tasks.run", ResourceID: parentTask.ID}); err != nil {
		return "", "", err
	}
	if s.taskStore == nil || s.organizationStore == nil {
		return "", "", fmt.Errorf("stores not configured")
	}

	org, err := s.organizationStore.GetOrganization(ctx, parentTask.OrganizationID)
	if err != nil || org == nil {
		return "", "", fmt.Errorf("organization not found")
	}

	if org.HeadAgentID == "" {
		return "", "", fmt.Errorf("organization has no head agent")
	}

	// Generate identifier
	counter, err := s.organizationStore.IncrementIssueCounter(ctx, parentTask.OrganizationID)
	if err != nil {
		return "", "", fmt.Errorf("generate identifier: %w", err)
	}

	prefix := org.IssuePrefix
	if prefix == "" {
		prefix = parentTask.OrganizationID
		if len(prefix) > 4 {
			prefix = prefix[:4]
		}
	}
	identifier := fmt.Sprintf("%s-%d", prefix, counter)

	task := service.Task{
		OrganizationID:  parentTask.OrganizationID,
		ParentID:        parentTask.ID,
		AssignedAgentID: org.HeadAgentID,
		Title:           title,
		Description:     description,
		Status:          service.TaskStatusTodo,
		Identifier:      identifier,
		RequestDepth:    0,
		CreatedBy:       "telegram-bot",
	}

	record, err := s.createRuntimeTask(ctx, task)
	if err != nil {
		return "", "", fmt.Errorf("create subtask: %w", err)
	}

	completion := s.botTaskDoneCallback(record.ID, identifier, onDone)
	if err := s.startDelegationRun(context.WithoutCancel(ctx), org, record, org.HeadAgentID, 0, completion); err != nil {
		return "", "", fmt.Errorf("start delegation: %w", err)
	}

	return record.ID, identifier, nil
}

// resumeBotTask re-runs org delegation on an existing task — typically one
// that hit the iteration limit and was marked TaskStatusBlocked with a
// `[CONVERSATION_STATE]` system comment. The conversation state is restored
// automatically inside runOrgDelegation (see internal/server/org-delegation.go
// where it scans comments for the conversationStatePrefix and replays them).
//
// The optional onDone callbacks are invoked when the resumed run finishes, so
// the bot can notify the user the same way it does for /new.
//
// Status is reset to TaskStatusOpen before the goroutine starts so any UI /
// status query sees that the task is back in motion.
func (s *Server) resumeBotTask(ctx context.Context, task *service.Task, onDone ...TaskDoneCallback) error {
	if task == nil {
		return service.ErrExecutionDenied
	}
	if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "tasks.run", ResourceID: task.ID}); err != nil {
		return err
	}
	if s.taskStore == nil || s.organizationStore == nil {
		return fmt.Errorf("stores not configured")
	}
	if task == nil {
		return fmt.Errorf("task is nil")
	}
	if task.OrganizationID == "" {
		return fmt.Errorf("task %s has no organization", task.Identifier)
	}

	org, err := s.organizationStore.GetOrganization(ctx, task.OrganizationID)
	if err != nil {
		return fmt.Errorf("get organization: %w", err)
	}
	if org == nil || org.HeadAgentID == "" {
		return fmt.Errorf("organization or head agent missing")
	}

	reservation, err := s.reserveDelegationRun(context.WithoutCancel(ctx), task.ID, org.HeadAgentID, org.ID)
	if err != nil {
		return fmt.Errorf("reserve delegation: %w", err)
	}

	// Reset to open so the resumed run is reflected in status views and the
	// next blocking iteration can write a fresh [CONVERSATION_STATE] comment.
	if err := s.taskStore.UpdateTaskStatus(ctx, task.ID, service.TaskStatusTodo, ""); err != nil {
		reservation.cleanup()
		return fmt.Errorf("reset task status: %w", err)
	}

	runTask := *task
	runTask.Status = service.TaskStatusTodo
	runTask.Result = ""
	completion := s.botTaskDoneCallback(task.ID, task.Identifier, onDone)
	s.startReservedDelegationRun(reservation, org, &runTask, org.HeadAgentID, runTask.RequestDepth, completion)

	return nil
}

// agentOrgIDs returns all organization IDs this agent belongs to (via membership or as head agent).
func (s *Server) agentOrgIDs(ctx context.Context, agentID string) []string {
	if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "agents.run", ResourceID: agentID}) != nil {
		return nil
	}
	orgIDs := make(map[string]bool)

	if s.orgAgentStore != nil {
		memberships, _ := s.orgAgentStore.ListAgentOrganizations(ctx, agentID)
		for _, m := range memberships {
			orgIDs[m.OrganizationID] = true
		}
	}

	if s.organizationStore != nil {
		q, err := runtimeWorkspaceQuery(ctx)
		if err != nil {
			return nil
		}
		q.SetLimit(100)
		allOrgs, _ := s.organizationStore.ListOrganizations(ctx, q)
		if allOrgs != nil {
			for _, o := range allOrgs.Data {
				if o.HeadAgentID == agentID {
					orgIDs[o.ID] = true
				}
			}
		}
	}

	result := make([]string, 0, len(orgIDs))
	for id := range orgIDs {
		if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "organizations.run", ResourceID: id}) != nil {
			continue
		}
		result = append(result, id)
	}
	return result
}

// findTaskByIdentifier finds a task by its human-readable identifier (e.g., YTS-1).
func (s *Server) findTaskByIdentifier(ctx context.Context, agentID, identifier string) (*service.Task, error) {
	if s.taskStore == nil {
		return nil, fmt.Errorf("task store not configured")
	}

	identifier = strings.TrimSpace(identifier)

	q, err := runtimeWorkspaceQuery(ctx)
	if err != nil {
		return nil, err
	}
	result, err := s.taskStore.ListTasks(ctx, q)
	if err != nil {
		return nil, err
	}

	for i := range result.Data {
		t := &result.Data[i]
		if strings.EqualFold(t.Identifier, identifier) || t.ID == identifier {
			if err := service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "tasks.run", ResourceID: t.ID}); err != nil {
				return nil, err
			}
			return t, nil
		}
	}

	return nil, nil
}

// listBotTasks returns recent tasks (up to 10) for the agent's org, newest first.
func (s *Server) listBotTasks(ctx context.Context, agentID string) ([]service.Task, error) {
	if s.taskStore == nil {
		return nil, fmt.Errorf("task store not configured")
	}

	orgIDs := s.agentOrgIDs(ctx, agentID)
	if len(orgIDs) == 0 {
		return nil, fmt.Errorf("agent is not a member of any organization")
	}

	orgIDSet := make(map[string]bool, len(orgIDs))
	for _, id := range orgIDs {
		orgIDSet[id] = true
	}

	// Simple approach: get all tasks, filter + sort in Go
	q, err := runtimeWorkspaceQuery(ctx)
	if err != nil {
		return nil, err
	}
	result, err := s.taskStore.ListTasks(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	if result == nil {
		return nil, nil
	}

	var tasks []service.Task
	for i := range result.Data {
		t := result.Data[i]
		if service.CheckExecution(ctx, service.ExecutionAction{Kind: "resource", Name: "tasks.run", ResourceID: t.ID}) != nil {
			continue
		}
		if t.ParentID != "" {
			continue // skip subtasks
		}
		if !orgIDSet[t.OrganizationID] {
			continue // skip other orgs
		}
		tasks = append(tasks, t)
	}

	// Sort by updated_at descending
	sort.Slice(tasks, func(i, j int) bool {
		return tasks[i].UpdatedAt > tasks[j].UpdatedAt
	})

	if len(tasks) > 10 {
		tasks = tasks[:10]
	}

	return tasks, nil
}

// findLatestTask returns the most recently updated task for the agent's org.
func (s *Server) findLatestTask(ctx context.Context, agentID string) (*service.Task, error) {
	tasks, err := s.listBotTasks(ctx, agentID)
	if err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return nil, nil
	}
	return &tasks[0], nil
}
