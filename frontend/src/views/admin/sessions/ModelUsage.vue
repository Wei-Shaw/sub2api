<template>
  <header class="toolbar">
    <h2 class="text-xl font-semibold text-gray-900 dark:text-gray-100">{{ tr('usage') }}</h2>
    <button
      class="btn btn-secondary btn-sm ml-auto"
      :disabled="!!error || loading"
      @click="pricing = true"
    >
      <Icon name="key" size="sm" />{{ tr('prices') }}
    </button>
    <button
      class="btn btn-secondary btn-sm"
      :disabled="!rows.length || !!error || loading"
      @click="download"
    >
      <Icon name="download" size="sm" />{{ tr('csv') }}
    </button>
  </header>
  <div class="toolbar">
    <slot />
    <div class="tabs flex-wrap">
      <button
        v-for="item in ranges"
        :key="item"
        class="tab"
        :class="{ 'tab-active': range === item }"
        @click="range = item"
      >
        {{ tr(item) }}
      </button>
    </div>
    <template v-if="range === 'custom'">
      <input type="date" class="input w-auto" v-model="from" :aria-label="tr('from')" :max="to" />
      <span>–</span>
      <input
        type="date"
        class="input w-auto"
        v-model="to"
        :aria-label="tr('to')"
        :min="from"
        :max="today"
      />
    </template>
    <div class="tabs">
      <button
        v-for="item in dimensions"
        :key="item"
        class="tab"
        :class="{ 'tab-active': by === item }"
        @click="by = item"
      >
        {{ tr(item) }}
      </button>
    </div>
    <div class="tabs">
      <button
        v-for="item in units"
        :key="item"
        class="tab"
        :class="{ 'tab-active': unit === item }"
        @click="unit = item"
      >
        {{ tr(item) }}
      </button>
    </div>
  </div>
  <div class="toolbar">
    <div class="tabs">
      <button
        v-for="item in purposes"
        :key="item"
        class="tab"
        :class="{ 'tab-active': purpose === item }"
        @click="purpose = item"
      >
        {{ tr(item) }}
      </button>
    </div>
    <div class="tabs flex-wrap">
      <button
        v-for="item in sources"
        :key="item"
        class="tab"
        :class="{ 'tab-active': source === item }"
        @click="source = item"
      >
        {{ tr(item) }}
      </button>
    </div>
    <Select v-model="platform" :options="providers" class="w-40" :aria-label="tr('platform')" />
    <label class="flex items-center gap-2 text-sm"
      ><input type="checkbox" v-model="merge" class="checkbox" />{{ tr('merge') }}</label
    >
    <input
      v-model.trim="search"
      type="search"
      class="input min-w-48 flex-1"
      :placeholder="tr('usageSearch')"
      :aria-label="tr('usageSearch')"
    />
    <LoadingSpinner v-if="loading" size="sm" />
    <span v-if="page.pending" class="muted">{{ tr('pending', { n: page.pending }) }}</span>
    <span v-if="updated" class="muted">{{ tr('updated', { time: updated }) }}</span>
    <button class="btn btn-ghost btn-sm" :aria-label="tr('retry')" @click="load">
      <Icon name="refresh" size="sm" />
    </button>
  </div>
  <p v-if="error" class="mb-3 text-sm text-red-500" role="alert">{{ tr(error) }}</p>
  <div class="mb-4 grid grid-cols-2 gap-3 sm:grid-cols-3 xl:grid-cols-4 2xl:grid-cols-7">
    <div v-for="card in cards" :key="card.title" class="card min-w-0 px-4 py-3">
      <div class="muted">{{ tr(card.title) }}</div>
      <div
        class="mt-1 truncate text-xl font-semibold tracking-tight tabular-nums"
        :title="card.value"
      >
        {{ card.value }}
      </div>
      <div class="muted mt-1 leading-5">{{ card.extra }}</div>
    </div>
  </div>
  <UsageTable :rows="rows" :unit="unit" :by="by" />
  <PriceDialog
    v-if="pricing"
    :prices="prices"
    :catalog="page.catalog"
    @close="pricing = false"
    @saved="onSaved"
  />
