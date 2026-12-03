<template>
  <AppLayout>
    <div class="space-y-6 pb-12">
      <section
        class="card sticky top-0 z-20 !rounded-3xl !border-0 p-0 shadow-sm ring-1 ring-gray-900/5 backdrop-blur-sm dark:!bg-dark-800 dark:ring-dark-700 supports-[backdrop-filter]:bg-white/95 dark:supports-[backdrop-filter]:bg-dark-800/95"
      >
        <header class="page-header mb-0 flex flex-wrap items-start justify-between gap-4 border-b border-gray-100 px-5 py-4 dark:border-dark-700 sm:px-6">
          <div class="min-w-0">
            <h1 class="page-title flex items-center gap-2 text-xl font-black text-gray-900 dark:text-white">
              <span class="inline-flex h-8 w-8 items-center justify-center rounded-xl bg-blue-50 text-blue-500 dark:bg-blue-900/30 dark:text-blue-400">
                <Icon name="chart" size="sm" />
              </span>
              {{ t('channelMonitorV2.title') }}
            </h1>
            <div class="page-description mt-1.5 flex flex-wrap items-center gap-2 text-xs text-gray-500 dark:text-gray-400">
              <span class="relative flex h-2 w-2 shrink-0">
                <span
                  class="relative inline-flex h-2 w-2 rounded-full"
                  :class="loading || refreshing ? 'bg-gray-400' : 'bg-green-500'"
                ></span>
              </span>
              <span v-if="refreshing" class="inline-flex items-center gap-1 text-primary-600 dark:text-primary-300">
                <LoadingSpinner size="sm" />
                {{ t('channelMonitorV2.updating') }}
              </span>
              <span v-else-if="updatedAt">
                {{ t('channelMonitorV2.updatedTo', { time: formatTime(updatedAt) }) }}
              </span>
              <span v-else class="text-gray-400">{{ t('common.loading') }}</span>
              <span
                v-if="snapshot && !snapshot.coverage.coverage_complete && !bootstrapActive"
                class="badge badge-warning"
              >
                {{ t('channelMonitorV2.partialCoverage') }}
              </span>
              <span
                v-if="bootstrapActive"
                class="badge badge-primary inline-flex items-center gap-1"
              >
                <LoadingSpinner size="sm" />
                {{ t('channelMonitorV2.bootstrap.progress', { percent: bootstrapPercent }) }}
              </span>
            </div>
          </div>
          <div class="flex flex-wrap items-center gap-3">
            <span class="badge badge-primary" data-testid="monitor-view-cards">
              {{ t('channelMonitorV2.cards.cardsView') }}
            </span>
            <button
              class="btn btn-secondary btn-icon flex h-8 w-8 items-center justify-center rounded-lg bg-gray-100 text-gray-500 hover:bg-gray-200 dark:bg-dark-700 dark:text-gray-400 dark:hover:bg-dark-600"
              type="button"
              :title="t('common.refresh')"
              :disabled="loading"
              @click="reload(false, true)"
            >
              <Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />
            </button>
          </div>
        </header>

        <!-- First-upgrade silent backfill: show until 30d product window is covered -->
        <div
          v-if="bootstrapActive"
          class="border-b border-blue-100 bg-blue-50/90 px-5 py-3 dark:border-blue-900/40 dark:bg-blue-950/40 sm:px-6"
          role="status"
          aria-live="polite"
        >
          <div class="flex flex-wrap items-start justify-between gap-3">
            <div class="min-w-0 flex-1">
              <p class="text-sm font-semibold text-blue-900 dark:text-blue-100">
                {{ t('channelMonitorV2.bootstrap.title') }}
              </p>
              <p class="mt-0.5 text-xs text-blue-800/80 dark:text-blue-200/80">
                {{ t('channelMonitorV2.bootstrap.description') }}
              </p>
            </div>
            <span class="shrink-0 text-xs font-medium tabular-nums text-blue-700 dark:text-blue-300">
              {{ t('channelMonitorV2.bootstrap.progress', { percent: bootstrapPercent }) }}
            </span>
          </div>
          <div
            class="mt-2.5 h-1.5 overflow-hidden rounded-full bg-blue-200/80 dark:bg-blue-900/60"
            role="progressbar"
            :aria-valuenow="bootstrapPercent"
            aria-valuemin="0"
            aria-valuemax="100"
            :aria-label="t('channelMonitorV2.bootstrap.working')"
          >
            <div
              class="h-full rounded-full bg-blue-500 transition-[width] duration-500 ease-out dark:bg-blue-400"
              :style="{ width: `${bootstrapPercent}%` }"
            />
          </div>
        </div>

        <div class="monitor-toolbar flex flex-nowrap items-center gap-1.5 overflow-x-auto px-4 py-3 sm:gap-2 sm:px-5">
          <div
            class="tabs inline-flex shrink-0"
            role="group"
            :aria-label="t('channelMonitorV2.timeRange')"
          >
            <button
              v-for="option in ranges"
              :key="option.value"
              type="button"
              class="tab !px-2 !py-1 text-xs sm:!px-2.5"
              :class="range === option.value ? 'tab-active' : ''"
              :aria-pressed="range === option.value"
              @click="setRange(option.value)"
            >
              {{ option.label }}
            </button>
          </div>

          <span class="mx-0.5 hidden h-5 w-px shrink-0 bg-gray-200 dark:bg-dark-700 sm:block" aria-hidden="true"></span>

          <span class="min-w-0 whitespace-normal text-xs text-gray-500 dark:text-gray-400">
            {{ t(publishedSummary ? 'channelMonitorV2.cards.publishedHealthHint' : 'channelMonitorV2.cards.healthHint') }}
          </span>
        </div>
      </section>

      <div data-testid="monitor-cards-view" class="space-y-4">
        <p v-if="ratesFailed" data-testid="monitor-rates-error" role="status" class="text-sm text-amber-600 dark:text-amber-400">
          {{ t('channelMonitorV2.cards.ratesFailed') }}
        </p>
        <div v-if="(loading || refreshing) && cardRange !== range" class="grid grid-cols-1 gap-5 md:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4" aria-busy="true">
          <div v-for="i in 4" :key="i" class="h-64 animate-pulse rounded-2xl bg-gray-100 dark:bg-dark-800" />
        </div>
        <MonitorCards v-else :sections="cardSections" :countdown-seconds="countdown" />
      </div>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import { useAuthStore } from '@/stores/auth'
