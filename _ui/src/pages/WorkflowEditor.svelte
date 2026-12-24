<script lang="ts">
  import { tick, untrack, onDestroy, onMount } from 'svelte';
  import { push } from 'svelte-spa-router';
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import { type WorkflowGraph, listWorkflows, getWorkflow, updateWorkflow, runWorkflowStream, listWorkflowVersions, getWorkflowVersion, setActiveVersion, type Workflow, type WorkflowVersion, type WorkflowNode, type WorkflowEdge, type WorkflowRunRecord, type WorkflowSettings } from '@/lib/api/workflows';
  import { workflowRun, clearRunState, handleStreamEvent, getNodeStatuses } from '@/lib/store/workflow-run.svelte';
  import { cloneWorkflowNodeData, createDefaultWorkflowNodeData, getWorkflowNodeDimensions, getWorkflowNodeDefinition, isWorkflowNodeType, validateWorkflowNodeDefinitions, type WorkflowNodeType } from '@/lib/workflow/node-definitions';
  import { listProviders, type ProviderRecord } from '@/lib/api/providers';
  import { listSkills, type Skill } from '@/lib/api/skills';
  import { listNodeConfigs, type NodeConfig } from '@/lib/api/node-configs';
  import { Canvas, Controls, Minimap, GroupNode, type FlowNode, type FlowEdge, type FlowState, type NodeTypes } from 'kaykay';
  import { ArrowLeft, Save, Play, Plus, X, Bot, History, Check, Clock, Undo2, Redo2, Settings2, Upload } from 'lucide-svelte';
  import ChatPanel from '@/lib/components/workflow/ChatPanel.svelte';
  import NodePalette from '@/lib/components/workflow/NodePalette.svelte';
  import NodeDetailsModal from '@/lib/components/workflow/NodeDetailsModal.svelte';
  import NodeInputPanel, { type UpstreamSource } from '@/lib/components/workflow/NodeInputPanel.svelte';
  import NodeOutputPanel from '@/lib/components/workflow/NodeOutputPanel.svelte';
  import NodeExecutionSettings from '@/lib/components/workflow/NodeExecutionSettings.svelte';
  import DataOperationNode from '@/lib/components/workflow/DataOperationNode.svelte';
  import DataOperationProps from '@/lib/components/workflow/DataOperationProps.svelte';
  import WaitNode from '@/lib/components/workflow/WaitNode.svelte';
  import WaitProps from '@/lib/components/workflow/WaitProps.svelte';
  import GateNode from '@/lib/components/workflow/GateNode.svelte';
  import GateProps from '@/lib/components/workflow/GateProps.svelte';
  import SavedWorkflowRuns from '@/lib/components/workflow/SavedWorkflowRuns.svelte';
  import { switchOutputPorts } from '@/lib/workflow/data-operations';
  import { canvasInputHandle, canvasOutputHandle, storedInputHandle } from '@/lib/workflow/ports';
  import { findNodePlacement } from '@/lib/workflow/node-placement';
  import { findSnapTarget, describeConnectionRejection } from '@/lib/workflow/connection-snap';
  import { setWorkflowNodeActions } from '@/lib/workflow/node-actions';
  import { loadCollapsedNodes, saveCollapsedNodes } from '@/lib/workflow/collapsed-nodes';
  import EdgeRunLabels from '@/lib/components/workflow/EdgeRunLabels.svelte';
  import { buildTestRunOptions, pinNodeOutput, type PinnedNode } from '@/lib/workflow/test-runs';
  import { guardLeaving } from '@/lib/helper/leave-guard';
  import { recordedNodeStates, rerunInputs } from '@/lib/workflow/recorded-run';
  import WorkflowSettingsDialog from '@/lib/components/workflow/WorkflowSettingsDialog.svelte';
  import CollectNode from '@/lib/components/workflow/CollectNode.svelte';
  import CollectProps from '@/lib/components/workflow/CollectProps.svelte';
  import '@/style/workflow.css';

  import InputNode from '@/lib/components/workflow/InputNode.svelte';
  import OutputNode from '@/lib/components/workflow/OutputNode.svelte';
  import LLMCallNode from '@/lib/components/workflow/LLMCallNode.svelte';
  import AgentCallNode from '@/lib/components/workflow/AgentCallNode.svelte';
  import TemplateNode from '@/lib/components/workflow/TemplateNode.svelte';
  import HttpTriggerNode from '@/lib/components/workflow/HttpTriggerNode.svelte';
  import CronTriggerNode from '@/lib/components/workflow/CronTriggerNode.svelte';
  import HttpRequestNode from '@/lib/components/workflow/HttpRequestNode.svelte';
  import ConditionalNode from '@/lib/components/workflow/ConditionalNode.svelte';
  import LoopNode from '@/lib/components/workflow/LoopNode.svelte';
  import ScriptNode from '@/lib/components/workflow/ScriptNode.svelte';
  import ExecNode from '@/lib/components/workflow/ExecNode.svelte';
  import SkillConfigNode from '@/lib/components/workflow/SkillConfigNode.svelte';
  import AgentConfigNode from '@/lib/components/workflow/AgentConfigNode.svelte';
  import MCPConfigNode from '@/lib/components/workflow/MCPConfigNode.svelte';
  import ChannelPostNode from '@/lib/components/workflow/ChannelPostNode.svelte';
  import ChannelPostProps from '@/lib/components/workflow/ChannelPostProps.svelte';
  import EmailNode from '@/lib/components/workflow/EmailNode.svelte';
  import LogNode from '@/lib/components/workflow/LogNode.svelte';
  import WorkflowCallNode from '@/lib/components/workflow/WorkflowCallNode.svelte';
  import MarkdownStickyNote from '@/lib/components/workflow/MarkdownStickyNote.svelte';
  import AudioGenerateNode from '@/lib/components/workflow/AudioGenerateNode.svelte';
  import AudioTranscribeNode from '@/lib/components/workflow/AudioTranscribeNode.svelte';
  import EmbeddingNode from '@/lib/components/workflow/EmbeddingNode.svelte';
  import DecisionNode from '@/lib/components/workflow/DecisionNode.svelte';

  // ─── Property Panel Components ───
  import InputProps from '@/lib/components/workflow/InputProps.svelte';
  import OutputProps from '@/lib/components/workflow/OutputProps.svelte';
  import LLMCallProps from '@/lib/components/workflow/LLMCallProps.svelte';
  import AgentCallProps from '@/lib/components/workflow/AgentCallProps.svelte';
  import TemplateProps from '@/lib/components/workflow/TemplateProps.svelte';
  import HttpTriggerProps from '@/lib/components/workflow/HttpTriggerProps.svelte';
  import CronTriggerProps from '@/lib/components/workflow/CronTriggerProps.svelte';
  import HttpRequestProps from '@/lib/components/workflow/HttpRequestProps.svelte';
  import ConditionalProps from '@/lib/components/workflow/ConditionalProps.svelte';
  import LoopProps from '@/lib/components/workflow/LoopProps.svelte';
  import ScriptProps from '@/lib/components/workflow/ScriptProps.svelte';
  import ExecProps from '@/lib/components/workflow/ExecProps.svelte';
  import SkillConfigProps from '@/lib/components/workflow/SkillConfigProps.svelte';
  import AgentConfigProps from '@/lib/components/workflow/AgentConfigProps.svelte';
  import MCPConfigProps from '@/lib/components/workflow/MCPConfigProps.svelte';
  import EmailProps from '@/lib/components/workflow/EmailProps.svelte';
  import LogProps from '@/lib/components/workflow/LogProps.svelte';
  import WorkflowCallProps from '@/lib/components/workflow/WorkflowCallProps.svelte';
  import GroupProps from '@/lib/components/workflow/GroupProps.svelte';
  import StickyNoteProps from '@/lib/components/workflow/StickyNoteProps.svelte';
  import AudioGenerateProps from '@/lib/components/workflow/AudioGenerateProps.svelte';
  import AudioTranscribeProps from '@/lib/components/workflow/AudioTranscribeProps.svelte';
  import EmbeddingProps from '@/lib/components/workflow/EmbeddingProps.svelte';
  import DecisionProps from '@/lib/components/workflow/DecisionProps.svelte';

  // ─── Props Component Map ───
  const propsComponents: Record<string, any> = {
    wait: WaitProps,
    gate: GateProps,
    edit_fields: DataOperationProps,
    filter: DataOperationProps,
    switch: DataOperationProps,
    merge: DataOperationProps,
    aggregate: DataOperationProps,
    input: InputProps,
    output: OutputProps,
    llm_call: LLMCallProps,
    agent_call: AgentCallProps,
    template: TemplateProps,
    http_trigger: HttpTriggerProps,
    cron_trigger: CronTriggerProps,
    http_request: HttpRequestProps,
    conditional: ConditionalProps,
    loop: LoopProps,
    collect: CollectProps,
    script: ScriptProps,
    exec: ExecProps,
    skill_config: SkillConfigProps,
    agent_config: AgentConfigProps,
    mcp_config: MCPConfigProps,
    email: EmailProps,
    channel_post: ChannelPostProps,
    log: LogProps,
    workflow_call: WorkflowCallProps,
    group: GroupProps,
    sticky_note: StickyNoteProps,
    audio_generate: AudioGenerateProps,
    audio_transcribe: AudioTranscribeProps,
    embedding: EmbeddingProps,
    decision: DecisionProps,
  } satisfies Record<WorkflowNodeType, any>;

  // ─── Props ───
  let { params = { id: '' } }: { params?: { id: string } } = $props();

  storeNavbar.title = 'Workflow Editor';

  // ─── Node Types ───
  const nodeTypes: NodeTypes = {
    wait: WaitNode,
    gate: GateNode,
    edit_fields: DataOperationNode,
    filter: DataOperationNode,
    switch: DataOperationNode,
    merge: DataOperationNode,
    aggregate: DataOperationNode,
    input: InputNode,
    output: OutputNode,
    llm_call: LLMCallNode,
    agent_call: AgentCallNode,
    template: TemplateNode,
    http_trigger: HttpTriggerNode,
    cron_trigger: CronTriggerNode,
    http_request: HttpRequestNode,
    conditional: ConditionalNode,
    loop: LoopNode,
    collect: CollectNode,
    script: ScriptNode,
    exec: ExecNode,
    skill_config: SkillConfigNode,
    agent_config: AgentConfigNode,
    mcp_config: MCPConfigNode,
    email: EmailNode,
    channel_post: ChannelPostNode,
    log: LogNode,
    workflow_call: WorkflowCallNode,
    group: GroupNode,
    sticky_note: MarkdownStickyNote,
    audio_generate: AudioGenerateNode,
    audio_transcribe: AudioTranscribeNode,
    embedding: EmbeddingNode,
    decision: DecisionNode,
  } satisfies Record<WorkflowNodeType, NodeTypes[string]>;

  const definitionErrors = validateWorkflowNodeDefinitions(Object.keys(nodeTypes), Object.keys(propsComponents));
  if (definitionErrors.length > 0) throw new Error(definitionErrors.join('\n'));

  // ─── State ───
  let workflow = $state<Workflow | null>(null);
  let loading = $state(true);
  let saving = $state(false);
  let running = $state(false);
  let providers = $state<ProviderRecord[]>([]);
  let allWorkflows = $state<Workflow[]>([]);
  let skills = $state<Skill[]>([]);
  let nodeConfigs = $state<NodeConfig[]>([]);
  let runResult = $state<any>(null);
  let runError = $state<string | null>(null);

  // Property editor
  let selectedNodeId = $state<string | null>(null);
  let selectedNodeData = $state<Record<string, any>>({});
  let selectedNodeType = $state<string>('');
  let selectedNodeOriginalData = $state<Record<string, any>>({});
  let inspectorTab = $state<'parameters' | 'settings'>('parameters');

  // Run inputs
  let showRunPanel = $state(false);
  let showSavedRuns = $state(false);
  let savedRunsRefresh = $state(0);
  let runsTab = $state<'history' | 'saved'>('history');
  let showChatPanel = $state(false);
  let runInputsJson = $state('');
  let runInputMode = $state<'text' | 'json'>('text');
  let runTargetNodeId = $state<string | null>(null);
  let pinnedNodes = $state<Record<string, PinnedNode>>({});
  let usePinnedData = $state(true);
  let runEntryNodeId = $state<string>(''); // '' means all input nodes
  let runFormValues = $state<Record<string, any>>({});
  let runUseForm = $state(false);

  interface InputFieldDef {
    name: string;
    type: 'string' | 'number' | 'boolean' | 'select' | 'textarea';
    description?: string;
    default?: any;
    options?: string[];
  }

  // Collect input nodes from the canvas for the entry-node selector.
  function getInputNodes(): { id: string; label: string; fields?: InputFieldDef[] }[] {
    if (!canvasRef) return [];
    const flow = canvasRef.getFlow();
    return flow.nodes
      .filter((n: any) => n.type === 'input')
      .map((n: any) => ({
        id: n.id,
        label: n.data?.label || 'Input',
        fields: Array.isArray(n.data?.fields) ? n.data.fields : undefined,
      }));
  }

  function syncEditorFormFromEntry() {
    const nodes = getInputNodes();
    const node = nodes.find(n => n.id === runEntryNodeId);
    if (node?.fields && node.fields.length > 0) {
      runUseForm = true;
      const values: Record<string, any> = {};
      for (const f of node.fields) {
        values[f.name] = f.default ?? (f.type === 'number' ? 0 : f.type === 'boolean' ? false : '');
      }
      runFormValues = values;
    } else {
      runUseForm = false;
    }
  }

  // Versioning
  let versions = $state<WorkflowVersion[]>([]);
  let showVersionPanel = $state(false);
  let viewingVersion = $state<number | null>(null); // non-null when viewing a historical version
  let runVersion = $state<number | undefined>(undefined); // version override for run panel
  let loadingVersions = $state(false);
  let settingActive = $state(false);

  // Canvas ref
  let canvasRef: { getFlow: () => FlowState; clientToCanvas: (x: number, y: number) => { x: number; y: number } | null; getContainer: () => HTMLDivElement | null } | undefined = $state();
  let showPalette = $state(false);
  let pendingConnection = $state<{ nodeId: string; handleId: string } | null>(null);
  let flow = $derived(canvasRef?.getFlow());
  let outputHandles = $derived(selectedNodeId && flow ? Object.entries(flow.handle_registry)
    .filter(([key, handle]) => key === `${selectedNodeId}:${handle.id}` && handle.type === 'output')
    .map(([, handle]) => handle) : []);
  let inputHandles = $derived(selectedNodeId && flow ? Object.entries(flow.handle_registry)
    .filter(([key, handle]) => key === `${selectedNodeId}:${handle.id}` && handle.type === 'input')
    .map(([, handle]) => ({ ...handle, id: storedInputHandle(selectedNodeType, handle.id) })) : []);
  // Steps feeding the open node, for the details view's input column.
  let upstreamSources = $derived.by((): UpstreamSource[] => {
    if (!selectedNodeId || !flow) return [];
    const seen = new Set<string>();
    const sources: UpstreamSource[] = [];
    for (const edge of flow.edges) {
      const key = `${edge.source}:${edge.source_handle}`;
      if (edge.target !== selectedNodeId || seen.has(key)) continue;
      seen.add(key);
      sources.push({
        id: edge.source,
        handle: edge.source_handle,
        label: String(flow.getNode(edge.source)?.data.label || edge.source),
        state: workflowRun.nodeRunStates[edge.source],
      });
    }
    return sources;
  });

  // Collapsed steps are a per-browser viewing preference (see collapsed-nodes.ts).
  let collapsedNodes = $state(new Set<string>());
  $effect(() => {
    const workflowId = params.id;
    untrack(() => { collapsedNodes = loadCollapsedNodes(workflowId); });
  });
  setWorkflowNodeActions({
    isCollapsed: nodeId => collapsedNodes.has(nodeId),
    toggleCollapsed: nodeId => {
      const next = new Set(collapsedNodes);
      if (!next.delete(nodeId)) next.add(nodeId);
      collapsedNodes = next;
      saveCollapsedNodes(params.id, next);
    },
  });

  $effect(() => {
    const currentFlow = flow;
    const locked = viewingVersion != null;
    if (currentFlow) untrack(() => currentFlow.setLocked(locked));
  });

  // Stream run state
  let streamAbort: AbortController | null = $state(null);
  let runGeneration = 0;
  let nodeStatuses = $derived(getNodeStatuses());
  clearRunState();
  onDestroy(() => { runGeneration++; streamAbort?.abort(); });

  // ─── Helpers ───

  function toFlowNodes(nodes: WorkflowNode[]): FlowNode[] {
    return nodes.map((n) => ({
      id: n.id,
      type: n.type,
      position: { x: n.position.x, y: n.position.y },
      data: { ...(n.data || {}), ...(n.node_number != null && { node_number: n.node_number }) },
      ...(n.width != null && { width: n.width }),
      ...(n.height != null && { height: n.height }),
      ...(n.parent_id && { parent_id: n.parent_id }),
      ...(n.z_index != null && { z_index: n.z_index }),
    }));
  }

  function toFlowEdges(edges: WorkflowEdge[], nodes = workflow?.graph.nodes ?? []): FlowEdge[] {
    return edges.map((e) => ({
      id: e.id,
      source: e.source,
      target: e.target,
      source_handle: canvasOutputHandle(nodes.find(node => node.id === e.source)?.type ?? '', e.source_handle),
      target_handle: canvasInputHandle(nodes.find(node => node.id === e.target)?.type ?? '', e.target_handle),
    }));
  }

  function flowToGraph(flow: FlowState): WorkflowGraph {
    const json = flow.toJSON();
    const nodes: WorkflowNode[] = json.nodes.map((n: FlowNode) => {
      const { node_number, ...data } = (n.data || {}) as Record<string, any>;
      return {
        id: n.id,
        type: n.type,
        position: { x: n.position.x, y: n.position.y },
        data,
        ...(n.width != null && { width: n.width }),
        ...(n.height != null && { height: n.height }),
        ...(n.parent_id && { parent_id: n.parent_id }),
        ...(n.z_index != null && { z_index: n.z_index }),
        ...(node_number != null && { node_number }),
      };
    });
    const edges: WorkflowEdge[] = json.edges.map((e: FlowEdge) => ({
      id: e.id,
      source: e.source,
      target: e.target,
      source_handle: e.source_handle,
      target_handle: storedInputHandle(flow.getNode(e.target)?.type ?? '', e.target_handle),
    }));
    return { nodes, edges, ...(settings && Object.keys(settings).length > 0 && { settings: { ...settings } }) };
  }

  // ─── Unsaved changes ───

  let settings = $state<WorkflowSettings>({});
  let showSettings = $state(false);
  let conflict = $state(false);
  // Compared against what the canvas produced right after loading or saving,
  // because Kaykay fills in values the stored graph does not carry.
  let savedSnapshot = $state('');
  let shownRun = $state<WorkflowRunRecord | null>(null);

  function editorSnapshot(): string {
    if (!canvasRef || !workflow) return '';
    return stableStringify({ name: workflow.name, description: workflow.description, graph: flowToGraph(canvasRef.getFlow()) });
  }
  let currentSnapshot = $derived(viewingVersion == null && flow ? editorSnapshot() : savedSnapshot);
  let dirty = $derived(savedSnapshot !== '' && (currentSnapshot !== savedSnapshot || (viewingVersion == null && hasNodeEdits())));
  let unpublished = $derived(workflow?.latest_version != null && workflow.active_version != null && workflow.latest_version !== workflow.active_version);

  $effect(() => {
    if (flow && workflow && !loading && savedSnapshot === '') {
      // After Kaykay's first layout frame, which measures the steps.
      requestAnimationFrame(() => requestAnimationFrame(() => { if (savedSnapshot === '') savedSnapshot = editorSnapshot(); }));
    }
  });

  onMount(() => guardLeaving(() => dirty && 'This workflow has unsaved changes. Leave without saving?'));

  function stableStringify(value: any): string {
    if (value === null || typeof value !== 'object') return JSON.stringify(value);
    if (Array.isArray(value)) return `[${value.map((item) => stableStringify(item)).join(',')}]`;
    const keys = Object.keys(value).sort();
    return `{${keys.map((key) => `${JSON.stringify(key)}:${stableStringify(value[key])}`).join(',')}}`;
  }

  function hasNodeEdits(): boolean {
    if (!selectedNodeId) return false;
    return stableStringify(selectedNodeData) !== stableStringify(selectedNodeOriginalData);
  }

  // ─── Load ───

  async function loadWorkflow() {
    loading = true;
    try {
      workflow = await getWorkflow(params.id);
      storeNavbar.title = `Workflow: ${workflow.name}`;
      settings = { ...workflow.graph.settings };
      savedSnapshot = '';
      conflict = false;
      // Initialize nodeCounter from the max existing node_number so new nodes
      // get the next sequential number without collisions.
      const maxNum = workflow.graph.nodes.reduce(
        (max, n) => Math.max(max, n.node_number ?? 0),
        0,
      );
      nodeCounter = maxNum;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to load workflow', 'alert');
      push('/workflows');
    } finally {
      loading = false;
    }
  }

  async function loadProviders() {
    try {
      const res = await listProviders();
      providers = res.data || [];
    } catch {
      // Non-critical
    }
  }

  async function loadAllWorkflows() {
    try {
      const res = await listWorkflows();
      allWorkflows = res.data || [];
    } catch {
      // Non-critical
    }
  }

  async function loadSkills() {
    try {
      const res = await listSkills();
      skills = res.data || [];
    } catch {
      // Non-critical
    }
  }

  async function loadNodeConfigs() {
    try {
      const res = await listNodeConfigs({ type: 'email' });
      nodeConfigs = res.data || [];
    } catch {
      // Non-critical
    }
  }

  // ─── Versions ───

  async function loadVersions() {
    if (!workflow) return;
    loadingVersions = true;
    try {
      versions = await listWorkflowVersions(workflow.id);
    } catch {
      versions = [];
    } finally {
      loadingVersions = false;
    }
  }

  async function loadVersionToCanvas(version: number) {
    if (!workflow || !canvasRef) return;
    if (dirty && !confirm('This workflow has unsaved changes. Open the other version and lose them?')) return;
    try {
      const v = await getWorkflowVersion(workflow.id, version);
      const flow = canvasRef.getFlow();
      // Load atomically: addEdge requires mounted handles and can otherwise
      // silently drop edges while switching graphs.
      flow.fromJSON({ nodes: toFlowNodes(v.graph.nodes), edges: toFlowEdges(v.graph.edges, v.graph.nodes) });
      closePropertyEditor();
      showPalette = false;
      showChatPanel = false;
      pendingConnection = null;
      clearRunState();
      pinnedNodes = {};
      runTargetNodeId = null;
      viewingVersion = version;
      settings = { ...v.graph.settings };
      shownRun = null;
      addToast(`Loaded version ${version}`, 'info');
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to load version', 'alert');
    }
  }

  function loadCurrentToCanvas() {
    if (!workflow || !canvasRef) return;
    const flow = canvasRef.getFlow();
    flow.fromJSON({ nodes: toFlowNodes(workflow.graph.nodes), edges: toFlowEdges(workflow.graph.edges) });
    closePropertyEditor();
    viewingVersion = null;
    settings = { ...workflow.graph.settings };
    shownRun = null;
    // Reloading the canvas is not an edit.
    savedSnapshot = '';
    clearRunState();
    pinnedNodes = {};
    runTargetNodeId = null;
    addToast('Loaded latest version', 'info');
  }

  async function handleSetActiveVersion(version: number) {
    if (!workflow) return;
    settingActive = true;
    try {
      await setActiveVersion(workflow.id, version);
      workflow.active_version = version;
      // Activating changes updated_at, which the next save is checked against.
      workflow.updated_at = (await getWorkflow(workflow.id)).updated_at;
      await loadVersions();
      addToast(`Version ${version} is now live`, 'info');
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to set active version', 'alert');
    } finally {
      settingActive = false;
    }
  }

  // ─── Save ───

  /** Stores the canvas. Edits made while the request runs stay unsaved. */
  async function saveCurrent(force = false) {
    if (!workflow || !canvasRef) return;
    const graph = flowToGraph(canvasRef.getFlow());
    const { name, description } = workflow;
    const snapshot = stableStringify({ name, description, graph });
    try {
      const saved = await updateWorkflow(workflow.id, { name, description, graph, ...(!force && { expected_updated_at: workflow.updated_at }) });
      // Only the record moves on; replacing the graph would reload the canvas.
      workflow.updated_at = saved.updated_at;
      workflow.active_version = saved.active_version;
      workflow.latest_version = saved.latest_version ?? workflow.latest_version;
      workflow.graph = saved.graph;
      savedSnapshot = snapshot;
      conflict = false;
    } catch (e: any) {
      if (e?.response?.status === 409 && /after you opened it/.test(e.response.data?.message ?? '')) conflict = true;
      throw e;
    }
  }

  async function handleSave(force = false): Promise<boolean> {
    if (!workflow || !canvasRef || viewingVersion != null || saving) return false;
    saving = true;
    try {
      if (hasNodeEdits() && !applyNodeData()) return false;
      await saveCurrent(force);
      addToast(unpublished ? `Saved as v${workflow.latest_version}. Triggers still run v${workflow.active_version} until you publish.` : 'Workflow saved', 'info');
      // Reload version list in background
      loadVersions();
      return true;
    } catch (e: any) {
      if (!conflict) addToast(e?.response?.data?.message || 'Failed to save workflow', 'alert');
      return false;
    } finally {
      saving = false;
    }
  }

  async function publish() {
    if (!workflow || settingActive) return;
    if (dirty && !(await handleSave())) return;
    if (workflow.latest_version != null) await handleSetActiveVersion(workflow.latest_version);
  }

  function reloadWorkflow() {
    if (!confirm('Load the saved workflow and lose your changes?')) return;
    closePropertyEditor();
    loadWorkflow().then(() => loadVersions());
  }

  // ─── Run ───

  async function handleRun() {
    if (!workflow || running) return;
    const generation = ++runGeneration;
    running = true;
    runResult = null;
    runError = null;
    clearRunState();
    shownRun = null;

    try {
      const target = runTargetNodeId;
      const test = buildTestRunOptions(target, pinnedNodes, usePinnedData);
      // Save first
      if (canvasRef && viewingVersion == null) {
        if (hasNodeEdits() && !applyNodeData()) throw new Error('Node changes could not be applied. Check the failure output connections.');
        if (dirty) { await saveCurrent(); loadVersions(); }
      }
      if (generation !== runGeneration) return;
      const inputs = runUseForm
        ? { ...runFormValues }
        : runInputMode === 'json'
          ? JSON.parse(runInputsJson || '{}')
          : { text: runInputsJson };
      const entryNodeIds = runEntryNodeId ? [runEntryNodeId] : undefined;

      // Use streaming run for real-time per-node updates.
      if (streamAbort) {
        streamAbort.abort();
      }
      streamAbort = runWorkflowStream(
        workflow.id,
        inputs,
        (event) => {
          if (generation !== runGeneration) return;
          if (event.event_type === 'durable_started') {
            runsTab = 'saved';
            showSavedRuns = true;
            showRunPanel = false;
            savedRunsRefresh++;
            addToast('Workflow queued. Follow its progress under Runs → Durable.', 'info');
            return;
          }
          handleStreamEvent(event);
          // Also update the local runResult/runError for the panel display.
          if (event.event_type === 'done') {
            runResult = event.outputs ?? event.data ?? null;
          } else if (event.event_type === 'error' && !event.node_id) {
            runError = event.error || 'Execution failed';
          }
        },
        () => {
          if (generation !== runGeneration) return;
          running = false;
          streamAbort = null;
        },
        runVersion ?? viewingVersion ?? undefined,
        entryNodeIds,
        test,
      );
    } catch (e: any) {
      if (generation !== runGeneration) return;
      if (e instanceof SyntaxError) {
        runError = 'Invalid JSON in inputs';
      } else {
        runError = e?.response?.data?.message || e?.message || 'Execution failed';
      }
      running = false;
    }
  }

  function stopRun() {
    runGeneration++;
    streamAbort?.abort();
    streamAbort = null;
    running = false;
    runError = 'Run stopped';
    workflowRun.status = 'error';
    workflowRun.error = runError;
    for (const state of Object.values(workflowRun.nodeRunStates)) {
      if (state.status === 'running') {
        state.status = 'error';
        state.error = 'Run stopped';
        state.retry_delay_ms = undefined;
      }
    }
  }

  // Runs the open node and the upstream steps it needs, straight from the
  // details view, so its output column fills in while the dialog stays open.
  function executeSelectedStep() {
    if (!selectedNodeId || running) return;
    runTargetNodeId = selectedNodeId;
    runVersion = viewingVersion ?? undefined;
    handleRun();
  }

  function pinSelectedOutput() {
    if (!selectedNodeId || running) return;
    try {
      if (Object.keys(pinnedNodes).length >= 32 && !pinnedNodes[selectedNodeId]) throw new Error('A test run supports up to 32 pins. Unpin another step first.');
      pinnedNodes = { ...pinnedNodes, [selectedNodeId]: pinNodeOutput(workflowRun.nodeRunStates[selectedNodeId]) };
      addToast('Output pinned for test runs in this editor session', 'info');
    } catch (error: any) { addToast(error.message || 'Cannot pin this output', 'alert'); }
  }

  function unpinNode(id: string) {
    const next = { ...pinnedNodes };
    delete next[id];
    pinnedNodes = next;
  }

  function showRecordedRun(run: WorkflowRunRecord) {
    if (running) return;
    clearRunState();
    Object.assign(workflowRun.nodeRunStates, recordedNodeStates(run));
    shownRun = run;
  }

  function rerun(run: WorkflowRunRecord) {
    if (running) return;
    runTargetNodeId = null;
    runEntryNodeId = run.entry_node_ids.length === 1 && getInputNodes().some(n => n.id === run.entry_node_ids[0]) ? run.entry_node_ids[0] : '';
    runUseForm = false;
    runInputMode = 'json';
    runInputsJson = JSON.stringify(rerunInputs(run), null, 2);
    if (runInputsJson.includes('"***"')) addToast('Secrets are not kept in run history. Replace the *** values before running.', 'warn');
    runVersion = run.version != null && versions.some(v => v.version === run.version) ? run.version : undefined;
    showSavedRuns = false;
    showRunPanel = true;
  }

  function stepLabel(nodeId: string): string {
    return String(flow?.getNode(nodeId)?.data.label || nodeId);
  }

  // ─── Add Node ───

  let nodeCounter = $state(0);

  async function addNode(type: string, position?: { x: number; y: number }) {
    if (!canvasRef || viewingVersion != null || !isWorkflowNodeType(type)) return;
    const flow = canvasRef.getFlow();
    do { nodeCounter++; } while (flow.getNode(`${type}_${nodeCounter}`));
    const defaultData: Record<string, any> = {
      ...createDefaultWorkflowNodeData(type),
      node_number: nodeCounter,
    };
    const source = pendingConnection ? flow.getNode(pendingConnection.nodeId) : undefined;
    const sourcePosition = source ? flow.getAbsolutePosition(source.id) : undefined;
    const center = flow.screenToCanvas({ x: flow.canvas_width / 2, y: flow.canvas_height / 2 });
    const preferred = source && sourcePosition
      ? { x: sourcePosition.x + source.computed_width + 100, y: sourcePosition.y }
      : { x: center.x - 144, y: center.y - 70 };
    const pos = position ?? findNodePlacement(preferred, getWorkflowNodeDimensions(type) ?? { width: 288, height: 160 },
      flow.nodes.filter(node => node.type !== 'group').map(node => ({
        ...flow.getAbsolutePosition(node.id), width: node.computed_width || 288, height: node.computed_height || 160,
      })));
    const nodeOpts: Record<string, any> = {
      id: `${type}_${nodeCounter}`,
      type,
      position: pos,
      data: defaultData,
    };
    const dimensions = getWorkflowNodeDimensions(type);
    if (dimensions) {
      nodeOpts.width = dimensions.width;
      nodeOpts.height = dimensions.height;
    }
    flow.addNode(nodeOpts as FlowNode);
    const connection = pendingConnection;
    pendingConnection = null;
    showPalette = false;
    await tick();
    // Kaykay registers handles in its first layout frame, after Svelte mounts.
    await new Promise<void>(resolve => requestAnimationFrame(() => resolve()));
    if (flow.locked || !flow.getNode(nodeOpts.id)) return;
    if (connection && source) {
      const targets = [...(flow.getNode(nodeOpts.id)?.handles.values() ?? [])].filter(handle =>
        handle.type === 'input' && flow.canConnect(source.id, connection.handleId, nodeOpts.id, handle.id));
      if (targets.length === 1) {
        flow.addEdge({ id: `edge_${nodeOpts.id}_${Date.now()}`, source: source.id, source_handle: connection.handleId, target: nodeOpts.id, target_handle: targets[0].id });
      } else {
        addToast(targets.length ? 'Step added. Connect the input you want to use.' : 'Step added. No compatible input for this output.', 'info');
      }
    }
    // Select without opening the details view; the canvas hint tells the
    // reader how to open it when they want to configure the step.
    flow.selectNode(nodeOpts.id);
    if (!position) {
      await tick();
      const rect = canvasRef?.getContainer()?.getBoundingClientRect();
      if (rect) flow.setViewport({
        x: rect.width / 2 - (pos.x + 144) * flow.viewport.zoom,
        y: rect.height / 2 - (pos.y + 70) * flow.viewport.zoom,
        zoom: flow.viewport.zoom,
      });
    }
  }

  // ─── Drag & Drop ───

  let draggingOver = $state(false);

  function handleDragStart(e: DragEvent, type: string) {
    if (!e.dataTransfer || viewingVersion != null) return;
    e.dataTransfer.setData('application/at-node-type', type);
    e.dataTransfer.effectAllowed = 'copy';
  }

  function handleDragOver(e: DragEvent) {
    if (!e.dataTransfer?.types.includes('application/at-node-type')) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'copy';
    draggingOver = true;
  }

  function handleDragLeave() {
    draggingOver = false;
  }

  function handleDrop(e: DragEvent) {
    draggingOver = false;
    if (!e.dataTransfer || !canvasRef) return;
    const type = e.dataTransfer.getData('application/at-node-type');
    if (!type) return;
    e.preventDefault();

    const canvasPos = canvasRef.clientToCanvas(e.clientX, e.clientY);
    if (canvasPos) addNode(type, canvasPos);
  }

  // ─── Palette Collapse ───

  function openPalette() {
    pendingConnection = null;
    showPalette = true;
  }

  // ─── Property Editor ───

  const noPropertyPanelTypes = new Set(['group', 'sticky_note']);

  function selectNodeForEditor(nodeId: string) {
    if (!canvasRef) return;
    const flow = canvasRef.getFlow();
    const node = flow.getNode(nodeId);
    if (node) {
      if (noPropertyPanelTypes.has(node.type)) {
        selectedNodeId = null;
        selectedNodeData = {};
        selectedNodeType = '';
        selectedNodeOriginalData = {};
        return;
      }
      selectedNodeId = nodeId;
      inspectorTab = 'parameters';
      selectedNodeType = node.type;
      const defaults = createDefaultWorkflowNodeData(node.type);
      const hydratedData = { ...defaults, ...node.data };
      selectedNodeData = cloneWorkflowNodeData(hydratedData);
      selectedNodeOriginalData = cloneWorkflowNodeData(hydratedData);
    }
  }

  // A dragged wire released near (not exactly on) an input still connects;
  // see connection-snap.ts. Runs in the capture phase, before Kaykay's canvas
  // handler cancels the draft. Releases on a handle are left to Kaykay.
  const CONNECTION_SNAP_RADIUS = 28;
  function onCanvasMouseUpCapture(event: MouseEvent) {
    if (!flow?.draft_connection || flow.draft_connection.reconnect_type === 'source' || event.button !== 0) return;
    const onHandle = event.target instanceof Element ? event.target.closest('[data-handle-id]') : null;
    if (onHandle) {
      const handleId = onHandle.getAttribute('data-handle-id');
      const nodeId = onHandle.closest('[data-node-id]')?.getAttribute('data-node-id');
      if (handleId && nodeId && onHandle.getAttribute('data-handle-type') === 'input') {
        const draft = flow.draft_connection;
        const validation = flow.getConnectionValidation(draft.source_node_id, draft.source_handle_id, nodeId, handleId, draft.reconnect_edge_id);
        if (!validation.valid && validation.reason) addToast(describeConnectionRejection(validation.reason), 'warn');
      }
      return;
    }
    const point = canvasRef?.clientToCanvas(event.clientX, event.clientY);
    if (!point) return;
    const { candidate, reason } = findSnapTarget(flow, point, CONNECTION_SNAP_RADIUS);
    if (candidate) {
      event.stopPropagation();
      flow.finishConnection(candidate.nodeId, candidate.handleId);
    } else if (reason) {
      addToast(describeConnectionRejection(reason), 'warn');
    }
  }

  // Single click selects (kaykay, on mousedown); double click opens the
  // details view, as in n8n, so selecting a step to move or delete it never
  // pops a dialog.
  function onCanvasDblClick(event: MouseEvent) {
    if (!(event.target instanceof Element)) return;
    if (event.target.closest('[data-handle-id], input, textarea, select, button, a, [contenteditable="true"]')) return;
    const id = event.target.closest('[data-node-id]')?.getAttribute('data-node-id');
    if (!id) return;
    showSavedRuns = false;
    selectNodeForEditor(id);
  }

  // One selected, openable step and no dialog: show how to open it.
  let openHintVisible = $derived.by(() => {
    if (!flow || selectedNodeId || flow.selected_node_ids.size !== 1) return false;
    const [id] = flow.selected_node_ids;
    return !noPropertyPanelTypes.has(flow.getNode(id)?.type ?? '');
  });

  // Enter opens the focused step, or the single selected one when the canvas
  // has focus. Read in the capture phase: a focused kaykay node consumes Enter
  // (to select itself) and stops propagation, so a bubbling listener never
  // sees it. Space keeps kaykay's select-only behaviour.
  function onCanvasKeyDown(event: KeyboardEvent) {
    if (event.key !== 'Enter' || event.shiftKey || event.ctrlKey || event.metaKey || !flow || selectedNodeId) return;
    if (!(event.target instanceof Element)) return;
    if (event.target.closest('input, textarea, select, button, a, [contenteditable="true"]')) return;
    const focused = event.target.getAttribute('data-node-id');
    const ids = [...flow.selected_node_ids];
    const id = focused ?? (ids.length === 1 ? ids[0] : null);
    if (!id) return;
    event.preventDefault();
    event.stopPropagation();
    flow.selectNode(id);
    selectNodeForEditor(id);
  }

  // Close the details view if its node disappears (undo, AI edits, version load).
  $effect(() => {
    if (selectedNodeId && flow && !flow.getNode(selectedNodeId)) untrack(() => closePropertyEditor());
  });

  /** Close the details view, applying pending edits; stays open if they are invalid. */
  function closeNodeDetails() {
    if (viewingVersion == null && hasNodeEdits() && !applyNodeData()) return;
    closePropertyEditor();
  }

  function discardNodeEdits() {
    selectedNodeData = cloneWorkflowNodeData(selectedNodeOriginalData);
  }

  function closePropertyEditor() {
    selectedNodeId = null;
    selectedNodeData = {};
    selectedNodeType = '';
    selectedNodeOriginalData = {};
    // Also clear canvas selection so the node is visually deselected
    if (canvasRef) {
      canvasRef.getFlow().clearSelection();
    }
  }

  function applyNodeData(): boolean {
    if (!canvasRef || !selectedNodeId || viewingVersion != null) return false;
    const flow = canvasRef.getFlow();
    if (selectedNodeData.execution?.on_error !== 'error_output' && flow.edges.some(edge => edge.source === selectedNodeId && edge.source_handle === '__error')) {
      addToast('Remove failure-output connections before changing the error policy.', 'alert');
      return false;
    }
    if (selectedNodeType === 'switch') {
      const ports = new Set([...switchOutputPorts(selectedNodeData).map(port => port.id), '__error']);
      if (flow.edges.some(edge => edge.source === selectedNodeId && !ports.has(edge.source_handle))) {
        addToast('Remove connections to deleted Switch cases before applying. Renaming or reordering cases keeps their connections.', 'alert');
        return false;
      }
    }

    // Handle script node input_count changes — remap edges to new handle IDs.
    if (selectedNodeType === 'script') {
      const currentNode = flow.getNode(selectedNodeId);
      const oldCount = Number(currentNode?.data?.input_count ?? 1);
      const newCount = Number(selectedNodeData.input_count ?? 1);

      if (oldCount !== newCount) {
        // Find all edges targeting this node's input handles.
        const incomingEdges = flow.edges.filter((e: any) => e.target === selectedNodeId);

        for (const edge of incomingEdges) {
          const handle = edge.target_handle;

          if (oldCount === 1 && newCount > 1) {
            // "data" → "data1"
            if (handle === 'data') {
              flow.updateEdge(edge.id, { target_handle: 'data1' });
            }
          } else if (oldCount > 1 && newCount === 1) {
            // "data1" → "data", remove data2+
            if (handle === 'data1') {
              flow.updateEdge(edge.id, { target_handle: 'data' });
            } else {
              flow.removeEdge(edge.id);
            }
          } else {
            // Both > 1: keep handles within new range, remove excess.
            const match = handle.match(/^data(\d+)$/);
            if (match) {
              const idx = parseInt(match[1], 10);
              if (idx > newCount) {
                flow.removeEdge(edge.id);
              }
            }
          }
        }
      }
    }

    flow.updateNodeData(selectedNodeId, cloneWorkflowNodeData(selectedNodeData));
    selectedNodeOriginalData = cloneWorkflowNodeData(selectedNodeData);
    addToast('Node updated', 'info');
    return true;
  }

  // ─── Toolbar button styles (single variant set, uniform geometry) ───

  const toolbarBtn = 'inline-flex h-8 shrink-0 items-center gap-1.5 border px-2.5 text-xs leading-none disabled:opacity-50';
  const toolbarBtnDefault = `${toolbarBtn} border-dark-border-subtle bg-dark-surface text-dark-text-secondary hover:bg-dark-elevated`;
  const toolbarBtnActive = `${toolbarBtn} border-accent bg-accent text-gray-950 hover:bg-accent-hover`;
  const toolbarBtnPrimary = `${toolbarBtn} border-green-600 bg-green-600 text-white hover:bg-green-700`;

  // ─── Init ───

  loadWorkflow().then(() => loadVersions());
  loadProviders();
  loadAllWorkflows();
  loadSkills();
  loadNodeConfigs();

