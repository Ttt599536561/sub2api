<template>
  <section class="mx-auto w-full max-w-6xl space-y-5 px-1 py-2 sm:px-2">
    <header
      class="page-header mb-0 flex flex-wrap items-center justify-between gap-3 rounded-3xl bg-white p-5 shadow-sm ring-1 ring-gray-900/5 dark:bg-dark-800 dark:ring-dark-700 sm:p-6"
    >
      <div class="min-w-0">
        <h2 class="page-title flex items-center gap-2 text-xl font-black text-gray-900 dark:text-white">
          <span class="inline-flex h-8 w-8 items-center justify-center rounded-xl bg-blue-50 text-blue-500 dark:bg-blue-900/30 dark:text-blue-400">
            <Icon name="chart" size="sm" />
          </span>
          {{ t('channelMonitorV2.settings.title') }}
        </h2>
        <p class="page-description mt-1.5 text-xs text-gray-500 dark:text-gray-400">
          {{ t('channelMonitorV2.settings.description') }}
        </p>
      </div>
      <button
        type="button"
        class="btn btn-primary"
        :disabled="saving || !dirty || !lowTrafficValid || referenceRangesToSave === null"
        @click="save"
      >
        <Icon name="check" size="sm" />
        {{ t('channelMonitorV2.settings.save') }}
      </button>
    </header>

    <div
      v-if="!systemModeV2"
      class="rounded-2xl border border-amber-200 bg-amber-50/90 px-4 py-3 text-sm text-amber-900 dark:border-amber-800/50 dark:bg-amber-900/20 dark:text-amber-100"
      role="status"
    >
      {{
        t('channelMonitorV2.settings.modeBanner', {
          mode: systemModeLabel,
          modeV2: t('channelMonitorV2.settings.modeV2'),
        })
      }}
      <router-link class="ml-1 font-medium underline" to="/admin/settings">{{ t('admin.settings.tabs.features') }}</router-link>
    </div>

    <div
      v-if="loading"
      class="card flex min-h-[200px] items-center justify-center !rounded-3xl !border-0 text-sm text-gray-400 shadow-sm ring-1 ring-gray-900/5 dark:ring-dark-700"
    >
      <span class="animate-pulse">{{ t('channelMonitorV2.settings.loading') }}</span>
    </div>

    <template v-else-if="draft">
      <div class="card divide-y divide-gray-100 !rounded-3xl !border-0 shadow-sm ring-1 ring-gray-900/5 dark:divide-dark-700 dark:!bg-dark-800 dark:ring-dark-700">
        <div class="flex flex-wrap items-center justify-between gap-4 px-5 py-4">
          <div>
            <strong class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.enableTitle') }}</strong>
            <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
              {{ t('channelMonitorV2.settings.enableHint') }}
            </p>
          </div>
          <Toggle v-model="draft.enabled" />
        </div>
        <div class="flex flex-wrap items-center justify-between gap-4 px-5 py-4">
          <div>
            <strong class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.refreshTitle') }}</strong>
            <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">{{ t('channelMonitorV2.settings.refreshHint') }}</p>
          </div>
          <div class="tabs inline-flex w-auto" role="group" :aria-label="t('channelMonitorV2.settings.refreshAria')">
            <button
              type="button"
              class="tab"
              :class="draft.refresh_interval_seconds === 60 ? 'tab-active' : ''"
              @click="draft.refresh_interval_seconds = 60"
            >
              1 min
            </button>
            <button
              type="button"
              class="tab"
              :class="draft.refresh_interval_seconds === 300 ? 'tab-active' : ''"
              @click="draft.refresh_interval_seconds = 300"
            >
              5 min
            </button>
          </div>
        </div>
      </div>

      <div class="card overflow-hidden !rounded-3xl !border-0 shadow-sm ring-1 ring-gray-900/5 dark:!bg-dark-800 dark:ring-dark-700">
        <div class="card-header !py-3">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.platformsTitle') }}</h3>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ t('channelMonitorV2.settings.platformsHint') }}
          </p>
          <div v-if="availablePlatforms.length" class="mt-3 flex flex-wrap items-center gap-2">
            <Select
              v-model="selectedPlatform"
              class="min-w-48"
              :options="availablePlatforms"
              :aria-label="t('channelMonitorV2.settings.selectPlatform')"
              :placeholder="t('channelMonitorV2.settings.selectPlatform')"
              :disabled="saving"
            />
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              :disabled="saving || !selectedPlatform"
              @click="addPlatform"
            >
              {{ t('channelMonitorV2.settings.addPlatform') }}
            </button>
          </div>
        </div>
        <div class="divide-y divide-gray-100 dark:divide-dark-700">
          <div
            v-for="platform in draft.platforms"
            :key="platform.platform"
            class="grid grid-cols-1 items-center gap-3 px-5 py-3 sm:grid-cols-[auto_7rem_minmax(0,1fr)_auto]"
          >
            <Toggle v-model="platform.enabled" />
            <strong class="text-sm font-medium text-gray-900 dark:text-white">{{ platformLabel(platform.platform) }}</strong>
            <input
              class="input"
              :value="platform.models.join(', ')"
              type="text"
              :placeholder="t('channelMonitorV2.settings.modelsPlaceholder')"
              @change="setModels(platform, $event)"
            />
            <span
              class="badge justify-self-start sm:justify-self-end"
              :class="platform.models.length ? 'badge-gray' : 'badge badge-primary'"
            >
              {{ platform.models.length ? t('channelMonitorV2.settings.badgeOther') : t('channelMonitorV2.settings.badgeAllModels') }}
            </span>
          </div>
        </div>
      </div>

      <div class="card overflow-hidden !rounded-3xl !border-0 shadow-sm ring-1 ring-gray-900/5 dark:!bg-dark-800 dark:ring-dark-700">
        <div class="card-header flex flex-wrap items-center justify-between gap-2 !py-3">
          <div>
            <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.groupsTitle') }}</h3>
            <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
              {{
                draft.group_ids.length
                  ? t('channelMonitorV2.settings.groupsSelected', { count: draft.group_ids.length })
                  : t('channelMonitorV2.settings.groupsAll')
              }}
            </p>
          </div>
          <button
            v-if="draft.group_ids.length"
            type="button"
            class="btn btn-ghost btn-sm"
            @click="draft.group_ids = []"
          >
            {{ t('channelMonitorV2.settings.groupsAll') }}
          </button>
        </div>
        <div class="max-h-[min(40vh,280px)] overflow-y-auto px-3 py-2 sm:px-4">
          <div class="grid grid-cols-1 gap-1 sm:grid-cols-2">
            <label
              v-for="group in groups"
              :key="group.id"
              class="flex cursor-pointer items-center gap-3 rounded-xl px-3 py-2.5 text-sm transition hover:bg-gray-50 dark:hover:bg-dark-800/60"
            >
              <input
                type="checkbox"
                class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500/40"
                :checked="draft.group_ids.includes(group.id)"
                @change="toggleGroup(group.id)"
              />
              <span class="min-w-0 flex-1 truncate font-medium text-gray-800 dark:text-gray-100">{{ group.name }}</span>
              <small class="shrink-0 text-xs text-gray-400">{{ platformLabel(group.platform) }} · #{{ group.id }}</small>
            </label>
          </div>
          <p v-if="groups.length === 0" class="empty-state py-8 text-sm text-gray-400">{{ t('channelMonitorV2.settings.groupsEmpty') }}</p>
        </div>
      </div>

      <div v-if="referenceGroups.length" class="card overflow-hidden !rounded-3xl !border-0 shadow-sm ring-1 ring-gray-900/5 dark:!bg-dark-800 dark:ring-dark-700">
        <div class="card-header !py-3">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.tpsRanges') }}</h3>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">{{ t('channelMonitorV2.settings.tpsRangesHint') }}</p>
        </div>
        <div class="max-h-80 divide-y divide-gray-100 overflow-y-auto px-5 dark:divide-dark-700">
          <div v-for="group in referenceGroups" :key="group.id" class="grid gap-2 py-3 sm:grid-cols-[minmax(0,1fr)_9rem_9rem] sm:items-center" role="group" :aria-label="group.name">
            <span class="min-w-0 break-words text-sm font-medium">{{ group.name }} <small class="text-gray-500">#{{ group.id }}</small></span>
            <label v-for="bound in tpsBounds" :key="bound" class="min-w-0">
              <span class="input-label">{{ t(bound === 'min' ? 'channelMonitorV2.settings.tpsRangeMin' : 'channelMonitorV2.settings.tpsRangeMax') }}</span>
              <input
                class="input" type="text" inputmode="decimal" :name="`tps_${bound}_${group.id}`"
                :value="referenceText(group.id)[bound]" :disabled="saving"
                :aria-invalid="invalidReferenceRange(group.id)" :aria-describedby="invalidReferenceRange(group.id) ? `tps-error-${group.id}` : undefined"
                @input="editReferenceRange(group.id, bound, $event)"
              />
            </label>
            <p v-if="invalidReferenceRange(group.id)" :id="`tps-error-${group.id}`" class="text-xs text-red-600 sm:col-span-3">
              {{ t('channelMonitorV2.settings.tpsRangeInvalid') }}
            </p>
          </div>
        </div>
      </div>

      <div class="card overflow-hidden !rounded-3xl !border-0 shadow-sm ring-1 ring-gray-900/5 dark:!bg-dark-800 dark:ring-dark-700">
        <div class="card-header !py-3">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.lowTrafficTitle') }}</h3>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">{{ t('channelMonitorV2.settings.lowTrafficHint') }}</p>
        </div>
        <div class="space-y-4 px-5 py-4">
          <div class="flex flex-wrap items-center justify-between gap-4">
            <div>
              <strong class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.lowTrafficEnabled') }}</strong>
              <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">{{ t('channelMonitorV2.settings.lowTrafficEnabledHint') }}</p>
            </div>
            <Toggle
              :model-value="Boolean(draft.low_traffic_display?.enabled)"
              data-testid="low-traffic-toggle"
              :disabled="saving"
              @update:model-value="setLowTrafficEnabled"
            />
          </div>
          <template v-if="draft.low_traffic_display?.enabled">
            <label class="block max-w-sm">
              <span class="input-label">{{ t('channelMonitorV2.settings.minimumRealRequests') }}</span>
              <input
                name="minimum_real_requests"
                class="input"
                type="number"
                min="1"
                step="1"
                :value="draft.low_traffic_display.minimum_real_requests"
                :disabled="saving"
                @input="setMinimumRealRequests"
              />
            </label>
            <p class="rounded-xl bg-blue-50 px-3 py-2 text-xs text-blue-800 dark:bg-blue-900/20 dark:text-blue-200">
              {{ t('channelMonitorV2.settings.probeCadenceHint') }}
            </p>
            <div>
              <h4 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.publishedGroups') }}</h4>
              <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">{{ t('channelMonitorV2.settings.publishedGroupsHint') }}</p>
              <div class="mt-3 space-y-3">
                <div
                  v-for="group in publishableGroups"
                  :key="group.id"
                  class="rounded-2xl border border-gray-200 p-3 dark:border-dark-600"
                >
                  <label class="flex cursor-pointer items-center gap-3 text-sm">
                    <input
                      :data-publish-group="group.id"
                      type="checkbox"
                      class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500/40"
                      :checked="Boolean(publishedGroup(group.id))"
                      :disabled="saving"
                      @change="togglePublishedGroup(group.id, $event)"
                    />
                    <span class="min-w-0 flex-1 font-medium text-gray-800 dark:text-gray-100">{{ group.name }}</span>
                    <small class="shrink-0 text-xs text-gray-400">{{ platformLabel(group.platform) }} · #{{ group.id }}</small>
                  </label>
                  <div v-if="publishedGroup(group.id)" class="mt-3 grid grid-cols-1 gap-3 border-t border-gray-100 pt-3 dark:border-dark-700 sm:grid-cols-2 lg:grid-cols-3">
                    <label class="block">
                      <span class="input-label">{{ t('channelMonitorV2.settings.probesPerRound') }}</span>
                      <input name="probes_per_round" class="input" type="number" min="1" max="60" step="1" :value="publishedGroup(group.id)?.probes_per_round" :disabled="saving" @input="setPublishedInteger(group.id, 'probes_per_round', $event)" />
                    </label>
                    <label class="block">
                      <span class="input-label">{{ t('channelMonitorV2.settings.cacheMin') }}</span>
                      <input name="cache_min" class="input" type="number" min="0" max="100" step="0.1" :value="(publishedGroup(group.id)?.cache_min_tenths ?? 0) / 10" :disabled="saving" @input="setCacheRange(group.id, 'cache_min_tenths', $event)" />
                    </label>
                    <label class="block">
                      <span class="input-label">{{ t('channelMonitorV2.settings.cacheMax') }}</span>
                      <input name="cache_max" class="input" type="number" min="0" max="100" step="0.1" :value="(publishedGroup(group.id)?.cache_max_tenths ?? 0) / 10" :disabled="saving" @input="setCacheRange(group.id, 'cache_max_tenths', $event)" />
                    </label>
                    <label class="block">
                      <span class="input-label">{{ t('channelMonitorV2.settings.ttftMin') }}</span>
                      <input name="ttft_min" class="input" type="number" min="0" max="2147483647" step="1" :value="publishedGroup(group.id)?.ttft_min_ms" :disabled="saving" @input="setPublishedInteger(group.id, 'ttft_min_ms', $event)" />
                    </label>
                    <label class="block">
                      <span class="input-label">{{ t('channelMonitorV2.settings.ttftMax') }}</span>
                      <input name="ttft_max" class="input" type="number" min="0" max="2147483647" step="1" :value="publishedGroup(group.id)?.ttft_max_ms" :disabled="saving" @input="setPublishedInteger(group.id, 'ttft_max_ms', $event)" />
                    </label>
                    <label class="block sm:col-span-2 lg:col-span-1">
                      <span class="input-label">{{ t('channelMonitorV2.settings.probeModel') }}</span>
                      <input name="probe_model" class="input" type="text" :value="publishedGroup(group.id)?.probe_model" :disabled="saving" @input="setProbeModel(group.id, $event)" />
                    </label>
                    <div v-if="systemModeV2 && savedProbeGroup(group.id)" class="sm:col-span-2 lg:col-span-3">
                      <button
                        type="button"
                        class="btn btn-secondary btn-sm"
                        :data-probe-group="group.id"
                        :disabled="dirty || saving || probingGroups.has(group.id)"
                        @click="probeSavedGroup(group.id)"
                      >{{ t('channelMonitorV2.settings.probeNow') }}</button>
                      <span v-if="dirty" class="ml-2 text-xs text-gray-500">{{ t('channelMonitorV2.settings.probeSaveFirst') }}</span>
                    </div>
                  </div>
                </div>
                <p v-if="publishableGroups.length === 0" class="empty-state py-6 text-sm text-gray-400">{{ t('channelMonitorV2.settings.publishableGroupsEmpty') }}</p>
              </div>
            </div>
          </template>
        </div>
      </div>
      <div class="card overflow-hidden !rounded-3xl !border-0 shadow-sm ring-1 ring-gray-900/5 dark:!bg-dark-800 dark:ring-dark-700">
        <div class="card-header !py-3">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.errorsTitle') }}</h3>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ t('channelMonitorV2.settings.errorsHint') }}
          </p>
        </div>
        <div class="max-h-[min(40vh,320px)] overflow-y-auto px-3 py-2 sm:px-4">
          <div class="grid grid-cols-1 gap-1 sm:grid-cols-2">
            <label
              v-for="category in errorCategories"
              :key="category"
              class="flex cursor-pointer items-center gap-3 rounded-xl px-3 py-2.5 text-sm transition hover:bg-gray-50 dark:hover:bg-dark-800/60"
            >
              <input
                type="checkbox"
                class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500/40"
                :checked="isCategoryIgnored(category)"
                @change="toggleIgnoredCategory(category)"
              />
              <span class="min-w-0 flex-1 truncate font-medium text-gray-800 dark:text-gray-100">
                {{ categoryLabel(category) }}
              </span>
              <small class="shrink-0 font-mono text-[10px] text-gray-400">{{ category }}</small>
            </label>
          </div>
        </div>
        <div class="border-t border-gray-100 px-5 py-3 text-xs text-gray-500 dark:border-dark-700 dark:text-dark-400">
          {{
            t('channelMonitorV2.settings.ignoredSummary', {
              ignored: draft.ignored_error_categories?.length || 0,
              counted: countedErrorCategoryCount,
            })
          }}
        </div>
      </div>

      <div class="card overflow-hidden !rounded-3xl !border-0 shadow-sm ring-1 ring-gray-900/5 dark:!bg-dark-800 dark:ring-dark-700">
        <div class="card-header !py-3">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('channelMonitorV2.settings.healthTitle') }}</h3>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-dark-400">
            {{ t('channelMonitorV2.settings.healthHint') }}
          </p>
        </div>
        <div class="grid grid-cols-1 gap-4 px-5 py-4 sm:grid-cols-2 lg:grid-cols-4">
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.minimumSample') }}</span>
            <input v-model.number="draft.health_thresholds.minimum_sample" class="input" type="number" min="1" max="10000" />
          </label>
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.warningError') }}</span>
            <input v-model.number="warningErrorPercent" class="input" type="number" min="0" max="100" step="0.1" />
          </label>
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.criticalError') }}</span>
            <input v-model.number="criticalErrorPercent" class="input" type="number" min="0" max="100" step="0.1" />
          </label>
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.targetTtft') }}</span>
            <input v-model.number="draft.health_thresholds.target_ttft_ms" class="input" type="number" min="1" step="100" />
          </label>
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.warningTtft') }}</span>
            <input v-model.number="draft.health_thresholds.warning_ttft_ms" class="input" type="number" min="1" step="100" />
          </label>
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.criticalTtft') }}</span>
            <input v-model.number="draft.health_thresholds.critical_ttft_ms" class="input" type="number" min="1" step="100" />
          </label>
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.warningCache') }}</span>
            <input v-model.number="warningCachePercent" class="input" type="number" min="0" max="100" step="0.1" />
          </label>
          <label class="block">
            <span class="input-label">{{ t('channelMonitorV2.settings.fields.criticalCache') }}</span>
            <input v-model.number="criticalCachePercent" class="input" type="number" min="0" max="100" step="0.1" />
          </label>
        </div>
      </div>

      <div class="space-y-2">
        <div class="rounded-2xl border border-primary-200 bg-primary-50/80 px-4 py-3 text-sm text-primary-900 dark:border-primary-800/50 dark:bg-primary-900/20 dark:text-primary-100">
          <template v-if="namedModelCount === 0">
            {{ t('channelMonitorV2.settings.namedModelsEmpty') }}
          </template>
          <template v-else>
            {{ t('channelMonitorV2.settings.namedModelsCount', { count: namedModelCount }) }}
          </template>
        </div>
        <div class="rounded-2xl border border-gray-200 bg-gray-50/80 px-4 py-3 text-xs text-gray-600 dark:border-dark-600 dark:bg-dark-800/50 dark:text-gray-300">
          <p class="font-medium text-gray-800 dark:text-gray-100">{{ t('channelMonitorV2.settings.userContractTitle') }}</p>
          <ul class="mt-1.5 list-disc space-y-0.5 pl-4">
            <li>{{ t('channelMonitorV2.settings.userContract.health') }}</li>
            <li>{{ t('channelMonitorV2.settings.userContract.trend') }}</li>
            <li>{{ t('channelMonitorV2.settings.userContract.latency') }}</li>
            <li>{{ t('channelMonitorV2.settings.userContract.models') }}</li>
          </ul>
        </div>
      </div>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import { CONCRETE_PLATFORM_OPTIONS } from '@/constants/platforms'