import { getAuthSessionID } from '@/api/authSession'
import { userGroupsAPI } from '@/api/groups'
import type { Group } from '@/types'
import MonitorCards from '@/features/channel-monitor-v2/cards/MonitorCards.vue'
import { buildCards, buildPublishedCards, groupByProvider } from '@/features/channel-monitor-v2/cards/monitorCards'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import * as api from '@/api/channelMonitorV2'
import type {
  MonitorDimensions,
  MonitorFilter,
  MonitorGroupSummaries,
  MonitorMatrixResponse,
  MonitorRange,
  MonitorSnapshot,
} from '@/api/channelMonitorV2'

const route = useRoute()
const router = useRouter()
const authStore = useAuthStore()
const appStore = useAppStore()
const { t, locale } = useI18n()
const isAdmin = computed(() => authStore.isAdmin)

const ranges = computed(() => [
  { value: '90m' as MonitorRange, label: t('channelMonitorV2.ranges.90m') },
  { value: '24h' as MonitorRange, label: t('channelMonitorV2.ranges.24h') },
  { value: '7d' as MonitorRange, label: t('channelMonitorV2.ranges.7d') },
  { value: '30d' as MonitorRange, label: t('channelMonitorV2.ranges.30d') },
])
const range = ref<MonitorRange>(parseRange(route.query.range))
const groups = ref<Group[]>([])
const publishedSummary = ref<MonitorGroupSummaries | null>(null)
const cardRange = ref<MonitorRange | null>(null)
const userRates = ref<Record<number, number>>({})
const ratesAvailable = ref(false)
const ratesFailed = ref(false)
const countdown = ref(0)
const dimensions = ref<MonitorDimensions>({ platforms: [], groups: [], models: [] })
const snapshot = ref<MonitorSnapshot | null>(null)
const matrix = ref<MonitorMatrixResponse | null>(null)
const loading = ref(false)
const refreshing = ref(false)
let controller: AbortController | null = null
let sequence = 0
let autoRefreshTimer: number | null = null
let disposed = false
let sessionBlocked = false
let lastSessionID = getAuthSessionID()
const updatedAt = computed(() => publishedSummary.value?.mode === 'published' ? publishedSummary.value.computed_at : snapshot.value?.coverage.data_through)
const cardSections = computed(() => groupByProvider(publishedSummary.value?.mode === 'published'
  ? buildPublishedCards(publishedSummary.value.items, { groups: groups.value, userRates: userRates.value, ratesAvailable: ratesAvailable.value })
  : buildCards({
      range: cardRange.value ?? range.value,
      coverage: matrix.value?.coverage,
      rows: matrix.value?.items ?? [],
      dimensionGroups: dimensions.value.groups,
      groups: groups.value,
      userRates: userRates.value,
      ratesAvailable: ratesAvailable.value,
    })))

