export const WORKFLOW_PALETTE_GROUPS = [
  'Entry',
  'Processing',
  'Data',
  'Media',
  'Flow Control',
  'Resources',
  'Output',
  'Annotation',
] as const;

export type WorkflowPaletteGroup = (typeof WORKFLOW_PALETTE_GROUPS)[number];

export interface WorkflowNodeDimensions {
  width: number;
  height: number;
}

export interface WorkflowNodeDefinition {
  type: string;
  label: string;
  description: string;
  paletteGroup: WorkflowPaletteGroup | null;
  createDefaultData: () => Record<string, any>;
  dimensions?: WorkflowNodeDimensions;
}

// Entries within each palette group follow this display order. A null group
// means the editor can render the node, but it is not available in the palette.
export const workflowNodeDefinitions = [
  {
    type: 'input',
    label: 'Input',
    description: 'Manual input data',
    paletteGroup: 'Entry',
    createDefaultData: () => ({ label: 'Input' }),
  },
  {
    type: 'http_trigger',
    label: 'HTTP Trigger',
    description: 'Webhook trigger endpoint',
    paletteGroup: null,
    createDefaultData: () => ({ label: 'HTTP Trigger', trigger_id: '', alias: '', public: false }),
  },
  {
    type: 'cron_trigger',
    label: 'Cron Trigger',
    description: 'Cron schedule trigger',
    paletteGroup: null,
    createDefaultData: () => ({ label: 'Cron Trigger', schedule: '', timezone: '', payload: {} }),
  },
  {
    type: 'llm_call',
    label: 'LLM Call',
    description: 'Call an LLM provider (legacy; use Agent Call)',
    // Retired from the palette in favour of Agent Call; saved graphs still
    // render and run it.
    paletteGroup: null,
    createDefaultData: () => ({ label: 'LLM Call', provider: '', model: '', system_prompt: '', output_format: 'text' }),
  },
  {
    type: 'agent_call',
    label: 'Agent Call',
    description: 'Run a stored agent or an inline agentic loop',
    paletteGroup: 'Processing',
    createDefaultData: () => ({ label: 'Agent Call', agent_id: '', provider: '', model: '', system_prompt: '' }),
  },
  {
    type: 'template',
    label: 'Template',
    description: 'Template with variables',
    paletteGroup: 'Processing',
    createDefaultData: () => ({ label: 'Template', template: '', variables: [] }),
  },
  {
    type: 'workflow_call',
    label: 'Workflow Call',
    description: 'Call another workflow',
    paletteGroup: 'Processing',
    createDefaultData: () => ({ label: 'Workflow Call', workflow_id: '', workflow_name: '', inputs: {}, output_fields: [] }),
  },
  {
    type: 'http_request',
    label: 'HTTP Request',
    description: 'Make an HTTP request',
    paletteGroup: 'Processing',
    createDefaultData: () => ({
      label: 'HTTP Request',
      url: '',
      method: 'GET',
      headers: {},
      body: '',
      timeout: 30,
      proxy: '',
      insecure_skip_verify: false,
      retry: false,
    }),
  },
  {
    type: 'email',
    label: 'Email',
    description: 'Send email via SMTP or Nightmail',
    paletteGroup: 'Processing',
    createDefaultData: () => ({
      label: 'Email',
      config_id: '',
      to: '',
      cc: '',
      bcc: '',
      subject: '',
      body: '',
      content_type: 'text/plain',
      from: '',
      reply_to: '',
      attachments: '',
      inline_images: '',
    }),
  },
  {
    type: 'channel_post',
    label: 'Post to channel',
    description: 'Post a message in a team channel',
    paletteGroup: 'Processing',
    createDefaultData: () => ({ label: 'Post to channel', channel: '', message: '', thread: '', attachments: '' }),
  },
  {
    type: 'script',
    label: 'Script',
    description: 'Run JavaScript code',
    paletteGroup: 'Processing',
    createDefaultData: () => ({ label: 'Script', code: '', input_count: 1 }),
  },
  {
    type: 'exec',
    label: 'Exec',
    description: 'Run a shell command',
    paletteGroup: 'Processing',
    createDefaultData: () => ({
      label: 'Exec',
      language: 'bash',
      command: '',
      working_dir: '',
      timeout: 60,
      sandbox_root: '/tmp/at-sandbox',
      input_count: 1,
    }),
  },
  {
    type: 'log',
    label: 'Log',
    description: 'Log data and pass through',
    paletteGroup: 'Processing',
    createDefaultData: () => ({ label: 'Log', level: 'info', message: '' }),
  },
  {
    type: 'audio_generate',
    label: 'Text to Speech',
    description: 'Convert text to audio',
    paletteGroup: 'Media',
    createDefaultData: () => ({
      label: 'Text to Speech',
      provider: '',
      model: 'gpt-realtime-2.1-mini',
      voice: 'marin',
      response_format: 'mp3',
      speed: 1,
    }),
  },
  {
    type: 'audio_transcribe',
    label: 'Speech to Text',
    description: 'Transcribe audio to text',
    paletteGroup: 'Media',
    createDefaultData: () => ({
      label: 'Speech to Text',
      provider: '',
      model: 'whisper-1',
      language: '',
      response_format: 'json',
    }),
  },
  {
    type: 'embedding',
    label: 'Embedding',
    description: 'Create vector embeddings',
    paletteGroup: 'Media',
    createDefaultData: () => ({ label: 'Embedding', provider: '', model: '', dimensions: 0, input_type: '' }),
  },
  {
    type: 'decision',
    label: 'Decision',
    description: 'System 1 typed decision with confidence routing',
    paletteGroup: 'Flow Control',
    createDefaultData: () => ({
      label: 'Decision',
      provider: '',
      model: '',
      min_confidence: 0,
      questions: {
        department: {
          type: 'choice',
          instructions: 'Which team should handle this?',
          criteria: { billing: 'invoices, payments, refunds', technical: 'bugs, outages', other: 'everything else' },
        },
      },
    }),
  },
  {
    type: 'conditional',
    label: 'Conditional',
    description: 'If/else branching',
    paletteGroup: 'Flow Control',
    createDefaultData: () => ({ label: 'Conditional', expression: '' }),
  },
  {
    type: 'edit_fields', label: 'Edit Fields', description: 'Select, rename and set fields', paletteGroup: 'Data',
    createDefaultData: () => ({ label: 'Edit Fields', keep_input: true, fields: [] }),
  },
  {
    type: 'filter', label: 'Filter', description: 'Keep items matching conditions', paletteGroup: 'Data',
    createDefaultData: () => ({ label: 'Filter', items_path: '', match: 'all', conditions: [{ path: '', operator: 'exists', value_type: 'string', value: '' }] }),
  },
  {
    type: 'aggregate', label: 'Aggregate', description: 'Collect, count and summarize items', paletteGroup: 'Data',
    createDefaultData: () => ({ label: 'Aggregate', operation: 'collect', items_path: '', field_path: '' }),
  },
  {
    type: 'switch', label: 'Switch', description: 'Route data to matching cases', paletteGroup: 'Flow Control',
    createDefaultData: () => ({ label: 'Switch', match_mode: 'first', rules: [{ id: 'case_1', label: 'Case 1', path: '/status', operator: 'eq', value_type: 'string', value: 'ready' }] }),
  },
  {
    type: 'merge', label: 'Merge', description: 'Append, pair or join two inputs', paletteGroup: 'Flow Control',
    createDefaultData: () => ({ label: 'Merge', mode: 'append', join_type: 'inner', left_key: '/id', right_key: '/id' }),
  },
  {
    type: 'loop',
    label: 'Loop',
    description: 'Run the next steps for each item',
    paletteGroup: 'Flow Control',
    createDefaultData: () => ({ label: 'Loop', expression: '', concurrency: 10, on_item_error: 'stop' }),
  },
  {
    type: 'collect', label: 'Collect', description: 'Gather all Loop results, then continue once', paletteGroup: 'Flow Control',
    createDefaultData: () => ({ label: 'Collect' }),
  },
  {
    type: 'wait', label: 'Wait / Approval', description: 'Pause until time or approval', paletteGroup: 'Flow Control',
    createDefaultData: () => ({ label: 'Wait / Approval', mode: 'duration', seconds: 60, expires_seconds: 604800, prompt: '' }),
  },
  {
    type: 'gate', label: 'Gate', description: 'Continue after another branch finishes', paletteGroup: 'Flow Control',
    createDefaultData: () => ({ label: 'Gate', pass_signal: false }),
  },
  {
    type: 'skill_config',
    label: 'Skill Config',
    description: 'Skills for agent nodes',
    paletteGroup: 'Resources',
    createDefaultData: () => ({ label: 'Skill Config', skills: [] }),
  },
  {
    type: 'agent_config',
    label: 'Agent Config',
    description: 'Sub-agent delegate',
    paletteGroup: 'Resources',
    createDefaultData: () => ({ label: 'Agent Config', agent_id: '' }),
  },
  {
    type: 'mcp_config',
    label: 'MCP Config',
    description: 'Registered MCP sets for agents',
    paletteGroup: 'Resources',
    createDefaultData: () => ({ label: 'MCP Config', mcp_sets: [] }),
  },
  {
    type: 'output',
    label: 'Output',
    description: 'Workflow output data',
    paletteGroup: 'Output',
    createDefaultData: () => ({ label: 'Output', fields: [], response_mode: 'json' }),
  },
  {
    type: 'group',
    label: 'Group',
    description: 'Visual grouping of nodes',
    paletteGroup: 'Annotation',
    createDefaultData: () => ({ label: 'Group', color: '#22c55e' }),
    dimensions: { width: 250, height: 200 },
  },
  {
    type: 'sticky_note',
    label: 'Sticky Note',
    description: 'Markdown note on canvas',
    paletteGroup: 'Annotation',
    createDefaultData: () => ({ text: 'Double-click to edit...', color: '#fef08a' }),
    dimensions: { width: 200, height: 140 },
  },
] as const satisfies readonly WorkflowNodeDefinition[];

