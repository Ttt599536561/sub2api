import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import Select from '@/components/common/Select.vue'
import MonitorSettingsPanel from '../MonitorSettingsPanel.vue'
import { CONCRETE_PLATFORM_OPTIONS } from '@/constants/platforms'
import type { MonitorConfig } from '@/api/channelMonitorV2'

const mocks = vi.hoisted(() => ({
  probeGroup: vi.fn(),
  getConfig: vi.fn(),
  updateConfig: vi.fn(),
  groups: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))
vi.mock('@/api/channelMonitorV2', () => ({
  probeGroup: mocks.probeGroup,
  getConfig: mocks.getConfig,
  updateConfig: mocks.updateConfig,
  MONITOR_ERROR_CATEGORIES: ['authentication', 'network'],
}))
vi.mock('@/api/admin', () => ({ adminAPI: { groups: { getAllIncludingInactive: mocks.groups } } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({
  cachedPublicSettings: { channel_monitor_enabled: true },
  showError: mocks.showError,
  showInfo: vi.fn(),
  showSuccess: mocks.showSuccess,
}) }))
vi.mock('@/utils/featureFlags', () => ({
  getChannelMonitorMode: () => 'v2',
  isChannelMonitorV2Mode: () => true,
}))
vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key, te: (key: string) => key.startsWith('channelMonitorV2.settings.probeErrors.CHANNEL_MONITOR_') }),
}))

function config(): MonitorConfig {
  return {
    version: 2,
    enabled: true,
    refresh_interval_seconds: 60,
    platforms: [
      { platform: 'openai', enabled: false, models: ['gpt-4'] },
      { platform: 'custom-provider', enabled: true, models: ['custom-model'] },
    ],
    group_ids: [42],
    ignored_error_categories: [],
    health_thresholds: {
      minimum_sample: 70, warning_error_rate: 0.1, critical_error_rate: 0.3,
      target_ttft_ms: 1500, warning_ttft_ms: 2000, critical_ttft_ms: 5000,
      warning_cache_rate: 0.7, critical_cache_rate: 0.4,
      error_weight: 0.5, ttft_weight: 0.3, cache_weight: 0.2,
    },
  }
}

async function panel(value = config()) {
  mocks.getConfig.mockResolvedValue(value)
  const wrapper = mount(MonitorSettingsPanel, { global: { stubs: { RouterLink: true, teleport: true } } })
  await flushPromises()
  return wrapper
}

function button(wrapper: Awaited<ReturnType<typeof panel>>, key: string) {
  return wrapper.findAll('button').find((item) => item.text() === 'channelMonitorV2.settings.' + key)!
}

async function add(wrapper: Awaited<ReturnType<typeof panel>>, platform: string) {
  wrapper.findComponent(Select).vm.$emit('update:modelValue', platform)
  await flushPromises()
  await button(wrapper, 'addPlatform').trigger('click')
}

beforeEach(() => {
  vi.clearAllMocks()
  mocks.groups.mockResolvedValue([])
  mocks.updateConfig.mockImplementation(async (value) => JSON.parse(JSON.stringify(value)))
})

