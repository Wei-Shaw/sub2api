<template>
  <div data-test="zhipu-reset-cards" class="space-y-1">
    <div class="flex flex-wrap items-center gap-1.5">
      <button
        v-if="summary"
        type="button"
        data-test="zhipu-reset-cards-chip"
        class="inline-flex items-center gap-1 rounded bg-gray-100 px-1.5 py-0.5 text-[10px] leading-4 text-gray-600 tabular-nums transition-colors hover:bg-gray-200 disabled:cursor-not-allowed disabled:opacity-50 dark:bg-dark-800 dark:text-gray-300 dark:hover:bg-dark-700"
        :disabled="resetting || busy"
        :aria-label="t('admin.accounts.cnProviders.resetCards')"
        :title="t('admin.accounts.cnProviders.resetCardsRefreshTooltip')"
        @click="handleRefreshCards"
      >
        <svg
          v-if="localRefreshing"
          class="h-2.5 w-2.5 animate-spin"
          fill="none"
          stroke="currentColor"
          viewBox="0 0 24 24"
        >
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            stroke-width="2"
            d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
          />
        </svg>
        <span data-test="zhipu-reset-cards-week" :title="chipTitle('WEEK')">
          {{ t('admin.accounts.cnProviders.weekCards', { count: summary.weekCount }) }}
        </span>
        <span aria-hidden="true">·</span>
        <span data-test="zhipu-reset-cards-5h" :title="chipTitle('FIVE_HOUR')">
          {{ t('admin.accounts.cnProviders.fiveHourCards', { count: summary.fiveHourCount }) }}
        </span>
      </button>
      <button
        v-else
        type="button"
        data-test="zhipu-reset-cards-unknown"
        class="inline-flex items-center gap-1 rounded bg-gray-100 px-1.5 py-0.5 text-[10px] leading-4 text-gray-500 transition-colors hover:bg-gray-200 disabled:cursor-not-allowed disabled:opacity-50 dark:bg-dark-800 dark:text-gray-400 dark:hover:bg-dark-700"
        :disabled="resetting || busy"
        :title="t('admin.accounts.cnProviders.resetCardsRefresh')"
        @click="handleRefreshCards"
      >
        <svg
          v-if="localRefreshing"
          class="h-2.5 w-2.5 animate-spin"
          fill="none"
          stroke="currentColor"
          viewBox="0 0 24 24"
        >
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            stroke-width="2"
            d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
          />
        </svg>
        {{ t('admin.accounts.cnProviders.resetCards') }} --
      </button>

      <button
        v-for="option in resetOptions"
        :key="option.type"
        type="button"
        :data-test="`zhipu-reset-${option.type === 'WEEK' ? 'week' : '5h'}`"
        class="inline-flex items-center gap-0.5 whitespace-nowrap rounded px-1.5 py-0.5 text-[10px] font-medium leading-4 text-orange-600 transition-colors hover:bg-orange-50 disabled:cursor-not-allowed disabled:opacity-50 dark:text-orange-400 dark:hover:bg-orange-900/30"
        :disabled="resetting || busy || option.idle"
        :title="option.title"
        @click="openConfirm(option.type)"
      >
        <svg
          class="h-2.5 w-2.5"
          :class="{ 'animate-spin': resetting && pendingType === option.type }"
          fill="none"
          stroke="currentColor"
          viewBox="0 0 24 24"
        >
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            stroke-width="2"
            d="M20 12a8 8 0 11-2.343-5.657L20 8m0 0V4m0 4h-4"
          />
        </svg>
        {{ option.label }}
      </button>
    </div>

    <div
      v-if="autoResetEnabled"
      data-test="zhipu-auto-reset-state"
      class="flex flex-wrap items-center gap-1 text-[10px] leading-4"
    >
      <span
        class="inline-flex items-center rounded px-1.5 py-0.5 font-medium"
        :class="autoResetBadgeClass"
      >
        {{ autoResetBadgeLabel }}
        <span v-if="autoResetState?.trigger_window" class="ml-1 tabular-nums">
          {{ autoResetState.trigger_window }}
        </span>
      </span>
      <span v-if="autoResetState?.checked_at" class="text-gray-500 dark:text-gray-400 tabular-nums">
        {{ formatExpire(autoResetState.checked_at, 'short') }}
      </span>
      <span
        v-if="autoResetState?.error_code"
        class="max-w-full truncate text-red-600 dark:text-red-400"
        :title="autoResetState.error_code"
      >
        {{ autoResetState.error_code }}
      </span>
    </div>

    <div v-if="primaryResetCard" class="space-y-1">
      <div class="flex flex-wrap items-center gap-1">
        <span
          data-test="zhipu-reset-cards-expire"
          class="inline-flex max-w-full items-center rounded px-1.5 py-0.5 text-[10px] leading-4 tabular-nums"
          :class="
            isExpiringSoon(primaryResetCard.expireTime)
              ? 'bg-red-50 text-red-700 dark:bg-red-900/30 dark:text-red-300'
              : 'bg-gray-100 text-gray-600 dark:bg-dark-800 dark:text-gray-300'
          "
          :title="formatCardTooltip(primaryResetCard)"
        >
          {{ formatPrimaryExpiry(primaryResetCard) }}
        </span>
        <button
          v-if="hiddenResetCardCount > 0"
          type="button"
          data-test="zhipu-reset-expiry-toggle"
          class="inline-flex items-center rounded-full bg-gray-100 px-1.5 py-0.5 text-[10px] font-medium leading-4 text-gray-600 transition-colors hover:bg-gray-200 dark:bg-dark-800 dark:text-gray-300 dark:hover:bg-dark-700"
          :aria-expanded="showExpiryDetails"
          :aria-label="expiryToggleLabel"
          :title="expiryToggleTitle"
          @click="toggleExpiryDetails"
        >
          +{{ hiddenResetCardCount }}
        </button>
      </div>

      <div
        v-if="showExpiryDetails && sortedResetCards.length > 1"
        data-test="zhipu-reset-expiry-details"
        class="inline-grid max-w-full gap-0.5 rounded border border-gray-200 bg-white px-1.5 py-1 text-[10px] leading-4 text-gray-600 shadow-sm dark:border-dark-700 dark:bg-dark-900 dark:text-gray-300"
      >
        <span class="sr-only">{{ t('admin.accounts.cnProviders.resetCardsExpiryDetails') }}</span>
        <span
          v-for="item in sortedResetCards"
          :key="item.key"
          class="flex min-w-0 items-center gap-1 tabular-nums"
          :class="isExpiringSoon(item.expireTime) ? 'text-red-600 dark:text-red-400' : ''"
          :title="formatCardTooltip(item)"
        >
          <span
            class="h-1 w-1 shrink-0 rounded-full"
            :class="
              isExpiringSoon(item.expireTime)
                ? 'bg-red-500 dark:bg-red-400'
                : item.type === 'WEEK'
                  ? 'bg-emerald-500 dark:bg-emerald-400'
                  : 'bg-indigo-500 dark:bg-indigo-400'
            "
          />
          <span class="truncate">{{ formatCardItem(item) }}</span>
        </span>
      </div>
    </div>

    <div
      v-if="error"
      data-test="zhipu-reset-error"
      class="truncate text-[10px] leading-4 text-red-600 dark:text-red-400"
      :title="error"
    >
      {{ error.length > 80 ? `${error.slice(0, 80)}...` : error }}
    </div>
    <div
      v-else-if="warning"
      data-test="zhipu-reset-warning"
      class="text-[10px] leading-4 text-amber-600 dark:text-amber-400"
    >
      {{ warning }}
    </div>
    <div
      v-else-if="message"
      data-test="zhipu-reset-success"
      class="text-[10px] leading-4 text-emerald-600 dark:text-emerald-400"
    >
      {{ message }}
    </div>

    <ConfirmDialog
      :show="showConfirm"
      :title="confirmTitle"
      :message="confirmMessage"
      :confirm-text="t('admin.accounts.cnProviders.reset')"
      :cancel-text="t('common.cancel')"
      danger
      @confirm="confirmReset"
      @cancel="showConfirm = false"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type {
  CNQuotaTier,
  ZhipuResetCards,
  ZhipuResetCardUseResult,
  ZhipuResetType
} from '@/api/admin/cnProviders'
import type { Account } from '@/types'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'

