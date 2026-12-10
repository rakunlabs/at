import axios from 'axios';
import { identityAPI } from './identity';
export const workspaceAPI = axios.create({ baseURL: 'api/v1' });
export interface Workspace { id: string; name: string; role?: string; archived: boolean; execution_enabled: boolean; created_at: string }
export interface Member { workspace_id: string; user_id: string; role: string; status: string; version: number }
export interface Invitation { id: string; role: string; user_id?: string; email?: string; expires_at: string; consumed: boolean }
export interface CreateInvitation { role: string; user_id?: string; email?: string; expires_at: string }
export interface IssuedInvitation { invitation: Invitation; token: string }
export interface Bundle { id: string; key: string; name: string; description: string; keys: string[]; key_patterns: Record<string, string[]>; resource_ids?: Record<string, string[]> }
export interface GrantSource { capability: string; resource_ids?: string[]; path_patterns?: string[]; source: string; permission_id?: string; provider_id?: string; mapping_id?: string; expires_at?: string }
export interface EffectiveAccess { workspace_id: string; user_id: string; role: string; membership_version: number; capabilities: string[]; patterns: Record<string, string[] | null>; sources: GrantSource[]; denied: string[]; execution_enabled: boolean; base_role?: string; temporary?: TemporaryGrant[] }
export interface Mapping { id: string; workspace_id: string; provider_id: string; claim_kind: string; claim_value: string; permission_id: string; admit_role?: '' | 'viewer' | 'member' | 'admin' }
export const listWorkspaces = async () => (await identityAPI.get<{ items: Workspace[] }>('workspaces')).data.items || [];
export interface WorkspacePreferences { mode: 'default' | 'last_used' | 'workspace'; workspace_id: string; last_workspace_id: string }
export const getWorkspacePreferences = async () => (await identityAPI.get<WorkspacePreferences>('workspaces/preferences')).data;
export const saveWorkspacePreferences = async (mode: WorkspacePreferences['mode'], workspace_id: string) => (await identityAPI.put<WorkspacePreferences>('workspaces/preferences', { mode, workspace_id })).data;
export const rememberWorkspaceSelection = async (workspace_id: string) => { await identityAPI.put('workspaces/selection', { workspace_id }); };
export const deleteWorkspace = async (id: string, confirmation: string) => (await workspaceAPI.post<{ deleted: boolean; cleanup_warning?: string }>(`workspaces/${encodeURIComponent(id)}/delete`, { confirmation })).data;
export const getCapabilities = async (id: string) => (await identityAPI.get<EffectiveAccess>(`workspaces/${encodeURIComponent(id)}/capabilities`)).data;
export const acceptInvitation = async (token: string) => (await identityAPI.post<Member>('invitations/accept', { token })).data;
export const createInvitation = async (workspace: string, body: CreateInvitation) => (await workspaceAPI.post<IssuedInvitation>(`workspaces/${encodeURIComponent(workspace)}/invitations`, body)).data;
export interface TemporaryGrant { id: string; workspace_id: string; user_id: string; kind: 'role' | 'permission'; role?: 'viewer' | 'member' | 'admin'; permission_id?: string; permission_name?: string; reason: string; granted_by: string; created_at: string; expires_at: string }
export interface GrantTemporary { user_id: string; kind: 'role' | 'permission'; role?: string; permission_id?: string; reason?: string; duration_seconds: number }
export const listTemporaryAccess = async (user_id = '') => (await workspaceAPI.get<{ items: TemporaryGrant[] }>('temporary-access', { params: user_id ? { user_id } : {} })).data.items || [];
export const listMyTemporaryAccess = async () => (await workspaceAPI.get<{ items: TemporaryGrant[] }>('temporary-access/mine')).data.items || [];
export const grantTemporaryAccess = async (body: GrantTemporary) => (await workspaceAPI.post<TemporaryGrant>('temporary-access', body)).data;
export const extendTemporaryAccess = async (id: string, duration_seconds: number) => (await workspaceAPI.put<TemporaryGrant>(`temporary-access/${encodeURIComponent(id)}`, { duration_seconds })).data;
export const revokeTemporaryAccess = async (id: string) => { await workspaceAPI.delete(`temporary-access/${encodeURIComponent(id)}`); };
