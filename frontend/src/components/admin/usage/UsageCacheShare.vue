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
import { rowCacheRate, summaryCacheRate, type CacheRateRow, type CacheRateStats } from '@/utils/usageCacheRate'

const props = defineProps<{
  stats?: CacheRateStats | null
  row?: CacheRateRow
}>()
const { t } = useI18n()
const share = computed(() => {
  if (props.stats) return summaryCacheRate(props.stats)
  if (props.row) return rowCacheRate(props.row)
  return null
})
</script>