import Toggle from '@/components/common/Toggle.vue'
import Icon from '@/components/icons/Icon.vue'
import { useAppStore } from '@/stores/app'
import { extractApiErrorCode, extractApiErrorMessage } from '@/utils/apiError'
import { getChannelMonitorMode, isChannelMonitorV2Mode } from '@/utils/featureFlags'
import {
  getConfig,
  probeGroup,
  updateConfig,
  MONITOR_ERROR_CATEGORIES,
  type MonitorConfig,
  type MonitorPublishedGroup,
  type MonitorTPSReferenceRange,
} from '@/api/channelMonitorV2'
import { getAuthSessionID } from '@/api/authSession'
import { adminAPI } from '@/api/admin'
import type { AdminGroup } from '@/types'

const { t, te } = useI18n()
const appStore = useAppStore()
const loading = ref(true)
const saving = ref(false)
const draft = ref<MonitorConfig | null>(null)
const original = ref<MonitorConfig | null>(null)
const groups = ref<AdminGroup[]>([])
const tpsBounds = ['min', 'max'] as const
type ReferenceText = Record<keyof MonitorTPSReferenceRange, string>
const referenceEdits = ref<Record<string, ReferenceText>>({})
const referenceGroups = computed(() => groups.value.filter(group =>
  group.status === 'active' || original.value?.tps_reference_ranges?.[group.id]
))

