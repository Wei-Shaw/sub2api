<template>
  <div class="card p-4">
    <div class="mb-4 flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
        {{ t('admin.dashboard.groupDistribution') }}
      </h3>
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
    <div v-if="loading" class="flex h-48 items-center justify-center">
      <LoadingSpinner />
    </div>
    <div v-else-if="displayGroupStats.length > 0 && chartData" class="flex flex-col items-center gap-4 sm:flex-row sm:gap-6">
      <div class="h-40 w-40 shrink-0 sm:h-48 sm:w-48">
        <Doughnut :data="chartData" :options="doughnutOptions" />
      </div>
      <!-- Mobile hairline-divided list -->
      <div class="w-full divide-y divide-gray-100 border-t border-gray-100 dark:divide-dark-700/80 dark:border-dark-700/80 sm:hidden">
        <div
          v-for="(group, index) in displayGroupStats"
          :key="`mobile-${group.group_id}`"
        >
          <div
            class="py-2.5 transition-colors"
            :class="enableBreakdown && group.group_id > 0 ? 'cursor-pointer active:bg-gray-50 dark:active:bg-dark-700/40' : ''"
            @click="enableBreakdown && group.group_id > 0 && toggleBreakdown('group', group.group_id)"
          >
            <div class="flex items-center justify-between gap-2">
              <div class="flex min-w-0 flex-1 items-center gap-1.5">
                <span
                  class="h-2.5 w-2.5 shrink-0 rounded-full"
                  :style="{ backgroundColor: chartColors[index % chartColors.length] }"
                ></span>
                <svg
                  v-if="enableBreakdown && group.group_id > 0 && expandedKey === `group-${group.group_id}`"
                  class="h-3.5 w-3.5 shrink-0 text-blue-500"
                  fill="none"
                  stroke="currentColor"
                  viewBox="0 0 24 24"
                >
                  <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 9l-7 7-7-7" />
                </svg>
                <svg
                  v-else-if="enableBreakdown && group.group_id > 0"
                  class="h-3.5 w-3.5 shrink-0 text-blue-500"
                  fill="none"
                  stroke="currentColor"
                  viewBox="0 0 24 24"
                >
                  <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 5l7 7-7 7" />
                </svg>
                <span
                  class="min-w-0 truncate text-[13px] font-semibold"
                  :class="enableBreakdown && group.group_id > 0 ? 'text-blue-600 dark:text-blue-400' : 'text-gray-900 dark:text-white'"
                  :title="group.group_name || String(group.group_id)"
                >
                  {{ group.group_name || t('admin.dashboard.noGroup') }}
                </span>
              </div>
              <span class="shrink-0 text-[13px] font-semibold tabular-nums text-green-600 dark:text-green-400">
                ${{ formatCost(group.actual_cost) }}
              </span>
            </div>
            <div
              v-if="showAccountCost"
              class="mt-1.5 grid grid-cols-2 gap-x-4 gap-y-1 pl-4 text-xs tabular-nums"
            >
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.requests') }}</span>
                <span class="truncate font-medium text-gray-700 dark:text-gray-300">{{ formatNumber(group.requests) }}</span>
              </div>
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.tokens') }}</span>
                <span class="truncate font-medium text-gray-700 dark:text-gray-300">{{ formatTokens(group.total_tokens) }}</span>
              </div>
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.accountCost') }}</span>
                <span class="truncate font-medium text-orange-500 dark:text-orange-400">${{ formatCost(group.account_cost) }}</span>
              </div>
              <div class="flex items-baseline gap-1.5">
                <span class="shrink-0 text-[11px] text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.standard') }}</span>
                <span class="truncate text-gray-500 dark:text-gray-400">${{ formatCost(group.cost) }}</span>
              </div>
            </div>
            <div v-else class="mt-2 grid grid-cols-3 gap-2 pl-4">
              <div class="min-w-0">
                <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.requests') }}</span>
                <span class="mt-0.5 block truncate text-xs font-medium tabular-nums text-gray-700 dark:text-gray-300">{{ formatNumber(group.requests) }}</span>
              </div>
              <div class="min-w-0">
                <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.tokens') }}</span>
                <span class="mt-0.5 block truncate text-xs font-medium tabular-nums text-gray-700 dark:text-gray-300">{{ formatTokens(group.total_tokens) }}</span>
              </div>
              <div class="min-w-0 text-right">
                <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('admin.dashboard.standard') }}</span>
                <span class="mt-0.5 block truncate text-xs tabular-nums text-gray-500 dark:text-gray-400">${{ formatCost(group.cost) }}</span>
              </div>
            </div>
          </div>
          <UserBreakdownSubTable
            v-if="expandedKey === `group-${group.group_id}`"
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
              <th class="pb-2 pr-2 text-left">{{ t('admin.dashboard.group') }}</th>
              <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.requests') }}</th>
              <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.tokens') }}</th>
              <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.actual') }}</th>
              <th v-if="showAccountCost" class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('admin.dashboard.accountCost') }}</th>
              <th class="whitespace-nowrap pl-1.5 pb-2 text-right">{{ t('admin.dashboard.standard') }}</th>
            </tr>
          </thead>
          <tbody>
            <template v-for="group in displayGroupStats" :key="group.group_id">
              <tr
                class="border-t border-gray-100 transition-colors dark:border-dark-700"
                :class="enableBreakdown && group.group_id > 0 ? 'cursor-pointer hover:bg-gray-50 dark:hover:bg-dark-700/40' : ''"
                @click="enableBreakdown && group.group_id > 0 && toggleBreakdown('group', group.group_id)"
              >
                <td
                  class="max-w-[120px] truncate py-1.5 pr-2 font-medium"
                  :class="enableBreakdown && group.group_id > 0 ? 'text-blue-600 hover:text-blue-800 dark:text-blue-400 dark:hover:text-blue-300' : 'text-gray-900 dark:text-white'"
                  :title="group.group_name || String(group.group_id)"
                >
                  <span class="inline-flex items-center gap-1">
                    <svg v-if="enableBreakdown && group.group_id > 0 && expandedKey === `group-${group.group_id}`" class="h-3 w-3 shrink-0" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M19 9l-7 7-7-7"/></svg>
                    <svg v-else-if="enableBreakdown && group.group_id > 0" class="h-3 w-3 shrink-0" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 5l7 7-7 7"/></svg>
                    {{ group.group_name || t('admin.dashboard.noGroup') }}
                  </span>
                </td>
                <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-gray-600 dark:text-gray-400">
                  {{ formatNumber(group.requests) }}
                </td>
                <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-gray-600 dark:text-gray-400">
                  {{ formatTokens(group.total_tokens) }}
                </td>
                <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-green-600 dark:text-green-400">
                  ${{ formatCost(group.actual_cost) }}
                </td>
                <td v-if="showAccountCost" class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-orange-500 dark:text-orange-400">
                  ${{ formatCost(group.account_cost) }}
                </td>
                <td class="whitespace-nowrap pl-1.5 py-1.5 text-right tabular-nums text-gray-400 dark:text-gray-500">
                  ${{ formatCost(group.cost) }}
                </td>
              </tr>
              <!-- User breakdown sub-rows -->
              <tr v-if="expandedKey === `group-${group.group_id}`">
                <td :colspan="distributionColspan" class="p-0">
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
    <div
      v-else
      class="flex h-48 items-center justify-center text-sm text-gray-500 dark:text-gray-400"
    >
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
import type { GroupStat, UserBreakdownItem } from '@/types'
import { getUserBreakdown } from '@/api/admin/dashboard'