describe('MonitorSettingsPanel platform configuration', () => {
  it('saves a reference range without publishing, preserves other groups and clears both limits', async () => {
    mocks.groups.mockResolvedValue([
      { id: 42, name: 'Group A', status: 'active' },
      { id: 43, name: 'Group B', status: 'active' },
    ])
    const wrapper = await panel({ ...config(), tps_reference_ranges: { '43': { min: 12, max: 15 } } })
    expect(wrapper.find('[data-publish-group="42"]').exists()).toBe(false)
    const min = wrapper.get('input[name=tps_min_42]')
    const max = wrapper.get('input[name=tps_max_42]')
    await min.setValue('0')
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    await max.setValue('4.5')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.lastCall?.[0].tps_reference_ranges).toEqual({
      '42': { min: 0, max: 4.5 }, '43': { min: 12, max: 15 },
    })
    await min.setValue('')
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    await max.setValue('')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.lastCall?.[0].tps_reference_ranges).toEqual({ '43': { min: 12, max: 15 } })
    await wrapper.get('input[name=tps_min_43]').setValue('')
    await wrapper.get('input[name=tps_max_43]').setValue('')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.lastCall?.[0].tps_reference_ranges).toEqual({})
    wrapper.unmount()
  })

  it('preserves the typed prefix until a complete TPS endpoint can be saved', async () => {
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Group A', status: 'active' }])
    const wrapper = await panel()
    const min = wrapper.get<HTMLInputElement>('input[name=tps_min_42]')
    const max = wrapper.get<HTMLInputElement>('input[name=tps_max_42]')
    await max.setValue('300')
    for (const [text, expected] of [['.5', 0.5], ['2e2', 200], ['0.5', 0.5]] as const) {
      await min.setValue('')
      let prefix = ''
      for (const char of text) {
        prefix += char
        await min.setValue(min.element.value + char)
        expect(min.element.value).toBe(prefix)
      }
      await button(wrapper, 'save').trigger('click')
      await flushPromises()
      expect(mocks.updateConfig.mock.lastCall?.[0].tps_reference_ranges['42']).toEqual({ min: expected, max: 300 })
    }

    await min.setValue('-')
    await min.setValue(min.element.value + '1')
    expect(min.element.value).toBe('-1')
    expect(min.attributes('aria-invalid')).toBe('true')
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    await min.setValue('0.5')
    expect(min.attributes('aria-invalid')).toBe('false')
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('validates edited bounds and omits untouched ranges when saving an older config', async () => {
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Group A', status: 'active' }])
    const wrapper = await panel()
    const min = wrapper.get('input[name=tps_min_42]')
    const max = wrapper.get('input[name=tps_max_42]')
    for (const [low, high] of [['20.01', '30'], ['20', '19.9'], ['-1', '30'], ['1e-999', '30']]) {
      await min.setValue(low)
      await max.setValue(high)
      expect(min.attributes('aria-invalid')).toBe('true')
      expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    }
    await min.setValue('')
    await max.setValue('')
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    await wrapper.findAll('button').find(item => item.text() === '5 min')!.trigger('click')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.lastCall?.[0]).not.toHaveProperty('tps_reference_ranges')
    wrapper.unmount()
  })

  it('probes only the saved group and preserves the operation across duplicate clicks and uncertain results', async () => {
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Group A', platform: 'custom-provider', status: 'active' }])
    localStorage.setItem('auth_session_id', 'probe-admin')
    const saved = { ...config(), low_traffic_display: {
      enabled: true, minimum_real_requests: 20, published_groups: [{
        group_id: 42, probes_per_round: 1, probe_model: 'model-a',
        cache_min_tenths: 800, cache_max_tenths: 900, ttft_min_ms: 200, ttft_max_ms: 800,
      }],
    } }
    let wrapper = await panel(saved)
    let probe = wrapper.get('[data-probe-group="42"]')
    await wrapper.get('input[name="probe_model"]').setValue('new-model')
    expect(probe.attributes('disabled')).toBeDefined()
    await wrapper.get('input[name="probe_model"]').setValue('model-a')
    let reject!: (error: Error) => void
    mocks.probeGroup.mockImplementationOnce(() => new Promise((_, fail) => { reject = fail }))
    const button = probe.element as HTMLButtonElement
    button.click()
    button.click()
    expect(mocks.probeGroup).toHaveBeenCalledTimes(1)
    const key = mocks.probeGroup.mock.calls[0][2]
    expect(key).toMatch(/^[0-9a-f-]{36}$/i)
    expect(mocks.probeGroup).toHaveBeenCalledWith(42, 2, key)
    reject(new Error('timeout'))
    await flushPromises()
    wrapper.unmount()
    wrapper = await panel(saved)
    probe = wrapper.get('[data-probe-group="42"]')
    // A retry routed to an older replica might see HTTP 404 after an earlier dispatch.
    mocks.probeGroup.mockRejectedValueOnce({ status: 404 })
    await probe.trigger('click')
    await flushPromises()
    for (const unexpected of ['proxy login page', { group_id: 43, status: 'success' }, { group_id: 42, status: 'unknown' }]) {
      mocks.probeGroup.mockResolvedValueOnce(unexpected)
      await probe.trigger('click')
      await flushPromises()
      expect(mocks.probeGroup).toHaveBeenLastCalledWith(42, 2, key)
      expect(mocks.showError).toHaveBeenLastCalledWith('channelMonitorV2.settings.probeError')
    }
    for (const status of ['running', 'success']) {
      mocks.probeGroup.mockResolvedValueOnce({ group_id: 42, status })
      await probe.trigger('click')
      await flushPromises()
      expect(mocks.probeGroup).toHaveBeenLastCalledWith(42, 2, key)
    }
    mocks.probeGroup.mockResolvedValueOnce({ group_id: 42, status: 'failure' })
    await probe.trigger('click')
    await flushPromises()
    expect(mocks.probeGroup.mock.lastCall?.[2]).not.toBe(key)
    expect(mocks.showError).toHaveBeenLastCalledWith('channelMonitorV2.settings.probeResult.failure')
    mocks.probeGroup.mockResolvedValueOnce({ group_id: 42, status: 'abandoned' })
    await probe.trigger('click')
    await flushPromises()
    expect(mocks.showError).toHaveBeenLastCalledWith('channelMonitorV2.settings.probeResult.abandoned')
    mocks.probeGroup.mockRejectedValueOnce({ status: 409, reason: 'CHANNEL_MONITOR_CONFIG_CONFLICT' })
    await probe.trigger('click')
    await flushPromises()
    expect(mocks.showError).toHaveBeenLastCalledWith('channelMonitorV2.settings.probeErrors.CHANNEL_MONITOR_CONFIG_CONFLICT')
    expect(mocks.updateConfig).not.toHaveBeenCalled()
    localStorage.removeItem('auth_session_id')
    wrapper.unmount()
    wrapper = await panel({ ...saved, platforms: saved.platforms.map(p => ({ ...p, enabled: false })) })
    expect(wrapper.find('[data-probe-group="42"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('edits an older published group without exposing or resaving retired prompt settings', async () => {
    const group = {
      group_id: 42, probes_per_round: 3, probe_model: 'model-a',
      cache_min_tenths: 800, cache_max_tenths: 900, ttft_min_ms: 200, ttft_max_ms: 800,
    }
    const legacyGroup = { ...group, custom_prompt_enabled: true, custom_prompt: '' }
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Group A', platform: 'custom-provider', status: 'active' }])
    const wrapper = await panel({ ...config(), low_traffic_display: {
      enabled: true, minimum_real_requests: 20, published_groups: [legacyGroup],
    } })
    expect(wrapper.find('[data-prompt-toggle]').exists()).toBe(false)
    expect(wrapper.find('textarea[name="custom_prompt"]').exists()).toBe(false)
    expect(wrapper.get('[data-probe-group="42"]').attributes('disabled')).toBeUndefined()
    await wrapper.get('input[name="probe_model"]').setValue('model-b')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.lastCall?.[0].low_traffic_display.published_groups)
      .toEqual([{ ...group, probe_model: 'model-b' }])
    wrapper.unmount()
  })

  it('publishes only explicitly selected active monitored groups and validates independent thresholds and ranges', async () => {
    const groups = [
      { id: 42, name: 'Group A', platform: 'custom-provider', status: 'active' },
      { id: 43, name: 'Outside scope', platform: 'custom-provider', status: 'active' },
      { id: 44, name: 'Inactive', platform: 'custom-provider', status: 'inactive' },
      { id: 45, name: 'Provider disabled', platform: 'openai', status: 'active' },
      { id: 46, name: 'Composite', platform: 'composite', status: 'active' },
    ]
    mocks.groups.mockResolvedValue(groups)
    const wrapper = await panel({ ...config(), group_ids: [42, 44, 45, 46] })
    await wrapper.get('[data-testid="low-traffic-toggle"]').trigger('click')
    expect(wrapper.find('[data-publish-group="43"]').exists()).toBe(false)
    expect(wrapper.find('[data-publish-group="44"]').exists()).toBe(false)
    expect(wrapper.find('[data-publish-group="45"]').exists()).toBe(false)
    expect(wrapper.find('[data-publish-group="46"]').exists()).toBe(true)
    await wrapper.get('input[name="minimum_real_requests"]').setValue('20')
    await wrapper.get('[data-publish-group="42"]').setValue(true)
    expect(wrapper.find('[data-probe-group="42"]').exists()).toBe(false)
    await wrapper.get('input[name="probe_model"]').setValue('  probe-light  ')
    await wrapper.get('input[name="cache_min"]').setValue('0.1')
    await wrapper.get('input[name="cache_max"]').setValue('100.0')
    await wrapper.get('input[name="ttft_min"]').setValue('0')
    await wrapper.get('input[name="ttft_max"]').setValue('0')
    await wrapper.get('input[name="probes_per_round"]').setValue('60')
    for (const [field, bad, restored] of [
      ['minimum_real_requests', '0', '20'], ['cache_min', '-1', '0.1'], ['cache_min', '0.11', '0.1'], ['cache_max', '0', '100'],
      ['cache_max', '100.1', '100'], ['ttft_min', '1', '0'], ['ttft_max', '0.1', '0'],
      ['probe_model', ' ', 'probe-light'], ['probe_model', 'probe\u0085light', 'probe-light'], ['probes_per_round', '61', '60'],
    ]) {
      const input = wrapper.get('input[name="' + field + '"]')
      await input.setValue(bad)
      expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
      await input.setValue(restored)
    }
    const model = wrapper.get('input[name="probe_model"]')
    await model.setValue('𐐷'.repeat(256))
    expect(button(wrapper, 'save').attributes('disabled')).toBeUndefined()
    await model.setValue('𐐷'.repeat(257))
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    await model.setValue('probe-light')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.calls[0][0]).toMatchObject({
      health_thresholds: { minimum_sample: 70 },
      low_traffic_display: { enabled: true, minimum_real_requests: 20, published_groups: [
        { group_id: 42, probes_per_round: 60, probe_model: 'probe-light', cache_min_tenths: 1, cache_max_tenths: 1000, ttft_min_ms: 0, ttft_max_ms: 0 },
      ] },
    })
    await wrapper.get('[data-publish-group="42"]').setValue(false)
    await button(wrapper, 'save').trigger('click'); await flushPromises()
    expect(mocks.updateConfig.mock.lastCall?.[0].low_traffic_display.published_groups).toEqual([])
    wrapper.unmount()
  })
  it('normalizes a server policy with a null published list to an explicit empty list', async () => {
    const original = config()
    const wrapper = await panel({
      ...original,
      low_traffic_display: { enabled: true, minimum_real_requests: 50, published_groups: null },
    } as unknown as MonitorConfig)
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(wrapper.get('input[name="minimum_real_requests"]').element).toHaveProperty('value', '50')
    await wrapper.get('input[name="minimum_real_requests"]').setValue('1000001')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig).toHaveBeenCalledWith(expect.objectContaining({
      low_traffic_display: { enabled: true, minimum_real_requests: 1000001, published_groups: [] },
    }))
    wrapper.unmount()
  })

  it('can disable the policy even when an unsaved published group is incomplete', async () => {
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Group A', platform: 'custom-provider', status: 'active' }])
    const original = { ...config(), low_traffic_display: { enabled: true, minimum_real_requests: 20, published_groups: [] } }
    const wrapper = await panel(original)
    await wrapper.get('[data-publish-group="42"]').setValue(true)
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="low-traffic-toggle"]').trigger('click')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig).toHaveBeenCalledWith(expect.objectContaining({
      low_traffic_display: { ...original.low_traffic_display, enabled: false },
    }))
    wrapper.unmount()
  })

  it('preserves saved publication settings when saving a different setting', async () => {
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Dormant', platform: 'custom-provider', status: 'inactive' }])
    const policy = { enabled: true, minimum_real_requests: 20, published_groups: [{
      group_id: 42, probes_per_round: 3, probe_model: 'probe-light',
      cache_min_tenths: 600, cache_max_tenths: 900, ttft_min_ms: 100, ttft_max_ms: 800,
    }] }
    const wrapper = await panel({ ...config(), low_traffic_display: policy })
    expect(wrapper.find('[data-publish-group="42"]').exists()).toBe(false)
    await wrapper.findAll('button').find((item) => item.text() === '5 min')!.trigger('click')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.lastCall?.[0]).toHaveProperty('refresh_interval_seconds', 300)
    expect(mocks.updateConfig.mock.lastCall?.[0]).not.toHaveProperty('low_traffic_display')
    wrapper.unmount()
  })

  it('restores the selected publication when a draft scope change is undone', async () => {
    mocks.groups.mockResolvedValue([
      { id: 42, name: 'Published', platform: 'custom-provider', status: 'active' },
      { id: 43, name: 'Other group', platform: 'custom-provider', status: 'active' },
    ])
    const wrapper = await panel({ ...config(), group_ids: [], low_traffic_display: {
      enabled: true, minimum_real_requests: 20, published_groups: [{
        group_id: 42, probes_per_round: 3, probe_model: 'probe-light',
        cache_min_tenths: 600, cache_max_tenths: 900, ttft_min_ms: 100, ttft_max_ms: 800,
      }],
    } })
    const scope = wrapper.findAll('input[type="checkbox"]').find(input =>
      input.element.parentElement?.textContent?.includes('Other group'))!
    await scope.setValue(true)
    expect(wrapper.find('[data-publish-group="42"]').exists()).toBe(false)
    await button(wrapper, 'groupsAll').trigger('click')
    expect(wrapper.get<HTMLInputElement>('[data-publish-group="42"]').element.checked).toBe(true)
    expect(wrapper.get('input[name="probe_model"]').element).toHaveProperty('value', 'probe-light')
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('adds a missing provider and saves its models without changing existing settings', async () => {
    const original = config()
    const wrapper = await panel(original)
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    expect(wrapper.findComponent(Select).props('options')).not.toContainEqual(expect.objectContaining({ value: 'openai' }))

    await wrapper.findComponent(Select).find('button').trigger('click')
    const option = wrapper.findAll('[role="option"]').find((item) => item.text() === 'DeepSeek')!
    await option.trigger('click')
    await button(wrapper, 'addPlatform').trigger('click')
    expect(button(wrapper, 'addPlatform').attributes('disabled')).toBeDefined()
    expect(wrapper.findComponent(Select).props('options')).not.toContainEqual(
      expect.objectContaining({ value: 'deepseek' })
    )
    const models = wrapper.findAll('input[type="text"]').at(-1)!
    await models.setValue(' deepseek-chat, deepseek-reasoner, deepseek-chat ')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()

    expect(mocks.updateConfig).toHaveBeenCalledWith({
      ...original,
      platforms: [...original.platforms, {
        platform: 'deepseek', enabled: true, models: ['deepseek-chat', 'deepseek-reasoner'],
      }],
    })
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    expect(original.platforms).toHaveLength(2)

    const persisted = mocks.updateConfig.mock.results[0].value
    wrapper.unmount()
    const reloaded = await panel(await persisted)
    expect((reloaded.findAll('input[type="text"]').at(-1)!.element as HTMLInputElement).value).toBe('deepseek-chat, deepseek-reasoner')
    expect(reloaded.findComponent(Select).props('options')).not.toContainEqual(
      expect.objectContaining({ value: 'deepseek' })
    )
    reloaded.unmount()
  })

  it('can start with no configured platforms and rejects duplicate additions', async () => {
    const wrapper = await panel({ ...config(), platforms: [] })
    expect(button(wrapper, 'addPlatform').attributes('disabled')).toBeDefined()
    await add(wrapper, 'kimi')
    await add(wrapper, 'kimi')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig.mock.calls[0][0].platforms).toEqual([
      { platform: 'kimi', enabled: true, models: [] },
    ])
    wrapper.unmount()
  })

  it('checks the original decimal and the JSON number before enabling save', async () => {
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Group A', status: 'active' }])
    const wrapper = await panel()
    const min = wrapper.get<HTMLInputElement>('input[name=tps_min_42]')
    const max = wrapper.get<HTMLInputElement>('input[name=tps_max_42]')
    await min.setValue('0')
    for (const text of ['1.7999999999999998', '20.0000000000000001', '9007199254740993', '100000000000000001e-1', '-0', '5e-99999', '5e99999']) {
      await max.setValue(text)
      expect(max.element.value).toBe(text)
      expect(button(wrapper, 'save').attributes('disabled'), text).toBeDefined()
    }
    expect(mocks.updateConfig).not.toHaveBeenCalled()
    for (const [text, expected] of [['1.8000', 1.8], ['.5000', 0.5], ['2e2', 200], ['9007199254740992', 9007199254740992], ['0e99999', 0]] as const) {
      await max.setValue(text)
      expect(button(wrapper, 'save').attributes('disabled'), text).toBeUndefined()
      await button(wrapper, 'save').trigger('click')
      await flushPromises()
      expect(mocks.updateConfig.mock.lastCall?.[0].tps_reference_ranges['42']).toEqual({ min: 0, max: expected })
    }
    wrapper.unmount()
  })

  it.each([400, 0])('keeps both the config and the TPS text after save fails with status %i', async (status) => {
    mocks.groups.mockResolvedValue([{ id: 42, name: 'Group A', status: 'active' }])
    const wrapper = await panel()
    const min = wrapper.get<HTMLInputElement>('input[name=tps_min_42]')
    await wrapper.findAll('button').find(item => item.text() === '5 min')!.trigger('click')
    await min.setValue('.50')
    await wrapper.get('input[name=tps_max_42]').setValue('30')
    mocks.updateConfig.mockRejectedValueOnce({ status, message: 'save failed' })
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.showError).toHaveBeenCalledOnce()
    expect(mocks.getConfig).toHaveBeenCalledTimes(1)
    expect(min.element.value).toBe('.50')
    await min.setValue('1.5')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.updateConfig).toHaveBeenCalledTimes(2)
    expect(mocks.updateConfig.mock.lastCall?.[0]).toMatchObject({
      refresh_interval_seconds: 300,
      tps_reference_ranges: { '42': { min: 1.5, max: 30 } },
    })
    wrapper.unmount()
  })

  it('reloads the current server config and available options on a version conflict', async () => {
    const wrapper = await panel()
    mocks.updateConfig.mockRejectedValueOnce({ status: 409, message: 'version conflict' })
    await add(wrapper, 'minimax')
    await button(wrapper, 'save').trigger('click')
    await flushPromises()
    expect(mocks.showError).toHaveBeenCalledOnce()
    expect(wrapper.findComponent(Select).props('options')).toContainEqual(
      expect.objectContaining({ value: 'minimax' })
    )
    expect(wrapper.findAll('input[type="text"]')).toHaveLength(2)
    expect(button(wrapper, 'save').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('hides the add control after every supported platform is configured', async () => {
    const wrapper = await panel({
      ...config(),
      platforms: CONCRETE_PLATFORM_OPTIONS.map(({ value }) => ({ platform: value, enabled: true, models: [] })),
    })
    expect(wrapper.findComponent(Select).exists()).toBe(false)
    expect(button(wrapper, 'addPlatform')).toBeUndefined()
    wrapper.unmount()
  })
})