</template>
<script setup lang="ts">
import { computed, onBeforeUnmount, onActivated, onDeactivated, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { sessionsAPI, type ModelPrice, type UsagePage } from '@/api/admin/sessions'
import Icon from '@/components/icons/Icon.vue'
import Select from '@/components/common/Select.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import UsageTable from './UsageTable.vue'
import PriceDialog from './PriceDialog.vue'
import { count, time } from './history'
import {
  csv,
  day,
  facts,
  interval,
  money,
  percent,
  ratio,
  summary,
  type Dimension,
  type Unit
} from './usage'

const { t } = useI18n()
const tr = (key: string, args: Record<string, string | number> = {}) =>
  t('admin.sessions.' + key, args)
const ranges = ['today', 'yesterday', 'week', 'month', 'quarter', 'custom']
const dimensions = ['employee', 'project', 'byModel'] as const
const units = ['tokens', 'count', 'cost'] as const
const purposes = ['purposes', 'coding', 'business']
const sources = ['allSources', 'group', 'personal', 'program', 'self']
const range = ref('week')
const by = ref<Dimension>('employee')
const unit = ref<Unit>('tokens')
const purpose = ref('purposes')
const source = ref('allSources')
const platform = ref('')
const search = ref('')
const today = day(new Date())
const from = ref(interval('week', '', '').from)
const to = ref(today)
const dates = computed(() => interval(range.value, from.value, to.value))
const merge = ref(true)
const pricing = ref(false)
const loading = ref(false)
const error = ref('')
const updated = ref('')
const page = shallowRef<UsagePage>({ items: [], pending: 0, catalog: {} })
const prices = shallowRef<ModelPrice[]>([])
const providers = computed(() => [
  { label: tr('allProviders'), value: '' },
  ...Array.from(new Set(page.value.items.map((r) => r.platform).filter(Boolean)))
    .sort()
    .map((value) => ({ value, label: value }))
])
const enriched = computed(() =>
  facts(page.value.items, page.value.catalog, prices.value, unit.value, merge.value)
)
const filtered = computed(() => {
  const keyword = search.value.toLowerCase()
  return enriched.value.filter(
    (r) =>
      (!platform.value || platform.value === r.platform) &&
      (source.value === 'allSources' || source.value === r.source) &&
      (purpose.value === 'purposes' || r.coding === (purpose.value === 'coding')) &&
      (!keyword ||
        [r.user, r.group, r.key_name, r.model, r.platform]
          .join(' ')
          .toLowerCase()
          .includes(keyword))
  )
})
const rows = computed(() => filtered.value.filter((r) => !r.previous))
function delta(n: number, old: number) {
  if (!old) return tr('compare') + ' —'
  return tr('compare') + ' ' + (n > old ? '+' : '') + (((n - old) / old) * 100).toFixed(1) + '%'
}
const cards = computed(() => {
  const a = summary(rows.value)
  const b = summary(filtered.value.filter((v) => v.previous))
  return [
    { title: 'request', value: count(a.requests), extra: delta(a.requests, b.requests) },
    {
      title: 'tokens',
      value: count(a.input + a.cached + a.output),
      extra: [
        tr('input') + ' ' + count(a.input),
        tr('cache') + ' ' + count(a.cached),
        tr('output') + ' ' + count(a.output)
      ].join(' · ')
    },
    { title: 'cost', value: money(a.cost), extra: delta(a.cost, b.cost) },
    {
      title: 'hit',
      value: percent(a.cached, a.cached + a.input),
      extra: delta(ratio(a.cached, a.cached + a.input), ratio(b.cached, b.cached + b.input))
    },
    {
      title: 'failureRate',
      value: percent(a.failures, a.requests),
      extra: tr('failed', { n: a.failures })
    },
    {
      title: 'activeModels',
      value: tr('families', { n: a.families.size }),
      extra: tr('variants', { n: a.models.size })
    },
    {
      title: 'users',
      value: count(a.users.size),
      extra:
        tr('projects') + ' ' + count(a.sources.size) + ' · ' + delta(a.users.size, b.users.size)
    }
  ]
})
let controller: AbortController | undefined
let timer: ReturnType<typeof setTimeout>
async function load() {
  controller?.abort()
  clearTimeout(timer)
  const current = new AbortController()
  controller = current
  const span = dates.value
  loading.value = false
  if (
    !span.from ||
    !span.to ||
    span.to < span.from ||
    span.to > today ||
    Date.parse(span.to) - Date.parse(span.from) > 91 * 86400000
  ) {
    page.value = { items: [], pending: 0, catalog: {} }
    updated.value = ''
    error.value = 'invalidDates'
    return
  }
  error.value = ''
  loading.value = true
  try {
    const [result, overrides] = await Promise.all([
      sessionsAPI.usage(span.from, span.to, current.signal),
      sessionsAPI.prices()
    ])
    if (current.signal.aborted) return
    page.value = result
    prices.value = overrides
    updated.value = time(new Date().toISOString())
    timer = setTimeout(load, result.pending ? 3000 : 300000)
  } catch {
    if (!current.signal.aborted) error.value = 'usageError'
  } finally {
    if (!current.signal.aborted) loading.value = false
  }
}
function onSaved(next: ModelPrice[]) {
  prices.value = next
  pricing.value = false
}

function download() {
  const head = [
    'user',
    'projectName',
    'sourceType',
    'key',
    'purpose',
    'platform',
    'model',
    'request',
    'failureCount',
    'input',
    'cache',
    'output',
    'cost',
    'failureRate',
    'latency',
    'last'
  ].map((k) => tr(k))
  const table = rows.value.map((r) => [
    r.user,
    r.sourceName || tr(r.source),
    tr(r.source),
    r.key_name,
    tr(r.coding ? 'coding' : 'business'),
    r.platform,
    r.model,
    r.requests,
    r.failures,
    r.input,
    r.cached,
    r.output,
    r.cost.toFixed(6),
    percent(r.failures, r.requests),
    r.duration_ms,
    r.last_used
  ])
  const objectURL = URL.createObjectURL(
    new Blob([csv([head, ...table])], { type: 'text/csv;charset=utf-8;' })
  )
  const a = document.createElement('a')
  a.href = objectURL
  a.download = 'model-usage-' + dates.value.from + '-' + dates.value.to + '.csv'
  a.click()
  setTimeout(() => URL.revokeObjectURL(objectURL), 1000)
}
watch(dates, load, { immediate: true })
function stopPolling() {
  controller?.abort()
  clearTimeout(timer)
}
onBeforeUnmount(stopPolling)
onDeactivated(stopPolling)
onActivated(() => {
  if (controller?.signal.aborted) void load()
})
</script>
