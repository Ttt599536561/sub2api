import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import en from '@/i18n/locales/en/channelMonitorV2'
import zh from '@/i18n/locales/zh/channelMonitorV2'
import MonitorCard from '../MonitorCard.vue'
import MonitorCards from '../MonitorCards.vue'
import MonitorBars from '../MonitorBars.vue'
import type { SummaryHealth } from '@/api/channelMonitorV2'
import { buildCards, buildPublishedCards, groupByProvider } from '../monitorCards'
import { coverage, group, health, metrics, row, zeroMetrics } from './fixtures'

vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({
    locale: { value: 'en' },
    t: (key: string, params?: Record<string, unknown>) => {
      const labels: Record<string, string> = {
        averageTps: 'Average TPS',
        cacheRate: 'Cache rate', availability: 'Availability', ttft: 'First token',
        recentBuckets: 'Recent {count} intervals', refreshIn: 'Refresh in {seconds}s',
        rateMultiplier: 'User rate {rate}×', rateHint: 'Base or user rate; excludes extra adjustments',
        providerCount: '{count} channels', groupFallback: 'Group {id}', platformFallback: 'Other',
        empty: 'No channel data', ttftUnavailable: 'No first-token samples',
        'status.healthy': 'Healthy', 'status.warning': 'Degraded', 'status.critical': 'Unhealthy',
        'status.unknown': 'Insufficient samples', 'status.noData': 'No data',
      }
      return (labels[key.replace('channelMonitorV2.cards.', '')] ?? key).replace(/\{(\w+)\}/g, (_, name) => String(params?.[name] ?? ''))
    },
  }),
}))

const cards = () => buildCards({ range: '90m', coverage, rows: [row()], dimensionGroups: [], groups: [group()], userRates: { 7: 0 }, ratesAvailable: true })
const mounted: Array<{ unmount(): void }> = []
afterEach(() => {
  mounted.splice(0).forEach(wrapper => wrapper.unmount())
  document.body.innerHTML = ''
  vi.restoreAllMocks()
})