function storedIdentity(): { id?: number; role?: string } {
  try {
    const user = JSON.parse(localStorage.getItem('auth_user') || 'null')
    return { id: user?.id, role: user?.role }
  } catch { return {} }
}
function identityAligned() {
  const stored = storedIdentity()
  return getAuthSessionID() === lastSessionID && authStore.sessionRevision === lastSessionID &&
    stored.id === authStore.user?.id && stored.role === authStore.user?.role
}
function allowRequest() {
  if (disposed || sessionBlocked || !authStore.isAuthenticated) return false
  if (identityAligned()) return true
  sessionBlocked = true
  clearSessionData()
  return false
}
function captureRequest(id: number) {
  return { id, stored: storedIdentity(), session: getAuthSessionID(), revision: authStore.sessionRevision,
    userId: authStore.user?.id, admin: isAdmin.value }
}
type RequestOwner = ReturnType<typeof captureRequest>
function isCurrent(owner: RequestOwner) {
  const stored = storedIdentity()
  return identityAligned() && owner.stored.id === stored.id && owner.stored.role === stored.role && !disposed && !sessionBlocked && authStore.isAuthenticated && owner.id === sequence &&
    owner.session === getAuthSessionID() && owner.revision === authStore.sessionRevision &&
    owner.userId === authStore.user?.id && owner.admin === isAdmin.value
}
function isCanceled(error: unknown) {
  const e = error as { name?: string; code?: string }
  return e?.name === 'AbortError' || e?.name === 'CanceledError' || e?.code === 'ERR_CANCELED' || e?.code === 'AUTH_SESSION_CHANGED'
}
function clearSessionData() {
  sequence++
  controller?.abort()
  snapshot.value = null
  publishedSummary.value = null
  cardRange.value = null
  matrix.value = null
  dimensions.value = { platforms: [], groups: [], models: [] }
  groups.value = []
  userRates.value = {}
  ratesAvailable.value = false
  ratesFailed.value = false
  loading.value = false
  refreshing.value = false
  countdown.value = 0
}
function onAuthStorage(event: StorageEvent) {
  if (event.key && !['auth_session_id', 'auth_user'].includes(event.key)) return
  const stored = storedIdentity()
  if (getAuthSessionID() !== lastSessionID || stored.id !== authStore.user?.id || stored.role !== authStore.user?.role) {
    sessionBlocked = true
    clearSessionData()
  }
}

/** First-upgrade backfill toward 90m/24h/7d/30d; banner hides when backend omits bootstrap. */
const bootstrapActive = computed(() => Boolean(snapshot.value?.coverage?.bootstrap?.active))
const bootstrapPercent = computed(() => {
  const raw = snapshot.value?.coverage?.bootstrap?.progress_percent
  if (typeof raw !== 'number' || Number.isNaN(raw)) return 0
  return Math.min(100, Math.max(0, Math.round(raw)))
})