export type WorkflowNodeType = (typeof workflowNodeDefinitions)[number]['type'];
export type RegisteredWorkflowNodeDefinition = (typeof workflowNodeDefinitions)[number];

export const workflowNodeDefinitionByType = Object.fromEntries(
  workflowNodeDefinitions.map((definition) => [definition.type, definition]),
) as unknown as Record<WorkflowNodeType, WorkflowNodeDefinition>;

export const workflowPaletteGroups = WORKFLOW_PALETTE_GROUPS.map((label) => ({
  label,
  nodes: workflowNodeDefinitions.filter((definition) => definition.paletteGroup === label),
}));

export const workflowNodeTypes = workflowNodeDefinitions.map((definition) => definition.type) as WorkflowNodeType[];

const workflowNodeTypeSet = new Set<string>(workflowNodeTypes);

export function isWorkflowNodeType(type: unknown): type is WorkflowNodeType {
  return typeof type === 'string' && workflowNodeTypeSet.has(type);
}

export function getWorkflowNodeDefinition(type: string): WorkflowNodeDefinition | undefined {
  return workflowNodeDefinitionByType[type as WorkflowNodeType];
}

export function getWorkflowNodeDimensions(type: string): WorkflowNodeDimensions | undefined {
  return getWorkflowNodeDefinition(type)?.dimensions;
}