const props = withDefaults(
  defineProps<{
    account: Account
    /** Latest card list from a manual refresh or redemption; falls back to account.extra. */
    cards?: ZhipuResetCards | null
    /** Current quota window tiers used to disable redemption when usage is 0. */
    tiers?: CNQuotaTier[] | null
    /** True while the parent quota cell is executing a refresh. */
    refreshing?: boolean
  }>(),
  { cards: null, tiers: null, refreshing: false }
)

const emit = defineEmits<{
  used: [result: ZhipuResetCardUseResult]
  'cards-refreshed': [cards: ZhipuResetCards]
}>()

const { t } = useI18n()

const resetting = ref(false)
const localRefreshing = ref(false)
const localCards = ref<ZhipuResetCards | null>(null)
const showConfirm = ref(false)
const showExpiryDetails = ref(false)
const pendingType = ref<ZhipuResetType>('WEEK')
const error = ref<string | null>(null)
const warning = ref<string | null>(null)
const message = ref<string | null>(null)
let refreshGeneration = 0

interface ResetCardItem {
  key: string
  type: ZhipuResetType
  expireTime: string
}

interface CardSummary {
  weekCount: number
  fiveHourCount: number
  weekExpireAt: string
  fiveHourExpireAt: string
  items: ResetCardItem[]
}