function referenceText(id: number): ReferenceText {
  const saved = original.value?.tps_reference_ranges?.[id]
  return referenceEdits.value[id] ?? { min: String(saved?.min ?? ''), max: String(saved?.max ?? '') }
}

// Represent a decimal by its significant digits and power of ten without
// expanding exponents. Equivalent spellings (.50, 5e-1) have the same key.
function tpsDecimalKey(text: string): string | null {
  const match = /^(\d*)(?:\.(\d*))?(?:[eE]([+-]?\d+))?$/.exec(text)
  if (!match || !(match[1] || match[2])) return null
  const [, whole, fraction = '', exponent = '0'] = match
  const digits = (whole + fraction).replace(/^0+/, '')
  if (!digits) return '0'

  let end = digits.length
  while (digits[end - 1] === '0') end--
  const power = Number(exponent) - fraction.length + (digits.length - end)
  if (!Number.isSafeInteger(power) || power < -1) return null
  return digits.slice(0, end) + 'e' + power
}

function parseBound(text: string): number | null {
  const key = tpsDecimalKey(text)
  if (key === null) return null
  const value = Number(text)
  // The API transports JSON numbers. Reject an input whose value changes
  // when JavaScript serializes it, including integers beyond exact precision.
  return Number.isFinite(value) && tpsDecimalKey(String(value)) === key ? value : null
}

