<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.poolInspector.title')"
    width="wide"
    close-on-click-outside
    @close="handleClose"
  >
    <div class="space-y-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="text-sm text-gray-600 dark:text-dark-300">
          {{ t('admin.accounts.poolInspector.hint', { limit: PROXY_ACCOUNT_WARN_THRESHOLD }) }}
        </div>
        <button class="btn btn-secondary px-3" type="button" :disabled="loading" @click="load">
          <Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />
          <span class="ml-1">{{ t('admin.accounts.poolInspector.refresh') }}</span>
        </button>
      </div>

      <div class="flex flex-wrap items-center gap-2">
        <label class="text-xs text-gray-500 dark:text-dark-400" for="pool-inspector-proxy-filter">
          {{ t('admin.accounts.poolInspector.filterLabel') }}
        </label>
        <select
          id="pool-inspector-proxy-filter"
          v-model="proxyFilter"
          class="rounded-lg border border-gray-300 bg-white px-2 py-1 text-sm text-gray-700 dark:border-dark-600 dark:bg-dark-700 dark:text-gray-200"
        >
          <option value="all">{{ t('admin.accounts.poolInspector.filterAll') }}</option>
          <option v-for="group in poolGroups" :key="group.key" :value="group.key">
            {{ group.name }} · {{ group.endpoint }} ({{ group.count }})
          </option>
        </select>
      </div>

      <div class="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <div class="rounded-lg border border-gray-200 p-3 dark:border-dark-700">
          <div class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.accounts.poolInspector.proxyCount') }}</div>
          <div class="mt-1 text-lg font-semibold text-gray-900 dark:text-white">{{ proxies.length }}</div>
        </div>
        <div class="rounded-lg border border-gray-200 p-3 dark:border-dark-700">
          <div class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.accounts.poolInspector.boundAccounts') }}</div>
          <div class="mt-1 text-lg font-semibold text-gray-900 dark:text-white">{{ boundAccountCount }}</div>
        </div>
        <div class="rounded-lg border border-gray-200 p-3 dark:border-dark-700">
          <div class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.accounts.poolInspector.overLimitProxies') }}</div>
          <div
            class="mt-1 text-lg font-semibold"
            :class="overLimitProxies.length ? 'text-amber-600 dark:text-amber-400' : 'text-gray-900 dark:text-white'"
          >
            {{ overLimitProxies.length }}
          </div>
        </div>
        <div class="rounded-lg border border-gray-200 p-3 dark:border-dark-700">
          <div class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.accounts.poolInspector.unboundAccounts') }}</div>
          <div
            class="mt-1 text-lg font-semibold"
            :class="unboundAccounts.length ? 'text-amber-600 dark:text-amber-400' : 'text-gray-900 dark:text-white'"
          >
            {{ unboundAccounts.length }}
          </div>
        </div>
      </div>

      <div v-if="errorMessage" class="rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-600 dark:border-red-800 dark:bg-red-900/20 dark:text-red-400">
        {{ errorMessage }}
      </div>

      <div v-if="loading && !proxies.length" class="py-6 text-center text-sm text-gray-500 dark:text-dark-400">
        {{ t('common.loading') }}
      </div>

      <div v-else class="max-h-[55vh] space-y-3 overflow-y-auto pr-1">
        <div v-if="!visibleGroups.length" class="py-6 text-center text-sm text-gray-500 dark:text-dark-400">
          {{ t('admin.accounts.poolInspector.empty') }}
        </div>


        <div
          v-for="group in visibleGroups"
          :key="group.key"
          :data-testid="`pool-group-${group.key}`"
          class="rounded-lg border p-3 dark:border-dark-700"
          :class="group.overLimit
            ? 'border-amber-300 bg-amber-50/60 dark:border-amber-700/60 dark:bg-amber-900/10'
            : 'border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800'"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex min-w-0 flex-wrap items-center gap-2">
              <span class="truncate text-sm font-medium text-gray-900 dark:text-white">{{ group.name }}</span>
              <span class="font-mono text-xs text-gray-500 dark:text-dark-400">{{ group.endpoint }}</span>
              <span
                v-if="group.countryCode"
                class="rounded bg-gray-100 px-1.5 py-0.5 text-[11px] text-gray-600 dark:bg-dark-700 dark:text-dark-300"
              >
                {{ group.countryCode }}
              </span>
              <span
                class="rounded px-1.5 py-0.5 text-[11px] font-medium"
                :class="group.statusClass"
              >
                {{ group.statusLabel }}
              </span>
            </div>
            <div class="flex items-center gap-2">
              <span
                class="rounded-full px-2 py-0.5 text-xs font-medium"
                :class="group.overLimit
                  ? 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200'
                  : 'bg-emerald-100 text-emerald-800 dark:bg-emerald-900/40 dark:text-emerald-200'"
              >
                {{ t('admin.accounts.poolInspector.accountCountBadge', { count: group.count, limit: PROXY_ACCOUNT_WARN_THRESHOLD }) }}
              </span>
            </div>
          </div>

          <div v-if="group.accounts.length" class="mt-2 flex flex-wrap gap-1.5">
            <span
              v-for="acc in group.accounts"
              :key="acc.id"
              class="inline-flex max-w-full items-center gap-1 rounded border border-gray-200 bg-gray-50 px-1.5 py-0.5 text-xs text-gray-700 dark:border-dark-600 dark:bg-dark-700 dark:text-dark-200"
              :title="accountTitle(acc)"
            >
              <span class="h-1.5 w-1.5 shrink-0 rounded-full" :class="accountDotClass(acc)" />
              <span class="truncate">{{ acc.name }}</span>
              <span v-if="accountPlan(acc)" class="text-[11px] text-gray-500 dark:text-dark-400">{{ accountPlan(acc) }}</span>
            </span>
          </div>
          <div v-else class="mt-2 text-xs text-gray-400 dark:text-dark-500">
            {{ t('admin.accounts.poolInspector.noAccountOnProxy') }}
          </div>
        </div>
      </div>
    </div>

    <template #footer>
      <div class="flex justify-end">
        <button class="btn btn-secondary" type="button" @click="handleClose">{{ t('common.close') }}</button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { adminAPI } from '@/api/admin'