const BEIJING_TIME_RE = /^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})(?::(\d{2}))?$/
const EXPIRING_SOON_MS = 24 * 60 * 60 * 1000

const expireTimestamp = (raw: string): number => {
  const value = raw.trim()
  if (!value) return Number.POSITIVE_INFINITY
  const match = BEIJING_TIME_RE.exec(value)
  const ts = match
    ? Date.parse(`${match[1]}-${match[2]}-${match[3]}T${match[4]}:${match[5]}:${match[6] ?? '00'}+08:00`)
    : Date.parse(value)
  return Number.isNaN(ts) ? Number.POSITIVE_INFINITY : ts
}

const compareCards = (a: ResetCardItem, b: ResetCardItem): number => {
  const diff = expireTimestamp(a.expireTime) - expireTimestamp(b.expireTime)
  if (diff !== 0) return diff
  if (a.type !== b.type) return a.type === 'WEEK' ? -1 : 1
  return a.expireTime.localeCompare(b.expireTime)
}

const formatExpire = (raw: string, style: 'short' | 'full'): string => {
  const value = raw.trim()
  if (!value) return t('admin.accounts.cnProviders.resetExpireUnknown')
  const match = BEIJING_TIME_RE.exec(value)
  if (match) {
    const [, year, month, day, hour, minute] = match
    return style === 'short' ? `${month}-${day} ${hour}:${minute}` : `${year}-${month}-${day} ${hour}:${minute}`
  }
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return value
  const options: Intl.DateTimeFormatOptions = { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }
  if (style === 'full') options.year = 'numeric'
  return new Intl.DateTimeFormat(undefined, options).format(date)
}

const isExpiringSoon = (raw: string): boolean => {
  const ts = expireTimestamp(raw)
  return Number.isFinite(ts) && ts - Date.now() <= EXPIRING_SOON_MS
}

const filterUnexpiredSnapshotEntries = (
  raw: unknown,
  type: ZhipuResetType,
  now: number
): ResetCardItem[] => {
  if (!Array.isArray(raw)) return []
  const items: ResetCardItem[] = []
  raw.forEach((entry, index) => {
    if (!entry || typeof entry !== 'object') return
    const rawExpire = (entry as { expire_time?: unknown }).expire_time
    const expireTime = typeof rawExpire === 'string' ? rawExpire.trim() : ''
    const ts = expireTimestamp(expireTime)
    // Drop already-expired entries from cached snapshots while preserving unparseable timestamps.
    if (Number.isFinite(ts) && ts <= now) return
    items.push({ key: `${type}-${expireTime}-${index}`, type, expireTime })
  })
  return items.sort(compareCards)
}