ChartJS.register(ArcElement, Tooltip, Legend)

const { t } = useI18n()

type DistributionMetric = 'tokens' | 'actual_cost'

const props = withDefaults(defineProps<{
  groupStats: GroupStat[]
  loading?: boolean
  metric?: DistributionMetric
  showMetricToggle?: boolean
  enableBreakdown?: boolean
  showAccountCost?: boolean
  startDate?: string
  endDate?: string
  filters?: Record<string, any>
}>(), {
  loading: false,
  metric: 'tokens',
  showMetricToggle: false,
  enableBreakdown: true,
  showAccountCost: true,
})

const emit = defineEmits<{
  'update:metric': [value: DistributionMetric]
}>()

const expandedKey = ref<string | null>(null)
const breakdownItems = ref<UserBreakdownItem[]>([])
const breakdownLoading = ref(false)
const showAccountCost = computed(() => props.showAccountCost)
const distributionColspan = computed(() => showAccountCost.value ? 6 : 5)

const toggleBreakdown = async (type: string, id: number | string) => {
  const key = `${type}-${id}`
  if (expandedKey.value === key) {
    expandedKey.value = null
    return
  }
  expandedKey.value = key
  breakdownLoading.value = true
  breakdownItems.value = []
  try {
    const res = await getUserBreakdown({
      ...props.filters,
      start_date: props.startDate,
      end_date: props.endDate,
      group_id: Number(id),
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
  '#84cc16'
]

const displayGroupStats = computed(() => {
  if (!props.groupStats?.length) return []

  const metricKey = props.metric === 'actual_cost' ? 'actual_cost' : 'total_tokens'
  return [...props.groupStats].sort((a, b) => toFiniteNumber(b[metricKey]) - toFiniteNumber(a[metricKey]))
})

const chartData = computed(() => {
  if (!props.groupStats?.length) return null

  return {
    labels: displayGroupStats.value.map((g) => g.group_name || String(g.group_id)),
    datasets: [
      {
        data: displayGroupStats.value.map((g) => toFiniteNumber(props.metric === 'actual_cost' ? g.actual_cost : g.total_tokens)),
        backgroundColor: chartColors.slice(0, displayGroupStats.value.length),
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
  return toFiniteNumber(value).toLocaleString()
}

const toFiniteNumber = (value: unknown): number => {
  const numberValue = Number(value)
  return Number.isFinite(numberValue) ? numberValue : 0
}

const formatCost = (value: number | null | undefined): string => {
  const safeValue = toFiniteNumber(value)
  if (safeValue >= 1000) {
    return (safeValue / 1000).toFixed(2) + 'K'
  } else if (safeValue >= 1) {
    return safeValue.toFixed(2)
  } else if (safeValue >= 0.01) {
    return safeValue.toFixed(3)
  }
  return safeValue.toFixed(4)
}
</script>