describe('MonitorCard', () => {
  it.each([0.99, 0])('matches the last measured interval (%s) while preserving the previous tooltip and badge', async availability => {
    const latestHealth = availability === 0 ? 'critical' : 'healthy'
    const edges = ['01:10', '01:15', '01:20', '01:25', '01:30'].map(time => `2026-10-23T${time}:00Z`)
    const pricing = { groups: [], userRates: {}, ratesAvailable: false }
    const [regular] = buildCards({
      ...pricing, range: '90m', coverage, dimensionGroups: [],
      rows: [row({ buckets: [
        { bucket_start: edges[0], metrics: { ...metrics, error_rate: 0.67 }, health },
        { bucket_start: edges[1], metrics: { ...metrics, error_rate: 1 - availability }, health: { ...health, error_rate: latestHealth } },
      ] })],
    })
    const saved = { cache_rate: 0.8, ttft_p50_ms: 120 }
    const [published] = buildPublishedCards([{
      group_id: 7, name: 'Published', platform: 'openai', health: 'warning',
      metrics: { ...saved, availability },
      metric_health: { availability: latestHealth, ttft: 'healthy', cache: 'healthy' },
      buckets: [0.33, availability, null, null].map((value, i) => ({
        ...saved, start: edges[i], end: edges[i + 1], availability: value,
        health: value == null ? 'no-data' : 'warning',
      })),
    }], pricing)
    const expected = availability === 0 ? '0.00%' : '99.0%'
    const wrapper = mount(MonitorCard, { attachTo: document.body, props: { card: regular, countdownSeconds: 60 } })
    mounted.push(wrapper)
    for (const card of [regular, published]) {
      await wrapper.setProps({ card })
      const value = wrapper.get('[data-metric="availability"]')
      expect(value.get('dd').text()).toBe(expected)
      expect(value.attributes('data-health')).toBe(latestHealth)
      expect(wrapper.get('[data-testid="card-health"]').attributes('data-health')).toBe('warning')
      const bars = wrapper.findAll('.monitor-bar')
      await bars.at(-4)!.trigger('mouseenter')
      expect(document.querySelector('[role="tooltip"]')?.textContent).toContain('Availability: 33.0%')
      await bars.at(-3)!.trigger('mouseenter')
      expect(document.querySelector('[role="tooltip"]')?.textContent).toContain('Availability: ' + expected)
    }
  })

  it.each<{
    current: SummaryHealth; history: [SummaryHealth, SummaryHealth]; availability: number | null
  }>([
    { current: 'healthy', history: ['warning', 'no-data'], availability: 0.5 },
    { current: 'critical', history: ['warning', 'no-data'], availability: 0.5 },
    { current: 'healthy', history: ['critical', 'healthy'], availability: 0.5 },
    { current: 'no-data', history: ['no-data', 'no-data'], availability: null },
  ])('renders published current $current and fixed history $history independently', ({ current, history, availability }) => {
    const metrics = { cache_rate: 0.85, ttft_p50_ms: 250, availability }
    const edges = ['20:00', '20:05', '20:10'].map(time => `2026-12-03T${time}:00Z`)
    const [card] = buildPublishedCards([{
      group_id: 42, platform: 'openai', name: 'Example', health: current, metrics,
      metric_health: { availability: current, cache: 'healthy', ttft: 'healthy' },
      buckets: history.map((health, i) => ({ ...metrics, start: edges[i], end: edges[i + 1], health })),
    }], { groups: [], userRates: {}, ratesAvailable: false })
    const wrapper = mount(MonitorCard, { props: { card, countdownSeconds: 60 } })
    mounted.push(wrapper)
    expect(wrapper.get('[data-testid="card-health"]').attributes('data-health')).toBe(current)
    expect(wrapper.findAll('.monitor-bar').map(bar => bar.attributes('data-health'))).toEqual(history)
    expect(wrapper.get('[data-metric="availability"] dd').text()).toBe(availability == null ? '—' : '50.0%')
  })

  it('formats the window TPS independently of availability in both card modes', async () => {
    const pricing = { groups: [], userRates: {}, ratesAvailable: false }
    const [regular] = buildCards({ ...pricing, range: '90m', coverage, dimensionGroups: [],
      rows: [row({ metrics: { ...zeroMetrics, average_tps: 2 }, buckets: [] })],
    })
    const wrapper = mount(MonitorCard, { props: { card: regular, countdownSeconds: 60 } })
    mounted.push(wrapper)
    expect(wrapper.get('[data-metric="tps"] dd').text()).toBe('2.0 tok/s')
    expect(wrapper.get('[data-metric="availability"] dd').text()).toBe('—')
    for (const [average_tps, expected] of [[26, '26.0 tok/s'], [40, '40.0 tok/s'], [null, '—']] as const) {
      const [published] = buildPublishedCards([{ group_id: 7, platform: 'openai', name: 'Published', health: 'unknown',
        metric_health: { availability: 'unknown', cache: 'unknown', ttft: 'unknown' }, buckets: [],
        metrics: { cache_rate: null, availability: null, ttft_p50_ms: null, average_tps },
      }], pricing)
      await wrapper.setProps({ card: published })
      expect(wrapper.get('[data-metric="tps"] dd').text()).toBe(expected)
    }
  })

  it('uses the same TPS label for all values in both languages', () => {
    expect(zh.channelMonitorV2.cards.averageTps).toBe('平均TPS')
    expect(en.channelMonitorV2.cards.averageTps).toBe('Average TPS')
  })

  it.each([
    { average_tps: null, reference_tps: 25.3, expected: '25.3 tok/s' },
    { average_tps: null, reference_tps: 0, expected: '0.0 tok/s' },
    { average_tps: 40, reference_tps: null, expected: '40.0 tok/s' },
    { average_tps: 0, reference_tps: 25.3, expected: '0.0 tok/s' },
    { average_tps: null, reference_tps: undefined, expected: '—' },
  ])('renders one TPS value in both modes ($average_tps, $reference_tps)', async ({ average_tps, reference_tps, expected }) => {
    const pricing = { groups: [], userRates: {}, ratesAvailable: false }
    // A response from an older gateway can include the admin bounds. Never render them.
    const tps = { average_tps, reference_tps, tps_reference_range: { min: 10, max: 30 } }
    const [regular] = buildCards({ ...pricing, range: '90m', coverage, dimensionGroups: [],
      rows: [row({ metrics: { ...zeroMetrics, ...tps }, buckets: [] })],
    })
    const [published] = buildPublishedCards([{ group_id: 7, platform: 'openai', name: 'Published', health: 'no-data',
      metric_health: { availability: 'unknown', cache: 'unknown', ttft: 'unknown' }, buckets: [],
      metrics: { cache_rate: null, availability: null, ttft_p50_ms: null, ...tps },
    }], pricing)
    const wrapper = mount(MonitorCard, { props: { card: regular, countdownSeconds: 60 } })
    mounted.push(wrapper)
    for (const card of [regular, published]) {
      await wrapper.setProps({ card })
      const cell = wrapper.get('[data-metric="tps"]')
      expect(cell.get('dt').text()).toBe('Average TPS')
      expect(cell.get('dd').text()).toBe(expected)
      expect(cell.find('[title], [aria-label], [role="tooltip"], svg').exists()).toBe(false)
      await wrapper.setProps({ countdownSeconds: 42 })
      expect(cell.get('dd').text()).toBe(expected)
    }
  })

  it('renders independent nullable metrics and fixed-decimal cache rates on cards and buckets', async () => {
    const values = { cache_rate: 0.001, availability: null, ttft_p50_ms: 0 }
    const card = { ...cards()[0], metrics: values, health: 'no-data' as const,
      bars: [{ ...cards()[0].bars[0], health: 'critical' as const, metrics: { ...values, availability: 0, ttft_p50_ms: null } }] }
    const wrapper = mount(MonitorCard, { attachTo: document.body, props: { card, countdownSeconds: 60 } })
    mounted.push(wrapper)
    expect(wrapper.get('[data-metric="cache"] dd').text()).toBe('0.1%')
    expect(wrapper.get('[data-metric="availability"] dd').text()).toBe('—')
    expect(wrapper.get('[data-metric="ttft"] dd').text()).toBe('0ms')
    const bar = wrapper.get('.monitor-bar')
    expect(bar.attributes('data-health')).toBe('critical')
    await bar.trigger('mouseenter')
    const tooltip = document.querySelector('[role="tooltip"]')?.textContent
    expect(tooltip).toContain('Cache rate: 0.1%')
    expect(tooltip).toContain('Availability: 0.00%')
    expect(tooltip).toContain('No first-token samples')
  })
  it('shows localized names, zero user pricing and backend metric states using ratio formatting', () => {
    const wrapper = mount(MonitorCard, { props: { card: cards()[0], countdownSeconds: 57 } })
    mounted.push(wrapper)
    expect(wrapper.text()).toContain('本地化名称')
    expect(wrapper.text()).toContain('User rate 0×')
    expect(wrapper.get('[data-metric="cache"]').text()).toContain('80.0%')
    expect(wrapper.get('[data-metric="availability"]').text()).toContain('97.5%')
    expect(wrapper.get('[data-metric="availability"]').attributes('data-health')).toBe('critical')
    expect(wrapper.get('[data-metric="ttft"]').attributes('data-health')).toBe('healthy')
    expect(wrapper.get('[data-testid="card-health"]').text()).toBe('Degraded')
    expect(wrapper.text()).toContain('Recent 18 intervals')
    expect(wrapper.text()).toContain('Refresh in 57s')
  })

  it('hides missing multipliers and displays idle metrics as dashes', () => {
    const card = buildCards({ range: '90m', coverage, rows: [row({ metrics: zeroMetrics, buckets: [] })], dimensionGroups: [], groups: [], userRates: {}, ratesAvailable: false })[0]
    const wrapper = mount(MonitorCard, { props: { card, countdownSeconds: -4 } })
    mounted.push(wrapper)
    expect(wrapper.find('[data-testid="card-rate"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="card-health"]').text()).toBe('No data')
    expect(wrapper.get('[data-metric="cache"]').text()).toContain('—')
    expect(wrapper.get('[data-metric="ttft"]').text()).toContain('—')
    expect(wrapper.text()).toContain('Refresh in 0s')
  })

  it('preserves unknown traffic as insufficient samples', () => {
    const card = cards()[0]
    const wrapper = mount(MonitorCard, { props: { card: { ...card, health: 'unknown' }, countdownSeconds: 4 } })
    mounted.push(wrapper)
    expect(wrapper.get('[data-testid="card-health"]').text()).toBe('Insufficient samples')
  })
})