// An empty pair clears the saved range. A partial or invalid pair blocks saving.
function parseReferenceRange(text: ReferenceText): MonitorTPSReferenceRange | undefined | null {
  if (!text.min && !text.max) return undefined
  const min = parseBound(text.min)
  const max = parseBound(text.max)
  return min !== null && max !== null && min <= max ? { min, max } : null
}

function invalidReferenceRange(id: number) {
  const text = referenceEdits.value[id]
  return !!text && parseReferenceRange(text) === null
}

function editReferenceRange(id: number, bound: keyof MonitorTPSReferenceRange, event: Event) {
  referenceEdits.value[id] = { ...referenceText(id), [bound]: (event.target as HTMLInputElement).value }
}

const referenceRangesToSave = computed(() => {
  const saved = original.value?.tps_reference_ranges
  let changed: Record<string, MonitorTPSReferenceRange> | undefined
  for (const [id, text] of Object.entries(referenceEdits.value)) {
    const range = parseReferenceRange(text)
    if (range === null) return null
    if (range?.min === saved?.[id]?.min && range?.max === saved?.[id]?.max) continue
    changed ??= { ...saved }
    if (range) changed[id] = range
    else delete changed[id]
  }
  return changed
})
const monitoredGroups = computed(() => {
  const scope = draft.value?.group_ids
  if (!scope) return []
  return groups.value.filter((group) => group.status === 'active' && (scope.length === 0 || scope.includes(group.id)))
})
const publishableGroups = computed(() => {
  if (!draft.value) return []
  const platforms = new Set(draft.value.platforms.filter((platform) => platform.enabled).map((platform) => platform.platform))
  // Keep existing entries editable if their provider has since been disabled.
  const published = new Set(draft.value.low_traffic_display?.published_groups.map((group) => group.group_id))
  return monitoredGroups.value.filter((group) => published.has(group.id) ||
    platforms.has(group.platform) || (group.platform === 'composite' && platforms.size > 0))
})
const policyToSave = computed(() => {
  const config = draft.value
  const policy = config?.low_traffic_display
  // Omitting an unchanged policy keeps saved selections outside the current directory or scope.
  if (!config || !policy || JSON.stringify(policy) === JSON.stringify(original.value?.low_traffic_display)) return undefined
  const scope = config.group_ids
  const allowed = new Set(groups.value.filter((group) =>
    (!policy.enabled || group.status === 'active') && (scope.length === 0 || scope.includes(group.id))
  ).map((group) => group.id))
  return {
    ...policy,
    published_groups: policy.published_groups.filter((group) => allowed.has(group.group_id)),
  }
})
const lowTrafficValid = computed(() => {
  const policy = policyToSave.value
  if (!policy) return true
  if (!Number.isSafeInteger(policy.minimum_real_requests) || policy.minimum_real_requests < 1) return false
  return policy.published_groups.every((group) => {
    const model = group.probe_model.trim()
    return Number.isSafeInteger(group.probes_per_round) && group.probes_per_round >= 1 && group.probes_per_round <= 60 &&
      Number.isSafeInteger(group.cache_min_tenths) && Number.isSafeInteger(group.cache_max_tenths) &&
      group.cache_min_tenths >= 0 && group.cache_max_tenths <= 1000 && group.cache_min_tenths <= group.cache_max_tenths &&
      Number.isSafeInteger(group.ttft_min_ms) && Number.isSafeInteger(group.ttft_max_ms) &&
      group.ttft_min_ms >= 0 && group.ttft_max_ms <= 2147483647 && group.ttft_min_ms <= group.ttft_max_ms &&
      model.length > 0 && [...model].length <= 256 && !/\p{Cc}/u.test(model)
  })
})
const selectedPlatform = ref('')
const availablePlatforms = computed(() =>
  CONCRETE_PLATFORM_OPTIONS.filter(
    (option) => !draft.value?.platforms.some((platform) => platform.platform === option.value)
  )
)

