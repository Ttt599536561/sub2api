import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive, ref } from 'vue'
import QQReplyTemplatesPanel from '../QQReplyTemplatesPanel.vue'
import { adminQQReplyTemplatesAPI, type QQReplyTemplate } from '@/api/qqReplyTemplates'
import zh from '@/i18n/locales/zh/qqReplyTemplates'
import en from '@/i18n/locales/en/qqReplyTemplates'

const locale = ref('zh')
vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale, t: (key: string, values?: Record<string, unknown>) => key + (values ? JSON.stringify(values) : '') }) }))
vi.mock('@/api/qqReplyTemplates', () => ({ adminQQReplyTemplatesAPI: {
  replyTemplates: vi.fn(), saveReplyTemplates: vi.fn(), previewReplyTemplate: vi.fn(), replyTemplateRevisions: vi.fn(), replyTemplateRevision: vi.fn(), rollbackReplyTemplates: vi.fn()
} }))
const auth = reactive({ user: { id: 1, role: 'admin', email: 'admin@example.test' }, sessionRevision: 'A', isAuthenticated: true })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
const catalog = [
  { key: 'common.menu', label: '统一菜单', label_en: 'Unified menu', category: 'common', default_text: '菜单 {{rules}}', allowed_variables: ['rules', 'site_url'], required_variables: [], variable_limits: { rules: 80, site_url: 200 } },
  { key: 'iq.caption', label: '截图说明', category: 'iq', default_text: '截图说明默认文案', allowed_variables: [], required_variables: [], variable_limits: {} },
  { key: 'iq.ack', label: '智商确认', category: 'iq', default_text: '正在处理', allowed_variables: [], required_variables: [], variable_limits: {} }
]
// Menu and IQ templates supported by the editor.
const serverCatalog: QQReplyTemplate[] = [
  { key: 'common.menu', label: '统一帮助菜单', category: 'common', default_text: '【智商查询】\n{{iq_commands}}\n\n可用分组：\n{{group_names}}\n\n请在群里先 @ 机器人，再发送查询指令。', allowed_variables: ['group_names', 'iq_commands'], required_variables: [], variable_limits: { group_names: 680, iq_commands: 128 } },
  { key: 'iq.ack', label: '智商查询受理', category: 'iq', default_text: '收到，正在查询并生成截图，请稍候。', allowed_variables: ['group_title'], required_variables: [], variable_limits: { group_title: 160 } },
  { key: 'iq.caption', label: '智商截图说明', category: 'iq', default_text: '{{group_title}}\n截图时间：{{captured_at}}（{{timezone}}）\n{{query_rules}}{{schedule_rules}}', allowed_variables: ['captured_at', 'group_title', 'query_rules', 'schedule_rules', 'timezone'], required_variables: [], variable_limits: { captured_at: 64, group_title: 160, query_rules: 256, schedule_rules: 256, timezone: 64 } },
  { key: 'iq.error.capture', label: '截图失败', category: 'iq', default_text: '本次截图生成失败，请稍后重新查询。{{query_rules}}', allowed_variables: ['query_rules'], required_variables: [], variable_limits: { query_rules: 256 } },
  { key: 'iq.error.station', label: '检测站异常', category: 'iq', default_text: '暂时无法读取分组状态，请稍后重新查询。{{query_rules}}', allowed_variables: ['query_rules'], required_variables: [], variable_limits: { query_rules: 256 } },
  { key: 'iq.error.delivery_unknown', label: '截图送达未知', category: 'iq', default_text: '{{delivery_rules}}如果未收到，请稍后重试查询指令。{{query_rules}}', allowed_variables: ['delivery_rules', 'query_rules'], required_variables: [], variable_limits: { delivery_rules: 256, query_rules: 256 } },
]
const configuration = { schema_version: 1, catalog_version: 1, revision: 3, overrides: { 'iq.ack': '已接收' }, catalog }
const preview = { valid: true, text: '<svg onload="alert(1)">示例</svg>😀', length: 32, worst_length: 280, max_length: 2000, errors: [] }
const revision = { revision: 2, created_at: '2026-10-24T00:00:00Z', actor_id: 1, overrides: { 'common.menu': '旧菜单 {{rules}}' } }
let wrapper: ReturnType<typeof mount> | undefined
function deferred<T>() { let resolve!: (value: T) => void; const promise = new Promise<T>(done => { resolve = done }); return { promise, resolve } }
async function start() { wrapper = mount(QQReplyTemplatesPanel); await flushPromises(); return wrapper }
beforeEach(() => {
  vi.resetAllMocks(); localStorage.clear(); sessionStorage.clear(); locale.value = 'zh'
  auth.user = { id: 1, role: 'admin', email: 'admin@example.test' }; auth.sessionRevision = 'A'; auth.isAuthenticated = true
  localStorage.setItem('auth_user', JSON.stringify(auth.user)); localStorage.setItem('auth_session_id', 'A')
  vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockResolvedValue(structuredClone(configuration))
  vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mockImplementation(async input => ({ ...structuredClone(configuration), revision: 4, overrides: input.overrides }))
  vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockResolvedValue(preview)
  vi.mocked(adminQQReplyTemplatesAPI.replyTemplateRevisions).mockResolvedValue([revision])
  vi.mocked(adminQQReplyTemplatesAPI.replyTemplateRevision).mockResolvedValue(revision)
  vi.mocked(adminQQReplyTemplatesAPI.rollbackReplyTemplates).mockResolvedValue({ ...configuration, revision: 4, overrides: revision.overrides })
})
afterEach(() => { wrapper?.unmount(); wrapper = undefined })
describe('QQ reply templates', () => {
  it('loads dynamic catalog, defaults and overrides and selects templates by category', async () => {
    const panel = await start()
    expect(panel.findAll('[data-test="template-select"] option')).toHaveLength(3)
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('菜单 {{rules}}')
    await panel.get('[data-test="category-select"]').setValue('iq')
    expect(panel.findAll('[data-test="template-select"] option')).toHaveLength(2)
    await panel.get('[data-test="template-select"]').setValue('iq.ack')
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('已接收')
    expect(panel.get('[data-test="template-select"]').text()).toContain('智商确认')
  })
  it('uses optional English labels with catalog-label fallback', async () => {
    locale.value = 'en'; const panel = await start()
    expect(panel.get('[data-test="template-select"]').text()).toContain('Unified menu')
    expect(panel.get('[data-test="template-select"]').text()).toContain('截图说明')
  })
  it('inserts allowed variables at the caret and hides technical budgets', async () => {
    const panel = await start(); const editor = panel.get('textarea')
    await editor.setValue('😀 {{rules}}')
    ;(editor.element as HTMLTextAreaElement).setSelectionRange(2, 2)
    await panel.get('[data-test="variable-site_url"]').trigger('click')
    expect((editor.element as HTMLTextAreaElement).value).toBe('😀{{site_url}} {{rules}}')
    expect(panel.get('[data-test="template-length"]').text()).toContain('"length":24')
    expect(panel.get('[data-test="variable-rules"]').text()).toContain('qqReplyTemplates.templates.optionalContent')
    expect(panel.get('[data-test="variable-rules"]').attributes('disabled')).toBeUndefined()
    expect(panel.text()).not.toContain('"limit":200')
    expect(zh.qqReplyTemplates.templates.lengthHint).not.toContain('UTF-16')
    expect(en.qqReplyTemplates.templates.lengthHint).not.toContain('UTF-16')
  })
  it('previews fake data as plain text without HTML execution or configuration writes', async () => {
    const panel = await start()
    await panel.get('[data-test="preview-template"]').trigger('click'); await flushPromises()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenCalledWith({ key: 'common.menu', text: '菜单 {{rules}}' }, expect.any(AbortSignal))
    expect(panel.get('pre[data-test="template-preview"]').text()).toBe(preview.text)
    expect(panel.find('svg').exists()).toBe(false)
    expect(panel.text()).toContain('qqReplyTemplates.templates.livePreviewHint')
  })
  it('saves only overrides and revision, preserving other templates', async () => {
    const panel = await start(); await panel.get('textarea').setValue('新菜单 😀\n{{rules}}')
    await panel.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
    expect(adminQQReplyTemplatesAPI.saveReplyTemplates).toHaveBeenCalledWith({ expected_revision: 3, overrides: { 'common.menu': '新菜单 😀\n{{rules}}', 'iq.ack': '已接收' } }, expect.any(AbortSignal))
    expect(panel.text()).toContain('qqReplyTemplates.templates.saved')
    for (const storage of [localStorage, sessionStorage]) expect(Array.from({ length: storage.length }, (_, i) => storage.getItem(storage.key(i)!)).join()).not.toContain('新菜单')
  })
  it('restores defaults only in draft until save and omits default text from overrides', async () => {
    const panel = await start(); await panel.get('textarea').setValue('新菜单 {{rules}}')
    await panel.get('[data-test="restore-selected"]').trigger('click')
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('菜单 {{rules}}')
    await panel.get('[data-test="restore-all"]').trigger('click')
    expect(adminQQReplyTemplatesAPI.saveReplyTemplates).not.toHaveBeenCalled()
    await panel.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
    expect(vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mock.calls[0][0]).toEqual({ expected_revision: 3, overrides: {} })
  })
  it.each(['欢迎来到糖果小站，有问题请联系管理员。', '{{rules}} {{rules}}'])('saves ordinary text or repeated optional content: %s', async text => {
    const panel = await start(); await panel.get('textarea').setValue(text)
    expect(panel.get('[data-test="save-templates"]').attributes('disabled')).toBeUndefined()
    expect(panel.text()).not.toContain('qqReplyTemplates.templates.requiredVariableList')
    await panel.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
    expect(vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mock.calls[0][0].overrides['common.menu']).toBe(text)
  })
  it('fails closed on initial read failure and supports explicit retry', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockRejectedValueOnce({ message: 'PRIVATE-ERROR' })
    const panel = await start()
    expect(panel.find('textarea').exists()).toBe(false)
    expect(panel.find('[data-test="save-templates"]').exists()).toBe(false)
    expect(panel.text()).toContain('qqReplyTemplates.templates.loadFailed'); expect(panel.text()).not.toContain('PRIVATE-ERROR')
    await panel.get('[data-test="reload-templates"]').trigger('click'); await flushPromises()
    expect(panel.find('textarea').exists()).toBe(true)
  })
  it('preserves unsaved text and the expected revision on conflict without retry or overwrite', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mockRejectedValue({ status: 409 })
    const panel = await start(); await panel.get('textarea').setValue('本页草稿 {{rules}}')
    await panel.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('本页草稿 {{rules}}')
    expect(panel.text()).toContain('qqReplyTemplates.templates.conflict')
    expect(adminQQReplyTemplatesAPI.replyTemplates).toHaveBeenCalledTimes(1); expect(adminQQReplyTemplatesAPI.saveReplyTemplates).toHaveBeenCalledTimes(1)
    await panel.get('[data-test="reload-templates"]').trigger('click')
    expect(adminQQReplyTemplatesAPI.replyTemplates).toHaveBeenCalledTimes(1)
    expect(panel.find('[data-test="confirm-reload"]').exists()).toBe(true)
  })
  it('loads revision details and requires an explicit confirmation before rollback', async () => {
    const panel = await start(); await panel.get('[data-test="history-templates"]').trigger('click'); await flushPromises()
    await panel.get('[data-test="revision-2"]').trigger('click'); await flushPromises()
    expect(adminQQReplyTemplatesAPI.replyTemplateRevision).toHaveBeenCalledWith(2, expect.any(AbortSignal))
    expect(panel.text()).toContain('旧菜单 {{rules}}')
    await panel.get('[data-test="rollback-template"]').trigger('click')
    expect(adminQQReplyTemplatesAPI.rollbackReplyTemplates).not.toHaveBeenCalled()
    expect(panel.find('[role="alertdialog"]').exists()).toBe(true)
    await panel.get('[data-test="confirm-rollback"]').trigger('click'); await flushPromises()
    expect(adminQQReplyTemplatesAPI.rollbackReplyTemplates).toHaveBeenCalledWith({ expected_revision: 3, revision: 2 }, expect.any(AbortSignal))
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('旧菜单 {{rules}}')
  })
  it('discards stale preview after a draft edit and aborts its request', async () => {
    const pending = deferred<typeof preview>(); vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockReturnValue(pending.promise)
    const panel = await start(); await panel.get('[data-test="preview-template"]').trigger('click')
    const signal = vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mock.calls[0][1]
    await panel.get('textarea').setValue('更新 {{rules}}'); expect(signal?.aborted).toBe(true)
    pending.resolve(preview); await flushPromises(); expect(panel.find('[data-test="template-preview"]').exists()).toBe(false)
  })
  it.each(['logout', 'account', 'role', 'same-user-login'])('clears draft, history and late preview on %s', async change => {
    const pending = deferred<typeof preview>(); vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockReturnValue(pending.promise)
    const panel = await start(); await panel.get('textarea').setValue('私人草稿 {{rules}}')
    await panel.get('[data-test="history-templates"]').trigger('click'); await flushPromises()
    await panel.get('[data-test="revision-2"]').trigger('click'); await flushPromises()
    await panel.get('[data-test="preview-template"]').trigger('click')
    const signal = vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mock.calls[0][1]
    if (change === 'logout') auth.isAuthenticated = false
    if (change === 'account') auth.user.id = 2
    if (change === 'role') auth.user.role = 'user'
    if (change === 'same-user-login') auth.sessionRevision = 'B'
    await flushPromises(); pending.resolve(preview); await flushPromises()
    expect(signal?.aborted).toBe(true); expect(panel.find('textarea').exists()).toBe(false)
    expect(panel.text()).not.toContain('私人草稿'); expect(panel.text()).not.toContain('旧菜单'); expect(panel.text()).not.toContain(preview.text)
    expect(panel.text()).toContain('qqReplyTemplates.sessionChanged')
  })
  it('ignores save completing after logout', async () => {
    const pending = deferred<typeof configuration>(); vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mockReturnValue(pending.promise)
    const panel = await start(); await panel.get('textarea').setValue('草稿 {{rules}}')
    await panel.get('[data-test="save-templates"]').trigger('click'); auth.isAuthenticated = false
    pending.resolve({ ...configuration, revision: 4 }); await flushPromises()
    expect(panel.text()).not.toContain('qqReplyTemplates.templates.saved'); expect(panel.find('textarea').exists()).toBe(false)
    expect(vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mock.calls[0][1]?.aborted).toBe(true)
  })
  it('aborts load on unmount and never installs the late data', async () => {
    const pending = deferred<typeof configuration>(); vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockReturnValue(pending.promise)
    const panel = await start(); const signal = vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mock.calls[0][0]
    panel.unmount(); wrapper = undefined; pending.resolve(configuration); await flushPromises()
    expect(signal?.aborted).toBe(true); expect(adminQQReplyTemplatesAPI.saveReplyTemplates).not.toHaveBeenCalled()
  })
})


