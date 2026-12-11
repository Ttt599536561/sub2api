import type { UsageLog, UsageStatsResponse } from '@/types'

export type CacheRateRow = Partial<Pick<UsageLog,
  'input_tokens' | 'cache_read_tokens' | 'cache_creation_tokens' |
  'cache_creation_5m_tokens' | 'cache_creation_1h_tokens'
>>

export type CacheRateStats = Partial<Pick<UsageStatsResponse,
  'total_input_tokens' | 'total_cache_read_tokens' | 'total_cache_creation_tokens' | 'total_cache_rate_input_tokens'
>>

const validCount = (value: unknown): value is number =>
  typeof value === 'number' && Number.isSafeInteger(value) && value >= 0

// Mirrors usageLogCacheCreationTokensSQL. The 30m and 12h counters are
// breakdowns of a recorded total, never additional writes.
export function cacheCreationForRate(row: CacheRateRow): number | null {
  const { cache_creation_tokens: total, cache_creation_5m_tokens: short, cache_creation_1h_tokens: long } = row
  if (total != null && !validCount(total)) return null
  if (total) return total
  if (short == null && long == null) return total ?? null
  if (!Number.isSafeInteger(short ?? 0) || !Number.isSafeInteger(long ?? 0)) return null
  const sum = Math.max(0, short ?? 0) + Math.max(0, long ?? 0)
  return validCount(sum) ? sum : null
}

function inputTokens(ordinary: unknown, created: unknown, read: unknown) {
  if (!validCount(ordinary) || !validCount(created) || !validCount(read)) return null
  return ordinary + created + read
}

function formatCacheRate(read: unknown, total: unknown) {
  if (!validCount(read) || !validCount(total) || total === 0 || read > total) return null
  // Round the exact token ratio to hundredths of a percent before formatting.
  const denominator = BigInt(total)
  const hundredths = (BigInt(read) * 10000n + denominator / 2n) / denominator
  return { percent: (Number(hundredths) / 100).toFixed(2), hasCache: read > 0 }
}

export function rowCacheRate(row: CacheRateRow) {
  const read = row.cache_read_tokens
  return formatCacheRate(read, inputTokens(row.input_tokens, cacheCreationForRate(row), read))
}

export function summaryCacheRate(stats: CacheRateStats) {
  const read = stats.total_cache_read_tokens
  // Older servers only expose unsupplemented totals. Never use output tokens
  // or the sum of reads and writes as a proxy for reads.
  const total = stats.total_cache_rate_input_tokens === undefined
    ? inputTokens(stats.total_input_tokens, stats.total_cache_creation_tokens, read)
    : stats.total_cache_rate_input_tokens
  return formatCacheRate(read, total)
}