function addPlatform() {
  if (!draft.value || !availablePlatforms.value.some((option) => option.value === selectedPlatform.value)) return
  draft.value.platforms.push({ platform: selectedPlatform.value, enabled: true, models: [] })
  selectedPlatform.value = ''
}

const dirty = computed(() => referenceRangesToSave.value !== undefined ||
  (draft.value != null && JSON.stringify(draft.value) !== JSON.stringify(original.value))
)
const namedModelCount = computed(
  () => draft.value?.platforms.filter((p) => p.enabled).reduce((sum, p) => sum + p.models.length, 0) || 0
)
const errorCategories = MONITOR_ERROR_CATEGORIES
const countedErrorCategoryCount = computed(
  () => errorCategories.length - (draft.value?.ignored_error_categories?.length || 0)
)
/** System settings mode must be v2 for aggregation to run; config remains editable for prep. */
const systemModeV2 = computed(() => isChannelMonitorV2Mode())
const systemModeLabel = computed(() => {
  if (!appStore.cachedPublicSettings?.channel_monitor_enabled) {
    return t('channelMonitorV2.settings.modeClosed')
  }
  return getChannelMonitorMode() === 'v1'
    ? t('channelMonitorV2.settings.modeV1')
    : t('channelMonitorV2.settings.modeV2')
})
const defaultThresholds = {
  minimum_sample: 50,
  warning_error_rate: 0.05,
  critical_error_rate: 0.20,
  target_ttft_ms: 3000,
  warning_ttft_ms: 3000,
  critical_ttft_ms: 10000,
  // Higher is better: below 85% watch, below 60% critical.
  warning_cache_rate: 0.85,
  critical_cache_rate: 0.60,
  error_weight: 0.60,
  ttft_weight: 0.20,
  cache_weight: 0.20,
}

