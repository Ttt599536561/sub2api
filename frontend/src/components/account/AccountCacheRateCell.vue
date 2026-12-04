<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { AccountCacheRate } from '@/api/admin/accounts'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import { formatMonitorCacheRate } from '@/features/channel-monitor-v2/monitorFormat'

defineProps<{ stats?: AccountCacheRate; status: 'loading' | 'ready' | 'error' }>()
const { t, locale } = useI18n()
</script>

<template>
  <span v-if="status === 'loading'" class="text-xs text-gray-500">{{ t('common.loading') }}</span>
  <span v-else-if="status === 'error'" class="text-xs text-red-600 dark:text-red-400">{{ t('admin.accounts.cacheRate24h.loadFailed') }}</span>
  <span v-else-if="!stats" class="text-xs text-gray-500">{{ t('admin.accounts.cacheRate24h.unavailable') }}</span>
  <HelpTooltip
    v-else
    class="-ml-1"
    width-class="w-max max-w-[calc(100vw-2rem)]"
    :content="t('admin.accounts.cacheRate24h.sampleCount', { count: stats.sample_count })"
  >
    <template #trigger="{ tooltipId }">
      <span tabindex="0" :aria-describedby="tooltipId" class="cursor-help rounded-sm border-b border-dotted border-gray-300 tabular-nums dark:border-dark-600">
        {{ stats.cache_rate == null ? '—' : formatMonitorCacheRate(stats.cache_rate, locale) }}
      </span>
    </template>
  </HelpTooltip>
</template>
