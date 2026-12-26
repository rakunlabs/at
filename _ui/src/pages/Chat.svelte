<script lang="ts">
  import ToolActivity from '@/lib/components/ToolActivity.svelte';
  import ChannelNotifications from '@/lib/components/channels/ChannelNotifications.svelte';
  import SubagentView from '@/lib/components/playground/SubagentView.svelte';
  import { claimChatSubagentReports, getChatSubagent, linkChatSubagents, listChatSubagentAgents, listChatSubagents, markChatSubagentsReported, startChatSubagent, stopChatSubagent, type ChatSubagentAgent, type ChatSubagentRun } from '@/lib/api/chat-subagents';
  import { GENERAL_SUBAGENT, SUBAGENT_TOOL, SUBAGENT_TOOL_PLACEHOLDER, backgroundReport, backgroundStartedResult, foregroundResult, orderSubagents, parseBackgroundReport, subagentElapsed, subagentIdFrom, subagentSpend, subagentStatusLabel, subagentTerminal, subagentTitle, subagentToolDefinition, type SubagentSpend } from '@/lib/helper/chat-subagents';
  import BindingApproval from '@/lib/components/BindingApproval.svelte';
  import { bindingRequestFromResult } from '@/lib/helper/binding-approval';
  import { toolResultsByMessage } from '@/lib/helper/tool-activity';
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import { getInfo } from '@/lib/api/gateway';
  import { ReadAloudPlayer, REALTIME_VOICES, browserSpeechSynthesisAvailable, effectiveSource, loadReadAloudPreference, saveReadAloudPreference, speakableText, speechSourceOptions, type ReadAloudState, type SpeechProviderInfo } from '@/lib/helper/read-aloud';
  import {
    type ContentPart,
    type ChatMessage,
    type ToolCall,
    type ToolDefinition,
    type ChatUsage,
    type StreamCallbacks,
    getTextContent,
    assistantOutgoingContent,
    mergeDeltaContent,
    streamChatCompletion,
  } from '@/lib/helper/chat';
  import { modelReasoningEfforts } from '@/lib/helper/reasoning';
  import { attachableFile } from '@/lib/helper/image-resize';
  import { createCacheWarmer, WARM_PROMPT } from '@/lib/helper/cache-warmer';
  import { acceptAttribute, attachmentModality, attachmentPart, attachmentRefusal, contentModalities, type InputModality, type PendingAttachment } from '@/lib/helper/attachments';
  import { listBuiltinTools, callBuiltinTool, listClientToolCalls, answerClientToolCall, runSkill, waitSkillRun, type BuiltinToolDef, type CodeModeSelection, type SkillRunStatus, type SkillRunArtifact } from '@/lib/api/mcp';
  import BuiltinToolPicker from '@/lib/components/BuiltinToolPicker.svelte';
  import { builtinDisabledBy } from '@/lib/helper/builtin-tools';
  import { CHAT_DEFAULT_MAX_ITERATIONS, CHAT_MAX_ITERATIONS_CEILING, effectiveMaxIterations, maxIterationsFromInput, maxIterationsInput, isChatTodoTool, initialWorkbenchSetup, newWorkbenchSetup, normalizeWorkbenchSetup, ownedDeveloperSpaces, workbenchSetupsEqual, type WorkbenchSetup } from '@/lib/helper/chat-tool-selections';
  import { createDebouncedSave } from '@/lib/helper/debounced-save';
  import { createChatTurnLifecycle, runChatIterations, type ChatTurn } from '@/lib/helper/chat-turn';
  import { GOAL_DEFAULT_STEPS, GOAL_IDLE_MAX, GOAL_REMINDER, GOAL_RESUME, GOAL_TEXT_MAX, GOAL_TOOL, GOAL_TOOL_DEFINITION, applyGoalUpdate, goalSystemPrompt, isGoalReminder, parseGoal, type ChatGoal } from '@/lib/helper/chat-goal';
  import { COMPACTION_NUDGE, COMPACT_KEEP, checkpointMessage, checkpointParts, compactionCeiling, compactionPrompt, compactionTranscript, isCheckpoint, isStructuredSummary, recentTail, summaryRoom, type CompactionMessage } from '@/lib/helper/chat-compaction';
  import { contextEstimate, continueAfterCompaction, shouldCompact } from '@/lib/helper/chat-context';
  import { guardLeaving } from '@/lib/helper/leave-guard';
  import { parallelToolsPrompt, runToolBatches } from '@/lib/helper/chat-tool-batch';
  import { chatExportName, chatJSON, chatMarkdown, downloadText } from '@/lib/helper/chat-export';
  import { ESC_CONFIRM_MS, INTERRUPTED_TOOL_RESULT, escapeConfirms, isEmptyAssistant, queuedMessage, queuedPreview, takeQueued, unansweredToolCalls, userMessageContent, type QueuedChatMessage } from '@/lib/helper/chat-queue';
  import { CODE_EXECUTE_TOOL, MCP_FEATURE_TOOLS, codeModeClientId, codeModeSelection, dispatchChatTool, hasClientTools, mcpCodeModePrompt, mcpSetToolNames, serveClientToolCalls } from '@/lib/helper/chat-tools';
  import { CHAT_AGENTS_PROMPT, EMPTY_ACTIVITY, callChatAgentTool, chatAgentToolDefinitions, claimChatInbox, getChatActivity, listChatQueue, markChatSeen, queueChatMessage, unqueueChatMessage, type ChatActivity, type ChatQueuedMessage } from '@/lib/api/chat-agents';
  import { estimateTokens, estimateToolTokens, formatTokens } from '@/lib/helper/tool-tokens';
  import { PastedText } from '@/lib/helper/paste-collapse';
  import { TRANSCRIPT_BATCH_BYTES, createTranscriptWriter, fitTranscriptData } from '@/lib/helper/chat-persistence';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import { routeAllowed } from '@/lib/helper/navigation';
  import { routeFeatureEnabled } from '@/lib/helper/feature-routes';
  import McpRuntimes from '@/lib/components/McpRuntimes.svelte';
  import { workspaceTransport } from '@/lib/api/transport';
  import { listSkills, type Skill } from '@/lib/api/skills';
  import { listMCPSets, listMCPSetTools, callMCPSetTool, getMCPSetPrompt, type MCPSet, type MCPSetToolsResult } from '@/lib/api/mcp-sets';
  import {
    listLocalMCPServers,
    listWorkspaceLocalMCPServers,
    isWorkspaceLocalMCP,
    revealLocalMCPHeaders,
    reportLocalToolObservation,
    listLocalMCPOAuth,
    saveLocalMCPOAuth,
    deleteLocalMCPOAuth,
    revealLocalMCPOAuth,
    type LocalMCPServer,
    type LocalMCPOAuthStatus,
  } from '@/lib/api/local-mcp';
  import { credentialFresh, refreshCredential, sameResource, signInLocalMCP, type LocalMCPOAuthCredential } from '@/lib/helper/local-mcp-oauth';
  import {
    approvalFor,
    approveLocalMCP,
    clipLocalToolResult,
    localToolResultText,
    planLocalMCPToolNames,
    scriptToolResultProblem,
    revokeLocalMCP,
    toolsAddedSinceApproval,
  } from '@/lib/helper/local-mcp';
  import { LocalMCPClient, type LocalMCPTool } from '@/lib/helper/local-mcp-client';
  import LocalProviderEditor from '@/lib/components/playground/LocalProviderEditor.svelte';
  import {
    listLocalChatProviders,
    saveLocalChatProviders,
    revealLocalChatProvider,
    reportLocalGeneration,
    type LocalChatProvider,
    type LocalChatProviderSecrets,
  } from '@/lib/api/local-providers';
  import {
    describeLocalProviderError,
    disableLocalProvider,
    enableLocalProvider,
    isLocalModelRef,
    localModelRef,
    localProviderEnabled,
    localProviderEndpoint,
    localProviderHeaders,
    parseLocalModelRef,
    parseModelList,
    LOCAL_PROVIDER_CORS_HINT,
  } from '@/lib/helper/local-providers';
  import {
    CAPABILITY_TOOLS,
    ExtensionBridge,
    approveExtension,
    extensionApprovalFor,
    revokeExtension,
    type ExtensionDescriptor,
    type ExtensionTool,
  } from '@/lib/helper/extension-bridge';
  import { FEATURE_CHAT_BACKGROUND_RUNS, FEATURE_CHAT_EXTENSIONS, FEATURE_CHAT_LOCAL_MCP, FEATURE_CHAT_LOCAL_PROVIDERS, FEATURE_CHAT_SHARING } from '@/lib/api/features';
  import { ChatRunError, followChatRun, getChatRun, stopChatRun, type ChatRunEvent } from '@/lib/api/chat-runs';
  import { chatTabId, claimChatPresence, getChatPresence, PRESENCE_IDLE_MS, PRESENCE_RENEW_MS, PRESENCE_WATCH_MS, PresenceConflict, presenceDraft, releaseChatPresence, releaseChatPresenceOnUnload, watchTransition, type PresenceHolder } from '@/lib/api/chat-presence';
  import { DEVELOPER_SHELL_TOOLS, backgroundBlocker, backgroundOmissions, isBackgroundConfig, pendingStoredApprovals, pendingStoredQuestion, questionAnswerResult, QUESTION_TOOL, type StoredApproval } from '@/lib/helper/chat-background';
  import {
    type PlaygroundConversation,
    type PlaygroundConversationInput,
    type PlaygroundMessage,
    type PlaygroundMessageInput,
    type PlaygroundRole,
    type ChatPreset,
    PLAYGROUND_MESSAGE_BATCH_MAX,
    appendPlaygroundMessages,
    createPlaygroundConversation,
    deletePlaygroundConversation,
    forkPlaygroundConversation,
    getPlaygroundConversation,
    listPlaygroundConversations,
    listPlaygroundMessages,
    patchPlaygroundConversation,
    persistPlaygroundImages,
    playgroundErrorMessage,
    playgroundRoute,
    playgroundHref,
    playgroundTitleFrom,
    truncatePlaygroundMessages,
    listPlaygroundBranches,
    activatePlaygroundBranch,
    type PlaygroundBranch,
    getPlaygroundDefaults,
    savePlaygroundDefaults,
    getChatStartPreset,
    saveChatStartPreset,
    type ChatStartPreset,
    listChatPresets,
    saveChatPresets,
    listWorkspaceChatPresets,
    createWorkspaceChatPreset,
    updateWorkspaceChatPreset,
    deleteWorkspaceChatPreset,
    sortPlaygroundConversations,
    setPlaygroundWriter,
  } from '@/lib/api/playground';
  import { synthesizeChatSpeech } from '@/lib/api/playground';
  import { formatMessageTime, formatUTCDateTime } from '@/lib/helper/format';
  import {
    dataUrlToBlob,
    getMediaDataURL,
    isMediaStorageDisabled,
    mediaUploadErrorMessage,
    uploadMedia,
  } from '@/lib/api/media';
  import ConversationList from '@/lib/components/playground/ConversationList.svelte';
  import ShareDialog from '@/lib/components/playground/ShareDialog.svelte';
  import { X, Check, SquareTerminal, Wrench, Loader2, MessageCircleQuestion, ArrowDown, GitBranch, FileText, FileAudio, FileVideo, Paperclip, ChevronRight, CornerDownLeft, RefreshCw } from 'lucide-svelte';
  import { onDestroy, untrack, tick } from 'svelte';
  import { push, router } from 'svelte-spa-router';
  import { callDeveloperTool, listDeveloperSpaces, listDeveloperTools, type DeveloperInstructions, type DeveloperMCPServerStatus, type DeveloperSpace, type DeveloperToolDef, type DeveloperToolResult, type DeveloperToolsInfo } from '@/lib/api/developer-spaces';
  import { DEVELOPER_MODES, attachedDeveloperSpaces, developerApprovalFor, developerCallNeedsApproval, developerCallSummary, developerCommandRisk, isSpaceMCPTool, updatedMCPSelection, developerInstructionsPrompt, developerResultText, developerSystemPrompt, diffLineClass, parseDeveloperMode, parseDeveloperResult, type DeveloperMode } from '@/lib/helper/chat-developer';
  import { developerFileLink } from '@/lib/helper/developer-space';
  import { FEATURE_DEVELOPER_SPACES } from '@/lib/api/features';
  import { listSpacePublications, type SpacePublication } from '@/lib/api/developer-spaces';
  import VoiceInput from '@/lib/components/VoiceInput.svelte';
  import MessageContent from '@/lib/components/playground/MessageContent.svelte';
  import ArtifactPanel from '@/lib/components/playground/ArtifactPanel.svelte';
  import { applyArtifactCall, artifactEditPreamble, artifactIdForCall, collectArtifacts, isArtifactTool, latestVersion, visibleUserText, type ArtifactEdit } from '@/lib/helper/chat-artifacts';
  import { branchPosition, branchTarget } from '@/lib/helper/chat-branches';
  import McpElicitation from '@/lib/components/McpElicitation.svelte';
  import { latestTodos, normalizeTodos, type TodoItem } from '@/lib/helper/chat-todos';
  import CommandPalette, { type PaletteGroup } from '@/lib/components/playground/CommandPalette.svelte';
  import ChatCommandsEditor from '@/lib/components/playground/ChatCommandsEditor.svelte';
  import { listChatCommands, listWorkspaceChatCommands, type ChatCommand } from '@/lib/api/chat-commands';
  import { COMPACTION_FLAG, compactionStart, expandCommandTemplate, isContextOverflowMessage, mcpPromptArguments, mcpPromptCommandName, parseSlashInput, slashQuery, type MCPPromptCommand } from '@/lib/helper/chat-commands';
  import { createChatMediaCache } from '@/lib/helper/chat-media-cache';

  storeNavbar.title = 'Chats';
  // Transcript writes name this tab, so the server can refuse them while
  // another device answers the conversation (chat presence).
  setPlaygroundWriter(chatTabId());

  // svelte-spa-router yields `{id: null}` for the bare `/chats` route.
  let { params = {} }: { params?: { id?: string | null } } = $props();

  // ─── Types ───

  /** Maps a tool name to its source for dispatch. */
  interface ToolSource {
    type: 'mcp' | 'builtin' | 'frontend' | 'mcpset' | 'local' | 'extension' | 'skill' | 'developer' | 'agent';
    /** MCP server URL (when type === 'mcp') */
    serverUrl?: string;
    /**
     * MCP Set name (when type === 'mcpset'). `mcpToolName` is the name the
     * set knows, when another selected set serves the same name.
     */
    mcpSetName?: string;
    mcpToolName?: string;
    /**
     * Registry record id (when type === 'local'). `localToolName` is the name
     * the remote server knows, which differs from the exposed name when a
     * server-side tool already held it.
     */
    localServerId?: string;
    localToolName?: string;
    /**
     * Extension id (when type === 'extension'). `extensionToolName` is the name
     * the extension knows, which differs from the exposed one when another
     * source already held it.
     */
    extensionId?: string;
    extensionToolName?: string;
    /** The MCP server declared the tool read-only, so it may run beside others. */
    readOnly?: boolean;
    /** Browser tools (local, extension): their definition, for code_execute scripts. */
    description?: string;
    parameters?: Record<string, any>;
  }

  interface TurnContext extends ChatTurn {
    model: string;
    reasoning: string;
    systemPrompt: string;
    tools: ToolDefinition[];
    sources: Record<string, ToolSource>;
    developer: { mcp_only: boolean; mcp?: string[]; space: string; spaces: string[] };
    sessionId: string;
    /** Step budget snapshotted at turn start (0 = default). */
    maxIterations: number;
    /** Set when the turn ended in an error; queued messages then wait for the user. */
    failed?: boolean;
    /** Stopped by "interrupt & send": the queue starts the next turn at once. */
    interrupted?: boolean;
    /** The turn works toward the conversation's goal. */
    goal?: boolean;
    /** Goal reminders since the last tool call. */
    goalIdle?: number;
    /** The model already got a second chance after an empty answer. */
    emptyRetried?: boolean;
    /** The turn already compacted after a context overflow; it does not retry again. */
    autoCompacted?: boolean;
    /** Compacting ahead of the limit failed; wait for the provider to refuse. */
    compactAheadFailed?: boolean;
  }

  const turnLifecycle = createChatTurnLifecycle();

  interface PendingQuestion {
    question: string;
    header?: string;
    options: Array<{ label: string; description?: string }>;
    multiple?: boolean;
    custom?: boolean;
    resolve: (answer: string) => void;
  }

  /** A Developer Space command waiting for the reader's yes. */
  interface PendingDeveloperApproval {
    callId: string;
    name: string;
    command: string;
    project: string;
    /** The call's arguments, so a mode change can tell whether it still needs asking. */
    args: Record<string, any>;
    /** In auto mode: why this command still asks. */
    reason: string;
    /** The other attached space the command runs in ('' = the chat's own). */
    space?: string;
    resolve: (answer: 'once' | 'always' | 'deny') => void;
  }

  type WorkbenchTab = 'prompt' | 'skills' | 'tools' | 'providers' | 'commands';

  /**
   * Durable-history bookkeeping kept strictly parallel to `messages`: index `i`
   * of `meta` always describes `messages[i]`. `sequence` is the single source of
   * truth for "already persisted" — `null` means the message exists only in the
   * browser, a number is the gapless sequence the store assigned. Every append
   * only sends the `null` ones, so a retry after a failed save can never
   * duplicate a row.
   */
  interface MessageMeta {
    id?: string;
    client_id?: string;
    sequence: number | null;
    /** The provider/model pair that produced (or accompanied) this message. */
    provider_key: string;
    model: string;
    /**
     * When this entry came into being — a user message when it was sent, an
     * assistant message when its response finished. Set optimistically from
     * the browser clock and replaced by the stored `created_at` the moment the
     * append returns, so a reload shows the same stamp as the live transcript.
     * `''` while a response is still streaming: it has no completion time yet.
     */
    created_at: string;
    /** Original file names of attachments, consumed when persisting. */
    imageNames: string[];
    /** A /compact summary: the model's context starts here. */
    compaction?: boolean;
    /** Usage of the model call that produced this assistant entry. */
    usage?: CallUsage;
  }

  /** `cost_cents` is absent when the model has no installation price. */
  interface CallUsage { prompt: number; completion: number; cache_read?: number; cache_write?: number; cost_cents?: number }

  // ─── Constants ───


  /** Frontend-only tool definitions (run entirely in the browser). */
  const FRONTEND_TOOLS: ToolDefinition[] = [
    {
      type: 'function',
      function: {
        name: 'todo_write',
        description: 'Create or update the visible todo list for this chat in the browser. Replaces the entire list with the provided items. Each item has content (description), status (pending/in_progress/completed/cancelled), and priority (high/medium/low).',
        parameters: {
          type: 'object',
          properties: {
            todos: {
              type: 'array',
              description: 'The updated todo list',
              items: {
                type: 'object',
                properties: {
                  content: { type: 'string', description: 'Brief description of the task' },
                  status: { type: 'string', enum: ['pending', 'in_progress', 'completed', 'cancelled'], description: 'Current status' },
                  priority: { type: 'string', enum: ['high', 'medium', 'low'], description: 'Priority level' },
                },
                required: ['content', 'status', 'priority'],
              },
            },
          },
          required: ['todos'],
        },
      },
    },
    {
      type: 'function',
      function: {
        name: 'todo_read',
        description: 'Read the visible todo list for this chat in the browser. Returns all items with their content, status, and priority.',
        parameters: { type: 'object', properties: {} },
      },
    },
    {
      type: 'function',
      function: {
        name: 'question',
        description: 'Ask the user a question with predefined options. Pauses execution until the user responds. Use for gathering preferences, clarifying requirements, or getting decisions.',
        parameters: {
          type: 'object',
          properties: {
            question: { type: 'string', description: 'The question to ask the user' },
            header: { type: 'string', description: 'Short label for the question (max 30 chars)' },
            options: {
              type: 'array',
              description: 'Available choices',
              items: {
                type: 'object',
                properties: {
                  label: { type: 'string', description: 'Display text (1-5 words)' },
                  description: { type: 'string', description: 'Explanation of choice' },
                },
                required: ['label'],
              },
            },
            multiple: { type: 'boolean', description: 'Allow selecting multiple choices' },
            custom: { type: 'boolean', description: 'Allow typing a custom answer (default true)' },
          },
          required: ['question', 'options'],
        },
      },
    },
    {
      type: 'function',
      function: {
        name: 'artifact_create',
        description: 'Create an artifact: a self-contained document shown to the user in a side panel with a live preview, where they can read, edit and download it. Use it for content the user will reuse or iterate on (a web page or small app, an SVG, a diagram, a long document, a complete code file), not for short snippets or explanations, which belong in your reply. Types: html (one complete HTML file with inline CSS/JS; it runs in a sandbox and may load scripts from public CDNs), svg, mermaid (diagram source without fences), markdown (a document), code (set language). Afterwards mention the artifact briefly in your reply instead of repeating its content.',
        parameters: {
          type: 'object',
          properties: {
            title: { type: 'string', description: 'Short title shown to the user' },
            type: { type: 'string', enum: ['html', 'svg', 'mermaid', 'markdown', 'code'] },
            language: { type: 'string', description: 'For type code: the language, e.g. python, typescript, go' },
            content: { type: 'string', description: 'The complete content' },
            id: { type: 'string', description: 'Optional id (lowercase letters, digits, dashes); generated from the title when omitted' },
          },
          required: ['title', 'type', 'content'],
        },
      },
    },
    {
      type: 'function',
      function: {
        name: 'artifact_update',
        description: 'Change an existing artifact, creating a new version. Prefer edits for small changes: each old_text must occur exactly once in the current content and is replaced by new_text, applied in order. Pass content instead to replace the whole artifact. The user may have edited the artifact in the canvas; their content then arrives in their message, or read it with artifact_read.',
        parameters: {
          type: 'object',
          properties: {
            id: { type: 'string', description: 'The artifact id' },
            edits: {
              type: 'array',
              items: {
                type: 'object',
                properties: { old_text: { type: 'string' }, new_text: { type: 'string' } },
                required: ['old_text', 'new_text'],
              },
            },
            content: { type: 'string', description: 'Full replacement content' },
            title: { type: 'string', description: 'New title (optional)' },
          },
          required: ['id'],
        },
      },
    },
    {
      type: 'function',
      function: {
        name: 'artifact_read',
        description: 'Read an artifact of this chat. Without id, lists the artifacts. Returns the latest version unless a version number is given.',
        parameters: {
          type: 'object',
          properties: {
            id: { type: 'string' },
            version: { type: 'number' },
          },
        },
      },
    },
  ];

  // The subagent tool is offered among the Assistant tools; its definition (the
  // agent list) is filled in at discovery.
  FRONTEND_TOOLS.push(SUBAGENT_TOOL_PLACEHOLDER);

  /** Names of frontend tools for quick lookup. */
  const FRONTEND_TOOL_NAMES = FRONTEND_TOOLS.map(t => t.function.name);

  // ─── State ───

  let models = $state<string[]>([]);
  let modelGroups = $state<Array<{ label: string; models: string[] }>>([]);
  /** Server-side providers from /info; local providers are merged in by rebuildModelOptions. */
  let serverModels: string[] = [];
  // Read aloud: one playback at a time; the source (browser voice or a server
  // speech model) and voice are a per-device preference.
  const readAloud = new ReadAloudPlayer();
  let speechProviders = $state<SpeechProviderInfo[]>([]);
  let readAloudPref = $state(loadReadAloudPreference());
  let readingIndex = $state(-1);
  let readingState = $state<ReadAloudState>('idle');
  let speechOptions = $derived(speechSourceOptions(speechProviders, browserSpeechSynthesisAvailable()));
  let speechSource = $derived(effectiveSource(readAloudPref, speechOptions));
  let serverModelGroups: Array<{ label: string; models: string[] }> = [];
  let selectedModel = $state('');
  /** '' leaves the provider's default reasoning behaviour untouched. */
  let reasoningEffort = $state('');
  /** Adapter type and per-model efforts per provider reference. */
  let providerReasoning = $state<Record<string, { type: string; efforts?: Record<string, string[]>; capabilities?: Record<string, { input_modalities?: string[] }>; contextWindows?: Record<string, number> }>>({});
  let systemPrompt = $state('');
  let userInput = $state('');
  // Large pastes appear as `[Pasted ~N lines]` and expand when sent.
  const pasted = new PastedText();
  /** Calls running now; `results` holds finished ones waiting for an earlier call. */
  let activeTool = $state<{ messageIndex: number; callIDs: string[]; results: Record<string, ChatMessage> } | null>(null);
  function toolRunning(messageIndex: number, callID: string): boolean {
    return activeTool?.messageIndex === messageIndex && activeTool.callIDs.includes(callID);
  }
  function toolResultOf(messageIndex: number, callID: string): ChatMessage | undefined {
    return toolResults.get(messageIndex)?.get(callID) ?? (activeTool?.messageIndex === messageIndex ? activeTool.results[callID] : undefined);
  }
  /** Live status line per running agent-skill tool call, keyed by tool call ID. */
  let skillRunProgress = $state<Record<string, string>>({});
  /** Background skill runs started in the current turn. */
  let turnSkillRuns = $state<{ id: string; skill: string; reported: boolean }[]>([]);
  /** Files skill runs delivered during the current turn, attached to its final answer. */
  let turnArtifacts = $state<SkillRunArtifact[]>([]);
  /** Stored types rendered as <img>; every other delivered file is a card. */
  const INLINE_IMAGE_TYPES = ['image/png', 'image/jpeg', 'image/gif', 'image/webp'];
  /**
   * Subagents of this conversation (or of the unsaved chat), newest state
   * from the server. Finished children not yet `reported` still owe the
   * model their report (claimSubagentReport).
   */
  let subagents = $state<ChatSubagentRun[]>([]);
  /** The child shown in place of the transcript; '' = the conversation. */
  let focusedSubagentId = $state('');
  /** The ↓ picker over the composer. */
  let subagentPickerOpen = $state(false);
  let subagentPickerIndex = $state(0);
  let subagentAgents = $state<ChatSubagentAgent[]>([]);
  let subagentNow = $state(Date.now());
  /** Tool call ID → run ID, so a running call row can open its child. */
  let subagentCalls = $state<Record<string, string>>({});
  let orderedSubagents = $derived(orderSubagents(subagents));
  let runningSubagents = $derived(subagents.filter(r => !subagentTerminal(r.status)));
  /**
   * The composer's subagent line and ↓ picker list only the children still
   * running: a finished one has reported into the transcript, and its
   * "Agent finished" row opens it. The session sidebar keeps the full list.
   */
  let pickerSubagents = $derived(orderSubagents(runningSubagents));
  let focusedSubagent = $derived(subagents.find(r => r.id === focusedSubagentId) ?? null);
  const LOAD_SKILL_TOOL = 'load_skill';
  const RUN_STATUS_TOOL = 'agent_run_status';
  /** Assistant messages shown as raw text instead of rendered markdown, by index. */
  let rawMessages = $state<Record<number, boolean>>({});
  /** Index of the message whose text was just copied, for the check-mark feedback. */
  let copiedIndex = $state<number | null>(null);
  let copiedTimer: ReturnType<typeof setTimeout> | null = null;

  function messageText(content: ChatMessage['content']): string {
    return typeof content === 'string' ? content : getTextContent(content);
  }

  function bindingRequestFor(result: ChatMessage | undefined) {
    return result ? bindingRequestFromResult(messageText(result.content)) : null;
  }

  function formatFileSize(bytes: number): string {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
  }

  function stopReading() {
    readAloud.stop();
    readingIndex = -1;
    readingState = 'idle';
  }

  function readMessage(index: number) {
    if (readingIndex === index) { stopReading(); return; }
    if (!speechSource) {
      addToast('No voice is available: this browser has no speech synthesis and no OpenAI (API key) or MiniMax provider is configured.', 'warn');
      return;
    }
    const text = speakableText(messageText(messages[index]?.content ?? ''));
    readingIndex = index;
    void readAloud.play(text, {
      source: speechSource,
      voice: readAloudPref.voice,
      fetchAudio: (body, signal) => synthesizeChatSpeech(body, signal),
      onState: state => {
        readingState = state;
        if (state === 'idle' && readingIndex === index) readingIndex = -1;
      },
      onError: message => addToast(message, 'alert'),
    });
  }

  // Leaving the conversation (resetBuffer bumps voiceContext) or the page
  // stops playback.
  $effect(() => { void voiceContext; untrack(stopReading); });

  function setReadAloud(source: string, voice: string) {
    readAloudPref = { source, voice };
    saveReadAloudPreference(readAloudPref);
  }

  async function copyMessage(index: number) {
    const text = messageText(messages[index]?.content ?? '');
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
      } else {
        // Plain-HTTP LAN deployments have no Clipboard API.
        const area = document.createElement('textarea');
        area.value = text;
        area.style.position = 'fixed';
        area.style.opacity = '0';
        document.body.appendChild(area);
        area.select();
        const ok = document.execCommand('copy');
        area.remove();
        if (!ok) throw new Error('copy failed');
      }
      copiedIndex = index;
      if (copiedTimer) clearTimeout(copiedTimer);
      copiedTimer = setTimeout(() => { copiedIndex = null; }, 1500);
    } catch {
      addToast('Could not copy to the clipboard', 'alert');
    }
  }
  let messages = $state<ChatMessage[]>([]);
  let toolResults = $derived(toolResultsByMessage(messages));
  let loading = $state(true);
  let streaming = $state(false);

  // Voice input is shared with Sessions; a reset cancels pending microphone work.
  let chatRecording = $state(false);
  let chatTranscribing = $state(false);
  let voiceContext = $state(0);
  let abortController = $state<AbortController | null>(null);
  let chatContainer: HTMLDivElement | undefined = $state();
  let pendingImages = $state<PendingAttachment[]>([]);
  /** Messages written while a turn runs; delivered at its next step boundary. */
  let queuedMessages = $state<QueuedChatMessage<PendingAttachment>[]>([]);
  /**
   * Messages waiting on the server for this conversation's background run.
   * They survive closing the page; the run (or the next one the server
   * starts) takes them. Refreshed while a run is followed.
   */
  let serverQueue = $state<ChatQueuedMessage[]>([]);
  async function refreshServerQueue(id = conversationId) {
    if (!id) { serverQueue = []; return; }
    try {
      const list = await listChatQueue(id);
      if (conversationId === id) serverQueue = list;
    } catch { /* keep what is shown */ }
  }
  async function removeServerQueued(messageId: string) {
    const id = conversationId;
    if (!id) return;
    try {
      const removed = await unqueueChatMessage(id, messageId);
      if (!removed) addToast('The run already took this message', 'warn');
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Could not remove the queued message'), 'alert');
    }
    void refreshServerQueue(id);
  }
  /**
   * Background mode: messages still waiting in this page (written before
   * the run started, or when the server could not be reached) move to the
   * server queue, so the run takes them even if the page is closed.
   * Messages with attachments stay here: the server queue holds text.
   */
  let movingQueue = false;
  async function moveQueueToServer() {
    const id = conversationId;
    if (movingQueue || !id || !backgroundRunsOn || !streaming) return;
    const movable = queuedMessages.filter(item => item.attachments.length === 0);
    if (movable.length === 0) return;
    movingQueue = true;
    try {
      for (const item of movable) {
        try {
          const queued = await queueChatMessage(id, item.text);
          if (conversationId !== id) return;
          queuedMessages = queuedMessages.filter(m => m.id !== item.id);
          serverQueue = [...serverQueue, queued];
        } catch { return; /* stays in the page; sent when the run ends */ }
      }
    } finally {
      movingQueue = false;
    }
  }
  let activeTurn: TurnContext | null = null;

  // ─── Presence: one device answers, the others watch ───
  //
  // A foreground turn runs in this tab. While it runs the tab holds the
  // conversation's lease on the server and republishes its live answer every
  // couple of seconds; another device that opens the conversation watches that
  // answer, cannot write, and may take the turn over. A tab whose lease was
  // taken stops its turn at once and becomes a watcher itself. Background runs
  // are serialised by the server's run receipt instead.

  /** The other device answering this conversation, or null. */
  let presenceWatching = $state<PresenceHolder | null>(null);
  /** Conversation whose lease this tab holds ('' when none). */
  let presenceHeldId = '';
  let presenceTimer: ReturnType<typeof setTimeout> | undefined;
  let presenceInFlight = false;
  /** sendMessage is asking the server whether this tab may start a turn. */
  let presenceChecking = false;
  let takingOver = $state(false);

  function presenceTurnActive(): boolean {
    return !!activeTurn && streaming && !backgroundRunsOn && !backgroundRunActive;
  }

  function presenceStatus(): string {
    if (compacting) return 'compacting';
    if (activeTool) {
      const running = messages[activeTool.messageIndex]?.tool_calls?.filter(c => activeTool?.callIDs.includes(c.id)) ?? [];
      if (running.length > 0) return `running ${running[0].function.name}${running.length > 1 ? ` and ${running.length - 1} more` : ''}`;
    }
    const last = messages[messages.length - 1];
    return last?.role === 'assistant' && getTextContent(last.content) ? 'writing' : 'thinking';
  }

  function presenceDraftText(): string {
    const last = messages[messages.length - 1];
    return last?.role === 'assistant' ? presenceDraft(getTextContent(last.content)) : '';
  }

  function schedulePresence(ms: number) {
    clearTimeout(presenceTimer);
    if (!disposed) presenceTimer = setTimeout(() => void presenceTick(), ms);
  }

  /**
   * Another device took this conversation (or held it when this tab started):
   * stop the local turn without writing anything more, put unsent words back
   * in the composer and show what is saved.
   */
  async function yieldPresence(holder: PresenceHolder | null, id: string) {
    const unsent = messages
      .filter((m, i) => m.role === 'user' && meta[i]?.sequence === null)
      .map(m => getTextContent(m.content))
      .filter(Boolean)
      .join('\n\n');
    turnLifecycle.invalidate();
    abortController?.abort();
    abortController = null;
    streaming = false;
    activeTurn = null;
    activeTool = null;
    compacting = false;
    presenceHeldId = '';
    presenceWatching = holder;
    if (unsent && !userInput.trim()) userInput = unsent;
    addToast(`This conversation is being answered on ${holder?.device || 'another device'}. Your turn here was stopped${unsent ? '; your message is back in the composer' : ''}.`, 'warn');
    await refreshAfterRun(id);
  }

  async function presenceTick() {
    if (disposed || presenceInFlight) return;
    const id = conversationId;
    if (!id) {
      // A scratch chat has no server record to share yet.
      presenceWatching = null;
      schedulePresence(PRESENCE_IDLE_MS);
      return;
    }
    presenceInFlight = true;
    let next = PRESENCE_IDLE_MS;
    try {
      if (presenceTurnActive()) {
        const renew = presenceHeldId === id;
        try {
          await claimChatPresence(id, { renew, draft: presenceDraftText(), status: presenceStatus() });
          presenceHeldId = id;
          presenceWatching = null;
        } catch (e) {
          if (!(e instanceof PresenceConflict) || conversationId !== id) throw e;
          // Taken over, or the lease lapsed while another device started a
          // turn. (A lapse with nobody else answering renews on the server.)
          await yieldPresence(e.state.holder, id);
        }
        next = PRESENCE_RENEW_MS;
      } else {
        if (presenceHeldId) {
          const held = presenceHeldId;
          presenceHeldId = '';
          await releaseChatPresence(held).catch(() => {});
        }
        if (backgroundRunActive) {
          presenceWatching = null;
        } else {
          const state = await getChatPresence(id);
          if (conversationId !== id || presenceTurnActive()) return;
          const step = watchTransition(presenceWatching, state);
          presenceWatching = step.watch;
          // While watching only the rows reload; once the turn ends the
          // full refresh (settings, subagents, open questions) runs.
          if (step.reload) await refreshAfterRun(id, !!step.watch);
          next = presenceWatching ? PRESENCE_WATCH_MS : document.visibilityState === 'visible' ? PRESENCE_IDLE_MS : PRESENCE_IDLE_MS * 3;
        }
      }
    } catch {
      // Presence is advisory on the client; the server still fences writes.
    } finally {
      presenceInFlight = false;
      // A turn that started during this tick claims at once, not after an idle wait.
      schedulePresence(presenceTurnActive() && presenceHeldId !== conversationId ? 0 : next);
    }
  }

  /** Take the conversation from the device answering it; that device stops. */
  async function takeOverConversation() {
    const id = conversationId;
    if (!id || takingOver) return;
    takingOver = true;
    try {
      await claimChatPresence(id, { force: true, status: 'taken over' });
      presenceHeldId = id;
      presenceWatching = null;
      // Its unanswered tool calls are repaired when this device sends.
      await refreshAfterRun(id);
      addToast('You took over this conversation. The other device stopped its turn.', 'info');
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Could not take over the conversation'), 'alert');
    } finally {
      takingOver = false;
      // Not answering yet: the lease is released on the next tick, but the
      // other tab stays fenced and cannot write behind this one.
      schedulePresence(PRESENCE_RENEW_MS);
    }
  }

  function releasePresenceOnUnload() {
    if (presenceHeldId) releaseChatPresenceOnUnload(presenceHeldId);
    presenceHeldId = '';
  }

  /**
   * Take the conversation before a turn writes anything. Refused when another
   * device answers it: this page becomes a watcher instead. A network failure
   * lets the turn go on; the server still fences its writes.
   */
  async function presenceAllowsTurn(): Promise<boolean> {
    const id = conversationId;
    if (!id || presenceHeldId === id) return true;
    try {
      await claimChatPresence(id, { status: 'starting' });
      presenceHeldId = id;
      presenceWatching = null;
      return true;
    } catch (e) {
      if (!(e instanceof PresenceConflict)) return true;
      if (conversationId === id) presenceWatching = e.state.holder;
      addToast(`A turn is running on ${e.state.holder?.device || 'another device'}. Watch it here or take over.`, 'warn');
      schedulePresence(PRESENCE_WATCH_MS);
      return false;
    }
  }

  // Started after the component's state exists; effects run after init.
  $effect(() => {
    untrack(() => schedulePresence(1000));
    window.addEventListener('pagehide', releasePresenceOnUnload);
    return () => {
      clearTimeout(presenceTimer);
      window.removeEventListener('pagehide', releasePresenceOnUnload);
      if (presenceHeldId) void releaseChatPresence(presenceHeldId).catch(() => {});
      presenceHeldId = '';
    };
  });
  // Opening another conversation: what was watched belongs to the old one.
  $effect(() => {
    void conversationId;
    untrack(() => { presenceWatching = null; schedulePresence(300); });
  });
  let fileInput: HTMLInputElement | undefined = $state();
  let dragging = $state(false);

  // ─── Token Usage State ───

  /** Cumulative token usage across all completion calls in the conversation. */
  let contextTokens = $state(0);
  let completionTokens = $state(0);
  let totalTokens = $state(0);

  // ─── Tools State ───

  /**
   * The workbench — preset list, system prompt, skills and tool catalogues —
   * opens as a modal.
   *
   * It used to be two strips under the toolbar, one per concern, each capped
   * at a fixed height inside the chat column. Between them they took a third
   * of the page while still scrolling their own contents, so the setup was
   * cramped and the transcript was too. They are one dialog now because they
   * are one subject: what this conversation runs with.
   */
  let showWorkbench = $state(false);
  const mcpPageAvailable = $derived(routeAllowed('/mcps') && routeFeatureEnabled('/mcps'));
  let manageWorkspace = $state(false);
  let workbenchPanel: HTMLDivElement | undefined = $state();
  let workbenchTab = $state<WorkbenchTab>('prompt');
  let workbenchBackdropPressStarted = false;
  const allWorkbenchTabs: Array<{ id: WorkbenchTab; label: string }> = [
    { id: 'prompt', label: 'System prompt' },
    { id: 'skills', label: 'Skills' },
    { id: 'tools', label: 'Tools' },
    { id: 'providers', label: 'Local providers' },
    { id: 'commands', label: 'Commands' },
  ];
  let workbenchTabs = $derived(allWorkbenchTabs.filter(tab => (tab.id !== 'providers' || localProvidersAvailable)));

  function handleWorkbenchBackdropPointerDown(e: PointerEvent) {
    workbenchBackdropPressStarted = e.target === e.currentTarget;
  }

  function handleWorkbenchBackdropClick(e: MouseEvent) {
    const directBackdropClick = workbenchBackdropPressStarted && e.target === e.currentTarget;
    workbenchBackdropPressStarted = false;
    if (directBackdropClick) showWorkbench = false;
  }
  /**
   * Direct MCP URLs are no longer configurable here: tools now come from MCP
   * sets registered in the installation, which carry credentials, stdio
   * processes and execution admission. Anything a saved conversation already
   * had is kept in `config` (never rewritten) and surfaced as a notice so the
   * missing tools are explained rather than silently gone.
   */
  let legacyMcpUrls = $state<string[]>([]);
  let legacyMcpHeaders = $state<Record<string, string>>({});
  let availableMCPSets = $state<MCPSet[]>([]);
  let selectedMCPSetNames = $state<string[]>([]);
  let mcpCodeMode = $state(true);
  // Code mode is on by default, so its fallback notice is shown once per page.
  let codeModeFallbackWarned = false;

  // ─── Developer Space tools ───
  //
  // dev_* tools run in the reader's own Developer Space container. Whether
  // they are offered is part of the setup (presets, defaults); the project
  // they address and the commands the reader allowed are per conversation.
  const developerAvailable = $derived(isFeatureEnabled(FEATURE_DEVELOPER_SPACES));
  let developerTools = $state(false);
  let developerSpaces = $state<DeveloperSpace[]>([]);
  let sharedServers = $state<SpacePublication[]>([]);
  let spaceCatalogError = $state('');
  let selectedDeveloperMCP = $state<string[] | undefined>();
  let selectedLocalMCP = $state<string[] | undefined>();
  const spaceServers = $derived(developerSpaces.flatMap(space => (space.config.mcp_servers ?? []).map(server => ({
    ref: `${space.id}/${server.name}`, space, server,
  }))));
  const activeDeveloperMCP = $derived(selectedDeveloperMCP ?? spaceServers.filter(({ space }) => developerTools && (
    (developerSpace ? space.id === developerSpace : space.is_default) || developerExtraSpaces.includes(space.id)
  )).map(s => s.ref));

  function toggleRuntimeServer(runtime: 'developer' | 'browser', ref: string, checked: boolean) {
    const current = runtime === 'developer' ? activeDeveloperMCP : selectedLocalMCP ?? localApprovedIds;
    const next = checked ? [...new Set([...current, ref])] : current.filter(id => id !== ref);
    if (runtime === 'developer') selectedDeveloperMCP = next;
    else selectedLocalMCP = next;
    refreshTools();
  }

  $effect(() => {
    if (showWorkbench && workbenchTab === 'tools' && developerAvailable) untrack(() => void loadDeveloperSpaces());
  });
  /** Model/tool steps per turn; 0 = default. Part of the setup (presets, defaults). */
  let maxIterations = $state(0);
  let developerProject = $state('');
  /** The conversation's Developer Space; '' is the account's default space. */
  let developerSpace = $state('');
  /** Further spaces (IDs) the model may address with the tools' space argument. */
  let developerExtraSpaces = $state<string[]>([]);
  let developerApprovals = $state<string[]>([]);
  /**
   * How shell commands are approved in this conversation. Named presets carry
   * it; the account default never does, so a new chat starts at 'ask'.
   */
  let developerMode = $state<DeveloperMode>('ask');
  let developerToolDefs = $state<DeveloperToolDef[]>([]);
  let developerSpaceStatus = $state<DeveloperToolsInfo['space'] | null>(null);
  /** The space's MCP servers as the last tool discovery found them. */
  let developerMCPServers = $state<DeveloperMCPServerStatus[]>([]);
  /** The project's AGENTS.md/CLAUDE.md the system prompt carries, if any. */
  let developerInstructions = $state<DeveloperInstructions | null>(null);
  let developerToolsError = $state('');
  let pendingDeveloperApproval = $state<PendingDeveloperApproval | null>(null);
  /** Prompts of the selected MCP sets, offered as /server:name commands. */
  let mcpPromptCommands = $state<MCPPromptCommand[]>([]);
  let mcpSetStatus = $state<Record<string, { tools: string[]; warnings: string[]; error: string; busy: boolean }>>({});
  let skills = $state<Skill[]>([]);
  let selectedSkillNames = $state<string[]>([]);
  // Per-account preset bookkeeping: never save one back before it loaded, or
  // an empty initial state would overwrite the stored preset.
  let defaultsLoaded = $state(false);
  let accountDefaults = initialWorkbenchSetup(FRONTEND_TOOL_NAMES);
  let setupRevision = 0;
  let disposed = false;
  const defaultsSave = createDebouncedSave<WorkbenchSetup>(async setup => {
    await savePlaygroundDefaults(setup).catch(() => {});
  }, 1200);

  // ─── Named presets ───
  //
  // Several saved setups the reader can switch between. The singleton default
  // above still seeds a NEW conversation automatically; a preset is applied
  // deliberately, including to the conversation already open — switching
  // between setups mid-session is the reason for having more than one.
  let personalPresets = $state<ChatPreset[]>([]);
  let workspacePresets = $state<ChatPreset[]>([]);
  let presets = $derived([...personalPresets, ...workspacePresets]);
  /** The preset last applied. Only *reported* while the setup still matches. */
  let appliedPresetId = $state('');
  /**
   * The reader's own unsaved setup, captured the moment a preset replaces it,
   * so cycling or picking presets can always come back to it.
   */
  let customSetup = $state<WorkbenchSetup | null>(null);
  let presetDraftName = $state('');
  let presetSaveScope = $state<'personal' | 'workspace'>('personal');
  let presetSaving = $state(false);
  /**
   * Which preset a NEW chat starts with (`last` by default), and the preset
   * applied most recently. Without it every new chat began from the account
   * setup and Build/Plan had to be picked again each time.
   */
  let startPreset = $state<ChatStartPreset>({ mode: 'last' });
  let startPresetLoaded = false;

  // Built-in server tools
  let builtinTools = $state<BuiltinToolDef[]>([]);
  let enabledBuiltinTools = $state<string[]>([...accountDefaults.builtin_tools]);


  // Frontend-only tools
  let enabledFrontendTools = $state<string[]>([...accountDefaults.frontend_tools]);

  // ─── Local MCP servers ───
  //
  // MCP endpoints running on this person's own machine. Unlike every other
  // tool source on this page, these are dialled from the browser: the server
  // stores the record and never connects to it.

  let localServers = $state<LocalMCPServer[]>([]);
  let localServersLoaded = $state(false);
  /** Per-record discovery state, keyed by record id. */
  let localStatus = $state<Record<string, { tools: string[]; error: string; hint: string; busy: boolean }>>({});
  /** Approval is per device, so it is read from local storage, not the record. */
  let localApprovedIds = $state<string[]>([]);
  /** This account's OAuth sign-ins, keyed by server id. Never holds tokens. */
  let localOAuth = $state<Record<string, LocalMCPOAuthStatus>>({});
  let localSigningIn = $state<string>('');
  /** Tokens for the page session, revealed when a server is first dialled. */
  const localOAuthTokens = new Map<string, Promise<LocalMCPOAuthCredential | null>>();
  let localMCPAvailable = $derived(isFeatureEnabled(FEATURE_CHAT_LOCAL_MCP));
  let activeLocalServers = $derived(
    localServers.filter(s => localApprovedIds.includes(s.id) && (!selectedLocalMCP || selectedLocalMCP.includes(s.id))),
  );

  /** Approval dialog: the tools are shown before the server may be used. */
  let localApprovalFor = $state<LocalMCPServer | null>(null);
  let localApprovalTools = $state<LocalMCPTool[]>([]);

  /**
   * One client per record for the page session, so a stateful server keeps its
   * Mcp-Session-Id across calls. Keyed by id + url: editing the URL must not
   * keep talking to the old address.
   */
  const localClients = new Map<string, LocalMCPClient>();
  const localHeaderCache = new Map<string, Record<string, string>>();

  /**
   * Correlation for the turn in flight. The conversation is the session; each
   * turn is its own trace, matching how the server-side loops record. Set
   * before the first completion so a tool this browser runs lands on the same
   * trace as the generation that asked for it.
   */
  let turnTraceId = $state('');

  function localStorageSafe(): Storage | undefined {
    try {
      return window.localStorage;
    } catch {
      return undefined;
    }
  }

  function refreshLocalApprovals() {
    localApprovedIds = localServers.filter(s => approvalFor(s.id, localStorageSafe(), localApprovalURL(s))).map(s => s.id);
  }

  /**
   * Headers are revealed per record at the point of dialling rather than being
   * handed out with the list, so the page does not hold every credential for
   * the whole session.
   */
  /** Shared servers can be edited by their creator, so their approval is bound to the URL. */
  function localApprovalURL(server: LocalMCPServer): string | undefined {
    return isWorkspaceLocalMCP(server) ? server.url : undefined;
  }

  async function localClientFor(server: LocalMCPServer, signal?: AbortSignal): Promise<LocalMCPClient> {
    const key = `${server.id}|${server.url}`;
    const cached = localClients.get(key);
    if (cached && !signal) return cached;

    let headers = localHeaderCache.get(key);
    if (!headers) {
      const names = Object.keys(server.headers ?? {});
      headers = names.length > 0 ? await revealLocalMCPHeaders(server.id, isWorkspaceLocalMCP(server)) : {};
      localHeaderCache.set(key, headers);
    }
    const accessToken = server.auth ? localOAuthTokenSource(server) : undefined;
    const client = new LocalMCPClient(server.url, { headers, signal, accessToken });
    if (!signal) localClients.set(key, client);

    return client;
  }

  /**
   * The bearer token for a signed-in server: revealed once per page session,
   * refreshed in this browser before expiry or after a 401, and the refreshed
   * tokens stored back so other devices and reloads keep working.
   */
  function localOAuthTokenSource(server: LocalMCPServer) {
    return async (rejected?: string): Promise<string> => {
      let pending = localOAuthTokens.get(server.id);
      if (!pending) {
        pending = revealLocalMCPOAuth(server.id);
        localOAuthTokens.set(server.id, pending);
      }
      let cred = await pending;
      if (!cred || cred.needs_reauth || !sameResource(cred.mcp_url, server.url)) {
        localOAuthTokens.delete(server.id);
        throw Object.assign(new Error(`Not signed in to ${server.name}`), { hint: 'Press Sign in next to this server under Tools → Browser · Local MCPs.' });
      }
      if (credentialFresh(cred) && (!rejected || cred.access_token !== rejected)) return cred.access_token!;
      // One refresh at a time per server: concurrent calls share it.
      const refreshing = (async () => {
        try {
          const next = await refreshCredential(cred!);
          try {
            const status = await saveLocalMCPOAuth(server.id, next);
            localOAuth = { ...localOAuth, [server.id]: status };
          } catch { /* the refreshed token still works for this page */ }
          return next;
        } catch (e: any) {
          if (e?.reauth) {
            localOAuth = { ...localOAuth, [server.id]: { ...(localOAuth[server.id] ?? { signed_in: false }), signed_in: false, needs_reauth: true } };
            void saveLocalMCPOAuth(server.id, { ...cred!, access_token: '', needs_reauth: true }).catch(() => {});
          }
          throw e;
        }
      })();
      localOAuthTokens.set(server.id, refreshing);
      try {
        cred = await refreshing;
      } catch (e) {
        localOAuthTokens.delete(server.id);
        throw e;
      }
      return cred!.access_token!;
    };
  }

  async function loadLocalOAuth() {
    try {
      localOAuth = await listLocalMCPOAuth();
    } catch {
      /* the list still works; sign-in state shows as unknown */
    }
  }

  /** Opens the provider's sign-in popup. Called straight from the click. */
  function signInLocalServer(server: LocalMCPServer) {
    if (localSigningIn) return;
    localSigningIn = server.id;
    const previous = localOAuth[server.id];
    signInLocalMCP({
      serverURL: server.url,
      config: server.auth,
      previous: previous?.client_id ? { client_id: previous.client_id, issuer: previous.issuer || '', redirect_uri: previous.redirect_uri } : undefined,
    })
      .then(async cred => {
        localOAuth = { ...localOAuth, [server.id]: await saveLocalMCPOAuth(server.id, cred) };
        localOAuthTokens.set(server.id, Promise.resolve(cred));
        forgetLocalClient(server, true);
        localStatus = { ...localStatus, [server.id]: { tools: [], error: '', hint: '', busy: false } };
        addToast(`Signed in to ${server.name}`, 'info');
        if (localApprovalFor?.id === server.id) void beginLocalApproval(server);
        else void discoverTools();
      })
      .catch((e: any) => {
        const message = e?.response?.data?.message || e?.message || 'Sign-in failed';
        localStatus = { ...localStatus, [server.id]: { tools: [], error: message, hint: e?.hint || '', busy: false } };
        addToast(message, 'alert');
      })
      .finally(() => { localSigningIn = ''; });
  }

  async function signOutLocalServer(server: LocalMCPServer) {
    try {
      await deleteLocalMCPOAuth(server.id);
      const next = { ...localOAuth };
      delete next[server.id];
      localOAuth = next;
      forgetLocalClient(server);
      void discoverTools();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to sign out', 'alert');
    }
  }

  function forgetLocalClient(server: LocalMCPServer, keepTokens = false) {
    if (!keepTokens) localOAuthTokens.delete(server.id);
    localToolCache.delete(server.id);
    for (const key of [...localClients.keys()]) {
      if (key.startsWith(`${server.id}|`)) localClients.delete(key);
    }
    for (const key of [...localHeaderCache.keys()]) {
      if (key.startsWith(`${server.id}|`)) localHeaderCache.delete(key);
    }
  }

  // ─── Local providers ───
  //
  // OpenAI-compatible endpoints this browser calls directly. The server stores
  // the record and never sends a request to it; a turn on a local model goes
  // from this page to the provider, with tools still dispatched as usual.

  let localProviders = $state<LocalChatProvider[]>([]);
  let localProvidersAvailable = $derived(isFeatureEnabled(FEATURE_CHAT_LOCAL_PROVIDERS));

  // ─── Background runs ───
  //
  // Per conversation, off by default. When on, a turn runs on the server and
  // keeps going after this page closes; the page only follows it. Tools only
  // this browser can reach are unavailable to it.
  let backgroundAvailable = $derived(isFeatureEnabled(FEATURE_CHAT_BACKGROUND_RUNS));
  let backgroundMode = $state(false);
  /** Per conversation: keep the provider prompt cache warm while idle. */
  let warmCache = $state(false);
  let warmController: AbortController | null = null;
  const cacheWarmer = createCacheWarmer({
    warm: () => sendWarmRequest(),
    // Only a saved, idle conversation on a server model, with the tab visible.
    allowed: () => warmCache && !!conversationId && !streaming && !backgroundRunActive && !!selectedModel && !isLocalModelRef(selectedModel)
      && (typeof document === 'undefined' || document.visibilityState === 'visible'),
  });
  /** A server run holds this conversation (this page may or may not follow it). */
  let backgroundRunActive = $state(false);
  /** Live text of the step the run is streaming, shown until it is saved. */
  let backgroundDraft = $state('');
  let backgroundProgress = $state('');
  let backgroundFollow: AbortController | null = null;
  /** "Interrupt & send" stopped the run: the queue continues once it ends. */
  let backgroundInterrupted = false;
  /** The saved `question` call a background run stopped at, awaiting an answer. */
  let storedQuestionCallId = $state('');
  /** Developer Space commands a background run stopped at, and the reader's decisions so far. */
  let storedApprovals = $state<StoredApproval[]>([]);
  let storedApprovalDecisions: Record<string, 'once' | 'always' | 'deny'> = {};
  /** ID of the run this page follows, so Stop cannot reach the run after it. */
  let backgroundRunId = '';
  let backgroundRunsOn = $derived(backgroundAvailable && backgroundMode);
  // While a background run works, page-held messages move to the server queue.
  $effect(() => {
    if (backgroundRunActive && queuedMessages.length > 0) void moveQueueToServer();
  });
  /** Enabled on this device (localStorage), by record id. */
  let localProviderEnabledIds = $state<string[]>([]);
  /** Discovered models and last error per record id. */
  let localProviderStatus = $state<Record<string, { models: string[]; error: string; busy: boolean }>>({});
  let localProviderEditorOpen = $state(false);
  let localProviderEditing = $state<LocalChatProvider | undefined>(undefined);
  let localProviderEditorKey = $state(0);
  /** Credentials per id|base_url, revealed when first needed. */
  const localProviderSecrets = new Map<string, LocalChatProviderSecrets>();

  function rebuildModelOptions() {
    const localGroups: Array<{ label: string; models: string[] }> = [];
    if (localProvidersAvailable) {
      for (const p of localProviders) {
        if (!localProviderEnabledIds.includes(p.id)) continue;
        const ids = localProviderStatus[p.id]?.models ?? [];
        if (ids.length === 0) continue;
        localGroups.push({ label: `${p.name} · This device`, models: ids.map(m => localModelRef(p.name, m)) });
      }
    }
    modelGroups = [...serverModelGroups, ...localGroups];
    models = [...serverModels, ...localGroups.flatMap(g => g.models)];
  }

  function refreshLocalProviderEnabled() {
    localProviderEnabledIds = localProviders.filter(p => localProviderEnabled(p.id, localStorageSafe())).map(p => p.id);
  }

  async function localProviderSecretsFor(p: LocalChatProvider): Promise<LocalChatProviderSecrets> {
    const key = `${p.id}|${p.base_url}`;
    const cached = localProviderSecrets.get(key);
    if (cached) return cached;
    const hasSecret = !!p.api_key || Object.keys(p.headers ?? {}).length > 0;
    const secrets = hasSecret ? await revealLocalChatProvider(p.id) : { api_key: '', headers: {} };
    localProviderSecrets.set(key, secrets);

    return secrets;
  }

  function forgetLocalProviderSecrets(id: string) {
    for (const key of [...localProviderSecrets.keys()]) {
      if (key.startsWith(`${id}|`)) localProviderSecrets.delete(key);
    }
  }

  /** Lists the provider's models from <base>/models, directly from this browser. */
  async function discoverLocalProviderModels(p: LocalChatProvider): Promise<void> {
    localProviderStatus = { ...localProviderStatus, [p.id]: { models: localProviderStatus[p.id]?.models ?? [], error: '', busy: true } };
    try {
      const secrets = await localProviderSecretsFor(p);
      let res: Response;
      try {
        res = await fetch(localProviderEndpoint(p.base_url, 'models'), {
          headers: localProviderHeaders(secrets),
          signal: AbortSignal.timeout(15000),
        });
      } catch (e) {
        throw describeLocalProviderError(e, p.name, p.base_url);
      }
      if (!res.ok) throw new Error(`${p.name}: GET /models answered HTTP ${res.status}`);
      const ids = parseModelList(await res.json());
      if (ids.length === 0) throw new Error(`${p.name} reported no models`);
      localProviderStatus = { ...localProviderStatus, [p.id]: { models: ids, error: '', busy: false } };
    } catch (e: any) {
      localProviderStatus = { ...localProviderStatus, [p.id]: { models: [], error: e?.message || 'Could not list models', busy: false } };
    }
    rebuildModelOptions();
  }

  async function loadLocalProviders() {
    if (!localProvidersAvailable) return;
    try {
      localProviders = await listLocalChatProviders();
      refreshLocalProviderEnabled();
      await Promise.all(localProviders.filter(p => localProviderEnabledIds.includes(p.id)).map(discoverLocalProviderModels));
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to load local providers', 'alert');
    }
  }

  function editLocalProvider(p?: LocalChatProvider) {
    localProviderEditing = p;
    localProviderEditorKey++;
    localProviderEditorOpen = true;
  }

  function closeLocalProviderEditor() {
    localProviderEditing = undefined;
    localProviderEditorOpen = false;
  }

  function localProviderSaved(stored: LocalChatProvider[], edited?: LocalChatProvider) {
    localProviders = stored;
    if (edited) {
      forgetLocalProviderSecrets(edited.id);
      if (localProviderEnabledIds.includes(edited.id)) void discoverLocalProviderModels(edited);
    }
    refreshLocalProviderEnabled();
    closeLocalProviderEditor();
    rebuildModelOptions();
  }

  async function removeLocalProvider(p: LocalChatProvider) {
    try {
      localProviders = await saveLocalChatProviders(localProviders.filter(x => x.id !== p.id));
      disableLocalProvider(p.id, localStorageSafe());
      forgetLocalProviderSecrets(p.id);
      refreshLocalProviderEnabled();
      if (localProviderEditing?.id === p.id) closeLocalProviderEditor();
      rebuildModelOptions();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to remove', 'alert');
    }
  }

  function toggleLocalProvider(p: LocalChatProvider) {
    if (localProviderEnabledIds.includes(p.id)) {
      disableLocalProvider(p.id, localStorageSafe());
      refreshLocalProviderEnabled();
      rebuildModelOptions();
      return;
    }
    enableLocalProvider(p.id, localStorageSafe());
    refreshLocalProviderEnabled();
    void discoverLocalProviderModels(p);
  }

  /** The record a `local:<name>/<model>` reference resolves to, enabled on this device. */
  function localProviderFor(ref: string): { provider: LocalChatProvider; model: string } {
    const parsed = parseLocalModelRef(ref);
    const provider = parsed && localProviders.find(p => p.name === parsed.provider);
    if (!parsed || !provider) throw new Error(`Local provider for ${ref} is not configured on this account.`);
    if (!localProvidersAvailable) throw new Error('Local providers are disabled in this installation.');
    if (!localProviderEnabledIds.includes(provider.id)) throw new Error(`Local provider "${provider.name}" is not enabled on this device.`);

    return { provider, model: parsed.model };
  }

  // ─── Browser extensions ───
  //
  // The second tool source this page dials itself, and the only one with no
  // address at all: an extension has no URL, so neither AT nor this page can
  // connect to one. What they share is `window.postMessage` through the
  // extension's content script, which `lib/helper/extension-bridge` speaks.
  //
  // Nothing here is specific to one extension. The page broadcasts and every
  // extension implementing the protocol answers for itself, so a second one
  // needs no change in Chats.

  let extensionsAvailable = $derived(isFeatureEnabled(FEATURE_CHAT_EXTENSIONS));
  let webConnectionEnabled = $state(false);
  let extensions = $state<ExtensionDescriptor[]>([]);
  /** Per-extension discovery state, keyed by extension id. */
  let extensionStatus = $state<Record<string, { tools: string[]; error: string; busy: boolean }>>({});
  /** Approval is per device, so it is read from local storage, not from a record. */
  let extensionApprovedIds = $state<string[]>([]);
  let extensionsScanning = $state(false);
  /** True once a scan has finished, so "none found" is not shown before one ran. */
  let extensionsScanned = $state(false);
  let extensionApprovalTarget = $state<ExtensionDescriptor | null>(null);
  let extensionApprovalTools = $state<ExtensionTool[]>([]);
  let extensionInspectorTarget = $state<ExtensionDescriptor | null>(null);
  let extensionInspectorTools = $state<ExtensionTool[]>([]);
  let extensionInspectorPanel: HTMLDivElement | undefined = $state();
  let activeExtensions = $derived(extensions.filter(e => extensionApprovedIds.includes(e.id)));

  let extensionBridge: ExtensionBridge | null = null;
  let extensionUnsubscribe: (() => void) | null = null;
  let extensionScanRequested = false;
  let extensionScanGeneration = 0;

  /**
   * One bridge for the page session. It is created as soon as the feature is
   * on rather than at the first scan, because an extension announces itself
   * the moment the person connects it from the extension's own UI — and a page
   * that was not listening would show nothing until it was reloaded.
   */
  function ensureExtensionBridge(): ExtensionBridge | null {
    if (!extensionsAvailable || !webConnectionEnabled) return null;
    if (extensionBridge) return extensionBridge;
    try {
      extensionBridge = new ExtensionBridge({ window, origin: window.location.origin });
    } catch {
      return null;
    }
    extensionUnsubscribe = extensionBridge.subscribe(event => {
      // A tool-list change only matters for an extension already in use;
      // anything else is a membership change and needs a fresh scan.
      if (event.event === 'tools_changed' && extensionApprovedIds.includes(event.extension)) {
        void discoverTools();

        return;
      }
      void scanExtensions();
    });

    return extensionBridge;
  }

  function refreshExtensionApprovals() {
    extensionApprovedIds = extensions.filter(e => extensionApprovalFor(e.id, localStorageSafe())).map(e => e.id);
  }

  /**
   * Asks every installed extension to identify itself.
   *
   * Silence is a legitimate answer: an extension that has not been connected to
   * this origin is expected not to reply, so "none found" covers both "none
   * installed" and "none connected here" — the page must not claim to know
   * which, and saying so is what keeps this from being a fingerprinting probe.
   */
  async function scanExtensions() {
    const generation = ++extensionScanGeneration;
    const bridge = ensureExtensionBridge();
    if (!bridge) {
      extensions = [];
      extensionApprovedIds = [];

      return;
    }
    extensionsScanning = true;
    try {
      const found = await bridge.discover();
      if (generation !== extensionScanGeneration || bridge !== extensionBridge) return;
      extensions = found;
      refreshExtensionApprovals();
      void discoverTools();
    } catch {
      // discover() resolves with what it collected; a throw here means the
      // bridge is gone, which the empty list already says.
      if (generation === extensionScanGeneration) extensions = [];
    } finally {
      if (generation === extensionScanGeneration) {
        extensionsScanning = false;
        extensionsScanned = true;
      }
    }
  }

  $effect(() => {
    if (!extensionsAvailable || !webConnectionEnabled) {
      // The feature catalog arrives after mount and `isFeatureEnabled` reports
      // enabled until it does, so this is the path that runs when the
      // installation has it off — a disabled feature must not be left holding
      // a live channel to whatever is listening on the page.
      extensionUnsubscribe?.();
      extensionUnsubscribe = null;
      extensionBridge?.dispose();
      extensionBridge = null;
      extensions = [];
      extensionApprovedIds = [];
      extensionScanRequested = false;
      extensionScanGeneration += 1;
      extensionsScanning = false;
      untrack(() => { void discoverTools(); });

      return;
    }
    if (extensionScanRequested) return;
    extensionScanRequested = true;
    untrack(() => { void scanExtensions(); });
  });

  /** Lists one extension's tools and records why it failed when it did. */
  async function discoverExtensionTools(ext: ExtensionDescriptor): Promise<ExtensionTool[]> {
    const bridge = ensureExtensionBridge();
    if (!bridge) return [];
    extensionStatus = { ...extensionStatus, [ext.id]: { tools: [], error: '', busy: true } };
    try {
      const tools = await bridge.listTools(ext.id);
      extensionStatus = {
        ...extensionStatus,
        [ext.id]: { tools: tools.map(t => t.name), error: '', busy: false },
      };

      return tools;
    } catch (e: any) {
      extensionStatus = {
        ...extensionStatus,
        [ext.id]: { tools: [], error: e?.message || 'the extension did not answer', busy: false },
      };
      throw e;
    }
  }

  /**
   * Opening the approval dialog lists the tools first, so the person decides
   * against what the extension actually offers rather than against its name.
   */
  async function beginExtensionApproval(ext: ExtensionDescriptor) {
    extensionApprovalTarget = ext;
    extensionApprovalTools = [];
    try {
      extensionApprovalTools = await discoverExtensionTools(ext);
    } catch {
      /* the failure is rendered from extensionStatus */
    }
  }

  async function inspectExtensionTools(ext: ExtensionDescriptor) {
    extensionInspectorTarget = ext;
    extensionInspectorTools = [];
    try {
      extensionInspectorTools = await discoverExtensionTools(ext);
    } catch {
      /* the shared extension status renders the failure and retry path */
    }
  }

  function handleWorkbenchTabsKeydown(event: KeyboardEvent) {
    if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
    event.preventDefault();
    const current = workbenchTabs.findIndex(tab => tab.id === workbenchTab);
    const next = event.key === 'Home'
      ? 0
      : event.key === 'End'
        ? workbenchTabs.length - 1
        : (current + (event.key === 'ArrowRight' ? 1 : -1) + workbenchTabs.length) % workbenchTabs.length;
    workbenchTab = workbenchTabs[next].id;
    requestAnimationFrame(() => {
      workbenchPanel?.querySelector<HTMLButtonElement>(`#workbench-tab-${workbenchTab}`)?.focus();
    });
  }

  function confirmExtensionApproval() {
    const ext = extensionApprovalTarget;
    if (!ext) return;
    approveExtension(ext.id, extensionApprovalTools.map(t => t.name), localStorageSafe());
    refreshExtensionApprovals();
    extensionApprovalTarget = null;
    void discoverTools();
  }

  /** One action, effective immediately: the next turn offers nothing from it. */
  function disableExtension(ext: ExtensionDescriptor) {
    revokeExtension(ext.id, localStorageSafe());
    refreshExtensionApprovals();
    if (extensionInspectorTarget?.id === ext.id) extensionInspectorTarget = null;
    void discoverTools();
  }

  /**
   * Everything this browser may run on the person's own device, in one list.
   *
   * It is one strip rather than two because the question a reader has is "what
   * can this page reach on my machine", not "which subsystem is it".
   */
  let activeBrowserTools = $derived([
    ...activeLocalServers.map(server => ({
      key: `local:${server.id}`,
      name: server.name,
      disable: () => disableLocalServer(server),
    })),
    ...activeExtensions.map(ext => ({
      key: `extension:${ext.id}`,
      name: ext.name,
      disable: () => disableExtension(ext),
    })),
  ]);

  // Todo panel
  let todos = $state<TodoItem[]>([]);
  let showTodoPanel = $state(false);

  // Pending question is answered inline in its originating assistant message.
  let pendingQuestion = $state<PendingQuestion | null>(null);
  let questionSelections = $state<string[]>([]);

  // Artifacts are rebuilt from the transcript; canvas edits wait here until
  // they are sent with the next message.
  let pendingArtifactEdits = $state<ArtifactEdit[]>([]);
  let openArtifactId = $state('');
  let openArtifactVersion = $state(0);
  let sentArtifacts = $derived(collectArtifacts(messages));
  let artifacts = $derived(pendingArtifactEdits.length ? collectArtifacts(messages, pendingArtifactEdits) : sentArtifacts);
  let openArtifact = $derived(openArtifactId ? artifacts.get(openArtifactId) ?? null : null);

  function showArtifact(id: string, version = 0) {
    const artifact = artifacts.get(id);
    if (!artifact) return;
    openArtifactId = id;
    openArtifactVersion = version || artifact.versions.length;
  }

  function editArtifact(id: string, content: string) {
    pendingArtifactEdits = [...pendingArtifactEdits.filter(e => e.id !== id), { id, content }];
    openArtifactVersion = artifacts.get(id)?.versions.length ?? openArtifactVersion;
  }

  /** A user message as shown: canvas edits become labels instead of raw text. */
  function userDisplay(msg: ChatMessage): { message: ChatMessage; edits: ArtifactEdit[] } {
    const visible = visibleUserText;
    if (typeof msg.content === 'string') {
      const v = visible(msg.content);
      return { message: v.edits.length ? { ...msg, content: v.text } : msg, edits: v.edits };
    }
    if (!Array.isArray(msg.content)) return { message: msg, edits: [] };
    const edits: ArtifactEdit[] = [];
    const content = msg.content.map(part => {
      if (part.type !== 'text' || typeof part.text !== 'string') return part;
      const v = visible(part.text);
      edits.push(...v.edits);
      return v.edits.length ? { ...part, text: v.text } : part;
    });
    return { message: edits.length ? { ...msg, content } : msg, edits };
  }

  // Discovered tools and dispatch map
  let discoveredTools = $state<ToolDefinition[]>([]);
  let toolSourceMap = $state<Record<string, ToolSource>>({});
  let skillSystemPrompts = $state<string[]>([]);
  let loadingTools = $state(false);
  let toolCount = $derived(discoveredTools.length);
  /** Composer-button tooltip: where the conversation's tools come from. */
  let toolSourcesSummary = $derived([
    selectedMCPSetNames.length ? `${selectedMCPSetNames.length} MCP set${selectedMCPSetNames.length === 1 ? '' : 's'}` : '',
    enabledBuiltinTools.length ? `${enabledBuiltinTools.length} built-in` : '',
    enabledFrontendTools.length ? `${enabledFrontendTools.length} chat tool${enabledFrontendTools.length === 1 ? '' : 's'}` : '',
    selectedSkillNames.length ? `${selectedSkillNames.length} skill${selectedSkillNames.length === 1 ? '' : 's'}` : '',
    developerTools ? 'Developer Space' : '',
  ].filter(Boolean).join(' · '));
  /** Selected MCP sets that failed or connected only partly. */
  let failedToolSources = $derived(selectedMCPSetNames.filter(name => {
    const status = mcpSetStatus[name];
    return status && !status.busy && (status.error || status.warnings.length > 0);
  }));
  /**
   * Rough size the tool setup adds to every model call: tool schemas plus
   * skill / MCP instructions, at ~4 characters per token. Providers tokenize
   * differently, so this is only a guide.
   */
  let toolContextTokens = $derived(estimateTokens(JSON.stringify(discoveredTools) + skillSystemPrompts.join('\n')));
  /** Estimated tokens each selected MCP set adds to the model's tool list. */
  let mcpSetTokens = $derived.by(() => {
    const totals: Record<string, number> = {};
    for (const tool of discoveredTools) {
      const source = toolSourceMap[tool.function.name];
      if (source?.type === 'mcpset' && source.mcpSetName) totals[source.mcpSetName] = (totals[source.mcpSetName] || 0) + estimateToolTokens(tool.function);
    }
    return totals;
  });
  let todoActiveCount = $derived(todos.filter(t => t.status === 'pending' || t.status === 'in_progress').length);

  // ─── Durable history state ───

  /** Empty string means "unsaved scratch buffer". */
  let conversationId = $state('');
  // Used only while saving is unavailable; keep unsaved turns correlated too.
  let scratchSessionId = '';
  let conversation = $state<PlaygroundConversation | null>(null);
  let parentTitle = $state('');
  let meta = $state<MessageMeta[]>([]);
  let showShareDialog = $state(false);
  /** /btw: a side question answered from the current context, never saved. */
  let sideQuestion = $state<{ question: string; answer: string; busy: boolean; error: string; controller: AbortController } | null>(null);
  /** The push notification settings for Chats background runs. */
  let showChatNotifications = $state(false);
  let conversations = $state<PlaygroundConversation[]>([]);
  let conversationsLoading = $state(false);
  let conversationsCursor = $state('');
  /**
   * Which conversations a run is answering, which finished unseen, and their
   * agent inboxes. Polled while the page is visible: every 4 s when anything
   * runs, every 20 s otherwise.
   */
  let chatActivity = $state<ChatActivity>(EMPTY_ACTIVITY);
  let activityTimer: ReturnType<typeof setTimeout> | undefined;
  let activityInFlight = false;
  async function pollActivity() {
    clearTimeout(activityTimer);
    if (disposed) return;
    // One chain only: a poll started while another is in flight (a run's
    // status or end event) is dropped; the running poll schedules the next.
    if (activityInFlight) return;
    activityInFlight = true;
    try {
      if (typeof document === 'undefined' || document.visibilityState === 'visible') {
        try {
          const next = await getChatActivity(undefined, conversationId);
          // The open conversation is being read: a run finishing there is seen.
          if (conversationId && next.unread.includes(conversationId)) {
            next.unread = next.unread.filter(id => id !== conversationId);
            void markChatSeen(conversationId).catch(() => {});
          }
          chatActivity = next;
          // The open conversation runs, but this page follows nothing: a run
          // resumed after a restart this page did not see end (opened while
          // the server was down or still waiting to resume), or one started
          // elsewhere. Attach so it shows live instead of looking stopped.
          const open = conversationId;
          if (open && backgroundAvailable && !streaming && !followingResume && next.running.includes(open)) {
            void attachBackgroundRun(open, turnLifecycle.generation());
          }
        } catch { /* keep the last state; the next poll retries */ }
      }
    } finally {
      activityInFlight = false;
    }
    if (disposed) return;
    clearTimeout(activityTimer);
    activityTimer = setTimeout(pollActivity, chatActivity.running.length > 0 ? 4000 : 20000);
  }
  function seeConversation(id: string) {
    if (!id) return;
    if (chatActivity.unread.includes(id)) chatActivity = { ...chatActivity, unread: chatActivity.unread.filter(x => x !== id) };
    void markChatSeen(id).catch(() => {});
  }
  // Below lg the list is an overlay, so it starts closed on narrow screens.
  let showConversations = $state(typeof window === 'undefined' || window.matchMedia('(min-width: 1024px)').matches);
  // From lg up the list is docked beside the transcript; below it is a drawer.
  let conversationsDocked = $state(typeof window === 'undefined' || window.matchMedia('(min-width: 1024px)').matches);
  let historyLoading = $state(false);
  let historyTruncated = $state(false);
  let historyCursor = $state('');
  let loadingOlderHistory = $state(false);
  let saving = $state(false);
  let confirmClear = $state(false);

  // ─── Media storage ───

  const mediaCache = createChatMediaCache({
    download: getMediaDataURL,
    upload: (dataUrl, name) => uploadMedia(dataUrlToBlob(dataUrl), name),
  });

  /** Set once a 503 proves storage is off: one quiet hint, never a toast per image. */
  let mediaStorageOff = $state(false);
  let mediaHintDismissed = $state(false);

  /** Bytes for a stored image, fetched lazily and cached per id. */
  function mediaDataUrl(id: string): Promise<string> {
    return mediaCache.download(id).catch(() => '');
  }

  /**
   * Upload one attachment for persistence. Returns `''` when it could not be
   * stored, which the caller turns into the omitted descriptor so the turn
   * still persists. 413 and 415 are named per image; 503 only raises the
   * one-time hint, because a disabled backend is a configuration fact, not a
   * per-image error worth repeating.
   */
  async function uploadAttachment(dataUrl: string, name: string): Promise<string> {
    try {
      return await mediaCache.upload(dataUrl, name);
    } catch (e) {
      if (isMediaStorageDisabled(e)) {
        mediaStorageOff = true;
        return '';
      }
      addToast(mediaUploadErrorMessage(e, name), 'alert');
      return '';
    }
  }

  let unsavedCount = $derived(meta.reduce((n, m) => n + (m.sequence === null ? 1 : 0), 0));
  let sharingAvailable = $derived(isFeatureEnabled(FEATURE_CHAT_SHARING));
  let shareBoundaries = $derived.by(() => messages.flatMap((message, index) => {
    const sequence = meta[index]?.sequence;
    if (message.role !== 'assistant' || sequence === null || sequence === undefined || (message.tool_calls?.length ?? 0) > 0) return [];
    return [{ sequence, label: `Message ${sequence} · ${getTextContent(message.content).slice(0, 56) || 'completed response'}` }];
  }));

  /**
   * A restored conversation may name a model the provider list no longer
   * advertises. Keeping it as an option is both honest and keeps the select
   * binding from silently rewriting the conversation's stored pair.
   */
  let modelOptions = $derived(selectedModel && !models.includes(selectedModel) ? [selectedModel, ...models] : models);

  /**
   * Efforts the selected model accepts: its own list when the server knows it
   * (detected from the model family or set on the provider), otherwise what
   * the adapter can express. Empty hides the control.
   */
  let reasoningEffortOptions = $derived.by(() => {
    const { provider_key, model } = splitModel(selectedModel);
    const p = providerReasoning[provider_key];
    return p ? modelReasoningEfforts(p.type, model, p.efforts).efforts : [];
  });
  /** Input modalities the selected model is known to accept; undefined = unknown. */
  let acceptedInputs = $derived.by(() => {
    const { provider_key, model } = splitModel(selectedModel);
    return providerReasoning[provider_key]?.capabilities?.[model]?.input_modalities as InputModality[] | undefined;
  });
  /** Configured context window of the selected model; 0 = unknown. */
  /** The model's context length in tokens; 0 when the provider does not say. */
  function contextWindowOf(ref: string): number {
    const { provider_key, model } = splitModel(ref);
    return providerReasoning[provider_key]?.contextWindows?.[model] ?? 0;
  }
  let contextWindow = $derived.by(() => {
    const { provider_key, model } = splitModel(selectedModel);
    return providerReasoning[provider_key]?.contextWindows?.[model] ?? 0;
  });
  /** Share of the context window the latest prompt used; null when unknown. */
  let contextUsage = $derived(contextWindow > 0 && contextTokens > 0 ? Math.round((contextTokens / contextWindow) * 100) : null);
  /** Pending attachments the selected model cannot read. */
  let pendingRefusals = $derived(pendingImages.map(a => attachmentRefusal(a, acceptedInputs)).filter(Boolean));

  /** Sent only when the current adapter accepts it; the choice itself is kept across model switches. */
  let effectiveReasoningEffort = $derived(reasoningEffortOptions.includes(reasoningEffort) ? reasoningEffort : '');

  /** Last state successfully written to the conversation row, for diffing. */
  let savedSettings: { system_prompt: string; provider_key: string; model: string; config: string } | null = null;
  let settingsTimer: ReturnType<typeof setTimeout> | null = null;
  let confirmClearTimer: ReturnType<typeof setTimeout> | null = null;
  /** Mirrors the id currently reflected in the hash route. */
  let routedId = '';

  const HISTORY_PAGE_SIZE = 50;

  /** `provider_key/model` — the model half may itself contain slashes. */
  function splitModel(value: string): { provider_key: string; model: string } {
    const at = value.indexOf('/');
    return at < 0 ? { provider_key: value, model: '' } : { provider_key: value.slice(0, at), model: value.slice(at + 1) };
  }

  function joinModel(providerKey: string, model: string): string {
    return model ? `${providerKey}/${model}` : providerKey;
  }

  // ─── Workbench config round-trip ───

  /** What this conversation works toward (/goal); saved in its config. */
  let goal = $state<ChatGoal | null>(null);

  function setGoal(next: ChatGoal | null) {
    goal = next;
    scheduleSettingsSave();
  }

  function pauseGoal(note = '') {
    if (goal?.status === 'active') setGoal({ text: goal.text, status: 'paused', ...(note ? { note } : {}) });
  }

  function resumeGoal() {
    if (!goal || streaming || !selectedModel || !setupReady()) return;
    setGoal({ text: goal.text, status: 'active' });
    const items = [...queuedMessages, queuedMessage(GOAL_RESUME, [])];
    queuedMessages = [];
    void runUserTurn(items);
  }

  /** /goal <text> | pause | resume | clear */
  function goalCommand(args: string) {
    const text = args.trim();
    if (!text) {
      addToast(goal ? `Goal (${goal.status}): ${goal.text}` : 'Write what to reach: /goal <text>. The agent keeps working until it is done.', 'info');
      return;
    }
    if (['pause', 'resume', 'clear'].includes(text.toLowerCase())) {
      if (!goal) { addToast('This chat has no goal. Set one with /goal <text>.', 'warn'); return; }
      if (text.toLowerCase() === 'pause') pauseGoal();
      else if (text.toLowerCase() === 'clear') setGoal(null);
      else resumeGoal();
      return;
    }
    if (text.length > GOAL_TEXT_MAX) { addToast(`A goal can have at most ${GOAL_TEXT_MAX} characters.`, 'warn'); userInput = `/goal ${text}`; return; }
    if (!setupReady()) { userInput = `/goal ${text}`; return; }
    setGoal({ text, status: 'active' });
    const items = [...queuedMessages, queuedMessage(text, [])];
    queuedMessages = [];
    void runUserTurn(items);
  }

  /** The model answered with the goal still open: remind it and go on. */
  async function continueGoal(turn: TurnContext): Promise<boolean> {
    if (!turn.goal || goal?.status !== 'active') return false;
    // Running subagents report in a turn of their own, which continues.
    if (subagents.some(r => !subagentTerminal(r.status))) return false;
    if ((turn.goalIdle ?? 0) >= GOAL_IDLE_MAX) {
      pauseGoal('Paused: the model stopped making progress.');
      return false;
    }
    turn.goalIdle = (turn.goalIdle ?? 0) + 1;
    const pair = splitModel(turn.model);
    messages = [...messages, { role: 'user', content: GOAL_REMINDER }];
    meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [] }];
    await persistPending();
    turnLifecycle.assert(turn);
    return true;
  }

  function currentConfig(): Record<string, unknown> {
    const { model, system_prompt, reasoning_effort, mcp_code_mode, developer_tools, developer_mode, developer_space, developer_spaces, background, max_iterations, ...setup } = currentSetup();
    return {
      // Preserved, not offered: a conversation saved before direct MCP URLs
      // were removed keeps its record instead of having it rewritten away.
      mcp_urls: [...legacyMcpUrls],
      mcp_headers: { ...legacyMcpHeaders },
      ...setup,
      ...(reasoning_effort ? { reasoning_effort } : {}),
      // Always explicit: absent means on, so off must be stored.
      mcp_code_mode,
      ...(developer_tools ? { developer_tools } : {}),
      ...(max_iterations ? { max_iterations } : {}),
      ...(background ? { background } : {}),
      // Per conversation: presets and account defaults never carry these.
      ...(developerProject ? { developer_project: developerProject } : {}),
      // The space choice is also part of a setup; the conversation keeps its own copy.
      ...(developerSpace ? { developer_space: developerSpace } : {}),
      ...(developerExtraSpaces.length ? { developer_spaces: [...developerExtraSpaces] } : {}),
      ...(developerApprovals.length ? { developer_approvals: [...developerApprovals] } : {}),
      ...(developerMode !== 'ask' ? { developer_mode: developerMode } : {}),
      ...(warmCache ? { warm_cache: true } : {}),
      ...(goal ? { goal: { ...goal } } : {}),
      ...(appliedPresetId ? { preset_id: appliedPresetId } : {}),
    };
  }

  function applyConfig(config: Record<string, unknown> | null | undefined) {
    const c = config ?? {};
    const names = (v: unknown) => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []);
    legacyMcpUrls = names(c.mcp_urls);
    backgroundMode = isBackgroundConfig(c);
    warmCache = c.warm_cache === true;
    goal = parseGoal(c.goal);
    developerProject = typeof c.developer_project === 'string' ? c.developer_project : '';
    developerApprovals = names(c.developer_approvals);
    appliedPresetId = typeof c.preset_id === 'string' ? c.preset_id : '';
    cacheWarmer.reset();
    applySetup(normalizeWorkbenchSetup({ ...c, model: selectedModel, system_prompt: systemPrompt }));
    // The conversation's own mode and spaces, even while its Developer Space tools are off.
    developerMode = parseDeveloperMode(c.developer_mode);
    developerProject = typeof c.developer_project === 'string' ? c.developer_project : '';
    developerSpace = typeof c.developer_space === 'string' ? c.developer_space : '';
    developerExtraSpaces = names(c.developer_spaces);
    const headers = c.mcp_headers;
    legacyMcpHeaders = headers && typeof headers === 'object' && !Array.isArray(headers)
      ? Object.fromEntries(Object.entries(headers as Record<string, unknown>).filter((e): e is [string, string] => typeof e[1] === 'string'))
      : {};
  }

  function applySetup(setup: WorkbenchSetup) {
    if (setup.model && models.includes(setup.model)) selectedModel = setup.model;
    systemPrompt = setup.system_prompt;
    reasoningEffort = setup.reasoning_effort;
    selectedMCPSetNames = [...setup.mcp_sets];
    mcpCodeMode = setup.mcp_code_mode;
    developerTools = setup.developer_tools;
    selectedDeveloperMCP = setup.developer_mcp;
    selectedLocalMCP = setup.local_mcp;
    developerMode = setup.developer_mode;
    if (setup.developer_tools) {
      // A setup names spaces; keep only the reader's own (a workspace preset
      // names its creator's). Another space has other projects.
      const owned = ownedDeveloperSpaces(setup, developerSpaces);
      if (owned.space !== developerSpace) developerProject = '';
      developerSpace = owned.space;
      developerExtraSpaces = owned.extra;
    }
    // A setup saved with a server model may meet a local one here; such a
    // turn cannot leave the browser, so background stays off.
    backgroundMode = setup.background && !backgroundBlockedBy;
    maxIterations = setup.max_iterations;
    selectedSkillNames = [...setup.skills];
    enabledBuiltinTools = [...setup.builtin_tools];
    enabledFrontendTools = [...setup.frontend_tools];
    showTodoPanel = enabledFrontendTools.includes('todo_write') || enabledFrontendTools.includes('todo_read');
  }

  function settingsSnapshot() {
    const { provider_key, model } = splitModel(selectedModel);
    return { system_prompt: systemPrompt, provider_key, model, config: JSON.stringify(currentConfig()) };
  }

  /** Debounced: tool toggles and keystrokes must not turn into a PATCH storm. */
  function scheduleSettingsSave() {
    if (!conversationId) return;
    if (settingsTimer) clearTimeout(settingsTimer);
    settingsTimer = setTimeout(() => { settingsTimer = null; void saveSettings(); }, 800);
  }

  async function saveSettings() {
    const id = conversationId;
    const generation = turnLifecycle.generation();
    if (!id || !savedSettings) return;
    const next = settingsSnapshot();
    const patch: PlaygroundConversationInput = {};
    if (next.system_prompt !== savedSettings.system_prompt) patch.system_prompt = next.system_prompt;
    // Never overwrite a stored pair with an empty one: a conversation whose
    // provider was removed still deserves to remember what it ran on.
    if (next.provider_key && next.provider_key !== savedSettings.provider_key) patch.provider_key = next.provider_key;
    if (next.provider_key && next.model !== savedSettings.model) patch.model = next.model;
    if (next.config !== savedSettings.config) patch.config = JSON.parse(next.config);
    try {
      // Returns null without calling the API when nothing changed: PATCH {} is a 400.
      const updated = await patchPlaygroundConversation(id, patch);
      if (!updated || disposed || conversationId !== id || turnLifecycle.generation() !== generation) return;
      savedSettings = next;
      conversation = updated;
      mergeConversation(updated);
    } catch (e) {
      if (disposed || turnLifecycle.generation() !== generation) return;
      addToast(playgroundErrorMessage(e, 'Failed to save conversation settings'), 'alert');
    }
  }

  // ─── Conversation list ───

  function mergeConversation(c: PlaygroundConversation) {
    conversations = sortPlaygroundConversations([c, ...conversations.filter(x => x.id !== c.id)]);
    if (searchQuery) searchResults = searchResults.map(x => (x.id === c.id ? c : x));
  }

  // ─── Conversation search ───
  // Searches titles on the server so conversations that were never paged in
  // are found too. Results live beside the browsing list, which keeps its
  // pages and cursor for when the search is cleared. Loaded matches are shown
  // at once while the request is debounced and in flight; a generation
  // counter drops responses for a query that has since changed.
  let searchInput = $state('');
  let searchQuery = $state('');
  let searchResults = $state<PlaygroundConversation[]>([]);
  let searchCursor = $state('');
  let searchLoading = $state(false);
  let searchGeneration = 0;
  let searchTimer: ReturnType<typeof setTimeout> | undefined;

  function searchConversations(query: string) {
    const q = query.trim();
    clearTimeout(searchTimer);
    const generation = ++searchGeneration;
    searchQuery = q;
    searchCursor = '';
    if (!q) { searchResults = []; searchLoading = false; return; }
    const needle = q.toLowerCase();
    searchResults = conversations.filter(c => (c.title || '').toLowerCase().includes(needle));
    searchLoading = true;
    searchTimer = setTimeout(() => { void fetchSearchPage(generation, false); }, 250);
  }

  async function fetchSearchPage(generation: number, more: boolean) {
    if (more && (!searchCursor || searchLoading)) return;
    searchLoading = true;
    try {
      const res = await listPlaygroundConversations({ limit: 50, q: searchQuery, before: more ? searchCursor : undefined });
      if (generation !== searchGeneration) return;
      const page = res.data ?? [];
      searchResults = more ? sortPlaygroundConversations([...searchResults, ...page.filter(c => !searchResults.some(x => x.id === c.id))]) : page;
      searchCursor = res.meta?.next_before ?? '';
    } catch (e) {
      if (generation === searchGeneration) addToast(playgroundErrorMessage(e, 'Failed to search conversations'), 'alert');
    } finally {
      if (generation === searchGeneration) searchLoading = false;
    }
  }

  async function loadConversations(more = false) {
    if (conversationsLoading) return;
    if (more && !conversationsCursor) return;
    conversationsLoading = true;
    try {
      const before = more ? conversationsCursor : '';
      const res = await listPlaygroundConversations({ limit: 50, before: before || undefined });
      const page = res.data ?? [];
      // A conversation created while the first page was in flight is not in
      // that page; keep it instead of letting the response erase it.
      const newest = page[0]?.created_at ?? '';
      const kept = more ? conversations : conversations.filter(c => c.created_at > newest);
      conversations = sortPlaygroundConversations([...kept, ...page.filter(c => !kept.some(x => x.id === c.id))]);
      conversationsCursor = res.meta?.next_before ?? '';
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Failed to load conversations'), 'alert');
    } finally {
      conversationsLoading = false;
    }
  }

  /** Rereads the list (or the search), e.g. to pick up chats another tab
   * created. Older pages loaded before are dropped; scrolling loads them again. */
  function refreshConversations() {
    if (searchQuery) { searchConversations(searchQuery); return; }
    void loadConversations();
    void pollActivity();
  }

  function selectConversation(id: string) {
    if (id === conversationId) return;
    push(playgroundRoute(id));
  }

  function newConversation() {
    // Already on the scratch route: the hash would not change, so reset directly.
    if (!conversationId) { void openConversation(''); return; }
    push('/chats');
  }

  async function renameConversation(id: string, title: string) {
    const previous = conversations.find(c => c.id === id) ?? searchResults.find(c => c.id === id);
    conversations = conversations.map(c => (c.id === id ? { ...c, title } : c));
    searchResults = searchResults.map(c => (c.id === id ? { ...c, title } : c));
    try {
      const updated = await patchPlaygroundConversation(id, { title });
      if (!updated) return;
      mergeConversation(updated);
      if (conversationId === id) conversation = updated;
    } catch (e) {
      if (previous) {
        conversations = conversations.map(c => (c.id === id ? previous : c));
        searchResults = searchResults.map(c => (c.id === id ? previous : c));
      }
      addToast(playgroundErrorMessage(e, 'Failed to rename conversation'), 'alert');
    }
  }

  async function removeConversation(id: string) {
    try {
      await deletePlaygroundConversation(id);
      conversations = conversations.filter(c => c.id !== id);
      searchResults = searchResults.filter(c => c.id !== id);
      if (conversationId === id) push('/chats');
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Failed to delete conversation'), 'alert');
    }
  }

  // ─── Open / restore ───

  function resetBuffer() {
    turnLifecycle.invalidate();
    detachBackgroundRun();
    voiceContext++;
    if (abortController) { abortController.abort(); abortController = null; }
    streaming = false;
    messages = [];
    rawMessages = {};
    meta = [];
    systemPrompt = '';
    pendingImages = [];
    queuedMessages = [];
    goal = null;
    clearSaveRetry();
    todos = [];
    pendingQuestion = null;
    pendingArtifactEdits = [];
    openArtifactId = '';
    branches = [];
    editingIndex = -1;
    pendingDeveloperApproval = null;
    developerProject = '';
    developerSpace = '';
    developerExtraSpaces = [];
    developerApprovals = [];
    developerMode = 'ask';
    storedQuestionCallId = '';
    subagents = [];
    serverQueue = [];
    focusedSubagentId = '';
    subagentPickerOpen = false;
    contextTokens = 0;
    completionTokens = 0;
    totalTokens = 0;
    confirmClear = false;
  }

  function storedUsage(data: Record<string, unknown> | undefined): CallUsage | undefined {
    const u = data?.at_usage as CallUsage | undefined;
    if (!u || typeof u.prompt !== 'number') return undefined;
    return {
      prompt: u.prompt, completion: Number(u.completion) || 0,
      ...(Number(u.cache_read) > 0 ? { cache_read: Number(u.cache_read) } : {}),
      ...(Number(u.cache_write) > 0 ? { cache_write: Number(u.cache_write) } : {}),
      ...(typeof u.cost_cents === 'number' ? { cost_cents: u.cost_cents } : {}),
    };
  }

  /** Rebuilds the Context numbers from the usage saved on each assistant row. */
  function restoreContextTotals() {
    let last = 0, completion = 0;
    for (const [i, m] of meta.entries()) {
      if (!m?.usage) continue;
      last = m.compaction ? Math.round(getTextContent(messages[i]?.content ?? '').length / 4) : m.usage.prompt;
      completion += m.usage.completion;
    }
    contextTokens = last;
    completionTokens = completion;
    totalTokens = last + completion;
  }

  function toChatMessage(m: PlaygroundMessage): ChatMessage {
    const data = (m.data ?? {}) as Record<string, any>;
    const msg: ChatMessage = { role: m.role, content: (data.content ?? '') as string | ContentPart[] };
    if (Array.isArray(data.tool_calls)) msg.tool_calls = data.tool_calls as ToolCall[];
    if (typeof data.tool_call_id === 'string') msg.tool_call_id = data.tool_call_id;
    return msg;
  }

  function toMessageData(m: ChatMessage): Record<string, unknown> {
    const data: Record<string, unknown> = { content: m.content };
    if (m.tool_calls) data.tool_calls = m.tool_calls;
    if (m.tool_call_id) data.tool_call_id = m.tool_call_id;
    return data;
  }

  async function openConversation(id: string) {
    if (settingsTimer) { clearTimeout(settingsTimer); settingsTimer = null; void saveSettings(); }
    void defaultsSave.flush();
    toolDiscoveryVersion++;
    resetBuffer();
    const generation = turnLifecycle.generation();
    const current = () => !disposed && turnLifecycle.generation() === generation && conversationId === id;
    conversationId = id;
    scratchSessionId = '';
    conversation = null;
    parentTitle = '';
    historyTruncated = false;
    historyCursor = '';
    loadingOlderHistory = false;
    savedSettings = null;
    historyLoading = false;
    appliedPresetId = '';
    customSetup = null;
    if (!id) {
      legacyMcpUrls = [];
      legacyMcpHeaders = {};
      const setup = newWorkbenchSetup(accountDefaults, models);
      selectedModel = setup.model;
      applySetup(setup);
      // The account setup always asks before shell commands; a start preset
      // (by default the one applied last) replaces it whole, mode included.
      applyStartPreset();
      void discoverTools();
      return;
    }

    historyLoading = true;
    try {
      const c = await getPlaygroundConversation(id);
      if (!current()) return;
      conversation = c;
      systemPrompt = c.system_prompt || '';
      const pair = joinModel(c.provider_key || '', c.model || '');
      if (pair) selectedModel = pair;
      applyConfig(c.config);
      savedSettings = settingsSnapshot();
      mergeConversation(c);

      // Rendering is paged; completions resolve the unseen prefix on the server.
      const res = await listPlaygroundMessages(id, { limit: HISTORY_PAGE_SIZE });
      if (!current()) return;
      const loaded = res.data ?? [];
      historyCursor = res.meta?.next_before ?? '';
      historyTruncated = !!historyCursor;

      messages = loaded.map(toChatMessage);
      todos = latestTodos(messages) ?? [];
      rawMessages = {};
      meta = loaded.map(m => ({ id: m.id, sequence: m.sequence, provider_key: m.provider_key, model: m.model, created_at: m.created_at, imageNames: [], compaction: m.data?.[COMPACTION_FLAG] === true, usage: storedUsage(m.data) }));
      restoreContextTotals();
      if (c.forked_from_id) void loadParentTitle(c.forked_from_id);
      void loadBranches(id);
      void loadSubagents(id, generation);
      seeConversation(id);
      void refreshServerQueue(id);
      void discoverTools();
      scrollToBottom(true);
      if (backgroundAvailable) void attachBackgroundRun(id, generation);
    } catch (e) {
      if (!current()) return;
      addToast(playgroundErrorMessage(e, 'Failed to open conversation'), 'alert');
    } finally {
      if (current()) historyLoading = false;
    }
  }

  async function loadOlderHistory() {
    if (!historyCursor || loadingOlderHistory || streaming || saving || historyLoading) return;
    const id = conversationId, cursor = historyCursor, generation = turnLifecycle.generation();
    loadingOlderHistory = true;
    try {
      const res = await listPlaygroundMessages(id, { limit: HISTORY_PAGE_SIZE, before: cursor });
      if (disposed || generation !== turnLifecycle.generation() || conversationId !== id || streaming || saving) return;
      const previousHeight = chatContainer?.scrollHeight ?? 0;
      const previousTop = chatContainer?.scrollTop ?? 0;
      const known = new Set(meta.map(m => m.id));
      const older = (res.data ?? []).filter(m => !known.has(m.id));
      const hadTodoCall = latestTodos(messages) !== null;
      messages = [...older.map(toChatMessage), ...messages];
      // The newest call wins; older pages matter only when none was loaded yet.
      if (!hadTodoCall) todos = latestTodos(messages) ?? [];
      meta = [...older.map(m => ({ id: m.id, sequence: m.sequence, provider_key: m.provider_key, model: m.model, created_at: m.created_at, imageNames: [], compaction: m.data?.[COMPACTION_FLAG] === true, usage: storedUsage(m.data) })), ...meta];
      rawMessages = Object.fromEntries(Object.entries(rawMessages).map(([key, value]) => [Number(key) + older.length, value]));
      historyCursor = res.meta?.next_before ?? '';
      historyTruncated = !!historyCursor;
      await tick();
      if (conversationId === id && chatContainer) chatContainer.scrollTop = previousTop + chatContainer.scrollHeight - previousHeight;
    } catch (e) {
      if (conversationId === id) addToast(playgroundErrorMessage(e, 'Failed to load older messages'), 'alert');
    } finally {
      if (conversationId === id && generation === turnLifecycle.generation()) loadingOlderHistory = false;
    }
  }

  /** A deleted parent leaves `forked_from_sequence` but drops `forked_from_id`. */
  async function loadParentTitle(id: string) {
    try {
      const parent = await getPlaygroundConversation(id);
      if (conversation?.forked_from_id === id) parentTitle = parent.title?.trim() || 'Untitled conversation';
    } catch {
      parentTitle = '';
    }
  }

  $effect(() => {
    const id = params.id ?? '';
    if (id === routedId) return;
    routedId = id;
    untrack(() => { void openConversation(id); });
  });

  // Move focus into the dialog when it opens: Escape is handled on the panel,
  // so a reader whose focus was still on the page behind it could not close
  // the thing covering the page.
  // Closing gives focus back to where it was when the dialog opened (the
  // composer for /tools and ctrl+,); without this it fell to <body> once the
  // focused panel left the DOM. The composer is the fallback when that
  // element is gone or disabled.
  let workbenchReturnFocus: HTMLElement | null = null;
  let workbenchWasOpen = false;
  $effect(() => {
    if (showWorkbench) {
      if (!workbenchWasOpen) untrack(() => {
        const active = document.activeElement;
        workbenchReturnFocus = active instanceof HTMLElement && active !== document.body ? active : null;
      });
      workbenchWasOpen = true;
      workbenchPanel?.focus();
      return;
    }
    if (!workbenchWasOpen) return;
    workbenchWasOpen = false;
    const target = untrack(() => workbenchReturnFocus);
    workbenchReturnFocus = null;
    tick().then(() => {
      if (target?.isConnected && !(target as HTMLButtonElement).disabled) target.focus();
      else composerInput?.focus();
    });
  });

  $effect(() => {
    if (extensionInspectorTarget) extensionInspectorPanel?.focus();
  });

  // ─── Persistence ───

  async function ensureConversation(seedTitle: string): Promise<string> {
    if (conversationId) return conversationId;
    const generation = turnLifecycle.generation();
    const snapshot = settingsSnapshot();
    const { provider_key, model } = splitModel(selectedModel);
    const created = await createPlaygroundConversation({
      title: playgroundTitleFrom(seedTitle),
      system_prompt: systemPrompt,
      provider_key,
      model,
      config: currentConfig(),
    });
    if (disposed || generation !== turnLifecycle.generation()) throw new DOMException('Chat changed', 'AbortError');
    conversationId = created.id;
    // Claim the route before pushing so the router effect does not reload and
    // discard the in-flight turn.
    routedId = created.id;
    conversation = created;
    savedSettings = snapshot;
    mergeConversation(created);
    push(playgroundRoute(created.id));
    scheduleSettingsSave();
    return created.id;
  }

  /**
   * Append every message this turn produced in one batched call. Failures are
   * non-destructive: the transcript stays in memory with `sequence === null`,
   * so the toolbar retry re-sends exactly the same, still-unsaved messages.
   */
  interface TranscriptScope { id: string; generation: number }
  interface PendingEntry { index: number; input: PlaygroundMessageInput; imageNames: string[] }
  const transcriptWriter = createTranscriptWriter<TranscriptScope, PendingEntry, PlaygroundMessageInput, PlaygroundMessage>({
    current: scope => !disposed && conversationId === scope.id && turnLifecycle.generation() === scope.generation,
    snapshot: () => messages.flatMap((message, index) => meta[index]?.sequence === null && message.role !== 'system' ? [{
      index,
      input: { client_id: meta[index].client_id ?? (meta[index].client_id = crypto.randomUUID()), role: message.role as PlaygroundRole, provider_key: meta[index].provider_key, model: meta[index].model, data: JSON.parse(JSON.stringify({ ...toMessageData(message), ...(meta[index].compaction ? { [COMPACTION_FLAG]: true } : {}), ...(meta[index].usage ? { at_usage: meta[index].usage } : {}) })) },
      imageNames: [...meta[index].imageNames],
    }] : []),
    prepare: async entry => ({ ...entry.input, data: fitTranscriptData(await persistPlaygroundImages(entry.input.data, entry.imageNames, uploadAttachment)) }),
    append: (scope, inputs) => appendPlaygroundMessages(scope.id, inputs),
    adopt: (entry, stored) => {
      // If storage omitted an attachment, the live transcript still has its
      // bytes. Keep sending those rather than silently replacing them by a
      // saved omission descriptor until this conversation is reopened.
      if (meta[entry.index]) meta[entry.index] = { ...meta[entry.index], id: JSON.stringify(stored.data ?? {}).includes('"omitted":true') ? undefined : stored.id, sequence: stored.sequence, created_at: stored.created_at || meta[entry.index].created_at };
    },
    busy: value => { saving = value; },
    batchSize: PLAYGROUND_MESSAGE_BATCH_MAX,
    batchBytes: TRANSCRIPT_BATCH_BYTES,
  });

  // A failed save is retried by itself; until it succeeds, leaving the page asks first.
  // While a turn runs its steps save themselves: a retry then would store the
  // answer that is still being written.
  function retrySave() {
    if (!streaming && !compacting && saveFailures > 0) void persistPending();
  }
  const SAVE_RETRY_MS = [5_000, 15_000, 60_000];
  let saveFailures = 0;
  let saveRetryTimer: ReturnType<typeof setTimeout> | undefined;
  function clearSaveRetry() {
    saveFailures = 0;
    clearTimeout(saveRetryTimer);
    saveRetryTimer = undefined;
  }
  $effect(() => {
    window.addEventListener('online', retrySave);
    const unguard = guardLeaving(() => saveFailures > 0 && unsavedCount > 0 ? 'Some messages of this chat are not saved yet and will be lost. Leave anyway?' : false);
    return () => { window.removeEventListener('online', retrySave); unguard(); clearTimeout(saveRetryTimer); };
  });

  async function persistPending() {
    const scope = { id: conversationId, generation: turnLifecycle.generation() };
    if (!scope.id) return;
    try {
      await transcriptWriter.write(scope);
      if (disposed || turnLifecycle.generation() !== scope.generation) return;
      clearSaveRetry();
      const current = conversations.find(c => c.id === scope.id);
      if (current) mergeConversation({ ...current, updated_at: new Date().toISOString() });
    } catch (e) {
      if (disposed || turnLifecycle.generation() !== scope.generation) return;
      // Every step saves, so report an ongoing failure once.
      if (saveFailures === 0) addToast(`${playgroundErrorMessage(e, 'Failed to save messages')}. They are kept in this page and saving is retried.`, 'alert');
      clearTimeout(saveRetryTimer);
      saveRetryTimer = setTimeout(retrySave, SAVE_RETRY_MS[Math.min(saveFailures, SAVE_RETRY_MS.length - 1)]);
      saveFailures++;
    }
  }

  /**
   * Keep the first `keep` messages, and drop the stored tail to match. With
   * `archive` the stored tail becomes a branch instead of being deleted.
   */
  async function truncateFrom(keep: number, archive = false) {
    const generation = turnLifecycle.generation();
    const removed = meta.slice(keep).map(m => m.sequence).filter((s): s is number => s !== null);
    messages = messages.slice(0, keep);
    meta = meta.slice(0, keep);
    // Retry/edit drops later todo_write calls; show the list as of what remains.
    const remainingTodos = latestTodos(messages);
    if (remainingTodos || !historyTruncated) todos = remainingTodos ?? [];
    // Clearing also deletes the older messages this page has not loaded.
    const clearAll = keep === 0 && !archive;
    if (!conversationId || (removed.length === 0 && !(clearAll && historyTruncated))) return;
    const id = conversationId;
    try {
      await truncatePlaygroundMessages(id, clearAll ? 1 : removed.reduce((a, b) => Math.min(a, b)), archive);
      if (clearAll && conversationId === id) { historyTruncated = false; historyCursor = ''; }
      if (disposed || turnLifecycle.generation() !== generation) return;
      void loadBranches(id);
    } catch (e) {
      if (disposed || turnLifecycle.generation() !== generation) return;
      addToast(playgroundErrorMessage(e, 'Failed to trim stored history'), 'alert');
    }
  }

  // ─── Branches ───

  let branches = $state<PlaygroundBranch[]>([]);
  let switchingBranch = $state(false);

  async function loadBranches(id: string) {
    try {
      const list = await listPlaygroundBranches(id);
      if (!disposed && conversationId === id) branches = list;
    } catch {
      // Navigation between answers is optional; the transcript still works.
    }
  }

  function branchNav(index: number) {
    return branchPosition(branches, meta[index]?.sequence, meta[index]?.created_at ?? '');
  }

  /** Swap in another answer (or version of an edited message) at `index`. */
  async function switchBranch(index: number, step: number) {
    const position = branchNav(index);
    const target = position ? branchTarget(position, step) : '';
    if (!target || !conversationId || streaming || saving || switchingBranch || unsavedCount > 0) return;
    const id = conversationId, generation = turnLifecycle.generation();
    const previousTop = chatContainer?.scrollTop ?? 0;
    switchingBranch = true;
    try {
      await activatePlaygroundBranch(id, target);
      const [res, list] = await Promise.all([listPlaygroundMessages(id, { limit: HISTORY_PAGE_SIZE }), listPlaygroundBranches(id)]);
      if (disposed || generation !== turnLifecycle.generation() || conversationId !== id) return;
      const loaded = res.data ?? [];
      historyCursor = res.meta?.next_before ?? '';
      historyTruncated = !!historyCursor;
      messages = loaded.map(toChatMessage);
      meta = loaded.map(m => ({ id: m.id, sequence: m.sequence, provider_key: m.provider_key, model: m.model, created_at: m.created_at, imageNames: [], compaction: m.data?.[COMPACTION_FLAG] === true, usage: storedUsage(m.data) }));
      restoreContextTotals();
      rawMessages = {};
      todos = latestTodos(messages) ?? [];
      branches = list;
      pendingArtifactEdits = [];
      if (openArtifactId && !collectArtifacts(messages).has(openArtifactId)) openArtifactId = '';
      await tick();
      if (chatContainer) chatContainer.scrollTop = previousTop;
    } catch (e) {
      if (disposed || generation !== turnLifecycle.generation()) return;
      addToast(playgroundErrorMessage(e, 'Failed to switch to that version'), 'alert');
    } finally {
      switchingBranch = false;
    }
  }

  async function forkFrom(index: number) {
    const sequence = meta[index]?.sequence;
    if (!conversationId || sequence === null || sequence === undefined) return;
    try {
      const forked = await forkPlaygroundConversation(conversationId, sequence);
      mergeConversation(forked);
      push(playgroundRoute(forked.id));
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Failed to fork conversation'), 'alert');
    }
  }

  onDestroy(() => {
    storeNavbar.chatPanels = null;
    clearTimeout(activityTimer);
    readAloud.stop();
    detachBackgroundRun();
    if (scrollIndicatorTimer) clearTimeout(scrollIndicatorTimer);
    clearTimeout(searchTimer);
    searchGeneration++;
    turnLifecycle.invalidate();
    abortController?.abort();
    disposed = true;
    toolDiscoveryVersion++;
    void defaultsSave.flush();
    if (confirmClearTimer) clearTimeout(confirmClearTimer);
    if (settingsTimer) { clearTimeout(settingsTimer); settingsTimer = null; void saveSettings(); }
    extensionUnsubscribe?.();
    extensionBridge?.dispose();
    extensionBridge = null;
    cacheWarmer.destroy();
    warmController?.abort();
  });

  // ─── Load providers/models ───

  async function loadInfo() {
    loading = true;
    try {
      const info = await getInfo();

      // Build full model list: provider_key/model
      const allModels: string[] = [];
      const groups: Array<{ label: string; models: string[] }> = [];
      const reasoning: typeof providerReasoning = {};
      for (const p of info.providers ?? []) {
        const reference = p.reference || p.key;
        reasoning[reference] = { type: p.type, efforts: p.reasoning_efforts, capabilities: p.model_capabilities, contextWindows: p.context_windows };
        const providerModels: string[] = [];
        if (p.models && p.models.length > 0) {
          for (const m of p.models) {
            providerModels.push(`${reference}/${m}`);
          }
        } else if (p.default_model) {
          providerModels.push(`${reference}/${p.default_model}`);
        }
        if (providerModels.length > 0) {
          const scope = p.scope ? ` · ${p.scope[0].toUpperCase()}${p.scope.slice(1)}` : '';
          groups.push({ label: `${p.key}${scope}`, models: providerModels });
          allModels.push(...providerModels);
        }
      }
      allModels.sort((a, b) => a.localeCompare(b));
      serverModelGroups = groups.sort((a, b) => a.label.localeCompare(b.label));
      serverModels = allModels;
      rebuildModelOptions();
      providerReasoning = reasoning;
      speechProviders = (info.providers ?? []).map(p => ({ key: p.key, reference: p.reference, type: p.type, auth_type: p.auth_type }));
      if (models.length > 0 && !selectedModel) {
        selectedModel = models[0];
      }
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to load provider info', 'alert');
    } finally {
      loading = false;
    }
  }

  async function loadSkills() {
    try {
      const res = await listSkills();
      skills = res.data ?? [];
    } catch {
      // Skills may not be available
    }
  }

  async function loadBuiltinTools() {
    try {
      const res = await listBuiltinTools(true);
      builtinTools = res.tools ?? [];
    } catch {
      // Built-in tools endpoint may not be available
    }
  }

  async function loadMCPSets() {
    try {
      const res = await listMCPSets({ _limit: 500 });
      availableMCPSets = res.data ?? [];
    } catch {
      // MCP sets may not be available
    }
  }

  /**
   * The account's saved starting point. It seeds a NEW conversation only — an
   * opened conversation carries its own config, and overwriting that with a
   * preset would silently rewrite saved history. Applied after the model list
   * resolves so a stale model is not selected.
   */
  async function loadDefaults(revision: number) {
    try {
      const prefs = await getPlaygroundDefaults();
      if (disposed) return;
      defaultsLoaded = true;
      // A late read must not undo selections made while the page was loading.
      if (revision !== setupRevision) {
        defaultsSave.schedule(accountDefaults);
        return;
      }
      accountDefaults = normalizeWorkbenchSetup(prefs, FRONTEND_TOOL_NAMES);
      if (conversationId || params.id) return;
      applySetup(accountDefaults);
      applyDeveloperLink();
    } catch {
      // A deployment without preference storage simply has no preset.
    } finally {
      if (!disposed && !conversationId && !params.id) void discoverTools();
    }
  }

  /**
   * Remembers the current selection for the next new conversation. Debounced
   * and best-effort: this is a convenience, never a precondition for chatting,
   * so a failure is silent rather than a toast on every toggle.
   */
  function saveDefaults() {
    setupRevision++;
    accountDefaults = currentSetup();
    if (!defaultsLoaded) return;
    defaultsSave.schedule(accountDefaults);
  }

  function workbenchChanged() {
    scheduleSettingsSave();
    saveDefaults();
  }

  // ─── Named presets ───

  // ─── Slash commands ───

  let personalCommands = $state<ChatCommand[]>([]);
  let workspaceCommands = $state<ChatCommand[]>([]);
  /** Personal commands win a name clash, as the more specific choice. */
  let customCommands = $derived.by(() => {
    const seen = new Set(personalCommands.map(c => c.name));
    return [...personalCommands, ...workspaceCommands.filter(c => !seen.has(c.name))];
  });

  async function loadCommands() {
    const [personal, workspace] = await Promise.allSettled([listChatCommands(), listWorkspaceChatCommands()]);
    if (personal.status === 'fulfilled') personalCommands = personal.value;
    if (workspace.status === 'fulfilled') workspaceCommands = workspace.value;
  }

  async function loadPresets() {
    const [personal, workspace] = await Promise.allSettled([listChatPresets(), listWorkspaceChatPresets()]);
    if (personal.status === 'fulfilled') personalPresets = personal.value;
    if (workspace.status === 'fulfilled') workspacePresets = workspace.value;
  }

  /** The current workbench state in preset form. */
  function currentSetup(): WorkbenchSetup {
    return normalizeWorkbenchSetup({
      model: selectedModel,
      reasoning_effort: reasoningEffort,
      system_prompt: systemPrompt,
      mcp_sets: [...selectedMCPSetNames],
      skills: [...selectedSkillNames],
      builtin_tools: [...enabledBuiltinTools],
      frontend_tools: [...enabledFrontendTools],
      mcp_code_mode: mcpCodeMode,
      developer_tools: developerTools,
      developer_mcp: selectedDeveloperMCP,
      local_mcp: selectedLocalMCP,
      developer_mode: developerMode,
      developer_space: developerSpace,
      developer_spaces: [...developerExtraSpaces],
      background: backgroundMode,
      max_iterations: maxIterations,
    });
  }

  function presetMatchesCurrent(preset: ChatPreset): boolean {
    const setup = normalizeWorkbenchSetup(preset, FRONTEND_TOOL_NAMES);
    // Compared as applied: spaces the reader does not have fall back.
    if (setup.developer_tools) {
      const owned = ownedDeveloperSpaces(setup, developerSpaces);
      setup.developer_space = owned.space;
      setup.developer_spaces = owned.extra;
    }
    return workbenchSetupsEqual(setup, currentSetup());
  }

  /**
   * The preset the current setup actually is. A name that kept claiming a
   * preset after the reader changed a tool would describe state that is no
   * longer there, so divergence reports "no preset" rather than a stale name.
   */
  const activePresetId = $derived.by(() => {
    const preset = presets.find(p => p.id === appliedPresetId);

    return preset && presetMatchesCurrent(preset) ? preset.id : '';
  });

  /**
   * The applied preset the reader has since changed — the one "Save changes"
   * overwrites and "Discard" returns to. Reported separately from the active
   * one, so clicking the preset is never the only way back to its name.
   */
  const modifiedPreset = $derived.by(() => {
    if (!appliedPresetId || activePresetId) return undefined;

    return presets.find(p => p.id === appliedPresetId);
  });

  /** The entry the name box addresses — what Overwrite and Delete act on. */
  const draftPreset = $derived.by(() => {
    const name = presetDraftName.trim().toLowerCase();
    const source = presetSaveScope === 'workspace' ? workspacePresets : personalPresets;

    return name ? source.find(p => p.name.toLowerCase() === name) : undefined;
  });

  /**
   * Applies a saved setup to the conversation in front of the reader. The
   * transcript is untouched; only the setup changes, and the conversation's
   * own stored config is updated to match so a reload keeps it.
   */
  function applyPreset(id: string, confirmDiscard = true) {
    const preset = presets.find(p => p.id === id);
    if (!preset) {
      // "No preset" is a state, not an action: it reports that the setup
      // matches nothing saved, and must not wipe the reader's selections.
      appliedPresetId = '';

      return;
    }

    // Re-applying the preset being edited would throw the edits away. Cycling
    // has already kept them as the unsaved stop, so it does not ask.
    if (confirmDiscard && modifiedPreset?.id === preset.id
      && !confirm(`Discard your changes to "${preset.name}" and reload the saved preset?${preset.can_edit ? ' Use "Save changes" to keep them instead.' : ''}`)) {
      return;
    }

    // Leaving a setup that matches no saved preset: keep it so it can be restored.
    if (!presets.some(presetMatchesCurrent)) customSetup = currentSetup();

    // A missing model is named rather than silently replacing the current one.
    if (preset.model && !models.includes(preset.model)) {
      addToast(`"${preset.name}" names the model ${preset.model}, which this workspace does not offer — kept ${selectedModel}.`, 'warn');
    } else if (preset.model) {
      selectedModel = preset.model;
    }

    applySetup(normalizeWorkbenchSetup(preset, FRONTEND_TOOL_NAMES));

    appliedPresetId = preset.id;
    if (preset.scope === 'workspace' && !preset.can_edit) {
      // Applying a teammate's preset never points Overwrite/Delete at their
      // record. Start a personal copy with a distinct name; the reader may
      // switch the target to Workspace before saving it as another shared one.
      presetSaveScope = 'personal';
      presetDraftName = `${preset.name} copy`;
    } else {
      presetSaveScope = preset.scope;
      presetDraftName = preset.name;
    }
    void refreshTools();
    scheduleSettingsSave();
    rememberLastPreset(preset.id);
  }

  /** Whether the current setup is the captured unsaved one. */
  let onCustomSetup = $derived(!!customSetup && !activePresetId && workbenchSetupsEqual(customSetup, currentSetup()));

  /** Returns to the unsaved setup the reader had before applying a preset. */
  function restoreCustomSetup() {
    if (!customSetup) return;
    applySetup(customSetup);
    appliedPresetId = '';
    void refreshTools();
    scheduleSettingsSave();
    // Going back to an unsaved setup on purpose: the next chat starts from
    // the account setup, which already remembers these selections.
    rememberLastPreset('');
  }

  // ─── Which preset a new chat starts with ───

  async function loadStartPreset() {
    try {
      const loaded = await getChatStartPreset();
      if (disposed) return;
      startPreset = loaded;
      startPresetLoaded = true;
    } catch {
      // Without the preference a new chat starts from the account setup.
    }
  }

  function writeStartPreset(next: ChatStartPreset) {
    startPreset = next;
    if (!startPresetLoaded) return;
    void saveChatStartPreset(next).catch(() => {});
  }

  /** Records the preset applied last; best-effort like the account setup. */
  function rememberLastPreset(id: string) {
    if ((startPreset.last_preset_id ?? '') === id) return;
    writeStartPreset({ ...startPreset, last_preset_id: id || undefined });
  }

  /** The preset a new chat should start with, if it still exists. */
  function startingPreset(): ChatPreset | undefined {
    if (startPreset.mode === 'default') return undefined;
    const id = startPreset.mode === 'preset' ? startPreset.preset_id : startPreset.last_preset_id;
    return id ? presets.find(p => p.id === id) : undefined;
  }

  /**
   * Starts the new chat in front of the reader with its start preset. The
   * preset applies whole, including its shell approval mode — the composer
   * shows that mode in red when it allows everything. Returns whether a
   * preset was applied.
   */
  function applyStartPreset(): boolean {
    const preset = startingPreset();
    if (!preset) return false;
    if (preset.model && models.includes(preset.model)) selectedModel = preset.model;
    applySetup(normalizeWorkbenchSetup(preset, FRONTEND_TOOL_NAMES));
    appliedPresetId = preset.id;
    if (preset.scope === 'workspace' && !preset.can_edit) {
      presetSaveScope = 'personal';
      presetDraftName = `${preset.name} copy`;
    } else {
      presetSaveScope = preset.scope;
      presetDraftName = preset.name;
    }
    return true;
  }

  /** The workbench picker's value: 'last', 'default' or 'preset:<id>'. */
  let startPresetChoice = $derived(startPreset.mode === 'preset' && startPreset.preset_id ? `preset:${startPreset.preset_id}` : startPreset.mode);
  let lastPresetName = $derived(presets.find(p => p.id === startPreset.last_preset_id)?.name ?? '');

  function chooseStartPreset(value: string) {
    if (value.startsWith('preset:')) {
      writeStartPreset({ ...startPreset, mode: 'preset', preset_id: value.slice('preset:'.length) });
    } else {
      writeStartPreset({ ...startPreset, mode: value === 'default' ? 'default' : 'last', preset_id: undefined });
    }
  }

  /**
   * Saves the current setup under the typed name. An existing name overwrites
   * that entry rather than adding a second one the reader cannot tell apart —
   * the server refuses duplicates case-insensitively anyway.
   */
  async function savePreset() {
    const name = presetDraftName.trim();
    if (!name || presetSaving) return;

    const existing = draftPreset;
    if (existing && !existing.can_edit) {
      addToast('Only the person who shared this workspace preset can overwrite it. Choose a new name to save a copy.', 'warn');
      return;
    }
    await writePreset(presetSaveScope, name, existing);
  }

  /**
   * Overwrites the applied preset with the current setup under its own name
   * and scope, whatever the name box says — the "I changed it, keep it" path.
   */
  async function saveChangesToPreset() {
    const preset = modifiedPreset;
    if (!preset || !preset.can_edit || presetSaving) return;
    await writePreset(preset.scope, preset.name, preset);
    if (activePresetId === preset.id) {
      presetSaveScope = preset.scope;
      presetDraftName = preset.name;
      addToast(`Saved your changes to "${preset.name}".`, 'info');
    }
  }

  async function writePreset(scope: 'personal' | 'workspace', name: string, existing: ChatPreset | undefined) {
    presetSaving = true;
    try {
      if (scope === 'workspace') {
        const entry = existing
          ? await updateWorkspaceChatPreset(existing.id, { name, ...currentSetup() })
          : await createWorkspaceChatPreset({ name, ...currentSetup() });
        workspacePresets = existing
          ? workspacePresets.map(p => (p.id === entry.id ? entry : p))
          : [...workspacePresets, entry];
        appliedPresetId = entry.id;
      } else {
        const entry: ChatPreset = {
          id: existing?.id ?? '', name, ...currentSetup(), scope: 'personal', can_edit: true,
        };
        const next = existing
          ? personalPresets.map(p => (p.id === existing.id ? entry : p))
          : [...personalPresets, entry];
        personalPresets = await saveChatPresets(next);
        appliedPresetId = personalPresets.find(p => p.name.toLowerCase() === name.toLowerCase())?.id ?? '';
      }
      scheduleSettingsSave();
      if (appliedPresetId) rememberLastPreset(appliedPresetId);
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Failed to save the preset'), 'alert');
    } finally {
      presetSaving = false;
    }
  }

  /** Returns to the applied preset as saved, dropping the changes made since. */
  function discardPresetChanges() {
    const preset = modifiedPreset;
    if (!preset) return;
    applySetup(normalizeWorkbenchSetup(preset, FRONTEND_TOOL_NAMES));
    appliedPresetId = preset.id;
    void refreshTools();
    scheduleSettingsSave();
  }

  /** Deleting a preset removes a saved setup, never the current selections. */
  async function deletePreset(preset: ChatPreset) {
    if (!preset.id || presetSaving || !preset.can_edit) return;

    presetSaving = true;
    try {
      if (preset.scope === 'workspace') {
        await deleteWorkspaceChatPreset(preset.id);
        workspacePresets = workspacePresets.filter(p => p.id !== preset.id);
      } else {
        personalPresets = await saveChatPresets(personalPresets.filter(p => p.id !== preset.id));
      }
      if (appliedPresetId === preset.id) appliedPresetId = '';
      // A start choice naming the deleted preset falls back to "last used".
      if (startPreset.preset_id === preset.id || startPreset.last_preset_id === preset.id) {
        writeStartPreset({
          mode: startPreset.preset_id === preset.id ? 'last' : startPreset.mode,
          preset_id: startPreset.preset_id === preset.id ? undefined : startPreset.preset_id,
          last_preset_id: startPreset.last_preset_id === preset.id ? undefined : startPreset.last_preset_id,
        });
      }
      presetDraftName = '';
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Failed to delete the preset'), 'alert');
    } finally {
      presetSaving = false;
    }
  }

  /**
   * Developer Spaces links here as #/chats?developer=1&project=<folder>: a new
   * chat with the Developer Space tools on and that project selected. Only a
   * new chat takes it; an opened conversation keeps its own setup.
   */
  function applyDeveloperLink() {
    const query = new URLSearchParams(router.querystring || '');
    if (query.get('developer') !== '1' || !developerAvailable) return;
    developerTools = true;
    developerProject = query.get('project') ?? '';
    developerSpace = query.get('space') ?? '';
  }

  // Defaults are applied after the model list so a saved model can be matched
  // against what this deployment actually offers.
  // The history list goes first: the catalog requests below may wait on slow
  // MCP upstreams and must not hold the browser's connections ahead of it.
  loadConversations();
  void pollActivity();
  const initialSetupRevision = setupRevision;
  const presetsReady = Promise.all([loadPresets(), loadStartPreset()]);
  loadInfo()
    .then(() => loadDefaults(initialSetupRevision))
    .then(() => presetsReady)
    .then(() => {
      // A page opened on a new chat starts with its start preset, unless the
      // reader already changed something while it was loading.
      if (disposed || conversationId || params.id || appliedPresetId || setupRevision !== initialSetupRevision) return;
      if (!applyStartPreset()) return;
      applyDeveloperLink();
      void discoverTools();
    });
  loadLocalProviders();
  loadCommands();
  const catalogsReady = Promise.all([loadSkills(), loadBuiltinTools(), loadMCPSets(), loadLocalServers()]);

  // ─── Scroll ───

  let followLatest = true;
  let lastScrollTop = 0;
  let chatContent: HTMLDivElement | undefined = $state();
  let awayFromLatest = $state(false);
  let scrollIndicatorVisible = $state(false);
  let scrollThumbHeight = $state(0);
  let scrollThumbTop = $state(0);
  let scrollIndicatorTimer: ReturnType<typeof setTimeout> | undefined;

  function updateScrollPosition() {
    if (!chatContainer) return;
    const { scrollTop, scrollHeight, clientHeight } = chatContainer;
    const range = Math.max(0, scrollHeight - clientHeight);
    awayFromLatest = range - scrollTop > 24;
    scrollThumbHeight = range > 0 ? Math.min(clientHeight, Math.max(28, clientHeight * clientHeight / scrollHeight)) : 0;
    scrollThumbTop = range > 0 ? Math.max(0, Math.min(1, scrollTop / range)) * (clientHeight - scrollThumbHeight) : 0;
  }

  // Only a reader moving *up* stops following. Programmatic scrolls only move
  // down, and content growing between our scroll and its event (streaming
  // deltas, late images) must not be mistaken for the reader leaving the end.
  function handleChatScroll() {
    if (!chatContainer) return;
    const top = chatContainer.scrollTop;
    const distance = chatContainer.scrollHeight - top - chatContainer.clientHeight;
    if (distance <= 24) followLatest = true;
    else if (top < lastScrollTop - 1) followLatest = false;
    lastScrollTop = top;
    updateScrollPosition();
    scrollIndicatorVisible = true;
    if (scrollIndicatorTimer) clearTimeout(scrollIndicatorTimer);
    scrollIndicatorTimer = setTimeout(() => { scrollIndicatorVisible = false; }, 700);
  }

  function scrollToBottom(force = false) {
    if (force) followLatest = true;
    if (chatContainer && followLatest) {
      requestAnimationFrame(() => {
        // Recheck: the reader may have scrolled up since this frame was queued.
        if (chatContainer && followLatest) chatContainer.scrollTop = chatContainer.scrollHeight;
        updateScrollPosition();
      });
    }
  }

  // Content also grows without a delta (images loading, Markdown/diagrams
  // rendering, tool cards); keep the end in view while following. The
  // viewport shrinks too when the composer area grows (queue, notices,
  // multi-line input), which changes no content size but hides the end.
  $effect(() => {
    if (!chatContent || !chatContainer) return;
    const observer = new ResizeObserver(() => {
      if (chatContainer && followLatest) chatContainer.scrollTop = chatContainer.scrollHeight;
      updateScrollPosition();
    });
    observer.observe(chatContent);
    observer.observe(chatContainer);
    return () => observer.disconnect();
  });

  // ─── Image handling ───

  function readFileAsDataURL(file: File): Promise<string> {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result as string);
      reader.onerror = () => reject(new Error('Failed to read file'));
      reader.readAsDataURL(file);
    });
  }

  /** Per-file cap. The request goes through the gateway body limit too. */
  const ATTACHMENT_MAX_BYTES = 20 * 1024 * 1024;
  const TEXT_ATTACHMENT_MAX_BYTES = 512 * 1024;

  async function addImageFiles(files: FileList | File[]) {
    for (const original of files) {
      // Large photos are shrunk before attaching (2000px, ~5 MiB base64).
      const file = attachmentModality(original.name, original.type) === 'image' ? await attachableFile(original) : original;
      const modality = attachmentModality(file.name, file.type);
      const refusal = attachmentRefusal({ name: file.name, modality }, acceptedInputs);
      if (modality === null) {
        addToast(refusal, 'alert');
        continue;
      }
      if (file.size > (modality === 'text' ? TEXT_ATTACHMENT_MAX_BYTES : ATTACHMENT_MAX_BYTES)) {
        addToast(`"${file.name}" is too large to attach (${formatFileSize(file.size)}).`, 'alert');
        continue;
      }
      if (refusal) addToast(refusal, 'warn');
      try {
        const dataUrl = await readFileAsDataURL(file);
        const text = modality === 'text' ? await file.text() : undefined;
        pendingImages = [...pendingImages, { name: file.name, mime: file.type || 'application/octet-stream', modality, dataUrl, text, size: file.size }];
      } catch {
        addToast(`Failed to read "${file.name}"`, 'alert');
      }
    }
  }

  function removeImage(index: number) {
    pendingImages = pendingImages.filter((_, i) => i !== index);
  }

  function handlePaste(e: ClipboardEvent) {
    const items = e.clipboardData?.items;
    if (!items) return;

    const imageFiles: File[] = [];
    for (const item of items) {
      if (item.kind === 'file') {
        const file = item.getAsFile();
        if (file) imageFiles.push(file);
      }
    }
    if (imageFiles.length > 0) {
      e.preventDefault();
      addImageFiles(imageFiles);
      return;
    }
    if (composerInput) {
      const value = pasted.paste(e, composerInput);
      if (value !== null) userInput = value;
    }
  }

  function handleFilePick(e: Event) {
    const input = e.target as HTMLInputElement;
    if (input.files && input.files.length > 0) {
      addImageFiles(input.files);
      input.value = '';
    }
  }

  function handleDragOver(e: DragEvent) {
    e.preventDefault();
    dragging = true;
  }

  function handleDragLeave(e: DragEvent) {
    e.preventDefault();
    dragging = false;
  }

  function handleDrop(e: DragEvent) {
    e.preventDefault();
    dragging = false;
    if (e.dataTransfer?.files) {
      addImageFiles(e.dataTransfer.files);
    }
  }

  // ─── Tools Management ───

  /** Drops the saved direct-MCP record once the user has acknowledged it. */
  function dismissLegacyMcpUrls() {
    legacyMcpUrls = [];
    legacyMcpHeaders = {};
    scheduleSettingsSave();
  }

  /** Back to what a fresh account starts with: `whoami` and the assistant tools. */
  function clearAllToolSelections() {
    const initial = initialWorkbenchSetup(FRONTEND_TOOL_NAMES);
    selectedMCPSetNames = [];
    mcpCodeMode = initial.mcp_code_mode;
    developerTools = false;
    selectedDeveloperMCP = [];
    selectedLocalMCP = [];
    selectedSkillNames = [];
    enabledBuiltinTools = [...initial.builtin_tools];
    enabledFrontendTools = [...initial.frontend_tools];
    showTodoPanel = enabledFrontendTools.includes('todo_write') || enabledFrontendTools.includes('todo_read');
    refreshTools();
  }

  function toggleSkill(skillName: string) {
    if (selectedSkillNames.includes(skillName)) {
      selectedSkillNames = selectedSkillNames.filter(s => s !== skillName);
    } else {
      selectedSkillNames = [...selectedSkillNames, skillName];
    }
    refreshTools();
  }

  function toggleMCPSet(setName: string) {
    if (selectedMCPSetNames.includes(setName)) {
      selectedMCPSetNames = selectedMCPSetNames.filter(s => s !== setName);
    } else {
      selectedMCPSetNames = [...selectedMCPSetNames, setName];
    }
    refreshTools();
  }

  function toggleFrontendTool(toolName: string) {
    if (enabledFrontendTools.includes(toolName)) {
      enabledFrontendTools = enabledFrontendTools.filter(t => t !== toolName);
    } else {
      enabledFrontendTools = [...enabledFrontendTools, toolName];
    }
    // Show todo panel automatically when todo tools are enabled
    if (toolName === 'todo_write' || toolName === 'todo_read') {
      showTodoPanel = enabledFrontendTools.includes('todo_write') || enabledFrontendTools.includes('todo_read');
    }
    refreshTools();
  }

  /**
   * Lists a local server's tools and records why it failed when it did.
   *
   * A browser reports a refused connection and a refused cross-origin request
   * identically, so the recorded hint names the headers the MCP server has to
   * return rather than repeating "failed to fetch", which the reader cannot
   * act on.
   */
  function discoverLocalTools(server: LocalMCPServer): Promise<LocalMCPTool[]> {
    // Toggling another tool source re-runs discovery; a server is not dialled
    // again (nor its failure re-reported) until it is edited, disabled,
    // re-approved or retried — those paths call forgetLocalClient.
    let pending = localToolCache.get(server.id);
    if (!pending) {
      pending = dialLocalTools(server);
      localToolCache.set(server.id, pending);
    }
    return pending;
  }

  async function dialLocalTools(server: LocalMCPServer): Promise<LocalMCPTool[]> {
    localStatus = { ...localStatus, [server.id]: { tools: [], error: '', hint: '', busy: true } };
    try {
      const client = await localClientFor(server);
      const tools = await client.listTools();
      localStatus = {
        ...localStatus,
        [server.id]: { tools: tools.map(t => t.name), error: '', hint: '', busy: false },
      };

      return tools;
    } catch (e: any) {
      const failed = localToolCache.get(server.id);
      forgetLocalClient(server);
      // Keep the failure cached; forgetLocalClient dropped it with the client.
      if (failed) localToolCache.set(server.id, failed);
      localStatus = {
        ...localStatus,
        [server.id]: { tools: [], error: e?.message || 'could not be reached', hint: e?.hint || '', busy: false },
      };
      throw e;
    }
  }

  /** Reconnects one local MCP server (the retry action next to a failure). */
  function retryLocalServer(server: LocalMCPServer) {
    forgetLocalClient(server);
    void discoverTools();
  }

  /** Discover tools from MCP sets, enabled builtins, and frontend tools. Build the dispatch map. */
  let toolDiscoveryVersion = 0;
  // Per-page caches of discovered tool lists. Selecting one source must not
  // reconnect every other selected MCP set or local server. Failures are
  // cached too, so a broken server is not re-dialled (and re-reported) on
  // every click; the Retry action next to the failure clears its entry.
  const mcpSetToolCache = new Map<string, Promise<MCPSetToolsResult>>();
  const localToolCache = new Map<string, Promise<LocalMCPTool[]>>();

  function mcpSetTools(setName: string): Promise<MCPSetToolsResult> {
    let pending = mcpSetToolCache.get(setName);
    if (!pending) {
      pending = listMCPSetTools(setName);
      mcpSetToolCache.set(setName, pending);
    }
    return pending;
  }

  /** Reconnects one MCP set (the retry action next to a failure). */
  function retryMCPSet(setName: string) {
    mcpSetToolCache.delete(setName);
    void discoverTools();
  }

  function refreshTools() {
    workbenchChanged();
    return discoverTools();
  }

  /**
   * Reloads the workbench catalogues — MCP sets, skills, server tools and
   * local MCP servers — and rediscovers the selected tools, so a source added
   * or changed elsewhere shows up without reloading the page. Selections are
   * kept; the per-page tool caches are cleared so selected sources reconnect.
   */
  let refreshingCatalogs = $state(false);
  async function refreshCatalogs() {
    if (refreshingCatalogs) return;
    refreshingCatalogs = true;
    try {
      for (const server of localServers) forgetLocalClient(server);
      await Promise.all([loadSkills(), loadBuiltinTools(), loadMCPSets(), loadLocalServers(), developerAvailable && loadDeveloperSpaces()]);
      if (disposed) return;
      mcpSetToolCache.clear();
      localToolCache.clear();
      mcpSetStatus = {};
      await discoverTools();
    } finally {
      refreshingCatalogs = false;
    }
  }

  async function discoverTools() {
    const version = ++toolDiscoveryVersion;
    loadingTools = true;
    await catalogsReady;
    if (disposed || version !== toolDiscoveryVersion) return;
    const selections = {
      mcp_sets: selectedMCPSetNames,
      skills: selectedSkillNames,
      builtin_tools: enabledBuiltinTools,
      mcp_code_mode: mcpCodeMode,
    };
    // In MCP code mode the sets' tools are collected here and offered through
    // code_execute instead of being listed one by one.
    const hiddenMCPTools: ToolDefinition[] = [];
    const newPromptCommands: MCPPromptCommand[] = [];
    const frontendTools = [...enabledFrontendTools];
    const newTools: ToolDefinition[] = [];
    const newSourceMap: Record<string, ToolSource> = {};
    const newSkillPrompts: string[] = [];

    try {
      // Tools come from installation-registered sources only. Direct MCP URLs
      // are no longer discovered here — register the server as an MCP set so it
      // carries credentials and execution admission with it.

      // 2. Discover MCP Set tools (server-side resolution). All sets are
      // requested at once; already discovered sets come from the cache.
      const freshSets = new Set<string>();
      const setRequests = selections.mcp_sets.map(setName => {
        if (!mcpSetToolCache.has(setName)) {
          freshSets.add(setName);
          mcpSetStatus = { ...mcpSetStatus, [setName]: { tools: [], warnings: [], error: '', busy: true } };
        }
        const request = mcpSetTools(setName);
        request.catch(() => {});
        return request;
      });
      const listedSets: { setName: string; tools: MCPSetToolsResult['tools'] }[] = [];
      for (const [i, setName] of selections.mcp_sets.entries()) {
        try {
          const res = await setRequests[i];
          if (version !== toolDiscoveryVersion) return;
          mcpSetStatus = {
            ...mcpSetStatus,
            [setName]: {
              tools: (res.tools ?? []).map(tool => tool.name),
              warnings: res.warnings ?? [],
              error: '',
              busy: false,
            },
          };
          if (res.instructions) newSkillPrompts.push(res.instructions);
          for (const p of res.prompts ?? []) newPromptCommands.push({ set: setName, server: p.server, name: p.name, description: p.title || p.description, arguments: p.arguments });
          listedSets.push({ setName, tools: res.tools ?? [] });
        } catch (e: any) {
          if (version !== toolDiscoveryVersion) return;
          const message = e?.response?.data?.message || e.message || 'failed to discover tools';
          mcpSetStatus = { ...mcpSetStatus, [setName]: { tools: [], warnings: [], error: message, busy: false } };
          if (freshSets.has(setName)) addToast(`MCP Set "${setName}": ${message}`, 'alert');
        }
      }
      // A tool name two sets serve is exposed as <set>__<tool> for every
      // copy, each calling its own set (mcpSetToolNames). code_execute
      // names the page's sets the same way on the server.
      const setToolNames = mcpSetToolNames(listedSets);
      for (const { setName, tools } of listedSets) {
        for (const t of tools) {
          const exposed = setToolNames.get(setName)?.get(t.name) ?? t.name;
          if (newSourceMap[exposed]) continue;
          const source: ToolSource = { type: 'mcpset', mcpSetName: setName, ...(exposed !== t.name ? { mcpToolName: t.name } : {}), ...(t.annotations?.readOnlyHint === true ? { readOnly: true } : {}) };
          const def: ToolDefinition = { type: 'function', function: { name: exposed, description: t.description, parameters: t.inputSchema || { type: 'object', properties: {} } } };
          newSourceMap[exposed] = source;
          if (selections.mcp_code_mode && !MCP_FEATURE_TOOLS.has(t.name)) {
            hiddenMCPTools.push(def);
            continue;
          }
          newTools.push(def);
        }
      }

      // 3. Load documentation skill instructions. Skills never register tools,
      // except agent-bound (context: fork) skills: those run their agent on the
      // server through load_skill — the same tool and arguments the Sessions
      // loop uses, so a skill behaves the same wherever it is selected.
      const agentSkills: Skill[] = [];
      for (const skillName of selections.skills) {
        const skill = skills.find(s => s.name === skillName);
        if (!skill) continue;

        if (skill.context === 'fork' && skill.agent) {
          agentSkills.push(skill);
          continue;
        }
        if (skill.system_prompt) {
          newSkillPrompts.push(skill.system_prompt);
        }

      }
      if (agentSkills.length > 0 && !newSourceMap[LOAD_SKILL_TOOL]) {
        const catalog = agentSkills.map(s => `- \`${s.name}\` — ${s.description || '(no description)'}\n  Runs in an isolated context using its own agent; pass a self-contained \`task\` and choose \`run_mode\` (\`foreground\` when the result is needed now, \`background\` for independent concurrent work).`).join('\n');
        newSkillPrompts.push(`## Available Skills\n\n${catalog}\n\nCall \`${LOAD_SKILL_TOOL}\` with the skill name to use one; do not attempt its work yourself. Background runs return a run_id; call \`${RUN_STATUS_TOOL}\` with it to wait for the result.`);
        newTools.push({
          type: 'function',
          function: {
            name: LOAD_SKILL_TOOL,
            description: 'Activate an attached skill. A catalog entry marked isolated runs through its configured subagent and requires a self-contained task.',
            parameters: {
              type: 'object',
              properties: {
                skill_name: { type: 'string', enum: agentSkills.map(s => s.name), description: 'The name of the skill to load. Must match one of the catalog entries listed in your system prompt.' },
                task: { type: 'string', description: 'Task for an isolated skill. Required when the selected skill has context: fork.' },
                context: { type: 'string', description: 'Optional background and constraints for the isolated skill run.' },
                run_mode: { type: 'string', enum: ['foreground', 'background'], description: 'Execution mode for an isolated skill. Use background for independent concurrent work. Defaults to foreground.' },
              },
              required: ['skill_name'],
            },
          },
        });
        newSourceMap[LOAD_SKILL_TOOL] = { type: 'skill' };
        newTools.push({
          type: 'function',
          function: {
            name: RUN_STATUS_TOOL,
            description: 'Wait for a background skill run to finish and return its final result.',
            parameters: {
              type: 'object',
              properties: { run_id: { type: 'string' } },
              required: ['run_id'],
            },
          },
        });
        newSourceMap[RUN_STATUS_TOOL] = { type: 'skill' };
      }

      // 4. Add enabled built-in server tools
      for (const toolName of selections.builtin_tools) {
        if (isChatTodoTool(toolName)) continue;
        const def = builtinTools.find(t => t.name === toolName);
        if (!def || builtinDisabledBy(def, isFeatureEnabled) || newSourceMap[def.name]) continue;
        newTools.push({
          type: 'function',
          function: {
            name: def.name,
            description: def.description,
            parameters: def.input_schema || { type: 'object', properties: {} },
          },
        });
        newSourceMap[def.name] = { type: 'builtin' };
      }

      // 4b. MCP code mode is applied at the end, once local MCP servers are
      // discovered too (see "MCP code mode" below).

      // 5. Add enabled frontend tools
      for (const toolName of frontendTools) {
        let def = FRONTEND_TOOLS.find(t => t.function.name === toolName);
        if (!def || newSourceMap[def.function.name]) continue;
        if (toolName === SUBAGENT_TOOL) {
          // The model chooses among the agents the reader may run.
          try {
            subagentAgents = await listChatSubagentAgents();
            if (version !== toolDiscoveryVersion) return;
          } catch { /* general stays available */ }
          def = subagentToolDefinition(subagentAgents);
        }
        newTools.push(def);
        newSourceMap[def.function.name] = { type: 'frontend' };
      }

      // 5b. Developer Space tools. Their names carry a dev_ prefix, so they
      // never take a name from the sources above.
      developerMCPServers = [];
      developerToolsError = '';
      if ((developerTools || selectedDeveloperMCP?.length) && developerAvailable) {
        if (!developerSpaces.length) void loadDeveloperSpaces();
        try {
          const info = await listDeveloperTools(developerTools ? developerProject : '', undefined, developerSpace, developerExtraSpaces, selectedDeveloperMCP, !developerTools);
          if (version !== toolDiscoveryVersion) return;
          developerToolDefs = info.tools.filter(t => developerTools || t.mcp);
          developerSpaceStatus = info.space;
          developerMCPServers = info.mcp_servers ?? [];
          developerInstructions = info.instructions ?? null;
          developerToolsError = '';
          for (const tool of developerToolDefs) {
            if (newSourceMap[tool.name]) continue;
            newTools.push({ type: 'function', function: { name: tool.name, description: tool.description, parameters: tool.input_schema } });
            newSourceMap[tool.name] = { type: 'developer' };
          }
          if (developerTools) {
            newSkillPrompts.push(developerSystemPrompt(developerProject, info.environment));
            const instructionsPrompt = developerInstructionsPrompt(info.instructions);
            if (instructionsPrompt) newSkillPrompts.push(instructionsPrompt);
            // Chats on the same project can message each other.
            for (const def of chatAgentToolDefinitions) {
              if (newSourceMap[def.function.name]) continue;
              newTools.push(def);
              newSourceMap[def.function.name] = { type: 'agent' };
            }
            newSkillPrompts.push(CHAT_AGENTS_PROMPT);
          }
        } catch (e: any) {
          if (version !== toolDiscoveryVersion) return;
          developerInstructions = null;
          developerToolsError = e?.response?.data?.message || e?.message || 'Developer Space tools are unavailable';
        }
      }

      // 6. Local MCP servers, dialled from this browser.
      //
      // Registered last on purpose: a program on somebody's laptop must not be
      // able to take over the name of a built-in or MCP-set tool the
      // conversation already relies on, so it yields the name on collision.
      // Names are planned over all active servers at once: a server sharing a
      // tool name with anything else exposes all its tools prefixed, so the
      // plain name never depends on which server happened to load first.
      if (localMCPAvailable) {
        const reachable: { server: LocalMCPServer; tools: LocalMCPTool[] }[] = [];
        for (const server of activeLocalServers) {
          try {
            reachable.push({ server, tools: await discoverLocalTools(server) });
          } catch {
            // discoverLocalTools records the reason on localStatus; a local
            // server being unreachable must not empty the tool list.
          }
          if (version !== toolDiscoveryVersion) return;
        }
        const plan = planLocalMCPToolNames(
          reachable.map(({ server, tools }) => ({ key: server.id, name: server.name, tools: tools.map(t => t.name) })),
          name => !!newSourceMap[name],
        );
        for (const { server, tools } of reachable) {
          for (const tool of tools) {
            const exposed = plan.get(server.id)?.get(tool.name) ?? tool.name;
            const description = `${tool.description ?? ''}${tool.description ? ' ' : ''}(runs on ${server.name}, your machine)`.trim();
            const parameters = tool.inputSchema || { type: 'object', properties: {} };
            newSourceMap[exposed] = { type: 'local', localServerId: server.id, localToolName: tool.name, description, parameters };
            // In MCP code mode local servers sit behind code_execute like
            // MCP sets; the script reaches them through this page.
            if (selections.mcp_code_mode) {
              hiddenMCPTools.push({ type: 'function', function: { name: exposed, description, parameters } });
              continue;
            }
            newTools.push({ type: 'function', function: { name: exposed, description, parameters } });
          }
        }
      }

      // 7. Browser extensions, which answer this page directly.
      //
      // Last for the same reason local MCP is late: an extension must not be
      // able to take over the name of a tool the conversation already relies
      // on, so it yields the name on collision. Names are planned over all
      // approved extensions at once, like local servers.
      if (extensionsAvailable && webConnectionEnabled) {
        const reachable: { ext: ExtensionDescriptor; tools: ExtensionTool[] }[] = [];
        for (const ext of extensions) {
          if (!extensionApprovedIds.includes(ext.id)) continue;
          if (!ext.capabilities.includes(CAPABILITY_TOOLS)) continue;
          try {
            reachable.push({ ext, tools: await discoverExtensionTools(ext) });
          } catch {
            // discoverExtensionTools records the reason on extensionStatus; an
            // extension that stopped answering must not empty the tool list.
          }
          if (version !== toolDiscoveryVersion) return;
        }
        const plan = planLocalMCPToolNames(
          reachable.map(({ ext, tools }) => ({ key: ext.id, name: ext.name, tools: tools.map(t => t.name) })),
          name => !!newSourceMap[name],
        );
        for (const { ext, tools } of reachable) {
          for (const tool of tools) {
            const exposed = plan.get(ext.id)?.get(tool.name) ?? tool.name;
            const description = `${tool.description}${tool.description ? ' ' : ''}(runs in ${ext.name}, your browser)`.trim();
            const parameters = tool.inputSchema || { type: 'object', properties: {} };
            newTools.push({ type: 'function', function: { name: exposed, description, parameters } });
            newSourceMap[exposed] = { type: 'extension', extensionId: ext.id, extensionToolName: tool.name, description, parameters };
          }
        }
      }

      // MCP code mode: one code_execute tool plus a catalog of names. The
      // hidden tools keep their sources, so code_execute reaches their sets
      // and this page's local servers (codeModeSelection) while the model's
      // tool list stays short. Applied last so local servers are included.
      if (hiddenMCPTools.length > 0) {
        const def = builtinTools.find(t => t.name === CODE_EXECUTE_TOOL);
        if (def && !builtinDisabledBy(def, isFeatureEnabled)) {
          if (!newSourceMap[CODE_EXECUTE_TOOL]) {
            newTools.push({ type: 'function', function: { name: def.name, description: def.description, parameters: def.input_schema || { type: 'object', properties: {} } } });
            newSourceMap[def.name] = { type: 'builtin' };
          }
          newSkillPrompts.push(mcpCodeModePrompt(hiddenMCPTools.map(t => ({ name: t.function.name, description: t.function.description }))));
        } else {
          // Without code_execute the tools would be unreachable; list them.
          newTools.push(...hiddenMCPTools);
          if (!codeModeFallbackWarned) {
            codeModeFallbackWarned = true;
            addToast('MCP code mode needs the code_execute tool, which is not available here; MCP tools are listed directly.', 'warn');
          }
        }
      }
    } catch (e: any) {
      addToast(e.message || 'Failed to discover tools', 'alert');
    } finally {
      if (version !== toolDiscoveryVersion) return;
      discoveredTools = newTools;
      toolSourceMap = newSourceMap;
      const parallelPrompt = parallelToolsPrompt(newTools.map(t => t.function.name));
      if (parallelPrompt) newSkillPrompts.push(parallelPrompt);
      skillSystemPrompts = newSkillPrompts;
      mcpPromptCommands = newPromptCommands;
      loadingTools = false;
    }
  }

  /** Execute a tool call by dispatching to the correct backend or frontend handler. */
  function toolCallArgs(tc: ToolCall): Record<string, unknown> {
    try { return JSON.parse(tc.function.arguments) ?? {}; } catch { return {}; }
  }

  /** The call as chat-tool-batch classifies it. */
  function describeToolCall(tc: ToolCall, turn: TurnContext) {
    const source = turn.sources[tc.function.name];
    const kind = source?.type === 'mcpset' ? 'mcp' : tc.function.name === SUBAGENT_TOOL ? 'subagent' : source?.type ?? '';
    return { kind, name: tc.function.name, readOnly: source?.readOnly, args: toolCallArgs(tc) };
  }

  /** The page shows one prompt at a time, so such a call runs alone. */
  function toolCallWaitsForReader(tc: ToolCall, turn: TurnContext): boolean {
    return turn.sources[tc.function.name]?.type === 'developer'
      && developerCallNeedsApproval(tc.function.name, toolCallArgs(tc), developerApprovals, developerMode);
  }

  async function executeToolCall(tc: ToolCall, turn: TurnContext): Promise<string> {
    turnLifecycle.assert(turn);
    return dispatchChatTool(tc, turn.sources, {
      skill: (_, args) => executeSkillTool(tc, args, turn),
      mcpset: async (source, args) => {
        if (!source.mcpSetName) return 'Error: MCP set is missing';
        const res = await callMCPSetTool(source.mcpSetName, source.mcpToolName || tc.function.name, args, turn.controller.signal);
        turnLifecycle.assert(turn);
        const text = res.content?.map(c => c.text).join('\n') ?? '';
        // generate_image (and other media tools) reached through an MCP set
        // report stored media the same way the built-in path does.
        noteTurnArtifacts(text);
        return text || 'Tool executed successfully (no output)';
      },
      builtin: async (_, args) => {
        const isCodeExecute = tc.function.name === 'code_execute';
        let codeMode: CodeModeSelection | undefined = isCodeExecute ? codeModeSelection(turn.sources, hasClientTools(turn.sources) ? codeModeClientId() : '') : undefined;
        // dev_* tools are reachable from the script under this conversation's
        // approval mode; commands that would ask are refused there.
        if (codeMode && Object.values(turn.sources).some(s => s.type === 'developer')) {
          codeMode = { ...codeMode, developer: { ...turn.developer, project: developerProject, mode: developerMode, approvals: [...developerApprovals] } };
        }
        // Browser tools the script calls are served by this page while it runs.
        const serving = new AbortController();
        const stopServing = () => serving.abort();
        turn.controller.signal.addEventListener('abort', stopServing, { once: true });
        if (codeMode?.client) {
          const clientId = codeMode.client.id;
          void serveClientToolCalls({
            list: signal => listClientToolCalls(clientId, 20, signal),
            run: async call => {
              const source = turn.sources[call.name];
              if (source?.type === 'local') return executeLocalTool(source, call.name, call.arguments ?? {}, turn, true);
              if (source?.type === 'extension') return executeExtensionTool(source, call.name, call.arguments ?? {}, turn, true);
              return `Error: ${call.name} is not a browser tool of this chat`;
            },
            answer: answerClientToolCall,
            signal: serving.signal,
          });
        }
        try {
          const res = await callBuiltinTool(tc.function.name, args, '', turn.traceId, turn.sessionId, turn.controller.signal, codeMode);
          turnLifecycle.assert(turn);
          if (res.error) return `Error: ${res.error}`;
          noteTurnArtifacts(res.result);
          return res.result;
        } finally {
          serving.abort();
          turn.controller.signal.removeEventListener('abort', stopServing);
        }
      },
      local: (source, args) => executeLocalTool(source, tc.function.name, args, turn),
      extension: (source, args) => executeExtensionTool(source, tc.function.name, args, turn),
      frontend: (_, args) => tc.function.name === SUBAGENT_TOOL ? executeSubagentTool(tc, args, turn) : executeFrontendTool(tc.function.name, args),
      developer: (_, args) => executeDeveloperTool(tc, args, turn),
      agent: async (_, args) => {
        if (!conversationId) return 'Error: this chat is not saved yet; agent messages need a saved conversation';
        const result = await callChatAgentTool(conversationId, tc.function.name, args, turn.controller.signal);
        turnLifecycle.assert(turn);
        return result;
      },
    });
  }

  /**
   * One Developer Space call. Commands wait for the reader's yes (unless an
   * approval for this conversation covers them); file edits run at once and
   * report a diff, which is what the reader reviews.
   */
  async function executeDeveloperTool(tc: ToolCall, args: Record<string, any>, turn: TurnContext): Promise<string> {
    const name = tc.function.name;
    const project = typeof args.project === 'string' ? args.project : developerProject;
    if (developerCallNeedsApproval(name, args, developerApprovals, developerMode)) {
      const command = developerCallSummary(name, args);
      const reason = developerMode === 'auto' && name === 'dev_bash' ? developerCommandRisk(command) : '';
      const signal = turn.controller.signal;
      const answer = await new Promise<'once' | 'always' | 'deny'>((resolve, reject) => {
        const cancel = () => { pendingDeveloperApproval = null; reject(new DOMException('Approval cancelled', 'AbortError')); };
        if (signal.aborted) { cancel(); return; }
        signal.addEventListener('abort', cancel, { once: true });
        pendingDeveloperApproval = {
          callId: tc.id, name, command, project, args, reason, space: typeof args.space === 'string' ? args.space : '',
          resolve: value => { signal.removeEventListener('abort', cancel); pendingDeveloperApproval = null; resolve(value); },
        };
        scrollToBottom();
      });
      turnLifecycle.assert(turn);
      if (answer === 'deny') return 'Error: the user did not allow this command. Ask what to do instead, or continue without it.';
      if (answer === 'always' && name === 'dev_bash') {
        // Auto mode asked because this exact command is risky, so a prefix
        // grant ("git *") would wave through every other risky git command.
        const grant = developerMode === 'auto' ? command.trim() : developerApprovalFor(command);
        if (!developerApprovals.includes(grant)) developerApprovals = [...developerApprovals, grant];
        scheduleSettingsSave();
      }
    }
    const result = await callDeveloperTool({ name, arguments: args, project: developerProject, ...turn.developer, trace_id: turn.traceId, session_id: turn.sessionId }, turn.controller.signal);
    turnLifecycle.assert(turn);
    // A clone makes that project the conversation's, so later calls need no argument.
    if (name === 'dev_clone' && !result.error && !result.space && result.project && result.project !== developerProject) {
      developerProject = result.project;
      scheduleSettingsSave();
    }
    if (result.mcp_added || result.mcp_removed) await followSpaceMCPChange(result, turn);
    if (result.project === undefined && project) result.project = project;
    return developerResultText(result);
  }

  /**
   * dev_add_mcp / dev_remove_mcp changed a space's servers: the chat's
   * selection follows, and the running turn gets the current MCP tools for
   * its next model call.
   */
  async function followSpaceMCPChange(result: DeveloperToolResult, turn: TurnContext) {
    if (selectedDeveloperMCP) {
      selectedDeveloperMCP = updatedMCPSelection(selectedDeveloperMCP, result);
      scheduleSettingsSave();
    }
    turn.developer = { ...turn.developer, mcp: updatedMCPSelection(turn.developer.mcp, result) };
    try {
      const { space, spaces, mcp } = turn.developer;
      const info = await listDeveloperTools('', turn.controller.signal, space, spaces, mcp, true);
      turnLifecycle.assert(turn);
      const stale = (name: string) => isSpaceMCPTool(name) && turn.sources[name]?.type === 'developer';
      const tools = turn.tools.filter(t => !stale(t.function.name));
      const sources = Object.fromEntries(Object.entries(turn.sources).filter(([name]) => !stale(name)));
      for (const tool of info.tools) {
        if (!tool.mcp || sources[tool.name]) continue;
        tools.push({ type: 'function', function: { name: tool.name, description: tool.description, parameters: tool.input_schema } });
        sources[tool.name] = { type: 'developer' };
      }
      turn.tools = tools;
      turn.sources = sources;
    } catch {
      // Stop ends the turn here; otherwise the next turn has the new list.
      turnLifecycle.assert(turn);
    }
    void loadDeveloperSpaces();
    void discoverTools();
  }

  function setDeveloperTools(on: boolean) {
    if (on && !developerTools && !selectedDeveloperMCP) selectedDeveloperMCP = [];
    developerTools = on;
    refreshTools();
  }

  function setDeveloperSpace(value: string) {
    developerSpace = value;
    developerExtraSpaces = attachedDeveloperSpaces(developerExtraSpaces, value, developerSpaces);
    // Projects are folders of a space; another space has its own.
    developerProject = '';
    // The space is part of the setup, so presets and the account default follow it.
    workbenchChanged();
    void discoverTools();
  }

  /** A space's name for display; IDs and names both resolve. */
  function developerSpaceName(idOrName: string): string {
    const space = developerSpaces.find(s => s.id === idOrName || s.name.toLowerCase() === idOrName.toLowerCase());
    return space ? space.name : idOrName;
  }

  function toggleDeveloperExtraSpace(id: string, on: boolean) {
    const next = on ? [...developerExtraSpaces, id] : developerExtraSpaces.filter(s => s !== id);
    developerExtraSpaces = attachedDeveloperSpaces(next, developerSpace, developerSpaces);
    workbenchChanged();
    void discoverTools();
  }

  async function loadDeveloperSpaces() {
    const [spaces, publications] = await Promise.allSettled([listDeveloperSpaces(), listSpacePublications()]);
    if (disposed) return;
    spaceCatalogError = spaces.status === 'rejected' || publications.status === 'rejected' ? 'Some Developer Space servers could not be loaded.' : '';
    if (publications.status === 'fulfilled') sharedServers = publications.value.filter(p => p.kind === 'live');
    if (spaces.status !== 'fulfilled') return;
    developerSpaces = spaces.value;
    if (disposed || !developerTools) return;
    // A preset or an old conversation may name a space that is gone (or,
    // for a workspace preset, someone else's): fall back to the default one.
    const owned = ownedDeveloperSpaces({ developer_space: developerSpace, developer_spaces: developerExtraSpaces }, developerSpaces);
    if (owned.space !== developerSpace || owned.extra.join() !== developerExtraSpaces.join()) {
      if (owned.space !== developerSpace) developerProject = '';
      developerSpace = owned.space;
      developerExtraSpaces = owned.extra;
      scheduleSettingsSave();
      void discoverTools();
    }
  }

  /** The space this chat works in. */
  const activeDeveloperSpace = $derived(
    developerSpaces.find(s => (developerSpace ? s.id === developerSpace : s.is_default)) ?? null,
  );
  const attachedDeveloperSpaceList = $derived(developerExtraSpaces.map(id => developerSpaces.find(s => s.id === id)).filter((s): s is DeveloperSpace => !!s));

  /** "Laptop · my computer" for pickers and headings. */
  function developerSpaceTitle(s: DeveloperSpace | null): string {
    if (!s) return developerSpaceStatus?.name || 'default space';
    return `${s.name}${s.kind === 'machine' ? ' · my computer' : ' · server'}`;
  }

  /** Where the active space stands, from the last tool discovery. */
  const developerSpaceState = $derived.by((): { label: string; tone: 'ok' | 'warn' | 'bad' } => {
    if (developerToolsError) return { label: 'unavailable', tone: 'bad' };
    const st = developerSpaceStatus;
    if (!st) return { label: 'checking', tone: 'warn' };
    if (st.kind === 'machine') return st.online ? { label: 'online', tone: 'ok' } : { label: 'offline', tone: 'bad' };
    if (st.execution_suspended) return { label: 'suspended', tone: 'bad' };
    return st.status === 'ready' ? { label: 'running', tone: 'ok' } : { label: st.status, tone: 'warn' };
  });

  function setDeveloperProject(value: string) {
    developerProject = value.trim();
    scheduleSettingsSave();
    void discoverTools();
  }

  function forgetDeveloperApproval(grant: string) {
    developerApprovals = developerApprovals.filter(g => g !== grant);
    scheduleSettingsSave();
  }

  function setDeveloperMode(mode: DeveloperMode) {
    if (mode === developerMode) return;
    developerMode = mode;
    scheduleSettingsSave();
    settleApprovalsForMode();
  }

  /**
   * Commands already waiting for a yes when the reader switches to a mode
   * that would not have asked (e.g. allow all) run at once, as if allowed
   * once. Without this the turn stayed parked on the card — and a message
   * written meanwhile waited behind it — although the reader had just said
   * that nothing should ask.
   */
  function settleApprovalsForMode() {
    const pending = pendingDeveloperApproval;
    if (pending && !developerCallNeedsApproval(pending.name, pending.args, developerApprovals, developerMode)) pending.resolve('once');
    for (const approval of storedApprovals) {
      if (!developerCallNeedsApproval(approval.name, { command: approval.command }, developerApprovals, developerMode)) void decideStoredApproval(approval.toolCallId, 'once');
    }
  }

  /** Short hint shown next to each mode in the composer's picker. */
  const developerModeHints: Record<DeveloperMode, string> = {
    ask: 'every command asks',
    auto: 'risky commands ask',
    all: 'nothing asks',
  };

  /**
   * Agent-bound skills. Foreground runs block this tool call until the agent
   * answers; background runs are tracked per turn so their results are always
   * collected before the turn ends, even when the model forgets to wait.
   */
  async function executeSkillTool(tc: ToolCall, args: Record<string, any>, turn: TurnContext): Promise<string> {
    const signal = turn.controller.signal;
    if (tc.function.name === RUN_STATUS_TOOL) {
      const id = String(args.run_id ?? '').trim();
      if (!id) return 'Error: run_id is required';
      return await collectSkillRuns([id], tc.id, turn);
    }
    const skill = String(args.skill_name ?? '');
    const background = args.run_mode === 'background';
    if (!String(args.task ?? '').trim()) return `Error: load_skill: task is required for skill "${skill}"`;
    skillRunProgress = { ...skillRunProgress, [tc.id]: background ? `starting ${skill} in the background…` : `${skill} is working…` };
    const res = await runSkill({ skill, task: String(args.task ?? ''), context: args.context ? String(args.context) : undefined, background, trace_id: turn.traceId }, signal);
    turnLifecycle.assert(turn);
    noteTurnArtifacts(res.result);
    if (res.error) return `Error: ${res.error}`;
    if (background) {
      try {
        const started = JSON.parse(res.result) as SkillRunStatus;
        if (started.run_id) turnSkillRuns = [...turnSkillRuns, { id: started.run_id, skill, reported: false }];
      } catch { /* Result is still returned to the model below. */ }
    }
    return res.result;
  }

  async function collectSkillRuns(ids: string[], toolCallId: string, turn: TurnContext): Promise<string> {
    const signal = turn.controller.signal;
    const results: SkillRunStatus[] = [];
    for (const id of ids) {
      const name = turnSkillRuns.find(r => r.id === id)?.skill || id;
      let status: SkillRunStatus;
      while (true) {
        signal?.throwIfAborted();
        const done = results.length;
        skillRunProgress = { ...skillRunProgress, [toolCallId]: `waiting for ${name} (${done}/${ids.length} finished)…` };
        status = await waitSkillRun(id, 20, signal);
        turnLifecycle.assert(turn);
        if (['completed', 'failed', 'cancelled'].includes(status.status)) break;
      }
      results.push(status);
      turnSkillRuns = turnSkillRuns.map(r => r.id === id ? { ...r, reported: true } : r);
      if (status.artifacts?.length) turnArtifacts = [...turnArtifacts, ...status.artifacts];
    }
    return results.map(r => {
      const files = r.artifacts?.length
        ? `\nDelivered files (to show one, copy its markdown into your answer; never write a server path):\n${r.artifacts.map(a => `- ${a.name}${a.markdown ? `: ${a.markdown}` : ''}`).join('\n')}`
        : '';
      const note = r.artifacts_note ? `\n${r.artifacts_note}` : '';
      return `## ${r.agent_name} (${r.run_id}) — ${r.status}\n${r.error ? `Error: ${r.error}` : r.result || '(no result)'}${files}${note}`;
    }).join('\n\n');
  }

  // ─── Subagents ───

  /** Keeps the local copy of a run current (insert or replace). */
  function upsertSubagent(run: ChatSubagentRun) {
    const index = subagents.findIndex(r => r.id === run.id);
    subagents = index < 0 ? [...subagents, run] : subagents.map(r => (r.id === run.id ? run : r));
  }

  async function loadSubagents(id: string, generation: number) {
    try {
      const runs = await listChatSubagents({ conversation_id: id });
      if (disposed || generation !== turnLifecycle.generation() || conversationId !== id) return;
      subagents = runs;
      for (const run of runs) if (!subagentTerminal(run.status)) void followSubagent(run.id, generation);
      if (runs.some(r => subagentTerminal(r.status) && !r.reported)) void deliverSubagentReports(generation);
    } catch { /* The transcript works without the list. */ }
  }

  /**
   * Long-polls a running child until it is final, keeping the list and the
   * activity line current. One follower per run.
   */
  const followedSubagents = new Set<string>();
  async function followSubagent(id: string, generation: number) {
    if (followedSubagents.has(id)) return;
    followedSubagents.add(id);
    try {
      let after = subagents.find(r => r.id === id)?.event_count ?? 0;
      for (let failures = 0; failures < 5;) {
        if (disposed || generation !== turnLifecycle.generation()) return;
        try {
          const { run } = await getChatSubagent(id, { after, wait: 20 });
          if (disposed || generation !== turnLifecycle.generation()) return;
          failures = 0;
          upsertSubagent(run);
          after = run.event_count;
          if (subagentTerminal(run.status)) {
            if (!run.reported) void deliverSubagentReports(generation);
            return;
          }
        } catch {
          failures++;
          await new Promise(resolve => setTimeout(resolve, 2000));
        }
      }
    } finally {
      followedSubagents.delete(id);
    }
  }

  /**
   * The subagent tool. Foreground waits for the child's final reply; with
   * background the call returns at once and the turn goes on and may end.
   * When the child finishes its report joins the running turn at the next
   * step, or starts a new turn when nothing is running (deliverSubagentReports).
   */
  async function executeSubagentTool(tc: ToolCall, args: Record<string, any>, turn: TurnContext): Promise<string> {
    const signal = turn.controller.signal;
    const prompt = String(args.prompt ?? '').trim();
    if (!prompt) return 'Error: prompt is required';
    const background = args.background === true;
    const run = await startChatSubagent({
      agent: String(args.agent ?? GENERAL_SUBAGENT),
      description: String(args.description ?? ''),
      prompt,
      session_id: typeof args.session_id === 'string' && args.session_id.trim() ? args.session_id.trim() : undefined,
      conversation_id: conversationId || undefined,
      trace_id: turn.traceId,
      model: turn.model,
      timeout_seconds: Number.isInteger(args.timeout_seconds) && args.timeout_seconds > 0 ? args.timeout_seconds : undefined,
      max_steps: Number.isInteger(args.max_steps) && args.max_steps > 0 ? args.max_steps : undefined,
      setup: {
        reasoning_effort: turn.reasoning || undefined,
        mcp_sets: [...selectedMCPSetNames],
        skills: [...selectedSkillNames],
        builtin_tools: Object.entries(turn.sources).filter(([, source]) => source.type === 'builtin').map(([name]) => name),
        mcp_code_mode: mcpCodeMode,
        max_iterations: turn.maxIterations || undefined,
      },
    }, signal);
    turnLifecycle.assert(turn);
    upsertSubagent(run);
    subagentCalls = { ...subagentCalls, [tc.id]: run.id };
    void followSubagent(run.id, turn.generation);
    if (background) return backgroundStartedResult(run);
    skillRunProgress = { ...skillRunProgress, [tc.id]: `${subagentTitle(run)} is working…` };
    const final = await waitForSubagents([run.id], turn, () => {
      const current = subagents.find(r => r.id === run.id);
      if (current?.activity) skillRunProgress = { ...skillRunProgress, [tc.id]: `${subagentTitle(current)}: ${current.activity}` };
    });
    turnLifecycle.assert(turn);
    const done = final.find(r => r.id === run.id)!;
    if (done.artifacts?.length) turnArtifacts = [...turnArtifacts, ...done.artifacts];
    void markChatSubagentsReported([run.id]).catch(() => {});
    return foregroundResult(done);
  }

  /**
   * Waits until every listed child is final (Stop aborts the wait and stops
   * the children too). Returns them in their final state.
   */
  async function waitForSubagents(ids: string[], turn: TurnContext, onProgress?: () => void, any = false): Promise<ChatSubagentRun[]> {
    const signal = turn.controller.signal;
    const stop = () => { for (const id of ids) void stopChatSubagent(id).catch(() => {}); };
    signal.addEventListener('abort', stop, { once: true });
    try {
      while (true) {
        signal.throwIfAborted();
        const finished = ids.map(id => subagents.find(r => r.id === id)).filter((r): r is ChatSubagentRun => !!r && subagentTerminal(r.status));
        if (any ? finished.length > 0 : finished.length === ids.length) return finished;
        const pending = ids.find(id => !finished.some(r => r.id === id))!;
        const known = subagents.find(r => r.id === pending);
        const { run } = await getChatSubagent(pending, { after: known?.event_count ?? 0, wait: 20 }, signal);
        turnLifecycle.assert(turn);
        upsertSubagent(run);
        onProgress?.();
      }
    } finally {
      signal.removeEventListener('abort', stop);
    }
  }

  /**
   * Finished background children report as a user message the model
   * continues from (OpenCode's session notification). Claiming marks them
   * reported, so a report arrives once whoever asks first: this page or a
   * server-side run. '' when none finished.
   */
  async function claimSubagentReport(signal?: AbortSignal): Promise<string> {
    const params = conversationId ? { conversation_id: conversationId } : { ids: subagents.map(r => r.id) };
    const finished = await claimChatSubagentReports(params, signal);
    if (finished.length === 0) return '';
    for (const run of finished) {
      upsertSubagent(run);
      if (run.artifacts?.length) turnArtifacts = [...turnArtifacts, ...run.artifacts];
    }
    const ids = new Set(finished.map(r => r.id));
    const running = subagents.filter(r => !ids.has(r.id) && !r.reported && !subagentTerminal(r.status));
    return backgroundReport(finished, running);
  }

  /**
   * At a step of a running turn: the reports of children that finished since
   * the last step join before the next model call. A failed claim leaves
   * them for the next step.
   */
  async function deliverSubagentReportsIntoTurn(turn: TurnContext) {
    if (!subagents.some(r => !r.reported && subagentTerminal(r.status))) return;
    let report = '';
    try { report = await claimSubagentReport(turn.controller.signal); } catch { return; }
    turnLifecycle.assert(turn);
    if (!report) return;
    const pair = splitModel(turn.model);
    messages = [...messages, { role: 'user', content: report }];
    meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [] }];
    scrollToBottom();
    await persistPending();
    turnLifecycle.assert(turn);
  }

  /**
   * A child finished while no turn runs here: its report starts one, so the
   * model continues with the result without the reader asking. A running
   * turn takes it at its next step instead; a background conversation is
   * resumed by the server.
   */
  let deliveringReports = false;
  async function deliverSubagentReports(generation: number) {
    if (backgroundRunsOn) { void followSubagentReportRun(generation); return; }
    if (deliveringReports || streaming || disposed) return;
    if (generation !== turnLifecycle.generation() || !selectedModel || !setupReady()) return;
    deliveringReports = true;
    let report = '';
    try {
      report = await claimSubagentReport();
    } catch {
      return;
    } finally {
      deliveringReports = false;
    }
    if (!report || disposed || generation !== turnLifecycle.generation()) return;
    const item = queuedMessage(report, []);
    // A turn that began meanwhile takes it at its next step.
    if (streaming) { queuedMessages = [item, ...queuedMessages]; return; }
    void runUserTurn([item]);
  }

  /**
   * Background mode: the server starts a run for a finished child's report.
   * Attach to it so it shows live; if none comes (the server that watched
   * the child restarted), start it from here.
   */
  let followingReportRun = false;
  async function followSubagentReportRun(generation: number) {
    const id = conversationId;
    if (!id || followingReportRun) return;
    followingReportRun = true;
    try {
      for (let attempt = 0; attempt < 5; attempt++) {
        await new Promise(resolve => setTimeout(resolve, 1500));
        if (disposed || conversationId !== id || generation !== turnLifecycle.generation()) return;
        if (streaming) return;
        if (!subagents.some(r => !r.reported && subagentTerminal(r.status))) {
          void refreshAfterRun(id);
          return;
        }
        let status;
        try { status = await getChatRun(id); } catch { continue; }
        if (status.run && !status.run.stale) {
          await attachBackgroundRun(id, generation);
          void loadSubagents(id, generation);
          return;
        }
      }
      if (disposed || conversationId !== id || generation !== turnLifecycle.generation() || streaming) return;
      // The reader's answer to an open question or approval reports instead.
      if (storedQuestionCallId || storedApprovals.length) return;
      await runBackgroundTurn([], {}, 'subagent');
      void loadSubagents(id, turnLifecycle.generation());
    } finally {
      followingReportRun = false;
    }
  }

  async function stopSubagent(id: string) {
    try {
      await stopChatSubagent(id);
      const run = subagents.find(r => r.id === id);
      if (run && !subagentTerminal(run.status)) addToast(`Stopping ${subagentTitle(run)}…`, 'info');
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Could not stop the subagent', 'alert');
    }
  }

  function openSubagent(id: string) {
    focusedSubagentId = id;
    subagentPickerOpen = false;
  }

  function closeSubagent() {
    focusedSubagentId = '';
    tick().then(() => composerInput?.focus());
  }

  /** ←/→ while a child is open move between children (OpenCode's child.next). */
  function stepSubagent(delta: number) {
    const list = orderedSubagents;
    if (list.length === 0) return;
    const index = list.findIndex(r => r.id === focusedSubagentId);
    focusedSubagentId = list[(index + delta + list.length) % list.length].id;
  }

  // Elapsed times of running children tick once a second.
  $effect(() => {
    if (runningSubagents.length === 0) return;
    const timer = setInterval(() => { subagentNow = Date.now(); }, 1000);
    return () => clearInterval(timer);
  });

  // Runs started before the chat was saved belong to it once it is.
  $effect(() => {
    const id = conversationId;
    if (!id) return;
    const unlinked = subagents.filter(r => !r.conversation_id).map(r => r.id);
    if (unlinked.length === 0) return;
    subagents = subagents.map(r => (unlinked.includes(r.id) ? { ...r, conversation_id: id } : r));
    void linkChatSubagents(id, unlinked).catch(() => {});
  });

  /** Records files a foreground skill run delivered, from its tool result. */
  function noteTurnArtifacts(result: string) {
    try {
      const parsed = JSON.parse(result);
      if (Array.isArray(parsed?.artifacts)) {
        const valid = parsed.artifacts.filter((a: any) => typeof a?.media_id === 'string' && a.media_id && typeof a?.content_type === 'string');
        if (valid.length) turnArtifacts = [...turnArtifacts, ...valid];
      }
    } catch { /* Plain-text results carry no artifacts. */ }
  }

  /**
   * Run a tool on an MCP server on this machine.
   *
   * The result is bounded here because Chats is not governed by loopgov — that
   * governs the three server-side loops — so nothing else would stop a local
   * tool from filling the context window. For a code_execute script
   * (`forScript`) it is not clipped but refused past the script limit, since
   * a clipped JSON document reads as a broken string, and structuredContent
   * is preferred over the text blocks. A result flagged isError is a failure.
   *
   * The call is reported to Traces as a client-asserted observation. Without
   * it a conversation's trace shows its generations with the tool steps
   * between them missing, which reads as an unexplained gap rather than an
   * absence.
   */
  async function executeLocalTool(source: ToolSource, exposedName: string, args: Record<string, any>, turn: TurnContext, forScript = false): Promise<string> {
    const server = localServers.find(s => s.id === source.localServerId);
    if (!server) return `Error: local MCP server is no longer configured`;
    // Re-checked every call: the switch may have been turned off mid-turn.
    if (!localApprovedIds.includes(server.id)) {
      return `Error: ${server.name} is not enabled on this device`;
    }

    const remoteName = source.localToolName || exposedName;
    const started = Date.now();
    let status: 'ok' | 'error' = 'ok';
    let output = '';
    let failure = '';
    try {
      const client = await localClientFor(server, turn.controller.signal);
      const result = await client.callTool(remoteName, args);
      const text = localToolResultText(result, forScript);
      const tooLarge = forScript ? scriptToolResultProblem(text) : '';
      if (result.isError) {
        status = 'error';
        failure = clipLocalToolResult(text || `${remoteName} reported an error`);
      } else if (tooLarge) {
        status = 'error';
        failure = tooLarge;
      } else {
        output = forScript ? text : clipLocalToolResult(text);
      }
    } catch (e: any) {
      status = 'error';
      failure = [e?.message, e?.hint].filter(Boolean).join(' — ') || 'local tool call failed';
      forgetLocalClient(server);
    }

    void reportLocalToolObservation({
      trace_id: turn.traceId,
      session_id: turn.sessionId,
      name: remoteName,
      server: server.name,
      status,
      latency_ms: Date.now() - started,
      error: failure,
      input: JSON.stringify(args ?? {}),
      output,
    });

    // A local failure is returned to the model as a tool error rather than
    // ending the turn: it can try a different tool or explain itself.
    if (status === 'error') return `Error: ${failure}`;

    return output || 'Tool executed successfully (no output)';
  }

  /**
   * Run a tool inside a browser extension.
   *
   * Bounded and traced exactly like a local MCP call, and for the same
   * reasons: Chats is not governed by loopgov, and a trace that shows the
   * generations without the tool steps between them reads as an unexplained
   * gap rather than an absence. The extension is named in the observation
   * because the work did not happen in this process.
   */
  async function executeExtensionTool(source: ToolSource, exposedName: string, args: Record<string, any>, turn: TurnContext, forScript = false): Promise<string> {
    const ext = extensions.find(e => e.id === source.extensionId);
    if (!ext) return `Error: that browser extension is no longer connected`;
    // Re-checked every call: the switch may have been turned off mid-turn.
    if (!webConnectionEnabled || !extensionApprovedIds.includes(ext.id)) {
      return `Error: ${ext.name} is not enabled on this device`;
    }
    const bridge = ensureExtensionBridge();
    if (!bridge) return `Error: the extension bridge is unavailable on this page`;

    const remoteName = source.extensionToolName || exposedName;
    const started = Date.now();
    let status: 'ok' | 'error' = 'ok';
    let output = '';
    let failure = '';
    try {
      const text = await bridge.callTool(ext.id, remoteName, args, turn.controller.signal);
      // Scripts get the whole result or an error, never a clipped one.
      const tooLarge = forScript ? scriptToolResultProblem(text) : '';
      if (tooLarge) {
        status = 'error';
        failure = tooLarge;
      } else {
        output = forScript ? text : clipLocalToolResult(text);
      }
    } catch (e: any) {
      status = 'error';
      failure = e?.message || 'the extension did not complete the call';
    }

    void reportLocalToolObservation({
      trace_id: turn.traceId,
      session_id: turn.sessionId,
      name: remoteName,
      server: ext.name,
      status,
      latency_ms: Date.now() - started,
      error: failure,
      input: JSON.stringify(args ?? {}),
      output,
    });

    // Returned to the model as a tool error rather than ending the turn: it
    // can try another tool or explain itself.
    if (status === 'error') return `Error: ${failure}`;

    return output || 'Tool executed successfully (no output)';
  }

  // ─── Local MCP registry editing ───

  async function loadLocalServers() {
    if (!localMCPAvailable) {
      localServersLoaded = true;

      return;
    }
    try {
      const [personal, workspace] = await Promise.allSettled([listLocalMCPServers(), listWorkspaceLocalMCPServers()]);
      if (personal.status === 'rejected') throw personal.reason;
      // Personal entries first: they win a name collision in tool naming.
      localServers = [...personal.value, ...(workspace.status === 'fulfilled' ? workspace.value : [])];
      refreshLocalApprovals();
      if (localServers.some(s => s.auth)) await loadLocalOAuth();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to load local MCP servers', 'alert');
    } finally {
      localServersLoaded = true;
    }
  }

  /**
   * Opening the approval dialog connects first, so the person decides against
   * the tools the server actually offers rather than a name and a URL.
   */
  async function beginLocalApproval(server: LocalMCPServer) {
    localApprovalFor = server;
    localApprovalTools = [];
    forgetLocalClient(server);
    try {
      localApprovalTools = await discoverLocalTools(server);
    } catch {
      /* the failure is rendered from localStatus */
    }
  }

  function confirmLocalApproval() {
    const server = localApprovalFor;
    if (!server) return;
    approveLocalMCP(server.id, localApprovalTools.map(t => t.name), localStorageSafe(), server.url);
    refreshLocalApprovals();
    localApprovalFor = null;
    toggleRuntimeServer('browser', server.id, true);
  }

  /** One action, effective immediately: the next turn offers nothing from it. */
  function disableLocalServer(server: LocalMCPServer) {
    revokeLocalMCP(server.id, localStorageSafe());
    forgetLocalClient(server);
    refreshLocalApprovals();
    void discoverTools();
  }

  /** Execute a frontend-only tool (runs entirely in the browser). */
  async function executeFrontendTool(name: string, args: Record<string, any>): Promise<string> {
    switch (name) {
      case GOAL_TOOL: {
        const updated = applyGoalUpdate(goal, args);
        if (updated.goal !== goal) setGoal(updated.goal);
        return updated.result;
      }
      case 'todo_write': {
        const items = args.todos;
        if (!Array.isArray(items)) return 'Error: todos must be an array';
        todos = normalizeTodos(items);
        showTodoPanel = true;
        return JSON.stringify({ success: true, count: todos.length });
      }
      case 'todo_read': {
        return JSON.stringify({ todos });
      }
      case 'question': {
        const question = args.question || 'Please answer:';
        const options = Array.isArray(args.options) ? args.options : [];
        const header = args.header;
        const multiple = args.multiple ?? false;
        const custom = args.custom ?? true;

        // Create a promise that resolves when the user answers
        questionSelections = [];
        const signal = abortController?.signal;
        const answer = await new Promise<string>((resolve, reject) => {
          const cancel = () => {
            pendingQuestion = null;
            reject(new DOMException('Question cancelled', 'AbortError'));
          };
          if (signal?.aborted) { cancel(); return; }
          signal?.addEventListener('abort', cancel, { once: true });
          pendingQuestion = {
            question,
            header,
            options,
            multiple,
            custom,
            resolve: answer => {
              signal?.removeEventListener('abort', cancel);
              resolve(answer);
            },
          };
          scrollToBottom();
        });

        return JSON.stringify({ answer });
      }
      case 'artifact_create':
      case 'artifact_update':
      case 'artifact_read': {
        // Calls apply to the transcript's state, exactly as the rebuild does.
        const applied = applyArtifactCall(sentArtifacts, name, args);
        if (applied.id && name !== 'artifact_read' && !applied.result.startsWith('Error')) {
          openArtifactId = applied.id;
          openArtifactVersion = applied.state.get(applied.id)?.versions.length ?? 1;
        }
        return applied.result;
      }
      default:
        return `Error: unknown frontend tool "${name}"`;
    }
  }

  // ─── Send message ───

  function setupReady(): boolean {
    if (loadingTools) {
      addToast('Wait for tool discovery to finish before sending.', 'warn');
      return false;
    }
    return true;
  }

  async function sendMessage() {
    if (chatRecording || chatTranscribing) return;
    const text = pasted.expand(userInput).trim();
    // `/name args` runs a command instead of sending the text. An unknown name
    // is sent as ordinary text, so a message that merely starts with a slash
    // is never swallowed.
    const slash = pendingImages.length === 0 && !streaming ? parseSlashInput(text) : null;
    if (slash && runSlashCommand(slash.name, slash.args)) { if (!userInput) pasted.clear(); return; }
    if ((!text && pendingImages.length === 0 && pendingArtifactEdits.length === 0) || !selectedModel) return;
    if (pendingRefusals.length > 0) {
      addToast(pendingRefusals[0], 'alert');
      return;
    }
    if (!streaming && !setupReady()) return;
    // Before anything is appended: a turn on another device owns the
    // conversation. Checked on the server, not only from the last poll.
    // One check at a time: a second Enter while it runs must not send twice.
    if (!streaming && conversationId && presenceHeldId !== conversationId) {
      if (presenceChecking) return;
      presenceChecking = true;
      let allowed = false;
      try { allowed = await presenceAllowsTurn(); } finally { presenceChecking = false; }
      // The composer changed while waiting: let the person send again.
      if (!allowed || pasted.expand(userInput).trim() !== text) return;
    }
    const item = queuedMessage(artifactEditPreamble(pendingArtifactEdits) + text, pendingImages);
    pendingArtifactEdits = [];
    // A running turn takes the message at its next step boundary, so the
    // composer stays usable while the agent works.
    if (streaming) {
      // In background mode the server reads queued messages: store it there,
      // so it is answered even when this page is closed — whether the run is
      // starting, followed live or running on another replica.
      if (backgroundRunsOn && conversationId && pendingImages.length === 0) {
        const content = item.text;
        userInput = '';
        pasted.clear();
        try {
          const queued = await queueChatMessage(conversationId, content);
          serverQueue = [...serverQueue, queued];
        } catch (e) {
          // Could not reach the server: keep it here, sent when the run ends.
          queuedMessages = [...queuedMessages, item];
          addToast(playgroundErrorMessage(e, 'Could not queue the message on the server; it waits in this page'), 'warn');
        }
        return;
      }
      queuedMessages = [...queuedMessages, item];
      userInput = '';
      pasted.clear();
      pendingImages = [];
      return;
    }
    userInput = '';
    pasted.clear();
    pendingImages = [];
    // Messages left waiting by a stopped turn go first, in the order written.
    const items = [...queuedMessages, item];
    queuedMessages = [];
    await runUserTurn(items);
  }

  // ─── Commands ───

  /** The browser sees `at_cost_cents` only from the Chats endpoint, and only for priced models. */
  function callUsage(u: ChatUsage): CallUsage {
    const cost = (u as ChatUsage & { at_cost_cents?: number }).at_cost_cents;
    const read = Number(u.prompt_tokens_details?.cached_tokens) || 0;
    const write = Number(u.prompt_tokens_details?.cache_write_tokens) || 0;
    return { prompt: u.prompt_tokens, completion: u.completion_tokens, ...(read ? { cache_read: read } : {}), ...(write ? { cache_write: write } : {}), ...(typeof cost === 'number' ? { cost_cents: cost } : {}) };
  }

  /** Prompt-cache use: the latest call (is caching working right now?) and the loaded conversation. */
  let cacheStats = $derived.by(() => {
    let read = 0, write = 0, prompt = 0, calls = 0;
    let last: CallUsage | undefined;
    for (const m of meta) {
      if (!m?.usage) continue;
      calls++;
      last = m.usage;
      read += m.usage.cache_read ?? 0;
      write += m.usage.cache_write ?? 0;
      prompt += m.usage.prompt;
    }
    const pct = (r: number, p: number) => (p > 0 ? Math.round((r / p) * 100) : 0);
    return {
      calls,
      last: last ? { read: last.cache_read ?? 0, write: last.cache_write ?? 0, hit: pct(last.cache_read ?? 0, last.prompt) } : undefined,
      read, write, hit: pct(read, prompt),
    };
  });

  /** Spend of the calls in this page: loaded history plus this session. */
  let conversationCost = $derived.by(() => {
    let cents = 0, priced = 0, unpriced = 0;
    for (const m of meta) {
      if (!m?.usage) continue;
      if (typeof m.usage.cost_cents === 'number') { cents += m.usage.cost_cents; priced++; } else unpriced++;
    }
    return { cents, priced, unpriced };
  });

  /** Subagents are billed apart from the calls above. */
  let subagentCost = $derived(subagentSpend(subagents));

  function formatCost(cents: number): string {
    const dollars = cents / 100;
    if (dollars === 0) return '$0.00';
    if (dollars < 0.01) return `$${dollars.toFixed(4)}`;
    return `$${dollars.toFixed(dollars < 10 ? 3 : 2)}`;
  }

  let compacting = $state(false);
  let canCompact = $derived(!streaming && !saving && !compacting && !!selectedModel && messages.length - Math.max(0, compactionStart(meta.map(m => m?.compaction))) > 2);

  let exporting = $state(false);
  let canExport = $derived(!streaming && !exporting && !historyLoading && messages.length > 0);

  /** Downloads the whole chat, reading older pages this page has not loaded. */
  async function exportChat(format: 'md' | 'json') {
    if (!canExport) return;
    exporting = true;
    const id = conversationId;
    const title = conversation?.title?.trim() || 'Chat';
    const prompt = systemPrompt;
    const loaded = messages.map((message, i) => ({ message, created_at: meta[i]?.created_at, model: joinModel(meta[i]?.provider_key ?? '', meta[i]?.model ?? ''), compaction: meta[i]?.compaction }));
    const older: typeof loaded = [];
    try {
      for (let cursor = historyTruncated ? historyCursor : ''; id && cursor;) {
        const res = await listPlaygroundMessages(id, { limit: 200, before: cursor });
        older.unshift(...(res.data ?? []).map(m => ({ message: toChatMessage(m), created_at: m.created_at, model: joinModel(m.provider_key, m.model), compaction: m.data?.[COMPACTION_FLAG] === true })));
        const next = res.meta?.next_before ?? '';
        cursor = next === cursor ? '' : next;
      }
      const chat = { title, system_prompt: prompt, entries: [...older, ...loaded] };
      downloadText(chatExportName(title, format), format === 'json' ? chatJSON(chat) : chatMarkdown(chat));
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Failed to export the chat'), 'alert');
    } finally {
      exporting = false;
    }
  }

  interface BuiltinCommand { name: string; description: string; args?: string; disabled?: boolean; run: (args: string) => void }

  let builtinCommands = $derived<BuiltinCommand[]>([
    { name: 'btw', args: '<question>', description: 'Ask a side question about this chat; the answer is not added to the conversation', disabled: !selectedModel || isLocalModelRef(selectedModel), run: args => void askSideQuestion(args) },
    { name: 'goal', args: '<text> | pause | resume | clear', description: 'Set a goal; the agent keeps working until it is reached', disabled: !selectedModel || streaming, run: args => goalCommand(args) },
    { name: 'compact', args: '[focus]', description: 'Summarize the conversation so far and continue from the summary', disabled: !canCompact, run: args => void compactConversation(args) },
    { name: 'new', description: 'Start a new chat', run: () => newConversation() },
    { name: 'clear', description: 'Clear the transcript (asks to confirm)', disabled: streaming || saving || messages.length === 0, run: () => { showSessionPanel = true; requestClear(); } },
    { name: 'model', description: 'Switch model', disabled: models.length === 0, run: () => (palette = 'models') },
    { name: 'preset', description: 'Apply a preset', disabled: presets.length === 0, run: () => (palette = 'presets') },
    { name: 'effort', description: 'Set reasoning effort', disabled: reasoningEffortOptions.length === 0, run: () => (palette = 'effort') },
    { name: 'shell', description: 'Choose how shell commands are approved (ask, auto, allow all)', disabled: !(developerTools && developerAvailable), run: () => (palette = 'shell') },
    { name: 'tools', description: 'Open the workbench', run: () => openWorkbench('tools') },
    { name: 'share', description: 'Share a snapshot of this chat', disabled: !(sharingAvailable && conversationId && shareBoundaries.length > 0), run: () => (showShareDialog = true) },
    { name: 'export', args: '[md|json]', description: 'Download the whole chat as Markdown or JSON', disabled: !canExport, run: args => void exportChat(/^json$/i.test(args.trim()) ? 'json' : 'md') },
    { name: 'commands', description: 'Create and edit your own commands', run: () => openWorkbench('commands') },
  ]);

  interface CommandSuggestion { name: string; args?: string; description: string; scope: 'built-in' | 'personal' | 'workspace' | 'mcp'; disabled?: boolean }

  let commandIndex = $state(0);
  let commandMenuDismissed = $state('');
  let commandQuery = $derived(pendingImages.length === 0 ? slashQuery(userInput) : null);
  let commandSuggestions = $derived.by((): CommandSuggestion[] => {
    if (commandQuery === null || commandMenuDismissed === userInput) return [];
    const all: CommandSuggestion[] = [
      ...builtinCommands.map(c => ({ name: c.name, args: c.args, description: c.description, scope: 'built-in' as const, disabled: c.disabled })),
      ...customCommands.map(c => ({ name: c.name, args: /\$(ARGUMENTS|[1-9])/.test(c.template) ? '[args]' : undefined, description: c.description || c.template.split('\n')[0], scope: c.scope })),
      ...mcpPromptCommands.map(p => ({
        name: mcpPromptCommandName(p),
        args: p.arguments?.length ? p.arguments.map(a => a.required ? `<${a.name}>` : `[${a.name}]`).join(' ') : undefined,
        description: p.description || `MCP prompt from ${p.server}`,
        scope: 'mcp' as const,
      })),
    ];
    const q = commandQuery;
    return all
      .filter(c => !q || c.name.includes(q))
      .sort((a, b) => Number(!b.name.startsWith(q)) - Number(!a.name.startsWith(q)));
  });
  $effect(() => { void commandQuery; commandIndex = 0; });
  // Focus stays in the composer, so aria-activedescendant alone never scrolls
  // the list; keep the keyboard-selected command visible.
  $effect(() => {
    if (commandSuggestions.length === 0) return;
    document.getElementById(`command-option-${commandIndex}`)?.scrollIntoView({ block: 'nearest' });
  });

  /** Fill the composer with the chosen command, ready for arguments. */
  function pickCommand(c: CommandSuggestion | undefined, run: boolean) {
    if (!c || c.disabled) return;
    // `[x]` arguments are optional, so Enter runs the command at once; Tab (or
    // a required `<x>`) fills the composer so arguments can follow.
    const needsArgs = !!c.args?.startsWith('<');
    if (run && !needsArgs) {
      userInput = `/${c.name}`;
      void sendMessage();
      return;
    }
    userInput = `/${c.name} `;
    tick().then(() => composerInput?.focus());
  }

  /** Runs a built-in or custom command. Returns false when the name is unknown. */
  function runSlashCommand(name: string, args: string): boolean {
    const builtin = builtinCommands.find(c => c.name === name);
    if (builtin) {
      if (builtin.disabled) { addToast(`/${name} is not available right now.`, 'warn'); return true; }
      userInput = '';
      builtin.run(args);
      return true;
    }
    const custom = customCommands.find(c => c.name === name);
    if (!custom) {
      const prompt = mcpPromptCommands.find(p => mcpPromptCommandName(p) === name);
      if (!prompt) return false;
      void runMCPPromptCommand(prompt, args);
      return true;
    }
    if (!setupReady()) return true;
    const text = expandCommandTemplate(custom.template, args).trim();
    if (!text) { addToast(`/${name} expanded to an empty message.`, 'warn'); return true; }
    userInput = '';
    const previousModel = selectedModel;
    // A command bound to a model runs that one message on it, then hands the
    // conversation back to the model it was on.
    if (custom.model && custom.model !== selectedModel) {
      if (!models.includes(custom.model)) {
        const hint = custom.scope === 'workspace' && !custom.can_edit ? ' Copy it to your commands (tools → Commands → copy to me) and choose a model you can use.' : '';
        addToast(`/${name} uses ${custom.model}, which is not available.${hint}`, 'alert');
        userInput = `/${name}${args ? ' ' + args : ''}`;
        return true;
      }
      selectedModel = custom.model;
    }
    const items = [...queuedMessages, queuedMessage(text, [])];
    queuedMessages = [];
    void runUserTurn(items).finally(() => { if (custom.model) selectedModel = previousModel; });
    return true;
  }

  /**
   * /server:prompt: fetch the MCP prompt from its set and send the rendered
   * text as an ordinary user message, like a custom command template.
   */
  async function runMCPPromptCommand(prompt: MCPPromptCommand, args: string) {
    if (!setupReady()) return;
    const { values, missing } = mcpPromptArguments(prompt.arguments, args);
    if (missing.length > 0) {
      addToast(`/${mcpPromptCommandName(prompt)} needs: ${missing.join(', ')}`, 'warn');
      return;
    }
    const typed = userInput;
    userInput = '';
    try {
      const text = (await getMCPSetPrompt(prompt.set, prompt.server, prompt.name, values)).trim();
      if (!text) { addToast(`The MCP prompt "${prompt.name}" is empty.`, 'warn'); userInput = typed; return; }
      const items = [...queuedMessages, queuedMessage(text, [])];
      queuedMessages = [];
      void runUserTurn(items);
    } catch (e: any) {
      userInput = typed;
      addToast(e?.response?.data?.message || e?.message || 'Failed to load the MCP prompt', 'alert');
    }
  }

  /**
   * /btw <question>: one tools-off call to the selected model with the context
   * the model currently sees plus the question. The answer opens in a dialog
   * and is neither stored nor sent with later messages (OpenCode's /btw).
   * It runs beside a turn without disturbing it.
   */
  async function askSideQuestion(question: string) {
    question = question.trim();
    if (!question) { addToast('Usage: /btw <question>', 'warn'); return; }
    if (!selectedModel || isLocalModelRef(selectedModel)) return;
    sideQuestion?.controller.abort();
    const controller = new AbortController();
    const state = { question, answer: '', busy: true, error: '', controller };
    sideQuestion = state;
    const pair = { model: selectedModel, sessionId: conversationId || scratchSessionId || '' };
    try {
      // The saved transcript goes by reference; unsaved messages stay inline.
      const context = { systemPrompt: [systemPrompt.trim(), ...skillSystemPrompts].filter(Boolean).join('\n\n') };
      const settled = messages.filter((m, i) => !(i === messages.length - 1 && m.role === 'assistant' && streaming));
      const { reqMessages, needsPrefix } = await buildRequestMessages(context, settled, false, () => controller.signal.throwIfAborted());
      reqMessages.push({ role: 'user', content: `Side question (answer briefly; do not continue the task, do not call tools): ${question}` });
      await streamChatCompletion('api/v1/chats/completions', {
        model: pair.model,
        messages: reqMessages,
        tool_choice: 'none',
        stream: true,
        at_conversation_id: conversationId || undefined,
        at_history_before: historyTruncated && needsPrefix ? (meta[0]?.id || historyCursor) : undefined,
        metadata: pair.sessionId ? { session_id: pair.sessionId } : undefined,
      }, {
        requireComplete: true,
        onDelta: delta => { if (sideQuestion === state) sideQuestion = { ...state, answer: (state.answer = mergeDeltaContent(state.answer, delta) as string) }; },
        onToolCalls: () => {},
        onError: () => {},
      }, controller.signal, { 'x-at-trace-name': 'chats side question' });
      if (sideQuestion?.controller === controller) sideQuestion = { ...state, busy: false };
    } catch (e: any) {
      if (sideQuestion?.controller === controller && e?.name !== 'AbortError') sideQuestion = { ...state, busy: false, error: e?.message || 'The side question failed' };
    }
  }

  function closeSideQuestion() {
    sideQuestion?.controller.abort();
    sideQuestion = null;
  }

  // ─── Compaction ───


  /**
   * /compact: ask the current model for a summary of everything the model
   * would currently see, store it as an assistant message marked as a
   * compaction, and start later model calls from it. The transcript above
   * stays visible and stored; only the context sent upstream shrinks.
   */
  async function compactConversation(instructions: string) {
    if (!canCompact) return;
    if (!setupReady()) return;
    if (!(await presenceAllowsTurn())) return;
    const turn = beginTurn();
    if (!turn) return;
    compacting = true;
    try {
      repairInterruptedTail(turn.model);
      await persistPending();
      turnLifecycle.assert(turn);
      const before = contextTokens;
      const after = await storeCompaction(turn, 'manual', instructions);
      await persistPending();
      addToast(before > 0 ? `Compacted ${before.toLocaleString('en-US')} tokens of context into a ${after.toLocaleString('en-US')}-token summary.` : 'Conversation compacted.', 'info');
    } catch (e) {
      if (turnLifecycle.current(turn) && !turn.controller.signal.aborted && (e as Error).name !== 'AbortError') {
        turn.failed = true;
        addToast((e as Error).message || 'Compaction failed', 'alert');
      }
    } finally {
      compacting = false;
      finishTurn(turn);
      continueWithQueue(turn);
    }
  }

  /**
   * Replace what the model sees with a checkpoint: a structured summary and
   * the newest messages as text (chat-compaction.ts). The conversation is sent
   * unchanged where it fits, which reuses the prompt cache, else as a text
   * transcript that is shortened until the provider takes it. Returns the
   * checkpoint's size in tokens.
   */
  async function storeCompaction(turn: TurnContext, reason: 'manual' | 'auto' | 'overflow', focus = ''): Promise<number> {
    const boundary = compactionStart(meta.map(m => m?.compaction));
    const active = messages.slice(Math.max(0, boundary));
    const more = historyTruncated && boundary < 0;
    const local = isLocalModelRef(turn.model);
    const list = active.map(compactionEntry);
    const window = contextWindowOf(turn.model);
    const ceiling = compactionCeiling(window || 200_000);
    const tail = recentTail(list, Math.min(COMPACT_KEEP, Math.floor(ceiling / 4)), more);
    const prompt = compactionPrompt(!!list[0] && isCheckpoint(list[0].text), focus);
    const used = activeContext().tokens;
    const spent: ChatUsage[] = [];

    let summary = '';
    let target = ceiling;
    let asText = reason === 'overflow' || (local && more) || (window > 0 && used > summaryRoom(window));
    if (reason === 'overflow') target = Math.min(ceiling, Math.floor(Math.max(used, more ? ceiling : 0) * 0.85));
    if (!asText) {
      const { reqMessages, needsPrefix } = await buildRequestMessages(turn, messages.slice(), local);
      try {
        summary = await writeSummary(turn, [...reqMessages, { role: 'user', content: prompt }], needsPrefix, true, spent);
      } catch (e) {
        if (!turnLifecycle.current(turn) || !isContextOverflowMessage((e as Error).message || '')) throw e;
        asText = true;
      }
    }
    if (asText) {
      const older = more ? await olderForSummary(turn, target * 8) : { list: [], more: false };
      const source = [...older.list, ...list.slice(0, tail.start)];
      for (let attempt = 0; ; attempt++) {
        const reqMessages: RequestMessage[] = turn.systemPrompt ? [{ role: 'system', content: turn.systemPrompt }] : [];
        reqMessages.push({ role: 'user', content: `${compactionTranscript(source, target, older.more)}\n\n${prompt}` });
        try {
          summary = await writeSummary(turn, reqMessages, false, false, spent);
          break;
        } catch (e) {
          if (attempt >= 4 || !turnLifecycle.current(turn) || !isContextOverflowMessage((e as Error).message || '')) throw e;
          target = Math.floor(target * 0.7);
        }
      }
    }
    const content = checkpointMessage(summary, tail.text);
    const pair = splitModel(turn.model);
    const calls = spent.map(callUsage);
    const usage = calls.length === 0 ? undefined : calls.reduce((a, b) => ({
      prompt: a.prompt + b.prompt, completion: a.completion + b.completion,
      ...(a.cost_cents !== undefined || b.cost_cents !== undefined ? { cost_cents: (a.cost_cents ?? 0) + (b.cost_cents ?? 0) } : {}),
    }));
    messages = [...messages, { role: 'assistant', content }];
    meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [], compaction: true, ...(usage ? { usage } : {}) }];
    const after = Math.round(content.length / 4);
    contextTokens = after;
    completionTokens = 0;
    totalTokens = after;
    scrollToBottom();
    return after;
  }

  function compactionEntry(m: ChatMessage): CompactionMessage {
    const attached = Array.isArray(m.content) ? m.content.filter(p => p.type !== 'text').map(p => `[Attached ${p.name || p.file?.filename || p.type}]`) : [];
    return {
      role: m.role,
      text: [getTextContent(m.content), ...attached].filter(Boolean).join('\n'),
      calls: m.tool_calls?.map(c => ({ name: c.function.name, args: c.function.arguments })),
    };
  }

  /** Messages this page has not loaded, newest pages first until `limit` characters. */
  async function olderForSummary(turn: TurnContext, limit: number): Promise<{ list: CompactionMessage[]; more: boolean }> {
    let list: CompactionMessage[] = [];
    let cursor = historyCursor;
    let size = 0;
    while (conversationId && cursor && size < limit) {
      const res = await listPlaygroundMessages(conversationId, { limit: 200, before: cursor });
      turnLifecycle.assert(turn);
      const rows = res.data ?? [];
      const summary = compactionStart(rows.map(m => m.data?.[COMPACTION_FLAG] === true));
      const page = rows.slice(Math.max(0, summary)).map(m => compactionEntry(toChatMessage(m)));
      size += page.reduce((n, m) => n + m.text.length, 0);
      list = [...page, ...list];
      const next = res.meta?.next_before ?? '';
      cursor = summary >= 0 || next === cursor ? '' : next;
    }
    return { list, more: !!cursor };
  }

  /** One summary; a reply that ignores the template gets one reminder. */
  async function writeSummary(turn: TurnContext, reqMessages: RequestMessage[], withPrefix: boolean, withTools: boolean, spent: ChatUsage[]): Promise<string> {
    const localTarget = isLocalModelRef(turn.model) ? localProviderFor(turn.model) : null;
    const tools = withTools ? turn.tools : [];
    for (let attempt = 0; attempt < 2; attempt++) {
      let reply = '';
      const callbacks: StreamCallbacks = {
        requireComplete: true,
        mintMissingToolCallIds: !!localTarget,
        onDelta: delta => { reply = mergeDeltaContent(reply, delta) as string; },
        onToolCalls: () => {},
        onError: error => addToast(error, 'alert'),
        onUsage: u => { spent.push(u); },
      };
      const request: RequestMessage[] = attempt === 0 ? reqMessages : [...reqMessages, { role: 'user', content: COMPACTION_NUDGE }];
      if (localTarget) {
        await runLocalProviderCompletion({ ...turn, tools }, localTarget, request, callbacks);
      } else {
        await streamChatCompletion('api/v1/chats/completions', {
          messages: request,
          tools: tools.length > 0 ? tools : undefined,
          reasoning_effort: turn.reasoning || undefined,
          stream: true,
          stream_options: { include_usage: true },
          model: turn.model,
          at_conversation_id: conversationId || undefined,
          at_history_before: withPrefix && historyTruncated ? (meta[0]?.id || historyCursor) : undefined,
          metadata: { session_id: turn.sessionId },
        }, callbacks, turn.controller.signal, { 'x-at-trace-id': turn.traceId, 'x-at-trace-name': 'chats compaction' });
      }
      turnLifecycle.assert(turn);
      const text = getTextContent(reply).trim();
      if (isStructuredSummary(text)) return text;
    }
    throw new Error('The model did not write a summary in the required format; nothing was compacted.');
  }

  /** Expected size of the next request, from the latest checkpoint on. */
  function activeContext() {
    const start = Math.max(0, compactionStart(meta.map(m => m?.compaction)));
    return contextEstimate(messages.slice(start).map((m, i) => ({
      chars: getTextContent(m.content).length + (m.tool_calls ?? []).reduce((n, c) => n + c.function.arguments.length, 0),
      usage: meta[start + i]?.usage,
      compaction: meta[start + i]?.compaction,
    })));
  }

  /**
   * The model rejected the turn's request as longer than its context window.
   * Summarize what the model would have seen from a transcript clipped to fit,
   * store it as a compaction, and ask the model to carry on. Runs once per
   * turn; a second overflow is reported as an error.
   */
  async function autoCompactAfterOverflow(turn: TurnContext): Promise<void> {
    turn.autoCompacted = true;
    const request = latestRequest();
    const after = await storeCompaction(turn, 'overflow');
    await continueFromSummary(turn, request, after);
  }

  /** The user's newest own message, kept word for word across a compaction. */
  function latestRequest(): string {
    const own = messages.findLast(m => m.role === 'user' && !isGoalReminder(getTextContent(m.content)));
    return own ? getTextContent(own.content) : '';
  }

  /**
   * Compact before the model's context window is full, so the summary is
   * written from the whole context instead of a clipped one. Only when the
   * window is known; otherwise the provider's refusal decides.
   */
  async function compactAhead(turn: TurnContext): Promise<void> {
    if (turn.compactAheadFailed || turn.autoCompacted) return;
    const start = Math.max(0, compactionStart(meta.map(m => m?.compaction)));
    if (!shouldCompact(activeContext(), contextWindowOf(turn.model), historyTruncated && start === 0)) return;
    const request = latestRequest();
    try {
      const after = await storeCompaction(turn, 'auto');
      turn.autoCompacted = true;
      await continueFromSummary(turn, request, after);
    } catch (e) {
      if (!turnLifecycle.current(turn) || turn.controller.signal.aborted || (e as Error).name === 'AbortError') throw e;
      turn.compactAheadFailed = true;
    }
  }

  async function continueFromSummary(turn: TurnContext, request: string, after: number): Promise<void> {
    const pair = splitModel(turn.model);
    messages = [...messages, { role: 'user', content: continueAfterCompaction(request) }];
    meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [] }];
    await persistPending();
    turnLifecycle.assert(turn);
    addToast(`The model's context was nearly full; the conversation was compacted into a ${after.toLocaleString('en-US')}-token summary.`, 'info');
  }

  /** Append queued entries as user messages, in the order they were written. */
  function appendUserMessages(items: QueuedChatMessage<PendingAttachment>[], model: string) {
    const pair = splitModel(model);
    for (const item of items) {
      const content = userMessageContent(item.text, item.attachments, a => attachmentPart(a) as ContentPart) as string | ContentPart[];
      messages = [...messages, { role: 'user', content }];
      meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: item.attachments.filter(i => i.modality !== 'text').map(i => i.name) }];
    }
  }

  /**
   * Deliver everything queued into the running turn. Called between steps —
   * after tool results or once the model has answered — so the next model
   * call sees the new messages. Returns whether anything was delivered.
   */
  async function drainQueue(turn: TurnContext): Promise<boolean> {
    if (queuedMessages.length === 0) return false;
    const items = queuedMessages;
    queuedMessages = [];
    appendUserMessages(items, turn.model);
    scrollToBottom();
    await persistPending();
    turnLifecycle.assert(turn);
    return true;
  }

  /** After a turn: a message queued too late to join it starts the next one. */
  function continueWithQueue(turn: TurnContext) {
    if ((turn.controller.signal.aborted && !turn.interrupted) || turn.failed || disposed) return;
    if (turnLifecycle.generation() !== turn.generation) return;
    // A child that finished as the turn ended reports in a turn of its own.
    if (queuedMessages.length === 0 && !streaming && subagents.some(r => !r.reported && subagentTerminal(r.status))) {
      void deliverSubagentReports(turn.generation);
      return;
    }
    if (queuedMessages.length === 0 || streaming) return;
    const items = queuedMessages;
    queuedMessages = [];
    void runUserTurn(items);
  }

  /**
   * Stop the running step and continue at once with everything queued (and
   * whatever is in the composer). Unlike waiting for the next step boundary,
   * this cuts a long generation or tool call short.
   */
  function interruptAndSend() {
    if (chatRecording || chatTranscribing) return;
    if (userInput.trim() || pendingImages.length > 0) {
      if (pendingRefusals.length > 0) { addToast(pendingRefusals[0], 'alert'); return; }
      queuedMessages = [...queuedMessages, queuedMessage(pasted.expand(userInput).trim(), pendingImages)];
      userInput = '';
      pasted.clear();
      pendingImages = [];
    }
    if (queuedMessages.length === 0) return;
    if (backgroundRunActive) {
      backgroundInterrupted = true;
      if (activeTurn) activeTurn.interrupted = true;
      void stopBackgroundRun();
      return;
    }
    if (!streaming || !activeTurn) { sendQueuedNow(); return; }
    activeTurn.interrupted = true;
    activeTurn.controller.abort();
  }

  /**
   * Close what an interrupted turn left open so the next model call is valid:
   * unanswered tool calls get an explicit "interrupted" result (providers
   * reject unpaired calls) and an empty unsaved placeholder is dropped.
   */
  function repairInterruptedTail(model: string, keep: ReadonlySet<string> = new Set(), approvalsWait = false) {
    const last = messages.length - 1;
    if (isEmptyAssistant(messages[last]) && meta[last]?.sequence === null) {
      messages = messages.slice(0, -1);
      meta = meta.slice(0, -1);
    }
    // Calls the reader just decided on are run by the server, not closed here.
    const open = unansweredToolCalls(messages).filter(id => !keep.has(id));
    if (open.length === 0) return;
    const pair = splitModel(model);
    const questions = new Set(messages.flatMap(m => m.tool_calls ?? []).filter(c => c.function.name === QUESTION_TOOL).map(c => c.id));
    // A background run leaves commands open for approval; elsewhere an open command was interrupted.
    const commands = new Set(approvalsWait ? messages.flatMap(m => m.tool_calls ?? []).filter(c => DEVELOPER_SHELL_TOOLS.includes(c.function.name)).map(c => c.id) : []);
    for (const id of open) {
      const content = questions.has(id) ? 'The user did not answer this question and wrote a new message instead.' : commands.has(id) ? 'The user did not approve this command and wrote a new message instead. It did not run.' : INTERRUPTED_TOOL_RESULT;
      messages = [...messages, { role: 'tool', content, tool_call_id: id }];
      meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [] }];
    }
  }

  function removeQueued(id: string) {
    queuedMessages = takeQueued(queuedMessages, id)[0];
  }

  /** Move a queued entry back into the composer for editing. */
  function editQueued(id: string) {
    const [rest, item] = takeQueued(queuedMessages, id);
    if (!item) return;
    queuedMessages = rest;
    // Canvas edits riding the message go back to waiting, not into the text.
    const { text, edits } = visibleUserText(item.text);
    for (const edit of edits) {
      if (!pendingArtifactEdits.some(e => e.id === edit.id)) pendingArtifactEdits = [...pendingArtifactEdits, edit];
    }
    userInput = userInput.trim() ? `${userInput}\n${text}` : text;
    pendingImages = [...pendingImages, ...item.attachments];
  }

  /** Send what is queued now — after Stop or a failed turn left it waiting. */
  function sendQueuedNow() {
    if (streaming || queuedMessages.length === 0 || !selectedModel) return;
    if (!setupReady()) return;
    const items = queuedMessages;
    queuedMessages = [];
    void runUserTurn(items);
  }

  async function runUserTurn(items: QueuedChatMessage<PendingAttachment>[]) {
    if (backgroundRunsOn) { await runBackgroundTurn(items); return; }
    const turn = beginTurn();
    if (!turn) {
      queuedMessages = [...items, ...queuedMessages];
      return;
    }
    const first = items[0];
    try {
      repairInterruptedTail(turn.model);
      appendUserMessages(items, turn.model);
      confirmClear = false;
      // Sending is a request to see the answer: follow it even if the reader
      // had scrolled up.
      scrollToBottom(true);

      // Lazily promote the scratch buffer. A failure here is survivable: the
      // turn still runs, it just stays unsaved.
      if (!conversationId) {
        try {
          await ensureConversation(first?.text || first?.attachments[0]?.name || 'Chat conversation');
        } catch (e) {
          turnLifecycle.assert(turn);
          addToast(playgroundErrorMessage(e, 'Could not start a saved conversation — this turn runs unsaved'), 'alert');
        }
      }
      turnLifecycle.assert(turn);
      turn.sessionId = conversationId || scratchSessionId;

      // Persist the question BEFORE answering it, preserving its send time and
      // keeping it in history even if the turn never finishes. Failed writes
      // remain unsaved in memory and ride the next append.
      await persistPending();
      turnLifecycle.assert(turn);
      await runCompletion(turn);
      if (!turnLifecycle.current(turn)) return;
      await persistPending();
    } catch (e) {
      if (turnLifecycle.current(turn) && !turn.controller.signal.aborted && (e as Error).name !== 'AbortError') {
        turn.failed = true;
        addToast((e as Error).message || 'Chat request failed', 'alert');
      }
    } finally {
      finishTurn(turn);
      continueWithQueue(turn);
    }
  }

  /**
   * Restored history carries image descriptors that no provider accepts. A
   * stored one is re-inlined from media storage — lazily, only for the messages
   * actually going upstream, and cached per id for the page session. Anything
   * that cannot be recovered becomes text, so a missing image never fails the
   * turn.
   */
  async function outgoingContent(content: string | ContentPart[], role = 'user'): Promise<string | ContentPart[]> {
    if (typeof content === 'string') return content;
    if (role === 'assistant') return assistantOutgoingContent(content);
    const parts: ContentPart[] = [];
    for (const part of content) {
      if (part.type === 'file' && part.attachment) {
        // A user attachment (PDF, audio, video): re-inline from media storage.
        const label = part.name || 'attachment';
        const url = part.media_id ? await mediaDataUrl(part.media_id) : '';
        const modality = attachmentModality(label, part.mime_type || '');
        if (url && modality && modality !== 'text') {
          parts.push(attachmentPart({ name: label, mime: part.mime_type || '', modality, dataUrl: url, size: part.bytes || 0 }) as ContentPart);
        } else {
          parts.push({ type: 'text', text: `[attachment "${label}" ${part.media_id ? 'could not be loaded from history' : 'was not saved to history'}]` });
        }
        continue;
      }
      if (part.type === 'file') {
        // Delivered artifacts are for the reader; the model already saw them
        // named in the tool result, so only a short reference goes upstream.
        parts.push({ type: 'text', text: `[file "${part.name || 'file'}" (${part.mime_type || 'unknown type'}) delivered to the user]` });
        continue;
      }
      if (part.type !== 'image') {
        parts.push(part);
        continue;
      }
      const label = part.name || 'attachment';
      const url = part.media_id ? await mediaDataUrl(part.media_id) : '';
      if (url) parts.push({ type: 'image_url', image_url: { url } });
      else if (part.media_id) parts.push({ type: 'text', text: `[image "${label}" could not be loaded from history]` });
      else parts.push({ type: 'text', text: `[image "${label}" was not saved to history]` });
    }
    return parts;
  }

  function beginTurn(): TurnContext | null {
    // Another device answers this conversation: watch it or take it over.
    if (presenceWatching) {
      addToast(`A turn is running on ${presenceWatching.device || 'another device'}. Take over to continue here.`, 'warn');
      return null;
    }
    const base = turnLifecycle.begin();
    if (!base) return null;
    if (!conversationId && !scratchSessionId) {
      scratchSessionId = `chats-${Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('')}`;
    }
    const turn: TurnContext = Object.assign(base, {
      model: selectedModel,
      reasoning: effectiveReasoningEffort,
      systemPrompt: [systemPrompt.trim(), ...skillSystemPrompts].filter(Boolean).join('\n\n'),
      tools: JSON.parse(JSON.stringify(discoveredTools)) as ToolDefinition[],
      sources: { ...toolSourceMap },
      developer: { mcp_only: !developerTools, mcp: selectedDeveloperMCP?.slice(), space: developerSpace, spaces: [...developerExtraSpaces] },
      sessionId: conversationId || scratchSessionId,
      maxIterations,
    });
    if (goal?.status === 'active') {
      turn.goal = true;
      turn.systemPrompt = [turn.systemPrompt, goalSystemPrompt(goal)].filter(Boolean).join('\n\n');
      turn.tools.push(GOAL_TOOL_DEFINITION);
      turn.sources[GOAL_TOOL] = { type: 'frontend' };
    }
    turnTraceId = turn.traceId;
    turnSkillRuns = []; skillRunProgress = {}; turnArtifacts = [];
    streaming = true;
    abortController = turn.controller;
    activeTurn = turn;
    // Claim the conversation now, not at the next poll.
    schedulePresence(0);
    return turn;
  }

  function finishTurn(turn: TurnContext) {
    if (!turnLifecycle.current(turn)) return;
    streaming = false;
    abortController = null;
    activeTool = null;
    activeTurn = null;
    turnLifecycle.finish(turn);
    schedulePresence(0);
    if (warmCache && !turn.failed) cacheWarmer.activity();
  }

  /**
   * One warm request: the same prefix a real turn sends (system prompt,
   * tools, transcript by reference), a one-line prompt and a one-token
   * answer. Nothing is stored; usage is accounted like any request.
   */
  async function sendWarmRequest() {
    const turnModel = selectedModel;
    const controller = new AbortController();
    warmController = controller;
    try {
      const context = { systemPrompt: [systemPrompt.trim(), ...skillSystemPrompts].filter(Boolean).join('\n\n') };
      const { reqMessages, needsPrefix } = await buildRequestMessages(context, messages.slice(), false, () => controller.signal.throwIfAborted());
      reqMessages.push({ role: 'user', content: WARM_PROMPT });
      await streamChatCompletion('api/v1/chats/completions', {
        model: turnModel,
        messages: reqMessages,
        tools: discoveredTools.length > 0 ? discoveredTools : undefined,
        tool_choice: discoveredTools.length > 0 ? 'none' : undefined,
        max_tokens: 1,
        stream: true,
        at_conversation_id: conversationId || undefined,
        at_history_before: historyTruncated && needsPrefix ? (meta[0]?.id || historyCursor) : undefined,
        metadata: { session_id: conversationId },
      }, { onDelta: () => {}, onToolCalls: () => {}, onError: () => {} }, controller.signal, { 'x-at-trace-name': 'chats cache warming' });
    } finally {
      if (warmController === controller) warmController = null;
    }
  }

  async function runCompletion(turn: TurnContext) {
    try {
      const budget = turn.goal && !turn.maxIterations ? GOAL_DEFAULT_STEPS : effectiveMaxIterations(turn.maxIterations);
      const complete = await runChatIterations(budget, () => runCompletionStep(turn), () => turnLifecycle.assert(turn));
      if (!complete) {
        pauseGoal(`Paused after ${budget} steps.`);
        const pair = splitModel(turn.model);
        messages = [...messages, { role: 'assistant', content: `Stopped after ${budget} tool call iterations to prevent infinite loops. Raise "Max tool steps" in the workbench (Assistant tools) to allow more.` }];
        meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [] }];
      }
    } catch (e) {
      if (turnLifecycle.current(turn) && !turn.controller.signal.aborted && (e as Error).name !== 'AbortError') addToast((e as Error).message || 'Chat request failed', 'alert');
    }
  }

  /**
   * One model call to a local provider, made by this browser. The stream is
   * parsed by the same reader as server completions; the call is reported to
   * Traces as a client-asserted, unpriced generation.
   */
  async function runLocalProviderCompletion(
    turn: TurnContext,
    target: { provider: LocalChatProvider; model: string },
    reqMessages: Array<Record<string, any>>,
    callbacks: StreamCallbacks,
  ): Promise<void> {
    const { provider, model } = target;
    const started = performance.now();
    let usage: ChatUsage | null = null;
    let finish = '';
    let output = '';
    let failure = '';
    try {
      const secrets = await localProviderSecretsFor(provider);
      turnLifecycle.assert(turn);
      const body: Record<string, unknown> = {
        model,
        messages: reqMessages,
        stream: true,
        stream_options: { include_usage: true },
      };
      if (turn.tools.length > 0) body.tools = turn.tools;
      if (turn.reasoning) body.reasoning_effort = turn.reasoning;
      try {
        await streamChatCompletion(
          localProviderEndpoint(provider.base_url, 'chat/completions'),
          body as any,
          {
            ...callbacks,
            onDelta: (delta) => {
              if (typeof delta === 'string') output += delta;
              callbacks.onDelta(delta);
            },
            onUsage: (u) => { usage = u; callbacks.onUsage?.(u); },
            onFinish: (reason) => { finish = reason; },
          },
          turn.controller.signal,
          localProviderHeaders(secrets),
        );
      } catch (e) {
        if ((e as Error)?.name === 'AbortError') throw e;
        throw describeLocalProviderError(e, provider.name, provider.base_url);
      }
    } catch (e) {
      if ((e as Error)?.name !== 'AbortError') failure = (e as Error)?.message || 'Local provider request failed';
      throw e;
    } finally {
      const u = usage as ChatUsage | null;
      void reportLocalGeneration({
        trace_id: turn.traceId,
        session_id: turn.sessionId,
        provider: provider.name,
        model,
        status: failure ? 'error' : 'ok',
        latency_ms: Math.round(performance.now() - started),
        finish_reason: finish || undefined,
        error: failure || undefined,
        input_tokens: u?.prompt_tokens ?? 0,
        output_tokens: u?.completion_tokens ?? 0,
        input: JSON.stringify(reqMessages.slice(-4)),
        output,
      });
    }
  }

  type RequestMessage = { role: string; content: any; tool_calls?: any[]; tool_call_id?: string } | { at_message_id: string };

  /**
   * The messages a model call sends: the system prompt, then the transcript
   * from the latest compaction summary on. Earlier messages stay on screen but
   * no longer reach the model. Saved rows go by reference unless the call is
   * made by this browser (a local provider), which needs them inline.
   */
  async function buildRequestMessages(turn: Pick<TurnContext, 'systemPrompt'> & Partial<TurnContext>, history: ChatMessage[], inline: boolean, assertCurrent: () => void = () => turnLifecycle.assert(turn as TurnContext)) {
    const reqMessages: RequestMessage[] = [];
    if (turn.systemPrompt) reqMessages.push({ role: 'system', content: turn.systemPrompt });
    const boundary = compactionStart(meta.slice(0, history.length).map(m => m?.compaction));
    const contextStart = Math.max(0, boundary);
    for (const [index, m] of history.entries()) {
      if (index < contextStart) continue;
      if (conversationId && meta[index]?.id && !inline) {
        reqMessages.push({ at_message_id: meta[index].id! });
        continue;
      }
      // A checkpoint is context for the model, not something it said.
      const msg: any = { role: meta[index]?.compaction ? 'user' : m.role, content: await outgoingContent(m.content, m.role) };
      assertCurrent();
      if (m.tool_calls) msg.tool_calls = m.tool_calls;
      if (m.tool_call_id) msg.tool_call_id = m.tool_call_id;
      reqMessages.push(msg);
    }
    // Unloaded older rows are fetched by the server only when no summary in
    // this page already replaces them.
    return { reqMessages, contextStart, needsPrefix: boundary < 0 };
  }

  /**
   * Agent messages other chats on this project left for this one join the
   * transcript as a user message before the next model call, as in a
   * background run. A failed claim leaves them for the next step.
   */
  async function deliverAgentMessages(turn: TurnContext) {
    if (!conversationId || !Object.values(turn.sources).some(s => s.type === 'agent')) return;
    let text = '';
    try { text = await claimChatInbox(conversationId, turn.controller.signal); } catch { return; }
    turnLifecycle.assert(turn);
    if (!text) return;
    const pair = splitModel(turn.model);
    messages = [...messages, { role: 'user', content: text }];
    meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [] }];
    scrollToBottom();
    await persistPending();
    turnLifecycle.assert(turn);
  }

  async function runCompletionStep(turn: TurnContext): Promise<boolean> {
    turnLifecycle.assert(turn);
    await deliverAgentMessages(turn);
    await deliverSubagentReportsIntoTurn(turn);
    await compactAhead(turn);
    turnLifecycle.assert(turn);
    const turnPair = splitModel(turn.model);
    const history = messages.slice();
    const sessionId = turn.sessionId;

    // Add assistant placeholder. It records the pair selected right now, so a
    // mid-conversation switch is attributed to the turn that used it.
    // The stamp stays empty until the response finishes: an entry that is
    // still streaming has no completion time, and showing the start time under
    // a growing answer would date it minutes early.
    messages = [...messages, { role: 'assistant', content: '' }];
    meta = [...meta, { sequence: null, provider_key: turnPair.provider_key, model: turnPair.model, created_at: '', imageNames: [] }];
    const placeholderIdx = messages.length - 1;
    const controller = turn.controller;

    // Accumulate tool calls from the stream
    let pendingToolCalls: ToolCall[] = [];

    try {
      // A local model is called by this browser, so the server cannot fill in
      // history by reference: every message goes inline, and an unloaded
      // prefix is loaded first rather than silently dropped from context.
      const localTarget = isLocalModelRef(turn.model) ? localProviderFor(turn.model) : null;
      if (localTarget && historyTruncated && !meta.some(m => m.compaction)) {
        throw new Error('Load older messages first: a local provider needs the whole conversation in this page.');
      }

      const { reqMessages, needsPrefix } = await buildRequestMessages(turn, history, !!localTarget);

      const callbacks: StreamCallbacks = {
        requireComplete: true,
        mintMissingToolCallIds: !!localTarget,
        onDelta: (deltaContent) => {
          turnLifecycle.assert(turn);
          const lastIdx = messages.length - 1;
          const prev = messages[lastIdx];
          messages[lastIdx] = {
            ...prev,
            content: mergeDeltaContent(prev.content, deltaContent),
          };
          scrollToBottom();
        },
        onToolCalls: (toolCalls) => {
          turnLifecycle.assert(turn);
          pendingToolCalls = toolCalls;
        },
        onError: (error) => {
          addToast(error, 'alert');
        },
        onUsage: (usage) => {
          turnLifecycle.assert(turn);
          contextTokens = usage.prompt_tokens;
          completionTokens += usage.completion_tokens;
          totalTokens = contextTokens + completionTokens;
          if (meta[placeholderIdx]) meta[placeholderIdx] = { ...meta[placeholderIdx], usage: callUsage(usage) };
        },
      };

      if (localTarget) {
        await runLocalProviderCompletion(turn, localTarget, reqMessages, callbacks);
      } else {
        await streamChatCompletion(
          'api/v1/chats/completions',
          {
            model: turn.model,
            at_conversation_id: conversationId || undefined,
            at_history_before: historyTruncated && needsPrefix ? (meta[0]?.id || historyCursor) : undefined,
            metadata: { session_id: sessionId },
            messages: reqMessages,
            tools: turn.tools.length > 0 ? turn.tools : undefined,
            reasoning_effort: turn.reasoning || undefined,
            stream: true,
            stream_options: { include_usage: true },
          },
          callbacks,
          controller.signal,
          { 'x-at-trace-id': turn.traceId },
        );
      }
      turnLifecycle.assert(turn);

      // A long turn may fill the context more than once.
      turn.autoCompacted = false;

      // The response is complete — stamp it. A turn that goes on to call tools
      // stamps here too: this assistant message is finished, the tool results
      // and the follow-up are separate entries with their own times.
      const answeredIdx = messages.length - 1;
      if (meta[answeredIdx]) meta[answeredIdx] = { ...meta[answeredIdx], created_at: new Date().toISOString() };

      // After streaming completes, check if there are tool calls to execute
      if (pendingToolCalls.length > 0) {
        // Attach tool calls to the assistant message
        const lastIdx = messages.length - 1;
        messages[lastIdx] = { ...messages[lastIdx], tool_calls: pendingToolCalls };

        // Independent calls run at the same time; results join in call order.
        await runToolBatches(pendingToolCalls, {
          describe: tc => describeToolCall(tc, turn),
          alone: tc => toolCallWaitsForReader(tc, turn),
          run: async tc => {
            const result = await executeToolCall(tc, turn);
            turnLifecycle.assert(turn);
            return result;
          },
          onStart: batch => { activeTool = { messageIndex: lastIdx, callIDs: batch.map(tc => tc.id), results: {} }; },
          onSettled: (tc, result) => {
            if (!activeTool) return;
            activeTool = {
              ...activeTool,
              callIDs: activeTool.callIDs.filter(id => id !== tc.id),
              results: { ...activeTool.results, [tc.id]: { role: 'tool', content: result, tool_call_id: tc.id } },
            };
          },
          onResult: (tc, result) => {
            if (!turnLifecycle.current(turn)) return;
            messages = [...messages, { role: 'tool', content: result, tool_call_id: tc.id }];
            meta = [...meta, { sequence: null, provider_key: turnPair.provider_key, model: turnPair.model, created_at: new Date().toISOString(), imageNames: [] }];
          },
        });
        activeTool = null;
        scrollToBottom();
        turn.goalIdle = 0;
        // Messages written while the tools ran join before the next model
        // call. Every step is saved, so closing the page loses at most one.
        if (!(await drainQueue(turn))) {
          await persistPending();
          turnLifecycle.assert(turn);
        }

        return true;
      }

      // Some models stop with nothing at all, mostly right after tool results.
      // Ask once more instead of ending the turn without an answer.
      if (!turn.emptyRetried && isEmptyAssistant(messages[messages.length - 1])) {
        turn.emptyRetried = true;
        messages = messages.slice(0, -1);
        meta = meta.slice(0, -1);
        return true;
      }

      // Background subagents that finished during this step report now and
      // the model continues; the others start a new turn when they finish.
      if (subagents.some(r => !r.reported && subagentTerminal(r.status))) {
        const before = messages.length;
        await deliverSubagentReportsIntoTurn(turn);
        if (messages.length > before) {
          await drainQueue(turn);
          return true;
        }
      }

      // The model answered while background skill runs are still unreported.
      // Ending here would drop their results, so wait for them and let the
      // model answer again with what they produced.
      const unreported = turnSkillRuns.filter(r => !r.reported);
      if (unreported.length > 0) {
        streaming = true;
        const waitKey = `wait-${turn.traceId}`;
        const report = await collectSkillRuns(unreported.map(r => r.id), waitKey, turn);
        turnLifecycle.assert(turn);
        skillRunProgress = Object.fromEntries(Object.entries(skillRunProgress).filter(([k]) => k !== waitKey));
        messages = [...messages, { role: 'user', content: `Background skill runs finished:\n\n${report}\n\nReply to me using these results.` }];
        meta = [...meta, { sequence: null, provider_key: turnPair.provider_key, model: turnPair.model, created_at: new Date().toISOString(), imageNames: [] }];
        await drainQueue(turn);
        return true;
      }

      // The turn is complete: attach the files its skill runs delivered to the
      // final answer, so they are shown there and saved with the transcript.
      if (turnArtifacts.length > 0) {
        const lastIdx = messages.length - 1;
        const last = messages[lastIdx];
        if (last?.role === 'assistant') {
          const existing: ContentPart[] = typeof last.content === 'string'
            ? (last.content ? [{ type: 'text', text: last.content }] : [])
            : [...last.content];
          const files: ContentPart[] = turnArtifacts.map(a => INLINE_IMAGE_TYPES.includes(a.content_type)
            ? { type: 'image', media_id: a.media_id, name: a.name, bytes: a.size_bytes }
            : { type: 'file', media_id: a.media_id, name: a.name, bytes: a.size_bytes, mime_type: a.content_type });
          messages[lastIdx] = { ...last, content: [...existing, ...files] };
        }
        turnArtifacts = [];
      }

      // The model answered; anything queued meanwhile continues this turn.
      if (await drainQueue(turn)) return true;
      if (await continueGoal(turn)) return true;
    } catch (e: any) {
      if (!turnLifecycle.current(turn)) throw e;
      if (controller.signal.aborted || e.name === 'AbortError') {
        // User cancelled — don't show error
      } else {
        // Remove empty assistant message on error
        const lastIdx = messages.length - 1;
        if (messages[lastIdx]?.role === 'assistant' && !getTextContent(messages[lastIdx].content)) {
          messages = messages.slice(0, -1);
          meta = meta.slice(0, -1);
        }
        if (!turn.autoCompacted && isContextOverflowMessage(e.message || '')) {
          try {
            await autoCompactAfterOverflow(turn);
            return true;
          } catch (compactErr: any) {
            if (!turnLifecycle.current(turn)) throw compactErr;
            if (controller.signal.aborted || compactErr?.name === 'AbortError') return false;
            e = new Error(`${e.message} (automatic compaction failed: ${compactErr?.message || 'unknown error'})`);
          }
        }
        turn.failed = true;
        addToast(e.message || 'Chat request failed', 'alert');
      }
    } finally {
      // An interrupted or failed response that kept its partial text is still
      // an entry in the transcript, so it is stamped when it stopped rather
      // than left undated. Idempotent: a completed response already has one.
      const endedIdx = messages.length - 1;
      if (turnLifecycle.current(turn) && messages[endedIdx]?.role === 'assistant' && meta[endedIdx] && !meta[endedIdx].created_at) {
        meta[endedIdx] = { ...meta[endedIdx], created_at: new Date().toISOString() };
      }
    }
    return false;
  }

  function stopStreaming() {
    // Stop means stop: a goal goes on only when the reader resumes it.
    pauseGoal();
    if (backgroundRunActive && conversationId) { void stopBackgroundRun(); return; }
    if (abortController) {
      abortController.abort();
    }
  }

  // Esc while the agent works: the first press only arms, a second one within
  // ESC_CONFIRM_MS interrupts (as in OpenCode), so a stray key never stops a
  // long run. With messages queued the interrupt continues with them at once,
  // like Ctrl+Enter; the composer's unsent text stays where it is.
  let escArmedAt = $state(0);
  let escArmTimer: ReturnType<typeof setTimeout> | undefined;

  function disarmEscape() {
    escArmedAt = 0;
    clearTimeout(escArmTimer);
    escArmTimer = undefined;
  }

  function escapeInterrupt() {
    const now = Date.now();
    if (!escapeConfirms(escArmedAt, now)) {
      escArmedAt = now;
      clearTimeout(escArmTimer);
      escArmTimer = setTimeout(disarmEscape, ESC_CONFIRM_MS);
      return;
    }
    disarmEscape();
    if (queuedMessages.length === 0) { stopStreaming(); return; }
    if (backgroundRunActive) {
      backgroundInterrupted = true;
      if (activeTurn) activeTurn.interrupted = true;
      void stopBackgroundRun();
      return;
    }
    if (!activeTurn) { stopStreaming(); return; }
    activeTurn.interrupted = true;
    activeTurn.controller.abort();
  }

  // A turn that ends on its own leaves nothing to confirm.
  $effect(() => { if (!streaming) untrack(disarmEscape); });
  onDestroy(() => clearTimeout(escArmTimer));

  // ─── Background runs ───

  let backgroundBlockedBy = $derived(backgroundBlocker({ model: selectedModel, frontend_tools: enabledFrontendTools }, isLocalModelRef));
  let backgroundLosses = $derived(backgroundOmissions(
    { model: selectedModel, frontend_tools: enabledFrontendTools },
    { localServers: activeLocalServers.map(s => s.name), extensions: webConnectionEnabled ? activeExtensions.map(e => e.name) : [] },
  ));

  function setBackgroundMode(on: boolean) {
    if (on && backgroundBlockedBy) { addToast(backgroundBlockedBy, 'warn'); return; }
    backgroundMode = on;
    // Part of the setup: remembered for new chats and carried by presets.
    workbenchChanged();
    // A question a run left open belongs to background mode.
    if (on) offerStoredQuestion(); else clearStoredQuestion();
  }

  /**
   * Save the question, then hand the turn to the server. The page follows the
   * run but does not own it: leaving detaches, only Stop cancels.
   */
  async function runBackgroundTurn(items: QueuedChatMessage<PendingAttachment>[], approvals: Record<string, 'once' | 'always' | 'deny'> = {}, trigger?: 'subagent') {
    if (backgroundBlockedBy) { queuedMessages = [...items, ...queuedMessages]; addToast(backgroundBlockedBy, 'warn'); return; }
    const turn = beginTurn();
    if (!turn) { queuedMessages = [...items, ...queuedMessages]; return; }
    // A report run leaves an open question or approval to the reader.
    if (!trigger) {
      clearStoredQuestion();
      clearStoredApprovals();
    }
    let started = false;
    let runEndedUnexpectedly = false;
    try {
      if (!trigger) repairInterruptedTail(turn.model, new Set(Object.keys(approvals)), true);
      appendUserMessages(items, turn.model);
      confirmClear = false;
      scrollToBottom(true);
      const first = items[0];
      if (!conversationId) await ensureConversation(first?.text || first?.attachments[0]?.name || 'Chat conversation');
      turnLifecycle.assert(turn);
      // The run reads its model, prompt and tools from the stored conversation.
      if (settingsTimer) { clearTimeout(settingsTimer); settingsTimer = null; }
      await saveSettings();
      await persistPending();
      turnLifecycle.assert(turn);
      if (meta.some(m => m.sequence === null)) throw new Error('Messages could not be saved, so the background run was not started. Retry from the toolbar.');
      started = true;
      await followBackgroundRun(conversationId, { traceId: turn.traceId, approvals, trigger });
    } catch (e) {
      const cancelled = e instanceof ChatRunError && e.cancelled;
      // A deploy cut the run short or the connection dropped with the server.
      if (started && !cancelled) runEndedUnexpectedly = true;
      if (turnLifecycle.current(turn) && !(e instanceof DOMException && e.name === 'AbortError') && !(cancelled && turn.interrupted)) {
        turn.failed = true;
        if (!cancelled) addToast((e as Error).message || 'Background run failed', 'alert');
      }
    } finally {
      backgroundInterrupted = false;
      finishTurn(turn);
      if (started && turnLifecycle.generation() === turn.generation) void refreshAfterRun(conversationId);
      continueWithQueue(turn);
      // A deploy cut the run short; the server resumes it when it is back.
      // Follow that run from here when it starts.
      if (runEndedUnexpectedly && conversationId) void followResumedRun(conversationId, turnLifecycle.generation());
    }
  }

  /**
   * After a restart the server resumes background runs it cut short. While
   * the page is open, wait for the server and attach to the resumed run, so
   * it shows live instead of looking stopped.
   */
  let followingResume = false;
  async function followResumedRun(id: string, generation: number) {
    if (followingResume || !backgroundAvailable) return;
    followingResume = true;
    let resumed = false;
    try {
      // The server takes a few seconds to start and resume; give up after
      // two minutes (the page then shows saved steps on the next open).
      for (let attempt = 0; attempt < 40; attempt++) {
        await new Promise(resolve => setTimeout(resolve, 3000));
        if (disposed || conversationId !== id || generation !== turnLifecycle.generation() || streaming) return;
        let status;
        try { status = await getChatRun(id); } catch { continue; }
        if (status.run && !status.run.stale) {
          resumed = true;
          break;
        }
        // Reachable and nothing runs: either it finished, or it will not
        // resume. A killed process's receipt goes stale only after 60 s, and
        // the server waits for that before resuming, so keep looking ~75 s.
        if (attempt >= 24) return;
      }
    } finally {
      followingResume = false;
    }
    // Attached outside the guard: a later restart cuts this run short too,
    // and its follow must be able to wait for that resume in turn.
    if (resumed) await attachBackgroundRun(id, generation);
  }

  /**
   * Follow a run: start it, or reattach by stream ID. Saved rows are merged by
   * ID, so replayed events and already-loaded history are never doubled.
   */
  async function followBackgroundRun(id: string, options: { traceId?: string; streamId?: string; approvals?: Record<string, 'once' | 'always' | 'deny'>; trigger?: 'subagent' } = {}) {
    detachBackgroundRun();
    const follow = new AbortController();
    backgroundFollow = follow;
    backgroundRunActive = true;
    backgroundDraft = '';
    backgroundProgress = '';
    let truncated = false;
    try {
      await followChatRun(id, {
        streamId: options.streamId ?? crypto.randomUUID(),
        resume: !!options.streamId,
        traceId: options.traceId,
        approvals: options.approvals,
        trigger: options.trigger,
        signal: follow.signal,
        clientId: chatTabId(),
      }, event => {
        if (follow.signal.aborted || conversationId !== id) return;
        if (event.type === 'status') { backgroundRunId = event.run_id; void pollActivity(); void refreshServerQueue(id); }
        if (event.type === 'queue') void refreshServerQueue(id);
        if (event.type === 'truncated') truncated = true;
        applyRunEvent(event);
      });
    } catch (e) {
      // A full live replay ends the stream, not the run: follow its receipt.
      // So does a lost connection (network drop, proxy timeout, reconnect
      // budget spent): the run goes on on the server, so the page keeps
      // showing it as running and reloads saved steps instead of looking
      // stopped. Only the run's own error or Stop ends the follow.
      const runEnded = e instanceof ChatRunError && !e.message.startsWith('The run stream ended early');
      if (!truncated && (runEnded || follow.signal.aborted || !(await runStillLive(id)))) throw e;
      await waitForRunToEnd(id, follow.signal, truncated ? undefined : 'still running — reconnecting, showing saved steps');
    } finally {
      if (backgroundFollow === follow) {
        backgroundFollow = null;
        backgroundRunActive = false;
        backgroundDraft = '';
        backgroundProgress = '';
        backgroundRunId = '';
        void pollActivity();
        void refreshServerQueue(id);
      }
    }
  }

  /** Whether a live (not stale) run still holds the conversation. */
  async function runStillLive(id: string): Promise<boolean> {
    try {
      const status = await getChatRun(id);
      return !!status.run && !status.run.stale;
    } catch {
      return false;
    }
  }

  /** Poll the receipt until no live run holds the conversation. */
  async function waitForRunToEnd(id: string, signal: AbortSignal, progress = 'still running — the live view is full, showing saved steps') {
    backgroundDraft = '';
    backgroundProgress = progress;
    while (!signal.aborted && conversationId === id) {
      await new Promise(resolve => setTimeout(resolve, 3000));
      if (signal.aborted || conversationId !== id) return;
      let status;
      try { status = await getChatRun(id); } catch { continue; }
      if (!status.run || status.run.stale) return;
      void refreshAfterRun(id, true);
    }
  }

  function applyRunEvent(event: ChatRunEvent) {
    switch (event.type) {
      case 'delta':
        if (event.content) { backgroundDraft += event.content; scrollToBottom(); }
        break;
      case 'tool_start':
        backgroundProgress = `running ${event.name}…`;
        break;
      case 'tool_progress':
        backgroundProgress = event.content;
        break;
      case 'message': {
        backgroundDraft = '';
        backgroundProgress = '';
        const m = event.message;
        // Replay re-sends rows already applied or loaded, and older ones the
        // page never loaded (it renders the latest page); keep one of each, in order.
        if (meta.some(x => x.id === m.id)) break;
        const newest = Math.max(0, ...meta.map(x => x.sequence ?? 0));
        if (m.sequence <= newest) break;
        messages = [...messages, toChatMessage(m)];
        meta = [...meta, { id: m.id, sequence: m.sequence, provider_key: m.provider_key, model: m.model, created_at: m.created_at, imageNames: [], compaction: m.data?.[COMPACTION_FLAG] === true, usage: storedUsage(m.data) }];
        const usage = storedUsage(m.data);
        if (usage) restoreContextTotals();
        const listed = latestTodos(messages);
        if (listed) { todos = listed; if (enabledFrontendTools.includes('todo_write')) showTodoPanel = true; }
        // A subagent the run started: list it so its row can open and follow it.
        const started = m.role === 'tool' ? subagentIdFrom(messageText(toChatMessage(m).content)) : '';
        if (started && !subagents.some(r => r.id === started) && conversationId) void loadSubagents(conversationId, turnLifecycle.generation());
        // An artifact the run wrote opens beside the transcript, as in the browser loop.
        if (m.role === 'tool') {
          const callMsg = messages.findLast(x => x.tool_calls?.some(c => c.id === m.data?.tool_call_id));
          const call = callMsg?.tool_calls?.find(c => c.id === m.data?.tool_call_id);
          const id = call ? artifactIdForCall(call.function.name, call.function.arguments, messageText(toChatMessage(m).content)) : '';
          if (id) showArtifact(id);
        }
        scrollToBottom();
        break;
      }
      case 'goal':
        goal = parseGoal(event.goal);
        break;
      case 'approval':
        backgroundProgress = 'waiting for your approval';
        break;
    }
  }

  /** Stop following without stopping the run. */
  function detachBackgroundRun() {
    backgroundFollow?.abort();
    backgroundFollow = null;
    backgroundRunActive = false;
    backgroundDraft = '';
    backgroundProgress = '';
  }

  async function stopBackgroundRun() {
    const id = conversationId;
    if (!id) return;
    try {
      await stopChatRun(id, backgroundRunId);
    } catch (e) {
      addToast(playgroundErrorMessage(e, 'Failed to stop the background run'), 'alert');
    }
  }

  /**
   * Opening a conversation: reattach to its live run, or wait for one that
   * runs on another replica (no replay here) and reload when it finishes.
   */
  let attachingRun = '';
  async function attachBackgroundRun(id: string, generation: number) {
    // One attach per conversation at a time (open, resume follow, activity poll).
    if (attachingRun === id) return;
    attachingRun = id;
    try {
      await attachBackgroundRunOnce(id, generation);
    } finally {
      if (attachingRun === id) attachingRun = '';
    }
  }
  async function attachBackgroundRunOnce(id: string, generation: number) {
    const current = () => !disposed && conversationId === id && turnLifecycle.generation() === generation;
    let status;
    try { status = await getChatRun(id); } catch { offerStoredQuestion(); return; }
    if (!current()) return;
    if (!status.run || status.run.stale) { offerStoredQuestion(); return; }
    // No local turn owns this run, so mark the page busy for the duration:
    // the same guards that protect a live turn (retry, clear, compact, the
    // queue) then apply, and Stop reaches the run.
    streaming = true;
    if (status.stream_id) {
      let continueQueue = true;
      let cutShort = false;
      try {
        await followBackgroundRun(id, { streamId: status.stream_id });
      } catch (e) {
        continueQueue = backgroundInterrupted;
        // Not a Stop and not this page detaching: a restart (deploy) or a
        // lost connection ended the stream. The server resumes the run.
        cutShort = !(e instanceof ChatRunError && e.cancelled) && (e as Error).name !== 'AbortError';
        if (current() && cutShort) addToast((e as Error).message, 'warn');
      }
      backgroundInterrupted = false;
      if (!current()) return;
      streaming = false;
      await refreshAfterRun(id);
      if (continueQueue) sendQueuedNow();
      // A run this page reattached to (opened later, or resumed after an
      // earlier restart) is followed into its resume like one it started.
      if (cutShort && current()) void followResumedRun(id, generation);
      return;
    }
    backgroundRunActive = true;
    backgroundProgress = 'running on another server…';
    while (current()) {
      await new Promise(resolve => setTimeout(resolve, 3000));
      if (!current()) return;
      try { status = await getChatRun(id); } catch { continue; }
      if (!status.run || status.run.stale) break;
    }
    if (!current()) return;
    backgroundRunActive = false;
    backgroundProgress = '';
    streaming = false;
    backgroundInterrupted = false;
    await refreshAfterRun(id);
    // The outcome is not visible from here; queued messages were written to
    // follow the run, so they go now.
    sendQueuedNow();
  }

  /** The run's saved rows are authoritative; reload them once it ends. */
  async function refreshAfterRun(id: string, whileRunning = false) {
    if (disposed || conversationId !== id || (streaming && !whileRunning)) return;
    try {
      const res = await listPlaygroundMessages(id, { limit: HISTORY_PAGE_SIZE });
      if (disposed || conversationId !== id || (streaming && !whileRunning)) return;
      const loaded = res.data ?? [];
      historyCursor = res.meta?.next_before ?? '';
      historyTruncated = !!historyCursor;
      messages = loaded.map(toChatMessage);
      meta = loaded.map(m => ({ id: m.id, sequence: m.sequence, provider_key: m.provider_key, model: m.model, created_at: m.created_at, imageNames: [], compaction: m.data?.[COMPACTION_FLAG] === true, usage: storedUsage(m.data) }));
      restoreContextTotals();
      rawMessages = {};
      todos = latestTodos(messages) ?? todos;
      const c = conversations.find(x => x.id === id);
      if (c) mergeConversation({ ...c, updated_at: new Date().toISOString() });
      if (!whileRunning) {
        void loadSubagents(id, turnLifecycle.generation());
        void adoptRunSettings(id);
      }
      if (!whileRunning) offerStoredQuestion();
      scrollToBottom();
    } catch {
      // The transcript on screen stays; the next open reloads it.
    }
  }

  /**
   * A run may change the conversation's Developer Space project (a clone) and
   * command grants ("always allow"); adopt them so the next settings save
   * does not write the old values back.
   */
  async function adoptRunSettings(id: string) {
    try {
      const conversation = await getPlaygroundConversation(id);
      if (disposed || conversationId !== id) return;
      const config = (conversation.config ?? {}) as Record<string, unknown>;
      if (typeof config.developer_project === 'string') developerProject = config.developer_project;
      if (typeof config.developer_space === 'string') developerSpace = config.developer_space;
      if (Array.isArray(config.developer_spaces)) developerExtraSpaces = config.developer_spaces.filter((g): g is string => typeof g === 'string');
      const mcp = config.developer_mcp;
      // As below: a selection changed here and not saved yet is newer.
      if (!settingsTimer && Array.isArray(mcp) && mcp.join() !== selectedDeveloperMCP?.join()) {
        selectedDeveloperMCP = mcp.filter((g): g is string => typeof g === 'string');
        void loadDeveloperSpaces();
        void discoverTools();
      }
      // An unsaved change here (Stop pausing the goal) is newer than the server's copy.
      if (!settingsTimer) goal = parseGoal(config.goal);
      if (Array.isArray(config.developer_approvals)) developerApprovals = config.developer_approvals.filter((g): g is string => typeof g === 'string');
    } catch { /* The page keeps its copy. */ }
  }

  /**
   * A background run that asked a question ended with the call unanswered.
   * The question is rebuilt from the transcript, so it is offered again after
   * a reload or on another device; answering saves the result and starts the
   * next run, which continues from it.
   */
  function offerStoredQuestion() {
    if (!backgroundRunsOn || streaming || backgroundRunActive) return;
    offerStoredApprovals();
    const q = pendingStoredQuestion(messages);
    if (!q) { clearStoredQuestion(); return; }
    if (storedQuestionCallId === q.toolCallId && pendingQuestion) return;
    storedQuestionCallId = q.toolCallId;
    questionSelections = [];
    pendingQuestion = {
      question: q.question, header: q.header, options: q.options, multiple: q.multiple, custom: q.custom,
      resolve: answer => void answerStoredQuestion(q.toolCallId, answer),
    };
    scrollToBottom();
  }

  function clearStoredQuestion() {
    clearStoredApprovals();
    if (!storedQuestionCallId) return;
    storedQuestionCallId = '';
    pendingQuestion = null;
  }

  /**
   * Developer Space commands a background run left for the reader. Each gets
   * the same Allow / Always / Deny card as in the browser loop; once every
   * one is decided (and no question is waiting), the next run executes or
   * refuses them in order and continues.
   */
  function offerStoredApprovals() {
    const pending = pendingStoredApprovals(messages);
    const ids = new Set(pending.map(a => a.toolCallId));
    storedApprovalDecisions = Object.fromEntries(Object.entries(storedApprovalDecisions).filter(([id]) => ids.has(id)));
    storedApprovals = pending.filter(a => !storedApprovalDecisions[a.toolCallId]);
    if (storedApprovals.length) scrollToBottom();
  }

  function clearStoredApprovals() {
    storedApprovals = [];
    storedApprovalDecisions = {};
  }

  function storedApprovalRequest(approval: StoredApproval): PendingDeveloperApproval {
    const reason = developerMode === 'auto' && approval.name === 'dev_bash' ? developerCommandRisk(approval.command) : '';
    return {
      callId: approval.toolCallId, name: approval.name, command: approval.command, project: approval.project || (approval.space ? '' : developerProject), args: { command: approval.command }, reason, space: approval.space,
      resolve: answer => void decideStoredApproval(approval.toolCallId, answer),
    };
  }

  async function decideStoredApproval(toolCallId: string, answer: 'once' | 'always' | 'deny') {
    if (streaming || !storedApprovals.some(a => a.toolCallId === toolCallId)) return;
    if (!backgroundRunsOn) { clearStoredApprovals(); addToast('Background mode was turned off. Write a message to continue the conversation.', 'warn'); return; }
    storedApprovalDecisions = { ...storedApprovalDecisions, [toolCallId]: answer };
    storedApprovals = storedApprovals.filter(a => a.toolCallId !== toolCallId);
    // The server stores an "always" grant; keep the page's copy in step so a
    // settings save does not drop it.
    const approval = pendingStoredApprovals(messages).find(a => a.toolCallId === toolCallId);
    if (answer === 'always' && approval?.name === 'dev_bash') {
      const grant = developerMode === 'auto' ? approval.command.trim() : developerApprovalFor(approval.command);
      if (!developerApprovals.includes(grant)) developerApprovals = [...developerApprovals, grant];
    }
    if (storedApprovals.length || (storedQuestionCallId && pendingQuestion)) return;
    const decisions = storedApprovalDecisions;
    storedApprovalDecisions = {};
    await runBackgroundTurn([], decisions);
  }

  async function answerStoredQuestion(toolCallId: string, answer: string) {
    if (storedQuestionCallId !== toolCallId || streaming) return;
    if (!backgroundRunsOn) { clearStoredQuestion(); addToast('Background mode was turned off. Write a message to continue the conversation.', 'warn'); return; }
    storedQuestionCallId = '';
    pendingQuestion = null;
    const owner = meta.findLast((_, index) => messages[index]?.tool_calls?.some(c => c.id === toolCallId));
    messages = [...messages, { role: 'tool', content: questionAnswerResult(answer), tool_call_id: toolCallId }];
    meta = [...meta, { sequence: null, provider_key: owner?.provider_key ?? splitModel(selectedModel).provider_key, model: owner?.model ?? splitModel(selectedModel).model, created_at: new Date().toISOString(), imageNames: [] }];
    // Commands of the same step still waiting for a decision start the run.
    if (storedApprovals.length) return;
    const decisions = storedApprovalDecisions;
    storedApprovalDecisions = {};
    await runBackgroundTurn([], decisions);
  }

  /** Two-step confirm — clearing a saved transcript deletes stored rows. */
  function requestClear() {
    if (streaming || saving) return;
    if (!confirmClear) {
      confirmClear = true;
      if (confirmClearTimer) clearTimeout(confirmClearTimer);
      confirmClearTimer = setTimeout(() => { confirmClear = false; }, 5000);
      return;
    }
    if (confirmClearTimer) { clearTimeout(confirmClearTimer); confirmClearTimer = null; }
    confirmClear = false;
    void clearChat();
  }

  async function clearChat() {
    const generation = turnLifecycle.generation();
    await truncateFrom(0);
    if (disposed || turnLifecycle.generation() !== generation) return;
    pendingImages = [];
    todos = [];
    pendingQuestion = null;
    contextTokens = 0;
    completionTokens = 0;
    totalTokens = 0;
    // A saved conversation keeps its system prompt; a scratch buffer resets fully.
    if (!conversationId) systemPrompt = '';
  }

  // ─── Editing a sent message ───

  let editingIndex = $state(-1);
  let editText = $state('');

  function startEditing(index: number) {
    if (streaming || saving) return;
    const msg = messages[index];
    if (msg?.role !== 'user') return;
    editText = messageText(userDisplay(msg).message.content);
    editingIndex = index;
  }

  /**
   * Replace the user message at `index` and answer it again. The original
   * message and everything after it stay available as a branch.
   */
  async function submitEdit(index: number) {
    const text = editText.trim();
    const original = messages[index];
    if (!text || original?.role !== 'user' || streaming || saving) return;
    if (!setupReady()) return;
    if (!(await presenceAllowsTurn())) return;
    const turn = beginTurn();
    if (!turn) return;
    editingIndex = -1;
    try {
      // Canvas edits carried by the original message stay with it.
      const edits = userDisplay(original).edits;
      const body = artifactEditPreamble(edits) + text;
      const content: string | ContentPart[] = Array.isArray(original.content)
        ? [...original.content.filter(part => part.type !== 'text'), { type: 'text', text: body }]
        : body;
      const pair = splitModel(turn.model);
      await truncateFrom(index, true);
      turnLifecycle.assert(turn);
      messages = [...messages, { role: 'user', content }];
      meta = [...meta, { sequence: null, provider_key: pair.provider_key, model: pair.model, created_at: new Date().toISOString(), imageNames: [] }];
      scrollToBottom(true);
      await persistPending();
      turnLifecycle.assert(turn);
      await runCompletion(turn);
      if (!turnLifecycle.current(turn)) return;
      await persistPending();
    } catch (e) {
      if (turnLifecycle.current(turn) && !turn.controller.signal.aborted && (e as Error).name !== 'AbortError') {
        turn.failed = true;
        addToast((e as Error).message || 'Chat request failed', 'alert');
      }
    } finally {
      finishTurn(turn);
      continueWithQueue(turn);
    }
  }

  /** Retry from a specific user message index. The previous answer is kept as a branch. */
  async function retryFromIndex(index: number) {
    // Truncating while an append is in flight would desync stored sequences.
    if (streaming || saving) return;
    if (!setupReady()) return;
    if (!(await presenceAllowsTurn())) return;
    const turn = beginTurn();
    if (!turn) return;
    try {
      // Trim stored history first so it matches what the user sees.
      await truncateFrom(index + 1, true);
      turnLifecycle.assert(turn);
      scrollToBottom();
      await runCompletion(turn);
      if (!turnLifecycle.current(turn)) return;
      await persistPending();
    } catch (e) {
      if (turnLifecycle.current(turn) && !turn.controller.signal.aborted && (e as Error).name !== 'AbortError') {
        turn.failed = true;
        addToast((e as Error).message || 'Chat retry failed', 'alert');
      }
    } finally {
      finishTurn(turn);
      continueWithQueue(turn);
    }
  }

  function handleKeydown(e: KeyboardEvent) {
    if (composerInput && (e.key === 'Backspace' || e.key === 'Delete')) {
      const value = pasted.keydown(e, composerInput);
      if (value !== null) { userInput = value; return; }
    }
    if (commandSuggestions.length > 0 && !e.isComposing) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        const n = commandSuggestions.length;
        commandIndex = (commandIndex + (e.key === 'ArrowDown' ? 1 : -1) + n) % n;
        return;
      }
      if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
        e.preventDefault();
        if (!e.repeat) pickCommand(commandSuggestions[commandIndex], e.key === 'Enter');
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        commandMenuDismissed = userInput;
        return;
      }
    }
    // Ctrl/Cmd+Enter while the agent works: stop it and continue with the queue.
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && streaming && !e.isComposing) {
      e.preventDefault();
      if (!e.repeat) interruptAndSend();
      return;
    }
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      if (!e.repeat) void sendMessage();
      return;
    }
    // Shift+Tab on an empty composer cycles presets; plain Tab keeps moving focus.
    if (e.key === 'Tab' && e.shiftKey && !userInput && pendingImages.length === 0 && presets.length > 0) {
      e.preventDefault();
      cyclePreset();
      return;
    }
    // The subagent picker (OpenCode: ↓ on the prompt): ↑↓ choose, Enter opens,
    // Ctrl+D stops a running one, Esc closes.
    if (subagentPickerOpen && !e.isComposing) {
      const n = pickerSubagents.length;
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        if (e.key === 'ArrowUp' && subagentPickerIndex === 0) { subagentPickerOpen = false; return; }
        subagentPickerIndex = Math.max(0, Math.min(n - 1, subagentPickerIndex + (e.key === 'ArrowDown' ? 1 : -1)));
        return;
      }
      if (e.key === 'Enter' && n > 0) { e.preventDefault(); openSubagent(pickerSubagents[subagentPickerIndex].id); return; }
      if (e.key === 'd' && e.ctrlKey && n > 0) { e.preventDefault(); void stopSubagent(pickerSubagents[subagentPickerIndex].id); return; }
      if (e.key === 'Escape') { e.preventDefault(); subagentPickerOpen = false; return; }
      subagentPickerOpen = false;
    }
    if (e.key === 'ArrowDown' && !userInput && pendingImages.length === 0 && pickerSubagents.length > 0 && !focusedSubagentId) {
      e.preventDefault();
      subagentPickerOpen = true;
      subagentPickerIndex = 0;
      return;
    }
    // Recall the newest queued message for editing, like a shell history.
    if (e.key === 'ArrowUp' && !userInput && pendingImages.length === 0 && queuedMessages.length > 0) {
      e.preventDefault();
      editQueued(queuedMessages[queuedMessages.length - 1].id);
      return;
    }
    if (e.key === 'Escape' && streaming && !e.isComposing) {
      e.preventDefault();
      if (!e.repeat) escapeInterrupt();
    }
  }

  // ─── Terminal layout: command palette and session sidebar ───

  let palette = $state<'' | 'commands' | 'models' | 'presets' | 'effort' | 'shell' | 'voice'>('');
  let showSessionPanel = $state(typeof window === 'undefined' || window.matchMedia('(min-width: 1280px)').matches);
  let composerInput: HTMLTextAreaElement | undefined = $state();

  // Keep the shell controls in sync with keyboard shortcuts and overlay closes.
  $effect(() => {
    storeNavbar.chatPanels = {
      conversationsOpen: showConversations,
      sessionOpen: showSessionPanel,
      toggleConversations: () => (showConversations = !showConversations),
      toggleSession: () => (showSessionPanel = !showSessionPanel),
    };
  });

  // Sidebars become overlays when the window narrows; close them rather than
  // letting a desktop choice cover the transcript.
  $effect(() => {
    const lg = window.matchMedia('(min-width: 1024px)');
    const xl = window.matchMedia('(min-width: 1280px)');
    const onLg = () => { conversationsDocked = lg.matches; if (!lg.matches) showConversations = false; };
    const onXl = () => { if (!xl.matches) showSessionPanel = false; };
    lg.addEventListener('change', onLg);
    xl.addEventListener('change', onXl);
    return () => { lg.removeEventListener('change', onLg); xl.removeEventListener('change', onXl); };
  });

  const modelLabel = (ref: string) => ref.slice(ref.indexOf('/') + 1) || ref;
  const providerLabel = (ref: string) => (ref.includes('/') ? ref.slice(0, ref.indexOf('/')) : '');
  let activePresetName = $derived(presets.find(p => p.id === activePresetId)?.name ?? (modifiedPreset ? `${modifiedPreset.name}*` : ''));
  let conversationTitle = $derived(conversation?.title?.trim() || (conversationId ? 'Untitled conversation' : 'New chat'));

  function setModel(ref: string) {
    selectedModel = ref;
    workbenchChanged();
  }

  function cyclePreset() {
    if (presets.length === 0) return;
    // An unsaved setup is a stop in the cycle, so cycling never loses it.
    const stops: string[] = [...(customSetup ? [''] : []), ...presets.map(p => p.id)];
    let index = activePresetId ? stops.indexOf(activePresetId) : onCustomSetup ? 0 : -1;
    if (index < 0 && !presets.some(presetMatchesCurrent)) {
      // A setup changed since the last capture: it becomes the unsaved stop.
      customSetup = currentSetup();
      if (stops[0] !== '') stops.unshift('');
      index = 0;
    }
    const next = stops[(index + 1) % stops.length];
    if (next) applyPreset(next, false);
    else restoreCustomSetup();
  }

  async function openToolGroup(id: string) {
    openWorkbench('tools');
    await tick();
    const group = workbenchPanel?.querySelector<HTMLDetailsElement>(`#${id}`);
    if (!group) return;
    group.open = true;
    group.querySelector('summary')?.focus();
    group.scrollIntoView({ block: 'nearest' });
  }

  function openWorkbench(tab: WorkbenchTab = 'prompt') {
    workbenchTab = tab;
    showWorkbench = true;
  }

  let paletteTitle = $derived(palette === 'models' ? 'Select model' : palette === 'presets' ? 'Apply preset' : palette === 'effort' ? 'Reasoning effort' : palette === 'shell' ? 'Shell commands in this chat' : palette === 'voice' ? 'Read aloud voice' : 'Commands');

  let paletteGroups = $derived.by((): PaletteGroup[] => {
    if (palette === 'models') {
      return modelGroups.map(group => ({
        label: group.label,
        items: group.models.map(ref => ({ label: modelLabel(ref), current: ref === selectedModel, run: () => setModel(ref) })),
      }));
    }
    if (palette === 'presets') {
      const toItem = (p: ChatPreset) => ({ label: p.name, current: p.id === activePresetId, run: () => applyPreset(p.id) });
      return [
        ...(customSetup ? [{ label: 'Current', items: [{ label: 'My unsaved setup', current: onCustomSetup, run: restoreCustomSetup }] }] : []),
        ...(modifiedPreset ? [{ label: `Changed: ${modifiedPreset.name}`, items: [
          ...(modifiedPreset.can_edit ? [{ label: `Save changes to "${modifiedPreset.name}"`, run: () => void saveChangesToPreset() }] : []),
          { label: `Discard changes`, run: discardPresetChanges },
        ] }] : []),
        { label: 'My presets', items: personalPresets.map(toItem) },
        { label: 'Workspace presets', items: workspacePresets.map(toItem) },
        { label: 'Manage', items: [{ label: 'Save or edit presets…', run: () => openWorkbench('prompt') }] },
      ];
    }
    if (palette === 'effort') {
      return [{
        label: modelLabel(selectedModel),
        items: ['', ...reasoningEffortOptions].map(effort => ({
          label: effort || 'default',
          current: effort === effectiveReasoningEffort,
          run: () => { reasoningEffort = effort; workbenchChanged(); },
        })),
      }];
    }
    if (palette === 'voice') {
      const groups: PaletteGroup[] = [{
        label: 'Source',
        items: speechOptions.map(option => ({
          label: option.label,
          hint: option.hint,
          current: option.value === speechSource,
          run: () => setReadAloud(option.value, option.value === 'browser' ? '' : REALTIME_VOICES.includes(readAloudPref.voice) ? readAloudPref.voice : ''),
        })),
      }];
      if (speechSource === 'browser') {
        const voices = browserSpeechSynthesisAvailable() ? window.speechSynthesis.getVoices() : [];
        groups.push({ label: 'Browser voice', items: [
          { label: 'System default', current: !readAloudPref.voice, run: () => setReadAloud('browser', '') },
          ...voices.map(v => ({ label: `${v.name} (${v.lang})`, current: v.name === readAloudPref.voice, run: () => setReadAloud('browser', v.name) })),
        ] });
      } else if (speechSource.includes('/gpt-realtime')) {
        groups.push({ label: 'Voice', items: REALTIME_VOICES.map(v => ({
          label: v, hint: v === 'marin' ? 'default' : undefined, current: v === (readAloudPref.voice || 'marin'), run: () => setReadAloud(speechSource, v),
        })) });
      }
      return groups;
    }
    if (palette === 'shell') {
      return [{
        label: 'Developer Space',
        items: DEVELOPER_MODES.map(mode => ({
          label: mode.label,
          hint: developerModeHints[mode.id],
          current: mode.id === developerMode,
          run: () => setDeveloperMode(mode.id),
        })),
      }];
    }
    const lastAssistant = messages.findLastIndex(m => m.role === 'assistant');
    return [
      {
        label: 'Session',
        items: [
          { label: 'New chat', hint: 'ctrl+alt+n', run: newConversation },
          { label: 'Share snapshot', disabled: !(sharingAvailable && conversationId && shareBoundaries.length > 0), run: () => (showShareDialog = true) },
          { label: 'Export as Markdown', hint: '/export', disabled: !canExport, run: () => void exportChat('md') },
          { label: 'Export as JSON', hint: '/export json', disabled: !canExport, run: () => void exportChat('json') },
          { label: 'Compact conversation', hint: '/compact', disabled: !canCompact, run: () => void compactConversation('') },
          { label: 'Copy last answer', disabled: lastAssistant < 0, run: () => copyMessage(lastAssistant) },
          { label: readingIndex >= 0 ? 'Stop reading aloud' : 'Read last answer aloud', disabled: readingIndex < 0 && (lastAssistant < 0 || !speechSource), run: () => (readingIndex >= 0 ? stopReading() : readMessage(lastAssistant)) },
          { label: 'Read aloud voice…', disabled: speechOptions.length === 0, run: () => (palette = 'voice') },
          { label: 'Fork from last message', disabled: messages.length === 0 || meta[messages.length - 1]?.sequence == null, run: () => forkFrom(messages.length - 1) },
          { label: unsavedCount > 0 ? `Retry saving ${unsavedCount} message${unsavedCount === 1 ? '' : 's'}` : 'Retry saving', disabled: streaming || !(unsavedCount > 0 && conversationId), run: () => persistPending() },
          { label: 'Clear transcript…', disabled: streaming || saving || (messages.length === 0 && !systemPrompt && pendingImages.length === 0), run: () => { showSessionPanel = true; requestClear(); } },
        ],
      },
      {
        label: 'Model',
        items: [
          { label: 'Switch model', hint: 'ctrl+m', disabled: models.length === 0, run: () => (palette = 'models') },
          { label: 'Reasoning effort', disabled: reasoningEffortOptions.length === 0, run: () => (palette = 'effort') },
          { label: 'Shell command approval', disabled: !(developerTools && developerAvailable), run: () => (palette = 'shell') },
          { label: 'Apply preset', hint: 'shift+tab', disabled: presets.length === 0, run: () => (palette = 'presets') },
        ],
      },
      {
        label: 'Workbench',
        items: [
          { label: 'System prompt', run: () => openWorkbench('prompt') },
          { label: 'Skills', run: () => openWorkbench('skills') },
          { label: 'Tools & MCP servers', hint: 'ctrl+,', run: () => openWorkbench('tools') },
          ...(localMCPAvailable ? [{ label: 'Browser · Local MCP servers', run: () => openToolGroup('browser-mcp') }] : []),
          ...(developerAvailable ? [{ label: 'Developer Space MCP servers', run: () => openToolGroup('space-mcp') }, { label: 'Developer Space tools', run: () => openToolGroup('space-tools') }] : []),
          { label: 'Assistant tools & background runs', run: () => openToolGroup('assistant-tools') },
          ...(localProvidersAvailable ? [{ label: 'Local providers', run: () => openWorkbench('providers') }] : []),
        ],
      },
      {
        label: 'Commands',
        items: [
          ...customCommands.map(c => ({ label: `/${c.name}${c.description ? ` — ${c.description}` : ''}`, hint: c.scope === 'workspace' ? 'workspace' : undefined, run: () => { userInput = `/${c.name} `; tick().then(() => composerInput?.focus()); } })),
          { label: 'Manage commands…', run: () => openWorkbench('commands') },
        ],
      },
      {
        label: 'View',
        items: [
          { label: showConversations ? 'Hide chats sidebar' : 'Show chats sidebar', hint: 'ctrl+b', run: () => (showConversations = !showConversations) },
          { label: showSessionPanel ? 'Hide session sidebar' : 'Show session sidebar', hint: 'ctrl+.', run: () => (showSessionPanel = !showSessionPanel) },
        ],
      },
      ...(subagents.length > 0 ? [{
        label: 'Subagents',
        items: orderedSubagents.slice(0, 20).map(run => ({
          label: `${subagentTitle(run)}: ${run.description || run.task?.slice(0, 60) || run.id} (${subagentStatusLabel(run)})`,
          run: () => openSubagent(run.id),
        })),
      }] : []),
    ];
  });

  function closePalette() {
    palette = '';
    tick().then(() => composerInput?.focus());
  }

  /** Page-level shortcuts. Ignored while another dialog owns the keyboard. */
  function handleGlobalKeydown(e: KeyboardEvent) {
    if (e.isComposing || palette || showWorkbench || showShareDialog || localApprovalFor || extensionApprovalTarget || extensionInspectorTarget) return;
    // An open subagent: Esc returns to the conversation, ←/→ move between
    // subagents, unless the reader is typing somewhere.
    if (focusedSubagentId && !e.ctrlKey && !e.metaKey && !e.altKey) {
      const target = e.target as HTMLElement | null;
      const typing = !!target && (target.tagName === 'TEXTAREA' || target.tagName === 'INPUT' || target.isContentEditable);
      if (e.key === 'Escape') { e.preventDefault(); closeSubagent(); return; }
      if (!typing && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')) { e.preventDefault(); stepSubagent(e.key === 'ArrowRight' ? 1 : -1); return; }
    }
    if (!(e.ctrlKey || e.metaKey) || e.shiftKey) return;
    const key = e.key.toLowerCase();
    if (key === 'p' && !e.altKey) { e.preventDefault(); palette = 'commands'; }
    else if (key === 'm' && !e.altKey && models.length > 0) { e.preventDefault(); palette = 'models'; }
    else if (key === ',' && !e.altKey) { e.preventDefault(); openWorkbench('tools'); }
    else if (key === 'b' && !e.altKey) { e.preventDefault(); showConversations = !showConversations; }
    else if (key === '.' && !e.altKey) { e.preventDefault(); showSessionPanel = !showSessionPanel; }
    else if (key === 'n' && e.altKey) { e.preventDefault(); newConversation(); }
  }

  function growComposer(node: HTMLTextAreaElement, _value: string) {
    let active = true;
    let width = 0;
    const resize = () => {
      if (!active) return;
      node.style.height = 'auto';
      node.style.height = `${node.scrollHeight + node.offsetHeight - node.clientHeight}px`;
    };
    const observer = new ResizeObserver(entries => {
      const nextWidth = entries[0]?.contentRect.width;
      if (nextWidth !== width) { width = nextWidth; resize(); }
    });
    observer.observe(node);
    queueMicrotask(resize);
    return {
      // Also grow for paste/voice input and shrink when a sent draft is cleared.
      update(_value: string) { queueMicrotask(resize); },
      destroy() { active = false; observer.disconnect(); },
    };
  }

</script>

<svelte:head>
  <title>AT | Chats</title>
</svelte:head>

{#snippet spendLabel(spend: SubagentSpend)}
  {#if spend.priced > 0}<span class="text-[var(--oc-peach)]">{formatCost(spend.cents)}</span>{:else}<span class="text-dark-text-faint">—</span>{/if}{#if spend.unpriced > 0}<span class="text-dark-text-faint"> +{spend.unpriced} unpriced</span>{/if}
{/snippet}

{#snippet copyAction(index: number)}
  {@const hasText = !!messageText(messages[index]?.content ?? '').trim()}
  {#if hasText}
    <button
      onclick={() => copyMessage(index)}
      aria-label={copiedIndex === index ? 'Copied' : 'Copy message'}
      title="Copy message"
      class="oc-link opacity-0 group-hover:opacity-100 group-has-[:focus-visible]:opacity-100 focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent"
    >{#if copiedIndex === index}<span class="text-[var(--oc-green)]">copied</span>{:else}copy{/if}</button>
  {/if}
{/snippet}

{#snippet readAction(index: number)}
  {#if messageText(messages[index]?.content ?? '').trim()}
    {@const active = readingIndex === index}
    <button
      onclick={() => readMessage(index)}
      aria-pressed={active}
      aria-label={active ? 'Stop reading aloud' : 'Read this answer aloud'}
      title={active ? 'Stop' : `Read aloud (${speechSource === 'browser' ? 'browser voice' : speechSource || 'no voice available'}; change in ctrl+p → Read aloud voice)`}
      class={['oc-link focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent', active ? 'opacity-100 text-[var(--oc-peach)]' : 'opacity-0 group-hover:opacity-100 group-has-[:focus-visible]:opacity-100']}
    >{#if active}{readingState === 'loading' ? 'loading…' : 'stop'}{:else}read{/if}</button>
  {/if}
{/snippet}

{#snippet rawToggle(index: number)}
  {#if messageText(messages[index]?.content ?? '').trim()}
    <button
      onclick={() => { rawMessages = { ...rawMessages, [index]: !rawMessages[index] }; }}
      aria-pressed={!!rawMessages[index]}
      aria-label={rawMessages[index] ? 'Show rendered markdown' : 'Show raw text'}
      title={rawMessages[index] ? 'Show rendered markdown' : 'Show raw markdown source'}
      class="oc-link opacity-0 group-hover:opacity-100 group-has-[:focus-visible]:opacity-100 focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent"
    >{rawMessages[index] ? 'rendered' : 'raw'}</button>
  {/if}
{/snippet}

{#snippet forkAction(index: number)}
  {@const sequence = meta[index]?.sequence ?? null}
  <button
    onclick={() => forkFrom(index)}
    disabled={sequence === null}
    aria-label={sequence === null ? 'Fork unavailable: this message is not saved yet' : `Fork a new conversation from message ${sequence}`}
    title={sequence === null ? 'Fork becomes available once this message is saved to history' : 'Fork a new conversation from here'}
    class="oc-link opacity-0 group-hover:opacity-100 group-has-[:focus-visible]:opacity-100 focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent disabled:opacity-0 disabled:group-hover:opacity-40 disabled:cursor-not-allowed"
  >fork</button>
{/snippet}

{#snippet modelBadge(index: number)}
  {@const m = meta[index]}
  {#if m && (m.model || m.provider_key)}
    <span title={`Produced by ${joinModel(m.provider_key, m.model)}`}>{m.model || m.provider_key}</span>
  {/if}
{/snippet}

{#snippet messageTime(index: number)}
  {@const stamp = meta[index]?.created_at ?? ''}
  {#if stamp}
    <span class="tabular-nums whitespace-nowrap" title={formatUTCDateTime(stamp)}>{formatMessageTime(stamp)}</span>
  {/if}
{/snippet}

{#snippet branchSwitcher(index: number)}
  {@const position = branchNav(index)}
  {#if position}
    {@const blocked = streaming || saving || switchingBranch || unsavedCount > 0}
    <span class="inline-flex items-center text-dark-text-muted" title={blocked ? 'Wait for the answer to finish and save' : 'Earlier versions are kept when you retry or edit'}>
      <button onclick={() => switchBranch(index, -1)} disabled={blocked || position.index === 0} aria-label="Previous version" class="px-0.5 hover:text-dark-text disabled:opacity-30 focus-visible:outline-1 focus-visible:outline-accent">‹</button>
      <span class="tabular-nums">{position.index + 1}/{position.order.length}</span>
      <button onclick={() => switchBranch(index, 1)} disabled={blocked || position.index === position.order.length - 1} aria-label="Next version" class="px-0.5 hover:text-dark-text disabled:opacity-30 focus-visible:outline-1 focus-visible:outline-accent">›</button>
    </span>
  {/if}
{/snippet}

{#snippet subagentCall(tc: ToolCall, result: ChatMessage | undefined, running: boolean)}
  {@const args = (() => { try { return JSON.parse(tc.function.arguments || '{}'); } catch { return {}; } })()}
  {@const id = subagentCalls[tc.id] || subagentIdFrom(result ? messageText(result.content) : '')}
  {@const run = subagents.find(r => r.id === id)}
  {@const status = run?.status ?? (result ? (messageText(result.content).startsWith('Error:') ? 'failed' : 'completed') : running ? 'running' : 'queued')}
  {@const live = run ? !subagentTerminal(run.status) : running}
  <div class="my-0.5 min-w-0">
    <button
      onclick={() => id && openSubagent(id)}
      disabled={!id}
      title={id ? 'Open this subagent to watch its steps' : 'Starting…'}
      class="group/sub flex w-full min-w-0 items-baseline gap-[1ch] py-px text-left text-dark-text-muted hover:text-dark-text-secondary focus-visible:outline-1 focus-visible:outline-accent disabled:cursor-default"
    >
      <span class={['w-[1ch] shrink-0', status === 'failed' ? 'text-[var(--oc-red)]' : live ? 'text-[var(--oc-peach)]' : 'text-[var(--oc-violet)]']}>{live ? '~' : '◇'}</span>
      <span class="min-w-0 truncate">
        <span class="text-dark-text">{run ? subagentTitle(run) : subagentTitle({ agent_name: String(args.agent ?? GENERAL_SUBAGENT) })}</span>
        <span class="text-dark-text-secondary"> {run?.description || args.description || ''}</span>
        {#if args.background}<span class="text-dark-text-faint"> · background</span>{/if}
        <span class={status === 'failed' ? 'text-[var(--oc-red)]' : live ? 'text-[var(--oc-peach)]' : 'text-dark-text-faint'}> ({run ? subagentStatusLabel(run) : status}{run ? ` · ${subagentElapsed(run, subagentNow)}` : ''})</span>
      </span>
      {#if id}<span class="ml-auto shrink-0 pl-2 text-accent opacity-0 group-hover/sub:opacity-100 group-focus-visible/sub:opacity-100">open ›</span>{/if}
    </button>
    {#if live && run?.activity}
      <p class="ml-[2ch] truncate text-dark-text-faint">└ {run.activity}</p>
    {/if}
  </div>
{/snippet}

{#snippet subagentReport(report: NonNullable<ReturnType<typeof parseBackgroundReport>>)}
  <div class="my-3 space-y-1 px-4 sm:px-[22px]">
    {#each report.reports as entry}
      {@const run = subagents.find(r => r.id === entry.id)}
      <details class="group/report min-w-0">
        <summary class="flex cursor-pointer list-none items-baseline gap-[1ch] text-dark-text-muted hover:text-dark-text-secondary focus-visible:outline-1 focus-visible:outline-accent [&::-webkit-details-marker]:hidden">
          <span class={entry.status === 'completed' ? 'text-[var(--oc-green)]' : entry.status === 'failed' ? 'text-[var(--oc-red)]' : 'text-dark-text-faint'} aria-hidden="true">▣</span>
          <span class="text-dark-text">{subagentTitle({ agent_name: entry.agent })}</span>
          <span>{subagentStatusLabel({ status: entry.status as ChatSubagentRun['status'] })}</span>
          {#if entry.description}<span class="min-w-0 truncate text-dark-text-faint">· {entry.description}</span>{/if}
          {#if run}<span class="tabular-nums text-dark-text-faint">· {subagentElapsed(run, subagentNow)}</span>{/if}
          <span class="ml-auto shrink-0 text-dark-text-faint group-open/report:hidden">result</span>
          {#if run}
            <button onclick={(e) => { e.preventDefault(); openSubagent(run.id); }} class="shrink-0 text-accent hover:underline focus-visible:outline-1 focus-visible:outline-accent">open ›</button>
          {/if}
        </summary>
        <div class="ml-[2ch] mt-1 max-w-[110ch] border-l border-dark-border pl-3 text-dark-text-secondary">
          <MessageContent message={{ role: 'assistant', content: entry.body }} workspace={workspaceTransport.selected} formatSize={formatFileSize} />
        </div>
      </details>
    {/each}
    {#if report.stillRunning}<p class="text-dark-text-faint">~ still running: {report.stillRunning.split('\n').length}</p>{/if}
  </div>
{/snippet}

<svelte:window onkeydown={handleGlobalKeydown} />

<div class="oc-theme flex h-full min-h-0 text-sm leading-relaxed">
  {#snippet conversationList()}
      <ConversationList
        conversations={searchQuery ? searchResults : conversations}
        activeId={conversationId}
        loading={searchQuery ? searchLoading : conversationsLoading}
        hasMore={searchQuery ? !!searchCursor : !!conversationsCursor}
        bind:query={searchInput}
        searching={!!searchQuery}
        activity={chatActivity}
        onSearch={searchConversations}
        scratchDirty={!conversationId && messages.length > 0}
        onSelect={id => { selectConversation(id); if (!conversationsDocked) showConversations = false; }}
        onNew={() => { newConversation(); if (!conversationsDocked) showConversations = false; }}
        href={id => playgroundHref(id, workspaceTransport.selected)}
        onRename={renameConversation}
        onDelete={removeConversation}
        onLoadMore={() => (searchQuery ? fetchSearchPage(searchGeneration, true) : loadConversations(true))}
        onRefresh={refreshConversations}
      />
  {/snippet}
  {#if showConversations}
    {#if conversationsDocked}
      {@render conversationList()}
    {:else}
      <!-- Below lg the list is a modal drawer in the top layer, like the main
           navigation. A fixed overlay inside the scrolling page let mobile
           Safari deliver taps on chat titles to the page and the navigation
           underneath; the modal makes everything behind it inert instead. -->
      <dialog
        class="chats-drawer"
        aria-label="Chats"
        {@attach node => { if (!node.open) node.showModal(); return () => node.close(); }}
        onclose={() => (showConversations = false)}
        onclick={e => { if (e.target === e.currentTarget) showConversations = false; }}
      >
        {@render conversationList()}
      </dialog>
    {/if}
  {/if}

<div
  class="flex flex-col flex-1 min-w-0 h-full relative"
  ondragover={handleDragOver}
  ondragleave={handleDragLeave}
  ondrop={handleDrop}
  role="application"
>
  <!-- Drag overlay -->
  {#if dragging}
    <div class="absolute inset-0 z-50 bg-dark-base/70 border border-dashed border-accent flex items-center justify-center pointer-events-none">
      <div class="bg-dark-surface px-4 py-2 text-dark-text">drop files to attach — saved to history when media storage is configured</div>
    </div>
  {/if}

  {#if showChatNotifications}
    <!-- Opened from the workbench (z-50, later in the page), so it sits above it. -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="fixed inset-0 z-[60] flex items-start justify-center bg-black/60 p-4 pt-[10vh]" onclick={e => { if (e.target === e.currentTarget) showChatNotifications = false; }} onkeydown={e => { if (e.key === 'Escape') { e.stopPropagation(); showChatNotifications = false; } }}>
      <div {@attach node => { node.focus(); }} role="dialog" aria-modal="true" aria-label="Notifications" tabindex="-1" class="max-h-[80vh] w-full max-w-lg overflow-y-auto border border-dark-border bg-dark-surface p-4 focus:outline-none">
        <h2 class="mb-3 text-sm font-medium text-dark-text">Notifications</h2>
        <ChannelNotifications scope="chats" onclose={() => (showChatNotifications = false)} />
      </div>
    </div>
  {/if}

  {#if sideQuestion}
    {@const sq = sideQuestion}
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="fixed inset-0 z-50 flex items-start justify-center bg-black/60 p-4 pt-[10vh]" onclick={e => { if (e.target === e.currentTarget) closeSideQuestion(); }} onkeydown={e => { if (e.key === 'Escape') closeSideQuestion(); }}>
      <div role="dialog" aria-modal="true" aria-label="Side question" tabindex="-1" class="flex max-h-[75vh] w-full max-w-2xl flex-col border border-dark-border bg-dark-surface">
        <div class="flex items-center gap-2 border-b border-dark-border px-4 py-3">
          <span class="text-xs text-[var(--oc-violet)]">/btw</span>
          <span class="min-w-0 flex-1 truncate text-sm text-dark-text">{sq.question}</span>
          {#if !sq.busy && sq.answer}
            <button type="button" class="px-2 py-1 text-xs text-dark-text-secondary hover:bg-dark-elevated" onclick={() => { void navigator.clipboard?.writeText(sq.answer); addToast('Copied', 'info'); }}>copy</button>
          {/if}
          <button type="button" class="px-2 py-1 text-xs text-dark-text-secondary hover:bg-dark-elevated" onclick={closeSideQuestion} aria-label="Close">esc</button>
        </div>
        <div class="min-h-0 overflow-y-auto px-4 py-3 text-sm">
          {#if sq.error}
            <p class="text-oc-red">{sq.error}</p>
          {:else if sq.answer}
            <MessageContent message={{ role: 'assistant', content: sq.answer }} workspace={workspaceTransport.selected} formatSize={formatFileSize} />
          {:else}
            <p class="text-dark-text-muted">thinking…</p>
          {/if}
        </div>
        <p class="border-t border-dark-border px-4 py-2 text-[11px] text-dark-text-muted">Not added to the conversation.</p>
      </div>
    </div>
  {/if}

  {#if showShareDialog && conversationId}
    <ShareDialog conversationId={conversationId} boundaries={shareBoundaries} onclose={() => (showShareDialog = false)} />
  {/if}

  <!-- Workbench.
       One dialog rather than two strips under the toolbar. The strips were
       capped at a fixed height inside the chat column, so between them they
       took a third of the page while still scrolling their own contents —
       the setup was cramped and the transcript was too. Everything here
       answers one question: what this conversation runs with. -->
  {#if showWorkbench}
    <!-- svelte-ignore a11y_click_events_have_key_events -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="fixed inset-0 z-50 flex items-start justify-center overflow-y-auto bg-black/50 p-4 sm:pt-8"
      onpointerdown={handleWorkbenchBackdropPointerDown}
      onpointercancel={() => (workbenchBackdropPressStarted = false)}
      onclick={handleWorkbenchBackdropClick}
    >
      <div
        bind:this={workbenchPanel}
        tabindex="-1"
        role="dialog"
        aria-modal="true"
        aria-label="Workbench"
        onkeydown={(e) => { if (e.key === 'Escape') { e.stopPropagation(); showWorkbench = false; } }}
        class="flex w-full max-w-5xl max-h-[calc(100dvh-2rem)] flex-col border border-dark-border bg-dark-surface focus:outline-none sm:max-h-[calc(100dvh-4rem)]"
      >
        <!-- Presets stay above the tabs: they describe and replace the complete
             setup, so burying them inside one category makes their scope look
             smaller than it is. -->
        <div class="shrink-0 border-b border-dark-border px-4 py-3">
          <div class="flex items-center justify-between gap-3 mb-1.5">
            <div class="min-w-0">
              <h2 class="text-sm font-medium text-dark-text">Presets</h2>
              <p class="text-dark-text-muted">Click a preset to apply it, or save the setup shown below.</p>
            </div>
            <div class="flex shrink-0 items-center gap-2">
              {#if activePresetId}
                <span class="border border-emerald-900/60 px-1.5 py-0.5 text-emerald-300">Applied</span>
              {/if}
              <button
                onclick={() => void refreshCatalogs()}
                disabled={refreshingCatalogs}
                aria-label="Refresh MCP sets, skills and tools"
                title="Refresh MCP sets, skills and tools — picks up sources added since this page opened"
                class="p-1 text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text-secondary disabled:opacity-60 focus-visible:outline-2 focus-visible:outline-accent"
              >
                <RefreshCw size={15} class={refreshingCatalogs ? 'animate-spin' : ''} />
              </button>
              <button
                onclick={() => (showWorkbench = false)}
                aria-label="Close workbench"
                class="p-1 text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text-secondary focus-visible:outline-2 focus-visible:outline-accent"
              >
                <X size={16} />
              </button>
            </div>
          </div>
          <!-- The saved presets themselves. Without this list the header only
               offered a save form, so presets could be applied from the
               composer palette but never seen where they are managed. -->
          {#if presets.length > 0 || customSetup}
            <div class="mb-2 max-h-36 space-y-1.5 overflow-y-auto">
              {#each [
                { label: 'My presets', items: personalPresets },
                { label: 'Workspace', items: workspacePresets },
              ] as group}
                {#if group.items.length > 0}
                  <div class="flex flex-wrap items-center gap-1.5">
                    <span class="w-20 shrink-0 text-xs text-dark-text-muted">{group.label}</span>
                    {#each group.items as preset (preset.id)}
                      {@const active = activePresetId === preset.id}
                      {@const changed = modifiedPreset?.id === preset.id}
                      <button
                        onclick={() => applyPreset(preset.id)}
                        aria-pressed={active || changed}
                        title={active
                          ? `"${preset.name}" is the current setup`
                          : changed
                            ? `You changed "${preset.name}" since applying it. Click to discard the changes and reload it.`
                            : `Apply "${preset.name}" to this conversation${preset.scope === 'workspace' && !preset.can_edit ? ' (shared by a teammate)' : ''}`}
                        class={[
                          'flex max-w-56 items-center gap-1 border px-2 py-1 text-xs focus-visible:outline-2 focus-visible:outline-accent',
                          active
                            ? 'border-accent bg-dark-elevated text-dark-text'
                            : changed
                              ? 'border-dashed border-[var(--oc-peach)] bg-dark-elevated text-dark-text'
                              : 'border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text',
                        ]}
                      >
                        {#if active}<Check size={12} class="shrink-0 text-accent" />{/if}
                        <span class="truncate">{preset.name}{#if changed}<span class="text-[var(--oc-peach)]" aria-label=" (changed)">*</span>{/if}</span>
                        {#if preset.model}<span class="hidden truncate text-dark-text-faint sm:inline">· {preset.model.split('/').pop()}</span>{/if}
                      </button>
                    {/each}
                  </div>
                {/if}
              {/each}
              {#if customSetup}
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="w-20 shrink-0 text-xs text-dark-text-muted">Unsaved</span>
                  <button
                    onclick={restoreCustomSetup}
                    aria-pressed={onCustomSetup}
                    title="Return to the setup you had before applying a preset"
                    class={[
                      'flex items-center gap-1 border px-2 py-1 text-xs focus-visible:outline-2 focus-visible:outline-accent',
                      onCustomSetup
                        ? 'border-accent bg-dark-elevated text-dark-text'
                        : 'border-dashed border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text',
                    ]}
                  >
                    {#if onCustomSetup}<Check size={12} class="shrink-0 text-accent" />{/if}
                    My unsaved setup
                  </button>
                </div>
              {/if}
            </div>
          {:else}
            <p class="mb-2 text-xs text-dark-text-muted">No presets yet. Name the current setup below to save it.</p>
          {/if}
          <!-- The applied preset was changed: offer to keep the edits in it
               rather than making the reader retype its name, and say that
               clicking it again would reload the saved version. -->
          {#if modifiedPreset}
            <div role="status" class="mb-2 flex flex-wrap items-center gap-2 border border-dashed border-[var(--oc-peach)] px-2.5 py-1.5 text-xs">
              <span class="min-w-0 flex-1 text-dark-text-secondary">
                You changed <span class="text-dark-text">{modifiedPreset.name}</span> since applying it.
                {#if !modifiedPreset.can_edit}It belongs to a teammate; save a copy under a new name below.{/if}
              </span>
              {#if modifiedPreset.can_edit}
                <button
                  onclick={() => void saveChangesToPreset()}
                  disabled={presetSaving}
                  title={`Overwrite "${modifiedPreset.name}" with the current setup`}
                  class="px-2.5 py-1 bg-accent text-dark-base hover:bg-accent-hover disabled:opacity-30 focus-visible:outline-2 focus-visible:outline-accent"
                >Save changes</button>
              {/if}
              <button
                onclick={() => { if (modifiedPreset) { presetSaveScope = modifiedPreset.can_edit ? modifiedPreset.scope : 'personal'; presetDraftName = `${modifiedPreset.name} copy`; } }}
                disabled={presetSaving}
                title="Fill the name box below to save the current setup as a new preset"
                class="px-2.5 py-1 border border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated disabled:opacity-30 focus-visible:outline-2 focus-visible:outline-accent"
              >Save as new…</button>
              <button
                onclick={discardPresetChanges}
                disabled={presetSaving}
                title={`Return to "${modifiedPreset.name}" as saved`}
                class="px-2.5 py-1 border border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated disabled:opacity-30 focus-visible:outline-2 focus-visible:outline-accent"
              >Discard</button>
            </div>
          {/if}
          <div class="flex flex-wrap gap-2">
            <select
              bind:value={presetSaveScope}
              aria-label="Preset visibility"
              class="border border-dark-border-subtle bg-dark-elevated text-dark-text px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/10 focus:border-dark-border-subtle"
            >
              <option value="personal">Only me</option>
              <option value="workspace">Workspace</option>
            </select>
            <input
              bind:value={presetDraftName}
              placeholder="Preset name"
              aria-label="Preset name"
              maxlength={80}
              class="min-w-0 flex-1 basis-40 border border-dark-border-subtle bg-dark-elevated text-dark-text placeholder:text-dark-text-muted px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/10 focus:border-dark-border-subtle"
            />
            <button
              onclick={savePreset}
              title={draftPreset && !draftPreset.can_edit
                ? 'Only its creator can overwrite this workspace preset'
                : draftPreset
                  ? `Replace "${draftPreset.name}" with the current setup`
                  : `Save the current setup for ${presetSaveScope === 'workspace' ? 'this workspace' : 'yourself'}`}
              class="px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover disabled:opacity-30"
              disabled={!presetDraftName.trim() || presetSaving || !!(draftPreset && !draftPreset.can_edit)}
            >
              {draftPreset && !draftPreset.can_edit ? 'Owned by teammate' : draftPreset ? 'Overwrite' : presetSaveScope === 'workspace' ? 'Share setup' : 'Save setup'}
            </button>
            {#if draftPreset?.can_edit}
              <button
                onclick={() => { if (draftPreset && confirm(`Delete the preset "${draftPreset.name}"? The current selections stay.`)) deletePreset(draftPreset); }}
                disabled={presetSaving}
                title={`Delete the saved setup "${draftPreset.name}". The current selections stay.`}
                class="px-3 py-1.5 text-sm border border-dark-border-subtle text-dark-text-secondary hover:border-red-800 hover:text-red-400 disabled:opacity-30"
              >
                Delete
              </button>
            {/if}
          </div>
          {#if draftPreset && !draftPreset.can_edit}
            <p class="mt-1.5 text-xs text-amber-300">This workspace preset belongs to another member. Change the name to save a derived preset; the original stays unchanged.</p>
          {/if}
          <!-- Which setup a NEW chat starts with. Opened chats keep their own. -->
          <label class="mt-2 flex flex-wrap items-center gap-2 text-xs text-dark-text-muted">
            <span>New chats start with</span>
            <select
              value={startPresetChoice}
              onchange={(e) => chooseStartPreset(e.currentTarget.value)}
              aria-label="Setup new chats start with"
              class="min-w-0 max-w-full border border-dark-border-subtle bg-dark-elevated px-2 py-1 text-xs text-dark-text focus:outline-none focus:ring-2 focus:ring-accent/10"
            >
              <option value="last">the last applied preset{lastPresetName ? ` (${lastPresetName})` : ''}</option>
              <option value="default">my remembered setup (asks before shell commands)</option>
              {#each presets as preset (preset.id)}
                <option value={`preset:${preset.id}`}>always "{preset.name}"{preset.scope === 'workspace' ? ' · workspace' : ''}</option>
              {/each}
            </select>
          </label>
        </div>

        <div
          role="tablist"
          tabindex="-1"
          aria-label="Workbench sections"
          onkeydown={handleWorkbenchTabsKeydown}
          class="shrink-0 flex overflow-x-auto border-b border-dark-border bg-dark-base px-2"
        >
          {#each workbenchTabs as tab}
            <button
              id={`workbench-tab-${tab.id}`}
              role="tab"
              aria-selected={workbenchTab === tab.id}
              aria-controls={`workbench-panel-${tab.id}`}
              tabindex={workbenchTab === tab.id ? 0 : -1}
              onclick={() => (workbenchTab = tab.id)}
              class={[
                'min-h-10 shrink-0 border-b-2 px-3 text-xs font-medium focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent',
                workbenchTab === tab.id
                  ? 'border-accent text-dark-text'
                  : 'border-transparent text-dark-text-muted hover:text-dark-text',
              ]}
            >
              {tab.label}
            </button>
          {/each}
        </div>

        <div
          id={`workbench-panel-${workbenchTab}`}
          role="tabpanel"
          aria-labelledby={`workbench-tab-${workbenchTab}`}
          class="flex-1 overflow-y-auto px-4 py-4 space-y-4"
        >
          {#if workbenchTab === 'commands'}
            <ChatCommandsEditor personal={personalCommands} workspace={workspaceCommands} {models} reserved={builtinCommands.map(c => c.name)} onchange={loadCommands} />
          {/if}

          <!-- System prompt leads because it is the instruction the selected
               skills and tools serve. -->
          {#if workbenchTab === 'prompt'}
          <div class="flex flex-wrap gap-3">
            <label class="block min-w-0 flex-1">
              <span class="text-xs font-medium text-dark-text-muted mb-1 block">Model</span>
              <select
                value={selectedModel}
                onchange={(e) => setModel(e.currentTarget.value)}
                disabled={loading || models.length === 0}
                class="h-9 w-full border border-dark-border-subtle bg-dark-elevated px-2 text-sm text-dark-text focus:outline-none disabled:opacity-50"
              >
                {#if selectedModel && !models.includes(selectedModel)}
                  <option value={selectedModel}>{selectedModel} (unavailable)</option>
                {/if}
                {#each modelGroups as group (group.label)}
                  <optgroup label={group.label}>
                    {#each group.models as ref (ref)}
                      <option value={ref}>{modelLabel(ref)}</option>
                    {/each}
                  </optgroup>
                {/each}
              </select>
            </label>
            {#if reasoningEffortOptions.length > 0}
              <label class="block w-40">
                <span class="text-xs font-medium text-dark-text-muted mb-1 block">Reasoning effort</span>
                <select
                  value={effectiveReasoningEffort}
                  onchange={(e) => { reasoningEffort = e.currentTarget.value; workbenchChanged(); }}
                  class="h-9 w-full border border-dark-border-subtle bg-dark-elevated px-2 text-sm text-dark-text focus:outline-none"
                >
                  <option value="">default</option>
                  {#each reasoningEffortOptions as effort (effort)}
                    <option value={effort}>{effort}</option>
                  {/each}
                </select>
              </label>
            {/if}
          </div>
          <div class="block">
            <span class="text-xs font-medium text-dark-text-muted mb-1 block">System prompt</span>
            <textarea
              value={systemPrompt}
              oninput={(e) => { systemPrompt = e.currentTarget.value; workbenchChanged(); }}
              aria-label="System prompt"
              placeholder="System prompt (optional)"
              rows={8}
              class="w-full border border-dark-border-subtle bg-dark-elevated text-dark-text placeholder:text-dark-text-muted px-3 py-1.5 text-sm resize-y focus:outline-none focus:ring-2 focus:ring-accent/10 focus:border-dark-border-subtle"
            ></textarea>
          </div>
          <p class="text-xs text-dark-text-muted">
            The prompt guides the whole conversation. Presets also capture the model, prompt, skills and every tool selection without changing the transcript.
          </p>
          {/if}

          {#if workbenchTab === 'providers' && localProvidersAvailable}
          <!-- Local providers: OpenAI-compatible endpoints this browser calls
               directly. The server stores the record and never sends a
               request to it. -->
          <div role="group" aria-label="Local providers" class="block">
            <div class="flex items-center gap-2 mb-1">
              <span class="text-xs font-medium text-dark-text-muted">Called by this browser</span>
              <button
                onclick={() => editLocalProvider()}
                class="ml-auto px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:bg-dark-elevated"
              >
                Add provider
              </button>
            </div>
            <p class="mb-2 text-dark-text-muted">
              An OpenAI-compatible endpoint — a model server on your computer or an API with your own key. Your browser calls it directly, so it must allow this page (CORS). Provider budgets and pricing do not apply; see <a href="#/docs?g=local-providers" class="underline underline-offset-2 hover:text-dark-text">Documentation → Local providers</a>.
            </p>

            <div class="space-y-1.5">
              {#each localProviders as provider (provider.id)}
                {@const enabled = localProviderEnabledIds.includes(provider.id)}
                {@const status = localProviderStatus[provider.id]}
                <div class="border border-dark-border-subtle px-2.5 py-1.5">
                  <div class="flex items-center gap-2 flex-wrap">
                    <span class="text-xs font-medium text-dark-text">{provider.name}</span>
                    <code class="font-mono text-dark-text-muted truncate">{provider.base_url}</code>
                    {#if enabled}
                      <span class="px-1.5 py-0.5 border border-emerald-900/60 text-emerald-300">
                        Enabled here{status?.busy ? ' · listing models…' : status?.models?.length ? ` · ${status.models.length} models` : ''}
                      </span>
                    {:else}
                      <span class="px-1.5 py-0.5 border border-dark-border-subtle text-dark-text-muted">
                        Not enabled on this device
                      </span>
                    {/if}
                    <div class="ml-auto flex items-center gap-1">
                      {#if enabled}
                        <button onclick={() => discoverLocalProviderModels(provider)} disabled={status?.busy} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:bg-dark-elevated disabled:opacity-40">Refresh models</button>
                        <button onclick={() => toggleLocalProvider(provider)} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:text-red-400">Disable</button>
                      {:else}
                        <button onclick={() => toggleLocalProvider(provider)} class="px-2 py-0.5 text-[10px] border border-accent bg-accent text-dark-base">Enable here</button>
                      {/if}
                      <button onclick={() => editLocalProvider(provider)} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:bg-dark-elevated">Edit</button>
                      <button onclick={() => removeLocalProvider(provider)} class="p-0.5 text-dark-text-muted hover:text-red-500" aria-label={`Remove ${provider.name}`}><X size={12} /></button>
                    </div>
                  </div>
                  {#if status?.error}
                    <p class="mt-1 text-red-400">{status.error}</p>
                  {/if}
                </div>
              {/each}
            </div>

            {#if localProviders.length === 0 && !localProviderEditorOpen}
              <p class="text-dark-text-muted">No local providers yet. {LOCAL_PROVIDER_CORS_HINT}</p>
            {/if}

            {#if localProviderEditorOpen}
              {#key localProviderEditorKey}
                <LocalProviderEditor
                  provider={localProviderEditing}
                  providers={localProviders}
                  onsaved={localProviderSaved}
                  oncancel={closeLocalProviderEditor}
                />
              {/key}
            {/if}
          </div>
          {/if}

          {#if workbenchTab === 'tools'}
          <div class="flex items-center justify-between text-xs">
            <span class="text-dark-text-muted">Select tools for this chat</span>
            {#if mcpPageAvailable}<a href="#/mcps" class="text-accent hover:underline">Manage MCPs →</a>{/if}
          </div>
          {#if !mcpPageAvailable && (localMCPAvailable || developerAvailable)}
            <details class="text-xs">
              <summary class="cursor-pointer text-accent">Manage MCPs</summary>
              <label class="my-2 flex gap-2"><input type="checkbox" bind:checked={manageWorkspace} />Workspace MCPs</label>
              {#key manageWorkspace}<McpRuntimes workspace={manageWorkspace} />{/key}
              <button onclick={refreshCatalogs} class="text-accent">Refresh chat tools</button>
            </details>
          {/if}
          <!-- MCP Sets (Internal MCPs) -->
          {#if availableMCPSets.length > 0}
            <div role="group" aria-label="MCP" class="block">
              {#each [false, true] as workspace}
              {@const sets = availableMCPSets.filter(set => !set.owner_user_id === workspace)}
              {#if sets.length}
              <details open class="mb-2 text-xs">
              <summary class="cursor-pointer py-1 text-dark-text">{workspace ? 'Workspace MCPs' : 'My MCPs'} · AT server</summary>
              <div class="flex flex-wrap gap-1.5">
                {#each sets as mcpSet}
                  {@const status = mcpSetStatus[mcpSet.name]}
                  <button
                    onclick={() => toggleMCPSet(mcpSet.name)}
                    aria-pressed={selectedMCPSetNames.includes(mcpSet.name)}
                    aria-label={`${mcpSet.name}${selectedMCPSetNames.includes(mcpSet.name) ? ' · Selected' : ''}`}
                    class="px-2.5 py-1 text-xs border {selectedMCPSetNames.includes(mcpSet.name)
                      ? 'bg-purple-600 text-white border-purple-600'
                      : 'border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated'}"
                    title={mcpSet.description || mcpSet.name}
                  >
                    {mcpSet.name}
                    {#if status?.busy}
                      <Loader2 size={10} class="ml-1 inline animate-spin" />
                    {:else if status?.error || status?.warnings.length}
                      <span class="ml-1 border px-1 border-red-800 bg-red-900/30 text-red-300" title={status.error || status.warnings.join('\n')}>{status.tools.length > 0 ? `Partial · ${status.tools.length}` : 'Failed'}</span>
                    {:else if status}
                      <span class="ml-1 opacity-70">({status.tools.length}{#if mcpSetTokens[mcpSet.name]} – ~{formatTokens(mcpSetTokens[mcpSet.name])}{/if})</span>
                    {/if}
                  </button>
                  {#if selectedMCPSetNames.includes(mcpSet.name) && !status?.busy && (status?.error || status?.warnings.length)}
                    <p role="status" class="basis-full text-red-400">
                      {mcpSet.name}: {status.error || status.warnings[0]}
                      <button type="button" class="ml-2 underline text-dark-text-secondary hover:text-dark-text" onclick={() => retryMCPSet(mcpSet.name)}>Retry</button>
                    </p>
                  {/if}
                {/each}
              </div>
              </details>
              {/if}
              {/each}
              {#if selectedMCPSetNames.length > 0}
                <label class="mt-2 flex items-start gap-2 text-xs text-dark-text-secondary">
                  <input type="checkbox" class="mt-0.5" checked={mcpCodeMode} onchange={e => { mcpCodeMode = (e.currentTarget as HTMLInputElement).checked; refreshTools(); }} />
                  <span>Use MCP tools through code <span class="text-dark-text-muted">— the model gets one <code>code_execute</code> tool and a list of MCP tool names instead of every schema. Saves context with large MCP sets.</span></span>
                </label>
              {/if}
            </div>
          {/if}

          <!-- Direct MCP URLs were removed: register the server as an MCP set so it
               carries its credentials, processes and execution admission. A saved
               conversation keeps its old record until it is dismissed. -->
          {#if legacyMcpUrls.length > 0}
            <div class="border border-amber-900/50 bg-amber-900/20 px-3 py-2 space-y-1.5">
              <p class="text-xs text-amber-200">
                This conversation referenced {legacyMcpUrls.length} direct MCP server URL{legacyMcpUrls.length === 1 ? '' : 's'}, which Chats no longer calls. Add the server under MCP sets to use its tools again.
              </p>
              <div class="flex flex-wrap gap-1.5">
                {#each legacyMcpUrls as url}
                  <code class="border border-amber-900/50 bg-dark-elevated px-2 py-0.5 font-mono text-amber-200 truncate max-w-full">{url}</code>
                {/each}
              </div>
              <button onclick={dismissLegacyMcpUrls} class="text-amber-300 underline hover:no-underline">Dismiss</button>
            </div>
          {/if}

          <!-- Server Tools (built-in) -->
          {#if builtinTools.length > 0 || enabledBuiltinTools.length > 0}
            <div role="group" aria-label="Server Tools" class="block">
              <span class="text-xs font-medium text-dark-text-muted mb-1 block">Server Tools</span>
              <BuiltinToolPicker tools={builtinTools.filter(tool => !isChatTodoTool(tool.name))} bind:selected={enabledBuiltinTools} collapsed showTokens onchange={refreshTools} />
            </div>
          {/if}
          {/if}

          <!-- Skills are a first-class part of the Chat setup. -->
          {#if workbenchTab === 'skills'}
          {#if skills.length > 0}
            <div role="group" aria-label="Skills" class="block">
              <span class="text-xs font-medium text-dark-text-muted mb-1 block">Skills</span>
              <p class="mb-2 text-xs text-dark-text-muted">Add reusable Markdown instructions and reference resources. Skills do not grant tools.</p>
              <div class="flex flex-wrap gap-1.5">
                {#each skills as skill}
                  <button
                    onclick={() => toggleSkill(skill.name)}
                    aria-pressed={selectedSkillNames.includes(skill.name)}
                    aria-label={`${skill.name}${selectedSkillNames.includes(skill.name) ? ' · Selected' : ''}`}
                    class="px-2.5 py-1 text-xs border {selectedSkillNames.includes(skill.name)
                      ? 'bg-accent text-dark-base border-accent'
                      : 'border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated'}"
                    title={skill.description || skill.name}
                  >
                    {skill.name}
                  </button>
                {/each}
              </div>
            </div>
          {:else}
            <p class="text-xs text-dark-text-muted">No skills are available. Create or import a skill from the Skills page, then return here to add it.</p>
          {/if}
          {/if}

          {#if workbenchTab === 'tools' && developerAvailable}
          <details id="space-mcp" class="text-xs" open={!!activeDeveloperMCP.length}>
            <summary class="cursor-pointer py-1">Developer Space MCPs · {activeDeveloperMCP.length} selected</summary>
            {#if spaceCatalogError}<p class="text-oc-peach">{spaceCatalogError} <button class="underline" onclick={loadDeveloperSpaces}>Retry</button></p>{/if}
            {#if sharedServers.length}
              <p class="mt-2 text-dark-text-muted">Workspace MCPs · Run in the publisher’s space</p>
              {#each sharedServers as pub (pub.id)}
                {@const ref = `shared:${pub.id}`}
                <label class="flex flex-wrap items-center gap-2 py-1">
                  <input type="checkbox" checked={activeDeveloperMCP.includes(ref)} onchange={e => toggleRuntimeServer('developer', ref, e.currentTarget.checked)} />
                  {pub.name} <span class="text-dark-text-muted">{pub.mine ? 'You' : pub.owner} · {pub.tools?.map(t => t.name).join(', ')}</span>
                </label>
              {/each}
            {/if}
            <p class="my-2 text-dark-text-muted">These servers run in your spaces. Selecting a server alone gives no file or terminal tools.</p>
            {#each spaceServers as item (item.ref)}
              {@const status = developerMCPServers.find(s => s.name === item.server.name && (s.space || activeDeveloperSpace?.id) === item.space.id)}
              <label class="flex flex-wrap items-center gap-2 py-1">
                <input type="checkbox" checked={activeDeveloperMCP.includes(item.ref)} onchange={e => toggleRuntimeServer('developer', item.ref, e.currentTarget.checked)} />
                {item.server.name} <span class="text-dark-text-muted">{item.space.name} · {item.server.transport}</span>
                {#if status?.error}<span class="text-oc-peach">{status.error}</span>{:else if status}{status.tools.length} tools{/if}
              </label>
            {:else}
              <p class="text-dark-text-muted">Add a server in MCP → My MCPs → Developer Space MCPs, then refresh here.</p>
            {/each}
            {#each activeDeveloperMCP.filter(ref => !spaceServers.some(s => s.ref === ref) && !sharedServers.some(p => `shared:${p.id}` === ref)) as ref}
              <p class="break-all text-oc-peach">Unavailable: {ref} <button class="underline" onclick={() => toggleRuntimeServer('developer', ref, false)}>Remove</button></p>
            {/each}
            {#if selectedDeveloperMCP === undefined && developerTools}
              <p class="text-dark-text-muted">Following all servers in attached spaces. Select individual servers to override.</p>
            {:else if selectedDeveloperMCP && developerTools}
              <button class="text-accent" onclick={() => { selectedDeveloperMCP = undefined; refreshTools(); }}>Follow all attached spaces</button>
            {/if}
            {#if !developerTools && developerToolsError}<p class="text-oc-red">{developerToolsError}</p>{/if}
          </details>
          <details id="space-tools" class="text-xs">
          <summary class="cursor-pointer py-1">Developer Space tools · {developerTools ? 'on' : 'off'}</summary>
          <div role="group" aria-label="Developer Space tools" class="block space-y-3">
            <label class="flex items-start gap-2 text-xs text-dark-text">
              <input type="checkbox" class="mt-0.5" checked={developerTools} onchange={e => setDeveloperTools(e.currentTarget.checked)} />
              <span>Work in my Developer Space <span class="text-dark-text-muted">— the model can also clone repositories, read, search, edit and commit files. File edits run directly and show a diff; shell commands follow the approval mode below.</span></span>
            </label>
            {#if developerTools}
              <section aria-label="Space for this chat" class="border border-dark-border">
                <div class="flex flex-wrap items-center gap-2 border-b border-dark-border px-3 py-2 text-xs">
                  <span class="text-dark-text-muted">Works in</span>
                  <span class="font-medium text-dark-text">{developerSpaceTitle(activeDeveloperSpace)}</span>
                  <span class={['inline-flex items-center gap-1', developerSpaceState.tone === 'ok' ? 'text-[var(--oc-green)]' : developerSpaceState.tone === 'bad' ? 'text-[var(--oc-red)]' : 'text-[var(--oc-peach)]']}>
                    <span class="size-1.5 bg-current"></span>{developerSpaceState.label}
                  </span>
                  <span class="flex-1"></span>
                  <a href={developerSpace ? `#/developer-spaces?space=${encodeURIComponent(developerSpace)}` : '#/developer-spaces'} class="text-dark-text-muted underline-offset-2 hover:text-dark-text hover:underline">open</a>
                </div>
                <div class="space-y-3 p-3">
                  {#if developerSpaces.length > 1}
                    <label class="block text-xs text-dark-text-muted">Space
                      <select
                        value={developerSpace}
                        onchange={e => setDeveloperSpace(e.currentTarget.value)}
                        class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-3 py-1.5 text-sm text-dark-text"
                      >
                        {#each developerSpaces as s (s.id)}
                          <option value={s.is_default ? '' : s.id}>{developerSpaceTitle(s)}{s.is_default ? ' — default' : ''}</option>
                        {/each}
                      </select>
                    </label>
                    <fieldset class="text-xs">
                      <legend class="text-dark-text-muted">Also let the model work in</legend>
                      <div class="mt-1 flex flex-wrap gap-x-4 gap-y-1">
                        {#each developerSpaces.filter(s => s.id !== activeDeveloperSpace?.id) as s (s.id)}
                          <label class="inline-flex items-center gap-1.5 text-dark-text-secondary">
                            <input type="checkbox" checked={developerExtraSpaces.includes(s.id)} onchange={e => toggleDeveloperExtraSpace(s.id, e.currentTarget.checked)} />
                            {developerSpaceTitle(s)}
                          </label>
                        {/each}
                      </div>
                      <span class="mt-1 block text-dark-text-muted">The model lists them with dev_spaces and passes <code class="font-mono">space</code> to any dev_* tool, so one chat can build on the server and test on your computer.</span>
                    </fieldset>
                  {:else}
                    <p class="text-xs text-dark-text-muted">A space is a container on the server or a folder on one of your computers. <a href="#/developer-spaces" class="underline underline-offset-2 hover:text-dark-text">Add another</a> to choose here.</p>
                  {/if}
                  <p class="text-xs text-dark-text-faint">Spaces belong to your account and are the same from every workspace. Presets remember the space choice; a space that no longer exists falls back to your default one.</p>
                  <label class="block text-xs text-dark-text-muted">Project for this chat
                    <input
                      value={developerProject}
                      onchange={e => setDeveloperProject(e.currentTarget.value)}
                      placeholder="folder in /workspace, e.g. notes"
                      spellcheck="false"
                      class="mt-1 block w-full border border-dark-border-subtle bg-dark-elevated px-3 py-1.5 font-mono text-sm text-dark-text"
                    />
                    <span class="mt-1 block">Empty means the whole space. The model can address another project, and a clone switches to the new one.</span>
                  </label>
                </div>
              </section>
              {#if developerToolsError}
                <p role="alert" class="text-xs text-red-400">{developerToolsError}</p>
              {:else if developerSpaceStatus?.kind === 'machine' && !developerSpaceStatus.online}
                <p role="status" class="text-xs text-[var(--oc-peach)]">The computer behind {developerSpaceStatus.name || 'this space'} is offline, so these tools will fail until you run <code class="font-mono">at machine connect</code> on it.</p>
              {:else if developerSpaceStatus && developerSpaceStatus.kind !== 'machine' && (developerSpaceStatus.status !== 'ready' || developerSpaceStatus.execution_suspended)}
                <p role="status" class="text-xs text-[var(--oc-peach)]">Your Developer Space is not running, so these tools will fail until you <a href={developerSpace ? `#/developer-spaces?space=${encodeURIComponent(developerSpace)}` : '#/developer-spaces'} class="underline underline-offset-2">start it</a>.</p>
              {:else if developerInstructions}
                <p class="text-xs text-dark-text-muted">
                  The model reads <a href={developerFileLink(developerInstructions.project, developerInstructions.path)} class="text-accent underline-offset-2 hover:underline">{developerInstructions.path}</a> of {developerInstructions.project}{developerInstructions.truncated ? ` (the first ${formatTokens(estimateTokens(developerInstructions.content))} tokens of a longer file)` : ''} with every message.
                </p>
              {/if}
              <div role="radiogroup" aria-label="Shell command approval" class="text-xs">
                <p class="text-dark-text-muted">Shell commands in this chat</p>
                <div class="mt-1 flex flex-wrap gap-1.5">
                  {#each DEVELOPER_MODES as mode}
                    <button
                      type="button"
                      role="radio"
                      aria-checked={developerMode === mode.id}
                      onclick={() => setDeveloperMode(mode.id)}
                      title={mode.description}
                      class={[
                        'border px-2.5 py-1 focus-visible:outline-2 focus-visible:outline-accent',
                        developerMode === mode.id
                          ? mode.id === 'all' ? 'border-[var(--oc-red)] bg-dark-elevated text-[var(--oc-red)]' : 'border-accent bg-dark-elevated text-dark-text'
                          : 'border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated',
                      ]}
                    >{mode.label}</button>
                  {/each}
                </div>
                <p class={['mt-1', developerMode === 'all' ? 'text-[var(--oc-red)]' : 'text-dark-text-muted']}>{DEVELOPER_MODES.find(m => m.id === developerMode)?.description}</p>
              </div>
              {#if developerApprovals.length}
                <div class="text-xs">
                  <p class="text-dark-text-muted">Commands allowed without asking in this chat:</p>
                  <ul class="mt-1 flex flex-wrap gap-1.5">
                    {#each developerApprovals as grant}
                      <li class="inline-flex items-center gap-1 border border-dark-border-subtle px-2 py-0.5 font-mono text-dark-text-secondary">
                        {grant}
                        <button type="button" onclick={() => forgetDeveloperApproval(grant)} class="text-dark-text-muted hover:text-red-400" aria-label={`Ask again for ${grant}`}><X size={11} /></button>
                      </li>
                    {/each}
                  </ul>
                </div>
              {/if}
              <p class="text-xs text-dark-text-muted">Background runs offer every Developer Space tool. A command that needs your approval pauses the run; it continues when you answer, from this or any other device. <a href="#/developer-spaces" class="underline underline-offset-2 hover:text-dark-text">Open Developer Spaces</a> to browse files, run a terminal or push.</p>
            {/if}
          </div>
          </details>
          {/if}

          <!-- Assistant tools: built into Chats, offered in the page and in background runs -->
          {#if workbenchTab === 'tools'}
          <details id="assistant-tools" class="text-xs">
          <summary class="cursor-pointer py-1">Assistant tools · {enabledFrontendTools.length} selected · Background runs</summary>
          <div class="space-y-3">
          <div role="group" aria-label="Assistant tools" class="block">
            <span class="text-xs font-medium text-dark-text-muted mb-1 block">Assistant tools</span>
            <div class="flex flex-wrap gap-1.5">
              {#each FRONTEND_TOOLS as tool}
                <button
                  onclick={() => toggleFrontendTool(tool.function.name)}
                  aria-pressed={enabledFrontendTools.includes(tool.function.name)}
                  class="px-2.5 py-1 text-xs border {enabledFrontendTools.includes(tool.function.name)
                    ? 'bg-accent text-dark-base border-accent'
                    : 'border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated'}"
                  title={tool.function.description}
                >
                  {tool.function.name}
                  <span class="tabular-nums opacity-60"> ~{formatTokens(estimateToolTokens(tool.function))}</span>
                </button>
              {/each}
            </div>
            <p class="mt-2 text-xs text-dark-text-muted">Built into Chats: artifacts, the todo list, questions and subagents. They work in this page and in background runs alike. A background subagent does not hold the answer open: the answer can end, and the subagent's result arrives as a new message that the model continues from when it finishes.</p>
          </div>

          <div role="group" aria-label="Max tool steps" class="block">
            <label class="flex items-center gap-2 text-xs text-dark-text">
              Max tool steps per answer
              <input
                type="number"
                min="0"
                max={CHAT_MAX_ITERATIONS_CEILING}
                placeholder={String(CHAT_DEFAULT_MAX_ITERATIONS)}
                value={maxIterationsInput(maxIterations)}
                onchange={(e) => { maxIterations = maxIterationsFromInput(e.currentTarget.value); e.currentTarget.value = maxIterationsInput(maxIterations); workbenchChanged(); }}
                class="w-20 px-2 py-1 text-xs bg-dark-base border border-dark-border-subtle text-dark-text"
              />
            </label>
            <p class="mt-1 text-xs text-dark-text-muted">
              How many model/tool rounds one answer may take before it stops. Empty uses {CHAT_DEFAULT_MAX_ITERATIONS}; at most {CHAT_MAX_ITERATIONS_CEILING}; 0 means no limit, so an answer runs until the model finishes or you press Stop. Saved with this conversation, presets and your defaults, and also used by background runs.
            </p>
          </div>

          <div role="group" aria-label="Prompt cache warming" class="block">
            <label class="flex items-center gap-2 text-xs text-dark-text">
              <input type="checkbox" checked={warmCache} onchange={(e) => { warmCache = e.currentTarget.checked; if (!warmCache) { cacheWarmer.reset(); warmController?.abort(); } scheduleSettingsSave(); }} />
              Keep the prompt cache warm while I am idle
            </label>
            <p class="mt-1 text-xs text-dark-text-muted">
              For this conversation only, while this tab is open and visible. Every 4 minutes without a message, for up to 30 minutes after the last answer, a one-token request renews the provider's cached prefix so the next message is cheaper and faster. These are real, billed requests (about seven per idle half hour).
            </p>
          </div>

          {#if backgroundAvailable}
            <div role="group" aria-label="Background run" class="block">
              <label class="flex items-center gap-2 text-xs text-dark-text">
                <input
                  type="checkbox"
                  checked={backgroundMode}
                  disabled={streaming || (!backgroundMode && !!backgroundBlockedBy)}
                  onchange={(e) => setBackgroundMode(e.currentTarget.checked)}
                />
                Keep running when I leave this page
              </label>
              <p class="mt-1 text-xs text-dark-text-muted">
                For this conversation only. Each answer runs on the server and continues after you close the tab; open the conversation again to see it. Stop still cancels it.
              </p>
              <button
                type="button"
                onclick={() => (showChatNotifications = true)}
                class="mt-1 border border-dark-border-subtle px-2 py-0.5 text-xs text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text"
              >Notify me on this device…</button>
              {#if !backgroundMode && backgroundBlockedBy}
                <p class="mt-1 text-xs text-[var(--oc-peach)]">{backgroundBlockedBy}</p>
              {:else if backgroundMode && backgroundLosses.length > 0}
                <p class="mt-1 text-xs text-[var(--oc-peach)]">Not available while running in the background: {backgroundLosses.join('; ')}.</p>
              {/if}
            </div>
          {/if}

          </div>
          </details>
          <!-- Local MCP servers.
               Unlike every other source here these are dialled by this browser:
               the server stores the address and never connects to it, which is
               what makes a loopback URL mean this machine. -->
          {#if localMCPAvailable}
            <details class="text-xs" id="browser-mcp">
            <summary class="cursor-pointer py-1">Browser · Local MCPs · {activeLocalServers.length} active</summary>
            <div role="group" aria-label="Local MCP servers" class="block">
              <div class="flex items-center gap-2 mb-1">
                <span class="text-xs text-dark-text-muted">Approve on this device, then select which servers this chat can use.</span>
              </div>

              {#if localServers.length === 0}
                <p class="text-dark-text-muted">
                  An MCP server running on your own computer. Your browser connects to it directly, so it must allow this page (CORS) — and it is reachable only from this device.
                </p>
              {/if}

              {#if localApprovedIds.length > 0}
                <label class="mb-1.5 flex items-start gap-2 text-xs text-dark-text-secondary">
                  <input type="checkbox" class="mt-0.5" checked={mcpCodeMode} onchange={e => { mcpCodeMode = (e.currentTarget as HTMLInputElement).checked; refreshTools(); }} />
                  <span>Use MCP tools through code <span class="text-dark-text-muted">— local tools are offered inside <code>code_execute</code> together with MCP sets. They still run in this browser, so keep the page open while a script runs.</span></span>
                </label>
              {/if}

              <div class="space-y-1.5">
                {#each localServers as server}
                  {@const approved = localApprovedIds.includes(server.id)}
                  {@const status = localStatus[server.id]}
                  {@const added = toolsAddedSinceApproval(approvalFor(server.id, localStorageSafe(), localApprovalURL(server)), status?.tools ?? [])}
                  <div class="border border-dark-border-subtle px-2.5 py-1.5">
                    <div class="flex items-center gap-2 flex-wrap">
                      <input type="checkbox" aria-label={`Use ${server.name} in this chat`} disabled={!approved} checked={approved && (!selectedLocalMCP || selectedLocalMCP.includes(server.id))} onchange={e => toggleRuntimeServer('browser', server.id, e.currentTarget.checked)} />
                      <span class="text-xs font-medium text-dark-text">{server.name}</span>
                      {#if isWorkspaceLocalMCP(server)}
                        <span class="px-1.5 py-0.5 border border-dark-border-subtle text-oc-violet" title="Shared with this workspace">Workspace</span>
                      {/if}
                      <code class="font-mono text-dark-text-muted truncate">{server.url}</code>
                      {#if server.auth}
                        {@const oauth = localOAuth[server.id]}
                        {#if oauth?.signed_in && sameResource(oauth.mcp_url || '', server.url)}
                          <span class="px-1.5 py-0.5 border border-emerald-900/60 text-emerald-300" title={oauth.issuer ? `Signed in with ${oauth.issuer}` : 'Signed in with OAuth'}>Signed in</span>
                        {:else if oauth?.needs_reauth || (oauth?.signed_in && !sameResource(oauth.mcp_url || '', server.url))}
                          <span class="px-1.5 py-0.5 border border-dark-border-subtle text-oc-peach">Sign in again</span>
                        {:else}
                          <span class="px-1.5 py-0.5 border border-dark-border-subtle text-dark-text-muted">OAuth · not signed in</span>
                        {/if}
                      {/if}
                      {#if approved}
                        <span class="px-1.5 py-0.5 border border-emerald-900/60 text-emerald-300">
                          Enabled here{status?.tools?.length ? ` · ${status.tools.length} tools` : ''}
                        </span>
                      {:else}
                        <span class="px-1.5 py-0.5 border border-dark-border-subtle text-dark-text-muted">
                          Not enabled on this device
                        </span>
                      {/if}
                      <div class="ml-auto flex items-center gap-1">
                        {#if server.auth}
                          {#if localOAuth[server.id]?.signed_in || localOAuth[server.id]?.needs_reauth}
                            <button onclick={() => signInLocalServer(server)} disabled={!!localSigningIn} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:bg-dark-elevated disabled:opacity-50">{localSigningIn === server.id ? 'Signing in…' : 'Reconnect'}</button>
                            <button onclick={() => signOutLocalServer(server)} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:text-red-400">Sign out</button>
                          {:else}
                            <button onclick={() => signInLocalServer(server)} disabled={!!localSigningIn} class="px-2 py-0.5 border border-accent text-accent hover:bg-dark-elevated disabled:opacity-50">{localSigningIn === server.id ? 'Signing in…' : 'Sign in'}</button>
                          {/if}
                        {/if}
                        {#if approved}
                          <button onclick={() => disableLocalServer(server)} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:text-red-400">Disable</button>
                        {:else}
                          <button onclick={() => beginLocalApproval(server)} class="px-2 py-0.5 text-[10px] border border-accent bg-accent text-dark-base">Enable…</button>
                        {/if}
                      </div>
                    </div>
                    {#if added.length > 0}
                      <p class="mt-1 text-amber-300">
                        New since you enabled it: {added.join(', ')}
                      </p>
                    {/if}
                    {#if status?.error}
                      <p class="mt-1 text-red-400">{status.error}
                        {#if approved}<button type="button" class="ml-2 underline text-dark-text-secondary hover:text-dark-text" onclick={() => retryLocalServer(server)}>Retry</button>{/if}
                      </p>
                      {#if status.hint}
                        <p class="mt-0.5 text-dark-text-muted">{status.hint}</p>
                      {/if}
                    {/if}
                  </div>
                {/each}
              </div>

            </div>
            </details>
          {/if}

          <!-- Browser extensions.
               Discovery is generic: the page asks and every extension that
               implements the bridge answers for itself, so nothing here names
               a vendor. An extension that was never connected to this origin
               stays silent by design, which is why "none found" is phrased as
               an instruction rather than as a verdict. -->
          {#if extensionsAvailable}
            <details class="text-xs" id="browser-extensions"><summary class="cursor-pointer py-1">Browser extensions · {webConnectionEnabled ? 'on' : 'off'}</summary>
            <div role="group" aria-label="Browser extensions" class="block">
              <div class="flex items-center gap-2 mb-1">
                <span class="text-xs font-medium text-dark-text-muted">Browser extensions</span>
                <label class="flex items-center gap-1 text-xs">
                  <input type="checkbox" bind:checked={webConnectionEnabled} />
                  Web connection
                </label>
                <button
                  onclick={() => scanExtensions()}
                  disabled={!webConnectionEnabled || extensionsScanning}
                  class="ml-auto px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:bg-dark-elevated disabled:opacity-50"
                >
                  {extensionsScanning ? 'Scanning…' : 'Scan again'}
                </button>
              </div>

              {#if extensions.length === 0}
                <p class="text-dark-text-muted">
                  {!webConnectionEnabled
                    ? 'Turn on Web connection to make this chat available in your extension’s Agent list.'
                    : extensionsScanned && !extensionsScanning
                    ? 'In your extension, choose Agent, select this chat, and connect a tab. Then enable its tools here.'
                    : 'Looking for extensions that are connected to this site…'}
                </p>
              {/if}

              <div class="space-y-1.5">
                {#each extensions as ext}
                  {@const approved = extensionApprovedIds.includes(ext.id)}
                  {@const status = extensionStatus[ext.id]}
                  {@const added = toolsAddedSinceApproval(extensionApprovalFor(ext.id, localStorageSafe()), status?.tools ?? [])}
                  {@const serves = ext.capabilities.includes(CAPABILITY_TOOLS)}
                  <div class="border border-dark-border-subtle px-2.5 py-1.5">
                    <div class="flex items-center gap-2 flex-wrap">
                      <span class="text-xs font-medium text-dark-text">{ext.name}</span>
                      {#if ext.version}
                        <code class="font-mono text-dark-text-muted">{ext.version}</code>
                      {/if}
                      {#if approved}
                        <button
                          onclick={() => inspectExtensionTools(ext)}
                          class="px-1.5 py-0.5 border border-emerald-900/60 text-emerald-300 hover:bg-emerald-900/20 focus-visible:outline-2 focus-visible:outline-accent"
                          title={`View tools connected through ${ext.name}`}
                        >
                          Enabled here{status?.tools?.length ? ` · ${status.tools.length} tools` : ' · View tools'}
                        </button>
                      {:else}
                        <span class="px-1.5 py-0.5 border border-dark-border-subtle text-dark-text-muted">
                          Not enabled on this device
                        </span>
                      {/if}
                      <div class="ml-auto flex items-center gap-1">
                        {#if approved}
                          <button onclick={() => disableExtension(ext)} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:text-red-400">Disable</button>
                        {:else if serves}
                          <button onclick={() => beginExtensionApproval(ext)} class="px-2 py-0.5 text-[10px] border border-accent bg-accent text-dark-base">Enable…</button>
                        {/if}
                      </div>
                    </div>
                    {#if ext.description}
                      <p class="mt-1 text-dark-text-muted">{ext.description}</p>
                    {/if}
                    <!-- The extension's own words for why it is connected but
                         idle. Without it, "0 tools" is indistinguishable from a
                         fault the reader would go looking for. -->
                    {#if ext.notice}
                      <p class="mt-1 text-amber-300">{ext.notice}</p>
                    {/if}
                    {#if !serves}
                      <p class="mt-1 text-dark-text-muted">This extension offers no tools to Chats.</p>
                    {/if}
                    {#if added.length > 0}
                      <p class="mt-1 text-amber-300">
                        New since you enabled it: {added.join(', ')}
                      </p>
                    {/if}
                    {#if status?.error}
                      <p class="mt-1 text-red-400">{status.error}</p>
                    {/if}
                  </div>
                {/each}
              </div>
            </div>
            </details>
          {/if}
          {/if}
        </div>

        <!-- What the selections above actually produced. It sits outside the
             scrolling body because it is the answer to "did that work?", and
             a reader who has scrolled to the bottom of the tool catalogues is
             exactly who needs to read it. -->
        <div class="shrink-0 flex items-center gap-2 px-4 py-3 border-t border-dark-border text-xs text-dark-text-muted">
          <div class="flex min-w-0 flex-1 items-center gap-2">
            {#if loadingTools}
              <Loader2 size={12} class="shrink-0 animate-spin" />
              <span>Discovering tools...</span>
            {:else if toolCount > 0}
              <Wrench size={12} class="shrink-0" />
              <span class="shrink-0">{toolCount} tool{toolCount !== 1 ? 's' : ''} available</span>
              <span class={['shrink-0 tabular-nums', toolContextTokens >= 20000 ? 'text-[var(--oc-peach)]' : '']} title="Estimated tokens of tool schemas and skill/MCP instructions sent with every model call">– ~{formatTokens(toolContextTokens)} tokens</span>
              <span class="text-dark-border">|</span>
              <span class="truncate" title={discoveredTools.map(t => t.function.name).join(', ')}>{discoveredTools.map(t => t.function.name).join(', ')}</span>
            {:else if selectedMCPSetNames.length > 0 || selectedSkillNames.length > 0 || enabledBuiltinTools.length > 0 || enabledFrontendTools.length > 0 || developerTools || activeDeveloperMCP.length || activeLocalServers.length}
              <span>No tools discovered</span>
            {:else}
              <span>Select skills, MCP sets, or tools above</span>
            {/if}
          </div>
          {#if toolCount > 0 || selectedMCPSetNames.length > 0 || selectedSkillNames.length > 0 || enabledBuiltinTools.length > 0 || enabledFrontendTools.length > 0 || developerTools || activeDeveloperMCP.length || activeLocalServers.length}
            <button
              onclick={() => { if (confirm('Clear the selected skills, MCP sets and tools for this conversation? The default tools stay on.')) clearAllToolSelections(); }}
              class="shrink-0 px-2 py-1 border border-dark-border-subtle text-dark-text-muted hover:text-red-400 hover:border-red-800 focus-visible:outline-2 focus-visible:outline-accent"
              title="Remove your selections and go back to the default tools"
            >
              Clear my selections
            </button>
          {/if}
          <button
            onclick={() => (showWorkbench = false)}
            class="shrink-0 px-3 py-1 text-xs bg-accent text-dark-base hover:bg-accent-hover focus-visible:outline-2 focus-visible:outline-accent"
          >
            Done
          </button>
        </div>
      </div>
    </div>
  {/if}

  <!-- An open subagent takes the transcript's place; the conversation stays
       mounted (hidden) so its scroll position and live turn are kept. -->
  {#if focusedSubagent}
    <div class="mx-auto flex w-full max-w-[1200px] min-h-0 flex-1 flex-col px-2 sm:px-4">
      <SubagentView
        run={focusedSubagent}
        position={orderedSubagents.findIndex(r => r.id === focusedSubagent.id)}
        count={orderedSubagents.length}
        now={subagentNow}
        workspace={workspaceTransport.selected}
        formatSize={formatFileSize}
        {formatCost}
        onback={closeSubagent}
        onstep={stepSubagent}
        onstop={id => void stopSubagent(id)}
        onupdate={upsertSubagent}
      />
    </div>
  {/if}
  <!-- Chat messages -->
  <div class={['relative flex-1 min-h-0 min-w-0', focusedSubagent ? 'hidden' : '']}>
  <div
    bind:this={chatContainer}
    onscroll={handleChatScroll}
    class="chat-transcript-scroller h-full overflow-y-auto"
  >
    <div bind:this={chatContent} class="mx-auto w-full max-w-[1200px] px-2 pt-1.5 pb-2 sm:px-4 sm:pt-2">
      <!-- Title block: the conversation and what it has cost so far. -->
      <header class="mb-4 flex items-center gap-4 bg-dark-surface px-4 py-3 sm:px-[22px] sm:py-4">
        <h1 class="min-w-0 flex-1 truncate font-bold text-dark-text"><span class="text-dark-text-faint">#</span> {conversationTitle}</h1>
        <div class="flex shrink-0 items-center gap-[2ch] text-dark-text-muted">
          {#if saving}
            <span>saving…</span>
          {:else if unsavedCount > 0 && conversationId && !streaming}
            <button
              onclick={() => persistPending()}
              aria-label={`Retry saving ${unsavedCount} unsaved message${unsavedCount === 1 ? '' : 's'}`}
              title="These messages are only in this browser tab. Click to retry saving them."
              class="text-[var(--oc-peach)] hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent"
            >{unsavedCount} unsaved</button>
          {/if}
          {#if totalTokens > 0}
            <span class="hidden tabular-nums sm:inline" title="Context: {contextTokens.toLocaleString('en-US')} prompt + {completionTokens.toLocaleString('en-US')} completion = {totalTokens.toLocaleString('en-US')} total tokens">{totalTokens.toLocaleString('en-US')}</span>
          {/if}
        </div>
      </header>

      {#if conversation?.forked_from_sequence}
        <p class="-mt-2 mb-5 flex items-center gap-[1ch] px-1 text-dark-text-muted">
          <GitBranch size={12} class="shrink-0 text-[var(--oc-violet)]" />
          {#if conversation.forked_from_id}
            <span>forked from <a href={`#${playgroundRoute(conversation.forked_from_id)}`} class="text-dark-text-secondary underline underline-offset-4 decoration-dark-text-faint hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent">{parentTitle || 'the source conversation'}</a> at message {conversation.forked_from_sequence}</span>
          {:else}
            <span>forked at message {conversation.forked_from_sequence} — the source conversation was deleted</span>
          {/if}
        </p>
      {/if}
      {#if conversation?.imported_from_share_id}
        <p class="-mt-2 mb-5 px-1 text-dark-text-muted">Independent copy of shared snapshot version {conversation.imported_from_share_version}. Changes here never affect the source.</p>
      {/if}

    {#if loading || historyLoading}
      <p class="px-[22px] py-10 text-dark-text-muted">{historyLoading ? 'loading conversation…' : 'loading providers…'}</p>
    {:else if models.length === 0}
      <div class="px-[22px] py-10">
        <p class="text-dark-text">No providers configured.</p>
        <p class="mt-1 text-dark-text-muted">
          Add providers on the <a href="#/providers" class="text-dark-text-secondary underline underline-offset-4 decoration-dark-text-faint hover:text-dark-text">Providers</a> page first.
          {#if localProvidersAvailable}
            Or <button onclick={() => openWorkbench('providers')} class="text-dark-text-secondary underline underline-offset-4 decoration-dark-text-faint hover:text-dark-text">add a local provider</button> that this browser calls directly.
          {/if}
        </p>
      </div>
    {:else if messages.length === 0}
      <div class="px-[22px] py-10">
        <p class="text-dark-text">Send a message to start chatting.</p>
        <p class="mt-1 text-dark-text-muted">
          Using <span class="text-dark-text-secondary">{selectedModel}</span>{toolCount > 0 ? ` with ${toolCount} tool${toolCount !== 1 ? 's' : ''}` : ''}.
        </p>
      </div>
    {:else}
      {#if historyTruncated}
        <p class="mb-4 border-l border-[var(--oc-peach)] bg-dark-surface px-[22px] py-2 text-dark-text-muted">
          <button onclick={loadOlderHistory} disabled={loadingOlderHistory || streaming || saving} class="text-[var(--oc-peach)] underline underline-offset-4 disabled:opacity-40">{loadingOlderHistory ? 'loading older messages…' : 'load older messages'}</button>
          <span class="ml-[1ch]">— earlier context is included by the server when you send.</span>
        </p>
      {/if}
      {#each messages as msg, i}
        {@const report = msg.role === 'user' ? parseBackgroundReport(messageText(msg.content)) : null}
        {#if report}
          {@render subagentReport(report)}
        {:else if msg.role === 'user' && isGoalReminder(messageText(msg.content))}
          <p class="my-3 px-4 text-dark-text-faint sm:px-[22px]" title={messageText(msg.content)}><span class="text-[var(--oc-violet)]" aria-hidden="true">◎</span> goal not reached yet, continuing</p>
        {:else if msg.role === 'user'}
          {@const shown = userDisplay(msg)}
          <div class="group my-5 border-l-2 border-accent bg-dark-surface px-4 py-3 sm:px-[22px] sm:py-3.5">
            {#if shown.edits.length}
              <p class="mb-1 flex flex-wrap gap-x-[2ch] text-dark-text-muted">
                {#each shown.edits as edit}
                  <button onclick={() => showArtifact(edit.id)} class="hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent"><span class="text-[var(--oc-peach)]">✎</span> edited {artifacts.get(edit.id) ? latestVersion(artifacts.get(edit.id)!).title : edit.id}</button>
                {/each}
              </p>
            {/if}
            {#if editingIndex === i}
              <!-- svelte-ignore a11y_autofocus -->
              <textarea
                bind:value={editText}
                autofocus
                rows={Math.min(12, Math.max(2, editText.split('\n').length))}
                aria-label="Edit message"
                onkeydown={e => {
                  if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); editingIndex = -1; }
                  else if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); void submitEdit(i); }
                }}
                class="w-full resize-y bg-dark-base px-2 py-1.5 text-dark-text outline-1 outline-dark-border focus:outline-accent"
              ></textarea>
              <div class="mt-1.5 flex items-center gap-[2ch] text-dark-text-faint">
                <span>the original and its answers stay available as an earlier version</span>
                <span class="flex-1"></span>
                <button onclick={() => (editingIndex = -1)} class="oc-link focus-visible:outline-1 focus-visible:outline-accent">cancel</button>
                <button onclick={() => submitEdit(i)} disabled={!editText.trim() || streaming || saving} class="text-accent hover:underline underline-offset-4 disabled:opacity-40 focus-visible:outline-1 focus-visible:outline-accent">send</button>
              </div>
            {:else}
            <div class="text-dark-text">
              <MessageContent message={shown.message} workspace={workspaceTransport.selected} formatSize={formatFileSize} />
            </div>
            <div class="mt-1.5 flex items-center gap-[2ch] text-dark-text-faint">
              {@render messageTime(i)}
              {@render branchSwitcher(i)}
              <span class="flex-1"></span>
              {@render copyAction(i)}
              {@render forkAction(i)}
              {#if !streaming}
                <button
                  onclick={() => startEditing(i)}
                  disabled={saving}
                  aria-label="Edit this message"
                  title="Edit and resend; the original is kept as an earlier version"
                  class="oc-link opacity-0 group-hover:opacity-100 group-has-[:focus-visible]:opacity-100 focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent"
                >edit</button>
                <button
                  onclick={() => retryFromIndex(i)}
                  disabled={saving}
                  aria-label="Retry from this message"
                  title="Retry from this message"
                  class="oc-link opacity-0 group-hover:opacity-100 group-has-[:focus-visible]:opacity-100 focus-visible:opacity-100 focus-visible:outline-1 focus-visible:outline-accent"
                >retry</button>
              {/if}
            </div>
            {/if}
          </div>
        {:else if msg.role === 'assistant'}
          {@const finished = !(streaming && i === messages.length - 1)}
          {@const closesTurn = finished && !msg.tool_calls?.length && messages[i + 1]?.role !== 'assistant' && messages[i + 1]?.role !== 'tool'}
          {#if branchNav(i)}
            <div class="mb-1 flex items-center gap-[1ch] px-4 text-dark-text-faint sm:px-[22px]">
              <span>answer</span>
              {@render branchSwitcher(i)}
            </div>
          {/if}
          {#if meta[i]?.compaction}
            <div class="my-5 flex items-center gap-[1ch] text-dark-text-faint" role="separator" aria-label="Conversation compacted">
              <span class="h-px flex-1 bg-dark-border"></span>
              <span class="text-[var(--oc-violet)]">compacted</span>
              <span>· earlier messages are no longer sent to the model</span>
              <span class="h-px flex-1 bg-dark-border"></span>
            </div>
          {/if}
          <div class={['group relative min-w-0 px-4 sm:px-[22px]', closesTurn || !finished ? 'mb-4' : 'mb-1', meta[i]?.compaction ? 'border-l border-[var(--oc-violet)]' : '']}>
            {#if meta[i]?.compaction}
              <details class="text-dark-text-secondary">
                <summary class="cursor-pointer text-[var(--oc-violet)] focus-visible:outline-1 focus-visible:outline-accent">summary{checkpointParts(messageText(msg.content)).recent ? ' and recent messages' : ''} · {messageText(msg.content).length.toLocaleString('en-US')} chars</summary>
                <div class="mt-2 max-w-[110ch] text-dark-text">
                  <MessageContent message={rawMessages[i] ? msg : { ...msg, content: checkpointParts(messageText(msg.content)).summary }} workspace={workspaceTransport.selected} raw={!!rawMessages[i]} formatSize={formatFileSize} />
                </div>
              </details>
            {:else if messageText(msg.content).trim() || typeof msg.content !== 'string' || !finished}
              <div class="max-w-[110ch] text-dark-text">
                <MessageContent message={msg} workspace={workspaceTransport.selected} raw={!!rawMessages[i]} thinking={!finished} formatSize={formatFileSize} />
              </div>
            {/if}
            <!-- Results remain attached to their originating call. -->
            {#if msg.tool_calls && msg.tool_calls.length > 0}
              <div class={['min-w-0', messageText(msg.content).trim() ? 'my-2.5' : 'my-0.5']}>
                {#each msg.tool_calls as tc}
                  {@const source = toolSourceMap[tc.function.name]}
                  {#if pendingQuestion && (toolRunning(i, tc.id) || storedQuestionCallId === tc.id) && tc.function.name === 'question'}
                    {@render questionPrompt()}
                  {:else if pendingDeveloperApproval?.callId === tc.id}
                    {@render developerApprovalPrompt(pendingDeveloperApproval)}
                  {:else if storedApprovals.length && storedApprovals[0].toolCallId === tc.id}
                    {@render developerApprovalPrompt(storedApprovalRequest(storedApprovals[0]))}
                  {:else if tc.function.name === SUBAGENT_TOOL}
                    {@render subagentCall(tc, toolResultOf(i, tc.id), toolRunning(i, tc.id))}
                  {:else}
                    <ToolActivity
                      compact
                      call={tc}
                      result={toolResultOf(i, tc.id)}
                      running={toolRunning(i, tc.id)}
                      queued={activeTool?.messageIndex === i && !toolRunning(i, tc.id)}
                      source={source?.type === 'developer' ? 'Developer Space' : source?.type === 'skill' ? 'Agent skill' : source?.type === 'mcpset' ? `MCP: ${source.mcpSetName}` : source?.type === 'builtin' ? 'Built-in' : source?.type === 'local' ? `This machine: ${localServers.find(s => s.id === source.localServerId)?.name ?? 'local MCP'}` : source?.type === 'extension' ? `Extension: ${extensions.find(e => e.id === source.extensionId)?.name ?? source.extensionId}` : source?.type === 'frontend' ? 'Chat' : ''}
                    />
                    {#if bindingRequestFor(toolResults.get(i)?.get(tc.id))}<BindingApproval request={bindingRequestFor(toolResults.get(i)?.get(tc.id))!} />{/if}
                    {#if isArtifactTool(tc.function.name)}
                      {@const resultText = toolResults.get(i)?.get(tc.id) ? messageText(toolResults.get(i)!.get(tc.id)!.content) : undefined}
                      {@const artifactId = artifactIdForCall(tc.function.name, tc.function.arguments, resultText)}
                      {@const artifact = artifactId ? artifacts.get(artifactId) : undefined}
                      {#if artifact}
                        {@const version = (() => { try { return Number(JSON.parse(resultText!).version) || 0; } catch { return 0; } })()}
                        <button
                          onclick={() => showArtifact(artifact.id, version)}
                          class={['my-1.5 flex w-full max-w-md items-center gap-[1ch] border px-3 py-2 text-left hover:bg-dark-surface focus-visible:outline-1 focus-visible:outline-accent', openArtifactId === artifact.id ? 'border-accent' : 'border-dark-border']}
                        >
                          <span class="text-[var(--oc-violet)]">◆</span>
                          <span class="min-w-0 flex-1 truncate text-dark-text">{artifact.versions[(version || artifact.versions.length) - 1]?.title ?? artifact.id}</span>
                          <span class="shrink-0 text-dark-text-faint">{latestVersion(artifact).type}{version ? ` · v${version}` : ''}</span>
                          <span class="shrink-0 text-accent">open</span>
                        </button>
                      {/if}
                    {/if}
                    {#if tc.function.name.startsWith('dev_') && toolResults.get(i)?.get(tc.id)}
                      {@render developerChanges(parseDeveloperResult(messageText(toolResults.get(i)!.get(tc.id)!.content)))}
                    {/if}
                    {#if skillRunProgress[tc.id] && toolRunning(i, tc.id)}
                      <p role="status" class="ml-[2ch] truncate text-[var(--oc-peach)]">~ {skillRunProgress[tc.id]}</p>
                    {/if}
                  {/if}
                {/each}
              </div>
            {/if}
            {#if closesTurn}
              <div class="mt-2 flex flex-wrap items-center gap-x-[1ch] text-dark-text-faint">
                <span class="text-accent" aria-hidden="true">▣</span>
                <span class="text-dark-text">{activePresetName || 'Chat'}</span>
                <span aria-hidden="true">·</span>
                <span class="text-dark-text-muted">{@render modelBadge(i)}</span>
                {#if meta[i]?.created_at}<span aria-hidden="true">·</span>{/if}
                {@render messageTime(i)}
                <span class="ml-[1ch] flex gap-[2ch]">
                  {@render copyAction(i)}
                  {@render readAction(i)}
                  {@render rawToggle(i)}
                  {@render forkAction(i)}
                </span>
              </div>
            {:else}
              <!-- Intermediate steps (tool calls) take no row of their own:
                   time and actions float at the top right on hover, so
                   consecutive tool steps stay packed together. -->
              <div class="pointer-events-none absolute right-4 top-0 z-10 flex items-center gap-[2ch] bg-dark-base pl-[1ch] text-dark-text-faint opacity-0 group-hover:pointer-events-auto group-hover:opacity-100 group-has-[:focus-visible]:pointer-events-auto group-has-[:focus-visible]:opacity-100 sm:right-[22px]">
                {@render messageTime(i)}
                {@render copyAction(i)}
                {@render rawToggle(i)}
                {@render forkAction(i)}
              </div>
            {/if}
          </div>
        {/if}
        <!-- Tool messages are rendered in the originating assistant's cards. -->
      {/each}
      {#if skillRunProgress[`wait-${turnTraceId}`]}
        <p role="status" class="px-4 text-[var(--oc-peach)] sm:px-[22px]">~ background skills: {skillRunProgress[`wait-${turnTraceId}`]}</p>
      {/if}
      <!-- A background run streams the step it is on; the text is replaced by
           the saved message as soon as the server stores it. -->
      {#if backgroundRunActive}
        {#if backgroundDraft}
          <div class="my-5 px-4 text-dark-text sm:px-[22px]">
            <MessageContent message={{ role: 'assistant', content: backgroundDraft }} workspace={workspaceTransport.selected} formatSize={formatFileSize} />
          </div>
        {/if}
        <p role="status" class="px-4 text-[var(--oc-peach)] sm:px-[22px]">~ running on the server{backgroundProgress ? `: ${backgroundProgress}` : '…'} <span class="text-dark-text-muted">— you can close this page</span></p>
      {/if}
      <!-- Another device answers this conversation: its live answer, read only. -->
      {#if presenceWatching}
        {#if presenceWatching.draft}
          <div class="my-5 px-4 text-dark-text sm:px-[22px]">
            <MessageContent message={{ role: 'assistant', content: presenceWatching.draft }} workspace={workspaceTransport.selected} formatSize={formatFileSize} />
          </div>
        {/if}
        <p role="status" class="px-4 text-[var(--oc-peach)] sm:px-[22px]">~ answering on {presenceWatching.device || 'another device'}{presenceWatching.status ? `: ${presenceWatching.status}` : '…'} <span class="text-dark-text-muted">— watching live</span></p>
      {/if}
    {/if}
    </div>
  </div>
  {#if scrollIndicatorVisible && scrollThumbHeight > 0}
    <div aria-hidden="true" class="pointer-events-none absolute right-0 top-0 z-10 w-1 bg-dark-text-muted/60" style:height={`${scrollThumbHeight}px`} style:transform={`translateY(${scrollThumbTop}px)`}></div>
  {/if}
  {#if awayFromLatest}
    <button
      onclick={() => scrollToBottom(true)}
      class="absolute bottom-3 right-3 z-10 inline-flex min-h-11 items-center gap-2 border border-dark-border-subtle bg-dark-surface px-3 py-2 text-xs text-dark-text-secondary hover:bg-dark-elevated hover:text-dark-text focus-visible:outline-2 focus-visible:outline-accent sm:min-h-0 sm:right-8"
    >Jump to latest <ArrowDown size={14} /></button>
  {/if}
  </div>

  <!-- Input area -->
  <div class="mx-auto w-full max-w-[1200px] shrink-0 px-2 pb-2 sm:px-4 sm:pb-3">
    <!-- Local MCP servers and browser extensions are each approved once, so the
         fact that a model can run something on this computer has to stay
         visible and revocable while it is true — not only at the moment it was
         granted. One strip, because the reader's question is "what can this
         page reach on my machine", not "which subsystem is it". -->
    {#if activeBrowserTools.length > 0}
      <div role="status" class="mb-0.5 flex items-center gap-[2ch] border-l-2 border-[var(--oc-green)] bg-dark-surface px-4 py-1.5 text-dark-text-muted sm:px-[22px]">
        <span class="min-w-0 flex-1 truncate" title={activeBrowserTools.map(t => t.name).join(', ')}><span class="text-[var(--oc-green)]">■</span> <span class="tabular-nums">{activeBrowserTools.length}</span> tool source{activeBrowserTools.length === 1 ? '' : 's'} active on this device</span>
        <button onclick={() => openToolGroup(activeLocalServers.length > 0 ? 'browser-mcp' : 'browser-extensions')} aria-haspopup="dialog" aria-label="Manage tool sources active on this device" class="oc-link shrink-0 focus-visible:outline-1 focus-visible:outline-accent">manage</button>
      </div>
    {/if}

    <!-- Media storage hint: one quiet, dismissible notice, never a toast per image -->
    {#if mediaStorageOff && !mediaHintDismissed}
      <div role="status" class="mb-0.5 flex items-start gap-[2ch] border-l-2 border-[var(--oc-peach)] bg-dark-surface px-4 py-1.5 text-dark-text-muted sm:px-[22px]">
        <span class="flex-1">
          Media storage is not configured, so attached images stay in this tab only and conversation history keeps a
          placeholder instead.
          <a href="#/settings/storage" class="text-[var(--oc-peach)] underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent">Configure media storage</a>
        </span>
        <button onclick={() => (mediaHintDismissed = true)} aria-label="Dismiss the media storage notice" class="oc-link shrink-0 focus-visible:outline-1 focus-visible:outline-accent"><X size={13} /></button>
      </div>
    {/if}

    <!-- Questions MCP servers ask while their tool runs (elicitation) -->
    <div class="mb-0.5"><McpElicitation active={streaming} scope="chats" /></div>

    {#if goal}
      <div class="mb-0.5 flex items-baseline gap-[2ch] border-l-2 border-[var(--oc-violet)] bg-dark-surface px-4 py-1.5 sm:px-[22px]">
        <span class={['shrink-0', goal.status === 'complete' ? 'text-[var(--oc-green)]' : goal.status === 'blocked' ? 'text-[var(--oc-red)]' : 'text-[var(--oc-violet)]']} role="status">◎ goal {goal.status === 'active' && !streaming ? 'waiting' : goal.status}</span>
        <span class="min-w-0 flex-1 truncate text-dark-text-secondary" title={goal.note ? `${goal.text}\n\n${goal.note}` : goal.text}>{goal.text}{goal.note ? ` — ${goal.note}` : ''}</span>
        {#if streaming && goal.status === 'active' && !backgroundRunActive}<span class="hidden shrink-0 text-dark-text-faint sm:inline" title="To let a goal go on after you close the page, turn on background runs in the workbench (Assistant tools).">keep this page open</span>{/if}
        {#if !streaming && goal.status !== 'complete'}<button onclick={resumeGoal} disabled={!selectedModel || loadingTools} class="shrink-0 text-dark-text hover:underline underline-offset-4 disabled:opacity-40 focus-visible:outline-1 focus-visible:outline-accent">resume</button>{/if}
        <button onclick={() => setGoal(null)} aria-label="Remove the goal" class="oc-link shrink-0 focus-visible:outline-1 focus-visible:outline-accent"><X size={12} /></button>
      </div>
    {/if}

    <!-- Messages waiting on the server for the background run -->
    {#if serverQueue.length > 0}
      <div class="mb-0.5 border-l-2 border-[var(--oc-peach)] bg-dark-surface" aria-live="polite">
        <div class="flex flex-wrap items-center gap-x-[2ch] gap-y-1 px-4 pt-2 pb-1 sm:px-[22px]">
          <span class="text-[var(--oc-peach)]">{serverQueue.length} queued on the server</span>
          <span class="text-dark-text-muted">the background run takes {serverQueue.length === 1 ? 'it' : 'them'} at its next step — you can close this page</span>
        </div>
        <ol class="max-h-40 overflow-y-auto pb-1.5">
          {#each serverQueue as item, i (item.id)}
            <li class="flex items-center gap-[1ch] px-4 py-0.5 sm:px-[22px]">
              <span class="shrink-0 text-dark-text-faint">{i + 1}.</span>
              <span class="min-w-0 flex-1 truncate text-dark-text-secondary" title={item.content}>{item.content}</span>
              <button onclick={() => removeServerQueued(item.id)} aria-label="Remove queued message" class="oc-link shrink-0 focus-visible:outline-1 focus-visible:outline-accent"><X size={12} /></button>
            </li>
          {/each}
        </ol>
      </div>
    {/if}

    <!-- Messages waiting for the running turn -->
    {#if queuedMessages.length > 0}
      <div class="mb-0.5 border-l-2 border-[var(--oc-peach)] bg-dark-surface" aria-live="polite">
        <div class="flex flex-wrap items-center gap-x-[2ch] gap-y-1 px-4 pt-2 pb-1 sm:px-[22px]">
          <span class="text-[var(--oc-peach)]">{queuedMessages.length} queued</span>
          <span class="text-dark-text-muted">{backgroundRunActive ? 'sent when the background run finishes' : streaming ? 'sent to the agent at its next step' : 'waiting — the last turn stopped'}</span>
          <span class="flex-1"></span>
          {#if !streaming}
            <button onclick={sendQueuedNow} disabled={!selectedModel || loadingTools} class="text-dark-text hover:underline underline-offset-4 disabled:opacity-40 focus-visible:outline-1 focus-visible:outline-accent">send now</button>
          {:else}
            <button onclick={interruptAndSend} class="text-dark-text hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent" title="Stop the current step and continue with the queued messages now (Ctrl+Enter)">interrupt &amp; send</button>
          {/if}
          <button onclick={() => (queuedMessages = [])} class="oc-link focus-visible:outline-1 focus-visible:outline-accent">clear</button>
        </div>
        <ol class="max-h-40 overflow-y-auto pb-1.5">
          {#each queuedMessages as item, i (item.id)}
            {@const shown = visibleUserText(item.text)}
            {@const shownItem = { ...item, text: shown.text }}
            <li class="flex items-center gap-[1ch] px-4 py-0.5 sm:px-[22px]">
              <span class="shrink-0 text-dark-text-faint">{i + 1}.</span>
              <span class="min-w-0 flex-1 truncate text-dark-text-secondary" title={shownItem.text}>{shown.edits.length ? '✎ ' : ''}{queuedPreview(shownItem)}</span>
              <button onclick={() => editQueued(item.id)} class="oc-link shrink-0 focus-visible:outline-1 focus-visible:outline-accent" title="Move back to the composer">edit</button>
              <button onclick={() => removeQueued(item.id)} aria-label="Remove queued message" class="oc-link shrink-0 focus-visible:outline-1 focus-visible:outline-accent"><X size={12} /></button>
            </li>
          {/each}
        </ol>
      </div>
    {/if}

    {#if subagentPickerOpen && pickerSubagents.length > 0}
      <div id="subagent-picker" role="listbox" aria-label="Subagents" class="mb-0.5 max-h-[min(18rem,40dvh)] overflow-y-auto bg-dark-surface py-1.5">
        {#each pickerSubagents as run, index (run.id)}
          {@const live = !subagentTerminal(run.status)}
          <button
            role="option"
            aria-selected={index === subagentPickerIndex}
            tabindex="-1"
            onmousedown={e => e.preventDefault()}
            onmousemove={() => (subagentPickerIndex = index)}
            onclick={() => openSubagent(run.id)}
            class={['flex w-full items-baseline gap-[2ch] px-4 py-[3px] text-left sm:px-[22px]', index === subagentPickerIndex ? 'bg-[var(--oc-peach)] text-[#1b1414]' : 'text-dark-text-secondary']}
          >
            <span class={['w-[1ch] shrink-0', index === subagentPickerIndex ? '' : live ? 'text-[var(--oc-peach)]' : run.status === 'failed' ? 'text-[var(--oc-red)]' : 'text-dark-text-faint']}>{live ? '~' : run.status === 'failed' ? '!' : '✓'}</span>
            <span class={['shrink-0', index === subagentPickerIndex ? '' : 'text-dark-text']}>{subagentTitle(run)}</span>
            <span class={['min-w-0 flex-1 truncate', index === subagentPickerIndex ? '' : 'text-dark-text-muted']}>{run.description}{live && run.activity ? ` — ${run.activity}` : ''}</span>
            <span class={['shrink-0 tabular-nums', index === subagentPickerIndex ? '' : 'text-dark-text-faint']}>{subagentStatusLabel(run)} · {subagentElapsed(run, subagentNow)}</span>
          </button>
        {/each}
        <p class="px-4 pt-1 text-dark-text-faint sm:px-[22px]">↑↓ select · enter open · ctrl+d stop · esc close</p>
      </div>
    {/if}
    {#if commandSuggestions.length > 0}
      <div id="command-suggestions" role="listbox" aria-label="Commands" class="mb-0.5 max-h-[min(18rem,40dvh)] overflow-y-auto bg-dark-surface py-1.5">
        {#each commandSuggestions as c, index (c.scope + c.name)}
          <button
            id={`command-option-${index}`}
            role="option"
            aria-selected={index === commandIndex}
            aria-disabled={c.disabled}
            tabindex="-1"
            onmousedown={e => e.preventDefault()}
            onmousemove={() => (commandIndex = index)}
            onclick={() => pickCommand(c, true)}
            class={['flex w-full items-baseline gap-[2ch] px-4 py-[3px] text-left sm:px-[22px]', index === commandIndex ? 'bg-[var(--oc-peach)] text-[#1b1414]' : c.disabled ? 'text-dark-text-faint' : 'text-dark-text-secondary']}
          >
            <span class="shrink-0"><span class={index === commandIndex ? '' : 'text-dark-text'}>/{c.name}</span>{#if c.args}<span class={['ml-[1ch]', index === commandIndex ? '' : 'text-dark-text-faint']}>{c.args}</span>{/if}</span>
            <span class={['min-w-0 flex-1 truncate', index === commandIndex ? '' : 'text-dark-text-muted']}>{c.description}</span>
            {#if c.scope !== 'built-in'}<span class={['shrink-0', index === commandIndex ? '' : 'text-[var(--oc-violet)]']}>{c.scope}</span>{/if}
          </button>
        {/each}
        <p class="px-4 pt-1 text-dark-text-faint sm:px-[22px]">↑↓ select · enter run · tab fill · esc close</p>
      </div>
    {/if}

    <div class={['border-l-2 bg-dark-elevated px-4 pt-3 pb-2.5 sm:px-[22px] sm:pt-3.5', streaming ? 'border-[var(--oc-peach)]' : 'border-accent']}>
      <!-- Pending attachments -->
      {#if pendingArtifactEdits.length > 0}
        <p class="mb-2 flex flex-wrap items-center gap-x-[2ch] text-dark-text-muted">
          {#each pendingArtifactEdits as edit}
            <span class="inline-flex items-center gap-[1ch]">
              <button onclick={() => showArtifact(edit.id)} class="hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent"><span class="text-[var(--oc-peach)]">✎</span> {artifacts.get(edit.id) ? latestVersion(artifacts.get(edit.id)!).title : edit.id}</button>
              <button onclick={() => (pendingArtifactEdits = pendingArtifactEdits.filter(e => e.id !== edit.id))} aria-label="Discard this edit" title="Discard this edit" class="text-dark-text-faint hover:text-[var(--oc-red)] focus-visible:outline-1 focus-visible:outline-accent"><X size={12} /></button>
            </span>
          {/each}
          <span class="text-dark-text-faint">· sent with your next message</span>
        </p>
      {/if}
      {#if pendingImages.length > 0}
        <div class="mb-2.5 flex flex-wrap gap-2">
          {#each pendingImages as att, i}
            {@const refused = attachmentRefusal(att, acceptedInputs)}
            <div class={['group flex max-w-full items-center gap-[1ch] bg-dark-base py-1 pr-1 pl-2', refused ? 'text-[var(--oc-red)]' : 'text-dark-text-secondary']} title={refused || att.name}>
              {#if att.modality === 'image'}
                <img src={att.dataUrl} alt={att.name} class={['size-7 object-cover', refused ? 'opacity-60' : '']} />
              {:else if att.modality === 'audio'}
                <FileAudio size={14} class="shrink-0" />
              {:else if att.modality === 'video'}
                <FileVideo size={14} class="shrink-0" />
              {:else}
                <FileText size={14} class="shrink-0" />
              {/if}
              <span class="min-w-0 max-w-48 truncate">{att.name}</span>
              <span class="shrink-0 text-dark-text-muted">{formatFileSize(att.size)}</span>
              <button
                onclick={() => removeImage(i)}
                aria-label={`Remove ${att.name}`}
                title="Remove"
                class="oc-link shrink-0 p-0.5 focus-visible:outline-1 focus-visible:outline-accent"
              ><X size={12} /></button>
            </div>
          {/each}
        </div>
        {#if pendingRefusals.length > 0}
          <p role="alert" class="mb-2 text-[var(--oc-red)]">{pendingRefusals[0]} Remove it or choose another model.</p>
        {/if}
      {/if}

      <!-- Hidden file input -->
      <input
        bind:this={fileInput}
        type="file"
        accept={acceptAttribute(acceptedInputs)}
        multiple
        class="hidden"
        onchange={handleFilePick}
      />

      <textarea
        bind:this={composerInput}
        bind:value={userInput}
        use:growComposer={userInput}
        onkeydown={handleKeydown}
        onpaste={handlePaste}
        role="combobox"
        aria-expanded={commandSuggestions.length > 0}
        aria-controls="command-suggestions"
        aria-autocomplete="list"
        aria-activedescendant={commandSuggestions.length > 0 ? `command-option-${commandIndex}` : undefined}
        aria-label="Message"
        placeholder={models.length === 0 ? 'No models available' : presenceWatching ? `Answering on ${presenceWatching.device || 'another device'} — take over to write here` : compacting ? 'Compacting the conversation…' : streaming ? 'Queue a message for the agent…  (ctrl+enter interrupts)' : 'Write a message…  (/ for commands)'}
        disabled={models.length === 0 || !!presenceWatching}
        rows={1}
        class="block min-h-[1.65em] max-h-[min(16rem,35dvh)] w-full resize-none overflow-y-auto bg-transparent text-base leading-relaxed text-dark-text placeholder:text-dark-text-muted focus:outline-none disabled:text-dark-text-muted sm:text-sm"
      ></textarea>

      <!-- Status line: mode, model, provider and effort, each opens its picker. -->
      <div class="mt-2.5 flex min-w-0 flex-wrap items-center gap-x-[2ch] gap-y-1">
        <button
          onclick={() => (presets.length > 0 ? (palette = 'presets') : openWorkbench('prompt'))}
          title={presets.length > 0 ? 'Preset (shift+tab on an empty composer cycles)' : 'Save the current setup as a preset in the workbench'}
          class={['shrink-0 hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent', streaming ? 'text-[var(--oc-peach)]' : 'text-accent']}
        >{activePresetName || 'Chat'}</button>
        <button
          onclick={() => (palette = 'models')}
          disabled={loading || models.length === 0}
          aria-label={`Model: ${selectedModel || 'none'}`}
          title={providerLabel(selectedModel) ? `Model (ctrl+m) · ${providerLabel(selectedModel)}` : 'Model (ctrl+m)'}
          class="min-w-0 truncate text-dark-text hover:underline underline-offset-4 decoration-dark-text-faint disabled:text-dark-text-muted focus-visible:outline-1 focus-visible:outline-accent"
        >{selectedModel ? modelLabel(selectedModel) : 'no model'}{#if selectedModel && !models.includes(selectedModel)}<span class="text-[var(--oc-red)]"> · unavailable</span>{/if}</button>
        {#if reasoningEffortOptions.length > 0}
          <button
            onclick={() => (palette = 'effort')}
            aria-label={`Reasoning effort: ${effectiveReasoningEffort || 'default'}`}
            title="Reasoning effort — models without reasoning may reject it"
            class="shrink-0 text-dark-text-muted hover:text-dark-text hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent"
          >{effectiveReasoningEffort || 'default'}</button>
        {/if}
        {#if developerTools && developerAvailable}
          <button
            onclick={() => (palette = 'shell')}
            aria-haspopup="dialog"
            aria-label={`Shell commands: ${DEVELOPER_MODES.find(m => m.id === developerMode)?.label}. Choose a mode.`}
            title={`Shell commands: ${DEVELOPER_MODES.find(m => m.id === developerMode)?.label}\n${DEVELOPER_MODES.find(m => m.id === developerMode)?.description}\nClick to choose ask, auto or allow all.`}
            class={[
              'shrink-0 inline-flex items-center gap-1 hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent',
              developerMode === 'all' ? 'text-[var(--oc-red)]' : developerMode === 'auto' ? 'text-[var(--oc-peach)]' : 'text-dark-text-muted hover:text-dark-text',
            ]}
          ><SquareTerminal size={13} aria-hidden="true" />{developerMode === 'all' ? 'allow all' : developerMode === 'auto' ? 'auto' : 'ask'}</button>
        {/if}
        {#if backgroundRunsOn}
          <button
            onclick={() => openToolGroup('assistant-tools')}
            title="This conversation runs on the server and keeps going after you leave. Change it in the workbench."
            class="shrink-0 text-[var(--oc-violet)] hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent"
          >background</button>
        {/if}
        <span class="flex-1"></span>
        <button
          onclick={() => openWorkbench()}
          aria-label={`Workbench${toolCount > 0 ? ` (${toolCount} tools)` : ''}`}
          aria-expanded={showWorkbench}
          aria-haspopup="dialog"
          title={`Workbench — system prompt, skills and tools${toolSourcesSummary ? `\n${toolSourcesSummary}` : '\nNo tools selected'}${toolContextTokens > 0 ? `\n≈${formatTokens(toolContextTokens)} tokens of tool schemas and instructions on every call` : ''}${failedToolSources.length ? `\nNot connected: ${failedToolSources.join(', ')}` : ''}${systemPrompt.trim() ? '\nSystem prompt set' : ''}`}
          class={['oc-link shrink-0 inline-flex items-center gap-1 focus-visible:outline-1 focus-visible:outline-accent', failedToolSources.length ? '!text-[var(--oc-red)]' : toolCount === 0 && !loadingTools ? 'text-dark-text-muted' : '']}
        >{#if loadingTools}<Loader2 size={13} class="animate-spin motion-reduce:animate-none" aria-hidden="true" />{:else}<Wrench size={13} aria-hidden="true" />{/if}{#if toolCount > 0}<span class="tabular-nums">{toolCount}</span>{/if}{#if failedToolSources.length}<span aria-label={`${failedToolSources.length} tool source${failedToolSources.length === 1 ? '' : 's'} not connected`}>!</span>{/if}{#if systemPrompt.trim()}<span class="text-accent" title="A system prompt is set">▪</span>{/if}</button>
        <button
          onclick={() => fileInput?.click()}
          disabled={models.length === 0}
          aria-label="Attach files"
          title={`Attach — paste or drop works too. This model reads: ${acceptedInputs ? acceptedInputs.join(', ') : 'unknown (the provider decides)'}. Text files are sent as text to any model.`}
          class="oc-link shrink-0 inline-flex items-center gap-1 disabled:opacity-40 focus-visible:outline-1 focus-visible:outline-accent"
        ><Paperclip size={14} aria-hidden="true" /></button>
        <VoiceInput compact contextKey={voiceContext} disabled={models.length === 0} bind:recording={chatRecording} bind:transcribing={chatTranscribing} ontext={text => { userInput = (userInput ? userInput + ' ' : '') + text; }} />
        {#if presenceWatching}
          <button
            onclick={takeOverConversation}
            disabled={takingOver}
            title={`Stop the turn on ${presenceWatching.device || 'the other device'} and continue here. What it already saved stays; its unsaved step is lost.`}
            aria-label="Take over this conversation"
            class="shrink-0 text-[var(--oc-peach)] hover:underline underline-offset-4 disabled:opacity-40 focus-visible:outline-1 focus-visible:outline-accent"
          >{takingOver ? 'taking over…' : 'take over'}</button>
        {:else if streaming}
          <button
            onclick={sendMessage}
            disabled={(!userInput.trim() && pendingImages.length === 0) || chatRecording || chatTranscribing}
            title="Queue (Enter) — delivered to the agent at its next step. Ctrl+Enter interrupts and sends now."
            aria-label="Queue message"
            class="shrink-0 text-dark-text hover:underline underline-offset-4 disabled:text-dark-text-faint disabled:no-underline focus-visible:outline-1 focus-visible:outline-accent"
          >queue</button>
          <button
            onclick={stopStreaming}
            title="Stop (Esc twice) — queued messages are kept"
            aria-label="Stop response"
            class="shrink-0 text-[var(--oc-red)] hover:underline underline-offset-4 focus-visible:outline-1 focus-visible:outline-accent"
          >■ stop</button>
        {:else}
          <button
            onclick={sendMessage}
            disabled={(!userInput.trim() && pendingImages.length === 0) || !selectedModel || models.length === 0 || chatRecording || chatTranscribing || loadingTools}
            title="Send (Enter) — Shift+Enter for a new line"
            aria-label="Send message"
            class="shrink-0 inline-flex items-center text-accent hover:opacity-80 disabled:text-dark-text-faint disabled:hover:opacity-100 focus-visible:outline-1 focus-visible:outline-accent"
          ><CornerDownLeft size={15} aria-hidden="true" /></button>
        {/if}
      </div>
    </div>

    <!-- Key hints, as in a terminal agent's footer. -->
    <div class="hidden justify-between gap-6 px-0.5 pt-1 text-[10px] leading-tight whitespace-nowrap text-dark-text-muted sm:flex">
      <div class="flex gap-[2ch]">
        {#if streaming}
          <span class="text-[var(--oc-peach)]">working…</span>
          {#if escArmedAt}
            <span role="status" class="text-[var(--oc-peach)]"><kbd class="text-dark-text">esc</kbd> again to {queuedMessages.length ? 'interrupt and send queued' : 'interrupt'}</span>
          {:else}
            <span><kbd class="text-dark-text">esc</kbd> interrupt</span>
          {/if}
        {:else}
          <span><kbd class="text-dark-text">enter</kbd> send</span>
          <span class="hidden md:inline"><kbd class="text-dark-text">shift+enter</kbd> newline</span>
        {/if}
      </div>
      <div class="flex gap-[2ch]">
        {#if runningSubagents.length > 0}
          <button onclick={() => { subagentPickerOpen = !subagentPickerOpen; subagentPickerIndex = 0; }} class="hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent" title="Running subagents of this chat (↓ on an empty prompt). Finished ones open from their report in the chat.">
            <kbd class="text-dark-text">↓</kbd> <span class="text-[var(--oc-peach)]">{runningSubagents.length} subagent{runningSubagents.length === 1 ? '' : 's'} running</span>
          </button>
        {/if}
        <span class="hidden lg:inline"><kbd class="text-dark-text">ctrl+,</kbd> tools</span>
        {#if presets.length > 0}<span class="hidden lg:inline"><kbd class="text-dark-text">shift+tab</kbd> presets</span>{/if}
        <span><kbd class="text-dark-text">ctrl+m</kbd> model</span>
        <span><kbd class="text-dark-text">ctrl+p</kbd> commands</span>
      </div>
    </div>
  </div>

  {#snippet developerApprovalPrompt(request: PendingDeveloperApproval)}
    <div role="group" aria-label="Command approval" class="my-2 w-full border-l-2 border-[var(--oc-peach)] bg-dark-surface px-4 py-3">
      <p class="text-sm text-dark-text">{request.name === 'dev_add_mcp' ? 'Add this MCP server to' : request.name === 'dev_remove_mcp' ? 'Remove this MCP server from' : 'Run this command in'} {request.space ? `the Developer Space ${developerSpaceName(request.space)}` : 'your Developer Space'}{request.project ? ` (${request.project})` : ''}?</p>
      {#if request.name === 'dev_add_mcp'}<p class="mt-1 text-xs text-[var(--oc-peach)]">A server with this name is replaced. Its tools then run in this chat without asking.</p>{/if}
      {#if request.reason}<p class="mt-1 text-xs text-[var(--oc-peach)]">Auto mode asks because this command {request.reason}.</p>{/if}
      <pre class="mt-2 max-h-40 overflow-auto whitespace-pre-wrap break-words bg-dark-base px-3 py-2 text-xs text-dark-text">{request.command}</pre>
      <div class="mt-3 flex flex-wrap gap-2">
        <button type="button" onclick={() => request.resolve('once')} class="px-3 py-1.5 text-xs bg-accent text-dark-base hover:bg-accent-hover focus-visible:outline-2 focus-visible:outline-accent">Allow</button>
        {#if request.name === 'dev_bash'}
          <button type="button" onclick={() => request.resolve('always')} class="border border-dark-border-subtle px-3 py-1.5 text-xs text-dark-text-secondary hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-accent" title={request.reason ? 'Only this exact command' : 'Commands chained with && ; | or $( ) still ask'}>{request.reason ? 'Always allow this exact command in this chat' : `Always allow ${developerApprovalFor(request.command)} in this chat`}</button>
        {/if}
        <button type="button" onclick={() => request.resolve('deny')} class="border border-dark-border-subtle px-3 py-1.5 text-xs text-dark-text-secondary hover:text-red-400 hover:bg-dark-elevated focus-visible:outline-2 focus-visible:outline-accent">Deny</button>
      </div>
    </div>
  {/snippet}

  {#snippet developerChanges(view: ReturnType<typeof parseDeveloperResult>)}
    {#if view.changed.length || view.diff}
      <details class="ml-[2ch] my-1 min-w-0 text-xs">
        <summary class="cursor-pointer text-dark-text-muted hover:text-dark-text-secondary focus-visible:outline-1 focus-visible:outline-accent">
          {view.changed.length} file{view.changed.length === 1 ? '' : 's'} changed{view.project ? ` in ${view.project}` : ''}{view.space ? ` on ${developerSpaceName(view.space)}` : ''} · diff
        </summary>
        <div class="mt-1 flex flex-wrap gap-x-3 gap-y-1">
          {#each view.changed as file}
            <a href={developerFileLink(view.project, file, view.space)} class="text-accent underline-offset-2 hover:underline" title="Open in the Developer Spaces editor">{file}</a>
          {/each}
        </div>
        {#if view.diff}
          <pre class="mt-1 max-h-96 overflow-auto bg-dark-base py-2 font-mono leading-5">{#each view.diff.split('\n') as line}<div class={['px-3', diffLineClass(line)]}>{line || ' '}</div>{/each}</pre>
        {/if}
        {#if view.truncated}<p class="mt-1 text-dark-text-muted">The diff is longer than shown; open the file to see all of it.</p>{/if}
      </details>
    {/if}
  {/snippet}

  {#snippet questionPrompt()}
    {#if pendingQuestion}
      <details open class="my-2 w-full border-l-2 border-[var(--oc-violet)] bg-dark-surface">
        <summary class="cursor-pointer px-4 py-3 hover:bg-dark-elevated focus-visible:outline-1 focus-visible:outline-accent">
          <span class="inline-flex items-center gap-2">
            <MessageCircleQuestion size={15} class="shrink-0 text-[var(--oc-violet)]" />
            {#if pendingQuestion.header}
              <span class="text-sm font-medium text-dark-text">{pendingQuestion.header}</span>
            {:else}
              <span class="text-sm font-medium text-dark-text">Question</span>
            {/if}
          </span>
          <span class="block mt-2 text-sm text-dark-text-secondary whitespace-pre-wrap break-words">{pendingQuestion.question}</span>
          <span class="block mt-1 text-xs text-dark-text-muted">Waiting for your answer · Click to answer</span>
        </summary>
        <div class="px-4 py-3">
          {#if pendingQuestion.multiple}<p class="mb-3 text-xs text-dark-text-muted">Select one or more options, then submit.</p>{/if}
          <div class="space-y-1.5">
            {#each pendingQuestion.options as opt}
              <button
                aria-pressed={pendingQuestion.multiple ? questionSelections.includes(opt.label) : undefined}
                onclick={() => { const q = pendingQuestion; if (!q) return; if (q.multiple) { questionSelections = questionSelections.includes(opt.label) ? questionSelections.filter(label => label !== opt.label) : [...questionSelections, opt.label]; } else { pendingQuestion = null; q.resolve(opt.label); } }}
                class="w-full text-left px-3 py-2 text-sm border border-dark-border-subtle hover:bg-dark-elevated text-dark-text-secondary"
              >
                <div class="font-medium">{opt.label}{#if pendingQuestion.multiple && questionSelections.includes(opt.label)}<span class="ml-2 text-xs">Selected</span>{/if}</div>
                {#if opt.description}
                  <div class="text-xs text-dark-text-muted mt-0.5">{opt.description}</div>
                {/if}
              </button>
            {/each}
            {#if pendingQuestion.multiple}
              <button
                disabled={questionSelections.length === 0}
                onclick={() => { const q = pendingQuestion; if (q && questionSelections.length) { pendingQuestion = null; q.resolve(questionSelections.join(', ')); } }}
                class="px-3 py-2 text-sm bg-accent text-dark-base hover:bg-accent-hover disabled:opacity-50 focus-visible:outline-2 focus-visible:outline-accent"
              >Submit selected answers</button>
            {/if}
            {#if pendingQuestion.custom !== false}
              <div class="pt-1.5">
                <form
                  onsubmit={(e) => { e.preventDefault(); const input = (e.target as HTMLFormElement).elements.namedItem('custom_answer') as HTMLInputElement; const val = input?.value?.trim(); if (val && pendingQuestion) { const q = pendingQuestion; pendingQuestion = null; q.resolve(val); } }}
                  class="flex gap-2"
                >
                  <input
                    name="custom_answer"
                    aria-label="Your answer"
                    type="text"
                    placeholder="Type your own answer..."
                    class="min-w-0 flex-1 border border-dark-border-subtle bg-dark-elevated text-dark-text placeholder:text-dark-text-muted px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/10 focus:border-dark-border-subtle"
                  />
                  <button
                    type="submit"
                    class="px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover"
                  >
                    Submit
                  </button>
                </form>
              </div>
            {/if}
          </div>
        </div>
      </details>
    {/if}
  {/snippet}
</div>

  {#if openArtifact}
    <!-- Artifact canvas: beside the transcript on wide screens, over it below lg. -->
    <div class="fixed inset-0 z-40 flex min-h-0 lg:static lg:z-auto lg:w-[min(48%,56rem)] lg:min-w-[22rem] lg:shrink-0 lg:border-l lg:border-dark-border">
      <div class="min-h-0 min-w-0 flex-1">
        <ArtifactPanel
          artifact={openArtifact}
          version={Math.min(openArtifactVersion || openArtifact.versions.length, openArtifact.versions.length)}
          sentVersions={sentArtifacts.get(openArtifact.id)?.versions.length ?? 0}
          readonly={streaming}
          onversion={v => (openArtifactVersion = v)}
          onclose={() => (openArtifactId = '')}
          onedit={content => editArtifact(openArtifact!.id, content)}
        />
      </div>
    </div>
  {/if}

  {#if showSessionPanel}
    <!-- Session sidebar: what this conversation runs with and has produced. -->
    <aside aria-label="Session" class="fixed inset-y-0 right-0 z-40 w-72 shrink-0 overflow-y-auto border-l border-dark-border bg-dark-base pt-1.5 pl-3 pr-3 pb-3 shadow-[-12px_0_40px_-8px_rgb(0_0_0/0.8)] xl:static xl:z-auto xl:shadow-none">
      <div class="mb-4 flex items-baseline justify-between xl:hidden">
        <span class="font-bold text-dark-text">Session</span>
        <button onclick={() => (showSessionPanel = false)} aria-label="Close session sidebar" class="oc-link focus-visible:outline-1 focus-visible:outline-accent">esc</button>
      </div>

      <section class="mb-6">
        <h2 class="mb-1.5 flex items-baseline justify-between font-bold text-dark-text">
          Context
          {#if contextUsage !== null}
            <span
              class={['font-normal tabular-nums', contextUsage >= 90 ? 'text-[var(--oc-red)]' : contextUsage >= 70 ? 'text-[var(--oc-peach)]' : 'text-dark-text-muted']}
              title={`Latest prompt used ${contextTokens.toLocaleString('en-US')} of ${contextWindow.toLocaleString('en-US')} tokens`}
            >{contextUsage}%</span>
          {/if}
        </h2>
        <div class="flex justify-between text-dark-text-muted"><span>prompt</span><span class="tabular-nums text-dark-text-secondary">{contextTokens.toLocaleString('en-US')}</span></div>
        <div class="flex justify-between text-dark-text-muted"><span>completion</span><span class="tabular-nums text-dark-text-secondary">{completionTokens.toLocaleString('en-US')}</span></div>
        <div class="flex justify-between text-dark-text-muted"><span>total</span><span class="tabular-nums text-dark-text-secondary">{totalTokens.toLocaleString('en-US')}</span></div>
        <div
          class="mt-1.5 flex justify-between border-t border-dark-border pt-1.5 text-dark-text-muted"
          title={conversationCost.unpriced > 0
            ? `${conversationCost.unpriced} call${conversationCost.unpriced === 1 ? '' : 's'} used a model without a price; set prices on the Pricing page.`
            : 'Cost of the model calls in this conversation, from installation pricing.'}
        >
          <span>cost</span>
          <span class="tabular-nums">
            {#if conversationCost.priced > 0}<span class="text-[var(--oc-peach)]">{formatCost(conversationCost.cents)}</span>{:else}<span class="text-dark-text-faint">—</span>{/if}
            {#if conversationCost.unpriced > 0}<span class="text-dark-text-faint"> +{conversationCost.unpriced} unpriced</span>{/if}
          </span>
        </div>
        {#if subagentCost.calls > 0}
          <div class="flex justify-between text-dark-text-muted" title={`${subagentCost.calls} model calls by subagents: ${subagentCost.input.toLocaleString('en-US')} tokens in, ${subagentCost.output.toLocaleString('en-US')} out.`}>
            <span>subagents</span>
            <span class="tabular-nums">{@render spendLabel(subagentCost)}</span>
          </div>
          {#if conversationCost.priced + subagentCost.priced > 0}
            <div class="flex justify-between text-dark-text-secondary"><span>total</span><span class="tabular-nums text-[var(--oc-peach)]">{formatCost(conversationCost.cents + subagentCost.cents)}</span></div>
          {/if}
        {/if}
        {#if historyTruncated}<p class="mt-1 text-dark-text-faint">cost covers loaded messages</p>{/if}
      </section>

      {#if subagents.length > 0}
        <section class="mb-6" aria-label="Subagents">
          <h2 class="mb-1.5 flex items-baseline justify-between font-bold text-dark-text">
            Subagents
            {#if runningSubagents.length > 0}<span class="font-normal text-[var(--oc-peach)]">{runningSubagents.length} running</span>{/if}
          </h2>
          <ul class="space-y-1">
            {#each orderedSubagents.slice(0, 12) as run (run.id)}
              {@const live = !subagentTerminal(run.status)}
              <li>
                <button onclick={() => openSubagent(run.id)} class={['flex w-full min-w-0 flex-col text-left hover:text-dark-text focus-visible:outline-1 focus-visible:outline-accent', focusedSubagentId === run.id ? 'text-dark-text' : 'text-dark-text-muted']}>
                  <span class="flex w-full items-baseline gap-[1ch]">
                    <span class={live ? 'text-[var(--oc-peach)]' : run.status === 'failed' ? 'text-[var(--oc-red)]' : 'text-dark-text-faint'}>{live ? '~' : run.status === 'failed' ? '!' : '✓'}</span>
                    <span class="min-w-0 flex-1 truncate"><span class="text-dark-text-secondary">{subagentTitle(run)}</span> {run.description}</span>
                    <span class="shrink-0 tabular-nums text-dark-text-faint">{subagentElapsed(run, subagentNow)}</span>
                  </span>
                  {#if live && run.activity}<span class="ml-[2ch] truncate text-dark-text-faint">{run.activity}</span>{/if}
                  {#if run.model_calls}
                    {@const spend = subagentSpend([run])}
                    <span class="ml-[2ch] flex justify-between gap-[1ch] tabular-nums text-dark-text-faint" title={`${spend.calls} model calls: ${spend.input.toLocaleString('en-US')} tokens in, ${spend.output.toLocaleString('en-US')} out`}><span>{formatTokens(spend.input + spend.output)} tokens</span><span>{@render spendLabel(spend)}</span></span>
                  {/if}
                </button>
              </li>
            {/each}
          </ul>
          {#if orderedSubagents.length > 12}<p class="mt-1 text-dark-text-faint">+{orderedSubagents.length - 12} more · ↓ on the prompt lists all</p>{/if}
        </section>
      {/if}

      {#if cacheStats.calls > 0}
        <details class="group mb-6">
          <summary class="mb-1.5 flex cursor-pointer list-none items-center gap-1 font-bold text-dark-text [&::-webkit-details-marker]:hidden">
            <ChevronRight size={12} class="shrink-0 text-dark-text-muted group-open:rotate-90" />
            Cache
            {#if cacheStats.last}<span class="ml-auto font-normal tabular-nums text-dark-text-muted">{cacheStats.last.hit}% last</span>{/if}
          </summary>
          {#if cacheStats.last}
            <div class="flex justify-between text-dark-text-muted" title="Prompt tokens of the latest model call served from the provider's cache."><span>read (last)</span><span class="tabular-nums text-dark-text-secondary">{cacheStats.last.read.toLocaleString('en-US')}</span></div>
            <div class="flex justify-between text-dark-text-muted" title="Prompt tokens of the latest model call written to the provider's cache."><span>write (last)</span><span class="tabular-nums text-dark-text-secondary">{cacheStats.last.write.toLocaleString('en-US')}</span></div>
            <div class="flex justify-between text-dark-text-muted"><span>hit (last)</span><span class={['tabular-nums', cacheStats.last.hit > 0 ? 'text-[var(--oc-green)]' : 'text-dark-text-faint']}>{cacheStats.last.hit}%</span></div>
          {/if}
          <div class="mt-1.5 flex justify-between border-t border-dark-border pt-1.5 text-dark-text-muted"><span>read total</span><span class="tabular-nums text-dark-text-secondary">{cacheStats.read.toLocaleString('en-US')}</span></div>
          <div class="flex justify-between text-dark-text-muted"><span>write total</span><span class="tabular-nums text-dark-text-secondary">{cacheStats.write.toLocaleString('en-US')}</span></div>
          <div class="flex justify-between text-dark-text-muted"><span>hit total</span><span class="tabular-nums text-dark-text-secondary">{cacheStats.hit}%</span></div>
          {#if cacheStats.calls > 1 && cacheStats.read === 0 && cacheStats.write === 0}
            <p class="mt-1 text-[var(--oc-peach)]">no cache use reported; for Claude behind an OpenAI-compatible endpoint set the provider's cache format to Anthropic</p>
          {/if}
        </details>
      {/if}

      <section class="mb-6">
        <div class="mb-1.5 flex items-baseline justify-between">
          <h2 class="font-bold text-dark-text">Workbench</h2>
          <button onclick={() => openWorkbench()} class="oc-link focus-visible:outline-1 focus-visible:outline-accent">edit</button>
        </div>
        <ul class="space-y-0.5 text-dark-text-muted">
          <li class="flex gap-[1ch]"><span class={systemPrompt.trim() ? 'text-[var(--oc-green)]' : 'text-dark-text-faint'}>{systemPrompt.trim() ? '■' : '□'}</span>system prompt</li>
          {#each selectedSkillNames as name (name)}
            <li class="flex min-w-0 gap-[1ch]"><span class="text-[var(--oc-green)]">■</span><span class="truncate">{name} <span class="text-dark-text-faint">skill</span></span></li>
          {/each}
          {#each selectedMCPSetNames as name (name)}
            <li class="flex min-w-0 gap-[1ch]"><span class="text-[var(--oc-green)]">■</span><span class="truncate">{name} <span class="text-dark-text-faint">mcp</span></span></li>
          {/each}
          {#each activeBrowserTools as active (active.key)}
            <li class="flex min-w-0 gap-[1ch]"><span class="text-[var(--oc-green)]">■</span><span class="min-w-0 flex-1 truncate">{active.name} <span class="text-dark-text-faint">this device</span></span><button onclick={active.disable} aria-label={`Disable ${active.name} on this device`} class="oc-link shrink-0 focus-visible:outline-1 focus-visible:outline-accent">disable</button></li>
          {/each}
          <li class="flex gap-[1ch]"><span class={toolCount > 0 ? 'text-[var(--oc-green)]' : 'text-dark-text-faint'}>{toolCount > 0 ? '■' : '□'}</span><span><span class="tabular-nums">{toolCount}</span> tool{toolCount === 1 ? '' : 's'} available</span></li>
        </ul>
      </section>

      {#if developerTools && developerAvailable}
        <section class="mb-6" aria-label="Developer Space">
          <div class="mb-1.5 flex items-baseline justify-between">
            <h2 class="font-bold text-dark-text">Developer Space</h2>
            <button onclick={() => openToolGroup('space-tools')} class="oc-link focus-visible:outline-1 focus-visible:outline-accent">edit</button>
          </div>
          <ul class="space-y-0.5 text-dark-text-muted">
            <li class="flex min-w-0 gap-[1ch]">
              <span class={developerSpaceState.tone === 'ok' ? 'text-[var(--oc-green)]' : developerSpaceState.tone === 'bad' ? 'text-[var(--oc-red)]' : 'text-[var(--oc-peach)]'}>■</span>
              <a href={developerSpace ? `#/developer-spaces?space=${encodeURIComponent(developerSpace)}` : '#/developer-spaces'} class="min-w-0 flex-1 truncate hover:text-dark-text" title="Open this space">
                <span class="text-dark-text-secondary">{activeDeveloperSpace?.name || developerSpaceStatus?.name || 'default space'}</span>
                <span class="text-dark-text-faint">{(activeDeveloperSpace?.kind ?? developerSpaceStatus?.kind) === 'machine' ? 'computer' : 'server'}</span>
              </a>
              <span class={['shrink-0', developerSpaceState.tone === 'ok' ? 'text-dark-text-faint' : developerSpaceState.tone === 'bad' ? 'text-[var(--oc-red)]' : 'text-[var(--oc-peach)]']}>{developerSpaceState.label}</span>
            </li>
            <li class="flex min-w-0 gap-[1ch] pl-[2ch]"><span class="text-dark-text-faint">project</span><span class="truncate font-mono text-dark-text-secondary">{developerProject || '/workspace'}</span></li>
            {#each attachedDeveloperSpaceList as s (s.id)}
              <li class="flex min-w-0 gap-[1ch]">
                <span class="text-dark-text-faint">+</span>
                <a href={`#/developer-spaces?space=${encodeURIComponent(s.id)}`} class="min-w-0 flex-1 truncate hover:text-dark-text">{s.name} <span class="text-dark-text-faint">{s.kind === 'machine' ? 'computer' : 'server'}</span></a>
              </li>
            {/each}
            {#each developerMCPServers as srv (srv.space + '/' + srv.name)}
              <li class="flex min-w-0 gap-[1ch] pl-[2ch]" title={srv.error || srv.tools.join(', ')}>
                <span class={srv.error ? 'text-[var(--oc-red)]' : srv.tools.length ? 'text-[var(--oc-green)]' : 'text-dark-text-faint'}>{srv.error ? '!' : '·'}</span>
                <span class="min-w-0 flex-1 truncate">{srv.name} <span class="text-dark-text-faint">mcp{srv.space_name ? ` · ${srv.space_name}` : ''}</span></span>
                <span class={['shrink-0 tabular-nums', srv.auth_status && srv.auth_status.state !== 'signed_in' ? 'text-[var(--oc-peach)]' : 'text-dark-text-faint']}>{srv.auth_status && srv.auth_status.state !== 'signed_in' ? 'sign in' : srv.error ? 'error' : srv.tools.length}</span>
              </li>
            {/each}
            <li class="flex gap-[1ch]">
              <span class="text-dark-text-faint">$</span>
              <span>commands: <span class={developerMode === 'all' ? 'text-[var(--oc-red)]' : 'text-dark-text-secondary'}>{developerMode === 'all' ? 'allow all' : developerMode}</span></span>
            </li>
          </ul>
        </section>
      {/if}

      {#if todos.length > 0}
        <section class="mb-6">
          <h2 class="mb-1.5 font-bold text-dark-text">Todo <span class="font-normal text-dark-text-muted tabular-nums">{todos.filter(t => t.status === 'completed').length}/{todos.length}</span></h2>
          <ul class="space-y-0.5">
            {#each todos as todo}
              <li class={['flex gap-[1ch]', todo.status === 'completed' || todo.status === 'cancelled' ? 'text-dark-text-faint line-through' : todo.status === 'in_progress' ? 'text-[var(--oc-peach)]' : 'text-dark-text-secondary']}>
                <span class="shrink-0">{todo.status === 'completed' ? '[✓]' : todo.status === 'in_progress' ? '[▪]' : todo.status === 'cancelled' ? '[×]' : '[ ]'}</span>
                <span class="min-w-0">{todo.content}{#if todo.priority === 'high' && todo.status !== 'completed' && todo.status !== 'cancelled'}<span class="text-[var(--oc-red)] no-underline"> !</span>{/if}</span>
              </li>
            {/each}
          </ul>
        </section>
      {/if}

      <section class="mb-6">
          <h2 class="mb-1.5 font-bold text-dark-text">Conversation</h2>
          <div class="flex flex-col items-start gap-0.5">
            {#if sharingAvailable && conversationId && shareBoundaries.length > 0}
              <button onclick={() => (showShareDialog = true)} aria-haspopup="dialog" class="oc-link focus-visible:outline-1 focus-visible:outline-accent">share snapshot</button>
            {/if}
            <button onclick={() => void exportChat('md')} disabled={!canExport} title="Download the whole chat as Markdown (/export json for JSON)" class="oc-link focus-visible:outline-1 focus-visible:outline-accent disabled:opacity-40">export markdown</button>
            <button
              onclick={requestClear}
              onblur={() => (confirmClear = false)}
              disabled={streaming || saving || (messages.length === 0 && !systemPrompt && pendingImages.length === 0)}
              aria-label={confirmClear ? 'Confirm clearing the transcript' : 'Clear transcript'}
              title="Clear transcript (deletes saved messages)"
              class={['focus-visible:outline-1 focus-visible:outline-accent disabled:opacity-40', confirmClear ? 'text-[var(--oc-red)]' : 'oc-link']}
            >{confirmClear ? (conversationId ? 'confirm: delete saved messages?' : 'confirm: clear?') : 'clear transcript'}</button>
          </div>
      </section>
    </aside>
    <button class="fixed inset-0 z-30 bg-black/50 xl:hidden" aria-label="Close session sidebar" onclick={() => (showSessionPanel = false)}></button>
  {/if}

  {#if palette}
    <CommandPalette title={paletteTitle} groups={paletteGroups} placeholder={palette === 'models' ? 'Search models' : 'Search'} onclose={closePalette} />
  {/if}
</div>

<!-- Approval for a local MCP server.
     Approval is per device and deliberately not part of the stored record:
     the same loopback URL is a different program on a laptop and a desktop,
     so a synced approval would authorize, here, something inspected there.
     The tools are listed first because a name and a URL are not enough to
     decide with — after this, the model calls them without asking again. -->
{#if localApprovalFor}
  <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
    <div class="w-full max-w-lg border border-dark-border bg-dark-surface">
      <div class="px-4 py-3 border-b border-dark-border">
        <h2 class="text-sm font-medium text-dark-text">Enable {localApprovalFor.name} on this device</h2>
        <p class="mt-0.5 text-dark-text-muted">
          Your browser will call <code class="font-mono">{localApprovalFor.url}</code> on this computer. The model chooses the arguments, and after this it runs these tools without asking again.
        </p>
      </div>
      <div class="p-4 space-y-3 max-h-80 overflow-y-auto">
        {#if localStatus[localApprovalFor.id]?.busy}
          <p class="text-xs text-dark-text-muted">Connecting…</p>
        {:else if localStatus[localApprovalFor.id]?.error}
          <p class="text-xs text-red-400">{localStatus[localApprovalFor.id].error}</p>
          {#if localStatus[localApprovalFor.id].hint}
            <p class="text-dark-text-muted">{localStatus[localApprovalFor.id].hint}</p>
          {/if}
          {#if localApprovalFor.auth}
            {@const target = localApprovalFor}
            <button
              onclick={() => signInLocalServer(target)}
              disabled={!!localSigningIn}
              class="px-3 py-1.5 text-xs border border-accent bg-accent text-dark-base disabled:opacity-50"
            >
              {localSigningIn === target.id ? 'Signing in…' : `Sign in to ${target.name}`}
            </button>
            <p class="text-dark-text-muted">A sign-in window opens; after you approve there, the tools are listed here.</p>
          {/if}
        {:else if localApprovalTools.length === 0}
          <p class="text-xs text-dark-text-muted">This server advertises no tools.</p>
        {:else}
          <p class="text-xs text-dark-text-secondary">{localApprovalTools.length} tool{localApprovalTools.length === 1 ? '' : 's'}:</p>
          <ul class="space-y-1.5">
            {#each localApprovalTools as tool}
              <li class="border border-dark-border-subtle px-2.5 py-1.5">
                <code class="font-mono text-dark-text">{tool.name}</code>
                {#if tool.description}
                  <p class="mt-0.5 text-dark-text-muted">{tool.description}</p>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      </div>
      <div class="px-4 py-3 border-t border-dark-border flex items-center gap-2">
        <button
          onclick={confirmLocalApproval}
          disabled={localApprovalTools.length === 0}
          class="px-3 py-1.5 text-xs border border-accent bg-accent text-dark-base disabled:opacity-50"
        >
          Enable on this device
        </button>
        <button
          onclick={() => { localApprovalFor = null; }}
          class="px-3 py-1.5 text-xs border border-dark-border-subtle text-dark-text-secondary"
        >
          Cancel
        </button>
        <button
          onclick={() => localApprovalFor && beginLocalApproval(localApprovalFor)}
          class="ml-auto px-3 py-1.5 text-xs border border-dark-border-subtle text-dark-text-muted"
        >
          Retry
        </button>
      </div>
    </div>
  </div>
{/if}

<!-- Approval for a browser extension.
     Per device for the same reason the local-MCP one is: the person installed
     this extension on this machine, and an approval carried to another one
     would authorize something they never inspected there. The tools are listed
     first because a name is not enough to decide with — after this, the model
     calls them without asking again, with arguments the reader never sees. -->
{#if extensionApprovalTarget}
  <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
    <div class="w-full max-w-lg border border-dark-border bg-dark-surface">
      <div class="px-4 py-3 border-b border-dark-border">
        <h2 class="text-sm font-medium text-dark-text">Enable {extensionApprovalTarget.name} on this device</h2>
        <p class="mt-0.5 text-dark-text-muted">
          This extension runs in your browser with the access you granted it when you installed it. The model chooses the arguments, and after this it calls these tools without asking again.
        </p>
      </div>
      <div class="p-4 space-y-3 max-h-80 overflow-y-auto">
        {#if extensionStatus[extensionApprovalTarget.id]?.busy}
          <p class="text-xs text-dark-text-muted">Asking the extension…</p>
        {:else if extensionStatus[extensionApprovalTarget.id]?.error}
          <p class="text-xs text-red-400">{extensionStatus[extensionApprovalTarget.id].error}</p>
        {:else if extensionApprovalTools.length === 0}
          <p class="text-xs text-dark-text-muted">
            {extensionApprovalTarget.notice || 'This extension offers no tools right now.'}
          </p>
        {:else}
          <p class="text-xs text-dark-text-secondary">{extensionApprovalTools.length} tool{extensionApprovalTools.length === 1 ? '' : 's'}:</p>
          <ul class="space-y-1.5">
            {#each extensionApprovalTools as tool}
              <li class="border border-dark-border-subtle px-2.5 py-1.5">
                <code class="font-mono text-dark-text">{tool.name}</code>
                {#if tool.description}
                  <p class="mt-0.5 text-dark-text-muted">{tool.description}</p>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      </div>
      <div class="px-4 py-3 border-t border-dark-border flex items-center gap-2">
        <button
          onclick={confirmExtensionApproval}
          disabled={extensionApprovalTools.length === 0}
          class="px-3 py-1.5 text-xs border border-accent bg-accent text-dark-base disabled:opacity-50"
        >
          Enable on this device
        </button>
        <button
          onclick={() => { extensionApprovalTarget = null; }}
          class="px-3 py-1.5 text-xs border border-dark-border-subtle text-dark-text-secondary"
        >
          Cancel
        </button>
        <button
          onclick={() => extensionApprovalTarget && beginExtensionApproval(extensionApprovalTarget)}
          class="ml-auto px-3 py-1.5 text-xs border border-dark-border-subtle text-dark-text-muted"
        >
          Retry
        </button>
      </div>
    </div>
  </div>
{/if}

<!-- Connected extension tool details. Unlike the approval dialog, this is
     informational: opening it never changes device approval. -->
{#if extensionInspectorTarget}
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="fixed inset-0 z-[60] flex items-center justify-center bg-black/50 p-4"
    onclick={(e) => { if (e.target === e.currentTarget) extensionInspectorTarget = null; }}
  >
    <div
      bind:this={extensionInspectorPanel}
      role="dialog"
      tabindex="-1"
      aria-modal="true"
      aria-labelledby="extension-tools-title"
      onkeydown={(e) => { if (e.key === 'Escape') extensionInspectorTarget = null; }}
      class="flex w-full max-w-lg max-h-[80vh] flex-col border border-dark-border bg-dark-surface"
    >
      <div class="flex items-start justify-between gap-3 px-4 py-3 border-b border-dark-border">
        <div class="min-w-0">
          <h2 id="extension-tools-title" class="text-sm font-medium text-dark-text">{extensionInspectorTarget.name} tools</h2>
          <p class="mt-0.5 text-dark-text-muted">Tools currently connected to this chat through the browser extension.</p>
        </div>
        <button
          onclick={() => (extensionInspectorTarget = null)}
          aria-label="Close extension tools"
          class="shrink-0 p-1 text-dark-text-muted hover:bg-dark-elevated hover:text-dark-text-secondary focus-visible:outline-2 focus-visible:outline-accent"
        ><X size={16} /></button>
      </div>
      <div class="flex-1 overflow-y-auto p-4">
        {#if extensionStatus[extensionInspectorTarget.id]?.busy}
          <div class="flex items-center gap-2 text-xs text-dark-text-muted"><Loader2 size={13} class="animate-spin" /> Asking the extension…</div>
        {:else if extensionStatus[extensionInspectorTarget.id]?.error}
          <div class="space-y-2">
            <p class="text-xs text-red-400">{extensionStatus[extensionInspectorTarget.id].error}</p>
            <button onclick={() => extensionInspectorTarget && inspectExtensionTools(extensionInspectorTarget)} class="px-2.5 py-1 text-xs border border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated">Retry</button>
          </div>
        {:else if extensionInspectorTools.length === 0}
          <p class="text-xs text-dark-text-muted">{extensionInspectorTarget.notice || 'This extension offers no tools right now.'}</p>
        {:else}
          <div class="mb-2 flex items-center justify-between gap-3">
            <p class="text-xs text-dark-text-secondary">{extensionInspectorTools.length} connected tool{extensionInspectorTools.length === 1 ? '' : 's'}</p>
            <button onclick={() => extensionInspectorTarget && inspectExtensionTools(extensionInspectorTarget)} class="px-2 py-0.5 border border-dark-border-subtle text-dark-text-muted hover:bg-dark-elevated">Refresh</button>
          </div>
          <ul class="divide-y divide-dark-border border border-dark-border-subtle">
            {#each extensionInspectorTools as tool}
              <li class="px-3 py-2.5">
                <code class="font-mono text-dark-text">{tool.name}</code>
                {#if tool.description}
                  <p class="mt-1 leading-relaxed text-dark-text-muted">{tool.description}</p>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      </div>
      <div class="shrink-0 flex justify-end px-4 py-3 border-t border-dark-border">
        <button onclick={() => (extensionInspectorTarget = null)} class="px-3 py-1.5 text-xs bg-accent text-dark-base hover:bg-accent-hover focus-visible:outline-2 focus-visible:outline-accent">Done</button>
      </div>
    </div>
  </div>
{/if}


<!-- Markdown typography is provided globally via `.markdown-body` rules in
     src/style/global.css. No component-local overrides needed. -->
