<script lang="ts">
  import { storeNavbar } from '@/lib/store/store.svelte';
  import { addToast } from '@/lib/store/toast.svelte';
  import { isNativeAdmin } from '@/lib/store/auth.svelte';
  import { can, workspaceState } from '@/lib/store/workspace.svelte';
  import {
    listProviders,
    createProvider,
    updateProvider,
    deleteProvider,
    setProviderDisabled,
    listPersonalProviders,
    createPersonalProvider,
    updatePersonalProvider,
    deletePersonalProvider,
    setPersonalProviderScope,
    movePersonalProviderToWorkspace,
    setPersonalProviderDisabled,
    discoverModels,
    discoverEmbeddingModels,
    discoverPersonalModels,
    discoverPersonalEmbeddingModels,
    startDeviceAuth,
    getDeviceAuthStatus,
    startClaudeAuth,
    submitClaudeAuthCode,
    submitClaudeAuthToken,
    syncClaudeAuthFromCLI,
    type ProviderRecord,
    type ProviderScope,
    type LLMConfig,
    type ProviderCompatibility,
    type ModelCapabilityConfig,
  } from '@/lib/api/providers';
  import {
    listProviderTemplates,
    createProviderTemplate,
    updateProviderTemplate,
    deleteProviderTemplate,
    type ProviderTemplate,
  } from '@/lib/api/provider-templates';
  import type { ProviderTemplateAction } from '@/lib/api/providers';
  import { providerReasoningEfforts } from '@/lib/helper/reasoning';
  import type { ModelCapabilities } from '@/lib/api/gateway';
  import { INPUT_MODALITIES } from '@/lib/helper/attachments';
  const OUTPUT_MODALITIES = ['text', 'image', 'audio', 'video'];
  const MODEL_FEATURES: { key: string; label: string }[] = [
    { key: 'tool_calling', label: 'Tool calling' },
    { key: 'parallel_tool_calls', label: 'Parallel tool calls' },
    { key: 'structured_output', label: 'Structured output' },
    { key: 'temperature', label: 'Temperature' },
    { key: 'web_search', label: 'Web search' },
    { key: 'prompt_caching', label: 'Prompt caching' },
  ];
  import { Plus, Pencil, Trash2, X, Save, ChevronDown, BookOpen, Layers, ExternalLink, RefreshCw, LogIn, FileCode, Copy, Check, KeyRound, DownloadCloud, Power, PowerOff, Boxes, BookmarkPlus } from 'lucide-svelte';
  import { generateYamlSnippet, generateJsonSnippet } from '@/lib/helper/config-snippet';
  import { toggleSort, buildSortParam } from '@/lib/helper/sort';
  import { priceFormFromConfig, priceConfigFromForm, validatePriceForm, setPriceField, type ModelPriceForm } from '@/lib/helper/model-pricing';
  import DataTable from '@/lib/components/DataTable.svelte';
  import SortableHeader, { type SortEntry } from '@/lib/components/SortableHeader.svelte';
  import VirtualProvidersDialog from '@/lib/components/VirtualProvidersDialog.svelte';
  import ProviderQuota from '@/lib/components/ProviderQuota.svelte';
  import FreeTierSetup from '@/lib/components/FreeTierSetup.svelte';
  import { listDeveloperSpaces, type DeveloperSpace } from '@/lib/api/developer-spaces';
  import { isFeatureEnabled } from '@/lib/store/features.svelte';
  import { developerProviderAvailable, developerProviderURLProblem } from '@/lib/helper/developer-provider';

  storeNavbar.title = 'Providers';

  // Keep in sync with service.SupportedProviderTypes (backend factory).
  const PROVIDER_TYPES = [
    'openai',
    'anthropic',
    'azure',
    'bedrock',
    'vertex',
    'vertex-gemini',
    'gemini',
    'cohere',
    'minimax',
    'systemone',
  ] as const;

  // ─── Presets ───

  interface Preset {
    id: string;
    name: string;
    description: string;
    key: string;
    config: Partial<LLMConfig>;
    extraHeaders?: { key: string; value: string }[];
    setupSteps: string[];
    setupLinks?: { label: string; url: string }[];
    notes?: string[];
  }

  const PRESETS: Preset[] = [
    {
      id: 'github-models',
      name: 'GitHub Models',
      description: 'Access models via the GitHub Models marketplace',
      key: 'github-models',
      config: {
        type: 'openai',
        base_url: 'https://models.github.ai/inference/chat/completions',
        model: 'openai/gpt-4.1',
        models: ['openai/gpt-4.1', 'openai/gpt-4o', 'openai/gpt-4o-mini', 'openai/o3-mini', 'openai/o4-mini'],
      },
      extraHeaders: [
        { key: 'Accept', value: 'application/vnd.github+json' },
        { key: 'X-GitHub-Api-Version', value: '2022-11-28' },
      ],
      setupSteps: [
        'Go to github.com/settings/tokens?type=beta to create a Fine-grained Personal Access Token',
        'Click "Generate new token" and set a name (e.g., "at-gateway")',
        'Set an expiration period (recommended: 90 days)',
        'Under "Account permissions", enable "Models: Read"',
        'Click "Generate token" and copy the token (starts with github_pat_)',
        'Paste the token in the API Key field below',
      ],
      setupLinks: [
        { label: 'Create PAT', url: 'https://github.com/settings/tokens?type=beta' },
        { label: 'Model Catalog', url: 'https://github.com/marketplace/models' },
      ],
      notes: [
        'Token must be a Fine-grained PAT (classic tokens do not work)',
        'Rate limits: Free tier ~15 req/min, 150 req/day for standard models',
        'Model names include the vendor prefix (e.g., openai/gpt-4.1)',
      ],
    },
    {
      id: 'github-copilot',
      name: 'GitHub Copilot',
      description: 'Access models via a GitHub Copilot subscription',
      key: 'github-copilot',
      config: {
        type: 'openai',
        auth_type: 'copilot',
        base_url: 'https://api.githubcopilot.com',
        model: 'gpt-4.1',
        models: [
          'gpt-4.1',
          'gpt-5-mini',
          'gpt-5.5',
          'gpt-5.3-codex',
          'claude-haiku-4.5',
          'claude-sonnet-4.6',
          'claude-opus-4.6',
          'gemini-3.1-pro',
          'grok-code-fast-1',
        ],
      },
      setupSteps: [
        'You need GitHub Copilot access: a personal plan (Free, Pro, Pro+) or a seat assigned by an organization',
        'Click "Create" to save the provider configuration',
        'Edit the provider and click "Authorize with GitHub"',
        'A code will appear - copy it and open the GitHub link',
        'Enter the code at github.com/login/device and authorize the application',
        'The provider will be ready to use once authorization completes',
      ],
      setupLinks: [
        { label: 'Copilot Plans', url: 'https://github.com/features/copilot/plans' },
      ],
      notes: [
        'Each model is sent to the API Copilot serves it on: Claude to the Anthropic Messages API, GPT-5 and Codex models to the Responses API, the rest to Chat Completions. The model list from "Fetch" decides',
        'Requests go to the API host of your plan (individual, business or enterprise); a Base URL you change yourself is used as written',
        'Business and Enterprise seats work too: when GitHub refuses the Copilot token exchange, the GitHub token is used directly',
        'Instead of signing in you can paste a fine-grained personal access token with the "Copilot Requests" permission as the API key',
        'After authorizing, use "Fetch" to load the exact model list for your plan (the list below is only a starting point)',
        'Models your organization has not approved are listed but fail at request time until enabled in GitHub Copilot settings',
        'Model names do NOT include the vendor prefix (e.g., gpt-4.1, not openai/gpt-4.1)',
      ],
    },
    {
      id: 'openai-codex-chatgpt',
      name: 'OpenAI Codex (ChatGPT Plus / Pro)',
      description: 'Use Codex through a ChatGPT Plus or Pro subscription',
      key: 'openai-codex',
      config: {
        type: 'openai',
        auth_type: 'chatgpt',
        base_url: 'https://chatgpt.com/backend-api/codex/responses',
        model: 'gpt-6.1-sol',
        models: ['gpt-6.1-sol', 'gpt-6-astra', 'gpt-6-sol', 'gpt-6-luna', 'gpt-5.6-sol', 'gpt-5.6-terra', 'gpt-5.6-luna', 'gpt-5.5'],
      },
      setupSteps: [
        'You need an active ChatGPT Plus or Pro subscription',
        'Click "Create" to save the provider configuration',
        'Edit the provider and click "Authorize with ChatGPT"',
        'Copy the device code, open the ChatGPT authorization link, and sign in',
        'The provider will be ready to use once authorization completes',
      ],
      setupLinks: [
        { label: 'ChatGPT Plans', url: 'https://chatgpt.com/pricing/' },
        { label: 'Codex', url: 'https://openai.com/codex/' },
      ],
      notes: [
        'Uses your ChatGPT Plus or Pro subscription, not a standard OpenAI Platform API account or API billing balance',
        'The chatgpt.com backend endpoint is not a stable public API and may change or stop working without notice',
        'After authorizing, use "Fetch" to load the exact model list for your ChatGPT plan (the list below is only a starting point)',
        'Authorization is completed in your browser and the stored token is managed by the backend',
      ],
    },
    {
      id: 'openai',
      name: 'OpenAI',
      description: 'GPT-4o, GPT-4.1, o3-mini direct from OpenAI',
      key: 'openai',
      config: {
        type: 'openai',
        model: 'gpt-4o',
        models: ['gpt-4o', 'gpt-4o-mini', 'gpt-4.1', 'gpt-4.1-mini', 'gpt-4.1-nano', 'o3-mini'],
      },
      setupSteps: [
        'Go to platform.openai.com and sign in (or create an account)',
        'Navigate to API Keys in the left sidebar',
        'Click "Create new secret key", give it a name, and copy the key',
        'Paste the key (starts with sk-) in the API Key field below',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://platform.openai.com/api-keys' },
        { label: 'Models', url: 'https://platform.openai.com/docs/models' },
        { label: 'Pricing', url: 'https://openai.com/api/pricing/' },
      ],
      notes: [
        'Requires a paid OpenAI API account (separate from ChatGPT Plus subscription)',
        'Base URL is auto-configured - leave the Base URL field empty',
      ],
    },
    {
      id: 'anthropic',
      name: 'Anthropic',
      description: 'Claude Sonnet 4, Haiku 4.5, Opus 4',
      key: 'anthropic',
      config: {
        type: 'anthropic',
        model: 'claude-sonnet-4-20250514',
        models: ['claude-sonnet-4-20250514', 'claude-sonnet-4-5-20250514', 'claude-haiku-4-5-20250620', 'claude-opus-4-20250514'],
      },
      setupSteps: [
        'Go to console.anthropic.com and sign in (or create an account)',
        'Navigate to Settings > API Keys in the left sidebar',
        'Click "Create Key", name it, and copy the key',
        'Paste the key (starts with sk-ant-) in the API Key field below',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://console.anthropic.com/settings/keys' },
        { label: 'Models', url: 'https://docs.anthropic.com/en/docs/about-claude/models' },
        { label: 'Pricing', url: 'https://www.anthropic.com/pricing#anthropic-api' },
      ],
      notes: [
        'Requires a paid Anthropic API account',
        'Base URL is auto-configured - leave the Base URL field empty',
      ],
    },
    {
      id: 'anthropic-claude-code',
      name: 'Anthropic (Claude Pro / Max)',
      description: 'Use your Claude Pro or Max subscription via OAuth — no API account needed',
      key: 'anthropic-claude-code',
      config: {
        type: 'anthropic',
        auth_type: 'claude-code',
        model: 'claude-sonnet-4-5-20250929',
        models: [
          'claude-haiku-4-5',
          'claude-haiku-4-5-20251001',
          'claude-sonnet-4-5',
          'claude-sonnet-4-5-20250929',
          'claude-sonnet-4-6',
          'claude-opus-4-5',
          'claude-opus-4-5-20251101',
          'claude-opus-4-6',
          'claude-opus-4-7',
        ],
      },
      setupSteps: [
        'You need an active Claude Pro or Max subscription (claude.ai)',
        'Click "Create" to save the provider configuration',
        'Edit the provider and click "Authorize with Claude" (or use "Paste Token" / "Sync from CLI" if you have Claude Code installed)',
        'For browser auth: a link will appear - open it, sign in, copy the code, and paste it back',
        'For CLI sync: click "Sync from CLI" to auto-extract tokens from your Claude Code installation',
      ],
      setupLinks: [
        { label: 'Claude Pricing', url: 'https://claude.com/pricing' },
        { label: 'Subscription Models', url: 'https://docs.anthropic.com/en/docs/about-claude/models' },
      ],
      notes: [
        'Requires an active Claude Pro or Max subscription (NOT a separate Anthropic API account)',
        'IMPORTANT: Use full model IDs with date suffixes (e.g. claude-sonnet-4-5-20250929) for stability — bare aliases (claude-sonnet-4-5) work but resolve to the latest snapshot',
        'OAuth tokens are stored encrypted and refreshed automatically (5 min before expiry)',
        'Uses the Claude Code OAuth client — same credentials Claude Code CLI uses',
        'If you have Claude Code CLI installed, "Sync from CLI" is the easiest auth method',
        'Long context (1M) is NOT enabled by default — exceeding 200k tokens errors with "Extra usage required"',
        'Subject to subscription rate limits (5h windows). Heavy automated use may hit limits faster than interactive Claude Code use.',
      ],
    },
    {
      id: 'vertex',
      name: 'Vertex AI',
      description: 'Google Gemini models via Google Cloud Platform',
      key: 'vertex',
      config: {
        type: 'vertex',
        model: 'gemini-2.5-flash',
        models: ['gemini-2.5-flash', 'gemini-2.5-pro', 'gemini-2.0-flash'],
      },
      extraHeaders: [
        { key: 'vertex_project', value: '' },
        { key: 'vertex_region', value: 'us-central1' },
      ],
      setupSteps: [
        'Prerequisites: A Google Cloud project with billing enabled and Vertex AI API enabled',
        'Enable the Vertex AI API at console.cloud.google.com/apis/library/aiplatform.googleapis.com',
        'In the console open IAM & Admin → Service Accounts and create one with the "Vertex AI User" role',
        'Open the service account → Keys → Add key → Create new key → JSON, and download the file',
        'Upload or paste that file into the Service account field below (the project is filled in from it)',
        'Set vertex_region to the region you want; Base URL is derived from the project and region',
        'Leave the API Key field empty — Google Cloud does not use one',
        'Alternative: leave Service account empty to use the server\'s Application Default Credentials (gcloud auth application-default login, or the attached service account on GCE/Cloud Run/GKE)',
      ],
      setupLinks: [
        { label: 'Service Accounts', url: 'https://console.cloud.google.com/iam-admin/serviceaccounts' },
        { label: 'Install gcloud', url: 'https://cloud.google.com/sdk/docs/install' },
        { label: 'Enable Vertex AI', url: 'https://console.cloud.google.com/apis/library/aiplatform.googleapis.com' },
        { label: 'Vertex AI Docs', url: 'https://cloud.google.com/vertex-ai/generative-ai/docs/multimodal/call-gemini-using-openai-library' },
        { label: 'Pricing', url: 'https://cloud.google.com/vertex-ai/generative-ai/pricing' },
      ],
      notes: [
        'No API key — either a service-account key on this provider, or the server\'s Application Default Credentials',
        'A pasted key is encrypted at rest and used only by this provider, so each workspace can have its own Google identity; ADC is shared by the whole installation',
        'Access tokens are fetched and refreshed automatically, through the Proxy configured below — which matters when only the proxy can reach Google',
        'Base URL is optional. Left empty it becomes:',
        '  https://{REGION}-aiplatform.googleapis.com/v1/projects/{PROJECT}/locations/{REGION}/endpoints/openapi/chat/completions',
        'Common locations: us-central1, europe-west4, asia-northeast1',
        'Find your project ID: gcloud config get-value project',
        'Give the service account the "Vertex AI User" (roles/aiplatform.user) role — an owner-level key is more than this needs',
      ],
    },
    {
      id: 'google-ai',
      name: 'Google AI',
      description: 'Google Gemini models with simple API key authentication',
      key: 'google-ai',
      config: {
        type: 'gemini',
        model: 'gemini-2.5-flash',
        models: ['gemini-2.5-flash', 'gemini-2.5-pro', 'gemini-2.0-flash'],
      },
      setupSteps: [
        'Go to aistudio.google.com and sign in with your Google account',
        'Click "Get API key" in the left sidebar',
        'Click "Create API key" and select or create a Google Cloud project',
        'Copy the generated API key (starts with AIza)',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'Get API Key', url: 'https://aistudio.google.com/apikey' },
        { label: 'Model List', url: 'https://ai.google.dev/gemini-api/docs/models/gemini' },
        { label: 'Pricing', url: 'https://ai.google.dev/pricing' },
      ],
      notes: [
        'Much simpler than Vertex AI - no GCP project setup, billing, or gcloud CLI needed',
        'Just an API key from Google AI Studio is all you need',
        'Uses the native Gemini API (generativelanguage.googleapis.com)',
        'Base URL is auto-configured - leave the Base URL field empty',
        'Free tier available with generous rate limits for experimentation',
      ],
    },
    {
      id: 'vertex-gemini',
      name: 'Vertex AI (native Gemini)',
      description: 'Native Gemini API on Vertex — keeps thinking, safety settings, and grounding',
      key: 'vertex-gemini',
      config: {
        type: 'vertex-gemini',
        model: 'gemini-2.5-flash',
        models: ['gemini-2.5-flash', 'gemini-2.5-pro'],
      },
      extraHeaders: [
        { key: 'vertex_project', value: '' },
        { key: 'vertex_region', value: 'us-central1' },
      ],
      setupSteps: [
        'Prerequisites: A Google Cloud project with billing enabled and Vertex AI API enabled',
        'Upload or paste a service-account JSON key in the Service account field below (same key as the "Vertex AI" preset)',
        'vertex_project is filled in from the key; set it by hand if you use ADC instead',
        'Fill the vertex_region extra header with your preferred region (e.g. us-central1)',
        'Leave the API Key and Base URL fields empty',
      ],
      setupLinks: [
        { label: 'Service Accounts', url: 'https://console.cloud.google.com/iam-admin/serviceaccounts' },
        { label: 'Install gcloud', url: 'https://cloud.google.com/sdk/docs/install' },
        { label: 'Enable Vertex AI', url: 'https://console.cloud.google.com/apis/library/aiplatform.googleapis.com' },
        { label: 'Pricing', url: 'https://cloud.google.com/vertex-ai/generative-ai/pricing' },
      ],
      notes: [
        'Uses the NATIVE Gemini API on Vertex (not the OpenAI-compatible endpoint)',
        'Keeps Gemini-only features: thinkingConfig, safetySettings, google search grounding',
        'Requires vertex_project; vertex_region defaults to us-central1',
        'Base URL is derived from the region when left empty',
        'No API key — either a service-account key on this provider, or the server\'s Application Default Credentials',
      ],
    },
    {
      id: 'azure-openai',
      name: 'Azure OpenAI',
      description: 'OpenAI models hosted on Microsoft Azure',
      key: 'azure',
      config: {
        type: 'azure',
        model: 'gpt-4o',
        models: ['gpt-4o', 'gpt-4o-mini', 'gpt-4.1'],
      },
      setupSteps: [
        'Create an Azure OpenAI resource in the Azure portal',
        'Deploy a model (Deployments → Create) and note the deployment name',
        'Copy an API key from the resource "Keys and Endpoint" page',
        'Set the Base URL to the FULL deployment URL including api-version (see notes)',
      ],
      setupLinks: [
        { label: 'Azure Portal', url: 'https://portal.azure.com/' },
        { label: 'Azure OpenAI Docs', url: 'https://learn.microsoft.com/azure/ai-services/openai/' },
      ],
      notes: [
        'Base URL format:',
        '  https://{RESOURCE}.openai.azure.com/openai/deployments/{DEPLOYMENT}/chat/completions?api-version=2024-06-01',
        'The API key is sent as the "api-key" header automatically',
        'Model name should match your Azure deployment name',
      ],
    },
    {
      id: 'bedrock',
      name: 'AWS Bedrock',
      description: 'Claude, Llama, Titan, Mistral and more via the AWS Bedrock Converse API',
      key: 'bedrock',
      config: {
        type: 'bedrock',
        model: 'anthropic.claude-sonnet-4-20250514-v1:0',
        models: ['anthropic.claude-sonnet-4-20250514-v1:0', 'anthropic.claude-3-5-haiku-20241022-v1:0'],
      },
      setupSteps: [
        'Enable model access in the AWS Bedrock console (Model access page)',
        'Create an IAM user/role with bedrock:InvokeModel permission',
        'Put credentials in the API Key field as ACCESS_KEY:SECRET_KEY (or ACCESS_KEY:SECRET_KEY:SESSION_TOKEN)',
        'Optionally set the Base URL to a regional endpoint (e.g. https://bedrock-runtime.eu-west-1.amazonaws.com)',
      ],
      setupLinks: [
        { label: 'Bedrock Console', url: 'https://console.aws.amazon.com/bedrock/' },
        { label: 'Model IDs', url: 'https://docs.aws.amazon.com/bedrock/latest/userguide/models-supported.html' },
        { label: 'Pricing', url: 'https://aws.amazon.com/bedrock/pricing/' },
      ],
      notes: [
        'Credentials can also come from AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY env vars',
        'Region is derived from the Base URL host or the AWS_REGION env var',
        'Uses the unified Converse API — one provider for all Bedrock model families',
        'Streaming is simulated (the Converse response is fake-streamed)',
      ],
    },
    {
      id: 'cohere',
      name: 'Cohere',
      description: 'Command models plus first-party embeddings and rerank',
      key: 'cohere',
      config: {
        type: 'cohere',
        model: 'command-a-03-2025',
        models: ['command-a-03-2025', 'command-a-reasoning-08-2025', 'command-r-plus-08-2024', 'command-r-08-2024'],
      },
      setupSteps: [
        'Go to dashboard.cohere.com and sign in (or create an account)',
        'Open the API Keys page and create a key',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://dashboard.cohere.com/api-keys' },
        { label: 'Models', url: 'https://docs.cohere.com/docs/models' },
        { label: 'Pricing', url: 'https://cohere.com/pricing' },
      ],
      notes: [
        'The only provider with first-party rerank support (/gateway/v1/rerank)',
        'Also serves embeddings (embed-v4.0 family) via /gateway/v1/embeddings',
        'Streaming is simulated (the chat response is fake-streamed)',
        'command-a-reasoning-08-2025 supports thinking; use thinking.type and thinking.budget_tokens to control it',
      ],
    },
    {
      id: 'laya',
      name: 'Laya / System 1 decisions',
      description: 'Self-hosted Laya (laya-serve) or TypeSafe Jev: typed decisions, not chat',
      key: 'laya',
      config: {
        type: 'systemone',
        base_url: 'http://localhost:8000',
        model: 'auto',
        models: ['auto', 'english', 'multilingual', 'typed-decisions'],
      },
      setupSteps: [
        'Run the decision service where it has CPU/GPU: pip install "laya[serve]" then LAYA_API_KEY=<secret> laya-serve',
        'Set the Base URL to the service root (e.g. http://laya:8000); AT calls POST /v1/systemone',
        'Paste the LAYA_API_KEY value in the API Key field (leave empty only for a service on a private network)',
        'For the hosted TypeSafe Jev API, use its base URL and key instead',
      ],
      setupLinks: [
        { label: 'Laya model card', url: 'https://huggingface.co/convaiinnovations/laya' },
        { label: 'laya-serve', url: 'https://github.com/NandhaKishorM/laya#self-hosting-http-server-jev-compatible' },
      ],
      notes: [
        'Decision models do not chat: they answer choice / score / yes-no questions via /gateway/v1/decisions, the workflow Decision node and the decide tool',
        'They are not listed in chat model pickers',
        '"auto" lets the service pick the English or multilingual checkpoint per request',
        'Fine-tune and calibrate on your own data before trusting probabilities; base checkpoints are weak zero-shot on domain decisions',
        'laya-serve binds 0.0.0.0 without authentication unless LAYA_API_KEY is set',
      ],
    },
    {
      id: 'groq',
      name: 'Groq',
      description: 'Fast OpenAI-compatible inference for GPT-OSS reasoning models',
      key: 'groq',
      config: {
        type: 'openai',
        base_url: 'https://api.groq.com/openai/v1/chat/completions',
        model: 'openai/gpt-oss-120b',
        models: ['openai/gpt-oss-120b', 'openai/gpt-oss-20b'],
      },
      setupSteps: [
        'Go to console.groq.com and sign in (or create a free account)',
        'Navigate to API Keys in the left sidebar',
        'Click "Create API Key", name it, and copy the key',
        'Paste the key (starts with gsk_) in the API Key field below',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://console.groq.com/keys' },
        { label: 'Models', url: 'https://console.groq.com/docs/models' },
      ],
      notes: [
        'Groq has a generous free tier for experimentation',
        'Known for extremely fast inference speeds (LPU hardware)',
        'Legacy Llama 3.1, Llama 3.3 and Mixtral model IDs have been retired; Fetch models for your current catalog',
      ],
    },
    {
      id: 'cerebras',
      name: 'Cerebras',
      description: 'Fast OpenAI-compatible inference for open-weight models',
      key: 'cerebras',
      config: {
        type: 'openai',
        base_url: 'https://api.cerebras.ai/v1/chat/completions',
        model: 'gpt-oss-120b',
        models: ['gpt-oss-120b'],
      },
      setupSteps: [
        'Sign in to cloud.cerebras.ai and create an API key',
        'Paste the key in the API Key field below',
        'Use Fetch models to load the models available to your account',
      ],
      setupLinks: [
        { label: 'Console', url: 'https://cloud.cerebras.ai/' },
        { label: 'OpenAI compatibility', url: 'https://inference-docs.cerebras.ai/resources/openai' },
      ],
      notes: [
        'Uses the standard openai provider type; no separate adapter is required',
        'GPT-OSS supports low, medium and high reasoning effort',
        'Model availability and limits depend on your account',
      ],
    },
    {
      id: 'baseten',
      name: 'Baseten',
      description: 'Hosted Model APIs for open-weight models (GLM, Kimi, DeepSeek, GPT-OSS)',
      key: 'baseten',
      config: {
        type: 'openai',
        base_url: 'https://inference.baseten.co/v1/chat/completions',
        model: 'zai-org/GLM-5.3',
        models: [
          'zai-org/GLM-5.3',
          'moonshotai/Kimi-K3',
          'deepseek-ai/DeepSeek-V4.1-Flash',
          'deepseek-ai/DeepSeek-V4-Pro-0813',
          'openai/gpt-oss-120b',
        ],
      },
      setupSteps: [
        'Sign in to app.baseten.co (or create an account)',
        'Open Settings → API Keys and create a key',
        'Paste the key in the API Key field below',
        'Use Fetch models to load the current Model APIs catalog',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://app.baseten.co/settings/api_keys' },
        { label: 'Models', url: 'https://docs.baseten.co/development/model-apis/overview' },
        { label: 'Pricing', url: 'https://docs.baseten.co/inference/model-apis/pricing-and-limits' },
      ],
      notes: [
        'Uses the standard openai provider type; no separate adapter is required',
        'Model names are Hugging Face-style slugs (e.g. zai-org/GLM-5.3)',
        'Fast variants (e.g. zai-org/GLM-5.3-Fast) use separate pricing and rate limits',
        'For a dedicated deployment, set the Base URL to that deployment\'s OpenAI-compatible endpoint',
      ],
    },
    {
      id: 'ollama',
      name: 'Ollama',
      description: 'Run models locally on your machine - completely free',
      key: 'ollama',
      config: {
        type: 'openai',
        base_url: 'http://localhost:11434/v1/chat/completions',
        model: 'llama3.2',
      },
      setupSteps: [
        'Install Ollama from ollama.com/download',
        'Run: ollama pull llama3.2 (or any model from the library)',
        'Ollama starts automatically after install and listens on port 11434',
        'No API key is needed - leave the API Key field empty',
      ],
      setupLinks: [
        { label: 'Install Ollama', url: 'https://ollama.com/download' },
        { label: 'Model Library', url: 'https://ollama.com/library' },
      ],
      notes: [
        'Completely free and private - runs entirely on your machine',
        'No account or API key needed',
        'Default port is 11434 - change the Base URL if you use a different port',
        'If Ollama is running on a different machine, replace localhost with the IP/hostname',
      ],
    },
    {
      id: 'ollama-cloud',
      name: 'Ollama Cloud',
      description: 'Run large open-weight models on Ollama\'s hosted cloud (gpt-oss, kimi-k2, qwen3-coder)',
      key: 'ollama-cloud',
      config: {
        type: 'openai',
        base_url: 'https://ollama.com/v1/chat/completions',
        model: 'gpt-oss:120b',
        models: [
          'gpt-oss:120b',
          'gpt-oss:20b',
          'kimi-k2:1t',
          'qwen3-coder:480b',
          'deepseek-v3.1:671b',
        ],
      },
      setupSteps: [
        'Sign up at ollama.com (free) or run "ollama signin" in the CLI',
        'Go to ollama.com/settings/keys and create an API key',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'Sign Up', url: 'https://ollama.com/signup' },
        { label: 'API Keys', url: 'https://ollama.com/settings/keys' },
        { label: 'Cloud Models', url: 'https://ollama.com/search?c=cloud' },
        { label: 'Cloud Docs', url: 'https://docs.ollama.com/cloud' },
      ],
      notes: [
        'OpenAI-compatible endpoint at ollama.com/v1 — uses the standard openai provider type',
        'Model names use the Ollama tag format (e.g. gpt-oss:120b, not gpt-oss-120b)',
        'Lets you run large open-weight models without local GPU',
        'For local Ollama (free, on-machine), use the separate "Ollama" preset',
        'Requires an Ollama account with cloud access enabled',
      ],
    },
    {
      id: 'minimax',
      name: 'MiniMax',
      description: 'MiniMax M2.7 with image generation and text-to-speech',
      key: 'minimax',
      config: {
        type: 'minimax',
        model: 'MiniMax-M2.7',
        models: ['MiniMax-M2.7', 'MiniMax-M2.7-highspeed', 'MiniMax-M2.5', 'MiniMax-M2.5-highspeed'],
      },
      setupSteps: [
        'Go to platform.minimax.io and sign in (or create an account)',
        'Navigate to the API Keys page in the console',
        'Create a new API key and copy it',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'Console', url: 'https://platform.minimax.io/user-center/basic-information/interface-key' },
        { label: 'Docs', url: 'https://platform.minimaxi.com/document/introduction' },
        { label: 'Pricing', url: 'https://platform.minimaxi.com/document/Price%20Description' },
      ],
      notes: [
        'Uses the dedicated minimax provider type for full feature support',
        'Chat is OpenAI-compatible (204k context window)',
        'Supports image generation (image-01 model) in workflow nodes',
        'Supports text-to-speech (speech-2.8-hd, 300+ voices) in workflow nodes',
        'Base URL is auto-configured - leave the Base URL field empty',
        'Note: Temperature must be in the range (0, 1] — sending 0 will error',
      ],
    },
    {
      id: 'opencode-go',
      name: 'OpenCode Go',
      description: 'Curated open coding models via OpenCode Go subscription (GLM, Kimi, DeepSeek, MiMo, LongCat)',
      key: 'opencode-go',
      config: {
        type: 'openai',
        base_url: 'https://opencode.ai/inference/go/openai/v1/chat/completions',
        model: 'glm-5.3',
        models: [
          'glm-5.3',
          'glm-5.3-flash',
          'glm-5.2',
          'kimi-k3',
          'kimi-k2.7-code',
          'deepseek-v4.1-flash',
          'deepseek-v4-pro',
          'mimo-v2.6-pro',
          'mimo-v2.6-flash',
          'mimo-v2.5-pro',
          'mimo-v2.5',
          'longcat-2.0',
          'longcat-2.5-preview-free',
          'hy4-preview',
          'hy3',
          'space-bunny',
          'step-5-preview',
          'beam-free',
        ],
      },
      setupSteps: [
        'Sign in to the OpenCode Console at opencode.ai/console',
        'Subscribe to Go or Go Plus and add billing details',
        'Copy your API key from the console',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'Console', url: 'https://opencode.ai/console' },
        { label: 'Go Docs', url: 'https://opencode.ai/docs/go/' },
        { label: 'Endpoints', url: 'https://opencode.ai/docs/go/#endpoints' },
      ],
      notes: [
        'Chat Completions endpoint — only models listed for /openai/v1/chat/completions in the Go docs work here',
        'Grok, GPT Luna and Muse Spark are served only through the Responses API, which this provider type does not call',
        'MiniMax, Qwen and Claude Haiku use the separate "OpenCode Go (Anthropic)" preset — same API key',
        'AT sends x-opencode-session per conversation and its own User-Agent automatically',
        'Go subscriptions are for single-member workspaces',
        'Usage limits are dollar-based per model (5-hour 20%, weekly 50%, monthly 100%)',
      ],
    },
    {
      id: 'opencode-go-minimax',
      name: 'OpenCode Go (Anthropic)',
      description: 'MiniMax, Qwen and Claude Haiku via your OpenCode Go subscription',
      key: 'opencode-go-anthropic',
      config: {
        type: 'anthropic',
        base_url: 'https://opencode.ai/inference/go/anthropic',
        model: 'minimax-m3',
        models: [
          'minimax-m3',
          'qwen3.8-max',
          'qwen3.8-flash',
          'qwen3.7-plus',
          'claude-haiku-5-5',
        ],
      },
      setupSteps: [
        'Use the same OpenCode Go subscription as the main OpenCode Go preset',
        'Copy your API key from the OpenCode Console',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'Console', url: 'https://opencode.ai/console' },
        { label: 'Go Endpoints', url: 'https://opencode.ai/docs/go/#endpoints' },
      ],
      notes: [
        'Uses the anthropic provider type because these models are served in Anthropic Messages format at /v1/messages',
        'Same API key as the main OpenCode Go preset — no separate subscription needed',
        'AT sends x-opencode-session per conversation and its own User-Agent automatically',
      ],
    },
    {
      id: 'deepseek',
      name: 'DeepSeek',
      description: 'DeepSeek Flash and V4 Pro with configurable thinking',
      key: 'deepseek',
      config: {
        type: 'openai',
        base_url: 'https://api.deepseek.com/chat/completions',
        model: 'deepseek-flash',
        models: ['deepseek-flash', 'deepseek-v4-pro'],
      },
      setupSteps: [
        'Go to platform.deepseek.com and sign in',
        'Navigate to API Keys',
        'Create a new API key and copy it',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://platform.deepseek.com/api_keys' },
        { label: 'Docs', url: 'https://api-docs.deepseek.com/' },
      ],
      notes: [
        'Use Fetch models for the current catalog; existing saved model names are not rewritten',
        'Flash and V4 Pro support low, high and max reasoning effort',
        'Use extra_body.thinking with type enabled or disabled to control thinking mode',
      ],
    },
    {
      id: 'xai',
      name: 'xAI (Grok)',
      description: 'Grok models from xAI — fast, competitive on coding and reasoning',
      key: 'xai',
      config: {
        type: 'openai',
        base_url: 'https://api.x.ai/v1/chat/completions',
        model: 'grok-4',
        models: ['grok-4', 'grok-4-fast', 'grok-4-fast-reasoning', 'grok-3', 'grok-3-mini', 'grok-code-fast-1'],
      },
      setupSteps: [
        'Go to console.x.ai and sign in (or create an account)',
        'Navigate to API Keys',
        'Click "Create API Key", name it, and copy the key',
        'Paste the key (starts with xai-) in the API Key field below',
      ],
      setupLinks: [
        { label: 'Console', url: 'https://console.x.ai/' },
        { label: 'API Docs', url: 'https://docs.x.ai/' },
        { label: 'Pricing', url: 'https://docs.x.ai/docs/models' },
      ],
      notes: [
        'OpenAI-compatible — uses the standard openai provider type',
        'grok-code-fast-1 is the cheapest tier and well-suited as a fallback for coding tasks',
        'grok-4-fast variants are tuned for low latency; grok-4 has a larger reasoning budget',
      ],
    },
    {
      id: 'mistral',
      name: 'Mistral AI',
      description: 'EU-hosted Mistral models — Large, Codestral, Pixtral',
      key: 'mistral',
      config: {
        type: 'openai',
        base_url: 'https://api.mistral.ai/v1/chat/completions',
        model: 'mistral-large-latest',
        models: [
          'mistral-large-latest',
          'mistral-medium-latest',
          'mistral-small-latest',
          'codestral-latest',
          'pixtral-large-latest',
          'ministral-8b-latest',
          'ministral-3b-latest',
        ],
      },
      setupSteps: [
        'Go to console.mistral.ai and sign in (or create an account)',
        'Navigate to API Keys',
        'Click "Create new key", name it, and copy the key',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://console.mistral.ai/api-keys/' },
        { label: 'Models', url: 'https://docs.mistral.ai/getting-started/models/models_overview/' },
        { label: 'Pricing', url: 'https://mistral.ai/technology/#pricing' },
      ],
      notes: [
        'OpenAI-compatible endpoint',
        'EU-hosted — useful when data residency in the EU is a requirement',
        'codestral-latest is tuned specifically for code completion / fill-in-the-middle',
        'pixtral-large supports vision input',
      ],
    },
    {
      id: 'qwen-dashscope',
      name: 'Qwen (Alibaba DashScope)',
      description: 'Qwen3 models via Alibaba DashScope international endpoint',
      key: 'qwen-dashscope',
      config: {
        type: 'openai',
        base_url: 'https://dashscope-intl.aliyuncs.com/compatible-mode/v1/chat/completions',
        model: 'qwen3-max',
        models: [
          'qwen3-max',
          'qwen3-plus',
          'qwen3-flash',
          'qwen3-coder-plus',
          'qwen3-coder-flash',
          'qwen3-vl-plus',
        ],
      },
      setupSteps: [
        'Sign up at dashscope.console.aliyun.com (international) — international endpoint, no Chinese phone needed',
        'Navigate to "API Key Management"',
        'Click "Create API Key" and copy the key (starts with sk-)',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'Console (Intl)', url: 'https://dashscope.console.aliyun.com/' },
        { label: 'API Docs', url: 'https://www.alibabacloud.com/help/en/model-studio/developer-reference/use-qwen-by-calling-api' },
        { label: 'Pricing', url: 'https://www.alibabacloud.com/help/en/model-studio/billing-for-model-studio' },
      ],
      notes: [
        'OpenAI-compatible endpoint via DashScope "compatible-mode"',
        'Use the international endpoint (dashscope-intl.aliyuncs.com) unless you have a Chinese mainland account',
        'qwen3-coder-* models are tuned for code; qwen3-max is the largest general model',
        'qwen3-vl-plus supports vision',
        'Domestic endpoint is dashscope.aliyuncs.com (requires Chinese mainland account)',
      ],
    },
    {
      id: 'kimi-moonshot',
      name: 'Kimi (Moonshot AI)',
      description: 'Kimi K2 — long context (256k+), strong on coding',
      key: 'kimi-moonshot',
      config: {
        type: 'openai',
        base_url: 'https://api.moonshot.ai/v1/chat/completions',
        model: 'kimi-k2-0905-preview',
        models: [
          'kimi-k2-0905-preview',
          'kimi-k2-turbo-preview',
          'moonshot-v1-128k',
          'moonshot-v1-32k',
          'moonshot-v1-8k',
        ],
      },
      setupSteps: [
        'Go to platform.moonshot.ai and sign in (or create an account)',
        'Navigate to API Keys',
        'Click "Create API Key", name it, and copy the key',
        'Paste the key (starts with sk-) in the API Key field below',
      ],
      setupLinks: [
        { label: 'Platform (Intl)', url: 'https://platform.moonshot.ai/' },
        { label: 'Docs', url: 'https://platform.moonshot.ai/docs/' },
      ],
      notes: [
        'OpenAI-compatible endpoint',
        'Use the international endpoint (api.moonshot.ai) unless you have a Chinese mainland account',
        'kimi-k2-* models support 256k+ context and are competitive on coding benchmarks',
        'Domestic endpoint is api.moonshot.cn (requires Chinese mainland account)',
      ],
    },
    {
      id: 'zai-glm',
      name: 'Z.ai (Zhipu / GLM)',
      description: 'GLM-5 family — coding and general models from Zhipu AI',
      key: 'zai-glm',
      config: {
        type: 'openai',
        base_url: 'https://api.z.ai/api/paas/v4/chat/completions',
        model: 'glm-5.1',
        models: [
          'glm-5.1',
          'glm-5.1-air',
          'glm-5',
          'glm-5-air',
          'glm-4-plus',
          'glm-4-flash',
        ],
      },
      setupSteps: [
        'Go to z.ai and sign in (or create an account)',
        'Navigate to the API Keys section',
        'Create a new API Key and copy it',
        'Paste the key in the API Key field below',
      ],
      setupLinks: [
        { label: 'Z.ai Platform', url: 'https://z.ai/' },
        { label: 'API Docs', url: 'https://docs.z.ai/' },
        { label: 'GLM Coding Plan', url: 'https://docs.z.ai/devpack/overview' },
      ],
      notes: [
        'OpenAI-compatible endpoint via the international Z.ai gateway',
        'glm-5.1 is the flagship; glm-5.1-air is the cheap fast tier',
        'glm-4-flash has a generous free tier on the international endpoint',
        'For the GLM Coding Plan subscription, use the separate "Z.ai (GLM Coding Plan)" preset — same API key, different endpoint',
        'Domestic endpoint is open.bigmodel.cn (requires Chinese mainland account)',
      ],
    },
    {
      id: 'zai-glm-coding',
      name: 'Z.ai (GLM Coding Plan)',
      description: 'GLM Coding Plan subscription via Z.ai\'s Anthropic-compatible endpoint',
      key: 'zai-glm-coding',
      config: {
        type: 'anthropic',
        base_url: 'https://api.z.ai/api/anthropic',
        model: 'glm-5.1',
        models: [
          'glm-5.1',
          'glm-5-turbo',
          'glm-4.7',
          'glm-4.5-air',
        ],
      },
      setupSteps: [
        'Subscribe to the GLM Coding Plan at z.ai/subscribe (Lite ~$18/mo, Pro, or Max)',
        'Get an API Key from z.ai/manage-apikey/apikey-list',
        'Paste the key in the API Key field below — same key used by the standard Z.ai preset',
        'Use the Anthropic provider type (this preset auto-selects it)',
      ],
      setupLinks: [
        { label: 'Subscribe', url: 'https://z.ai/subscribe' },
        { label: 'API Keys', url: 'https://z.ai/manage-apikey/apikey-list' },
        { label: 'Coding Plan Docs', url: 'https://docs.z.ai/devpack/overview' },
        { label: 'Usage Statistics', url: 'https://z.ai/manage-apikey/subscription' },
      ],
      notes: [
        'Uses the anthropic provider type — Z.ai exposes the Coding Plan via /api/anthropic/v1/messages',
        'Coding Plan is metered separately from pay-per-token API usage (5h windows + weekly cap)',
        'Lite ~80 prompts/5h, Pro ~400, Max ~1600 (one prompt ≈ 15-20 model invocations)',
        'GLM-5.1 / GLM-5-Turbo consume 3x quota during peak hours (14:00-18:00 UTC+8); use GLM-4.7 for routine work',
        'Same API key as the standard "Z.ai (Zhipu / GLM)" preset — no separate key needed',
        'Z.ai\'s ToS restricts Coding Plan use to officially supported tools — automated routing through AT may be flagged',
      ],
    },
    {
      id: 'openrouter',
      name: 'OpenRouter',
      description: '500+ models from every major provider through one key',
      key: 'openrouter',
      config: {
        type: 'openai',
        base_url: 'https://openrouter.ai/api/v1/chat/completions',
        model: 'openai/gpt-4o',
        models: [
          'openai/gpt-4o',
          'openai/gpt-4o-mini',
          'anthropic/claude-sonnet-4',
          'anthropic/claude-haiku-4',
          'google/gemini-2.5-pro',
          'google/gemini-2.5-flash',
          'meta-llama/llama-3.3-70b-instruct',
          'mistralai/mistral-large',
          'deepseek/deepseek-chat',
          'x-ai/grok-4',
        ],
      },
      extraHeaders: [
        { key: 'HTTP-Referer', value: 'https://github.com/rakunlabs/at' },
        { key: 'X-Title', value: 'AT Gateway' },
      ],
      setupSteps: [
        'Go to openrouter.ai and sign in with Google / GitHub / email',
        'Navigate to Keys',
        'Click "Create Key", name it, and copy the key (starts with sk-or-)',
        'Paste the key in the API Key field below',
        'Add credit to your OpenRouter balance (pay-as-you-go) or use the free tier',
      ],
      setupLinks: [
        { label: 'API Keys', url: 'https://openrouter.ai/keys' },
        { label: 'Models', url: 'https://openrouter.ai/models' },
        { label: 'Docs', url: 'https://openrouter.ai/docs/' },
      ],
      notes: [
        'OpenAI-compatible — model names use the form "vendor/model" (e.g. anthropic/claude-sonnet-4)',
        'Useful as a backup for niche models you do not want to set up directly',
        'OpenRouter adds a small markup on top of native pricing',
        'Some models are free-tier; many require credit',
        'HTTP-Referer + X-Title headers identify your app on the OpenRouter dashboard',
      ],
    },
    {
      id: 'lmstudio',
      name: 'LM Studio',
      description: 'Run open-weight models locally with the LM Studio desktop app',
      key: 'lmstudio',
      config: {
        type: 'openai',
        base_url: 'http://localhost:1234/v1/chat/completions',
        model: 'local-model',
      },
      setupSteps: [
        'Install LM Studio from lmstudio.ai',
        'Open LM Studio and download a model from the "Discover" tab',
        'Switch to the "Developer" tab and click "Start Server" (default port 1234)',
        'No API key needed — leave the API Key field empty',
        'Set the model name to whatever your loaded model identifier is (or use "local-model" as a placeholder)',
      ],
      setupLinks: [
        { label: 'Install LM Studio', url: 'https://lmstudio.ai/' },
        { label: 'Server Docs', url: 'https://lmstudio.ai/docs/api/server' },
      ],
      notes: [
        'Completely free and private — runs entirely on your machine',
        'OpenAI-compatible API exposed by LM Studio\'s built-in server',
        'Default port is 1234 — change the Base URL if you use a different port',
        'If LM Studio is on another machine, replace localhost with the IP/hostname',
        'For CLI/headless setups, prefer the Ollama preset instead',
      ],
    },
  ];

  // ─── State ───

  let providers = $state<ProviderRecord[]>([]);
  let loading = $state(true);
  let providerView = $state<'personal' | 'workspace'>(can('personal_providers.manage') ? 'personal' : 'workspace');
  let canManagePersonal = $derived(can('personal_providers.manage'));
  let canManageWorkspace = $derived(can('providers.write') && can('credentials.manage'));
  let canManageVirtual = $derived(can('providers.write'));
  let canManageGlobal = $derived(isNativeAdmin() && workspaceState.access?.workspace_id === 'legacy-default');
  
  // Pagination
  let offset = $state(0);
  let limit = $state(25);
  let total = $state(0);

  // Search & Sort
  let searchQuery = $state('');
  let sorts = $state<SortEntry[]>([]);

  let showForm = $state(false);
  let showPresets = $state(false);
  let showVirtualProviders = $state(false);
  let editingKey = $state<string | null>(null);
  let editingPersonalId = $state<string | null>(null);
  // Template link of the provider in the form. A new provider made from a
  // template follows it unless the person turns that off.
  let formTemplateId = $state('');
  let formTemplateOverrides = $state<string[]>([]);
  let formTemplateVersion = $state('');
  let formTemplateAction = $state<ProviderTemplateAction>('');
  let deleteConfirm = $state<string | null>(null);
  let activePreset = $state<Preset | null>(null);
  // Templates defined by administrators (workspace or installation-wide).
  let templates = $state<ProviderTemplate[]>([]);
  let linkedTemplate = $derived(templates.find((t) => t.id === formTemplateId) ?? null);
  let templatesLoading = $state(false);
  let activeTemplate = $state<ProviderTemplate | null>(null);
  let canManageTemplates = $derived(can('providers.write') || isNativeAdmin());
  let templateDialog = $state<{ name: string; description: string; global: boolean; updateId: string } | null>(null);
  let templateSaving = $state(false);
  let templateDeleteConfirm = $state<string | null>(null);
  // Per-row in-flight guard for the availability toggle.
  let changingDisabled = $state<Record<string, boolean>>({});

  // Config viewer state
  let configViewProvider = $state<ProviderRecord | null>(null);
  let modelsViewProvider = $state<ProviderRecord | null>(null);
  let configFormat = $state<'yaml' | 'json'>('yaml');
  let configCopied = $state(false);

  // Form fields
  let formKey = $state('');
  let formType = $state<string>('openai');
  let formScope = $state<ProviderScope>('personal');
  let formDisabled = $state(false);
  let formApiKey = $state('');
  let formBaseUrl = $state('');
  let formModel = $state('');
  let formModels = $state<string[]>([]);
  let newModelInput = $state('');
  let formModelLimits = $state<Record<string, { context: string; output: string }>>({});
  let showModelLimitsSection = $state(false);
  let formModelPricing = $state<Record<string, ModelPriceForm>>({});
  let showModelPricingSection = $state(false);
  /** Per-model override being edited; a model absent here is fully automatic. */
  let formModelCapabilities = $state<Record<string, ModelCapabilityConfig>>({});
  /** Detected (automatic) capabilities of the record being edited, for display. */
  let detectedCapabilities = $state<Record<string, ModelCapabilities>>({});
  /** Which model rows are expanded. */
  let openCapabilityModel = $state<string | null>(null);
  let showModelCapabilitiesSection = $state(false);
  let reasoningLevelsForType = $derived(providerReasoningEfforts(formType));
  let formEmbeddingModels = $state<string[]>([]);
  let newEmbeddingModelInput = $state('');
  let formEmbeddingMaxInputs = $state('');
  let formAuthType = $state('');
  let formProxy = $state('');
  let formInsecureSkipVerify = $state(false);
  /** Personal OpenAI-compatible providers may run inside one of the account's Developer Spaces ('' = over the network). */
  let formDeveloperSpace = $state('');
  let developerSpaces = $state<DeveloperSpace[]>([]);
  let developerSpacesLoaded = false;
  let developerSpaceAllowed = $derived(developerProviderAvailable({ type: formType, authType: formAuthType, personal: !!editingPersonalId || formScope === 'personal', featureOn: isFeatureEnabled('developer_spaces') }));
  let developerSpaceURLProblem = $derived(formDeveloperSpace ? developerProviderURLProblem(formBaseUrl) : '');
  $effect(() => {
    if (!developerSpaceAllowed || developerSpacesLoaded) return;
    developerSpacesLoaded = true;
    listDeveloperSpaces().then(spaces => { developerSpaces = spaces; }).catch(() => { /* the picker stays empty */ });
  });
  // Compatibility: booleans are tri-state selects ('' = default).
  let formCompat = $state(emptyCompat());
  function emptyCompat() {
    return { cache_format: '', cache_ttl: '', reasoning_field: '', require_reasoning: '', max_tokens_field: '', stream_usage: '', prompt_cache_key: '', require_assistant_after_tool: '', wire_api: '', web_search: '' };
  }
  function triState(v: boolean | undefined): string { return v === undefined ? '' : v ? 'on' : 'off'; }
  function compatFromForm(): ProviderCompatibility | undefined {
    const c: ProviderCompatibility = {};
    const openaiKey = formType === 'openai' && !formAuthType;
    if ((openaiKey || formType === 'anthropic') && formCompat.cache_ttl) c.cache_ttl = formCompat.cache_ttl as ProviderCompatibility['cache_ttl'];
    if (formType === 'anthropic' && !formAuthType && formCompat.web_search) c.web_search = formCompat.web_search as ProviderCompatibility['web_search'];
    if (openaiKey) {
      if (formCompat.cache_format === 'anthropic') c.cache_format = 'anthropic';
      if (formCompat.reasoning_field.trim()) c.reasoning_field = formCompat.reasoning_field.trim();
      if (formCompat.max_tokens_field) c.max_tokens_field = formCompat.max_tokens_field as ProviderCompatibility['max_tokens_field'];
      if (formCompat.wire_api) c.wire_api = formCompat.wire_api as ProviderCompatibility['wire_api'];
      for (const k of ['require_reasoning', 'stream_usage', 'prompt_cache_key', 'require_assistant_after_tool'] as const) {
        if (formCompat[k]) c[k] = formCompat[k] === 'on';
      }
    }
    return Object.keys(c).length ? c : undefined;
  }
  let showCompatSection = $state(false);
  let formHasStoredKey = $state(false);
  let formExtraHeaders = $state<{ key: string; value: string }[]>([]);

  // ─── Google service-account credentials (vertex / vertex-gemini) ───
  // formCredentialsJSON holds a newly pasted or uploaded key only. A stored one
  // reads back as the "***" sentinel, so it is tracked as a boolean and the
  // textarea stays empty — submitting the sentinel would store it as the key.
  let formCredentialsJSON = $state('');
  let formHasStoredCredentials = $state(false);
  let clearStoredCredentials = $state(false);
  let credentialsError = $state('');
  let credentialsFileInput = $state<HTMLInputElement | null>(null);
  const isVertexType = $derived(formType === 'vertex' || formType === 'vertex-gemini');
  let discoveringModels = $state(false);
  let discoveringEmbeddingModels = $state(false);

  // Rate limit fields. Empty string = unlimited / use default.
  let formRateLimitRPM = $state('');
  let formQuota = $state<NonNullable<LLMConfig['quota']>>({});
  let formFreeTier = $state('');
  let formRateLimitITPM = $state('');
  let formRateLimitMaxConcurrent = $state('');
  let formRateLimitWaitTimeoutMs = $state('');
  let formRateLimitRetryAfterCapMs = $state('');
  let showRateLimitSection = $state(false);
  let modelLimitModels = $derived(
    [...new Set((formModels.length > 0 ? formModels : [formModel]).map((model) => model.trim()))].filter(Boolean),
  );
  let pricedModels = $derived(
    [...new Set([...modelLimitModels, ...formEmbeddingModels.map((model) => model.trim())])].filter(Boolean),
  );

  // Device auth state (subscription-backed provider device flows)
  let deviceAuthPending = $state(false);
  let deviceAuthCode = $state('');
  let deviceAuthURI = $state('');
  let deviceAuthInterval = $state(5);
  let deviceAuthPolling = $state(false);
  let deviceAuthTimer = $state<ReturnType<typeof setInterval> | null>(null);

  // Claude auth state (Anthropic OAuth Authorization Code + PKCE)
  let claudeAuthPending = $state(false);
  let claudeAuthURL = $state('');
  let claudeAuthCode = $state('');
  let claudeAuthSubmitting = $state(false);

  // Claude auth token paste state
  let claudeTokenMode = $state(false);
  let claudeTokenAccess = $state('');
  let claudeTokenRefresh = $state('');
  let claudeTokenSubmitting = $state(false);

  // Claude auth sync state
  let claudeSyncing = $state(false);

  // ─── Load ───

  async function load() {
    loading = true;
    try {
      const params: any = { _offset: offset, _limit: limit };
      if (searchQuery) params['key[like]'] = `%${searchQuery}%`;
      const sortParam = buildSortParam(sorts);
      if (sortParam) params._sort = sortParam;
      const res = providerView === 'personal'
        ? await listPersonalProviders(params)
        : await listProviders(params);
      providers = res.data || [];
      total = res.meta?.total || 0;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to load providers', 'alert');
    } finally {
      loading = false;
    }
  }

  function switchProviderView(view: 'personal' | 'workspace') {
    if (view === 'personal' && !canManagePersonal) return;
    providerView = view;
    offset = 0;
    searchQuery = '';
    sorts = [];
    void load();
  }

  function handleSearch(value: string) {
    searchQuery = value;
    offset = 0;
    load();
  }

  function handleSort(field: string, multiSort: boolean) {
    sorts = toggleSort(sorts, field, multiSort);
    offset = 0;
    load();
  }

  load();

  // ─── Form ───

  function resetForm() {
    stopDeviceAuthPolling();
    resetClaudeAuth();
    formKey = '';
    formType = 'openai';
    formScope = canManagePersonal ? 'personal' : 'workspace';
    formDisabled = false;
    formApiKey = '';
    formBaseUrl = '';
    formModel = '';
    formModels = [];
    newModelInput = '';
    formModelLimits = {};
    showModelLimitsSection = false;
    formModelPricing = {};
    showModelPricingSection = false;
    formModelCapabilities = {};
    detectedCapabilities = {};
    openCapabilityModel = null;
    showModelCapabilitiesSection = false;
    formEmbeddingModels = [];
    newEmbeddingModelInput = '';
    formEmbeddingMaxInputs = '';
    formAuthType = '';
    formProxy = '';
    formInsecureSkipVerify = false;
    formDeveloperSpace = '';
    formCompat = emptyCompat();
    showCompatSection = false;
    formHasStoredKey = false;
    formExtraHeaders = [];
    formCredentialsJSON = '';
    formHasStoredCredentials = false;
    clearStoredCredentials = false;
    credentialsError = '';
    if (credentialsFileInput) credentialsFileInput.value = '';
    formRateLimitRPM = '';
    formQuota = {};
    formFreeTier = '';
    formRateLimitITPM = '';
    formRateLimitMaxConcurrent = '';
    formRateLimitWaitTimeoutMs = '';
    formRateLimitRetryAfterCapMs = '';
    showRateLimitSection = false;
    editingKey = null;
    editingPersonalId = null;
    formTemplateId = '';
    formTemplateOverrides = [];
    formTemplateVersion = '';
    formTemplateAction = '';
    activePreset = null;
    activeTemplate = null;
    templateDialog = null;
    showForm = false;
    showPresets = false;
  }

  function openCreate() {
    resetForm();
    activePreset = null;
    formScope = canManagePersonal ? 'personal' : 'workspace';
    showForm = true;
  }

  function openPresets() {
    resetForm();
    showPresets = true;
    void loadTemplates();
  }

  async function loadTemplates() {
    templatesLoading = true;
    try {
      templates = await listProviderTemplates();
    } catch (e: any) {
      templates = [];
      addToast(e?.response?.data?.message || 'Failed to load provider templates', 'alert');
    } finally {
      templatesLoading = false;
    }
  }

  function applyTemplate(template: ProviderTemplate) {
    resetForm();
    activeTemplate = template;
    formTemplateId = template.id;
    formScope = canManagePersonal ? 'personal' : 'workspace';
    formKey = template.key;
    formType = template.config.type || 'openai';
    fillFormFromConfig(template.config);
    showForm = true;
  }

  function openTemplateDialog() {
    const own = activeTemplate?.can_edit ? activeTemplate : null;
    templateDialog = {
      name: own?.name ?? '',
      description: own?.description ?? '',
      global: own?.global ?? false,
      updateId: own?.id ?? '',
    };
  }

  async function saveTemplate() {
    if (!templateDialog || templateSaving) return;
    if (!templateDialog.name.trim()) {
      addToast('Template name is required', 'alert');
      return;
    }
    templateSaving = true;
    try {
      const input = {
        name: templateDialog.name,
        description: templateDialog.description,
        key: formKey,
        global: templateDialog.global,
        // Credentials are removed by the server as well; never send them.
        config: { ...buildConfig(), api_key: undefined, credentials_json: undefined },
      };
      const saved = templateDialog.updateId
        ? await updateProviderTemplate(templateDialog.updateId, input)
        : await createProviderTemplate(input);
      if (activeTemplate) activeTemplate = saved;
      templateDialog = null;
      const synced = saved.updated?.length ?? 0;
      addToast(`Template "${saved.name}" saved${synced ? ` and applied to ${synced} linked provider${synced === 1 ? '' : 's'}` : ''}`, 'info');
      void loadTemplates();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to save template', 'alert');
    } finally {
      templateSaving = false;
    }
  }

  async function removeTemplate(id: string) {
    try {
      await deleteProviderTemplate(id);
      templates = templates.filter((t) => t.id !== id);
      templateDeleteConfirm = null;
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to delete template', 'alert');
    }
  }

  function applyPreset(preset: Preset) {
    resetForm();
    activePreset = preset;
    formScope = canManagePersonal ? 'personal' : 'workspace';
    formKey = preset.key;
    formType = preset.config.type || 'openai';
    formApiKey = '';
    formBaseUrl = preset.config.base_url || '';
    formModel = preset.config.model || '';
    formModels = [...(preset.config.models || [])];
    formModelLimits = Object.fromEntries(
      Object.entries(preset.config.model_limits || {}).map(([model, limit]) => [
        model,
        { context: String(limit.context), output: String(limit.output) },
      ]),
    );
    showModelLimitsSection = Object.keys(formModelLimits).length > 0;
    formModelCapabilities = structuredClone($state.snapshot(preset.config.model_capabilities || {}));
    showModelCapabilitiesSection = Object.keys(formModelCapabilities).length > 0;
    formEmbeddingModels = [...(preset.config.embedding_models || [])];
    formEmbeddingMaxInputs = preset.config.embedding_max_inputs ? String(preset.config.embedding_max_inputs) : '';
    formAuthType = preset.config.auth_type || '';
    formProxy = '';
    formExtraHeaders = preset.extraHeaders ? [...preset.extraHeaders] : [];
    showPresets = false;
    showForm = true;
  }

  function openEdit(rec: ProviderRecord) {
    resetForm();
    editingKey = rec.key;
    editingPersonalId = rec.owner_user_id ? rec.id : null;
    formKey = rec.key;
    formType = rec.config.type;
    formScope = rec.owner_user_id ? (rec.scope || 'personal') : (rec.config.shared_with_all_workspaces ? 'global' : 'workspace');
    // Display only: availability is changed through the list's power button, so
    // buildConfig() never sends it and the backend preserves the stored value.
    formDisabled = !!rec.config.disabled;
    // The API redacts secrets as "***". Don't load the sentinel into the form —
    // leave it empty so buildConfig() omits it and the backend preserves the real value.
    formApiKey = rec.config.api_key === '***' ? '' : (rec.config.api_key || '');
    formHasStoredKey = !!rec.config.api_key;
    formHasStoredCredentials = !!rec.config.credentials_json;
    fillFormFromConfig(rec.config);
    detectedCapabilities = { ...(rec.model_capabilities || {}) };
    formTemplateId = rec.config.template_id || '';
    formTemplateOverrides = [...(rec.config.template_overrides || [])];
    formTemplateVersion = rec.config.template_version || '';
    if (formTemplateId && !templates.some((t) => t.id === formTemplateId)) void loadTemplates();
    showForm = true;
  }

  /** Fills every non-secret form field from a provider config. */
  function fillFormFromConfig(cfg: Partial<LLMConfig>) {
    formBaseUrl = cfg.base_url || '';
    formModel = cfg.model || '';
    formQuota = structuredClone($state.snapshot(cfg.quota || {}));
    formFreeTier = cfg.free_tier || '';
    formModels = [...(cfg.models || [])];
    formModelLimits = Object.fromEntries(
      Object.entries(cfg.model_limits || {}).map(([model, limit]) => [
        model,
        { context: String(limit.context), output: String(limit.output) },
      ]),
    );
    showModelLimitsSection = Object.keys(formModelLimits).length > 0;
    formModelPricing = priceFormFromConfig(cfg.model_pricing);
    showModelPricingSection = Object.keys(formModelPricing).length > 0;
    formModelCapabilities = structuredClone($state.snapshot(cfg.model_capabilities || {}));
    showModelCapabilitiesSection = Object.keys(formModelCapabilities).length > 0;
    formEmbeddingModels = [...(cfg.embedding_models || [])];
    formEmbeddingMaxInputs = cfg.embedding_max_inputs ? String(cfg.embedding_max_inputs) : '';
    formAuthType = cfg.auth_type || '';
    formProxy = cfg.proxy || '';
    formInsecureSkipVerify = cfg.insecure_skip_verify || false;
    formDeveloperSpace = cfg.developer_space?.space_id || '';
    {
      const c = cfg.compatibility ?? {};
      formCompat = {
        cache_format: c.cache_format || '', cache_ttl: c.cache_ttl || '', reasoning_field: c.reasoning_field || '',
        require_reasoning: triState(c.require_reasoning), max_tokens_field: c.max_tokens_field || '',
        stream_usage: triState(c.stream_usage), prompt_cache_key: triState(c.prompt_cache_key),
        require_assistant_after_tool: triState(c.require_assistant_after_tool), wire_api: c.wire_api || '', web_search: c.web_search || '',
      };
      showCompatSection = Object.keys(c).length > 0;
    }
    formExtraHeaders = Object.entries(cfg.extra_headers || {}).map(
      ([key, value]) => ({ key, value })
    );
    const rl = cfg.rate_limit;
    formRateLimitRPM = rl?.requests_per_minute ? String(rl.requests_per_minute) : '';
    formRateLimitITPM = rl?.input_tokens_per_minute ? String(rl.input_tokens_per_minute) : '';
    formRateLimitMaxConcurrent = rl?.max_concurrent ? String(rl.max_concurrent) : '';
    formRateLimitWaitTimeoutMs = rl?.wait_timeout_ms ? String(rl.wait_timeout_ms) : '';
    formRateLimitRetryAfterCapMs =
      rl?.retry_after_cap_ms !== undefined && rl?.retry_after_cap_ms !== 0
        ? String(rl.retry_after_cap_ms)
        : '';
    showRateLimitSection = !!rl && (
      !!rl.requests_per_minute || !!rl.input_tokens_per_minute ||
      !!rl.max_concurrent || !!rl.wait_timeout_ms || !!rl.retry_after_cap_ms
    );
  }

  function buildConfig(): LLMConfig {
    const cfg: LLMConfig = {
      type: formType,
      model: formModel,
      quota: formQuota,
      free_tier: formFreeTier || undefined,
      shared_with_all_workspaces: !editingPersonalId && formScope === 'global',
    };
    if (formTemplateId && formTemplateAction !== 'detach') {
      cfg.template_id = formTemplateId;
      if (formTemplateVersion) cfg.template_version = formTemplateVersion;
    }
    if (formApiKey) cfg.api_key = formApiKey;
    // Only a key the operator actually supplied is sent; an omitted field
    // preserves the stored one, and removal travels as its own flag.
    if (isVertexType && formCredentialsJSON.trim()) cfg.credentials_json = formCredentialsJSON.trim();
    if (formBaseUrl) cfg.base_url = formBaseUrl;
    if (formAuthType) cfg.auth_type = formAuthType;
    if (developerSpaceAllowed && formDeveloperSpace) {
      // The space is the whole network path: proxy and TLS do not apply.
      cfg.developer_space = { space_id: formDeveloperSpace };
    } else {
      if (formProxy) cfg.proxy = formProxy;
      // An explicit empty route clears a stored one.
      if (editingPersonalId) cfg.developer_space = { space_id: '' };
    }

    const models = formModels.filter(Boolean);
    if (models.length > 0) cfg.models = models;

    const modelLimits: NonNullable<LLMConfig['model_limits']> = {};
    for (const model of modelLimitModels) {
      const limit = formModelLimits[model];
      if (!limit?.context.trim() && !limit?.output.trim()) continue;
      const context = Number(limit.context);
      const output = Number(limit.output);
      if (Number.isFinite(context) && context > 0 && Number.isFinite(output) && output > 0) {
        modelLimits[model] = { context, output };
      }
    }
    if (Object.keys(modelLimits).length > 0) cfg.model_limits = modelLimits;

    const modelCapabilities: NonNullable<LLMConfig['model_capabilities']> = {};
    for (const model of modelLimitModels) {
      const override = cleanCapabilityOverride(formModelCapabilities[model]);
      if (override) modelCapabilities[model] = override;
    }
    if (Object.keys(modelCapabilities).length > 0) cfg.model_capabilities = modelCapabilities;

    const modelPricing = priceConfigFromForm(pricedModels, formModelPricing);
    if (modelPricing) cfg.model_pricing = modelPricing;

    const embeddingModels = formEmbeddingModels.filter(Boolean);
    if (embeddingModels.length > 0) cfg.embedding_models = embeddingModels;
    const embeddingMaxInputs = Number(formEmbeddingMaxInputs.trim());
    if (formEmbeddingMaxInputs.trim() !== '' && Number.isInteger(embeddingMaxInputs) && embeddingMaxInputs > 0) {
      cfg.embedding_max_inputs = embeddingMaxInputs;
    }
    const compatibility = compatFromForm();
    if (compatibility) cfg.compatibility = compatibility;

    const headers: Record<string, string> = {};
    for (const h of formExtraHeaders) {
      if (h.key && h.value) headers[h.key] = h.value;
    }
    if (Object.keys(headers).length > 0) cfg.extra_headers = headers;

    // Rate limit: include only if at least one knob is set, so existing
    // unconfigured providers stay backward-compatible (no rate_limit at all).
    const rl: NonNullable<LLMConfig['rate_limit']> = {};
    let rlSet = false;
    const parseRL = (s: string): number | undefined => {
      const t = s.trim();
      if (t === '') return undefined;
      const n = Number(t);
      return Number.isFinite(n) ? n : undefined;
    };
    const rpm = parseRL(formRateLimitRPM);
    const itpm = parseRL(formRateLimitITPM);
    const mc = parseRL(formRateLimitMaxConcurrent);
    const wto = parseRL(formRateLimitWaitTimeoutMs);
    const rac = parseRL(formRateLimitRetryAfterCapMs);
    if (rpm !== undefined && rpm > 0) { rl.requests_per_minute = rpm; rlSet = true; }
    if (itpm !== undefined && itpm > 0) { rl.input_tokens_per_minute = itpm; rlSet = true; }
    if (mc !== undefined && mc > 0) { rl.max_concurrent = mc; rlSet = true; }
    if (wto !== undefined && wto > 0) { rl.wait_timeout_ms = wto; rlSet = true; }
    // Retry-After cap is also part of the limiter shape; -1 is a valid
    // signal ("no cap"), so include it whenever the user provided any value.
    if (rac !== undefined) { rl.retry_after_cap_ms = rac; rlSet = true; }
    if (rlSet) cfg.rate_limit = rl;

    return cfg;
  }

  function fillDefaultModelFromList(): boolean {
    formModel = formModel.trim() || formModels.find((model) => model.trim())?.trim() || '';
    return formModel !== '';
  }

  async function handleSubmit() {
    const hasDefaultModel = fillDefaultModelFromList();
    if (!formKey || !formType || !hasDefaultModel) {
      addToast('Key, type and at least one model are required', 'warn');
      return;
    }

    if (formEmbeddingMaxInputs.trim() !== '') {
      const limit = Number(formEmbeddingMaxInputs);
      if (!Number.isInteger(limit) || limit <= 0) {
        addToast('Maximum embedding inputs must be a positive whole number', 'warn');
        return;
      }
    }

    if (credentialsError) {
      addToast(credentialsError, 'warn');
      return;
    }

    const limitsError = validateModelLimitsForm();
    if (limitsError) {
      addToast(limitsError, 'warn');
      return;
    }
    const pricingError = validatePriceForm(pricedModels, formModelPricing);
    if (pricingError) {
      addToast(pricingError, 'warn');
      return;
    }

    try {
      const cfg = buildConfig();
      if (editingPersonalId) {
        await updatePersonalProvider(editingPersonalId, formKey, cfg, clearStoredCredentials, formTemplateAction);
        if (formScope === 'workspace') {
          const moved = await movePersonalProviderToWorkspace(editingPersonalId);
          addToast(`Provider "${moved.key}" moved to this workspace`);
          resetForm();
          switchProviderView('workspace');
          return;
        }
        await setPersonalProviderScope(editingPersonalId, formScope);
        addToast(`Personal provider "${formKey}" updated`);
      } else if (editingKey) {
        await updateProvider(editingKey, cfg, clearStoredCredentials, formTemplateAction);
        addToast(`Provider "${editingKey}" updated`);
      } else if (formScope === 'personal') {
        await createPersonalProvider(formKey, cfg, 'personal');
        addToast(`Personal provider "${formKey}" created`);
      } else {
        cfg.shared_with_all_workspaces = formScope === 'global';
        await createProvider(formKey, cfg);
        addToast(`Provider "${formKey}" created`);
      }
      resetForm();
      await load();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to save provider', 'alert');
    }
  }

  async function handleDelete(rec: ProviderRecord) {
    try {
      if (rec.owner_user_id) await deletePersonalProvider(rec.id);
      else await deleteProvider(rec.key);
      addToast(`Provider "${rec.key}" deleted`);
      deleteConfirm = null;
      await load();
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to delete provider', 'alert');
    }
  }

  async function toggleDisabled(rec: ProviderRecord) {
    const identity = rec.owner_user_id ? rec.id : rec.key;
    if (changingDisabled[identity]) return;
    const next = !rec.config.disabled;
    changingDisabled = { ...changingDisabled, [identity]: true };
    try {
      if (rec.owner_user_id) await setPersonalProviderDisabled(rec.id, next);
      else await setProviderDisabled(rec.key, next);
      // Patch the row in place: a full reload would drop the current page,
      // search and sort for what is a single-field change.
      providers = providers.map((p) =>
        p.id === rec.id ? { ...p, config: { ...p.config, disabled: next } } : p,
      );
      addToast(
        next
          ? `Provider "${rec.key}" disabled - its models are hidden and requests are rejected`
          : `Provider "${rec.key}" enabled`,
      );
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to change provider availability', 'alert');
    } finally {
      const { [identity]: _, ...rest } = changingDisabled;
      changingDisabled = rest;
    }
  }

  function addHeader() {
    formExtraHeaders = [...formExtraHeaders, { key: '', value: '' }];
  }

  function removeHeader(index: number) {
    formExtraHeaders = formExtraHeaders.filter((_, i) => i !== index);
  }

  // ─── Google service-account credentials ───

  function setHeaderIfEmpty(key: string, value: string) {
    if (!value) return;
    const existing = formExtraHeaders.find((h) => h.key === key);
    if (existing) {
      if (!existing.value) existing.value = value;
      return;
    }
    formExtraHeaders = [...formExtraHeaders, { key, value }];
  }

  // Validated in the browser as well as on the server: the failure this catches
  // is the wrong file from the Cloud console, and saying so before a round-trip
  // is the difference between a typo and a support ticket. The messages match
  // the server's so the two never disagree.
  function applyCredentialsJSON(raw: string) {
    formCredentialsJSON = raw;
    credentialsError = '';
    const trimmed = raw.trim();
    if (!trimmed) return;

    let parsed: any;
    try {
      parsed = JSON.parse(trimmed);
    } catch {
      credentialsError = 'Not valid JSON — paste the whole key file, including the outer braces.';
      return;
    }
    if (parsed?.installed || parsed?.web) {
      credentialsError =
        'This is an OAuth client secret file, not a service-account key. In the Cloud console open IAM & Admin → Service Accounts → your account → Keys → Add key → JSON.';
      return;
    }
    if (parsed?.type === 'service_account') {
      const missing = ['project_id', 'client_email', 'private_key'].filter((f) => !parsed[f]);
      if (missing.length > 0) {
        credentialsError = `Service-account key is missing ${missing.join(', ')}.`;
        return;
      }
      // The key names the only project it can reach, so the provider does not
      // have to be told twice.
      setHeaderIfEmpty('vertex_project', parsed.project_id);
      setHeaderIfEmpty('vertex_region', 'us-central1');
      clearStoredCredentials = false;
      return;
    }
    if (parsed?.type === 'authorized_user') {
      clearStoredCredentials = false;
      return;
    }
    // Refused for the same reason the server refuses them: these files name a
    // URL or command the server would fetch the real credential from, which is
    // not something a provider form should accept.
    if (
      parsed?.type === 'external_account' ||
      parsed?.type === 'external_account_authorized_user' ||
      parsed?.type === 'impersonated_service_account'
    ) {
      credentialsError = `Credentials of type "${parsed.type}" are not accepted here: they tell the server to fetch the real credential from a URL or command named inside the file. Use a service-account key, or configure workload identity federation on the server itself.`;
      return;
    }
    credentialsError = parsed?.type
      ? `Unsupported credentials type "${parsed.type}" (expected service_account).`
      : 'Credentials JSON has no "type" field; a service-account key has "type": "service_account".';
  }

  async function onCredentialsFile(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;
    try {
      applyCredentialsJSON(await file.text());
    } catch {
      credentialsError = 'Could not read that file.';
    }
    // Allow re-picking the same file after a failed parse.
    input.value = '';
  }

  function discardCredentialsInput() {
    formCredentialsJSON = '';
    credentialsError = '';
    if (credentialsFileInput) credentialsFileInput.value = '';
  }

  function addModel() {
    const model = newModelInput.trim();
    if (!model) return;
    if (formModels.includes(model)) {
      addToast(`"${model}" is already in the list`, 'warn');
      return;
    }
    formModels = [...formModels, model];
    newModelInput = '';
  }

  function removeModel(index: number) {
    const model = formModels[index];
    formModels = formModels.filter((_, i) => i !== index);
    if (model && model !== formModel) {
      const { [model]: _, ...rest } = formModelLimits;
      formModelLimits = rest;
      const { [model]: _capability, ...remainingCapabilities } = formModelCapabilities;
      formModelCapabilities = remainingCapabilities;
    }
  }

  function setModelLimit(model: string, field: 'context' | 'output', value: string) {
    const current = formModelLimits[model] || { context: '', output: '' };
    formModelLimits = {
      ...formModelLimits,
      [model]: { ...current, [field]: value },
    };
  }

  // ─── Model capability overrides ───
  // A field left undefined keeps automatic detection; setting it replaces it.
  // The legacy image_input switch is folded into input_modalities on edit.

  /** Drop empty fields; undefined when nothing is overridden. */
  function cleanCapabilityOverride(c: ModelCapabilityConfig | undefined): ModelCapabilityConfig | undefined {
    if (!c) return undefined;
    const out: ModelCapabilityConfig = {};
    if (c.input_modalities) out.input_modalities = INPUT_MODALITIES.filter(m => c.input_modalities!.includes(m));
    else if (typeof c.image_input === 'boolean') out.image_input = c.image_input;
    if (c.output_modalities) out.output_modalities = OUTPUT_MODALITIES.filter(m => c.output_modalities!.includes(m));
    if (c.reasoning_efforts) out.reasoning_efforts = reasoningLevelsForType.filter(e => c.reasoning_efforts!.includes(e));
    if (c.features && Object.keys(c.features).length > 0) out.features = { ...c.features };
    return Object.keys(out).length > 0 ? out : undefined;
  }

  function capabilityOverride(model: string): ModelCapabilityConfig {
    return formModelCapabilities[model] || {};
  }

  function updateCapability(model: string, patch: (c: ModelCapabilityConfig) => void) {
    const next: ModelCapabilityConfig = structuredClone($state.snapshot(capabilityOverride(model)));
    patch(next);
    const cleaned = cleanCapabilityOverride(next);
    const { [model]: _, ...rest } = formModelCapabilities;
    formModelCapabilities = cleaned ? { ...rest, [model]: cleaned } : rest;
  }

  /** Effective inputs: override, legacy image switch, detection, or unknown. */
  function effectiveInputs(model: string): string[] | undefined {
    const o = capabilityOverride(model);
    if (o.input_modalities) return o.input_modalities;
    const detected = detectedCapabilities[model]?.input_modalities;
    if (typeof o.image_input === 'boolean') {
      const base = (detected ?? ['text']).filter(m => m !== 'image');
      return INPUT_MODALITIES.filter(m => base.includes(m) || (m === 'image' && o.image_input));
    }
    return detected;
  }

  function setModalitiesMode(model: string, field: 'input_modalities' | 'output_modalities', manual: boolean) {
    updateCapability(model, c => {
      if (field === 'input_modalities') delete c.image_input;
      if (!manual) {
        delete c[field];
        return;
      }
      const current = field === 'input_modalities' ? effectiveInputs(model) : detectedCapabilities[model]?.output_modalities;
      c[field] = [...(current ?? ['text'])];
    });
  }

  function toggleModality(model: string, field: 'input_modalities' | 'output_modalities', modality: string) {
    if (field === 'input_modalities' && modality === 'text') return; // every chat model reads text
    updateCapability(model, c => {
      const list = c[field] ?? [];
      c[field] = list.includes(modality) ? list.filter(m => m !== modality) : [...list, modality];
    });
  }

  function reasoningMode(model: string): 'auto' | 'none' | 'manual' {
    const efforts = capabilityOverride(model).reasoning_efforts;
    if (!efforts) return 'auto';
    return efforts.length === 0 ? 'none' : 'manual';
  }

  function setModelReasoningMode(model: string, mode: 'auto' | 'none' | 'manual') {
    updateCapability(model, c => {
      if (mode === 'auto') {
        delete c.reasoning_efforts;
        return;
      }
      const detected = detectedCapabilities[model]?.reasoning_efforts;
      c.reasoning_efforts = mode === 'manual'
        ? [...(detected?.length ? detected : reasoningLevelsForType.filter(e => ['low', 'medium', 'high'].includes(e)))]
        : [];
    });
  }

  function toggleModelReasoningLevel(model: string, effort: string) {
    updateCapability(model, c => {
      const current = c.reasoning_efforts || [];
      c.reasoning_efforts = current.includes(effort) ? current.filter(e => e !== effort) : [...current, effort];
    });
  }

  function featureState(model: string, feature: string): 'auto' | 'yes' | 'no' {
    const v = capabilityOverride(model).features?.[feature];
    return v === undefined ? 'auto' : v ? 'yes' : 'no';
  }

  function setFeature(model: string, feature: string, state: 'auto' | 'yes' | 'no') {
    updateCapability(model, c => {
      const features = { ...(c.features || {}) };
      if (state === 'auto') delete features[feature];
      else features[feature] = state === 'yes';
      c.features = features;
    });
  }

  function resetCapabilities(model: string) {
    const { [model]: _, ...rest } = formModelCapabilities;
    formModelCapabilities = rest;
  }

  /** One-line summary of what a model can do, for the collapsed row. */
  function capabilitySummary(model: string): string {
    const inputs = effectiveInputs(model);
    const o = capabilityOverride(model);
    const efforts = o.reasoning_efforts ?? detectedCapabilities[model]?.reasoning_efforts;
    const parts = [inputs ? `in: ${inputs.join(', ')}` : 'inputs unknown'];
    if (efforts) parts.push(efforts.length ? `reasoning: ${efforts.join(', ')}` : 'no reasoning');
    return parts.join(' · ');
  }

  function validateModelLimitsForm(): string {
    for (const model of modelLimitModels) {
      const limit = formModelLimits[model];
      if (!limit?.context.trim() && !limit?.output.trim()) continue;
      const context = Number(limit.context);
      const output = Number(limit.output);
      if (!Number.isInteger(context) || context <= 0 || !Number.isInteger(output) || output <= 0) {
        return `Context and output limits for "${model}" must both be positive whole numbers`;
      }
      if (output > context) {
        return `Output limit for "${model}" cannot exceed its context limit`;
      }
    }
    return '';
  }

  function addEmbeddingModel() {
    const model = newEmbeddingModelInput.trim();
    if (!model) return;
    if (formEmbeddingModels.includes(model)) {
      addToast(`"${model}" is already in the list`, 'warn');
      return;
    }
    formEmbeddingModels = [...formEmbeddingModels, model];
    newEmbeddingModelInput = '';
  }

  function removeEmbeddingModel(index: number) {
    formEmbeddingModels = formEmbeddingModels.filter((_, i) => i !== index);
  }

  // ─── Device Auth ───

  function deviceAuthProviderName(authType = formAuthType): string {
    return authType === 'chatgpt' ? 'ChatGPT' : 'GitHub Copilot';
  }

  function deviceAuthLinkName(): string {
    return formAuthType === 'chatgpt' ? 'ChatGPT authorization page' : 'GitHub device authorization';
  }

  function deviceAuthHost(): string {
    return formAuthType === 'chatgpt' ? 'chatgpt.com' : 'github.com';
  }

  function stopDeviceAuthPolling() {
    if (deviceAuthTimer) {
      clearInterval(deviceAuthTimer);
      deviceAuthTimer = null;
    }
    deviceAuthPolling = false;
    deviceAuthPending = false;
    deviceAuthCode = '';
    deviceAuthURI = '';
  }

  function authProviderReference(): string {
    return editingPersonalId ? `provider:${editingPersonalId}` : (editingKey || '');
  }

  async function handleDeviceAuth() {
    if (!editingKey) {
      addToast('Save the provider first, then click Authorize', 'warn');
      return;
    }

    const providerName = deviceAuthProviderName();

    try {
      deviceAuthPending = true;

      // The auth type and any edited connection settings must be persisted
      // before the backend selects the device-flow implementation.
      if (!formType || !fillDefaultModelFromList()) {
        throw new Error('Type and at least one model are required');
      }
      if (editingPersonalId) {
        await updatePersonalProvider(editingPersonalId, formKey, buildConfig());
      } else {
        await updateProvider(editingKey, buildConfig());
      }

      const reference = authProviderReference();
      const personal = !!editingPersonalId;
      const resp = await startDeviceAuth(reference, personal);
      deviceAuthCode = resp.user_code;
      deviceAuthURI = resp.verification_uri;
      deviceAuthInterval = resp.interval || 5;
      deviceAuthPolling = true;

      // Start polling for authorization status
      deviceAuthTimer = setInterval(async () => {
        try {
          const status = await getDeviceAuthStatus(reference, personal);
          if (status.status === 'authorized') {
            stopDeviceAuthPolling();
            formHasStoredKey = true;
            addToast(`${providerName} authorized successfully`);
            await load();
          } else if (status.status === 'expired') {
            stopDeviceAuthPolling();
            addToast('Authorization expired - please try again', 'alert');
          } else if (status.status === 'error') {
            stopDeviceAuthPolling();
            addToast(status.error || 'Authorization failed', 'alert');
          }
          // 'pending' and 'none' — keep polling
        } catch {
          stopDeviceAuthPolling();
          addToast('Failed to check authorization status', 'alert');
        }
      }, deviceAuthInterval * 1000);
    } catch (e: any) {
      deviceAuthPending = false;
      addToast(e?.response?.data?.message || e?.message || 'Failed to start device authorization', 'alert');
    }
  }

  // ─── Claude Auth ───

  function resetClaudeAuth() {
    claudeAuthPending = false;
    claudeAuthURL = '';
    claudeAuthCode = '';
    claudeAuthSubmitting = false;
    claudeTokenMode = false;
    claudeTokenAccess = '';
    claudeTokenRefresh = '';
    claudeTokenSubmitting = false;
    claudeSyncing = false;
  }

  async function handleClaudeAuth() {
    if (!editingKey) {
      addToast('Save the provider first, then click Authorize', 'warn');
      return;
    }

    try {
      claudeAuthPending = true;
      claudeAuthCode = '';
      const resp = await startClaudeAuth(authProviderReference(), !!editingPersonalId);
      claudeAuthURL = resp.auth_url;
    } catch (e: any) {
      claudeAuthPending = false;
      addToast(e?.response?.data?.message || 'Failed to start Claude authorization', 'alert');
    }
  }

  async function handleClaudeAuthSubmit() {
    if (!editingKey || !claudeAuthCode.trim()) {
      addToast('Please paste the authorization code', 'warn');
      return;
    }

    claudeAuthSubmitting = true;
    try {
      await submitClaudeAuthCode(authProviderReference(), claudeAuthCode.trim(), !!editingPersonalId);
      resetClaudeAuth();
      formHasStoredKey = true;
      addToast('Claude authorized successfully');
      await load();
    } catch (e: any) {
      claudeAuthSubmitting = false;
      addToast(e?.response?.data?.message || 'Failed to exchange authorization code', 'alert');
    }
  }

  async function handleClaudeTokenSubmit() {
    if (!editingKey || !claudeTokenAccess.trim() || !claudeTokenRefresh.trim()) {
      addToast('Both access token and refresh token are required', 'warn');
      return;
    }

    claudeTokenSubmitting = true;
    try {
      await submitClaudeAuthToken(authProviderReference(), claudeTokenAccess.trim(), claudeTokenRefresh.trim(), !!editingPersonalId);
      resetClaudeAuth();
      formHasStoredKey = true;
      addToast('Claude authorized successfully via token paste');
      await load();
    } catch (e: any) {
      claudeTokenSubmitting = false;
      addToast(e?.response?.data?.message || 'Failed to save tokens', 'alert');
    }
  }

  async function handleClaudeSync() {
    if (!editingKey) {
      addToast('Save the provider first', 'warn');
      return;
    }

    claudeSyncing = true;
    try {
      const resp = await syncClaudeAuthFromCLI(authProviderReference(), !!editingPersonalId);
      resetClaudeAuth();
      formHasStoredKey = true;
      let msg = `Claude authorized via ${resp.source}`;
      if (resp.expires_at) {
        const exp = new Date(resp.expires_at);
        msg += ` (token expires ${exp.toLocaleString()})`;
      }
      addToast(msg);
      await load();
    } catch (e: any) {
      claudeSyncing = false;
      addToast(e?.response?.data?.message || 'Failed to sync from Claude Code CLI', 'alert');
    }
  }

  async function handleDiscoverModels() {
    if (!formType) {
      addToast('Select a provider type first', 'warn');
      return;
    }

    discoveringModels = true;
    try {
      const cfg: Record<string, any> = { type: formType, auth_type: formAuthType };
      if (formApiKey) cfg.api_key = formApiKey;
      if (isVertexType && formCredentialsJSON.trim()) cfg.credentials_json = formCredentialsJSON.trim();
      if (formBaseUrl) cfg.base_url = formBaseUrl;
      if (developerSpaceAllowed && formDeveloperSpace) {
        cfg.developer_space = { space_id: formDeveloperSpace };
      } else {
        if (formProxy) cfg.proxy = formProxy;
        if (formInsecureSkipVerify) cfg.insecure_skip_verify = true;
        if (editingPersonalId) cfg.developer_space = { space_id: '' };
      }

      const headers: Record<string, string> = {};
      for (const h of formExtraHeaders) {
        if (h.key && h.value) headers[h.key] = h.value;
      }
      if (Object.keys(headers).length > 0) cfg.extra_headers = headers;

      const models = editingPersonalId || formScope === 'personal'
        ? await discoverPersonalModels(cfg as any, editingPersonalId || undefined)
        : await discoverModels(cfg as any, editingKey || undefined);
      if (models.length === 0) {
        addToast('No models found', 'warn');
      } else {
        formModels = models;
        addToast(`Found ${models.length} models`);
      }
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to discover models', 'alert');
    } finally {
      discoveringModels = false;
    }
  }

  async function handleDiscoverEmbeddingModels() {
    if (formAuthType === 'chatgpt') {
      addToast('ChatGPT/Codex does not support embeddings. Use a separate OpenAI provider with an API key.', 'warn');
      return;
    }
    if (!formType) {
      addToast('Select a provider type first', 'warn');
      return;
    }

    if (formType === 'vertex') {
      addToast('The OpenAI-compatible Vertex endpoint has no embeddings. Use a "Vertex AI (native Gemini)" provider with the same service-account key for embedding models.', 'warn');
      return;
    }

    if (!['openai', 'azure', 'gemini', 'vertex-gemini', 'cohere'].includes(formType)) {
      addToast('Embedding model discovery is not supported for this provider type', 'warn');
      return;
    }

    discoveringEmbeddingModels = true;
    try {
      const cfg: Record<string, any> = { type: formType, auth_type: formAuthType };
      if (formApiKey) cfg.api_key = formApiKey;
      if (isVertexType && formCredentialsJSON.trim()) cfg.credentials_json = formCredentialsJSON.trim();
      if (formBaseUrl) cfg.base_url = formBaseUrl;
      if (formProxy) cfg.proxy = formProxy;
      if (formInsecureSkipVerify) cfg.insecure_skip_verify = true;

      const headers: Record<string, string> = {};
      for (const h of formExtraHeaders) {
        if (h.key && h.value) headers[h.key] = h.value;
      }
      if (Object.keys(headers).length > 0) cfg.extra_headers = headers;

      const models = editingPersonalId || formScope === 'personal'
        ? await discoverPersonalEmbeddingModels(cfg as any, editingPersonalId || undefined)
        : await discoverEmbeddingModels(cfg as any, editingKey || undefined);
      if (models.length === 0) {
        addToast('No embedding models found', 'warn');
      } else {
        formEmbeddingModels = models;
        addToast(`Found ${models.length} embedding models`);
      }
    } catch (e: any) {
      addToast(e?.response?.data?.message || 'Failed to discover embedding models', 'alert');
    } finally {
      discoveringEmbeddingModels = false;
    }
  }

  // ─── Config Viewer ───

  function openConfigView(rec: ProviderRecord) {
    configViewProvider = rec;
    configFormat = 'yaml';
    configCopied = false;
  }

  function closeConfigView() {
    configViewProvider = null;
    configCopied = false;
  }

  function getConfigSnippet(): string {
    if (!configViewProvider) return '';
    if (configFormat === 'yaml') {
      return generateYamlSnippet(configViewProvider.key, configViewProvider.config);
    }
    return generateJsonSnippet(configViewProvider.key, configViewProvider.config);
  }

  function copyConfigSnippet() {
    const snippet = getConfigSnippet();
    navigator.clipboard.writeText(snippet);
    configCopied = true;
    addToast('Config copied to clipboard');
    setTimeout(() => { configCopied = false; }, 2000);
  }

  // ─── Models Viewer ───

  // The model list is unbounded — a discovered OpenAI-compatible provider
  // carries dozens of IDs — so joining it into the cell made a single row
  // taller and wider than the rest of the table and pushed Base URL off the
  // edge. The cell keeps a count; the list itself lives in a dialog.
  function openModelsView(rec: ProviderRecord) {
    modelsViewProvider = rec;
  }

  function closeModelsView() {
    modelsViewProvider = null;
  }
