import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive, ref } from 'vue'
import WelfareSettingsView from '@/views/admin/WelfareSettingsView.vue'
import { adminQQReplyTemplatesAPI } from '@/api/qqReplyTemplates'
vi.mock('@/api/admin/welfare', () => ({ adminWelfareAPI: { getSettings: vi.fn().mockResolvedValue({ enabled: false, launch_at: null, rules_version: 3 }) } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({}) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<div><slot /></div>' } }))
vi.mock('@/components/admin/welfare/WelfareStatisticsPanel.vue', () => ({ default: { template: '<div />' } }))
const locale = ref('zh')
vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale, t: (key: string) => key, te: () => true }) }))
vi.mock('@/api/qqReplyTemplates', () => ({ adminQQReplyTemplatesAPI: { replyTemplates: vi.fn(), previewReplyTemplate: vi.fn(), saveReplyTemplates: vi.fn() } }))
const auth = reactive({ user: { id: 1, role: 'admin', email: 'fixture@example.test' }, sessionRevision: 'A', isAuthenticated: true })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
const templates = { schema_version: 1, catalog_version: 1, revision: 3, overrides: {}, catalog: [ { key: 'common.menu', label: '菜单', category: 'common', default_text: 'default', allowed_variables: [], required_variables: [], variable_limits: {} } ] }
let wrapper: ReturnType<typeof mount>
beforeEach(() => {
  vi.clearAllMocks(); localStorage.clear(); sessionStorage.clear()
  auth.user = { id: 1, role: 'admin', email: 'fixture@example.test' }; auth.sessionRevision = 'A'; auth.isAuthenticated = true
  localStorage.setItem('auth_user', JSON.stringify(auth.user)); localStorage.setItem('auth_session_id', 'A')
  vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockResolvedValue(structuredClone(templates))
  vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockResolvedValue({ valid: true, text: 'example', length: 7, worst_length: 7, max_length: 2000, errors: [] })
})
afterEach(() => wrapper?.unmount())
async function startWelfare() {
  wrapper = mount(WelfareSettingsView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, WelfareStatisticsPanel: true, RouterLink: { template: '<a><slot /></a>' } } } })
  await flushPromises()
  expect(adminQQReplyTemplatesAPI.replyTemplates).not.toHaveBeenCalled()
  await wrapper.get('[data-test="tab-qq"]').trigger('click'); await flushPromises()
}
it('retains the template draft when leaving and returning to the outer welfare QQ tab', async () => {
  await startWelfare(); await wrapper.get('[data-test="template-text"]').setValue('UNSAVED IMPORTANT DRAFT')
  await wrapper.get('[data-test="tab-statistics"]').trigger('click'); await flushPromises()
  await wrapper.get('[data-test="tab-qq"]').trigger('click'); await flushPromises()
  expect((wrapper.get('[data-test="template-text"]').element as HTMLTextAreaElement).value).toBe('UNSAVED IMPORTANT DRAFT')
  expect(adminQQReplyTemplatesAPI.replyTemplates).toHaveBeenCalledOnce()
})
it('blocks tab changes during template save and accepts the eventual committed result', async () => {
  let signal!: AbortSignal, finish!: (value: typeof templates) => void
  vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mockImplementation((_body, receivedSignal) => { signal = receivedSignal!; return new Promise(resolve => { finish = resolve }) })
  await startWelfare()
  await wrapper.get('[data-test="template-text"]').setValue('PENDING DRAFT')
  await wrapper.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
  expect(wrapper.get('[data-test="tab-statistics"]').attributes('disabled')).toBeDefined()
  await wrapper.get('[data-test="tab-statistics"]').trigger('click'); await flushPromises()
  expect(signal.aborted).toBe(false)
  finish({ ...templates, revision: 4, overrides: { 'common.menu': 'PENDING DRAFT' } }); await flushPromises()
  expect(wrapper.text()).toContain('qqReplyTemplates.templates.saved')
  expect(wrapper.get('[data-test="tab-statistics"]').attributes('disabled')).toBeUndefined()
  expect(signal.aborted).toBe(false)
})
it.each(['role', 'session'])('still clears hidden drafts after %s changes', async change => {
  await startWelfare(); await wrapper.get('[data-test="template-text"]').setValue('UNSAVED IMPORTANT DRAFT')
  await wrapper.get('[data-test="tab-statistics"]').trigger('click'); await flushPromises()
  if (change === 'role') auth.user.role = 'user'
  else { auth.sessionRevision = 'B'; localStorage.setItem('auth_session_id', 'B') }
  await flushPromises(); await wrapper.get('[data-test="tab-qq"]').trigger('click'); await flushPromises()
  expect(wrapper.text()).toContain('qqReplyTemplates.sessionChanged')
  expect(wrapper.find('[data-test="template-text"]').exists()).toBe(false)
  expect(adminQQReplyTemplatesAPI.replyTemplates).toHaveBeenCalledOnce()
})