describe('QQ reply template edge cases', () => {
  it('permits 1000 surrogate-pair emoji and blocks the next one at the UTF-16 boundary', async () => {
    const panel = await start(); await panel.get('[data-test="template-select"]').setValue('iq.caption')
    await panel.get('textarea').setValue('😀'.repeat(1000))
    expect(panel.get('[data-test="save-templates"]').attributes('disabled')).toBeUndefined()
    await panel.get('textarea').setValue('😀'.repeat(1001))
    expect(panel.get('[data-test="save-templates"]').attributes('disabled')).toBeDefined()
    expect(panel.text()).toContain('qqReplyTemplates.templates.tooLong')
  })
  it('never shows a previous template preview after switching scenarios', async () => {
    const pending = deferred<typeof preview>(); vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockReturnValue(pending.promise)
    const panel = await start(); await panel.get('[data-test="preview-template"]').trigger('click')
    await panel.get('[data-test="template-select"]').setValue('iq.caption')
    pending.resolve(preview); await flushPromises()
    expect(panel.find('[data-test="template-preview"]').exists()).toBe(false)
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('截图说明默认文案')
  })
  it('ignores history arriving after a cross-tab login replacement', async () => {
    const pending = deferred<typeof revision[]>(); vi.mocked(adminQQReplyTemplatesAPI.replyTemplateRevisions).mockReturnValue(pending.promise)
    const panel = await start(); await panel.get('[data-test="history-templates"]').trigger('click')
    localStorage.setItem('auth_session_id', 'replacement'); window.dispatchEvent(new Event('storage'))
    pending.resolve([revision]); await flushPromises()
    expect(panel.text()).toContain('qqReplyTemplates.sessionChanged'); expect(panel.find('[data-test="revision-2"]').exists()).toBe(false)
    expect(vi.mocked(adminQQReplyTemplatesAPI.replyTemplateRevisions).mock.calls[0][0]?.aborted).toBe(true)
  })
  it('preserves current drafts if a rollback conflicts with a newer revision', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.rollbackReplyTemplates).mockRejectedValue({ status: 409 })
    const panel = await start(); await panel.get('textarea').setValue('仍应保留 {{rules}}')
    await panel.get('[data-test="history-templates"]').trigger('click'); await flushPromises()
    await panel.get('[data-test="revision-2"]').trigger('click'); await flushPromises()
    await panel.get('[data-test="rollback-template"]').trigger('click'); await panel.get('[data-test="confirm-rollback"]').trigger('click'); await flushPromises()
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('仍应保留 {{rules}}')
    expect(panel.text()).toContain('qqReplyTemplates.templates.conflict')
    expect(adminQQReplyTemplatesAPI.replyTemplates).toHaveBeenCalledTimes(1); expect(adminQQReplyTemplatesAPI.rollbackReplyTemplates).toHaveBeenCalledTimes(1)
  })
})