</script>

<svelte:window onkeydown={event => {
  if (event.key === 'Escape' && showPalette) { showPalette = false; pendingConnection = null; }
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 's') { event.preventDefault(); handleSave(); }
}} />

<svelte:head>
  <title>AT | {workflow?.name || 'Workflow'}</title>
</svelte:head>

{#if loading}
  <div class="p-8 text-center text-sm text-dark-text-muted">Loading workflow...</div>
{:else if workflow}
  <div class="workflow-workbench flex flex-col h-full overflow-hidden">
    <!-- Toolbar -->
    <div class="flex flex-wrap items-center justify-between gap-2 px-3 py-2 bg-dark-surface border-b border-dark-border shrink-0">
      <div class="flex items-center gap-3">
        <button
          onclick={() => push('/workflows')}
          class="flex items-center gap-1 text-xs text-dark-text-muted hover:text-dark-text"
        >
          <ArrowLeft size={14} />
          Back
        </button>
        <div class="h-4 border-l border-dark-border"></div>
        <div class="flex flex-col">
          <div class="flex items-center gap-2">
            <input
              type="text"
              bind:value={workflow.name}
              class="text-sm font-medium text-dark-text bg-transparent border-none outline-none focus:ring-0 w-48 p-0"
              placeholder="Workflow name"
            />
            <div class="flex items-center gap-1 group relative">
              <button type="button" class="text-[10px] font-mono text-dark-text-faint cursor-pointer hover:text-dark-text-secondary" title="Click to copy ID" onclick={() => { navigator.clipboard.writeText(workflow?.id || ''); addToast('ID copied', 'info'); }}>
                 {workflow.id}
              </button>
            </div>
          </div>
            <input
            type="text"
            bind:value={workflow.description}
            class="text-[10px] text-dark-text-faint bg-transparent border-none outline-none focus:ring-0 w-48 p-0"
            placeholder="Add description..."
          />
        </div>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        {#if viewingVersion != null}
          <span class="inline-flex h-8 shrink-0 items-center gap-1 border border-amber-800 bg-amber-900/20 px-2 text-[11px] font-medium leading-none text-amber-400">v{viewingVersion}{viewingVersion === workflow.active_version ? ' · live' : ''}</span>
        {:else}
          {#if dirty}<span class="inline-flex h-8 shrink-0 items-center border border-amber-800 bg-amber-900/20 px-2 text-[11px] font-medium leading-none text-amber-400">Unsaved</span>{/if}
          {#if workflow.active_version != null}
            <span title="The version that schedules, webhooks, agents and other workflows run" class="inline-flex h-8 shrink-0 items-center gap-1 border border-dark-border bg-dark-elevated px-2 text-[11px] font-medium leading-none text-dark-text-muted">
              v{workflow.active_version} live <Check size={12} class="text-green-600" />
            </span>
          {/if}
        {/if}
        <button onclick={openPalette} disabled={viewingVersion != null} class={toolbarBtnDefault}>
          <Plus size={14} />
          Add step
        </button>
        <button
          onclick={() => { showSavedRuns = !showSavedRuns; if (showSavedRuns) { runsTab = 'history'; showRunPanel = false; showVersionPanel = false; showChatPanel = false; } }}
          class={showSavedRuns ? toolbarBtnActive : toolbarBtnDefault}
        >
          <Clock size={14} />
          Runs
        </button>
        <button
          onclick={() => { showSavedRuns = false; showVersionPanel = !showVersionPanel; if (showVersionPanel) loadVersions(); }}
          class={showVersionPanel ? toolbarBtnActive : toolbarBtnDefault}
        >
          <History size={14} />
          Versions
        </button>
        <button
          onclick={() => { showSavedRuns = false; showChatPanel = !showChatPanel; }}
          disabled={viewingVersion != null}
          class={showChatPanel ? toolbarBtnActive : toolbarBtnDefault}
        >
          <Bot size={14} />
          AI
        </button>
        <button onclick={() => showSettings = true} class={toolbarBtnDefault}>
          <Settings2 size={14} />
          Settings
        </button>
        <button onclick={() => handleSave()} disabled={saving || viewingVersion != null || (!dirty && savedSnapshot !== '')} class={toolbarBtnDefault}>
          <Save size={14} />
          {saving ? 'Saving...' : 'Save'}
        </button>
        {#if viewingVersion == null && workflow.active_version != null && (unpublished || dirty)}
          <button onclick={publish} disabled={saving || settingActive} title="Save and make this the version that triggers run" class={toolbarBtnActive}>
            <Upload size={14} />
            Publish
          </button>
        {/if}
        <button
          onclick={() => { showSavedRuns = false; runTargetNodeId = null; showRunPanel = !showRunPanel; }}
          class={toolbarBtnPrimary}
        >
          <Play size={14} />
          Run
        </button>
      </div>
    </div>

    {#if conflict}
      <div role="alert" class="flex flex-wrap items-center justify-between gap-2 border-b border-red-900 bg-red-950/40 px-3 py-1.5 text-xs text-red-300">
        <span>Someone else saved this workflow after you opened it. Nothing was overwritten.</span>
        <span class="flex gap-2">
          <button onclick={reloadWorkflow} class="border border-red-900 px-2 py-0.5">Load theirs</button>
          <button onclick={() => handleSave(true)} disabled={saving} class="border border-red-900 px-2 py-0.5">Save mine over it</button>
        </span>
      </div>
    {:else if viewingVersion == null && unpublished}
      <div class="border-b border-dark-border bg-dark-elevated px-3 py-1 text-xs text-dark-text-secondary">Saved as v{workflow.latest_version}, not live yet. Schedules, webhooks and agents still run v{workflow.active_version}. Publish to switch.</div>
    {/if}
    {#if shownRun}
      <div class="flex items-center justify-between gap-2 border-b border-dark-border bg-dark-elevated px-3 py-1 text-xs text-dark-text-secondary">
        <span>Showing the run of {new Date(shownRun.started_at).toLocaleString()} ({shownRun.status}{shownRun.version != null ? `, v${shownRun.version}` : ''}). Open a step to see its output.{shownRun.version != null && shownRun.version !== (viewingVersion ?? workflow.latest_version) ? ' The steps on the canvas may differ from that version.' : ''}</span>
        <button onclick={() => { clearRunState(); shownRun = null; }} class="shrink-0 underline">Clear</button>
      </div>
    {/if}

    <!-- Version viewing banner -->
    {#if viewingVersion != null}
      <div class="flex items-center justify-between px-3 py-1 bg-amber-900/20 border-b border-amber-800 shrink-0">
        <span class="text-xs text-amber-400">
          Viewing version {viewingVersion}{viewingVersion === workflow.active_version ? ' (active)' : ''} — canvas is read-only until you return to latest
        </span>
        <button
          onclick={loadCurrentToCanvas}
          class="px-2 py-0.5 text-xs text-amber-400 bg-dark-surface border border-amber-800 hover:bg-amber-900/30"
        >
          Back to latest
        </button>
      </div>
    {/if}

    <!-- Main area -->
    <div class="relative flex flex-1 min-h-0 overflow-hidden">
      <!-- Node Palette -->
      {#if showPalette}
        <div class="absolute inset-y-0 left-0 z-30 max-w-full lg:static">
          <NodePalette onadd={type => addNode(type)} ondragstart={handleDragStart} onclose={() => { showPalette = false; pendingConnection = null; }} disabled={viewingVersion != null} />
        </div>
      {/if}

      <!-- Canvas -->
      <!-- Double click opens the details view; keyboard users press Enter on the selected step (onCanvasKeyDown). -->
      <!-- svelte-ignore a11y_no_static_element_interactions, a11y_no_noninteractive_element_interactions -->
      <div
        class="isolate flex-1 min-w-0 relative bg-dark-base kaykay-dark {draggingOver ? 'ring-2 ring-inset ring-accent' : ''}"
        role="application"
        ondragover={handleDragOver}
        ondragleave={handleDragLeave}
        ondrop={handleDrop}
        ondblclick={onCanvasDblClick}
        onmouseupcapture={onCanvasMouseUpCapture}
        onkeydowncapture={onCanvasKeyDown}
      >
        <Canvas
          bind:this={canvasRef}
          nodes={toFlowNodes(workflow.graph.nodes)}
          edges={toFlowEdges(workflow.graph.edges)}
          {nodeTypes}
          node_statuses={nodeStatuses}
          config={{ snap_to_grid: true, grid_size: 20, default_edge_type: 'bezier', prevent_cycles: true }}
        >
          {#snippet controls()}
            <Controls position="bottom-left" />
            <Minimap width={160} height={100} />
          {/snippet}
          <EdgeRunLabels />

        </Canvas>
        {#if flow}
          <div class="canvas-actions absolute top-3 left-3 z-[1000] flex items-center gap-[2px] p-1 bg-dark-surface" aria-label="Canvas actions">
            <button onclick={() => flow?.undo()} disabled={!flow.canUndo || viewingVersion != null} aria-label="Undo" title="Undo (Ctrl/Cmd+Z)" class="flex h-8 w-8 items-center justify-center disabled:opacity-40 text-dark-text hover:bg-dark-elevated"><Undo2 size={16} /></button>
            <button onclick={() => flow?.redo()} disabled={!flow.canRedo || viewingVersion != null} aria-label="Redo" title="Redo" class="flex h-8 w-8 items-center justify-center disabled:opacity-40 text-dark-text hover:bg-dark-elevated"><Redo2 size={16} /></button>
          </div>
          {#if openHintVisible}
            <div class="pointer-events-none absolute bottom-3 left-1/2 z-[1000] -translate-x-1/2 border px-2.5 py-1 text-[11px] border-dark-border bg-dark-surface text-dark-text-secondary">Double-click or press Enter to open this step</div>
          {/if}
          {#if flow.nodes.length === 0 && !showPalette}
            <div class="absolute inset-0 flex items-center justify-center pointer-events-none">
              <div class="pointer-events-auto max-w-xs border p-5 border-dark-border bg-dark-surface">
                <h2 class="text-base font-semibold text-dark-text">Build your first step</h2>
                <p class="mt-2 text-sm text-dark-text-secondary">Start with Input, add an action, then connect an Output to return the result.</p>
                <button onclick={() => addNode('input')} disabled={viewingVersion != null} class="mt-4 flex items-center gap-2 px-3 py-2 text-sm disabled:opacity-50 bg-accent text-gray-950"><Plus size={16} /> Add Input</button>
              </div>
            </div>
          {/if}
        {/if}
      </div>

      <!-- AI Chat Panel -->
      {#if showChatPanel && canvasRef}
        <ChatPanel onclose={() => { showChatPanel = false; }} flow={canvasRef.getFlow()} />
      {/if}

      <!-- Version History Panel -->
      {#if showVersionPanel}
        <div class="w-64 bg-dark-surface border-l border-dark-border shrink-0 min-h-0 flex flex-col">
          <div class="flex items-center justify-between px-3 h-8 border-b border-dark-border shrink-0">
            <span class="text-xs font-medium text-dark-text-secondary">Version History</span>
            <button onclick={() => { showVersionPanel = false; }} class="text-dark-text-faint hover:text-dark-text-secondary">
              <X size={14} />
            </button>
          </div>
          <div class="overflow-y-auto min-h-0 flex-1">
            {#if loadingVersions}
              <div class="p-3 text-xs text-dark-text-muted text-center">Loading...</div>
            {:else if versions.length === 0}
              <div class="p-3 text-xs text-dark-text-faint text-center">No versions yet. Save to create the first version.</div>
            {:else}
              <!-- Return to latest button when viewing old version -->
              {#if viewingVersion != null}
                <button
                  onclick={loadCurrentToCanvas}
                  class="w-full px-3 py-2 text-xs text-blue-400 hover:bg-blue-900/20 border-b border-dark-border text-left"
                >
                  Back to latest
                </button>
              {/if}
              {#each versions as v (v.id)}
                {@const isActive = workflow.active_version === v.version}
                {@const isViewing = viewingVersion === v.version}
                <div
                  class="px-3 py-2 border-b border-dark-border {isViewing ? 'bg-amber-900/20' : 'hover:bg-dark-elevated'} "
                >
                  <div class="flex items-center justify-between mb-0.5">
                    <div class="flex items-center gap-1.5">
                      <span class="text-xs font-medium text-dark-text">v{v.version}</span>
                      {#if isActive}
                        <span class="flex items-center gap-0.5 px-1 py-0 text-[9px] font-medium text-green-400 bg-green-900/30 border border-green-800">
                          <Check size={8} />
                          live
                        </span>
                      {/if}
                    </div>
                    <div class="flex items-center gap-1">
                      {#if !isActive}
                        <button
                          onclick={() => handleSetActiveVersion(v.version)}
                          disabled={settingActive}
                          class="px-1.5 py-0.5 text-[10px] text-dark-text-muted hover:text-green-400 hover:bg-green-900/30 disabled:opacity-50"
                          title="Make this the version that triggers run"
                        >
                          Publish
                        </button>
                      {/if}
                      {#if !isViewing}
                        <button
                          onclick={() => loadVersionToCanvas(v.version)}
                          class="px-1.5 py-0.5 text-[10px] text-dark-text-muted hover:text-blue-400 hover:bg-blue-900/20"
                          title="Load this version into canvas"
                        >
                          Load
                        </button>
                      {/if}
                    </div>
                  </div>
                  <div class="flex items-center gap-1 text-[10px] text-dark-text-faint">
                    <Clock size={9} />
                    {new Date(v.created_at).toLocaleDateString()} {new Date(v.created_at).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}
                    {#if v.created_by}
                      <span class="ml-1 text-dark-text-faint">|</span> <span class="ml-1">by {v.created_by}</span>
                    {/if}
                  </div>
                  {#if v.name && v.name !== workflow.name}
                    <div class="text-[10px] text-dark-text-muted mt-0.5 truncate" title={v.name}>{v.name}</div>
                  {/if}
                </div>
              {/each}
            {/if}
          </div>
        </div>
      {/if}

      <!-- Node details view (n8n-style): input | parameters | output -->
      {#if selectedNodeId && !noPropertyPanelTypes.has(selectedNodeType)}
        {@const nodeState = workflowRun.nodeRunStates[selectedNodeId]}
        <NodeDetailsModal
          title={String(selectedNodeData.label || getWorkflowNodeDefinition(selectedNodeType)?.label || selectedNodeType)}
          nodeId={selectedNodeId}
          status={pinnedNodes[selectedNodeId] && !nodeState ? 'pinned' : nodeState?.pinned ? 'pinned' : nodeState?.skipped ? 'skipped' : nodeState?.status ?? ''}
          dirty={hasNodeEdits()}
          readonly={viewingVersion != null}
          {running}
          executing={running && runTargetNodeId === selectedNodeId}
          onexecute={executeSelectedStep}
          onstop={stopRun}
          onclose={closeNodeDetails}
          ondiscard={discardNodeEdits}
          onapply={applyNodeData}
        >
          {#snippet input()}
            <NodeInputPanel
              data={selectedNodeData}
              ports={inputHandles}
              state={nodeState}
              upstream={upstreamSources}
              disabled={viewingVersion != null || running}
              runInputs={runInputsDialogFields}
            />
          {/snippet}
          {#snippet parameters()}
            <nav aria-label="Step configuration" class="-mx-4 -mt-4 mb-4 flex border-b border-dark-border">
              {#each ['parameters', 'settings'] as tab}
                <button onclick={() => inspectorTab = tab as typeof inspectorTab} aria-pressed={inspectorTab === tab} class="flex-1 border-b-2 px-2 py-2 text-xs font-medium {inspectorTab === tab ? 'border-blue-400 text-blue-400' : 'border-transparent text-dark-text-secondary hover:bg-dark-elevated'}">{tab === 'parameters' ? 'Parameters' : 'Settings'}</button>
              {/each}
            </nav>
            <div class="space-y-3">
              {#if inspectorTab === 'parameters'}
                <div>
                  <label class="block">
                    <span class="text-[11px] font-medium text-dark-text-muted">Label</span>
                    <input
                      type="text"
                      bind:value={selectedNodeData.label}
                      class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-accent/20 bg-dark-elevated text-dark-text"
                    />
                  </label>
                </div>
                {#if propsComponents[selectedNodeType]}
                  {@const PropsComponent = propsComponents[selectedNodeType]}
                  <PropsComponent
                    data={selectedNodeData}
                    nodeType={selectedNodeType}
                    {providers}
                    {skills}
                    {nodeConfigs}
                    {allWorkflows}
                    {workflow}
                  />
                {/if}
                {#if outputHandles.length && viewingVersion == null}
                  <div class="border-t pt-3 border-dark-border">
                    <p class="mb-2 text-xs text-dark-text-secondary">Add the next step from an output:</p>
                    <div class="flex flex-wrap gap-2">
                      {#each outputHandles as handle (handle.id)}
                        <button onclick={() => { if (hasNodeEdits() && !applyNodeData()) return; pendingConnection = { nodeId: selectedNodeId!, handleId: handle.id }; showPalette = true; closePropertyEditor(); }} class="flex items-center gap-1 border px-2 py-1.5 text-xs border-dark-border-subtle text-dark-text hover:bg-dark-elevated"><Plus size={14} />{handle.label || handle.id}</button>
                      {/each}
                    </div>
                  </div>
                {/if}
              {:else}
                <NodeExecutionSettings data={selectedNodeData} nodeType={selectedNodeType} disabled={viewingVersion != null || running} />
              {/if}
            </div>
          {/snippet}
          {#snippet output()}
            <NodeOutputPanel
              state={nodeState}
              pinned={pinnedNodes[selectedNodeId!]}
              {running}
              runError={runTargetNodeId === selectedNodeId ? runError ?? '' : ''}
              onpin={pinSelectedOutput}
              onunpin={() => unpinNode(selectedNodeId!)}
            />
          {/snippet}
        </NodeDetailsModal>
      {/if}

      <!-- Run Panel -->
      {#if showSavedRuns}<SavedWorkflowRuns workflowId={workflow.id} refreshKey={savedRunsRefresh} initialTab={runsTab} {stepLabel} onopenrun={showRecordedRun} onrerun={rerun} onclose={() => showSavedRuns = false} onselectnode={(nodeId) => { const flow = canvasRef?.getFlow(); if (flow?.getNode(nodeId)) { flow.selectNode(nodeId); selectNodeForEditor(nodeId); } else addToast(`Step ${nodeId} is not in this version of the workflow.`, 'info'); }} />{/if}
      {#if showRunPanel}
        <div class="absolute inset-y-0 right-0 z-30 w-80 max-w-full bg-dark-surface border-l border-dark-border shrink-0 overflow-y-auto xl:static">
          <div class="flex items-center justify-between px-3 py-2 border-b border-dark-border">
            <span class="text-xs font-medium text-dark-text-secondary">{runTargetNodeId ? 'Test step' : 'Run Workflow'}</span>
            <button onclick={() => { showRunPanel = false; }} aria-label="Close run panel" class="p-2 text-dark-text-secondary hover:text-dark-text">
              <X size={14} />
            </button>
          </div>
          <div class="p-3 space-y-3">
            {#if runTargetNodeId}
              <div class="space-y-2 border p-3 text-xs border-dark-border text-dark-text-secondary">
                <p class="font-semibold text-dark-text">{String(flow?.getNode(runTargetNodeId)?.data.label || runTargetNodeId)}</p>
                <p>Runs this step and its required upstream nodes. Later steps and unrelated branches will not run. The selected step executes even if its output is pinned.</p>
                <button onclick={() => runTargetNodeId = null} disabled={running} class="underline">Switch to full workflow</button>
              </div>
            {/if}
            {#if Object.keys(pinnedNodes).length}
              <div class="space-y-2 border p-3 text-xs border-blue-900 text-dark-text-secondary">
                <label class="flex items-start gap-2"><input type="checkbox" bind:checked={usePinnedData} disabled={running} /> Use pinned outputs (test mode)</label>
                <p>{Object.keys(pinnedNodes).length} pinned step(s). Upstream steps still run unless pinned too. Pins are checked against node configuration, upstream wiring and run inputs.</p>
                {#each Object.keys(pinnedNodes) as id (id)}
                  <div class="flex items-start justify-between gap-2"><span class="min-w-0 break-words">{String(flow?.getNode(id)?.data.label || id)}</span><button onclick={() => unpinNode(id)} disabled={running} class="shrink-0 text-blue-400">Unpin</button></div>
                {/each}
                <button onclick={() => pinnedNodes = {}} disabled={running} class="underline">Clear all pins</button>
              </div>
            {/if}
            {@render runInputsFields('run')}

            {#if versions.length > 0}
              <div>
                <label for="run-version-select" class="text-[11px] font-medium text-dark-text-muted">Run Version</label>
                <select
                  id="run-version-select"
                  bind:value={runVersion}
                  class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle bg-dark-elevated text-dark-text"
                >
                  <option value={undefined}>Current canvas</option>
                  {#each versions as v}
                    <option value={v.version}>v{v.version}{workflow.active_version === v.version ? ' (active)' : ''}</option>
                  {/each}
                </select>
                <div class="mt-0.5 text-[10px] text-dark-text-faint">
                  {runVersion !== undefined ? `Run version ${runVersion}` : 'Saves your changes, then runs them'}
                </div>
              </div>
            {/if}
            <button
              onclick={handleRun}
              disabled={running}
              class="w-full flex items-center justify-center gap-1 px-2 py-1.5 text-xs text-white bg-green-600 hover:bg-green-700 disabled:opacity-50"
            >
              <Play size={12} />
              {running ? 'Running...' : runTargetNodeId ? 'Run to this step' : usePinnedData && Object.keys(pinnedNodes).length ? 'Run test with pins' : 'Execute'}
            </button>
            {#if running}
              <button onclick={stopRun} class="w-full border px-3 py-2 text-sm border-red-900 text-red-400 hover:bg-red-950">Stop run</button>
            {/if}

            {#if runError}
              <div class="p-2 bg-red-900/20 border border-red-800 text-xs text-red-400">
                {runError}
              </div>
            {/if}

            {#if runResult}
              <div>
                <div class="text-[11px] font-medium text-dark-text-muted mb-1">Result</div>
                <pre class="p-2 bg-dark-elevated border border-dark-border text-[11px] font-mono text-dark-text-secondary overflow-x-auto whitespace-pre-wrap max-h-60 overflow-y-auto">{JSON.stringify(runResult, null, 2)}</pre>
              </div>
            {/if}

            {#if runResult || runError || Object.keys(workflowRun.nodeRunStates).length > 0}
              <button
                onclick={() => { clearRunState(); runResult = null; runError = null; }}
                class="w-full px-2 py-1 text-[10px] text-dark-text-muted border border-dark-border-subtle hover:bg-dark-elevated"
              >
                Clear Results
              </button>
            {/if}
          </div>
        </div>
      {/if}
    </div>
  </div>
{/if}

{#if showSettings}
  <WorkflowSettingsDialog {settings} readonly={viewingVersion != null} onclose={() => showSettings = false} onapply={next => { settings = next; showSettings = false; }} />
{/if}

{#snippet runInputsFields(idPrefix: string)}
            <!-- Entry Point selector (always show if multiple) -->
            {#if getInputNodes().length > 1}
              <div>
                <label for="{idPrefix}-entry-select" class="text-[11px] font-medium text-dark-text-muted">Entry Point</label>
                <select
                  id="{idPrefix}-entry-select"
                  bind:value={runEntryNodeId}
                  onchange={() => syncEditorFormFromEntry()}
                  class="mt-0.5 w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle bg-dark-elevated text-dark-text"
                >
                  <option value="">All input nodes</option>
                  {#each getInputNodes() as node}
                    <option value={node.id}>{node.label} ({node.id.slice(0, 6)})</option>
                  {/each}
                </select>
                <div class="mt-0.5 text-[10px] text-dark-text-faint">
                  {runEntryNodeId ? 'Only the selected input node will run' : 'All input nodes will be triggered'}
                </div>
              </div>
            {/if}

            <!-- Inputs: Form or Text/JSON -->
            {#if runUseForm}
              {@const selectedNode = getInputNodes().find(n => n.id === runEntryNodeId)}
              {@const fields = selectedNode?.fields || []}
              <div class="space-y-2">
                <div class="flex items-center justify-between">
                  <span class="text-[11px] font-medium text-dark-text-muted">Inputs</span>
                  <button
                    onclick={() => { runUseForm = false; runInputMode = 'json'; runInputsJson = JSON.stringify(runFormValues, null, 2); }}
                    class="text-[10px] text-dark-text-muted hover:text-dark-text-secondary"
                  >JSON</button>
                </div>
                {#each fields as field}
                  <label class="block">
                    <span class="text-[10px] font-medium text-dark-text-secondary block mb-0.5">
                      {field.name}
                      {#if field.description}
                        <span class="font-normal text-dark-text-muted ml-1">— {field.description}</span>
                      {/if}
                    </span>
                    {#if field.type === 'select' && field.options}
                      <select
                        value={runFormValues[field.name] ?? field.default ?? ''}
                        onchange={(e) => { runFormValues[field.name] = (e.target as HTMLSelectElement).value; }}
                        class="w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle bg-dark-elevated text-dark-text"
                      >
                        {#each field.options as opt}
                          <option value={opt}>{opt}</option>
                        {/each}
                      </select>
                    {:else if field.type === 'number'}
                      <input
                        type="number"
                        value={runFormValues[field.name] ?? field.default ?? 0}
                        oninput={(e) => { runFormValues[field.name] = Number((e.target as HTMLInputElement).value); }}
                        class="w-full px-2 py-1 text-xs font-mono border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle bg-dark-elevated text-dark-text"
                      />
                    {:else if field.type === 'boolean'}
                      <label class="flex items-center gap-2 cursor-pointer">
                        <input
                          type="checkbox"
                          checked={runFormValues[field.name] ?? field.default ?? false}
                          onchange={(e) => { runFormValues[field.name] = (e.target as HTMLInputElement).checked; }}
                          class="w-3.5 h-3.5 bg-dark-elevated border-dark-border-subtle accent-accent"
                        />
                        <span class="text-xs text-dark-text-secondary">{runFormValues[field.name] ? 'Yes' : 'No'}</span>
                      </label>
                    {:else if field.type === 'textarea'}
                      <textarea
                        value={runFormValues[field.name] ?? field.default ?? ''}
                        oninput={(e) => { runFormValues[field.name] = (e.target as HTMLTextAreaElement).value; }}
                        rows={3}
                        class="w-full px-2 py-1 text-xs font-mono border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle bg-dark-elevated text-dark-text resize-y"
                      ></textarea>
                    {:else}
                      <input
                        type="text"
                        value={runFormValues[field.name] ?? field.default ?? ''}
                        oninput={(e) => { runFormValues[field.name] = (e.target as HTMLInputElement).value; }}
                        class="w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle bg-dark-elevated text-dark-text"
                      />
                    {/if}
                  </label>
                {/each}
              </div>
            {:else}
              <div>
                <div class="flex items-center justify-between mb-0.5">
                  <label for="{idPrefix}-inputs" class="text-[11px] font-medium text-dark-text-muted">Inputs</label>
                  <div class="flex items-center gap-1">
                    {#if getInputNodes().find(n => n.id === runEntryNodeId)?.fields}
                      <button
                        onclick={() => syncEditorFormFromEntry()}
                        class="text-[10px] text-dark-text-muted hover:text-dark-text-secondary mr-1"
                      >Form</button>
                    {/if}
                    <div class="flex overflow-hidden border border-dark-border-subtle">
                      <button
                        onclick={() => { runInputMode = 'text'; }}
                        class="px-1.5 py-0.5 text-[10px] font-medium {runInputMode === 'text' ? 'bg-accent text-dark-base' : 'bg-dark-elevated text-dark-text-muted hover:bg-dark-highest'}"
                      >Text</button>
                      <button
                        onclick={() => { runInputMode = 'json'; }}
                        class="px-1.5 py-0.5 text-[10px] font-medium border-l border-dark-border-subtle {runInputMode === 'json' ? 'bg-accent text-dark-base' : 'bg-dark-elevated text-dark-text-muted hover:bg-dark-highest'}"
                      >JSON</button>
                    </div>
                  </div>
                </div>
                <textarea
                  id="{idPrefix}-inputs"
                  bind:value={runInputsJson}
                  rows={5}
                  class="w-full px-2 py-1 text-xs border border-dark-border-subtle focus:outline-none focus:ring-1 focus:ring-dark-border-subtle bg-dark-elevated text-dark-text resize-y {runInputMode === 'json' ? 'font-mono' : ''}"
                  placeholder={runInputMode === 'text' ? 'Type your input text...' : '{"key": "value"}'}
                ></textarea>
              </div>
            {/if}
{/snippet}

{#snippet runInputsDialogFields()}
  {@render runInputsFields('step')}
{/snippet}

<style>
  :global(.kaykay-canvas) {
    width: 100%;
    height: 100%;
  }

  :global(.kaykay-controls-btn[title="Lock"]) {
    display: none !important;
  }

  /* Matches kaykay's Controls chrome (shadow, z-index, faded until hovered) so
     the undo/redo group reads as the same class of canvas overlay. No opacity
     transition: this UI does not animate state changes. */
  .canvas-actions {
    box-shadow: 0 2px 8px rgb(0 0 0 / 40%);
    opacity: 0.4;
  }

  .canvas-actions:hover,
  .canvas-actions:focus-within {
    opacity: 1;
  }
</style>
