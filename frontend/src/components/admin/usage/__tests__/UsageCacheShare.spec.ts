import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import zh from '@/i18n/locales/zh/dashboard'
import en from '@/i18n/locales/en/dashboard'
import UsageCacheShare from '../UsageCacheShare.vue'

const render = (props: InstanceType<typeof UsageCacheShare>['$props'], locale = 'zh') => {
  const i18n = createI18n({ legacy: false, locale, messages: { zh, en } })
  const wrapper = mount(UsageCacheShare, { props, global: { plugins: [i18n] } })
  const label = wrapper.text()
  wrapper.unmount()
  return label
}

const row = {
  input_tokens: 50, cache_creation_tokens: 50, cache_read_tokens: 100,
  cache_creation_5m_tokens: 20, cache_creation_1h_tokens: 30,
}

describe('user input cache hit rate', () => {
  it.each([
    [10000, 80000, 0, 10000, '缓存率 0.00%'],
    [10000, 40000, 40000, 10000, '缓存率 44.44%'],
    [10000, 0, 80000, 10000, '缓存率 88.89%'],
    [10000, 0, 80000, 90000, '缓存率 88.89%'],
    [0, 0, 90000, 10000, '缓存率 100.00%'],
    [0, 0, 0, 500, '—'],
    [0, 0, 0, 0, '—'],
    [19799, 0, 201, 1000, '缓存率 1.01%'],
    [444, 0, 4607, 21, '缓存率 91.21%'],
  ] as const)('agrees for row and filtered summary (%i ordinary, %i written, %i read, %i output)', (input, created, read, output, label) => {
    const data = { input_tokens: input, output_tokens: output, cache_read_tokens: read, cache_creation_tokens: created }
    const stats = {
      total_input_tokens: input, total_cache_creation_tokens: created, total_cache_read_tokens: read,
      total_cache_rate_input_tokens: input + created + read, total_tokens: input + created + read + output,
      total_cache_tokens: created + read,
    }
    expect(render({ row: data })).toBe(label)
    expect(render({ stats })).toBe(label)
  })

  it('falls back per row only to 5m and 1h, without duplicating lifetime breakdowns', () => {
    expect(render({ row: { ...row, cache_creation_tokens: 0 } })).toBe('缓存率 50.00%')
    expect(render({ row: { ...row, cache_creation_tokens: undefined } })).toBe('缓存率 50.00%')
    expect(render({ row: { ...row, cache_creation_tokens: 0, cache_creation_5m_tokens: -2 } })).toBe('缓存率 55.56%')
    const allBuckets = { ...row, cache_creation_30m_tokens: 40, cache_creation_12h_tokens: 10 }
    expect(render({ row: allBuckets }, 'en')).toBe('Cache hit rate 50.00%')
  })

  it('does not invent missing counts or percentages above 100%', () => {
    expect(render({ row: { input_tokens: 5, cache_read_tokens: 4 } })).toBe('—')
    expect(render({ row: { ...row, cache_read_tokens: undefined } })).toBe('—')
    expect(render({ row: { ...row, input_tokens: Number.NaN } })).toBe('—')
    expect(render({ row: { ...row, cache_read_tokens: -1 } })).toBe('—')
    expect(render({ stats: { total_cache_read_tokens: 50, total_cache_rate_input_tokens: 40 } })).toBe('—')
    expect(render({ stats: { total_cache_rate_input_tokens: 50 } })).toBe('—')
  })

  it('can read older stats with all three input counters, never the old cache share', () => {
    const stats = { total_input_tokens: 10, total_cache_creation_tokens: 80, total_cache_read_tokens: 10 }
    expect(render({ stats })).toBe('缓存率 10.00%')
    expect(render({ stats: { ...stats, total_cache_read_tokens: undefined } })).toBe('—')
  })
})
