import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { useAuthStore } from '@/stores/auth'
import type { User } from '@/types'
import WelfareSettingsView from '../WelfareSettingsView.vue'

const { getSettings, updateSettings, showError, showSuccess, fetchPublicSettings } = vi.hoisted(() => ({
  getSettings: vi.fn(), updateSettings: vi.fn(), showError: vi.fn(), showSuccess: vi.fn(), fetchPublicSettings: vi.fn()
}))
vi.mock('@/api/admin/welfare', () => ({ adminWelfareAPI: { getSettings, updateSettings, getStatistics: vi.fn().mockResolvedValue(null), getStatisticsUsers: vi.fn().mockResolvedValue(null), getStatisticsRecords: vi.fn().mockResolvedValue(null) } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess, fetchPublicSettings }) }))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'zh-CN' } })
}))

describe('WelfareSettingsView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    localStorage.setItem('auth_session_id', 'administrator-session')
    localStorage.setItem('auth_user', JSON.stringify({ id: 1, role: 'admin' }))
    localStorage.setItem('auth_token', 'administrator-token')
    setActivePinia(createPinia())
    useAuthStore().$patch({ user: { id: 1, role: 'admin' } as User, token: 'administrator-token' })
    getSettings.mockResolvedValue({ enabled: false, launch_at: null, rules_version: 3 })
    updateSettings.mockResolvedValue({ enabled: true, launch_at: '2026-09-19T00:00:00Z', rules_version: 3 })
    fetchPublicSettings.mockResolvedValue({ welfare_enabled: true })
  })
  afterEach(() => { localStorage.clear() })
  it('keeps the welfare and QQ reply template tabs after retiring invitation rewards', async () => {
    const wrapper = mount(WelfareSettingsView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, WelfareStatisticsPanel: true, QQReplyTemplatesPanel: true } }
    })
    await flushPromises()
    expect(wrapper.findAll('[role="tab"]').map(tab => tab.attributes('data-test')))
      .toEqual(['tab-statistics', 'tab-settings', 'tab-qq'])
    await wrapper.get('[data-test="tab-qq"]').trigger('click')
    expect(wrapper.get('#welfare-panel-qq').isVisible()).toBe(true)
    wrapper.unmount()
  })
  it('saves the rewards switch and refreshes public availability', async () => {
    const wrapper = mount(WelfareSettingsView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' } } } })
    await flushPromises()
    await wrapper.get('[data-test="tab-settings"]').trigger('click')
    await wrapper.get('input[type=checkbox]').setValue(true)
    await wrapper.get('[data-test="settings-form"]').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledWith({ enabled: true })
    expect(fetchPublicSettings).toHaveBeenCalledWith(true)
    expect(showSuccess).toHaveBeenCalledWith('welfare.admin.saved')
    wrapper.unmount()
  })
  it('does not turn a committed save into a failure when public refresh fails', async () => {
    fetchPublicSettings.mockRejectedValue(new Error('network'))
    const wrapper = mount(WelfareSettingsView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' } } } })
    await flushPromises()
    await wrapper.get('[data-test="tab-settings"]').trigger('click')
    await wrapper.get('[data-test="settings-form"]').trigger('submit')
    await flushPromises()
    expect(showSuccess).toHaveBeenCalled()
    expect(showError).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
