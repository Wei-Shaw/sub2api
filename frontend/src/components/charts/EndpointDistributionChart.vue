<template>
  <div class="card p-4">
    <div class="mb-4 flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
        {{ title || t('usage.endpointDistribution') }}
      </h3>
      <div class="flex flex-wrap items-center gap-2 sm:justify-end">
        <div
          v-if="showSourceToggle"
          class="inline-flex rounded-lg border border-gray-200 bg-gray-50 p-0.5 dark:border-dark-700 dark:bg-dark-800"
        >
          <button
            type="button"
            class="rounded-md px-2.5 py-1 text-xs font-medium transition-colors"
            :class="source === 'inbound'
              ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white'
              : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'"
            @click="emit('update:source', 'inbound')"
          >
            {{ t('usage.inbound') }}
          </button>
          <button
            type="button"
            class="rounded-md px-2.5 py-1 text-xs font-medium transition-colors"
            :class="source === 'upstream'
              ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white'
              : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'"
            @click="emit('update:source', 'upstream')"
          >
            {{ t('usage.upstream') }}
          </button>
          <button
            type="button"
            class="rounded-md px-2.5 py-1 text-xs font-medium transition-colors"
            :class="source === 'path'
              ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white'
              : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'"
            @click="emit('update:source', 'path')"
          >
            {{ t('usage.path') }}
          </button>
        </div>

        <div
          v-if="showMetricToggle"
          class="inline-flex rounded-lg border border-gray-200 bg-gray-50 p-0.5 dark:border-dark-700 dark:bg-dark-800"
        >
          <button
            type="button"
            class="rounded-md px-2.5 py-1 text-xs font-medium transition-colors"
            :class="metric === 'tokens'
              ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white'
              : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'"
            @click="emit('update:metric', 'tokens')"
          >
            {{ t('admin.dashboard.metricTokens') }}
          </button>
          <button
            type="button"
            class="rounded-md px-2.5 py-1 text-xs font-medium transition-colors"
            :class="metric === 'actual_cost'
              ? 'bg-white text-gray-900 shadow-sm dark:bg-dark-700 dark:text-white'
              : 'text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200'"
            @click="emit('update:metric', 'actual_cost')"
          >
            {{ t('admin.dashboard.metricActualCost') }}
          </button>
        </div>
      </div>
    </div>
    <div v-if="loading" class="flex h-48 items-center justify-center">
      <LoadingSpinner />
    </div>
    <div v-else-if="displayEndpointStats.length > 0 && chartData" class="flex flex-col items-center gap-4 sm:flex-row sm:gap-6">
      <div class="h-40 w-40 shrink-0 sm:h-48 sm:w-48">
        <Doughnut :data="chartData" :options="doughnutOptions" />
      </div>
      <!-- Mobile hairline-divided list -->
      <div class="w-full divide-y divide-gray-100 border-t border-gray-100 dark:divide-dark-700/80 dark:border-dark-700/80 sm:hidden">
        <div
          v-for="(item, index) in displayEndpointStats"
          :key="`mobile-${item.endpoint}`"
        >
          <div
            class="py-2.5 transition-colors"
            :class="enableBreakdown ? 'cursor-pointer active:bg-gray-50 dark:active:bg-dark-700/40' : ''"
            @click="enableBreakdown && toggleBreakdown(item.endpoint)"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex min-w-0 flex-1 items-center gap-1.5">
                <span
                  class="h-2.5 w-2.5 shrink-0 rounded-full"
                  :style="{ backgroundColor: chartColors[index % chartColors.length] }"
                ></span>
                <svg
                  v-if="enableBreakdown && expandedKey === item.endpoint"
                  class="h-3.5 w-3.5 shrink-0 text-blue-500"
                  fill="none"
                  stroke="currentColor"
                  viewBox="0 0 24 24"
                >
                  <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 9l-7 7-7-7" />
                </svg>
                <svg
                  v-else-if="enableBreakdown"
                  class="h-3.5 w-3.5 shrink-0 text-blue-500"
                  fill="none"
                  stroke="currentColor"
                  viewBox="0 0 24 24"
                >
                  <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 5l7 7-7 7" />
                </svg>
                <span
                  class="min-w-0 truncate text-[13px] font-semibold"
                  :class="enableBreakdown ? 'text-blue-600 dark:text-blue-400' : 'text-gray-900 dark:text-white'"
                  :title="item.endpoint"
                >
                  {{ item.endpoint }}
                </span>
              </div>
              <span class="shrink-0 text-[13px] font-semibold tabular-nums text-green-600 dark:text-green-400">
                ${{ formatCost(item.actual_cost) }}
              </span>
            </div>
            <div
              v-if="showAccountCost"
              class="mt-1.5 grid grid-cols-2 gap-x-4 gap-y-1 pl-4 text-xs tabular-nums"
            >
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.requests') }}</span>
                <span class="truncate font-medium text-gray-700 dark:text-gray-300">{{ formatNumber(item.requests) }}</span>
              </div>
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.tokens') }}</span>
                <span class="truncate font-medium text-gray-700 dark:text-gray-300">{{ formatTokens(item.total_tokens) }}</span>
              </div>
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.accountCost') }}</span>
                <span class="truncate font-medium text-orange-500 dark:text-orange-400">${{ formatCost(item.account_cost ?? 0) }}</span>
              </div>
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.standard') }}</span>
                <span class="truncate text-gray-500 dark:text-gray-400">${{ formatCost(item.cost) }}</span>
              </div>
            </div>
            <div v-else class="mt-2 grid grid-cols-3 gap-2 pl-4">
              <div class="min-w-0">
                <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.requests') }}</span>
                <span class="mt-0.5 block truncate text-xs font-medium tabular-nums text-gray-700 dark:text-gray-300">{{ formatNumber(item.requests) }}</span>
              </div>
              <div class="min-w-0">
                <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.tokens') }}</span>
                <span class="mt-0.5 block truncate text-xs font-medium tabular-nums text-gray-700 dark:text-gray-300">{{ formatTokens(item.total_tokens) }}</span>
              </div>
              <div class="min-w-0 text-right">
                <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.standard') }}</span>
                <span class="mt-0.5 block truncate text-xs tabular-nums text-gray-500 dark:text-gray-400">${{ formatCost(item.cost) }}</span>
              </div>
            </div>
          </div>
          <UserBreakdownSubTable
            v-if="expandedKey === item.endpoint"
            class="mb-2 overflow-hidden rounded-lg border border-gray-100 dark:border-dark-700/80"
            :items="breakdownItems"
            :loading="breakdownLoading"
            :show-account-cost="showAccountCost"
          />
        </div>
      </div>
      <!-- Desktop table -->
      <div class="hidden max-h-48 w-full min-w-0 flex-1 overflow-auto sm:block">
        <table class="w-full text-xs">
          <thead>
            <tr class="text-gray-500 dark:text-gray-400">
              <th class="pb-2 pr-2 text-left">{{ t('usage.endpoint') }}</th>
              <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.requests') }}</th>
              <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.tokens') }}</th>
              <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.actual') }}</th>
              <th v-if="showAccountCost" class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.accountCost') }}</th>
              <th class="whitespace-nowrap pl-1.5 pb-2 text-right">{{ t('admin.dashboard.standard') }}</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="item in displayEndpointStats" :key="item.endpoint">
              <tr
                class="border-t border-gray-100 transition-colors dark:border-dark-700"
                :class="enableBreakdown ? 'cursor-pointer hover:bg-gray-50 dark:hover:bg-dark-700/40' : ''"
                @click="enableBreakdown && toggleBreakdown(item.endpoint)"
              >
                <td class="max-w-[180px] truncate py-1.5 pr-2 font-medium" :class="enableBreakdown ? 'text-blue-600 hover:text-blue-800 dark:text-blue-400 dark:hover:text-blue-300' : 'text-gray-900 dark:text-white'" :title="item.endpoint">
                  <span class="inline-flex items-center gap-1">
                    <svg v-if="enableBreakdown && expandedKey === item.endpoint" class="h-3 w-3 shrink-0" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 9l-7 7-7-7"/></svg>
                    <svg v-else-if="enableBreakdown" class="h-3 w-3 shrink-0" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 5l7 7-7 7"/></svg>
                    {{ item.endpoint }}
                  </span>
                </td>
                <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-gray-600 dark:text-gray-400">
                  {{ formatNumber(item.requests) }}
                </td>
                <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-gray-600 dark:text-gray-400">
                  {{ formatTokens(item.total_tokens) }}
                </td>
                <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-green-600 dark:text-green-400">
                  ${{ formatCost(item.actual_cost) }}
                </td>
                <td v-if="showAccountCost" class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-orange-500 dark:text-orange-400">
                  ${{ formatCost(item.account_cost ?? 0) }}
                </td>
                <td class="whitespace-nowrap pl-1.5 py-1.5 text-right tabular-nums text-gray-400 dark:text-gray-500">
                  ${{ formatCost(item.cost) }}
                </td>
              </tr>
              <tr v-if="expandedKey === item.endpoint">
                <td :colspan="showAccountCost ? 6 : 5" class="p-0">
                  <UserBreakdownSubTable
                    :items="breakdownItems"
                    :loading="breakdownLoading"
                    :show-account-cost="showAccountCost"
                  />
                </td>
              </tr>
            </template>
          </tbody>
        </table>
      </div>
    </div>
    <div v-else class="flex h-48 items-center justify-center text-sm text-gray-500 dark:text-gray-400">
      {{ t('admin.dashboard.noDataAvailable') }}
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Chart as ChartJS, ArcElement, Tooltip, Legend } from 'chart.js'
import { Doughnut } from 'vue-chartjs'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import UserBreakdownSubTable from './UserBreakdownSubTable.vue'
import type { EndpointStat, UserBreakdownItem } from '@/types'
import { getUserBreakdown } from '@/api/admin/dashboard'

