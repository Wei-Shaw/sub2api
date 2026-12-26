<template>
  <div class="grid grid-cols-2 gap-3 sm:gap-4 lg:grid-cols-4">
    <div class="card overflow-hidden p-3.5 sm:p-4">
      <div class="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-2 gap-y-1.5 sm:gap-x-3 sm:gap-y-0">
        <div class="flex h-7 w-7 items-center justify-center rounded-lg bg-blue-100 text-blue-600 dark:bg-blue-900/30 sm:row-span-3 sm:h-9 sm:w-9">
          <Icon name="document" size="sm" class="sm:h-5 sm:w-5" />
        </div>
        <p class="truncate text-xs font-medium text-gray-500">{{ t('usage.totalRequests') }}</p>
        <p class="col-span-2 truncate text-lg font-bold leading-tight tabular-nums sm:col-span-1 sm:col-start-2 sm:text-xl">{{ stats?.total_requests?.toLocaleString() || '0' }}</p>
        <p class="col-span-2 truncate text-xs text-gray-400 sm:col-span-1 sm:col-start-2">{{ t('usage.inSelectedRange') }}</p>
      </div>
    </div>
    <div class="card overflow-hidden p-3.5 sm:p-4">
      <div class="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-2 gap-y-1.5 sm:gap-x-3 sm:gap-y-0">
        <div class="flex h-7 w-7 items-center justify-center rounded-lg bg-amber-100 text-amber-600 dark:bg-amber-900/30 sm:row-span-3 sm:h-9 sm:w-9"><svg class="h-4 w-4 sm:h-5 sm:w-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="m21 7.5-9-5.25L3 7.5m18 0-9 5.25m9-5.25v9l-9 5.25M3 7.5l9 5.25M3 7.5v9l9 5.25m0-9v9" /></svg></div>
        <p class="truncate text-xs font-medium text-gray-500">{{ t('usage.totalTokens') }}</p>
        <p class="col-span-2 truncate text-lg font-bold leading-tight tabular-nums sm:col-span-1 sm:col-start-2 sm:text-xl">{{ formatTokens(stats?.total_tokens || 0) }}</p>
        <p class="col-span-2 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] leading-4 tabular-nums text-gray-500 sm:col-span-1 sm:col-start-2 sm:text-xs">
          <span class="whitespace-nowrap">{{ t('usage.in') }}: {{ formatTokens(stats?.total_input_tokens || 0) }}</span>
          <span class="whitespace-nowrap">{{ t('usage.out') }}: {{ formatTokens(stats?.total_output_tokens || 0) }}</span>
          <HelpTooltip width-class="w-56">
            <template #trigger>
              <span class="inline-flex cursor-help items-center gap-0.5 whitespace-nowrap">
                <span>{{ cacheLabel() }}: {{ formatTokens(stats?.total_cache_tokens || 0) }}</span>
                <svg
                  class="h-3.5 w-3.5 text-gray-400"
                  fill="none"
                  stroke="currentColor"
                  viewBox="0 0 24 24"
                >
                  <path
                    stroke-linecap="round"
                    stroke-linejoin="round"
                    stroke-width="2"
                    d="M13 16h-1v-4h-1m1-4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z"
                  />
                </svg>
              </span>
            </template>
            <span class="mb-2 block font-medium">{{ cacheDetailLabel() }}</span>
            <span class="flex items-center justify-between gap-3 text-gray-300">
              <span>{{ t('usage.cacheCreationTokensLabel') }}</span>
              <span class="tabular-nums">
                {{ formatTokens(stats?.total_cache_creation_tokens || 0) }}
              </span>
            </span>
            <span class="mt-1 flex items-center justify-between gap-3 text-gray-300">
              <span>{{ t('usage.cacheReadTokensLabel') }}</span>
              <span class="tabular-nums">
                {{ formatTokens(stats?.total_cache_read_tokens || 0) }}
              </span>
            </span>
          </HelpTooltip>
        </p>
      </div>
    </div>
    <div class="card overflow-hidden p-3.5 sm:p-4">
      <div class="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-2 gap-y-1.5 sm:gap-x-3 sm:gap-y-0">
        <div class="flex h-7 w-7 items-center justify-center rounded-lg bg-green-100 text-green-600 dark:bg-green-900/30 sm:row-span-3 sm:h-9 sm:w-9">
          <Icon name="dollar" size="sm" class="sm:h-5 sm:w-5" />
        </div>
        <p class="truncate text-xs font-medium text-gray-500">{{ t('usage.totalCost') }}</p>
        <p class="col-span-2 truncate text-lg font-bold leading-tight tabular-nums text-green-600 sm:col-span-1 sm:col-start-2 sm:text-xl">
          ${{ (stats?.total_actual_cost || 0).toFixed(4) }}
        </p>
        <p class="col-span-2 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] leading-4 tabular-nums text-gray-400 sm:col-span-1 sm:col-start-2 sm:text-xs">
          <span v-if="showAccountCost && totalAccountCost != null" class="whitespace-nowrap text-orange-500">
            {{ t('usage.accountCost') }} ${{ totalAccountCost.toFixed(4) }}
          </span>
          <span class="whitespace-nowrap">
            {{ t('usage.standardCost') }}
            <span :class="{ 'line-through': strikeStandardCost }">${{ (stats?.total_cost || 0).toFixed(4) }}</span>
          </span>
        </p>
      </div>
    </div>
    <div class="card overflow-hidden p-3.5 sm:p-4">
      <div class="grid grid-cols-[auto_minmax(0,1fr)] items-center gap-x-2 gap-y-1.5 sm:gap-x-3 sm:gap-y-0">
        <div class="flex h-7 w-7 items-center justify-center rounded-lg bg-purple-100 text-purple-600 dark:bg-purple-900/30 sm:row-span-3 sm:h-9 sm:w-9">
          <Icon name="clock" size="sm" class="sm:h-5 sm:w-5" />
        </div>
        <p class="truncate text-xs font-medium text-gray-500">{{ t('usage.avgDuration') }}</p>
        <p class="col-span-2 truncate text-lg font-bold leading-tight tabular-nums sm:col-span-1 sm:col-start-2 sm:text-xl">{{ formatDuration(stats?.average_duration_ms || 0) }}</p>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AdminUsageStatsResponse } from '@/api/admin/usage'
import type { UsageStatsResponse } from '@/types'
import Icon from '@/components/icons/Icon.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'

const props = withDefaults(defineProps<{
  stats: (AdminUsageStatsResponse | UsageStatsResponse) | null
  showAccountCost?: boolean
  strikeStandardCost?: boolean
}>(), {
  showAccountCost: true,
  strikeStandardCost: false,
})

const { t } = useI18n()

const totalAccountCost = computed(() => {
  const stats = props.stats as (AdminUsageStatsResponse & { total_account_cost?: number }) | null
  return stats?.total_account_cost ?? null
})
const showAccountCost = computed(() => props.showAccountCost)
const strikeStandardCost = computed(() => props.strikeStandardCost)

const formatDuration = (ms: number) =>
  ms < 1000 ? `${ms.toFixed(0)}ms` : `${(ms / 1000).toFixed(2)}s`

const formatTokens = (value: number) => {
  if (value >= 1e9) return (value / 1e9).toFixed(2) + 'B'
  if (value >= 1e6) return (value / 1e6).toFixed(2) + 'M'
  if (value >= 1e3) return (value / 1e3).toFixed(2) + 'K'
  return value.toLocaleString()
}

const cacheLabel = () => t('usage.cacheTotal')
const cacheDetailLabel = () => t('usage.cacheBreakdown')
</script>