describe('MonitorCards', () => {
  async function checkHoveredCacheRates(items: ReturnType<typeof buildCards>, previous: number, latest: number, expected: string) {
    const wrapper = mount(MonitorCards, {
      attachTo: document.body,
      props: { sections: groupByProvider(items), countdownSeconds: 30 },
    })
    mounted.push(wrapper)
    const header = wrapper.get('[data-metric="cache"] dd')
    const bars = wrapper.findAll('.monitor-bar')
    async function hoveredRate(index: number) {
      const bar = bars[index]
      await bar.trigger('mouseenter')
      const tooltip = document.getElementById(bar.attributes('aria-describedby') ?? '')
      expect(tooltip?.getAttribute('role')).toBe('tooltip')
      return Array.from(tooltip!.querySelectorAll('p')).find(line => line.textContent?.startsWith('Cache rate: '))?.textContent
    }
    expect(header.text()).toBe(expected)
    expect(await hoveredRate(previous)).toBe('Cache rate: 25.0%')
    expect(await hoveredRate(latest)).toBe('Cache rate: ' + header.text())
  }

  it.each([
    { case: 'measured cache hit', latest: { cache_rate_available: true, cache_rate: 0.9 }, expected: '90.0%' },
    { case: '502 without input tokens', latest: { cache_rate_available: false, error_rate: 1 }, expected: '—' },
    { case: 'ignored error without input tokens', latest: { cache_rate_available: false, error_rate: 0 }, expected: '—' },
    { case: 'failed request with measured input and no hits', latest: { cache_rate_available: true, error_rate: 1 }, expected: '0.0%' },
    { case: 'older server with a redacted zero', latest: {}, expected: '—' },
    { case: 'older server with a scored zero hit rate', latest: {}, score: 0, expected: '0.0%' },
    { case: 'explicitly unavailable rate with a score', latest: { cache_rate_available: false }, score: 0, expected: '—' },
    { case: 'older server with a visible input count', latest: { cache_rate_denominator: 100 }, expected: '0.0%' },
    { case: 'older server with a positive cache rate', latest: { cache_rate: 0.9 }, expected: '90.0%' },
  ])('shows $expected on the card and on hover for a $case', async ({ latest, score, expected }) => {
    const items = buildCards({
      range: '90m', coverage, dimensionGroups: [], groups: [], userRates: {}, ratesAvailable: false,
      rows: [row({ buckets: [
        { bucket_start: '2026-10-23T01:20:00Z', health: { ...health, cache_score: score }, metrics: { ...zeroMetrics, ...latest } },
        { bucket_start: '2026-10-23T01:15:00Z', health, metrics: { ...metrics, cache_rate: 0.25 } },
      ] })],
    })
    // Slots 15 and 16 have actual requests, slot 17 is empty.
    await checkHoveredCacheRates(items, 15, 16, expected)
  })

  it('displays the saved low-traffic fallback from the published summary consistently on hover', async () => {
    const saved = { cache_rate: 0.853, availability: null, ttft_p50_ms: 250 }
    const edges = ['20:00', '20:05', '20:10', '20:15'].map(time => '2026-12-03T' + time + ':00Z')
    const items = buildPublishedCards([{
      group_id: 7, platform: 'openai', name: 'Quiet group', health: 'healthy', metrics: { ...saved, availability: 1 },
      metric_health: { availability: 'healthy', cache: 'healthy', ttft: 'healthy' },
      buckets: [
        { ...saved, cache_rate: 0.25, start: edges[0], end: edges[1], health: 'no-data' },
        { ...saved, availability: 1, start: edges[1], end: edges[2], health: 'healthy' },
        { ...saved, cache_rate: 0.713, start: edges[2], end: edges[3], health: 'no-data' },
      ],
    }], { groups: [], userRates: {}, ratesAvailable: false })
    await checkHoveredCacheRates(items, 0, 1, '85.3%')
  })

  it('renders a provider heading and channel count for each section', () => {
    const wrapper = mount(MonitorCards, { props: { sections: groupByProvider(cards()), countdownSeconds: 8 } })
    mounted.push(wrapper)
    expect(wrapper.get('h2').text()).toContain('OpenAI')
    expect(wrapper.get('[data-testid="provider-count"]').attributes('aria-label')).toBe('1 channels')
    expect(wrapper.findAllComponents(MonitorCard)).toHaveLength(1)
  })

  it('renders a localized empty state', () => {
    const wrapper = mount(MonitorCards, { props: { sections: [], countdownSeconds: 8 } })
    mounted.push(wrapper)
    expect(wrapper.text()).toBe('No channel data')
  })
})