/** Factory ignored categories (matches backend DefaultChannelMonitorV2IgnoredErrorCategories). */
const defaultIgnoredErrorCategories = [
  'authentication',
  'client_cancelled',
  'content_policy',
  'context_limit',
  'group_access',
  'model_unsupported',
  'not_found',
  'quota_or_balance',
] as const
function percentModel(key: 'warning_error_rate' | 'critical_error_rate' | 'warning_cache_rate' | 'critical_cache_rate') {
  return computed({
    get: () => ((draft.value?.health_thresholds?.[key] ?? defaultThresholds[key]) * 100),
    set: (value: number) => {
      if (!draft.value) return
      draft.value.health_thresholds[key] = Math.max(0, Math.min(100, Number(value) || 0)) / 100
    },
  })
}
const warningErrorPercent = percentModel('warning_error_rate')
const criticalErrorPercent = percentModel('critical_error_rate')
const warningCachePercent = percentModel('warning_cache_rate')
const criticalCachePercent = percentModel('critical_cache_rate')

function setModels(platform: MonitorConfig['platforms'][number], event: Event) {
  platform.models = [
    ...new Set(
      (event.target as HTMLInputElement).value
        .split(',')
        .map((v) => v.trim())
        .filter(Boolean)
    ),
  ].sort()
}

