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
  'usage.accountCost': 'Cost',
  'usage.standardCost': 'Standard',
  'usage.avgDuration': 'Avg Duration',
}

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: { percent: string }) => key === 'usage.cacheShare' ? `缓存${params?.percent}%` : messages[key] ?? key,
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
  it('uses filtered raw totals only when enabled for the user view', async () => {
    const wrapper = mount(UsageStatsCards, {
      props: { stats: { ...stats, total_cache_tokens: 90, total_tokens: 1000 } },
      global: { stubs: { Icon: true, Teleport: true } },
    })
    expect(wrapper.text()).not.toContain('9.00%')
    await wrapper.setProps({ showCacheShare: true })
    expect(wrapper.text()).toContain('9.00%')
    await wrapper.setProps({ stats: { ...stats, total_cache_tokens: 90, total_tokens: 100 } })
    expect(wrapper.text()).toContain('90.00%')
    await wrapper.setProps({ stats: { ...stats, total_cache_tokens: 2675, total_tokens: 100000 } })
    expect(wrapper.text()).toContain('2.68%')
    await wrapper.setProps({ stats: { ...stats, total_cache_tokens: 1, total_tokens: 100000 } })
    expect(wrapper.get('[data-testid=usage-cache-share]').classes()).toContain('bg-violet-100')
    expect(wrapper.text()).toContain('0.00%')
    await wrapper.setProps({ stats: { ...stats, total_cache_tokens: 0, total_tokens: 10 } })
    expect(wrapper.text()).toContain('0.00%')
    await wrapper.setProps({ stats: { ...stats, total_cache_tokens: 0, total_tokens: 0 } })
    expect(wrapper.text()).toContain('—')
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