function parseRange(value: unknown): MonitorRange {
  return value === '24h' || value === '7d' || value === '30d' ? value : '90m'
}
function syncQuery() {
  const query = { ...route.query }
  for (const key of ['platform', 'group', 'model', 'group_by', 'health_mode', 'trend_view', 'tab']) {
    delete query[key]
  }
  void router.replace({ query: { ...query, view: 'cards', range: range.value } })
}
function setRange(value: MonitorRange) {
  if (value === range.value) return
  range.value = value
  syncQuery()
  void reload()
}
async function loadRates(signal: AbortSignal) {
  try {
    const [nextGroups, nextRates] = await Promise.all([
      userGroupsAPI.getAvailable(signal), userGroupsAPI.getUserGroupRates(signal),
    ])
    return { groups: nextGroups, userRates: nextRates, available: true, failed: false }
  } catch (error) {
    if (signal.aborted || isCanceled(error)) throw error
    return { groups: [], userRates: {}, available: false, failed: true }
  }
}
async function reload(silent = true, withRates = false) {
  if (!allowRequest()) return
  controller?.abort()
  const request = new AbortController()
  controller = request
  const owner = captureRequest(++sequence)
  const current: MonitorFilter = { range: range.value, platforms: [], groupIds: [], models: [] }
  const loadData = async () => {
    const summary = await api.getGroupSummaries(current.range, request.signal)
    if (!isCurrent(owner) || request.signal.aborted) return null
    if (summary.mode === 'published') {
      return { summary }
    }
    if (publishedSummary.value) {
      // Clear the public cards as soon as the server retires the published view.
      publishedSummary.value = null
      cardRange.value = null
    }
    const [nextSnapshot, nextMatrix, nextDimensions] = await Promise.all([
      api.getSnapshot(current, owner.admin, request.signal),
      api.getMatrix(current, 'platform_group', owner.admin, request.signal),
      api.getDimensions(current, owner.admin, request.signal),
    ])
    return { nextSnapshot, nextMatrix, nextDimensions }
  }
  refreshing.value = true
  if (!silent) loading.value = true
  try {
    const [data, nextRates] = await Promise.all([
      loadData(),
      withRates || !ratesAvailable.value ? loadRates(request.signal) : null,
    ])
    if (!data || !isCurrent(owner) || request.signal.aborted) return
    if (nextRates) {
      groups.value = nextRates.groups
      userRates.value = nextRates.userRates
      ratesAvailable.value = nextRates.available
      ratesFailed.value = nextRates.failed
    }
    publishedSummary.value = data.summary ?? null
    snapshot.value = data.nextSnapshot ?? null
    matrix.value = data.nextMatrix ?? null
    dimensions.value = data.nextDimensions ?? { platforms: [], groups: [], models: [] }
    cardRange.value = current.range
  } catch (error) {
    if (isCurrent(owner) && !request.signal.aborted) {
      if (!isCanceled(error)) appStore.showError(extractApiErrorMessage(error, t('channelMonitorV2.loadFailed')))
      const reason = (error as { reason?: string })?.reason
      if (reason === 'CHANNEL_MONITOR_DISABLED' || reason === 'CHANNEL_MONITOR_MODE_MISMATCH') {
        snapshot.value = null
        matrix.value = null
        dimensions.value = { platforms: [], groups: [], models: [] }
        publishedSummary.value = null
        cardRange.value = null
      }
      if (cardRange.value && cardRange.value !== current.range) {
        range.value = cardRange.value
        syncQuery()
      }
    }
    // A failed monitoring request must not wait for unrelated requests to finish.
    request.abort()
  } finally {
    if (isCurrent(owner)) {
      loading.value = false
      refreshing.value = false
      scheduleAutoRefresh()
    }
  }
}

function scheduleAutoRefresh() {
  const refreshInterval = publishedSummary.value?.mode === 'published' ? publishedSummary.value.refresh_interval_seconds : snapshot.value?.config?.refresh_interval_seconds || 300
  countdown.value = Math.max(bootstrapActive.value ? 10 : 60, bootstrapActive.value ? 10 : refreshInterval)
  if (autoRefreshTimer) return
  autoRefreshTimer = window.setInterval(() => {
    if (disposed || sessionBlocked || !authStore.isAuthenticated || document.hidden || loading.value || refreshing.value) return
    if (!allowRequest()) return
    if (countdown.value <= 1) void reload(true)
    else countdown.value--
  }, 1000)
}
function formatTime(value: string) {
  return new Intl.DateTimeFormat(locale.value || undefined, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(new Date(value))
}

watch(locale, () => { void reload(true, true) })
watch([() => authStore.sessionRevision, () => authStore.user?.id, () => authStore.user?.role, () => authStore.isAdmin, () => authStore.isAuthenticated], () => {
  clearSessionData()
  sessionBlocked = true
  const revision = sequence
  // Auth store persists auth_user after its synchronous reactive update.
  void nextTick().then(() => {
    if (disposed || revision !== sequence) return
    lastSessionID = getAuthSessionID()
    sessionBlocked = false
    if (authStore.isAuthenticated) void reload(false, true)
  })
}, { flush: 'sync' })
watch(() => [route.query.range, route.query.view] as const, ([value, view]) => {
  const nextRange = parseRange(value)
  if (nextRange !== range.value) {
    range.value = nextRange
    void reload()
  }
  if (view === 'detail') syncQuery()
}, { immediate: true })
onMounted(() => {
  window.addEventListener('storage', onAuthStorage)
  void reload(false, true)
})
onBeforeUnmount(() => {
  disposed = true
  clearSessionData()
  window.removeEventListener('storage', onAuthStorage)
  if (autoRefreshTimer) window.clearInterval(autoRefreshTimer)
})
</script>