function toggleGroup(id: number) {
  if (!draft.value) return
  draft.value.group_ids = draft.value.group_ids.includes(id)
    ? draft.value.group_ids.filter((value) => value !== id)
    : [...draft.value.group_ids, id].sort((a, b) => a - b)
}

function isCategoryIgnored(category: string): boolean {
  return Boolean(draft.value?.ignored_error_categories?.includes(category))
}

function toggleIgnoredCategory(category: string) {
  if (!draft.value) return
  const current = new Set(draft.value.ignored_error_categories || [])
  if (current.has(category)) current.delete(category)
  else current.add(category)
  draft.value.ignored_error_categories = [...current].sort()
}

function categoryLabel(category: string) {
  const key = `channelMonitorV2.errorCategories.${category}`
  return te(key) ? t(key) : category
}

function platformLabel(value: string) {
  return (
    {
      anthropic: 'Claude',
      openai: 'OpenAI',
      grok: 'Grok',
      kiro: 'Kiro',
      gemini: 'Gemini',
      antigravity: 'Antigravity',
      kimi: 'Kimi',
      zhipu: 'Zhipu GLM',
      deepseek: 'DeepSeek',
      minimax: 'MiniMax',
      composite: 'Composite',
    } as Record<string, string>
  )[value] || value
}

function setLowTrafficEnabled(enabled: boolean) {
  if (!draft.value) return
  if (!draft.value.low_traffic_display) {
    draft.value.low_traffic_display = {
      enabled,
      minimum_real_requests: draft.value.health_thresholds.minimum_sample,
      published_groups: [],
    }
    return
  }
  const policy = draft.value.low_traffic_display
  if (!enabled && !lowTrafficValid.value) {
    const saved = original.value?.low_traffic_display
    policy.minimum_real_requests = saved?.minimum_real_requests ?? draft.value.health_thresholds.minimum_sample
    policy.published_groups = saved?.published_groups.map((group) => ({ ...group })) ?? []
  }
  policy.enabled = enabled
}

function publishedGroup(groupID: number): MonitorPublishedGroup | undefined {
  return draft.value?.low_traffic_display?.published_groups.find((group) => group.group_id === groupID)
}

function togglePublishedGroup(groupID: number, event: Event) {
  if (!draft.value) return
  const checked = (event.target as HTMLInputElement).checked
  if (!draft.value.low_traffic_display) setLowTrafficEnabled(true)
  const policy = draft.value.low_traffic_display!
  if (checked && !publishedGroup(groupID)) {
    policy.published_groups.push({
      group_id: groupID,
      probes_per_round: 1,
      cache_min_tenths: 800,
      cache_max_tenths: 900,
      ttft_min_ms: 200,
      ttft_max_ms: 800,
      probe_model: '',
    })
  } else if (!checked) {
    policy.published_groups = policy.published_groups.filter((group) => group.group_id !== groupID)
  }
}

function numericInput(event: Event): number {
  const raw = (event.target as HTMLInputElement).value.trim()
  return raw === '' ? Number.NaN : Number(raw)
}

function setMinimumRealRequests(event: Event) {
  if (draft.value?.low_traffic_display) draft.value.low_traffic_display.minimum_real_requests = numericInput(event)
}

function setPublishedInteger(groupID: number, key: 'probes_per_round' | 'ttft_min_ms' | 'ttft_max_ms', event: Event) {
  const group = publishedGroup(groupID)
  if (!group) return
  const value = numericInput(event)
  group[key] = Number.isSafeInteger(value) ? value : Number.NaN
}

function setCacheRange(groupID: number, key: 'cache_min_tenths' | 'cache_max_tenths', event: Event) {
  const group = publishedGroup(groupID)
  if (!group) return
  const scaled = numericInput(event) * 10
  group[key] = Number.isFinite(scaled) && Math.abs(Math.round(scaled) - scaled) < 1e-8 ? Math.round(scaled) : Number.NaN
}