import type { AccountListItem, Proxy } from '@/types'

/** 每张出口 IP 建议承载的账号上限，超过时在号池检查里高亮提示 */
const PROXY_ACCOUNT_WARN_THRESHOLD = 5
/** 号池检查一次拉取的账号数量上限（号池规模通常很小） */
const POOL_FETCH_PAGE_SIZE = 500

interface Props {
  show: boolean
}

interface Emits {
  (e: 'close'): void
}

interface PoolGroup {
  key: string
  name: string
  endpoint: string
  countryCode: string
  statusLabel: string
  statusClass: string
  overLimit: boolean
  count: number
  accounts: AccountListItem[]
}

const props = defineProps<Props>()
const emit = defineEmits<Emits>()
const { t } = useI18n()

const loading = ref(false)
const errorMessage = ref('')
const proxies = ref<Proxy[]>([])
const accounts = ref<AccountListItem[]>([])
const proxyFilter = ref('all')

const endpointOf = (proxy: Proxy): string => `${proxy.host}:${proxy.port}`

const proxyStatusLabel = (proxy: Proxy): string => {
  if (proxy.status === 'active') return t('admin.accounts.poolInspector.proxyActive')
  if (proxy.status === 'expired') return t('admin.accounts.poolInspector.proxyExpired')
  return t('admin.accounts.poolInspector.proxyInactive')
}

const proxyStatusClass = (proxy: Proxy): string => {
  if (proxy.status === 'active') return 'bg-emerald-100 text-emerald-800 dark:bg-emerald-900/40 dark:text-emerald-200'
  if (proxy.status === 'expired') return 'bg-red-100 text-red-800 dark:bg-red-900/40 dark:text-red-200'
  return 'bg-gray-100 text-gray-700 dark:bg-dark-700 dark:text-dark-200'
}

