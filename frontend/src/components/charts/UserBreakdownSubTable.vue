<template>
  <div class="border-t border-gray-100 bg-gray-50/70 dark:border-dark-700/80 dark:bg-dark-700/30">
    <div v-if="loading" class="flex items-center justify-center py-3">
      <LoadingSpinner />
    </div>
    <div v-else-if="items.length === 0" class="py-2 text-center text-xs text-gray-400">
      {{ t('admin.dashboard.noDataAvailable') }}
    </div>
    <template v-else>
      <!-- Mobile stacked sub-rows -->
      <div class="divide-y divide-gray-200/60 dark:divide-dark-700/70 sm:hidden">
        <div
          v-for="user in items"
          :key="`mobile-sub-${user.user_id}`"
          class="px-3 py-2 text-[11px]"
        >
          <div class="flex items-center justify-between gap-2">
            <span class="min-w-0 truncate font-medium text-gray-700 dark:text-gray-200" :title="user.email">
              {{ user.email || `User #${user.user_id}` }}
            </span>
            <span class="shrink-0 font-semibold tabular-nums text-green-600 dark:text-green-400">
              ${{ formatCost(user.actual_cost) }}
            </span>
          </div>
          <div class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5 tabular-nums text-gray-500 dark:text-gray-400">
            <span>{{ t('admin.dashboard.requests') }} {{ user.requests.toLocaleString() }}</span>
            <span>{{ t('admin.dashboard.tokens') }} {{ formatTokens(user.total_tokens) }}</span>
            <span v-if="showAccountCost" class="text-orange-500 dark:text-orange-400">
              {{ t('admin.dashboard.accountCost') }} ${{ formatCost(user.account_cost) }}
            </span>
            <span class="text-gray-400 dark:text-gray-500">
              {{ t('admin.dashboard.standard') }} ${{ formatCost(user.cost) }}
            </span>
          </div>
        </div>
      </div>
      <!-- Desktop sub-table -->
      <table class="hidden w-full text-xs sm:table">
        <tbody>
          <tr
            v-for="user in items"
            :key="user.user_id"
            class="border-t border-gray-100/50 dark:border-dark-700/50"
          >
            <td class="max-w-[140px] truncate py-1 pl-6 pr-2 text-gray-600 dark:text-gray-300" :title="user.email">
              {{ user.email || `User #${user.user_id}` }}
            </td>
            <td class="whitespace-nowrap px-1.5 py-1 text-right tabular-nums text-gray-500 dark:text-gray-400">
              {{ user.requests.toLocaleString() }}
            </td>
            <td class="whitespace-nowrap px-1.5 py-1 text-right tabular-nums text-gray-500 dark:text-gray-400">
              {{ formatTokens(user.total_tokens) }}
            </td>
            <td class="whitespace-nowrap px-1.5 py-1 text-right tabular-nums text-green-600 dark:text-green-400">
              ${{ formatCost(user.actual_cost) }}
            </td>
            <td v-if="showAccountCost" class="whitespace-nowrap px-1.5 py-1 text-right tabular-nums text-orange-500 dark:text-orange-400">
              ${{ formatCost(user.account_cost) }}
            </td>
            <td class="whitespace-nowrap pl-1.5 pr-1 py-1 text-right tabular-nums text-gray-400 dark:text-gray-500">
              ${{ formatCost(user.cost) }}
            </td>
          </tr>
        </tbody>
      </table>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import type { UserBreakdownItem } from '@/types'

const { t } = useI18n()

const props = withDefaults(defineProps<{
  items: UserBreakdownItem[]
  loading?: boolean
  showAccountCost?: boolean
}>(), {
  loading: false,
  showAccountCost: true,
})

const showAccountCost = computed(() => props.showAccountCost)

const formatTokens = (value: number): string => {
  if (value >= 1_000_000_000) return `${(value / 1_000_000_000).toFixed(2)}B`
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(2)}M`
  if (value >= 1_000) return `${(value / 1_000).toFixed(2)}K`
  return value.toLocaleString()
}

const formatCost = (value: number | undefined | null): string => {
  if (value == null) return '0.0000'
  if (value >= 1000) return (value / 1000).toFixed(2) + 'K'
  if (value >= 1) return value.toFixed(2)
  if (value >= 0.01) return value.toFixed(3)
  return value.toFixed(4)
}
</script>