export function createDefaultWorkflowNodeData(type: string): Record<string, any> {
  return getWorkflowNodeDefinition(type)?.createDefaultData() ?? {};
}

// Workflow node data is persisted as JSON. A JSON round trip provides an
// independent nested snapshot without relying on structuredClone support.
export function cloneWorkflowNodeData(data: Record<string, any>): Record<string, any> {
  return JSON.parse(JSON.stringify(data)) as Record<string, any>;
}

export function validateWorkflowNodeDefinitions(
  rendererTypes: readonly string[] = [],
  propertyTypes: readonly string[] = [],
): string[] {
  const errors: string[] = [];
  const seen = new Set<string>();
  const renderers = new Set(rendererTypes);
  const properties = new Set(propertyTypes);

  for (const registeredDefinition of workflowNodeDefinitions) {
    const definition: WorkflowNodeDefinition = registeredDefinition;
    if (seen.has(definition.type)) errors.push(`Duplicate workflow node definition: ${definition.type}`);
    seen.add(definition.type);

    const firstDefaults = definition.createDefaultData();
    const secondDefaults = definition.createDefaultData();
    if (!firstDefaults || typeof firstDefaults !== 'object' || Array.isArray(firstDefaults)) {
      errors.push(`Invalid default data for workflow node: ${definition.type}`);
    } else if (firstDefaults === secondDefaults) {
      errors.push(`Default data factory returned shared data for workflow node: ${definition.type}`);
    }

    if (definition.dimensions && (definition.dimensions.width <= 0 || definition.dimensions.height <= 0)) {
      errors.push(`Invalid dimensions for workflow node: ${definition.type}`);
    }

    if (definition.paletteGroup !== null) {
      if (rendererTypes.length > 0 && !renderers.has(definition.type)) {
        errors.push(`Missing renderer for palette workflow node: ${definition.type}`);
      }
      if (propertyTypes.length > 0 && !properties.has(definition.type)) {
        errors.push(`Missing properties component for palette workflow node: ${definition.type}`);
      }
    }
  }

  return errors;
}