ChartJS.register(ArcElement, Tooltip, Legend)

const { t } = useI18n()

type DistributionMetric = 'tokens' | 'actual_cost'
type EndpointSource = 'inbound' | 'upstream' | 'path'

const props = withDefaults(
  defineProps<{
    endpointStats: EndpointStat[]
    upstreamEndpointStats?: EndpointStat[]
    endpointPathStats?: EndpointStat[]
    loading?: boolean
    title?: string
    metric?: DistributionMetric
    source?: EndpointSource
    showMetricToggle?: boolean
    showSourceToggle?: boolean
    enableBreakdown?: boolean
    showAccountCost?: boolean
    startDate?: string
    endDate?: string
    filters?: Record<string, any>
  }>(),
  {
    upstreamEndpointStats: () => [],
    endpointPathStats: () => [],
    loading: false,
    title: '',
    metric: 'tokens',
    source: 'inbound',
    showMetricToggle: false,
    showSourceToggle: false,
    enableBreakdown: true,
    showAccountCost: true
  }
)

const emit = defineEmits<{
  'update:metric': [value: DistributionMetric]
  'update:source': [value: EndpointSource]
}>()

const expandedKey = ref<string | null>(null)
const breakdownItems = ref<UserBreakdownItem[]>([])
const breakdownLoading = ref(false)