function setProbeModel(groupID: number, event: Event) {
  const group = publishedGroup(groupID)
  if (group) group.probe_model = (event.target as HTMLInputElement).value
}
function normalizeConfig(value: MonitorConfig): MonitorConfig {
  const ignored = value.ignored_error_categories
  const healthThresholds = { ...defaultThresholds, ...(value.health_thresholds || {}) }
  const lowTraffic = value.low_traffic_display
    ? {
        ...value.low_traffic_display,
        minimum_real_requests: value.low_traffic_display.minimum_real_requests || healthThresholds.minimum_sample,
        published_groups: (value.low_traffic_display.published_groups ?? []).map((group) => ({
          group_id: group.group_id,
          probes_per_round: group.probes_per_round || 1,
          cache_min_tenths: group.cache_min_tenths ?? 800,
          cache_max_tenths: group.cache_max_tenths ?? 900,
          ttft_min_ms: group.ttft_min_ms ?? 200,
          ttft_max_ms: group.ttft_max_ms ?? 800,
          probe_model: group.probe_model ?? '',
        })),
      }
    : value.low_traffic_display
  return {
    ...value,
    health_thresholds: healthThresholds,
    ...(lowTraffic === undefined ? {} : { low_traffic_display: lowTraffic }),
    // Preserve explicit empty arrays from the server (operator cleared all).
    ignored_error_categories: [
      ...(ignored == null ? [...defaultIgnoredErrorCategories] : ignored),
    ].sort(),
  }
}

async function load() {
  loading.value = true
  try {
    const [value, groupRows] = await Promise.all([getConfig(), adminAPI.groups.getAllIncludingInactive()])
    groups.value = groupRows
    const normalized = normalizeConfig(value)
    draft.value = structuredClone(normalized)
    original.value = normalized
    referenceEdits.value = {}
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('channelMonitorV2.settings.loadFailed')))
  } finally {
    loading.value = false
  }
}

// The same operation can be retried after an interrupted response, including
// when the original dispatch is still running.
const probeKeys = new Map<string, string>()
const probingGroups = ref(new Set<number>())

function savedProbeGroup(groupID: number) {
  const config = original.value
  const group = groups.value.find(item => item.id === groupID)
  return group?.status === 'active' && config?.enabled && config.low_traffic_display?.enabled &&
    config.platforms.some(item => item.enabled && (item.platform === group.platform || group.platform === 'composite')) &&
    config.low_traffic_display.published_groups.some(item => item.group_id === groupID)
}

function newProbeKey(): string {
  if (globalThis.crypto.randomUUID) return globalThis.crypto.randomUUID()
  // randomUUID requires HTTPS; getRandomValues also works on a local HTTP installation.
  const bytes = globalThis.crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

async function probeSavedGroup(groupID: number) {
  if (!original.value || !systemModeV2.value || !savedProbeGroup(groupID) ||
      dirty.value || saving.value || probingGroups.value.has(groupID)) return
  const version = original.value.version
  const session = getAuthSessionID()
  const scope = `sub2:group-probe:${session}:${groupID}:${version}`
  let key = probeKeys.get(scope) ?? null
  if (session && !key) {
    try { key = sessionStorage.getItem(scope) } catch { /* storage unavailable */ }
  }
  key ??= newProbeKey()
  probeKeys.set(scope, key)
  if (session) {
    try { sessionStorage.setItem(scope, key) } catch { /* retry from component memory */ }
  }
  const finish = () => {
    probeKeys.delete(scope)
    if (session) {
      try {
        if (sessionStorage.getItem(scope) === key) sessionStorage.removeItem(scope)
      } catch { /* storage unavailable */ }
    }
  }
  probingGroups.value.add(groupID)
  try {
    const result = await probeGroup(groupID, version, key)
    if (result?.group_id !== groupID || !['success', 'failure', 'abandoned', 'running'].includes(result.status)) {
      appStore.showError(t('channelMonitorV2.settings.probeError'))
      return
    }
    const { status } = result
    const message = t('channelMonitorV2.settings.probeResult.' + status)
    if (status === 'running') {
      appStore.showInfo(message)
      return
    }
    finish()
    if (status === 'success') appStore.showSuccess(message)
    else appStore.showError(message)
  } catch (error) {
    // A 4xx can come from a different replica after a previous response was lost.
    // Keep this operation's key until its durable terminal result is known.
    const reason = extractApiErrorCode(error)
    const errorKey = 'channelMonitorV2.settings.probeErrors.' + reason
    appStore.showError(reason && te(errorKey) ? t(errorKey) :
      extractApiErrorMessage(error, t('channelMonitorV2.settings.probeError')))
  } finally {
    probingGroups.value.delete(groupID)
  }
}

async function save() {
  if (!draft.value || saving.value || !lowTrafficValid.value || referenceRangesToSave.value === null) return
  saving.value = true
  try {
    const payload = normalizeConfig(draft.value)
    const policy = policyToSave.value
    if (policy) payload.low_traffic_display = policy
    else delete payload.low_traffic_display
    if (referenceRangesToSave.value) payload.tps_reference_ranges = referenceRangesToSave.value
    else delete payload.tps_reference_ranges
    const value = await updateConfig(payload)
    const normalized = normalizeConfig(value)
    draft.value = structuredClone(normalized)
    original.value = normalized
    referenceEdits.value = {}
    appStore.showSuccess(t('channelMonitorV2.settings.saveSuccess'))
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('channelMonitorV2.settings.saveFailed')))
    if ((error as { status?: number } | null)?.status === 409) await load()
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