const summaryFromExtra = (): CardSummary | null => {
  const extra = props.account.extra as Record<string, unknown> | undefined
  if (typeof extra?.zhipu_reset_cards_updated_at !== 'string') return null

  const snapshot = extra.zhipu_reset_cards_snapshot as
    | { week_cards?: unknown; five_hour_cards?: unknown }
    | undefined
  if (
    snapshot &&
    typeof snapshot === 'object' &&
    !Array.isArray(snapshot) &&
    (Array.isArray(snapshot.week_cards) || Array.isArray(snapshot.five_hour_cards))
  ) {
    const now = Date.now()
    const weekItems = filterUnexpiredSnapshotEntries(snapshot.week_cards, 'WEEK', now)
    const fiveHourItems = filterUnexpiredSnapshotEntries(snapshot.five_hour_cards, 'FIVE_HOUR', now)
    return {
      weekCount: weekItems.length,
      fiveHourCount: fiveHourItems.length,
      weekExpireAt: weekItems[0]?.expireTime ?? '',
      fiveHourExpireAt: fiveHourItems[0]?.expireTime ?? '',
      items: [...weekItems, ...fiveHourItems].sort(compareCards)
    }
  }

  // Fallback for legacy summary-only snapshots written before zhipu_reset_cards_snapshot existed.
  const count = (countKey: string, availableKey: string) => {
    const value = extra[countKey]
    if (typeof value === 'number' && Number.isFinite(value) && value > 0) return Math.floor(value)
    return extra[availableKey] === true ? 1 : 0
  }
  const text = (key: string) => (typeof extra[key] === 'string' ? (extra[key] as string) : '')
  const weekCount = count('zhipu_week_reset_count', 'zhipu_week_reset_available')
  const fiveHourCount = count('zhipu_5h_reset_count', 'zhipu_5h_reset_available')
  const weekExpireAt = text('zhipu_week_reset_expire_at')
  const fiveHourExpireAt = text('zhipu_5h_reset_expire_at')
  const items: ResetCardItem[] = []
  if (weekCount > 0 && weekExpireAt) {
    items.push({ key: `WEEK-legacy-${weekExpireAt}`, type: 'WEEK', expireTime: weekExpireAt })
  }
  if (fiveHourCount > 0 && fiveHourExpireAt) {
    items.push({ key: `FIVE_HOUR-legacy-${fiveHourExpireAt}`, type: 'FIVE_HOUR', expireTime: fiveHourExpireAt })
  }
  return {
    weekCount,
    fiveHourCount,
    weekExpireAt,
    fiveHourExpireAt,
    items: items.sort(compareCards)
  }
}

const activeCards = computed(() => props.cards ?? localCards.value)

const summary = computed<CardSummary | null>(() => {
  const cards = activeCards.value
  if (!cards) return summaryFromExtra()
  const weekItems: ResetCardItem[] = (cards.week_cards ?? []).map((card, index): ResetCardItem => ({
    key: `WEEK-${card.record_id ?? index}-${card.expire_time ?? ''}`,
    type: 'WEEK',
    expireTime: card.expire_time?.trim() ?? ''
  })).sort(compareCards)
  const fiveHourItems: ResetCardItem[] = (cards.five_hour_cards ?? []).map((card, index): ResetCardItem => ({
    key: `FIVE_HOUR-${card.record_id ?? index}-${card.expire_time ?? ''}`,
    type: 'FIVE_HOUR',
    expireTime: card.expire_time?.trim() ?? ''
  })).sort(compareCards)
  return {
    weekCount: weekItems.length,
    fiveHourCount: fiveHourItems.length,
    weekExpireAt: weekItems[0]?.expireTime ?? '',
    fiveHourExpireAt: fiveHourItems[0]?.expireTime ?? '',
    items: [...weekItems, ...fiveHourItems].sort(compareCards)
  }
})

const sortedResetCards = computed<ResetCardItem[]>(() => summary.value?.items ?? [])
const primaryResetCard = computed<ResetCardItem | null>(() => sortedResetCards.value[0] ?? null)
const hiddenResetCardCount = computed(() => Math.max(sortedResetCards.value.length - 1, 0))
const busy = computed(() => localRefreshing.value || props.refreshing)

