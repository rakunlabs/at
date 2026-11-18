import * as yaml from 'js-yaml';
import type { LLMConfig } from '@/lib/api/providers';
import type { APIToken } from '@/lib/api/tokens';

/**
 * Build a clean config object from an LLMConfig, omitting empty/undefined fields
 * and replacing redacted api_key with a placeholder.
 */
function buildCleanConfig(config: LLMConfig): Record<string, unknown> {
  const clean: Record<string, unknown> = {};

  clean.type = config.type;

  if (config.api_key && config.api_key !== '***') {
    clean.api_key = config.api_key;
  } else if (config.api_key === '***') {
    clean.api_key = 'your-api-key-here';
  }

  if (config.base_url) {
    clean.base_url = config.base_url;
  }

  clean.model = config.model;

  if (config.models && config.models.length > 0) {
    clean.models = config.models;
  }

  if (config.model_limits && Object.keys(config.model_limits).length > 0) {
    clean.model_limits = config.model_limits;
  }

  if (config.model_capabilities && Object.keys(config.model_capabilities).length > 0) {
    clean.model_capabilities = config.model_capabilities;
  }

  if (config.embedding_models && config.embedding_models.length > 0) {
    clean.embedding_models = config.embedding_models;
  }

  if (config.embedding_max_inputs) {
    clean.embedding_max_inputs = config.embedding_max_inputs;
  }

  if (config.compatibility && Object.keys(config.compatibility).length > 0) {
    clean.compatibility = config.compatibility;
  }

  if (config.extra_headers && Object.keys(config.extra_headers).length > 0) {
    clean.extra_headers = config.extra_headers;
  }

  if (config.auth_type) {
    clean.auth_type = config.auth_type;
  }

  if (config.proxy) {
    clean.proxy = config.proxy;
  }

  if (config.rate_limit) {
    const rl: Record<string, unknown> = {};
    if (config.rate_limit.requests_per_minute) rl.requests_per_minute = config.rate_limit.requests_per_minute;
    if (config.rate_limit.input_tokens_per_minute) rl.input_tokens_per_minute = config.rate_limit.input_tokens_per_minute;
    if (config.rate_limit.max_concurrent) rl.max_concurrent = config.rate_limit.max_concurrent;
    if (config.rate_limit.wait_timeout_ms) rl.wait_timeout_ms = config.rate_limit.wait_timeout_ms;
    if (config.rate_limit.retry_after_cap_ms !== undefined && config.rate_limit.retry_after_cap_ms !== 0) {
      rl.retry_after_cap_ms = config.rate_limit.retry_after_cap_ms;
    }
    if (Object.keys(rl).length > 0) clean.rate_limit = rl;
  }

  return clean;
}

/**
 * Generate a YAML config snippet for a provider, matching the at.yaml format:
 *
 *   providers:
 *     <key>:
 *       type: openai
 *       api_key: "..."
 *       model: "gpt-4o"
 */
export function generateYamlSnippet(key: string, config: LLMConfig): string {
  const obj = {
    providers: {
      [key]: buildCleanConfig(config),
    },
  };

  return yaml.dump(obj, {
    indent: 2,
    lineWidth: -1,
    quoteStyle: 'double',
    forceQuotes: false,
    noRefs: true,
  }).trimEnd();
}

/**
 * Generate a JSON config snippet for a provider.
 */
export function generateJsonSnippet(key: string, config: LLMConfig): string {
  const obj = {
    providers: {
      [key]: buildCleanConfig(config),
    },
  };

  return JSON.stringify(obj, null, 2);
}

// ─── Auth Token Config Snippets ───

/**
 * Build a clean auth token config object from an APIToken, omitting
 * empty/undefined fields and using a placeholder for the token value.
 */
function buildCleanAuthToken(token: APIToken): Record<string, unknown> {
  const clean: Record<string, unknown> = {};

  clean.token = 'your-token-here';

  if (token.name) {
    clean.name = token.name;
  }

  if (token.allowed_providers_mode && token.allowed_providers_mode !== 'all') {
    clean.allowed_providers_mode = token.allowed_providers_mode;
  }
  if (token.allowed_providers && token.allowed_providers.length > 0) {
    clean.allowed_providers = token.allowed_providers;
  }

  if (token.allowed_models_mode && token.allowed_models_mode !== 'all') {
    clean.allowed_models_mode = token.allowed_models_mode;
  }
  if (token.allowed_models && token.allowed_models.length > 0) {
    clean.allowed_models = token.allowed_models;
  }

  if (token.allowed_webhooks_mode && token.allowed_webhooks_mode !== 'all') {
    clean.allowed_webhooks_mode = token.allowed_webhooks_mode;
  }
  if (token.allowed_webhooks && token.allowed_webhooks.length > 0) {
    clean.allowed_webhooks = token.allowed_webhooks;
  }

  if (token.allowed_mcps_mode && token.allowed_mcps_mode !== 'all') {
    clean.allowed_mcps_mode = token.allowed_mcps_mode;
  }
  if (token.allowed_mcps && token.allowed_mcps.length > 0) {
    clean.allowed_mcps = token.allowed_mcps;
  }

  if (token.expires_at) {
    clean.expires_at = token.expires_at;
  }

  return clean;
}

/**
 * Generate a YAML config snippet for an auth token, matching the at.yaml format:
 *
 *   gateway:
 *     auth_tokens:
 *       - token: "your-token-here"
 *         name: "My Token"
 *         allowed_providers:
 *           - openai
 */
export function generateAuthTokenYamlSnippet(token: APIToken): string {
  const obj = {
    gateway: {
      auth_tokens: [buildCleanAuthToken(token)],
    },
  };

  return yaml.dump(obj, {
    indent: 2,
    lineWidth: -1,
    quoteStyle: 'double',
    forceQuotes: false,
    noRefs: true,
  }).trimEnd();
}

/**
 * Generate a JSON config snippet for an auth token.
 */
export function generateAuthTokenJsonSnippet(token: APIToken): string {
  const obj = {
    gateway: {
      auth_tokens: [buildCleanAuthToken(token)],
    },
  };

  return JSON.stringify(obj, null, 2);
}
