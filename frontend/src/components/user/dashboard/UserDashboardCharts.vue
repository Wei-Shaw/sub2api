<template>
  <div class="space-y-6">
    <!-- Date Range Filter -->
    <div class="card p-3.5 sm:p-4">
      <div class="flex flex-col gap-3 sm:flex-row sm:flex-wrap sm:items-center sm:gap-4">
        <div class="flex flex-wrap items-center gap-2">
          <span class="shrink-0 text-sm font-medium text-gray-700 dark:text-gray-300">{{ t('dashboard.timeRange') }}:</span>
          <DateRangePicker :start-date="startDate" :end-date="endDate" @update:startDate="$emit('update:startDate', $event)" @update:endDate="$emit('update:endDate', $event)" @change="$emit('dateRangeChange', $event)" />
          <button @click="$emit('refresh')" :disabled="loading" class="btn btn-secondary h-10 px-3.5 py-0">
            {{ t('common.refresh') }}
          </button>
        </div>
        <div class="flex items-center gap-2 sm:ml-auto">
          <span class="shrink-0 text-sm font-medium text-gray-700 dark:text-gray-300">{{ t('dashboard.granularity') }}:</span>
          <div class="w-28">
            <Select :model-value="granularity" :options="[{value:'day', label:t('dashboard.day')}, {value:'hour', label:t('dashboard.hour')}]" @update:model-value="$emit('update:granularity', $event)" @change="$emit('granularityChange')" />
          </div>
        </div>
      </div>
    </div>

    <!-- Charts Grid -->
    <div class="grid grid-cols-1 gap-6 lg:grid-cols-2">
      <!-- Model Distribution Chart -->
      <div class="card relative overflow-hidden p-4">
        <div v-if="loading" class="absolute inset-0 z-10 flex items-center justify-center bg-white/50 backdrop-blur-sm dark:bg-dark-800/50">
          <LoadingSpinner size="md" />
        </div>
        <h3 class="mb-4 text-sm font-semibold text-gray-900 dark:text-white">{{ t('dashboard.modelDistribution') }}</h3>
        <div class="flex flex-col items-center gap-4 sm:flex-row sm:gap-6">
          <div class="h-40 w-40 shrink-0 sm:h-48 sm:w-48">
            <Doughnut v-if="modelData" :data="modelData" :options="doughnutOptions" />
            <div v-else class="flex h-full items-center justify-center text-sm text-gray-500 dark:text-gray-400">{{ t('dashboard.noDataAvailable') }}</div>
          </div>
          <!-- Mobile hairline-divided list -->
          <div v-if="models.length > 0" class="w-full divide-y divide-gray-100 border-t border-gray-100 dark:divide-dark-700/80 dark:border-dark-700/80 sm:hidden">
            <div
              v-for="(model, index) in models"
              :key="`mobile-${model.model}`"
              class="py-2.5"
            >
              <div class="flex items-center justify-between gap-2">
                <div class="flex min-w-0 flex-1 items-center gap-1.5">
                  <span
                    class="h-2.5 w-2.5 shrink-0 rounded-full"
                    :style="{ backgroundColor: chartColors[index % chartColors.length] }"
                  ></span>
                  <span class="min-w-0 truncate text-[13px] font-semibold text-gray-900 dark:text-white" :title="model.model">
                    {{ model.model }}
                  </span>
                </div>
                <span class="shrink-0 text-[13px] font-semibold tabular-nums text-green-600 dark:text-green-400">
                  ${{ formatCost(model.actual_cost) }}
                </span>
              </div>
              <div class="mt-2 grid grid-cols-3 gap-2 pl-4">
                <div class="min-w-0">
                  <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('dashboard.requests') }}</span>
                  <span class="mt-0.5 block truncate text-xs font-medium tabular-nums text-gray-700 dark:text-gray-300">{{ formatNumber(model.requests) }}</span>
                </div>
                <div class="min-w-0">
                  <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('dashboard.tokens') }}</span>
                  <span class="mt-0.5 block truncate text-xs font-medium tabular-nums text-gray-700 dark:text-gray-300">{{ formatTokens(model.total_tokens) }}</span>
                </div>
                <div class="min-w-0 text-right">
                  <span class="block text-[10px] leading-tight text-gray-400 dark:text-gray-500">{{ t('dashboard.standard') }}</span>
                  <span class="mt-0.5 block truncate text-xs tabular-nums text-gray-500 dark:text-gray-400">${{ formatCost(model.cost) }}</span>
                </div>
              </div>
            </div>
          </div>
          <!-- Desktop table -->
          <div class="hidden max-h-48 w-full min-w-0 flex-1 overflow-auto sm:block">
            <table class="w-full text-xs">
              <thead>
                <tr class="text-gray-500 dark:text-gray-400">
                  <th class="pb-2 pr-2 text-left">{{ t('dashboard.model') }}</th>
                  <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('dashboard.requests') }}</th>
                  <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('dashboard.tokens') }}</th>
                  <th class="whitespace-nowrap px-1.5 pb-2 text-right">{{ t('dashboard.actual') }}</th>
                  <th class="whitespace-nowrap pl-1.5 pb-2 text-right">{{ t('dashboard.standard') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="model in models" :key="model.model" class="border-t border-gray-100 dark:border-dark-700">
                  <td class="max-w-[120px] truncate py-1.5 pr-2 font-medium text-gray-900 dark:text-white" :title="model.model">{{ model.model }}</td>
                  <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-gray-600 dark:text-gray-400">{{ formatNumber(model.requests) }}</td>
                  <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-gray-600 dark:text-gray-400">{{ formatTokens(model.total_tokens) }}</td>
                  <td class="whitespace-nowrap px-1.5 py-1.5 text-right tabular-nums text-green-600 dark:text-green-400">${{ formatCost(model.actual_cost) }}</td>
                  <td class="whitespace-nowrap pl-1.5 py-1.5 text-right tabular-nums text-gray-400 dark:text-gray-500">${{ formatCost(model.cost) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <!-- Token Usage Trend Chart -->
      <TokenUsageTrend :trend-data="trend" :loading="loading" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import DateRangePicker from '@/components/common/DateRangePicker.vue'
import Select from '@/components/common/Select.vue'
import { Doughnut } from 'vue-chartjs'
import TokenUsageTrend from '@/components/charts/TokenUsageTrend.vue'
import type { TrendDataPoint, ModelStat } from '@/types'
import { formatCostFixed as formatCost, formatNumberLocaleString as formatNumber, formatTokensK as formatTokens } from '@/utils/format'
import { Chart as ChartJS, CategoryScale, LinearScale, PointElement, LineElement, ArcElement, Title, Tooltip, Legend, Filler } from 'chart.js'
ChartJS.register(CategoryScale, LinearScale, PointElement, LineElement, ArcElement, Title, Tooltip, Legend, Filler)

const props = defineProps<{ loading: boolean, startDate: string, endDate: string, granularity: string, trend: TrendDataPoint[], models: ModelStat[] }>()
defineEmits(['update:startDate', 'update:endDate', 'update:granularity', 'dateRangeChange', 'granularityChange', 'refresh'])
const { t } = useI18n()

const chartColors = ['#3b82f6', '#10b981', '#f59e0b', '#ef4444', '#8b5cf6', '#ec4899', '#06b6d4', '#84cc16']

const modelData = computed(() => !props.models?.length ? null : {
  labels: props.models.map((m: ModelStat) => m.model),
  datasets: [{
    data: props.models.map((m: ModelStat) => m.total_tokens),
    backgroundColor: chartColors
  }]
})

const doughnutOptions = {
  responsive: true,
  maintainAspectRatio: false,
  plugins: {
    legend: { display: false },
    tooltip: {
      callbacks: {
        label: (context: any) => `${context.label}: ${formatTokens(context.parsed)} tokens`
      }
    }
  }
}
</script>
