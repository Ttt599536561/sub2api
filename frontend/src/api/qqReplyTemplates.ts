import { CanceledError, type AxiosRequestConfig, type AxiosRequestTransformer } from 'axios'
import { apiClient, ownedAuthRequestConfig } from './client'
import { assertAuthSessionCurrent } from './authSession'

export interface QQReplyTemplate {
  key: string; label: string; label_en?: string; category: string; default_text: string
  allowed_variables: string[]; required_variables: string[]; variable_limits: Record<string, number>
}
export interface QQReplyTemplates {
  schema_version: number; catalog_version: number; revision: number; overrides: Record<string, string>; catalog: QQReplyTemplate[]
}
export interface QQReplyTemplateInput { expected_revision: number; overrides: Record<string, string> }
export interface QQReplyPreview { valid: boolean; text: string; length: number; worst_length: number; max_length: number; errors: string[] }
export interface QQReplyRevision { revision: number; created_at: string; actor_id: number; restored_from_revision?: number }
export interface QQReplyRevisionDetail extends QQReplyRevision { overrides: Record<string, string> }
async function request<T>(method: string, url: string, data?: unknown, signal?: AbortSignal): Promise<T> {
  const owner = ownedAuthRequestConfig()
  let storedSession: string | null
  try { storedSession = localStorage.getItem('auth_session_id') }
  catch { throw new CanceledError('Authentication session is unavailable') }
  // A queued interceptor can yield before dispatch. Check again at the adapter boundary.
  const verify: AxiosRequestTransformer = body => {
    try {
      if (storedSession !== localStorage.getItem('auth_session_id') || JSON.parse(localStorage.getItem('auth_user') || 'null')?.id !== owner.authIdentity.userID) throw new Error()
    } catch { throw new CanceledError('Authentication session changed before dispatch') }
    return body
  }
  const defaults = apiClient.defaults.transformRequest
  const config: AxiosRequestConfig = {
    ...owner, method, url, data, signal,
    transformRequest: [verify, ...(Array.isArray(defaults) ? defaults : defaults ? [defaults] : [])]
  }
  const response = await apiClient.request<T>(config)
  assertAuthSessionCurrent(owner.authIdentity.sessionID)
  try {
    if (storedSession !== localStorage.getItem('auth_session_id') || JSON.parse(localStorage.getItem('auth_user') || 'null')?.id !== owner.authIdentity.userID) throw new Error()
  } catch { throw { code: 'AUTH_SESSION_CHANGED', status: 401 } }
  return response.data
}
const admin = '/admin/qq-image'
const id = encodeURIComponent
export const adminQQReplyTemplatesAPI = {
  replyTemplates: (signal?: AbortSignal) => request<QQReplyTemplates>('get', `${admin}/reply-templates`, undefined, signal),
  saveReplyTemplates: (data: QQReplyTemplateInput, signal?: AbortSignal) => request<QQReplyTemplates>('put', `${admin}/reply-templates`, data, signal),
  previewReplyTemplate: (data: { key: string; text: string }, signal?: AbortSignal) => request<QQReplyPreview>('post', `${admin}/reply-templates/preview`, data, signal),
  replyTemplateRevisions: (signal?: AbortSignal) => request<QQReplyRevision[]>('get', `${admin}/reply-templates/revisions`, undefined, signal),
  replyTemplateRevision: (revision: number, signal?: AbortSignal) => request<QQReplyRevisionDetail>('get', `${admin}/reply-templates/revisions/${id(String(revision))}`, undefined, signal),
  rollbackReplyTemplates: (data: { expected_revision: number; revision: number }, signal?: AbortSignal) => request<QQReplyTemplates>('post', `${admin}/reply-templates/rollback`, data, signal),
}