describe('QQ reply preview diagnostics', () => {
  it('translates controlled validation codes and never exposes unexpected error text', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockResolvedValue({ ...preview, valid: false, text: '', errors: ['unknown_variable', 'empty_rendered_text', 'PRIVATE-ERROR'] })
    const panel = await start(); await panel.get('[data-test="preview-template"]').trigger('click'); await flushPromises()
    expect(panel.text()).toContain('qqReplyTemplates.templates.validation.unknownVariable')
    expect(panel.text()).toContain('qqReplyTemplates.templates.validation.emptyRenderedText')
    expect(panel.text()).not.toContain('PRIVATE-ERROR')
    expect(panel.text()).not.toContain('required_variable_once')
  })
})

describe('QQ reply live editor', () => {
  beforeEach(() => { vi.useFakeTimers() })
  afterEach(() => { vi.useRealTimers() })
  async function settlePreview() { await vi.advanceTimersByTimeAsync(350); await flushPromises() }
  function localizedCatalog() {
    vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockResolvedValue({ ...structuredClone(configuration), catalog: [
      { ...catalog[0], default_text: '欢迎\n{{iq_commands}}', allowed_variables: ['iq_commands', 'group_names'], required_variables: [], variable_limits: { iq_commands: 128, group_names: 680 } },
      catalog[1]
    ] })
  }
  it('automatically previews initial text and coalesces edits without saving', async () => {
    const panel = await start(); await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'common.menu', text: '菜单 {{rules}}' }, expect.any(AbortSignal))
    expect(panel.get('[data-test="template-preview"]').text()).toBe(preview.text)
    await panel.get('textarea').setValue('第一 {{rules}}')
    expect(panel.find('[data-test="template-preview"]').exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(200)
    await panel.get('textarea').setValue('第二 {{rules}}')
    await vi.advanceTimersByTimeAsync(349)
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1); await flushPromises()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenCalledTimes(2)
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'common.menu', text: '第二 {{rules}}' }, expect.any(AbortSignal))
    expect(adminQQReplyTemplatesAPI.saveReplyTemplates).not.toHaveBeenCalled()
  })
  it('shows localized placeholders, inserts readable names and serializes only canonical variables', async () => {
    localizedCatalog(); const panel = await start(); const editor = panel.get('textarea')
    expect((editor.element as HTMLTextAreaElement).value).toBe('欢迎\n{{智商查询指令}}')
    expect(panel.get('[data-test="variable-iq_commands"]').attributes('disabled')).toBeUndefined()
    expect(panel.get('[data-test="variable-iq_commands"]').text()).toContain('智商查询指令')
    expect(panel.get('[data-test="variable-iq_commands"]').text()).not.toContain('iq_commands')
    ;(editor.element as HTMLTextAreaElement).setSelectionRange(0, 0)
    await panel.get('[data-test="variable-group_names"]').trigger('click')
    expect((editor.element as HTMLTextAreaElement).value).toContain('{{可用分组名称}}')
    await editor.setValue('你好\n{{智商查询指令}}\n{{可用分组名称}}')
    await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'common.menu', text: '你好\n{{iq_commands}}\n{{group_names}}' }, expect.any(AbortSignal))
    await panel.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
    expect(vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mock.calls[0][0].overrides['common.menu']).toBe('你好\n{{iq_commands}}\n{{group_names}}')
  })
  it('automatically refreshes scene and restored defaults, including after a reload', async () => {
    const panel = await start(); await settlePreview()
    await panel.get('[data-test="template-select"]').setValue('iq.caption'); await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'iq.caption', text: '截图说明默认文案' }, expect.any(AbortSignal))
    await panel.get('textarea').setValue('更改帮助'); await settlePreview()
    await panel.get('[data-test="restore-selected"]').trigger('click'); await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'iq.caption', text: '截图说明默认文案' }, expect.any(AbortSignal))
    await panel.get('[data-test="reload-templates"]').trigger('click'); await flushPromises(); await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenCalledTimes(5)
  })
  it('retries a failed preview when restoring an already-default scene', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockRejectedValueOnce(new Error('offline'))
    const panel = await start(); await settlePreview()
    expect(panel.text()).toContain('qqReplyTemplates.templates.previewFailed')
    await panel.get('[data-test="restore-selected"]').trigger('click'); await settlePreview()
    expect(panel.get('[data-test="template-preview"]').text()).toBe(preview.text)
  })
  it('keeps the latest automatic result when aborted requests resolve out of order', async () => {
    const old = deferred<typeof preview>(), recent = deferred<typeof preview>()
    vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockReturnValueOnce(old.promise).mockReturnValueOnce(recent.promise)
    const panel = await start(); await settlePreview()
    const signal = vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mock.calls[0][1]
    await panel.get('textarea').setValue('最新 {{rules}}'); expect(signal?.aborted).toBe(true)
    await settlePreview(); recent.resolve({ ...preview, text: '最新效果' }); await flushPromises()
    old.resolve({ ...preview, text: '过期效果' }); await flushPromises()
    expect(panel.get('[data-test="template-preview"]').text()).toBe('最新效果')
  })
  it('does not preview incomplete IME input and refreshes once composition ends', async () => {
    const panel = await start(); await settlePreview(); const editor = panel.get('textarea')
    await editor.trigger('compositionstart')
    ;(editor.element as HTMLTextAreaElement).value = '拼音 zhong {{rules}}'
    await editor.trigger('input'); await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenCalledTimes(1)
    expect(panel.find('[data-test="template-preview"]').exists()).toBe(false)
    ;(editor.element as HTMLTextAreaElement).value = '中文 {{rules}}'
    await editor.trigger('compositionend'); await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'common.menu', text: '中文 {{rules}}' }, expect.any(AbortSignal))
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenCalledTimes(2)
  })
  it.each(['unmount', 'logout'])('cleans the scheduled preview on %s', async change => {
    const panel = await start()
    if (change === 'unmount') { panel.unmount(); wrapper = undefined } else auth.isAuthenticated = false
    await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).not.toHaveBeenCalled()
  })
  it('shows failed or invalid current previews with explicit retry and never substitutes old text', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockRejectedValueOnce(new Error('PRIVATE'))
    const panel = await start(); await settlePreview()
    expect(panel.text()).toContain('qqReplyTemplates.templates.previewFailed')
    expect(panel.text()).not.toContain('PRIVATE'); expect(panel.find('[data-test="template-preview"]').exists()).toBe(false)
    await panel.get('[data-test="preview-template"]').trigger('click'); await flushPromises()
    expect(panel.get('[data-test="template-preview"]').text()).toBe(preview.text)
    vi.mocked(adminQQReplyTemplatesAPI.previewReplyTemplate).mockResolvedValueOnce({ ...preview, valid: false, text: '不得显示的默认效果', errors: ['malformed_placeholder'] })
    await panel.get('textarea').setValue('自动内容 {{rules'); await settlePreview()
    expect(panel.find('[data-test="template-preview"]').exists()).toBe(false)
    expect(panel.text()).not.toContain('不得显示的默认效果')
  })
  it('keeps optional readable content and drafts unchanged across language switches', async () => {
    localizedCatalog(); const panel = await start(); await panel.get('textarea').setValue('没有自动内容')
    expect(panel.text()).toContain('智商查询指令'); expect(panel.text()).not.toContain('iq_commands')
    await panel.get('[data-test="variable-iq_commands"]').trigger('click')
    const canonical = '没有自动内容{{iq_commands}}'
    locale.value = 'en'; await flushPromises(); await settlePreview()
    expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'common.menu', text: canonical }, expect.any(AbortSignal))
    locale.value = 'zh'; await flushPromises()
    expect((panel.get('textarea').element as HTMLTextAreaElement).value).toBe('没有自动内容{{智商查询指令}}')
  })
})


