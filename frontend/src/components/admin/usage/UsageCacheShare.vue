<template>
  <span
    data-testid="usage-cache-share"
    class="inline-flex shrink-0 items-center whitespace-nowrap rounded px-1.5 py-0.5 text-[11px] font-medium leading-tight tabular-nums"
    :class="share?.hasCache
      ? 'bg-violet-100 text-violet-800 dark:bg-violet-500/20 dark:text-violet-200'
      : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'"
  >{{ share == null ? '—' : t('usage.cacheShare', { percent: share.percent }) }}</span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UsageLog, UsageStatsResponse } from '@/types'

const props = defineProps<{
  stats?: Pick<UsageStatsResponse, 'total_cache_tokens' | 'total_tokens'> | null
  row?: Pick<UsageLog, 'input_tokens' | 'output_tokens' | 'cache_read_tokens' | 'cache_creation_tokens'>
}>()
const { t } = useI18n()

const validCount = (value: number) => Number.isSafeInteger(value) && value >= 0

const share = computed(() => {
  let cached: number
  let total: number
  if (props.stats) {
    cached = props.stats.total_cache_tokens
    total = props.stats.total_tokens
  } else if (props.row) {
    const { input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens } = props.row
    if (![input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens].every(validCount)) return null
    cached = cache_read_tokens + cache_creation_tokens
    total = input_tokens + output_tokens + cached
  } else {
    return null
  }
  if (!validCount(cached) || !validCount(total) || total === 0) return null
  // Round the exact token ratio to hundredths of a percent before formatting.
  const denominator = BigInt(total)
  const hundredths = (BigInt(cached) * 10000n + denominator / 2n) / denominator
  return { percent: (Number(hundredths) / 100).toFixed(2), hasCache: cached > 0 }
})
</script>
