<template>
  <AppLayout>
    <div class="space-y-6">
      <div v-if="loading" class="flex items-center justify-center py-12"><LoadingSpinner /></div>
      <template v-else-if="stats">
        <UserDashboardStats :stats="stats" :balance="user?.balance || 0" :is-simple="authStore.isSimpleMode" :platform-quotas="platformQuotas" />
        <UserDashboardCharts
          :start-date="dates.startDate"
          :end-date="dates.endDate"
          :as-of="asOf"
          v-model:granularity="granularity"
          :loading="loadingCharts"
          :trend="trendData"
          :models="modelStats"
          @dateRangeChange="onDateRangeChange"
          @granularityChange="loadCharts"
          @refresh="refreshAll"
        />
        <div class="grid grid-cols-1 gap-6 lg:grid-cols-3">
          <div class="lg:col-span-2"><UserDashboardRecentUsage :data="recentUsage" :loading="loadingUsage" :range="rangeParams" /></div>
          <div class="lg:col-span-1"><UserDashboardQuickActions /></div>
        </div>
      </template>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { ref, computed, onMounted } from 'vue'; import { useAuthStore } from '@/stores/auth'; import { usageAPI, type UserDashboardStats as UserStatsType } from '@/api/usage'
import AppLayout from '@/components/layout/AppLayout.vue'; import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import UserDashboardStats from '@/components/user/dashboard/UserDashboardStats.vue'; import UserDashboardCharts from '@/components/user/dashboard/UserDashboardCharts.vue'
import UserDashboardRecentUsage from '@/components/user/dashboard/UserDashboardRecentUsage.vue'; import UserDashboardQuickActions from '@/components/user/dashboard/UserDashboardQuickActions.vue'
import type { UsageLog, TrendDataPoint, ModelStat, PlatformQuotaItem } from '@/types'
import { getMyPlatformQuotas } from '@/api/user'
import { formatDateLocalInput } from '@/utils/format'
import { useUsageRange, type UsageRangeSelection } from '@/composables/useUsageRange'

const authStore = useAuthStore(); const user = computed(() => authStore.user)
const stats = ref<UserStatsType | null>(null); const loading = ref(false); const loadingUsage = ref(false); const loadingCharts = ref(false)
const trendData = ref<TrendDataPoint[]>([]); const modelStats = ref<ModelStat[]>([]); const recentUsage = ref<UsageLog[]>([])
const platformQuotas = ref<PlatformQuotaItem[] | null>(null)

const today = new Date()
const start = new Date(today)
start.setDate(start.getDate() - 6)
const { asOf, dates, rangeParams, select, refresh } = useUsageRange({
  startDate: formatDateLocalInput(start), endDate: formatDateLocalInput(today)
})
const granularity = ref<'day' | 'hour'>('day')

const loadStats = async () => { loading.value = true; try { await authStore.refreshUser(); stats.value = await usageAPI.getDashboardStats() } catch (error) { console.error('Failed to load dashboard stats:', error) } finally { loading.value = false } }
let chartSeq = 0
let recentSeq = 0
const loadCharts = async () => {
  const seq = ++chartSeq
  loadingCharts.value = true
  try {
    const [trend, models] = await Promise.all([
      usageAPI.getDashboardTrend({ ...rangeParams.value, granularity: granularity.value }),
      usageAPI.getDashboardModels(rangeParams.value),
    ])
    if (seq !== chartSeq) return
    trendData.value = trend.trend || []
    modelStats.value = models.models || []
  } catch (error) {
    if (seq !== chartSeq) return
    trendData.value = []
    modelStats.value = []
    console.error('Failed to load charts:', error)
  } finally {
    if (seq === chartSeq) loadingCharts.value = false
  }
}
const loadRecent = async () => {
  const seq = ++recentSeq
  loadingUsage.value = true
  try {
    const res = await usageAPI.query({ ...rangeParams.value, page: 1, page_size: 5 })
    if (seq === recentSeq) recentUsage.value = res.items.slice(0, 5)
  } catch (error) {
    if (seq !== recentSeq) return
    recentUsage.value = []
    console.error('Failed to load recent usage:', error)
  } finally {
    if (seq === recentSeq) loadingUsage.value = false
  }
}
const onDateRangeChange = (range: UsageRangeSelection) => {
  select(range)
  if (asOf.value) granularity.value = 'hour'
  void loadCharts()
  void loadRecent()
}
const loadPlatformQuotas = async () => { try { const data = await getMyPlatformQuotas(); platformQuotas.value = data.platform_quotas ?? [] } catch (error) { console.warn('Failed to load platform quotas:', error); platformQuotas.value = [] } }
const refreshAll = () => { refresh(); loadStats(); loadCharts(); loadRecent(); loadPlatformQuotas() }

onMounted(() => { refreshAll() })
</script>
