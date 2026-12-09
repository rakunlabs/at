import axios from 'axios';
import type { LLMConfig } from './providers';

const api = axios.create({
  baseURL: 'api/v1',
});

/** A prefilled provider configuration. Never carries credentials. */
export interface ProviderTemplate {
  id: string;
  workspace_id?: string;
  /** Visible in every workspace; managed by platform administrators. */
  global: boolean;
  name: string;
  description: string;
  key: string;
  config: LLMConfig;
  created_by?: string;
  created_at: string;
  updated_at: string;
  can_edit: boolean;
  /** Providers following this template that the reader can see. */
  linked_providers: number;
  /** Providers an update rewrote (write responses only). */
  updated?: { workspace_id: string; owner_user_id?: string; id: string; key: string }[];
}

export interface ProviderTemplateInput {
  name: string;
  description: string;
  key: string;
  global?: boolean;
  config: LLMConfig;
}

export async function listProviderTemplates(): Promise<ProviderTemplate[]> {
  const res = await api.get<{ templates: ProviderTemplate[] }>('/provider-templates');
  return res.data.templates || [];
}

export async function createProviderTemplate(input: ProviderTemplateInput): Promise<ProviderTemplate> {
  const res = await api.post<ProviderTemplate>('/provider-templates', input);
  return res.data;
}

export async function updateProviderTemplate(id: string, input: ProviderTemplateInput): Promise<ProviderTemplate> {
  const res = await api.put<ProviderTemplate>(`/provider-templates/${id}`, input);
  return res.data;
}

export async function deleteProviderTemplate(id: string): Promise<void> {
  await api.delete(`/provider-templates/${id}`);
}