type ZhipuAutoResetState = NonNullable<NonNullable<Account['extra']>['zhipu_auto_reset_state']>
const validAutoResetStatuses = new Set([
  'checking',
  'available',
  'resetting',
  'success',
  'no_credit',
  'paused_risk',
  'failed'
])
const autoResetEnabled = computed(() => props.account.extra?.zhipu_auto_reset_enabled === true)
const autoResetState = computed<ZhipuAutoResetState | null>(() => {
  if (!autoResetEnabled.value) return null
  const state = props.account.extra?.zhipu_auto_reset_state
  if (!state || typeof state !== 'object' || !validAutoResetStatuses.has(String(state.status))) {
    return null
  }
  return state
})
const autoResetBadgeLabel = computed(() => {
  const status = autoResetState.value?.status
  const keyByStatus: Record<string, string> = {
    checking: 'checking',
    available: 'available',
    resetting: 'resetting',
    success: 'success',
    no_credit: 'noCredit',
    paused_risk: 'pausedRisk',
    failed: 'failed'
  }
  const key = status ? keyByStatus[status] : 'enabled'
  return t(`admin.accounts.cnProviders.zhipuAutoReset.status.${key}`)
})
const autoResetBadgeClass = computed(() => {
  switch (autoResetState.value?.status) {
    case 'available':
      return 'bg-blue-50 text-blue-700 dark:bg-blue-900/30 dark:text-blue-300'
    case 'success':
      return 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300'
    case 'resetting':
      return 'bg-orange-50 text-orange-700 dark:bg-orange-900/30 dark:text-orange-300'
    case 'paused_risk':
      return 'bg-amber-50 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'
    case 'no_credit':
    case 'failed':
      return 'bg-red-50 text-red-700 dark:bg-red-900/30 dark:text-red-300'
    default:
      return 'bg-gray-100 text-gray-600 dark:bg-dark-800 dark:text-gray-300'
  }
})

watch(
  () => props.cards,
  (next) => {
    if (next) localCards.value = null
  }
)

watch(
  () => (props.account.extra as Record<string, unknown> | undefined)?.zhipu_reset_cards_updated_at,
  () => {
    localCards.value = null
  }
)

watch(
  () => props.account.id,
  () => {
    refreshGeneration++
    localCards.value = null
    localRefreshing.value = false
    error.value = null
    warning.value = null
    message.value = null
    showConfirm.value = false
    showExpiryDetails.value = false
    resetting.value = false
  }
)

watch(hiddenResetCardCount, (count) => {
  if (count <= 0) showExpiryDetails.value = false
})

const countOf = (type: ZhipuResetType) =>
  (type === 'WEEK' ? summary.value?.weekCount : summary.value?.fiveHourCount) ?? 0

const expireOf = (type: ZhipuResetType) =>
  (type === 'WEEK' ? summary.value?.weekExpireAt : summary.value?.fiveHourExpireAt) ?? ''

const cardName = (type: ZhipuResetType) =>
  type === 'WEEK' ? t('admin.accounts.cnProviders.cardWeek') : t('admin.accounts.cnProviders.card5h')

const windowName = (type: ZhipuResetType) =>
  type === 'WEEK'
    ? t('admin.accounts.cnProviders.resetWindowWeek')
    : t('admin.accounts.cnProviders.resetWindow5h')

const chipTitle = (type: ZhipuResetType) => {
  if (countOf(type) <= 0) return cardName(type)
  return `${cardName(type)} · ${t('admin.accounts.cnProviders.resetExpire', { time: formatExpire(expireOf(type), 'full') })}`
}

const formatPrimaryExpiry = (item: ResetCardItem) =>
  t('admin.accounts.cnProviders.resetCardPrimaryExpire', {
    card: cardName(item.type),
    time: formatExpire(item.expireTime, 'short')
  })

const formatCardItem = (item: ResetCardItem) =>
  t('admin.accounts.cnProviders.resetCardItem', {
    card: cardName(item.type),
    time: formatExpire(item.expireTime, 'short')
  })

const formatCardTooltip = (item: ResetCardItem) =>
  `${cardName(item.type)} · ${t('admin.accounts.cnProviders.resetExpire', { time: formatExpire(item.expireTime, 'full') })}`

const expiryToggleLabel = computed(() =>
  showExpiryDetails.value
    ? t('admin.accounts.cnProviders.collapseResetCards')
    : t('admin.accounts.cnProviders.expandResetCards', { count: hiddenResetCardCount.value })
)