describe('QQ free reply editing', () => {
  it('lets every real catalog scenario replace all automatic content with the administrator’s own text', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockResolvedValue({ ...configuration, overrides: {}, catalog: structuredClone(serverCatalog) })
    const panel = await start(), overrides: Record<string, string> = {}
    expect(serverCatalog).toHaveLength(6)
    for (const item of serverCatalog) {
      expect(item.required_variables).toEqual([])
      await panel.get('[data-test="template-select"]').setValue(item.key)
      overrides[item.key] = `欢迎来到糖果小站（${item.key}），有问题请联系管理员。`
      await panel.get('textarea').setValue(overrides[item.key])
      expect(panel.get('[data-test="save-templates"]').attributes('disabled')).toBeUndefined()
      expect(panel.text()).not.toContain('qqReplyTemplates.templates.requiredVariableList')
    }
    await panel.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
    expect(adminQQReplyTemplatesAPI.saveReplyTemplates).toHaveBeenCalledWith({ expected_revision: 3, overrides }, expect.any(AbortSignal))
  })
  it('explains that all automatic content is optional and ordinary text is freely editable', async () => {
    const panel = await start()
    expect(zh.qqReplyTemplates.templates.autoContentHint).toContain('自动内容均为可选，可全部删除，或直接写自己的文字')
    expect(en.qqReplyTemplates.templates.autoContentHint).toContain('All automatic content is optional')
    expect(zh.qqReplyTemplates.templates.editorHint).not.toContain('请保留完整')
    expect(panel.text()).not.toContain('qqReplyTemplates.templates.requiredContent')
    expect(panel.text()).not.toContain('qqReplyTemplates.templates.requiredVariableList')
  })
  it('previews and saves the actual IQ caption after deleting the time-zone label and parentheses', async () => {
    vi.useFakeTimers()
    try {
      const caption = serverCatalog.find(item => item.key === 'iq.caption')!
      vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockResolvedValue({ ...configuration, overrides: {}, catalog: [caption] })
      const panel = await start(), editor = panel.get('textarea')
      const initial = (editor.element as HTMLTextAreaElement).value
      expect(initial).toContain('（{{时间所属时区}}）')
      await editor.setValue(initial.replace('（{{时间所属时区}}）', ''))
      await vi.advanceTimersByTimeAsync(350); await flushPromises()
      const text = caption.default_text.replace('（{{timezone}}）', '')
      expect(adminQQReplyTemplatesAPI.previewReplyTemplate).toHaveBeenLastCalledWith({ key: 'iq.caption', text }, expect.any(AbortSignal))
      expect(panel.get('[data-test="save-templates"]').attributes('disabled')).toBeUndefined()
      expect(panel.text()).not.toContain('qqReplyTemplates.templates.requiredVariableList')
      await panel.get('[data-test="save-templates"]').trigger('click'); await flushPromises()
      expect(vi.mocked(adminQQReplyTemplatesAPI.saveReplyTemplates).mock.calls[0][0].overrides['iq.caption']).toBe(text)
    } finally { vi.useRealTimers() }
  })
  it('allows inserting the same automatic content again at the caret and still enforces the expanded length limit', async () => {
    vi.mocked(adminQQReplyTemplatesAPI.replyTemplates).mockResolvedValue({ ...configuration, overrides: {}, catalog: [{
      ...catalog[0], default_text: '{{group_names}}', allowed_variables: ['group_names'], required_variables: [], variable_limits: { group_names: 680 }
    }] })
    const panel = await start(), editor = panel.get('textarea')
    ;(editor.element as HTMLTextAreaElement).setSelectionRange(0, 0)
    await panel.get('[data-test="variable-group_names"]').trigger('click')
    expect((editor.element as HTMLTextAreaElement).value).toBe('{{可用分组名称}}{{可用分组名称}}')
    expect(panel.get('[data-test="save-templates"]').attributes('disabled')).toBeUndefined()
    await panel.get('[data-test="variable-group_names"]').trigger('click')
    expect((editor.element as HTMLTextAreaElement).value).toBe('{{可用分组名称}}{{可用分组名称}}{{可用分组名称}}')
    expect(panel.get('[data-test="save-templates"]').attributes('disabled')).toBeDefined()
    expect(panel.text()).toContain('qqReplyTemplates.templates.tooLong')
    expect(adminQQReplyTemplatesAPI.saveReplyTemplates).not.toHaveBeenCalled()
  })
})
