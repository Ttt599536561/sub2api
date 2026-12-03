import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import axios, { type InternalAxiosRequestConfig } from 'axios'
import { apiClient } from '../client'
import { adminQQReplyTemplatesAPI } from '../qqReplyTemplates'
vi.mock('@/i18n', () => ({ getLocale: () => 'en' }))
const adapter = apiClient.defaults.adapter
let requests: InternalAxiosRequestConfig[] = []
function login(id = 1, session = 'A') {
  localStorage.setItem('auth_user', JSON.stringify({ id }))
  localStorage.setItem('auth_token', 'fixture-token')
  localStorage.setItem('auth_session_id', session)
}
beforeEach(() => {
  localStorage.clear(); login(); requests = []
  apiClient.defaults.adapter = async config => { requests.push(config); return { data: { code: 0, data: {} }, status: 200, statusText: 'OK', headers: {}, config } }
})
afterEach(() => { apiClient.defaults.adapter = adapter })
const flows = [
  () => adminQQReplyTemplatesAPI.replyTemplates(),
  () => adminQQReplyTemplatesAPI.saveReplyTemplates({ expected_revision: 0, overrides: {} }),
  () => adminQQReplyTemplatesAPI.previewReplyTemplate({ key: 'common.menu', text: 'example' }),
  () => adminQQReplyTemplatesAPI.replyTemplateRevisions(),
  () => adminQQReplyTemplatesAPI.replyTemplateRevision(1),
  () => adminQQReplyTemplatesAPI.rollbackReplyTemplates({ expected_revision: 1, revision: 0 })
]

describe('QQ reply template requests', () => {
  it('uses authenticated cancellable endpoints with exact revision payloads', async () => {
    const signal = new AbortController().signal
    const overrides = { 'common.menu': '菜单 {{rules}}' }
    await adminQQReplyTemplatesAPI.replyTemplates(signal)
    await adminQQReplyTemplatesAPI.saveReplyTemplates({ expected_revision: 3, overrides }, signal)
    await adminQQReplyTemplatesAPI.previewReplyTemplate({ key: 'common.menu', text: overrides['common.menu'] }, signal)
    await adminQQReplyTemplatesAPI.replyTemplateRevisions(signal)
    await adminQQReplyTemplatesAPI.replyTemplateRevision(2, signal)
    await adminQQReplyTemplatesAPI.rollbackReplyTemplates({ expected_revision: 3, revision: 2 }, signal)
    expect(requests.map(request => [request.method, request.url])).toEqual([
      ['get', '/admin/qq-image/reply-templates'], ['put', '/admin/qq-image/reply-templates'],
      ['post', '/admin/qq-image/reply-templates/preview'], ['get', '/admin/qq-image/reply-templates/revisions'],
      ['get', '/admin/qq-image/reply-templates/revisions/2'], ['post', '/admin/qq-image/reply-templates/rollback']
    ])
    expect(JSON.parse(requests[1].data)).toEqual({ expected_revision: 3, overrides })
    expect(JSON.parse(requests[2].data)).toEqual({ key: 'common.menu', text: overrides['common.menu'] })
    expect(JSON.parse(requests[5].data)).toEqual({ expected_revision: 3, revision: 2 })
    expect(requests.every(request => request.signal === signal && request.headers.get('Authorization') === 'Bearer fixture-token')).toBe(true)
  })
  it.each(flows)('cancels template operation %# before dispatch after a login change', async start => {
    const pending = start(); const rejected = expect(pending).rejects.toSatisfy(axios.isCancel)
    login(2, 'B'); await rejected; expect(requests).toHaveLength(0)
  })
  it.each(flows)('rejects late private data from a replaced session %#', async start => {
    let finish!: () => void, dispatched!: () => void
    const ready = new Promise<void>(resolve => { dispatched = resolve })
    apiClient.defaults.adapter = config => { dispatched(); return new Promise(resolve => { finish = () => resolve({ data: [], status: 200, statusText: 'OK', headers: {}, config }) }) }
    const pending = start(); const rejected = expect(pending).rejects.toMatchObject({ code: 'AUTH_SESSION_CHANGED' })
    await ready; login(1, 'B'); finish(); await rejected
  })
})