const expiryToggleTitle = computed(() =>
  sortedResetCards.value.map((item) => formatCardTooltip(item)).join('\n')
)

const windowIdle = (type: ZhipuResetType): boolean => {
  const window = type === 'WEEK' ? 'weekly' : '5h'
  const tier = props.tiers?.find((item) => item.window === window)
  return tier != null && tier.used_percent === 0
}

const resetOptions = computed(() =>
  (['WEEK', 'FIVE_HOUR'] as ZhipuResetType[])
    .filter((type) => countOf(type) > 0)
    .map((type) => {
      const idle = windowIdle(type)
      return {
        type,
        idle,
        label:
          type === 'WEEK' ? t('admin.accounts.cnProviders.resetWeek') : t('admin.accounts.cnProviders.reset5h'),
        title: idle
          ? t('admin.accounts.cnProviders.noNeedReset')
          : t('admin.accounts.cnProviders.resetTooltip', {
              card: cardName(type),
              window: windowName(type),
              time: formatExpire(expireOf(type), 'full')
            })
      }
    })
)

const confirmTitle = computed(() =>
  t('admin.accounts.cnProviders.resetConfirmTitle', { card: cardName(pendingType.value) })
)

const confirmMessage = computed(() =>
  t('admin.accounts.cnProviders.resetConfirmMessage', {
    card: cardName(pendingType.value),
    count: countOf(pendingType.value),
    time: formatExpire(expireOf(pendingType.value), 'full'),
    window: windowName(pendingType.value),
    note: pendingType.value === 'WEEK' ? t('admin.accounts.cnProviders.resetConfirmWeekNote') : ''
  })
)

const extractErrorMessage = (e: unknown): string => {
  const err = e as {
    message?: string
    reason?: string
    response?: { data?: { message?: string; error?: string } }
  }
  return (
    err?.message ||
    err?.reason ||
    err?.response?.data?.message ||
    err?.response?.data?.error ||
    t('common.error')
  )
}

const toggleExpiryDetails = () => {
  if (hiddenResetCardCount.value <= 0) return
  showExpiryDetails.value = !showExpiryDetails.value
}

const handleRefreshCards = async () => {
  if (resetting.value || busy.value) return
  const generation = ++refreshGeneration
  const accountID = props.account.id
  localRefreshing.value = true
  error.value = null
  warning.value = null
  message.value = null
  try {
    const cards = await adminAPI.cnProviders.listResetCards(accountID)
    if (generation !== refreshGeneration || props.account.id !== accountID) return
    if (cards) {
      localCards.value = cards
      emit('cards-refreshed', cards)
    }
  } catch (e) {
    if (generation !== refreshGeneration || props.account.id !== accountID) return
    error.value = t('admin.accounts.cnProviders.resetCardsFailed', { error: extractErrorMessage(e) })
  } finally {
    if (generation === refreshGeneration && props.account.id === accountID) {
      localRefreshing.value = false
    }
  }
}

const openConfirm = (type: ZhipuResetType) => {
  if (resetting.value || busy.value || countOf(type) <= 0 || windowIdle(type)) return
  pendingType.value = type
  showConfirm.value = true
}

const confirmReset = async () => {
  showConfirm.value = false
  if (resetting.value) return
  const type = pendingType.value
  const accountID = props.account.id
  resetting.value = true
  error.value = null
  warning.value = null
  message.value = null
  try {
    const result = await adminAPI.cnProviders.useResetCard(accountID, { reset_type: type })
    if (props.account.id !== accountID) return
    showExpiryDetails.value = false
    if (result.cards) localCards.value = result.cards
    if (result.warning_code) {
      warning.value = t('admin.accounts.cnProviders.resetWarning')
    } else {
      message.value = t('admin.accounts.cnProviders.resetSuccess', {
        card: cardName(type),
        week: result.week_resets_left,
        fiveHour: result.five_hour_resets_left
      })
    }
    emit('used', result)
  } catch (e) {
    if (props.account.id !== accountID) return
    error.value = extractErrorMessage(e)
  } finally {
    if (props.account.id === accountID) resetting.value = false
  }
}
</script>