describe('MonitorBars', () => {
  it('teleports hover details to body with interval times, raw metrics and no absolute request counts', async () => {
    const wrapper = mount(MonitorBars, { attachTo: document.body, props: { bars: cards()[0].bars } })
    mounted.push(wrapper)
    const bars = wrapper.findAll('button')
    expect(bars).toHaveLength(18)
    await bars[17].trigger('mouseenter')
    await nextTick()
    const tooltip = document.body.querySelector('[role="tooltip"]') as HTMLElement
    expect(tooltip).not.toBeNull()
    expect(wrapper.element.contains(tooltip)).toBe(false)
    expect(tooltip.textContent).toContain('Degraded')
    expect(tooltip.textContent).toContain('97.5%')
    expect(tooltip.textContent).toContain('120ms')
    expect(tooltip.textContent).toContain('10/23')
    expect(tooltip.textContent).not.toContain('requests')
    expect(bars[17].attributes('aria-describedby')).toBe(tooltip.id)
    await bars[17].trigger('mouseleave')
    expect(document.body.querySelector('[role="tooltip"]')).toBeNull()
  })

  it('supports keyboard focus, arrow navigation and Escape dismissal', async () => {
    const wrapper = mount(MonitorBars, { attachTo: document.body, props: { bars: cards()[0].bars } })
    mounted.push(wrapper)
    const bars = wrapper.findAll('button')
    expect(bars[0].attributes('tabindex')).toBe('0')
    expect(bars[1].attributes('tabindex')).toBe('-1')
    ;(bars[0].element as HTMLElement).focus()
    await nextTick()
    expect(document.body.querySelector('[role="tooltip"]')?.textContent).toContain('No data')
    await bars[0].trigger('keydown', { key: 'ArrowRight' })
    expect(document.activeElement).toBe(bars[1].element)
    await bars[1].trigger('keydown', { key: 'End' })
    expect(document.activeElement).toBe(bars[17].element)
    await bars[17].trigger('keydown', { key: 'Escape' })
    expect(document.body.querySelector('[role="tooltip"]')).toBeNull()
  })

  it('clamps a tooltip to the viewport and positions it below a trigger near the top edge', async () => {
    const original = HTMLElement.prototype.getBoundingClientRect
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      if (this.getAttribute('role') === 'tooltip') return { x: 0, y: 0, width: 280, height: 160, top: 0, right: 280, bottom: 160, left: 0, toJSON: () => ({}) }
      if (this.tagName === 'BUTTON') return { x: 2, y: 2, width: 8, height: 20, top: 2, right: 10, bottom: 22, left: 2, toJSON: () => ({}) }
      return original.call(this)
    })
    const wrapper = mount(MonitorBars, { attachTo: document.body, props: { bars: cards()[0].bars } })
    mounted.push(wrapper)
    await wrapper.findAll('button')[17].trigger('mouseenter')
    await nextTick()
    const tooltip = document.body.querySelector('[role="tooltip"]') as HTMLElement
    expect(parseFloat(tooltip.style.left)).toBeGreaterThanOrEqual(8)
    expect(parseFloat(tooltip.style.left) + 280).toBeLessThanOrEqual(window.innerWidth - 8)
    expect(parseFloat(tooltip.style.top)).toBe(30)
  })

  it('shows zero-ratio real unknown buckets as samples pending and dismisses stale tooltips when data changes', async () => {
    const card = buildCards({ range: '90m', coverage, rows: [row({ buckets: [{ bucket_start: '2026-10-23T01:25:00Z', metrics: zeroMetrics, health: { ...health, overall: 'unknown' } }] })], dimensionGroups: [], groups: [], userRates: {}, ratesAvailable: false })[0]
    const wrapper = mount(MonitorBars, { attachTo: document.body, props: { bars: card.bars } })
    mounted.push(wrapper)
    await wrapper.findAll('button')[17].trigger('mouseenter')
    expect(document.body.querySelector('[role="tooltip"]')?.textContent).toContain('Insufficient samples')
    await wrapper.setProps({ bars: [] })
    expect(document.body.querySelector('[role="tooltip"]')).toBeNull()
  })
})