const toggleBreakdown = async (endpoint: string) => {
  if (expandedKey.value === endpoint) {
    expandedKey.value = null
    return
  }
  expandedKey.value = endpoint
  breakdownLoading.value = true
  breakdownItems.value = []
  try {
    const res = await getUserBreakdown({
      ...props.filters,
      start_date: props.startDate,
      end_date: props.endDate,
      endpoint,
      endpoint_type: props.source,
    })
    breakdownItems.value = res.users || []
  } catch {
    breakdownItems.value = []
  } finally {
    breakdownLoading.value = false
  }
}

const chartColors = [
  '#3b82f6',
  '#10b981',
  '#f59e0b',
  '#ef4444',
  '#8b5cf6',
  '#ec4899',
  '#14b8a6',
  '#f97316',
  '#6366f1',
  '#84cc16',
  '#06b6d4',
  '#a855f7'
]

const displayEndpointStats = computed(() => {
  const sourceStats = props.source === 'upstream'
    ? props.upstreamEndpointStats
    : props.source === 'path'
      ? props.endpointPathStats
      : props.endpointStats
  if (!sourceStats?.length) return []

  const metricKey = props.metric === 'actual_cost' ? 'actual_cost' : 'total_tokens'
  return [...sourceStats].sort((a, b) => b[metricKey] - a[metricKey])
})

const chartData = computed(() => {
  if (!displayEndpointStats.value?.length) return null

  return {
    labels: displayEndpointStats.value.map((item) => item.endpoint),
    datasets: [
      {
        data: displayEndpointStats.value.map((item) =>
          props.metric === 'actual_cost' ? item.actual_cost : item.total_tokens
        ),
        backgroundColor: chartColors.slice(0, displayEndpointStats.value.length),
        borderWidth: 0
      }
    ]
  }
})

const doughnutOptions = computed(() => ({
  responsive: true,
  maintainAspectRatio: false,
  plugins: {
    legend: {
      display: false
    },
    tooltip: {
      callbacks: {
        label: (context: any) => {
          const value = context.raw as number
          const total = context.dataset.data.reduce((a: number, b: number) => a + b, 0)
          const percentage = total > 0 ? ((value / total) * 100).toFixed(1) : '0.0'
          const formattedValue = props.metric === 'actual_cost'
            ? `$${formatCost(value)}`
            : formatTokens(value)
          return `${context.label}: ${formattedValue} (${percentage}%)`
        }
      }
    }
  }
}))

const formatTokens = (value: number): string => {
  if (value >= 1_000_000_000) {
    return `${(value / 1_000_000_000).toFixed(2)}B`
  } else if (value >= 1_000_000) {
    return `${(value / 1_000_000).toFixed(2)}M`
  } else if (value >= 1_000) {
    return `${(value / 1_000).toFixed(2)}K`
  }
  return value.toLocaleString()
}

const formatNumber = (value: number): string => {
  return value.toLocaleString()
}

const formatCost = (value: number): string => {
  if (value >= 1000) {
    return (value / 1000).toFixed(2) + 'K'
  } else if (value >= 1) {
    return value.toFixed(2)
  } else if (value >= 0.01) {
    return value.toFixed(3)
  }
  return value.toFixed(4)
}
</script>