</script>

<svelte:head>
  <title>AT | Providers</title>
</svelte:head>

<div class="p-4 sm:p-6 max-w-6xl mx-auto">
  <!-- Header -->
  <div class="flex flex-wrap items-start justify-between gap-3 mb-6">
    <div>
      <h1 class="text-lg font-semibold text-dark-text">Providers</h1>
      <p class="text-sm text-dark-text-muted mt-0.5">Configure LLM backends for the gateway <span class="text-xs">({total})</span></p>
    </div>
    <div class="flex flex-wrap gap-2">
      {#if canManageVirtual}
      <button
        onclick={() => showVirtualProviders = true}
        class="flex items-center gap-1.5 border px-3 py-1.5 text-sm border-dark-border-subtle text-dark-text-secondary hover:bg-dark-highest"
      >
        <Boxes size={14} />
        New Virtual
      </button>
      {/if}
      {#if canManagePersonal || canManageWorkspace}
      <button
        onclick={openPresets}
        class="flex items-center gap-1.5 px-3 py-1.5 bg-accent text-dark-base text-sm hover:bg-accent-hover"
      >
        <Layers size={14} />
        From Template
      </button>
      <button
        onclick={openCreate}
        class="flex items-center gap-1.5 px-3 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary"
      >
        <Plus size={14} />
        Custom
      </button>
      {/if}
    </div>
  </div>

  {#if !showForm && !showPresets}
    <div class="mb-4 flex border-b border-dark-border" role="tablist" aria-label="Provider ownership">
      {#if canManagePersonal}
        <button
          role="tab"
          aria-selected={providerView === 'personal'}
          onclick={() => switchProviderView('personal')}
          class={['min-h-10 border-b-2 px-3 text-sm font-medium focus-visible:outline-2 focus-visible:outline-accent', providerView === 'personal' ? 'border-accent text-dark-text' : 'border-transparent text-dark-text-muted']}
        >My providers</button>
      {/if}
      <button
        role="tab"
        aria-selected={providerView === 'workspace'}
        onclick={() => switchProviderView('workspace')}
        class={['min-h-10 border-b-2 px-3 text-sm font-medium focus-visible:outline-2 focus-visible:outline-accent', providerView === 'workspace' ? 'border-accent text-dark-text' : 'border-transparent text-dark-text-muted']}
      >Workspace providers</button>
    </div>
  {/if}

  <!-- Preset Picker -->
  {#if !showForm && !showPresets && (canManagePersonal || can('workspace.write'))}
    <FreeTierSetup ondone={load} />
  {/if}
  {#if showPresets}
    {#if templatesLoading || templates.length > 0}
      <div class="border border-dark-border mb-4">
        <div class="flex items-center justify-between px-4 py-3 border-b border-dark-border">
          <div>
            <div class="text-sm font-medium text-dark-text">Organization templates</div>
            <div class="text-xs text-dark-text-muted mt-0.5">Prepared by your administrators; most fields are already filled in.</div>
          </div>
          <button onclick={resetForm} class="p-1 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary">
            <X size={14} />
          </button>
        </div>
        <div class="p-4">
          {#if templatesLoading}
            <div class="text-xs text-dark-text-faint">Loading…</div>
          {:else}
            <div class="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 gap-3">
              {#each templates as template (template.id)}
                <div class="border border-dark-border hover:border-dark-border-subtle flex flex-col">
                  <button onclick={() => applyTemplate(template)} class="text-left p-3 flex-1">
                    <div class="font-medium text-sm text-dark-text">{template.name}</div>
                    {#if template.description}
                      <div class="text-xs text-dark-text-muted mt-1 leading-relaxed line-clamp-3">{template.description}</div>
                    {/if}
                    <div class="mt-2.5 flex flex-wrap gap-1.5">
                      <span class="text-xs px-1.5 py-0.5 bg-dark-elevated text-dark-text-secondary font-mono">{template.config.type}</span>
                      <span class="text-xs px-1.5 py-0.5 bg-dark-elevated text-dark-text-muted">{template.global ? 'All workspaces' : 'Workspace'}</span>
                      {#if template.linked_providers}
                        <span class="text-xs px-1.5 py-0.5 bg-dark-elevated text-dark-text-muted" title="Providers following this template">{template.linked_providers} linked</span>
                      {/if}
                    </div>
                  </button>
                  {#if template.can_edit}
                    <div class="flex justify-end gap-1 px-2 pb-2">
                      {#if templateDeleteConfirm === template.id}
                        <button onclick={() => removeTemplate(template.id)} class="text-xs px-2 py-0.5 bg-red-900/40 text-oc-red hover:bg-red-900/60">Delete</button>
                        <button onclick={() => (templateDeleteConfirm = null)} class="text-xs px-2 py-0.5 text-dark-text-muted hover:text-dark-text">Cancel</button>
                      {:else}
                        <button onclick={() => applyTemplate(template)} title="Edit template: open it, change fields, then Save as template" class="p-1 text-dark-text-faint hover:text-dark-text-secondary"><Pencil size={12} /></button>
                        <button onclick={() => (templateDeleteConfirm = template.id)} title="Delete template" class="p-1 text-dark-text-faint hover:text-oc-red"><Trash2 size={12} /></button>
                      {/if}
                    </div>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </div>
      </div>
    {/if}
    <div class="border border-dark-border mb-6 bg-dark-surface overflow-hidden">
      <div class="flex items-center justify-between px-4 py-3 border-b border-dark-border">
        <span class="text-sm font-medium text-dark-text">Built-in templates</span>
        {#if !templatesLoading && templates.length === 0}
          <button onclick={resetForm} class="p-1 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary">
            <X size={14} />
          </button>
        {/if}
      </div>
      <div class="p-4 grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 gap-3">
        {#each PRESETS as preset}
          <button
            onclick={() => applyPreset(preset)}
            class="text-left border border-dark-border p-3 hover:border-dark-border-subtle group"
          >
            <div class="font-medium text-sm text-dark-text group-hover:text-dark-text">{preset.name}</div>
            <div class="text-xs text-dark-text-muted mt-1 leading-relaxed">{preset.description}</div>
            <div class="mt-2.5">
              <span class="text-xs px-1.5 py-0.5 bg-dark-elevated text-dark-text-secondary font-mono">{preset.config.type}</span>
            </div>
          </button>
        {/each}
      </div>
    </div>
  {/if}

  <!-- Form -->
  {#if showForm}
    <div class="border border-dark-border mb-6 bg-dark-surface overflow-hidden">
      <div class="flex items-center justify-between px-4 py-3 border-b border-dark-border bg-dark-elevated">
        <span class="text-sm font-medium text-dark-text">
          {#if editingKey}
            Edit: {editingKey}
          {:else if activePreset}
            New Provider: {activePreset.name}
          {:else if activeTemplate}
            New Provider: {activeTemplate.name}
          {:else}
            New Provider (Custom)
          {/if}
        </span>
        <button onclick={resetForm} class="p-1 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary">
          <X size={14} />
        </button>
      </div>

      {#if formDisabled}
        <div class="flex items-start gap-2.5 border-b border-amber-800 bg-amber-900/20 px-4 py-3 text-xs text-amber-300">
          <PowerOff size={14} class="mt-0.5 shrink-0" />
          <span>
            This provider is disabled: its models are hidden from pickers and the gateway, requests naming it are
            rejected, and model discovery is unavailable. Saving keeps it disabled - use the power button in the list
            to enable it.
          </span>
        </div>
      {/if}

      {#if activeTemplate}
        <div class="border-b border-dark-border bg-blue-900/20 px-4 py-3 text-xs text-dark-text-secondary leading-relaxed">
          <div class="flex items-start gap-2.5">
            <BookOpen size={14} class="text-blue-600 mt-0.5 shrink-0" />
            <div class="min-w-0 whitespace-pre-line">{activeTemplate.description || 'Fields are prefilled from the template. Fill in the remaining ones, such as your API key, and create the provider.'}</div>
          </div>
        </div>
      {/if}

      {#if formTemplateId && (editingKey || activeTemplate)}
        <div class="border-b border-dark-border px-4 py-3 text-xs text-dark-text-secondary leading-relaxed">
          {#if editingKey}
            {#if formTemplateAction === 'detach'}
              <div class="flex flex-wrap items-center gap-2">
                <span>Saving unlinks this provider from <span class="text-dark-text">{linkedTemplate?.name ?? 'its template'}</span>. It keeps its current models and prices.</span>
                <button type="button" onclick={() => (formTemplateAction = '')} class="text-accent hover:underline">Keep linked</button>
              </div>
            {:else}
              <div class="flex flex-wrap items-center gap-2">
                <span>
                  Follows template <span class="text-dark-text">{linkedTemplate?.name ?? formTemplateId}</span>: models, default model and per-model prices, limits and capabilities update when the template changes.
                  {#if formTemplateAction === 'reset'}
                    Saving replaces your own values with the template's.
                  {:else if formTemplateOverrides.length}
                    Your own values, kept on template updates: <span class="font-mono text-dark-text">{formTemplateOverrides.join(', ')}</span>.
                  {:else}
                    Values you change here become your own and are kept on template updates.
                  {/if}
                </span>
                <span class="ml-auto flex gap-2">
                  {#if formTemplateOverrides.length}
                    <button type="button" onclick={() => (formTemplateAction = formTemplateAction === 'reset' ? '' : 'reset')} class="px-2 py-0.5 border border-dark-border-subtle hover:bg-dark-highest">{formTemplateAction === 'reset' ? 'Keep my values' : 'Reset to template'}</button>
                  {/if}
                  <button type="button" onclick={() => (formTemplateAction = 'detach')} class="px-2 py-0.5 border border-dark-border-subtle hover:bg-dark-highest">Unlink</button>
                </span>
              </div>
            {/if}
          {:else}
            <label class="flex items-start gap-2">
              <input type="checkbox" checked={formTemplateAction !== 'detach'} onchange={(e) => (formTemplateAction = e.currentTarget.checked ? '' : 'detach')} class="mt-0.5" />
              <span>Keep in sync with this template: new models and price changes made to it later reach this provider. Values you change yourself stay yours.</span>
            </label>
          {/if}
        </div>
      {/if}

      <!-- Setup Guide (shown when using a preset) -->
      {#if activePreset}
        <div class="border-b border-dark-border bg-blue-900/20 px-4 py-4">
          <div class="flex items-start gap-2.5">
            <BookOpen size={16} class="text-blue-600 mt-0.5 shrink-0" />
            <div class="flex-1 min-w-0">
              <div class="text-sm font-medium text-dark-text mb-2">Setup Guide</div>
              <ol class="text-xs text-dark-text-secondary space-y-1.5 list-decimal list-inside leading-relaxed">
                {#each activePreset.setupSteps as step}
                  <li>{step}</li>
                {/each}
              </ol>

              {#if activePreset.setupLinks && activePreset.setupLinks.length > 0}
                <div class="flex flex-wrap gap-2 mt-3">
                  {#each activePreset.setupLinks as link}
                    <a
                      href={link.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      class="inline-flex items-center gap-1 text-xs px-2 py-1 bg-dark-elevated border border-dark-border text-dark-text-secondary hover:border-dark-border-subtle hover:text-dark-text"
                    >
                      {link.label}
                      <ExternalLink size={10} />
                    </a>
                  {/each}
                </div>
              {/if}

              {#if activePreset.notes && activePreset.notes.length > 0}
                <div class="mt-3 pt-3 border-t border-blue-800">
                  {#each activePreset.notes as note}
                    <div class="text-xs text-dark-text-muted mt-1 leading-relaxed">{note}</div>
                  {/each}
                </div>
              {/if}
            </div>
          </div>
        </div>
      {/if}

      <form onsubmit={(e) => { e.preventDefault(); handleSubmit(); }} class="p-4 space-y-4">
        <div class="grid grid-cols-4 gap-3 items-start border-b border-dark-border pb-4">
          <label for="form-scope" class="pt-2 text-sm font-medium text-dark-text-secondary">Scope</label>
          <div class="col-span-3">
            <div class="relative">
              <select
                id="form-scope"
                bind:value={formScope}
                class="h-9 w-full appearance-none border px-3 pr-8 text-sm focus-visible:outline-2 focus-visible:outline-accent disabled:text-dark-text-muted border-dark-border-subtle bg-dark-elevated text-dark-text disabled:bg-dark-base"
              >
                {#if canManagePersonal || editingPersonalId}<option value="personal">Personal — only you</option>{/if}
                {#if canManageWorkspace || formScope === 'workspace'}<option value="workspace">Workspace — members can use it</option>{/if}
                {#if canManageGlobal || formScope === 'global'}<option value="global">Global — every workspace</option>{/if}
              </select>
              <ChevronDown size={14} class="absolute right-2.5 top-1/2 -translate-y-1/2 pointer-events-none text-dark-text-muted" />
            </div>
            <p class="mt-1.5 text-xs text-dark-text-muted">
              {#if formScope === 'personal'}Stored for your account and available to you in workspaces you can access.
              {:else if editingPersonalId && formScope === 'workspace'}Saving moves this provider into the selected workspace: it leaves your personal list, workspace provider managers can edit it, and this workspace's agents and workflows that used it are updated. A workspace provider with the same key must not already exist.
              {:else if editingPersonalId}Your credential stays account-owned; this publishes model use without exposing the secret.
              {:else if formScope === 'workspace'}Owned and managed by the selected workspace.
              {:else}Owned in Default and available to all workspaces. Platform administrator only.{/if}
            </p>
          </div>
        </div>
        <!-- Key -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <label for="form-key" class="text-sm font-medium text-dark-text-secondary">Key</label>
          <input
            id="form-key"
            type="text"
            bind:value={formKey}
            disabled={!!editingKey}
            placeholder="e.g., anthropic, groq, ollama"
            class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle disabled:bg-dark-surface disabled:text-dark-text-muted bg-dark-elevated text-dark-text placeholder-dark-text-muted"
          />
        </div>

        <!-- Type -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <label for="form-type" class="text-sm font-medium text-dark-text-secondary">Type</label>
          <div class="col-span-3 relative">
            <select
              id="form-type"
              bind:value={formType}
              onchange={() => { formAuthType = ''; }}
              class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm appearance-none bg-dark-elevated text-dark-text pr-8 focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle"
            >
              {#each PROVIDER_TYPES as t}
                <option value={t}>{t}</option>
              {/each}
            </select>
            <ChevronDown size={14} class="absolute right-2.5 top-1/2 -translate-y-1/2 pointer-events-none text-dark-text-faint" />
          </div>
        </div>

        <!-- Auth Type (for openai and anthropic) -->
        {#if formType === 'openai' || formType === 'anthropic'}
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-authtype" class="text-sm font-medium text-dark-text-secondary">Auth Type</label>
            <div class="col-span-3 relative">
              <select
                id="form-authtype"
                bind:value={formAuthType}
                onchange={(event) => {
                  if (event.currentTarget.value === 'chatgpt' && (!formBaseUrl || /^https:\/\/api\.openai\.com(?:\/v1(?:\/chat\/completions|\/responses)?)?\/?$/.test(formBaseUrl))) {
                    formBaseUrl = 'https://chatgpt.com/backend-api/codex/responses';
                  }
                }}
                class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm appearance-none bg-dark-elevated text-dark-text pr-8 focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle"
              >
                <option value="">(none)</option>
                {#if formType === 'openai'}
                  <option value="copilot">copilot</option>
                  <option value="chatgpt">chatgpt</option>
                {/if}
                {#if formType === 'anthropic'}
                  <option value="claude-code">claude-code</option>
                {/if}
              </select>
              <ChevronDown size={14} class="absolute right-2.5 top-1/2 -translate-y-1/2 pointer-events-none text-dark-text-faint" />
            </div>
          </div>
        {/if}

        <!-- API Key / Device Auth -->
        {#if formAuthType === 'copilot' || formAuthType === 'chatgpt'}
          <div class="grid grid-cols-4 gap-3 items-start">
            <span class="text-sm font-medium text-dark-text-secondary pt-1.5">Authorization</span>
            <div class="col-span-3">
              {#if deviceAuthPending}
                <!-- Device flow in progress -->
                <div class="border border-blue-800 bg-blue-900/20 p-4 space-y-3">
                  <div class="text-sm text-dark-text-secondary">
                    Open <a href={deviceAuthURI} target="_blank" rel="noopener noreferrer" class="font-medium text-blue-400 hover:text-blue-300 underline">{deviceAuthLinkName()}</a> and enter the code:
                  </div>
                  <div class="flex items-center gap-3">
                    <code class="text-2xl font-bold font-mono tracking-widest text-dark-text bg-dark-elevated border border-dark-border px-4 py-2 select-all">{deviceAuthCode}</code>
                    <button
                      type="button"
                      onclick={() => { navigator.clipboard.writeText(deviceAuthCode); addToast('Code copied to clipboard'); }}
                      class="px-2.5 py-1.5 text-xs border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary"
                    >
                      Copy
                    </button>
                  </div>
                  <div class="flex items-center gap-2 text-xs text-dark-text-muted">
                    <RefreshCw size={12} class="animate-spin" />
                    Waiting for authorization...
                  </div>
                  <button
                    type="button"
                    onclick={stopDeviceAuthPolling}
                    class="text-xs text-dark-text-muted hover:text-dark-text-secondary"
                  >
                    Cancel
                  </button>
                </div>
              {:else if editingKey && formHasStoredKey}
                <!-- Already authorized -->
                <div class="flex items-center gap-3">
                  <span class="inline-flex items-center gap-1.5 text-sm text-green-400 bg-green-900/30 border border-green-800 px-3 py-1.5">
                    <svg class="w-3.5 h-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 13l4 4L19 7"/></svg>
                    Authorized via {deviceAuthProviderName()}
                  </span>
                  <button
                    type="button"
                    onclick={handleDeviceAuth}
                    class="flex items-center gap-1.5 px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text"
                  >
                    <LogIn size={13} />
                    Re-authorize
                  </button>
                </div>
              {:else if editingKey}
                <!-- Not yet authorized, editing existing provider -->
                <div class="flex items-center gap-3">
                  <button
                    type="button"
                    onclick={handleDeviceAuth}
                    class="flex items-center gap-1.5 px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover"
                  >
                    <LogIn size={14} />
                    Authorize with {deviceAuthProviderName()}
                  </button>
                  <span class="text-xs text-dark-text-muted">Opens {deviceAuthHost()} in your browser</span>
                </div>
              {:else}
                <!-- New provider, not yet saved -->
                <div class="text-sm text-dark-text-muted py-1.5">
                  Save the provider first, then click Authorize to sign in via {deviceAuthProviderName()}.
                </div>
              {/if}
            </div>
          </div>
        {:else if formAuthType === 'claude-code'}
          <!-- Claude Code OAuth flow -->
          <div class="grid grid-cols-4 gap-3 items-start">
            <span class="text-sm font-medium text-dark-text-secondary pt-1.5">Authorization</span>
            <div class="col-span-3">
              {#if claudeAuthPending}
                <!-- Auth flow in progress -->
                <div class="border border-blue-800 bg-blue-900/20 p-4 space-y-3">
                  <div class="text-sm text-dark-text-secondary">
                    1. Open this link and sign in with your Claude account:
                  </div>
                  <div class="flex items-center gap-2">
                    <a href={claudeAuthURL} target="_blank" rel="noopener noreferrer" class="text-sm font-medium text-blue-400 hover:text-blue-300 underline break-all">
                      {claudeAuthURL.length > 80 ? claudeAuthURL.substring(0, 80) + '...' : claudeAuthURL}
                    </a>
                    <button
                      type="button"
                      onclick={() => { navigator.clipboard.writeText(claudeAuthURL); addToast('URL copied to clipboard'); }}
                      class="shrink-0 px-2 py-1 text-xs border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary"
                    >
                      Copy
                    </button>
                  </div>
                  <div class="text-sm text-dark-text-secondary mt-2">
                    2. After authorizing, you'll see a code on the page. Paste it here:
                  </div>
                  <div class="flex items-center gap-2">
                    <input
                      type="text"
                      bind:value={claudeAuthCode}
                      placeholder="Paste authorization code here"
                      class="flex-1 border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                    />
                    <button
                      type="button"
                      onclick={handleClaudeAuthSubmit}
                      disabled={claudeAuthSubmitting || !claudeAuthCode.trim()}
                      class="flex items-center gap-1.5 px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover disabled:opacity-50 disabled:cursor-not-allowed"
                    >
                      {#if claudeAuthSubmitting}
                        <RefreshCw size={13} class="animate-spin" />
                        Authorizing...
                      {:else}
                        <Check size={13} />
                        Submit
                      {/if}
                    </button>
                  </div>
                  <button
                    type="button"
                    onclick={resetClaudeAuth}
                    class="text-xs text-dark-text-muted hover:text-dark-text-secondary"
                  >
                    Cancel
                  </button>
                </div>
              {:else if claudeTokenMode}
                <!-- Token paste mode -->
                <div class="border border-amber-800 bg-amber-900/20 p-4 space-y-3">
                  <div class="text-sm font-medium text-dark-text">Paste Tokens from Claude Code CLI</div>
                  <div class="text-xs text-dark-text-muted leading-relaxed">
                    Extract tokens from Claude Code CLI. On macOS run:<br/>
                    <code class="text-xs bg-dark-elevated px-1.5 py-0.5 mt-1 inline-block font-mono">security find-generic-password -s "Claude Code-credentials" -w | python3 -c "import json,sys; d=json.loads(sys.stdin.read()); o=d.get('claudeAiOauth',d); print('Access:', o['accessToken']); print('Refresh:', o['refreshToken'])"</code>
                    <br/>On Linux:<br/>
                    <code class="text-xs bg-dark-elevated px-1.5 py-0.5 mt-1 inline-block font-mono">cat ~/.claude/.credentials.json | python3 -c "import json,sys; d=json.loads(sys.stdin.read()); o=d.get('claudeAiOauth',d); print('Access:', o['accessToken']); print('Refresh:', o['refreshToken'])"</code>
                  </div>
                  <div class="space-y-2">
                    <input
                      type="password"
                      bind:value={claudeTokenAccess}
                      placeholder="Access Token"
                      autocomplete="off"
                      class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                    />
                    <input
                      type="password"
                      bind:value={claudeTokenRefresh}
                      placeholder="Refresh Token"
                      autocomplete="off"
                      class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm font-mono focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                    />
                  </div>
                  <div class="flex items-center gap-2">
                    <button
                      type="button"
                      onclick={handleClaudeTokenSubmit}
                      disabled={claudeTokenSubmitting || !claudeTokenAccess.trim() || !claudeTokenRefresh.trim()}
                      class="flex items-center gap-1.5 px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover disabled:opacity-50 disabled:cursor-not-allowed"
                    >
                      {#if claudeTokenSubmitting}
                        <RefreshCw size={13} class="animate-spin" />
                        Saving...
                      {:else}
                        <Check size={13} />
                        Save Tokens
                      {/if}
                    </button>
                    <button
                      type="button"
                      onclick={() => { claudeTokenMode = false; claudeTokenAccess = ''; claudeTokenRefresh = ''; }}
                      class="text-xs text-dark-text-muted hover:text-dark-text-secondary"
                    >
                      Cancel
                    </button>
                  </div>
                </div>
              {:else if editingKey && formHasStoredKey}
                <!-- Already authorized -->
                <div class="flex flex-wrap items-center gap-2">
                  <span class="inline-flex items-center gap-1.5 text-sm text-green-400 bg-green-900/30 border border-green-800 px-3 py-1.5">
                    <svg class="w-3.5 h-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 13l4 4L19 7"/></svg>
                    Authorized via Claude
                  </span>
                  <button
                    type="button"
                    onclick={handleClaudeAuth}
                    class="flex items-center gap-1.5 px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text"
                  >
                    <LogIn size={13} />
                    Re-authorize
                  </button>
                  <button
                    type="button"
                    onclick={() => { claudeTokenMode = true; }}
                    class="flex items-center gap-1.5 px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text"
                  >
                    <KeyRound size={13} />
                    Paste Token
                  </button>
                  <button
                    type="button"
                    onclick={handleClaudeSync}
                    disabled={claudeSyncing}
                    class="flex items-center gap-1.5 px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text disabled:opacity-50"
                  >
                    {#if claudeSyncing}
                      <RefreshCw size={13} class="animate-spin" />
                      Syncing...
                    {:else}
                      <DownloadCloud size={13} />
                      Sync from CLI
                    {/if}
                  </button>
                </div>
              {:else if editingKey}
                <!-- Not yet authorized, editing existing provider -->
                <div class="flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    onclick={handleClaudeAuth}
                    class="flex items-center gap-1.5 px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover"
                  >
                    <LogIn size={14} />
                    Authorize with Claude
                  </button>
                  <button
                    type="button"
                    onclick={() => { claudeTokenMode = true; }}
                    class="flex items-center gap-1.5 px-3 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text"
                  >
                    <KeyRound size={14} />
                    Paste Token
                  </button>
                  <button
                    type="button"
                    onclick={handleClaudeSync}
                    disabled={claudeSyncing}
                    class="flex items-center gap-1.5 px-3 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text disabled:opacity-50"
                  >
                    {#if claudeSyncing}
                      <RefreshCw size={14} class="animate-spin" />
                      Syncing...
                    {:else}
                      <DownloadCloud size={14} />
                      Sync from CLI
                    {/if}
                  </button>
                </div>
                <div class="text-xs text-dark-text-muted mt-1.5">
                  Browser login, paste tokens manually, or auto-sync from Claude Code CLI
                </div>
              {:else}
                <!-- New provider, not yet saved -->
                <div class="text-sm text-dark-text-muted py-1.5">
                  Save the provider first, then authorize via browser, paste tokens, or sync from Claude Code CLI.
                </div>
              {/if}
            </div>
          </div>
        {:else}
          <!-- Standard API Key input -->
          <div class="grid grid-cols-4 gap-3 items-center">
            <label for="form-apikey" class="text-sm font-medium text-dark-text-secondary">API Key</label>
            <input
              id="form-apikey"
              type="password"
              autocomplete="off"
              bind:value={formApiKey}
              placeholder={formHasStoredKey ? '(stored - leave blank to keep)' : isVertexType ? '(not used - see Service account below)' : activePreset?.id === 'ollama' ? '(not needed)' : activePreset?.id === 'google-ai' ? 'AIza...' : activePreset?.id === 'github-models' ? 'github_pat_...' : 'sk-...'}
              class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
            />
          </div>
        {/if}

        <!-- Google service-account key (vertex / vertex-gemini) -->
        {#if isVertexType}
          <div class="grid grid-cols-4 gap-3 items-start">
            <span class="pt-1.5 text-sm font-medium text-dark-text-secondary">Service account</span>
            <div class="col-span-3 space-y-2">
              {#if formHasStoredCredentials && !formCredentialsJSON}
                <div class="flex flex-wrap items-center gap-2 border border-dark-border bg-dark-base px-3 py-2 text-xs">
                  {#if clearStoredCredentials}
                    <span class="text-amber-400">
                      The stored key will be removed on save; this provider will use the server's Application Default Credentials.
                    </span>
                    <button type="button" onclick={() => (clearStoredCredentials = false)} class="underline">Keep it</button>
                  {:else}
                    <KeyRound size={13} class="shrink-0 text-dark-text-muted" />
                    <span class="text-dark-text-secondary">A service-account key is stored and encrypted. Upload or paste another to replace it.</span>
                    <button type="button" onclick={() => (clearStoredCredentials = true)} class="underline text-red-400">Remove</button>
                  {/if}
                </div>
              {/if}

              <div class="flex flex-wrap items-center gap-2">
                <input
                  bind:this={credentialsFileInput}
                  type="file"
                  accept="application/json,.json"
                  onchange={onCredentialsFile}
                  class="hidden"
                />
                <button
                  type="button"
                  onclick={() => credentialsFileInput?.click()}
                  class="inline-flex items-center gap-1.5 border border-dark-border-subtle px-2.5 py-1.5 text-xs text-dark-text-secondary hover:bg-dark-highest"
                >
                  <DownloadCloud size={13} class="shrink-0" />
                  Upload key file
                </button>
                {#if formCredentialsJSON}
                  <button type="button" onclick={discardCredentialsInput} class="text-xs underline text-dark-text-muted">
                    Discard
                  </button>
                {/if}
              </div>

              <textarea
                id="form-credentials-json"
                rows="4"
                spellcheck="false"
                autocomplete="off"
                value={formCredentialsJSON}
                oninput={(e) => applyCredentialsJSON((e.currentTarget as HTMLTextAreaElement).value)}
                placeholder={formHasStoredCredentials
                  ? '(stored - leave blank to keep the current key)'
                  : '{"type":"service_account","project_id":"...","private_key":"..."}'}
                class="w-full border border-dark-border-subtle px-3 py-1.5 font-mono text-xs focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
              ></textarea>

              {#if credentialsError}
                <p class="text-xs text-red-400">{credentialsError}</p>
              {:else}
                <p class="text-xs text-dark-text-muted">
                  Optional. The key is encrypted at rest and belongs to this provider, so each workspace can use its own
                  Google identity. Leave it empty to use the server's Application Default Credentials
                  (<span class="font-mono">GOOGLE_APPLICATION_CREDENTIALS</span>, gcloud, or the GCE metadata server),
                  which every workspace shares. The token exchange goes through the Proxy set below.
                </p>
              {/if}
            </div>
          </div>
        {/if}

        <!-- Base URL -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <label for="form-baseurl" class="text-sm font-medium text-dark-text-secondary">Base URL</label>
          <input
            id="form-baseurl"
            type="text"
            bind:value={formBaseUrl}
            placeholder={isVertexType
              ? '(derived from the project and region below)'
              : activePreset?.id === 'google-ai'
              ? '(default: https://generativelanguage.googleapis.com)'
              : 'https://api.example.com/v1/chat/completions'}
            class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
          />
        </div>

        {#if developerSpaceAllowed}
          <!-- Developer Space -->
          <div class="grid grid-cols-4 gap-3 items-start">
            <label for="form-developer-space" class="text-sm font-medium text-dark-text-secondary pt-1.5">Runs in</label>
            <div class="col-span-3 space-y-1">
              <select
                id="form-developer-space"
                bind:value={formDeveloperSpace}
                class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text"
              >
                <option value="">The network (Base URL as written)</option>
                {#each developerSpaces as space (space.id)}
                  <option value={space.id}>Developer Space: {space.name}{space.kind === 'machine' ? ' (computer)' : ''}</option>
                {/each}
                {#if formDeveloperSpace && !developerSpaces.some(s => s.id === formDeveloperSpace)}
                  <option value={formDeveloperSpace}>A space that no longer exists</option>
                {/if}
              </select>
              {#if formDeveloperSpace}
                <p class="text-xs text-dark-text-muted">
                  AT reaches the model server through the space, as if from its terminal: set Base URL to its address there, e.g.
                  <span class="font-mono">http://127.0.0.1:11434/v1/chat/completions</span> for Ollama. No port is published. The provider stays
                  personal, and the space must be running.
                </p>
                {#if developerSpaceURLProblem}<p class="text-xs text-[var(--oc-red)]">{developerSpaceURLProblem}</p>{/if}
              {/if}
            </div>
          </div>
        {/if}

        {#if !(developerSpaceAllowed && formDeveloperSpace)}
        <!-- Proxy -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <label for="form-proxy" class="text-sm font-medium text-dark-text-secondary">Proxy</label>
          <input
            id="form-proxy"
            type="text"
            bind:value={formProxy}
            placeholder="e.g., http://proxy:8080 or socks5://127.0.0.1:1080"
            class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
          />
        </div>

        <!-- Insecure Skip Verify -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <span class="text-sm font-medium text-dark-text-secondary">Skip TLS Verify</span>
          <label class="col-span-3 flex items-center gap-2 cursor-pointer">
            <input
              type="checkbox"
              bind:checked={formInsecureSkipVerify}
              class="accent-accent w-4 h-4"
            />
            <span class="text-sm text-dark-text-secondary">Disable certificate verification (insecure)</span>
          </label>
        </div>
        {/if}

        {#if (formType === 'openai' && !formAuthType) || formType === 'anthropic'}
          {@const sel = 'col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text'}
          {@const openaiKey = formType === 'openai' && !formAuthType}
          <!-- Compatibility (collapsible): endpoint quirks, OpenCode's `compatibility`. -->
          <div class="border-t border-dark-border pt-4">
            <button type="button" onclick={() => (showCompatSection = !showCompatSection)} class="flex items-center gap-2 text-sm font-medium text-dark-text-secondary hover:text-dark-text">
              <ChevronDown size={14} class={showCompatSection ? '' : '-rotate-90'} />
              Compatibility (optional)
            </button>
            <p class="text-xs text-dark-text-faint mt-1 ml-6">Request and response quirks of this endpoint, like OpenCode's <code>compatibility</code>. Leave a field on Default unless the endpoint needs it.</p>
            {#if showCompatSection}
              <div class="mt-3 ml-6 space-y-3">
                {#if openaiKey}
                  <div class="grid grid-cols-4 gap-3 items-start">
                    <label for="form-wire-api" class="pt-1.5 text-sm font-medium text-dark-text-secondary">Chat API</label>
                    <div class="col-span-3 space-y-1">
                      <select id="form-wire-api" bind:value={formCompat.wire_api} class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text">
                        <option value="">Automatic (Chat Completions; Responses for OpenAI's Responses-only models)</option>
                        <option value="chat">Chat Completions (/chat/completions)</option>
                        <option value="responses">Responses (/responses)</option>
                      </select>
                      <p class="text-xs text-dark-text-muted">Automatic sends Codex, pro and deep-research models on api.openai.com to /responses, which is the only API that serves them. Choose Responses for a host that serves it for every model.</p>
                    </div>
                  </div>
                  <div class="grid grid-cols-4 gap-3 items-start">
                    <label for="form-cache-format" class="pt-1.5 text-sm font-medium text-dark-text-secondary">Cache format</label>
                    <div class="col-span-3 space-y-1">
                      <select id="form-cache-format" bind:value={formCompat.cache_format} class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text">
                        <option value="">OpenAI (automatic, no markers)</option>
                        <option value="anthropic">Anthropic (cache_control markers)</option>
                      </select>
                      <p class="text-xs text-dark-text-muted">Choose Anthropic when this endpoint serves Claude through the OpenAI format (LiteLLM, OpenRouter, a company gateway): without cache_control markers nothing is cached.</p>
                    </div>
                  </div>
                {/if}
                {#if formType === 'anthropic' || formCompat.cache_format === 'anthropic'}
                  <div class="grid grid-cols-4 gap-3 items-start">
                    <label for="form-cache-ttl" class="pt-1.5 text-sm font-medium text-dark-text-secondary">Cache lifetime</label>
                    <div class="col-span-3 space-y-1">
                      <select id="form-cache-ttl" bind:value={formCompat.cache_ttl} class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text">
                        <option value="">Default (5 minutes)</option>
                        <option value="5m">5 minutes</option>
                        <option value="1h">1 hour</option>
                      </select>
                      <p class="text-xs text-dark-text-muted">A longer lifetime survives longer pauses but costs more to write (Anthropic: 2× input price for 1 hour, 1.25× for 5 minutes).</p>
                    </div>
                  </div>
                {/if}
                {#if formType === 'anthropic' && !formAuthType}
                  <div class="grid grid-cols-4 gap-3 items-start">
                    <label for="form-web-search" class="pt-1.5 text-sm font-medium text-dark-text-secondary">Web search</label>
                    <div class="col-span-3 space-y-1">
                      <select id="form-web-search" bind:value={formCompat.web_search} class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text">
                        <option value="">Basic (web_search_20250305)</option>
                        <option value="dynamic">Dynamic filtering (web_search_20260318)</option>
                      </select>
                      <p class="text-xs text-dark-text-muted">Used when an agent has a web_search tool. Dynamic filtering lets Claude filter results with code before they enter the context, which saves tokens on search-heavy work. It needs Claude 4.6 or later on Anthropic's own API (not Google-managed Vertex or Azure-hosted Foundry), and is not covered by zero data retention or HIPAA by default.</p>
                    </div>
                  </div>
                {/if}
                {#if openaiKey}
                  <div class="grid grid-cols-4 gap-3 items-start">
                    <label for="form-reasoning-field" class="pt-1.5 text-sm font-medium text-dark-text-secondary">Reasoning field</label>
                    <div class="col-span-3 space-y-1">
                      <input id="form-reasoning-field" list="reasoning-fields" bind:value={formCompat.reasoning_field} placeholder="Default (reasoning_content, reasoning, reasoning_text)" spellcheck="false" class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text placeholder-dark-text-muted" />
                      <datalist id="reasoning-fields"><option value="reasoning_content"></option><option value="reasoning"></option><option value="reasoning_text"></option></datalist>
                      <p class="text-xs text-dark-text-muted">The assistant-message field carrying the model's thinking. It is read first and used when prior thinking is sent back.</p>
                    </div>
                  </div>
                  <div class="grid grid-cols-4 gap-3 items-center">
                    <label for="form-require-reasoning" class="text-sm font-medium text-dark-text-secondary">Send reasoning back</label>
                    <select id="form-require-reasoning" bind:value={formCompat.require_reasoning} class={sel}>
                      <option value="">Default (on when a reasoning field is set)</option>
                      <option value="on">Always, empty when there was none</option>
                      <option value="off">Only when present</option>
                    </select>
                  </div>
                  <div class="grid grid-cols-4 gap-3 items-center">
                    <label for="form-max-tokens-field" class="text-sm font-medium text-dark-text-secondary">Output limit field</label>
                    <select id="form-max-tokens-field" bind:value={formCompat.max_tokens_field} class={sel}>
                      <option value="">Default (as the caller sends it)</option>
                      <option value="max_tokens">max_tokens</option>
                      <option value="max_completion_tokens">max_completion_tokens</option>
                    </select>
                  </div>
                  <div class="grid grid-cols-4 gap-3 items-center">
                    <label for="form-stream-usage" class="text-sm font-medium text-dark-text-secondary">Usage in stream</label>
                    <select id="form-stream-usage" bind:value={formCompat.stream_usage} class={sel}>
                      <option value="">Default (send stream_options.include_usage)</option>
                      <option value="on">Send</option>
                      <option value="off">Do not send (endpoint rejects it)</option>
                    </select>
                  </div>
                  <div class="grid grid-cols-4 gap-3 items-center">
                    <label for="form-prompt-cache-key" class="text-sm font-medium text-dark-text-secondary">Prompt cache key</label>
                    <select id="form-prompt-cache-key" bind:value={formCompat.prompt_cache_key} class={sel}>
                      <option value="">Default (only to hosts known to accept it)</option>
                      <option value="on">Send prompt_cache_key</option>
                      <option value="off">Never send</option>
                    </select>
                  </div>
                  <div class="grid grid-cols-4 gap-3 items-center">
                    <label for="form-assistant-after-tool" class="text-sm font-medium text-dark-text-secondary">Assistant after tool</label>
                    <select id="form-assistant-after-tool" bind:value={formCompat.require_assistant_after_tool} class={sel}>
                      <option value="">Default (off)</option>
                      <option value="on">Insert an assistant turn between a tool result and the next user message (Mistral)</option>
                      <option value="off">Off</option>
                    </select>
                  </div>
                {/if}
              </div>
            {/if}
          </div>
        {/if}

        <ProviderQuota bind:value={formQuota} providerKey={editingPersonalId || editingKey || ''} personal={!!editingPersonalId} prefix="provider-quota" />

        <!-- Rate Limit (collapsible) -->
        <div class="border-t border-dark-border pt-4">
          <button
            type="button"
            onclick={() => (showRateLimitSection = !showRateLimitSection)}
            class="flex items-center gap-2 text-sm font-medium text-dark-text-secondary hover:text-dark-text"
          >
            <ChevronDown size={14} class={showRateLimitSection ? '' : '-rotate-90'} />
            Rate Limit (optional)
          </button>
          <p class="text-xs text-dark-text-faint mt-1 ml-6">
            Throttles ALL traffic through this provider (agent calls and gateway proxy). Leave blank for unlimited.
            For Claude Pro/Max try: max_concurrent=1, requests_per_minute=5, input_tokens_per_minute=30000.
          </p>
          {#if showRateLimitSection}
            <div class="mt-3 ml-6 space-y-3">
              <div class="grid grid-cols-4 gap-3 items-center">
                <label for="form-rl-mc" class="text-sm font-medium text-dark-text-secondary">Max concurrent</label>
                <input
                  id="form-rl-mc"
                  type="number"
                  min="0"
                  bind:value={formRateLimitMaxConcurrent}
                  placeholder="0 = unlimited"
                  class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                />
              </div>
              <div class="grid grid-cols-4 gap-3 items-center">
                <label for="form-rl-rpm" class="text-sm font-medium text-dark-text-secondary">Requests / min</label>
                <input
                  id="form-rl-rpm"
                  type="number"
                  min="0"
                  bind:value={formRateLimitRPM}
                  placeholder="0 = unlimited"
                  class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                />
              </div>
              <div class="grid grid-cols-4 gap-3 items-center">
                <label for="form-rl-itpm" class="text-sm font-medium text-dark-text-secondary">Input tokens / min</label>
                <input
                  id="form-rl-itpm"
                  type="number"
                  min="0"
                  bind:value={formRateLimitITPM}
                  placeholder="0 = unlimited"
                  class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                />
              </div>
              <div class="grid grid-cols-4 gap-3 items-center">
                <label for="form-rl-wto" class="text-sm font-medium text-dark-text-secondary">Wait timeout (ms)</label>
                <input
                  id="form-rl-wto"
                  type="number"
                  min="0"
                  bind:value={formRateLimitWaitTimeoutMs}
                  placeholder="default 60000"
                  class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                />
              </div>
              <div class="grid grid-cols-4 gap-3 items-center">
                <label for="form-rl-rac" class="text-sm font-medium text-dark-text-secondary">Retry-After cap (ms)</label>
                <input
                  id="form-rl-rac"
                  type="number"
                  min="-1"
                  bind:value={formRateLimitRetryAfterCapMs}
                  placeholder="default 60000, -1 = no cap"
                  class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                />
              </div>
            </div>
          {/if}
        </div>

        <!-- Model -->
        <div class="grid grid-cols-4 gap-3 items-center">
          <label for="form-model" class="text-sm font-medium text-dark-text-secondary">Default Model</label>
          <input
            id="form-model"
            type="text"
            bind:value={formModel}
            placeholder="Uses the first listed model when empty"
            class="col-span-3 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
          />
        </div>

        <!-- Models -->
        <!-- One column on phones: the form clips overflow, so a fixed 4-column
             row pushed the Fetch button out of view on narrow screens. -->
        <div class="grid grid-cols-1 sm:grid-cols-4 gap-3">
          <span class="text-sm font-medium text-dark-text-secondary sm:pt-1.5">Models</span>
          <div class="sm:col-span-3 min-w-0 space-y-2">
            {#each formModels as model, i}
              <div class="flex gap-2 items-center">
                <span class="flex-1 min-w-0 truncate border border-dark-border bg-dark-elevated px-3 py-1.5 text-sm font-mono text-dark-text-secondary" title={model}>{model}</span>
                <button
                  type="button"
                  onclick={() => removeModel(i)}
                  class="p-1.5 border border-dark-border-subtle hover:bg-red-900/30 hover:border-red-800 hover:text-red-400 text-dark-text-faint"
                >
                  <X size={12} />
                </button>
              </div>
            {/each}
            <div class="flex flex-wrap gap-2">
              <input
                type="text"
                bind:value={newModelInput}
                placeholder="model name"
                onkeydown={(e) => { if (e.key === 'Enter') { e.preventDefault(); addModel(); } }}
                class="min-w-0 flex-1 basis-40 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
              />
              <button
                type="button"
                onclick={addModel}
                class="px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text shrink-0"
              >
                + Add
              </button>
              <button
                type="button"
                onclick={handleDiscoverModels}
                disabled={discoveringModels}
                class="flex items-center gap-1.5 px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text disabled:opacity-50 disabled:cursor-not-allowed shrink-0"
                title="Fetch available models from the provider using the API key above"
              >
                <RefreshCw size={13} class={discoveringModels ? 'animate-spin' : ''} />
                {discoveringModels ? 'Fetching...' : 'Fetch'}
              </button>
            </div>
          </div>
        </div>

        <!-- Model token limits -->
        <div class="border border-dark-border">
          <button
            type="button"
            onclick={() => showModelLimitsSection = !showModelLimitsSection}
            class="w-full flex items-center justify-between px-3 py-2 bg-dark-base text-left"
          >
            <span>
              <span class="block text-sm font-medium text-dark-text-secondary">Model token limits</span>
              <span class="block text-xs text-dark-text-muted">Advertised to clients through the gateway model catalog</span>
            </span>
            <ChevronDown size={15} class={showModelLimitsSection ? 'rotate-180' : ''} />
          </button>
          {#if showModelLimitsSection}
            <div class="p-3 space-y-3 border-t border-dark-border">
              <p class="text-xs text-dark-text-muted">
                Set both values only when the upstream limit is known. These values guide client-side compaction; they do not create a usage quota.
              </p>
              {#if modelLimitModels.length === 0}
                <p class="text-xs text-dark-text-muted">Enter a default model or add models above first.</p>
              {:else}
                <div class="hidden sm:grid sm:grid-cols-[minmax(0,1fr)_8rem_8rem] gap-2 text-xs font-medium text-dark-text-muted">
                  <span>Model</span>
                  <span>Context tokens</span>
                  <span>Max output</span>
                </div>
                {#each modelLimitModels as model}
                  <div class="grid grid-cols-2 sm:grid-cols-[minmax(0,1fr)_8rem_8rem] gap-2 items-center">
                    <span class="col-span-2 sm:col-span-1 truncate font-mono text-xs text-dark-text-secondary" title={model}>{model}</span>
                    <input
                      type="number"
                      min="1"
                      step="1"
                      value={formModelLimits[model]?.context || ''}
                      oninput={(e) => setModelLimit(model, 'context', e.currentTarget.value)}
                      placeholder="1000000"
                      aria-label={`${model} context tokens`}
                      class="border border-dark-border-subtle px-2 py-1.5 text-xs focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                    />
                    <input
                      type="number"
                      min="1"
                      step="1"
                      value={formModelLimits[model]?.output || ''}
                      oninput={(e) => setModelLimit(model, 'output', e.currentTarget.value)}
                      placeholder="128000"
                      aria-label={`${model} maximum output tokens`}
                      class="border border-dark-border-subtle px-2 py-1.5 text-xs focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                    />
                  </div>
                {/each}
              {/if}
            </div>
          {/if}
        </div>

        <!-- Model pricing -->
        <div class="border border-dark-border">
          <button
            type="button"
            onclick={() => showModelPricingSection = !showModelPricingSection}
            class="w-full flex items-center justify-between px-3 py-2 bg-dark-base text-left"
          >
            <span>
              <span class="block text-sm font-medium text-dark-text-secondary">Model pricing</span>
              <span class="block text-xs text-dark-text-muted">USD per 1M tokens — used for usage cost, budgets and the gateway model catalog</span>
            </span>
            <ChevronDown size={15} class={showModelPricingSection ? 'rotate-180' : ''} />
          </button>
          {#if showModelPricingSection}
            <div class="p-3 space-y-3 border-t border-dark-border">
              <p class="text-xs text-dark-text-muted">
                Leave a row empty when the model has no known price; enter 0 for a free model. A price set by an installation administrator on the Pricing page for this provider and model takes precedence.
              </p>
              {#if pricedModels.length === 0}
                <p class="text-xs text-dark-text-muted">Enter a default model or add models above first.</p>
              {:else}
                <div class="hidden sm:grid sm:grid-cols-[minmax(0,1fr)_6rem_6rem_6rem_6rem] gap-2 text-xs font-medium text-dark-text-muted">
                  <span>Model</span>
                  <span>Input</span>
                  <span>Output</span>
                  <span>Cache read</span>
                  <span>Cache write</span>
                </div>
                {#each pricedModels as model}
                  <div class="grid grid-cols-2 sm:grid-cols-[minmax(0,1fr)_6rem_6rem_6rem_6rem] gap-2 items-center">
                    <span class="col-span-2 sm:col-span-1 truncate font-mono text-xs text-dark-text-secondary" title={model}>{model}</span>
                    {#each [['input', 'Input', '3'], ['output', 'Output', '15'], ['cache_read', 'Cache read', '0.3'], ['cache_write', 'Cache write', '3.75']] as [field, label, placeholder]}
                      <input
                        type="number"
                        min="0"
                        step="any"
                        value={formModelPricing[model]?.[field as keyof ModelPriceForm] || ''}
                        oninput={(e) => formModelPricing = setPriceField(formModelPricing, model, field as keyof ModelPriceForm, e.currentTarget.value)}
                        {placeholder}
                        aria-label={`${model} ${label.toLowerCase()} price per 1M tokens`}
                        class="border border-dark-border-subtle px-2 py-1.5 text-xs focus:outline-none focus:ring-2 focus:ring-accent/20 bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                      />
                    {/each}
                  </div>
                {/each}
              {/if}
            </div>
          {/if}
        </div>

        <!-- Model capabilities -->
        <div class="border border-dark-border">
          <button
            type="button"
            onclick={() => showModelCapabilitiesSection = !showModelCapabilitiesSection}
            class="w-full flex items-center justify-between px-3 py-2 bg-dark-base text-left"
          >
            <span>
              <span class="block text-sm font-medium text-dark-text-secondary">Model capabilities</span>
              <span class="block text-xs text-dark-text-muted">Accepted input, output, reasoning levels and features, per model — used by Chats, Agents, OpenCode and other gateway clients</span>
            </span>
            <ChevronDown size={15} class={showModelCapabilitiesSection ? 'rotate-180' : ''} />
          </button>
          {#if showModelCapabilitiesSection}
            <div class="p-3 space-y-3 border-t border-dark-border">
              <p class="text-xs text-dark-text-muted">
                Automatic uses AT's known model families and the providers' published per-model tables. Override it when a compatible endpoint serves an unrecognised model or a deployment differs from the standard model.
              </p>
              {#if modelLimitModels.length === 0}
                <p class="text-xs text-dark-text-muted">Enter a default model or add models above first.</p>
              {:else}
                {#each modelLimitModels as model}
                  {@const open = openCapabilityModel === model}
                  {@const override = capabilityOverride(model)}
                  {@const detected = detectedCapabilities[model]}
                  {@const inputs = effectiveInputs(model)}
                  {@const inputsManual = !!override.input_modalities}
                  {@const outputsManual = !!override.output_modalities}
                  {@const outputs = override.output_modalities ?? detected?.output_modalities}
                  {@const mode = reasoningMode(model)}
                  <div class="border border-dark-border">
                    <button
                      type="button"
                      onclick={() => openCapabilityModel = open ? null : model}
                      aria-expanded={open}
                      class="w-full flex items-center gap-3 px-3 py-2 text-left hover:bg-dark-elevated"
                    >
                      <span class="min-w-0 flex-1">
                        <span class="block truncate font-mono text-xs text-dark-text-secondary">{model}</span>
                        <span class="block truncate text-[11px] text-dark-text-muted">{capabilitySummary(model)}</span>
                      </span>
                      {#if formModelCapabilities[model]}
                        <span class="shrink-0 border border-amber-800 px-1.5 py-0.5 text-[10px] text-amber-400">Overridden</span>
                      {:else if !detected}
                        <span class="shrink-0 border border-dark-border-subtle px-1.5 py-0.5 text-[10px] text-dark-text-muted">Not recognised</span>
                      {/if}
                      <ChevronDown size={14} class={`shrink-0 text-dark-text-muted ${open ? 'rotate-180' : ''}`} />
                    </button>
                    {#if open}
                      <div class="border-t border-dark-border p-3 space-y-4 text-xs">
                        <!-- Inputs -->
                        <div class="space-y-1.5">
                          <div class="flex items-center justify-between gap-2">
                            <span class="font-medium text-dark-text-secondary">Accepted input</span>
                            <select
                              value={inputsManual ? 'manual' : 'auto'}
                              onchange={(e) => setModalitiesMode(model, 'input_modalities', e.currentTarget.value === 'manual')}
                              aria-label={`${model} input mode`}
                              class="border border-dark-border-subtle px-2 py-1 text-xs bg-dark-elevated text-dark-text"
                            >
                              <option value="auto">Automatic</option>
                              <option value="manual">Choose</option>
                            </select>
                          </div>
                          <div class="flex flex-wrap gap-1.5" role="group" aria-label={`${model} input modalities`}>
                            {#each INPUT_MODALITIES as modality}
                              {@const on = !!inputs?.includes(modality)}
                              <button
                                type="button"
                                aria-pressed={on}
                                disabled={!inputsManual || modality === 'text'}
                                onclick={() => toggleModality(model, 'input_modalities', modality)}
                                class={['px-2 py-1 border disabled:cursor-default', on ? 'border-accent bg-accent text-dark-base' : 'border-dark-border-subtle text-dark-text-muted', inputsManual && modality !== 'text' ? 'hover:opacity-80' : 'opacity-80']}
                              >{modality}</button>
                            {/each}
                          </div>
                          <p class="text-[11px] text-dark-text-muted">
                            {#if !inputsManual && !inputs}
                              Not recognised: every attachment is allowed and the provider decides. Choose to declare what this model reads.
                            {:else}
                              Attachments outside this list are refused before the request is sent. Text files (txt, md, csv, sql, code…) are text and need no entry.
                            {/if}
                          </p>
                        </div>

                        <!-- Outputs -->
                        <div class="space-y-1.5">
                          <div class="flex items-center justify-between gap-2">
                            <span class="font-medium text-dark-text-secondary">Output</span>
                            <select
                              value={outputsManual ? 'manual' : 'auto'}
                              onchange={(e) => setModalitiesMode(model, 'output_modalities', e.currentTarget.value === 'manual')}
                              aria-label={`${model} output mode`}
                              class="border border-dark-border-subtle px-2 py-1 text-xs bg-dark-elevated text-dark-text"
                            >
                              <option value="auto">Automatic</option>
                              <option value="manual">Choose</option>
                            </select>
                          </div>
                          <div class="flex flex-wrap gap-1.5" role="group" aria-label={`${model} output modalities`}>
                            {#each OUTPUT_MODALITIES as modality}
                              {@const on = !!outputs?.includes(modality)}
                              <button
                                type="button"
                                aria-pressed={on}
                                disabled={!outputsManual}
                                onclick={() => toggleModality(model, 'output_modalities', modality)}
                                class={['px-2 py-1 border disabled:cursor-default', on ? 'border-accent bg-accent text-dark-base' : 'border-dark-border-subtle text-dark-text-muted', outputsManual ? 'hover:opacity-80' : 'opacity-80']}
                              >{modality}</button>
                            {/each}
                          </div>
                        </div>

                        <!-- Reasoning -->
                        <div class="space-y-1.5">
                          <div class="flex items-center justify-between gap-2">
                            <span class="font-medium text-dark-text-secondary">Reasoning</span>
                            <select
                              value={mode}
                              onchange={(e) => setModelReasoningMode(model, e.currentTarget.value as 'auto' | 'none' | 'manual')}
                              disabled={reasoningLevelsForType.length === 0}
                              aria-label={`${model} reasoning mode`}
                              class="border border-dark-border-subtle px-2 py-1 text-xs bg-dark-elevated text-dark-text disabled:bg-dark-base disabled:text-dark-text-muted"
                            >
                              <option value="auto">Automatic</option>
                              <option value="none">Not reasoning</option>
                              <option value="manual">Choose levels</option>
                            </select>
                          </div>
                          {#if mode === 'manual'}
                            <div class="flex flex-wrap gap-1.5" role="group" aria-label={`${model} reasoning levels`}>
                              {#each reasoningLevelsForType as effort}
                                {@const on = !!override.reasoning_efforts?.includes(effort)}
                                <button
                                  type="button"
                                  aria-pressed={on}
                                  onclick={() => toggleModelReasoningLevel(model, effort)}
                                  class={['px-2 py-1 border', on ? 'border-accent bg-accent text-dark-base' : 'border-dark-border-subtle text-dark-text-secondary hover:bg-dark-elevated']}
                                >{effort}</button>
                              {/each}
                            </div>
                          {:else if mode === 'auto'}
                            <p class="text-[11px] text-dark-text-muted">
                              {#if reasoningLevelsForType.length === 0}
                                This provider type has no reasoning control.
                              {:else if detected?.reasoning_efforts && detected.reasoning_efforts.length > 0}
                                Detected: {detected.reasoning_efforts.join(', ')}
                              {:else if detected?.reasoning_efforts}
                                Detected: not a reasoning model
                              {:else}
                                Not recognised: pickers offer every level this provider type supports, and gateway clients get no reasoning metadata.
                              {/if}
                            </p>
                          {/if}
                        </div>

                        <!-- Features -->
                        <div class="space-y-1.5">
                          <span class="font-medium text-dark-text-secondary">Features</span>
                          <div class="grid grid-cols-1 sm:grid-cols-2 gap-1.5">
                            {#each MODEL_FEATURES as feature}
                              {@const state = featureState(model, feature.key)}
                              {@const auto = detected?.features?.[feature.key]}
                              <label class="flex items-center justify-between gap-2 border border-dark-border px-2 py-1">
                                <span class="text-dark-text-secondary">{feature.label}</span>
                                <select
                                  value={state}
                                  onchange={(e) => setFeature(model, feature.key, e.currentTarget.value as 'auto' | 'yes' | 'no')}
                                  class="border border-dark-border-subtle px-1.5 py-0.5 text-xs bg-dark-elevated text-dark-text"
                                >
                                  <option value="auto">Auto ({auto === undefined ? 'unknown' : auto ? 'yes' : 'no'})</option>
                                  <option value="yes">Yes</option>
                                  <option value="no">No</option>
                                </select>
                              </label>
                            {/each}
                          </div>
                        </div>

                        {#if formModelCapabilities[model]}
                          <div class="flex justify-end">
                            <button type="button" onclick={() => resetCapabilities(model)} class="border border-dark-border-subtle px-2 py-1 hover:bg-dark-elevated">Reset to automatic</button>
                          </div>
                        {/if}
                      </div>
                    {/if}
                  </div>
                {/each}
              {/if}
            </div>
          {/if}
        </div>

        <!-- Embedding Models -->
        <div class="grid grid-cols-1 sm:grid-cols-4 gap-3">
          <span class="text-sm font-medium text-dark-text-secondary sm:pt-1.5">Embedding Models</span>
          <div class="sm:col-span-3 min-w-0 space-y-2">
            {#if formAuthType === 'chatgpt'}
              <p class="text-sm text-dark-text-secondary leading-6">
                ChatGPT/Codex does not support embeddings. Add a separate OpenAI provider with an API key to use embedding models.
              </p>
            {:else}
            {#each formEmbeddingModels as model, i}
              <div class="flex gap-2 items-center">
                <span class="flex-1 min-w-0 truncate border border-dark-border bg-dark-elevated px-3 py-1.5 text-sm font-mono text-dark-text-secondary" title={model}>{model}</span>
                <button
                  type="button"
                  onclick={() => removeEmbeddingModel(i)}
                  class="p-1.5 border border-dark-border-subtle hover:bg-red-900/30 hover:border-red-800 hover:text-red-400 text-dark-text-faint"
                >
                  <X size={12} />
                </button>
              </div>
            {/each}
            <div class="flex flex-wrap gap-2">
              <input
                type="text"
                bind:value={newEmbeddingModelInput}
                placeholder="e.g., text-embedding-3-small"
                onkeydown={(e) => { if (e.key === 'Enter') { e.preventDefault(); addEmbeddingModel(); } }}
                class="min-w-0 flex-1 basis-40 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
              />
              <button
                type="button"
                onclick={addEmbeddingModel}
                class="px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text shrink-0"
              >
                + Add
              </button>
              <button
                type="button"
                onclick={handleDiscoverEmbeddingModels}
                disabled={discoveringEmbeddingModels}
                class="flex items-center gap-1.5 px-2.5 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text disabled:opacity-50 disabled:cursor-not-allowed shrink-0"
                title="Fetch available embedding models from the provider using the API key above"
              >
                <RefreshCw size={13} class={discoveringEmbeddingModels ? 'animate-spin' : ''} />
                {discoveringEmbeddingModels ? 'Fetching...' : 'Fetch'}
              </button>
            </div>
            <p class="text-xs text-dark-text-muted">Served via <span class="font-mono">/gateway/v1/embeddings</span> and advertised by <span class="font-mono">/gateway/v1/models</span>.</p>
            <label class="block max-w-xs">
              <span class="block text-xs font-medium text-dark-text-secondary mb-1">Maximum inputs per request</span>
              <input
                type="number"
                min="1"
                step="1"
                bind:value={formEmbeddingMaxInputs}
                placeholder="Unlimited"
                class="w-full border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
              />
              <span class="mt-1 block text-xs text-dark-text-muted">Optional. Leave blank to apply no AT batch limit; upstream limits still apply.</span>
            </label>
            {/if}
          </div>
        </div>

        <!-- Extra Headers -->
        <div class="grid grid-cols-4 gap-3">
          <span class="text-sm font-medium text-dark-text-secondary pt-1.5">Extra Headers</span>
          <div class="col-span-3 space-y-2">
            {#each formExtraHeaders as header, i}
              <div class="flex gap-2">
                <input
                  type="text"
                  bind:value={header.key}
                  placeholder="Header-Name"
                  class="flex-1 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                />
                <input
                  type="text"
                  bind:value={header.value}
                  placeholder="value"
                  class="flex-1 border border-dark-border-subtle px-3 py-1.5 text-sm focus:outline-none focus:ring-2 focus:ring-accent/20 focus:border-dark-border-subtle bg-dark-elevated text-dark-text placeholder-dark-text-muted"
                />
                <button
                  type="button"
                  onclick={() => removeHeader(i)}
                  class="p-1.5 border border-dark-border-subtle hover:bg-red-900/30 hover:border-red-800 hover:text-red-400 text-dark-text-faint"
                >
                  <X size={12} />
                </button>
              </div>
            {/each}
            <button
              type="button"
              onclick={addHeader}
              class="text-sm text-dark-text-muted hover:text-dark-text"
            >
              + Add header
            </button>
          </div>
        </div>

        {#if templateDialog}
          <div class="border border-dark-border p-3 space-y-3">
            <div class="text-sm font-medium text-dark-text">{templateDialog.updateId ? 'Update template' : 'Save as template'}</div>
            <p class="text-xs text-dark-text-muted">
              Saves the fields above (without the API key or service-account key) so others can start from them.
              Header values are saved as entered and are readable by everyone who sees the template.
            </p>
            <label class="block text-xs text-dark-text-secondary">
              Name
              <input bind:value={templateDialog.name} maxlength="80" class="mt-1 w-full border border-dark-border bg-dark-base px-2 py-1.5 text-sm text-dark-text" />
            </label>
            <label class="block text-xs text-dark-text-secondary">
              Instructions for users
              <textarea bind:value={templateDialog.description} rows="3" maxlength="1000" placeholder="e.g. Paste your personal key from the internal portal" class="mt-1 w-full border border-dark-border bg-dark-base px-2 py-1.5 text-sm text-dark-text"></textarea>
            </label>
            {#if isNativeAdmin() && !templateDialog.updateId}
              <label class="flex items-center gap-2 text-xs text-dark-text-secondary">
                <input type="checkbox" bind:checked={templateDialog.global} />
                Offer in every workspace
              </label>
            {/if}
            {#if activeTemplate?.can_edit && templateDialog.updateId}
              <button type="button" onclick={() => templateDialog && (templateDialog.updateId = '')} class="text-xs text-dark-text-muted hover:text-dark-text">Save as a new template instead</button>
            {/if}
            <div class="flex justify-end gap-2">
              <button type="button" onclick={() => (templateDialog = null)} class="px-3 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary">Cancel</button>
              <button type="button" disabled={templateSaving} onclick={saveTemplate} class="px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover disabled:opacity-50">Save template</button>
            </div>
          </div>
        {/if}

        <!-- Actions -->
        <div class="flex justify-end gap-2 pt-3 border-t border-dark-border">
          {#if canManageTemplates && !templateDialog}
            <button
              type="button"
              onclick={openTemplateDialog}
              class="mr-auto flex items-center gap-1.5 px-3 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary"
            >
              <BookmarkPlus size={14} />
              {activeTemplate?.can_edit ? 'Update template' : 'Save as template'}
            </button>
          {/if}
          <button
            type="button"
            onclick={resetForm}
            class="px-3 py-1.5 text-sm border border-dark-border-subtle hover:bg-dark-highest text-dark-text-secondary"
          >
            Cancel
          </button>
          <button
            type="submit"
            class="flex items-center gap-1.5 px-3 py-1.5 text-sm bg-accent text-dark-base hover:bg-accent-hover"
          >
            <Save size={14} />
            {editingKey ? 'Update' : 'Create'}
          </button>
        </div>
      </form>
    </div>
  {/if}

  <!-- Provider list -->
  {#if !showForm && !showPresets}
    <DataTable
      items={providers}
      {loading}
      {total}
      bind:limit
      bind:offset
      onchange={load}
      onsearch={handleSearch}
      searchPlaceholder="Search by key..."
      emptyIcon={Layers}
      emptyTitle="No providers configured"
      emptyDescription="Add a provider to start routing requests"
    >
      {#snippet header()}
        <SortableHeader field="key" label="Key" {sorts} onsort={handleSort} />
        <SortableHeader field="type" label="Type" {sorts} onsort={handleSort} />
        <SortableHeader field="model" label="Model" {sorts} onsort={handleSort} />
        <th class="text-left px-4 py-2.5 font-medium text-dark-text-muted text-xs">Models</th>
        <th class="text-left px-4 py-2.5 font-medium text-dark-text-muted text-xs">Base URL</th>
        <th class="text-right px-4 py-2.5 font-medium text-dark-text-muted text-xs w-28"></th>
      {/snippet}

      {#snippet row(rec)}
        {@const chatModels = rec.config.models || []}
        {@const embeddingModels = rec.config.embedding_models || []}
        {@const rowIdentity = rec.owner_user_id ? rec.id : rec.key}
        {@const canEditRecord = rec.owner_user_id ? canManagePersonal : canManageWorkspace}
        <tr
          class={[
            '',
            rec.config.disabled
              ? 'bg-dark-base text-dark-text-faint hover:bg-dark-elevated/60'
              : 'hover:bg-dark-highest/50',
          ]}
        >
          <td class={['px-4 py-2.5 font-mono font-medium', rec.config.disabled ? 'text-dark-text-muted' : 'text-dark-text']}>
            <span class={rec.config.disabled ? 'line-through decoration-dark-text-muted' : ''}>{rec.key}</span>
            {#if rec.config.free_tier}<span class="border border-dark-border px-1.5 py-0.5 text-xs text-dark-text-muted" title="Account eligibility and billing depend on the upstream provider">Free-tier setup</span>{/if}
            {#if rec.config.disabled}
              <span
                class="mt-0.5 inline-flex items-center gap-1 px-1.5 py-0.5 font-sans text-[10px] font-medium uppercase tracking-wide border border-amber-800 bg-amber-900/20 text-amber-400"
                title="Hidden from model lists and discovery; every request naming it is rejected"
              >
                <PowerOff size={10} /> Disabled
              </span>
            {/if}
            <span class="block font-sans text-xs font-normal capitalize text-dark-text-muted">{rec.scope || (rec.config.shared_with_all_workspaces ? 'global' : 'workspace')}</span>
          </td>
          <td class="px-4 py-2.5">
            <span class="px-2 py-0.5 text-xs bg-dark-elevated text-dark-text-secondary font-mono">{rec.config.type}</span>
          </td>
          <td class="px-4 py-2.5 font-mono text-xs text-dark-text-secondary">{rec.config.model}</td>
          <td class="px-4 py-2.5 text-xs text-dark-text-muted">
            {#if chatModels.length === 0 && embeddingModels.length === 0}
              -
            {:else}
              <button
                onclick={() => openModelsView(rec)}
                class="inline-flex items-center gap-1.5 whitespace-nowrap border border-dark-border-subtle px-2 py-1 text-xs text-dark-text-secondary hover:bg-dark-highest focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
                title="Show every model this provider advertises"
              >
                <Layers size={12} class="shrink-0" />
                {chatModels.length} {chatModels.length === 1 ? 'model' : 'models'}
                {#if embeddingModels.length > 0}
                  <span class="px-1 py-0.5 text-[11px] bg-violet-900/20 text-violet-400 border border-violet-800">
                    +{embeddingModels.length} emb
                  </span>
                {/if}
              </button>
            {/if}
          </td>
          <td class="px-4 py-2.5 text-xs text-dark-text-muted truncate max-w-48" title={rec.config.base_url || ''}>
            {rec.config.base_url || 'default'}
          </td>
          <td class="px-4 py-2.5 text-right">
            <div class="flex justify-end gap-1">
              <button
                onclick={() => openConfigView(rec)}
                class="p-1.5 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary"
                title="View Config"
              >
                <FileCode size={14} />
              </button>
              {#if canEditRecord}<button
                onclick={() => toggleDisabled(rec)}
                disabled={changingDisabled[rowIdentity]}
                class={[
                  'p-1.5 disabled:cursor-wait disabled:opacity-50',
                  rec.config.disabled
                    ? 'text-amber-400 hover:bg-amber-900/30'
                    : 'text-dark-text-faint hover:bg-dark-highest hover:text-dark-text-secondary',
                ]}
                aria-label={rec.config.disabled ? `Enable provider ${rec.key}` : `Disable provider ${rec.key}`}
                title={rec.config.disabled
                  ? 'Enable: the provider serves requests and its models are listed again'
                  : 'Disable: keep the configuration but hide its models and reject requests'}
              >
                {#if rec.config.disabled}
                  <Power size={14} />
                {:else}
                  <PowerOff size={14} />
                {/if}
              </button>{/if}
              {#if canEditRecord}
              <button
                onclick={() => openEdit(rec)}
                class="p-1.5 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary"
                title="Edit"
              >
                <Pencil size={14} />
              </button>
              {#if deleteConfirm === rowIdentity}
                <button
                  onclick={() => handleDelete(rec)}
                  class="px-2 py-1 text-xs bg-red-600 text-white hover:bg-red-700"
                >
                  Confirm
                </button>
                <button
                  onclick={() => (deleteConfirm = null)}
                  class="px-2 py-1 text-xs border border-dark-border-subtle hover:bg-dark-highest"
                >
                  Cancel
                </button>
              {:else}
                <button
                  onclick={() => (deleteConfirm = rowIdentity)}
                  class="p-1.5 hover:bg-red-900/30 text-dark-text-faint hover:text-red-400"
                  title="Delete"
                >
                  <Trash2 size={14} />
                </button>
              {/if}
              {/if}
            </div>
          </td>
        </tr>
      {/snippet}
    </DataTable>
  {/if}

  <!-- Config Viewer Modal -->
  {#if configViewProvider}
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="fixed inset-0 bg-black/60 z-50 flex items-center justify-center p-4"
      onkeydown={(e) => { if (e.key === 'Escape') closeConfigView(); }}
      onclick={(e) => { if (e.target === e.currentTarget) closeConfigView(); }}
    >
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div class="bg-dark-surface shadow-xl w-full max-w-xl overflow-hidden" onclick={(e) => e.stopPropagation()}>
        <!-- Header -->
        <div class="flex items-center justify-between px-4 py-3 border-b border-dark-border bg-dark-elevated">
          <span class="text-sm font-medium text-dark-text">
            Config: <span class="font-mono">{configViewProvider.key}</span>
          </span>
          <button onclick={closeConfigView} class="p-1 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary">
            <X size={14} />
          </button>
        </div>

        <!-- Format Toggle + Copy -->
        <div class="flex items-center justify-between px-4 py-2 border-b border-dark-border">
          <div class="flex gap-1">
            <button
              onclick={() => { configFormat = 'yaml'; configCopied = false; }}
              class="px-2.5 py-1 text-xs font-medium {configFormat === 'yaml' ? 'bg-accent text-dark-base' : 'bg-dark-elevated text-dark-text-secondary hover:bg-dark-highest'}"
            >
              YAML
            </button>
            <button
              onclick={() => { configFormat = 'json'; configCopied = false; }}
              class="px-2.5 py-1 text-xs font-medium {configFormat === 'json' ? 'bg-accent text-dark-base' : 'bg-dark-elevated text-dark-text-secondary hover:bg-dark-highest'}"
            >
              JSON
            </button>
          </div>
          <button
            onclick={copyConfigSnippet}
            class="flex items-center gap-1.5 px-2.5 py-1 text-xs border border-dark-border hover:bg-dark-highest text-dark-text-secondary hover:text-dark-text"
          >
            {#if configCopied}
              <Check size={12} class="text-green-600" />
              <span class="text-green-600">Copied</span>
            {:else}
              <Copy size={12} />
              Copy
            {/if}
          </button>
        </div>

        <!-- Code Block -->
        <div class="p-4 bg-dark-elevated max-h-96 overflow-auto">
          <pre class="text-xs font-mono text-dark-text-secondary whitespace-pre leading-relaxed">{getConfigSnippet()}</pre>
        </div>

        <!-- Hint -->
        <div class="px-4 py-2.5 border-t border-dark-border bg-dark-surface">
          <p class="text-xs text-dark-text-muted">
            Add this to your <span class="font-mono font-medium">at.yaml</span> configuration file to define this provider.
          </p>
        </div>
      </div>
    </div>
  {/if}

  <!-- Models Modal -->
  {#if modelsViewProvider}
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="fixed inset-0 bg-black/60 z-50 flex items-center justify-center p-4"
      onkeydown={(e) => { if (e.key === 'Escape') closeModelsView(); }}
      onclick={(e) => { if (e.target === e.currentTarget) closeModelsView(); }}
    >
      <!-- svelte-ignore a11y_click_events_have_key_events -->
      <div class="bg-dark-surface shadow-xl w-full max-w-lg overflow-hidden" onclick={(e) => e.stopPropagation()}>
        <div class="flex items-center justify-between px-4 py-3 border-b border-dark-border bg-dark-elevated">
          <span class="text-sm font-medium text-dark-text">
            Models: <span class="font-mono">{modelsViewProvider.key}</span>
          </span>
          <button
            onclick={closeModelsView}
            aria-label="Close model list"
            class="p-1 hover:bg-dark-highest text-dark-text-faint hover:text-dark-text-secondary"
          >
            <X size={14} />
          </button>
        </div>

        <div class="max-h-[60vh] overflow-y-auto p-4 space-y-4">
          {#if (modelsViewProvider.config.models || []).length > 0}
            <div>
              <p class="mb-2 text-xs font-medium text-dark-text-muted">
                Chat models ({(modelsViewProvider.config.models || []).length})
              </p>
              <ul class="border border-dark-border divide-y divide-dark-border">
                {#each modelsViewProvider.config.models || [] as model (model)}
                  <li class="flex items-center justify-between gap-2 px-3 py-1.5 font-mono text-xs text-dark-text-secondary">
                    <span class="break-all">{model}</span>
                    {#if model === modelsViewProvider.config.model}
                      <span class="shrink-0 border border-dark-border-subtle px-1.5 py-0.5 font-sans text-[11px] text-dark-text-muted">
                        default
                      </span>
                    {/if}
                  </li>
                {/each}
              </ul>
            </div>
          {/if}

          {#if (modelsViewProvider.config.embedding_models || []).length > 0}
            <div>
              <p class="mb-2 text-xs font-medium text-violet-400">
                Embedding models ({(modelsViewProvider.config.embedding_models || []).length})
              </p>
              <ul class="border border-violet-800 divide-y divide-violet-900/40">
                {#each modelsViewProvider.config.embedding_models || [] as model (model)}
                  <li class="px-3 py-1.5 font-mono text-xs break-all text-dark-text-secondary">{model}</li>
                {/each}
              </ul>
            </div>
          {/if}

          <!-- The list is advisory: the gateway forwards an unlisted model to the
               provider anyway, so an absent entry is not a rejection. -->
          <p class="text-xs text-dark-text-muted">
            This list is what the gateway advertises in <span class="font-mono">/gateway/v1/models</span>. Requests naming a model that is not listed are still forwarded to the provider.
          </p>
        </div>
      </div>
    </div>
  {/if}

  {#if showVirtualProviders}
    <VirtualProvidersDialog onclose={() => showVirtualProviders = false} />
  {/if}
</div>