const accountsByProxyId = computed(() => {
  const map = new Map<number, AccountListItem[]>()
  for (const acc of accounts.value) {
    if (acc.proxy_id == null) continue
    const list = map.get(acc.proxy_id)
    if (list) list.push(acc)
    else map.set(acc.proxy_id, [acc])
  }
  return map
})

const unboundAccounts = computed(() => accounts.value.filter((acc) => acc.proxy_id == null))

const poolGroups = computed<PoolGroup[]>(() => {
  const groups: PoolGroup[] = proxies.value
    .map((proxy) => {
      const bound = accountsByProxyId.value.get(proxy.id) || []
      const count = proxy.account_count ?? bound.length
      return {
        key: `proxy-${proxy.id}`,
        name: proxy.name,
        endpoint: endpointOf(proxy),
        countryCode: proxy.country_code || '',
        statusLabel: proxyStatusLabel(proxy),
        statusClass: proxyStatusClass(proxy),
        overLimit: count > PROXY_ACCOUNT_WARN_THRESHOLD,
        count,
        accounts: bound
      }
    })
    .sort((a, b) => b.count - a.count)

  if (unboundAccounts.value.length) {
    groups.push({
      key: 'proxy-none',
      name: t('admin.accounts.poolInspector.unboundGroup'),
      endpoint: '-',
      countryCode: '',
      statusLabel: t('admin.accounts.poolInspector.proxyInactive'),
      statusClass: 'bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200',
      overLimit: false,
      count: unboundAccounts.value.length,
      accounts: unboundAccounts.value
    })
  }
  return groups
})

const visibleGroups = computed<PoolGroup[]>(() => {
  if (proxyFilter.value === 'all') return poolGroups.value
  return poolGroups.value.filter((group) => group.key === proxyFilter.value)
})

const overLimitProxies = computed(() => poolGroups.value.filter((g) => g.overLimit))

const boundAccountCount = computed(() => accounts.value.filter((acc) => acc.proxy_id != null).length)

const accountPlan = (acc: AccountListItem): string => {
  const plan = (acc.credentials as Record<string, unknown> | undefined)?.plan_type
  return typeof plan === 'string' ? plan : ''
}

const accountDotClass = (acc: AccountListItem): string => {
  const now = Date.now()
  const rateLimitReset = acc.rate_limit_reset_at ? new Date(acc.rate_limit_reset_at).getTime() : Number.NaN
  const tempUnsched = acc.temp_unschedulable_until ? new Date(acc.temp_unschedulable_until).getTime() : Number.NaN
  if (acc.status !== 'active') return 'bg-red-500'
  if (Number.isFinite(rateLimitReset) && rateLimitReset > now) return 'bg-amber-500'
  if (Number.isFinite(tempUnsched) && tempUnsched > now) return 'bg-amber-500'
  if (!acc.schedulable) return 'bg-gray-400'
  return 'bg-emerald-500'
}

const accountTitle = (acc: AccountListItem): string => {
  const parts = [acc.name, acc.status, acc.schedulable ? 'schedulable' : 'unschedulable']
  const plan = accountPlan(acc)
  if (plan) parts.push(`plan=${plan}`)
  const expiresAt = (acc.credentials as Record<string, unknown> | undefined)?.expires_at
  if (typeof expiresAt === 'string' && expiresAt) parts.push(`token_exp=${expiresAt}`)
  return parts.join(' · ')
}

const load = async () => {
  loading.value = true
  errorMessage.value = ''
  try {
    const [proxyList, accountPage] = await Promise.all([
      adminAPI.proxies.getAllWithCount(),
      adminAPI.accounts.list(1, POOL_FETCH_PAGE_SIZE, {})
    ])
    proxies.value = proxyList
    accounts.value = accountPage.items || []
  } catch (error: unknown) {
    errorMessage.value = error instanceof Error ? error.message : String(error)
  } finally {
    loading.value = false
  }
}

watch(
  () => props.show,
  (open) => {
    if (open) void load()
  }
)

const handleClose = () => {
  emit('close')
}
</script>
