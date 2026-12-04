import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import AccountCacheRateCell from '../AccountCacheRateCell.vue'

describe('AccountCacheRateCell', () => {
  it.each([
    { rate: 3 / 2000, expected: '0.2%' },
    { rate: 181 / 2000, expected: '9.1%' },
    { rate: 0, expected: '0.0%' },
    { rate: null, expected: '—' },
  ])('displays $expected for a cache ratio of $rate', ({ rate, expected }) => {
    const i18n = createI18n({
      legacy: false,
      locale: 'zh',
      messages: { zh: { admin: { accounts: { cacheRate24h: { sampleCount: '{count} 笔' } } } } },
    })
    const wrapper = mount(AccountCacheRateCell, {
      props: { status: 'ready', stats: { cache_rate: rate, sample_count: rate === null ? 0 : 1 } },
      global: { plugins: [i18n] },
    })
    expect(wrapper.get('[aria-describedby]').text()).toBe(expected)
    wrapper.unmount()
  })
})
