import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

import UsageStatsCards from '../UsageStatsCards.vue'

const messages: Record<string, string> = {
  'usage.totalRequests': 'Total Requests',
  'usage.inSelectedRange': 'in selected range',
  'usage.totalTokens': 'Total Tokens',
  'usage.in': 'In',
  'usage.out': 'Out',
  'usage.cacheTotal': 'Cache',
  'usage.cacheBreakdown': 'Cache Token Breakdown',
  'usage.cacheCreationTokensLabel': 'Cache Creation',
  'usage.cacheReadTokensLabel': 'Cache Read',
  'usage.totalCost': 'Total Cost',
  'usage.accountCost': 'Account cost',
  'usage.standardCost': 'Standard',
  'usage.avgDuration': 'Avg Duration',
}

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: { percent: string }) => key === 'usage.cacheShare' ? `缓存率 ${params?.percent}%` : messages[key] ?? key,
    }),
  }
})

const stats = {
  total_requests: 1,
  total_input_tokens: 100,
  total_output_tokens: 50,
  total_cache_tokens: 34,
  total_cache_creation_tokens: 12,
  total_cache_read_tokens: 22,
  total_tokens: 184,
  total_cost: 0.001,
  total_actual_cost: 0.001,
  total_account_cost: 0.001,
  average_duration_ms: 250,
}

describe('UsageStatsCards', () => {
  it('uses filtered input totals for both views and respects account cost visibility', async () => {
    const totals = (read: number, input: number, created = 0, denominator = input + read + created) => ({
      ...stats,
      total_input_tokens: input,
      total_cache_tokens: read + created,
      total_cache_read_tokens: read,
      total_cache_creation_tokens: created,
      total_tokens: input + read + created + stats.total_output_tokens,
      total_cache_rate_input_tokens: denominator,
    })
    const wrapper = mount(UsageStatsCards, {
      props: { stats: totals(90, 910) },
      global: { stubs: { Icon: true, Teleport: true } },
    })
    const badge = () => wrapper.get('[data-testid=usage-cache-share]')
    expect(badge().text()).toBe('缓存率 9.00%')
    expect(wrapper.text()).toContain('Account cost $0.0010')
    await wrapper.setProps({ stats: totals(90, 10) })
    expect(badge().text()).toBe('缓存率 90.00%')
    // 50 historical writes are only present in the corrected denominator.
    await wrapper.setProps({ stats: totals(200, 100, 50, 400) })
    expect(badge().text()).toBe('缓存率 50.00%')
    expect(wrapper.text()).toContain('Cache: 250')
    await wrapper.setProps({ stats: totals(200, 100, 50, 0) })
    expect(badge().text()).toBe('—')
    await wrapper.setProps({ showAccountCost: false, stats: totals(200, 100, 50, 400) })
    expect(wrapper.text()).not.toContain('Account cost $0.0010')
    expect(badge().text()).toBe('缓存率 50.00%')
    await wrapper.setProps({ stats: totals(2675, 97325) })
    expect(badge().text()).toBe('缓存率 2.68%')
    await wrapper.setProps({ stats: totals(1, 99999) })
    expect(badge().classes()).toContain('bg-violet-100')
    expect(badge().text()).toBe('缓存率 0.00%')
    await wrapper.setProps({ stats: totals(0, 0, 10) })
    expect(badge().classes()).toContain('bg-gray-100')
    expect(badge().text()).toBe('缓存率 0.00%')
    await wrapper.setProps({ stats: totals(0, 0) })
    expect(badge().text()).toBe('—')
  })

  it('shows cache token breakdown values', () => {
    const wrapper = mount(UsageStatsCards, {
      props: {
        stats,
      },
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
        },
      },
    })

    const text = wrapper.text()
    expect(text).toContain('Cache: 34')
    expect(text).toContain('Cache Token Breakdown')
    expect(text).toContain('Cache Creation')
    expect(text).toContain('12')
    expect(text).toContain('Cache Read')
    expect(text).toContain('22')
  })

  it('keeps the cache tooltip out of the layout while it is hidden', () => {
    const wrapper = mount(UsageStatsCards, {
      props: {
        stats,
      },
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
        },
      },
    })

    // 浮层挂到 body 且默认 display: none，固定宽度不会撑宽窄屏页面
    const tooltip = wrapper.get('[role="tooltip"]')
    expect(tooltip.isVisible()).toBe(false)
  })
})
