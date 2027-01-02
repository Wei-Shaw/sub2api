<template>
  <section class="card overflow-hidden">
    <div class="pane-title justify-between">
      <h2>
        {{
          tr(
            by === 'byModel' ? 'summaryModel' : by === 'employee' ? 'employeeModel' : 'projectModel'
          )
        }}
      </h2>
      <div
        v-if="by !== 'byModel'"
        class="muted flex items-center gap-2"
        :title="tr('groupMapping')"
      >
        <span class="h-2.5 w-2.5 rounded-sm bg-primary-500"></span>{{ tr('coding') }}
        <span class="ml-1 h-2.5 w-2.5 rounded-sm bg-amber-500"></span>{{ tr('business') }}
      </div>
    </div>
    <div v-if="!rows.length" class="empty min-h-36">{{ tr('noUsage') }}</div>
    <div v-else class="max-h-[68dvh] overflow-auto">
      <table v-if="by !== 'byModel'" class="usage-table">
        <thead>
          <tr>
            <th>
              <button @click="sortBy('label')">
                {{ tr(by === 'employee' ? 'user' : 'projectName') }} {{ indicator('label') }}
              </button>
            </th>
            <th>
              <button @click="sortBy('value')">
                {{ tr('total') }} · {{ tr(unit) }} {{ indicator('value') }}
              </button>
            </th>
            <th>
              <button @click="sortBy('modelCount')">
                {{ tr('modelCount') }} {{ indicator('modelCount') }}
              </button>
            </th>
            <th class="text-left">{{ tr('topModel') }}</th>
            <th
              v-for="(col, i) in cols"
              :key="col.id"
              :title="Array.from(col.totals.models).join(', ')"
            >
              <button class="max-w-36 whitespace-normal break-words" @click="sortBy(String(i))">
                {{ col.label }} {{ indicator(String(i)) }}
              </button>
            </th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="entry in matrix"
            :key="entry.id"
            :class="{ nested: entry.nested, 'cursor-pointer': !entry.nested }"
            @click="!entry.nested && toggle(entry.id)"
          >
            <th scope="row">
              <span v-if="entry.nested" class="ml-5">{{ entry.label }}</span>
              <button
                v-else
                class="inline-flex items-center gap-2"
                :aria-expanded="expanded.has(entry.id)"
                @click.stop="toggle(entry.id)"
              >
                <Icon :name="expanded.has(entry.id) ? 'chevronDown' : 'chevronRight'" size="xs" />{{
                  entry.label
                }}
              </button>
              <span
                v-if="entry.source && entry.label !== tr(entry.source)"
                class="badge badge-gray ml-1"
                >{{ tr(entry.source) }}</span
              >
            </th>
            <td class="font-semibold">
              {{ quantity(entry.totals.value, unit) }}
              <div
                class="ml-auto mt-1 h-1 w-16 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700"
              >
                <div
                  class="h-full rounded-full bg-primary-500"
                  :style="{ width: percent(entry.totals.value, total.value) }"
                ></div>
              </div>
            </td>
            <td>{{ entry.modelCount }}</td>
            <td class="text-left font-mono">{{ entry.topModel }}</td>
            <td v-for="(cell, i) in entry.cells" :key="i" :title="tooltip(cell)">
              <div v-if="cell.value" class="relative overflow-hidden rounded-lg px-2 py-2">
                <span
                  class="absolute inset-0"
                  :class="cell.business > cell.coding ? 'bg-amber-500' : 'bg-primary-500'"
                  :style="{ opacity: 0.08 + 0.5 * Math.sqrt(cell.value / maxValue) }"
                />
                <span class="relative">{{ quantity(cell.value, unit) }}</span>
                <span
                  v-if="Math.min(cell.coding, cell.business) / cell.value >= 0.05"
                  class="absolute inset-x-0 bottom-0 h-1 bg-primary-500"
                >
                  <span
                    class="absolute inset-y-0 right-0 bg-amber-500"
                    :style="{ width: percent(cell.business, cell.value) }"
                  />
                </span>
              </div>
              <span v-else class="muted">—</span>
            </td>
          </tr>
        </tbody>
        <tfoot>
          <tr>
            <th>{{ tr('total') }} ({{ matrix.filter((row) => !row.nested).length }})</th>
            <td>{{ quantity(total.value, unit) }}</td>
            <td>{{ new Set(rows.map((row) => row.family)).size }}</td>
            <td></td>
            <td v-for="col in cols" :key="col.id">{{ quantity(col.totals.value, unit) }}</td>
          </tr>
        </tfoot>
      </table>
      <table v-else class="usage-table">
        <thead>
          <tr>
            <th v-for="column in modelColumns" :key="column">
              <button @click="sortBy(column)">
                {{ tr(column) }}<template v-if="column === 'share'"> · {{ tr(unit) }}</template>
                {{ indicator(column) }}
              </button>
            </th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="row in modelRows"
            :key="row.id"
            :class="{ nested: row.kind !== 'model', 'cursor-pointer': row.kind === 'model' }"
            @click="row.kind === 'model' && toggle(row.id)"
          >
            <th scope="row">
              <template v-if="row.kind === 'model'">
                <button
                  class="inline-flex items-center gap-2"
                  :aria-expanded="expanded.has(row.id)"
                  @click.stop="toggle(row.id)"
                >
                  <Icon :name="expanded.has(row.id) ? 'chevronDown' : 'chevronRight'" size="xs" />{{
                    row.label
                  }}
                </button>
                <span
                  v-if="row.s.models.size > 1"
                  class="badge badge-gray ml-1"
                  :title="Array.from(row.s.models).join('\n')"
                >
                  {{ t('admin.sessions.variants', { n: row.s.models.size }) }}
                </span>
              </template>
              <span v-else class="ml-5 inline-flex items-center gap-2">
                <span class="badge badge-gray">{{
                  tr(row.kind === 'variant' ? 'variant' : 'user')
                }}</span>
                {{ row.label }}
              </span>
            </th>
            <td class="text-left">{{ row.vendor }}</td>
            <td :title="quantity(row.s.value, unit)">
              <div class="flex items-center justify-end gap-2">
                <div class="h-1.5 w-14 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
                  <div
                    class="h-full rounded-full bg-primary-500"
                    :style="{ width: percent(row.s.value, row.base) }"
                  />
                </div>
                {{ percent(row.s.value, row.base) }}
              </div>
            </td>
            <td>{{ row.kind === 'user' ? '' : row.s.users.size }}</td>
            <td>{{ row.s.sources.size }}</td>
            <td>{{ count(row.s.requests) }}</td>
            <td>{{ count(row.s.input) }}</td>
            <td>{{ count(row.s.cached) }}</td>
            <td>{{ count(row.s.output) }}</td>
            <td>{{ percent(row.s.cached, row.s.input + row.s.cached) }}</td>
            <td>{{ money(row.s.cost) }}</td>
            <td
              :class="{
                'text-red-600 dark:text-red-400': ratio(row.s.failures, row.s.requests) > 0.03
              }"
            >
              {{ percent(row.s.failures, row.s.requests) }}
            </td>
            <td>{{ elapsed(Math.round(ratio(row.s.duration, row.s.requests))) }}</td>
            <td>
              <span
                v-if="row.kind === 'model'"
                class="inline-flex items-center"
                :title="
                  row.users.map((u) => u.label + ' ' + quantity(u.totals.value, unit)).join('\n')
                "
              >
                <span
                  v-for="u in row.users.slice(0, 5)"
                  :key="u.id"
                  class="-ml-1 flex h-6 w-6 items-center justify-center rounded-full bg-primary-100 font-medium text-primary-800 ring-1 ring-white dark:bg-primary-900 dark:text-primary-200 dark:ring-dark-800"
                  >{{ u.label.slice(0, 1).toUpperCase() }}</span
                >
                <span v-if="row.users.length > 5" class="muted ml-1"
                  >+{{ row.users.length - 5 }}</span
                >
              </span>
            </td>
            <td class="text-left" :title="row.projects.join(', ')">
              {{ row.projects.slice(0, 2).join(', ') }}
              <span v-if="row.projects.length > 2" class="muted"
                >+{{ row.projects.length - 2 }}</span
              >
            </td>
            <td>{{ row.kind === 'model' ? new Date(row.s.latest).toLocaleString() : '' }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>
<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { count, elapsed } from './history'
import {
  cellMap,
  columns,
  groups,
  money,
  percent,
  quantity,
  ratio,
  summary,
  type Dimension,
  type Fact,
  type Group,
  type Totals,
  type Unit
} from './usage'
const props = defineProps<{ rows: Fact[]; unit: Unit; by: Dimension }>()
const { t } = useI18n()
const tr = (key: string) => t('admin.sessions.' + key)
const expanded = reactive(new Set<string>())
const sort = ref('value')
const order = ref(-1)
const modelColumns = [
  'model',
  'vendor',
  'share',
  'users',
  'projects',
  'request',
  'input',
  'cache',
  'output',
  'hit',
  'cost',
  'failureRate',
  'average',
  'topUser',
  'topSource',
  'last'
] as const
const total = computed(() => summary(props.rows))
const cols = computed(() => columns(props.rows, tr('others')))
function toggle(id: string) {
  if (!expanded.delete(id)) expanded.add(id)
}
function sortBy(key: string) {
  order.value = sort.value === key ? -order.value : -1
  sort.value = key
}
function indicator(key: string) {
  return sort.value === key ? (order.value < 0 ? '↓' : '↑') : ''
}
function tooltip(cell: Totals) {
  return t('admin.sessions.usageTooltip', {
    coding: quantity(cell.coding, props.unit),
    business: quantity(cell.business, props.unit)
  })
}

function entry(group: Group, nested = false, parent = '') {
  const fallback = group.rows[0]?.source
  const source = (props.by === 'employee') === nested ? fallback : undefined
  const byModel = groups(group.rows, 'byModel')
  return {
    id: parent + group.id,
    label: group.label || (fallback ? tr(fallback) : tr('unknown')),
    totals: group.totals,
    source,
    modelCount: byModel.length,
    topModel: byModel[0]?.label || '—',
    nested,
    cells: cellMap(group, cols.value)
  }
}
const matrix = computed(() => {
  const top = groups(props.rows, props.by)
  const result = top.map((group) => ({ group, row: entry(group) }))
  const value = (r: ReturnType<typeof entry>) =>
    sort.value === 'value'
      ? r.totals.value
      : sort.value === 'modelCount'
        ? r.modelCount
        : r.cells[Number(sort.value)]?.value || 0
  result.sort(
    (a, b) =>
      order.value *
      (sort.value === 'label'
        ? a.row.label.localeCompare(b.row.label)
        : value(a.row) - value(b.row))
  )
  return result.flatMap(({ group, row }) =>
    expanded.has(group.id)
      ? [
          row,
          ...groups(group.rows, props.by === 'employee' ? 'project' : 'employee').map((g) =>
            entry(g, true, group.id + '/')
          )
        ]
      : [row]
  )
})
const maxValue = computed(() =>
  matrix.value.reduce((n, v) => Math.max(n, ...v.cells.map((cell) => cell.value)), 1)
)
function vendor(group: Group) {
  const model = group.label.toLowerCase()
  if (model.startsWith('claude')) return 'Anthropic'
  if (/^(gpt-|o[1-9]|codex)/.test(model)) return 'OpenAI'
  if (model.startsWith('gemini')) return 'Google'
  if (model.startsWith('deepseek')) return 'DeepSeek'
  if (model.startsWith('grok')) return 'xAI'
  return [...new Set(group.rows.map((r) => r.platform).filter(Boolean))].join(', ') || '—'
}

type ModelLine = {
  id: string
  label: string
  kind: 'model' | 'user' | 'variant'
  vendor: string
  s: Totals
  base: number
  users: Group[]
  projects: string[]
}

const modelRows = computed(() => {
  const values = groups(props.rows, 'byModel').map((group) => {
    const s = group.totals
    const users = groups(group.rows, 'employee')
    const projects = groups(
      group.rows.filter((r) => r.source === 'group'),
      'project'
    ).map((g) => g.label)
    const provider = vendor(group)
    const keys: Record<string, string | number> = {
      value: s.value,
      model: group.label,
      vendor: provider,
      share: s.value,
      users: s.users.size,
      projects: s.sources.size,
      request: s.requests,
      input: s.input,
      cache: s.cached,
      output: s.output,
      hit: ratio(s.cached, s.input + s.cached),
      cost: s.cost,
      failureRate: ratio(s.failures, s.requests),
      average: ratio(s.duration, s.requests),
      last: Date.parse(s.latest),
      topUser: users[0]?.label || '',
      topSource: projects[0] || ''
    }
    return { group, users, projects, provider, key: keys[sort.value] ?? s.value }
  })
  values.sort(
    (a, b) =>
      order.value *
      (typeof a.key === 'number' ? a.key - Number(b.key) : a.key.localeCompare(String(b.key)))
  )
  const result: ModelLine[] = []
  for (const { group, users, projects, provider } of values) {
    const base = group.totals.value
    result.push({
      id: group.id,
      label: group.label,
      kind: 'model',
      vendor: provider,
      s: group.totals,
      base: total.value.value,
      users,
      projects
    })
    if (!expanded.has(group.id)) continue
    if (group.totals.models.size > 1) {
      for (const v of groups(group.rows, 'variant')) {
        result.push({
          id: group.id + '\0v' + v.id,
          label: v.label,
          kind: 'variant',
          vendor: '',
          s: v.totals,
          base,
          users: [],
          projects: []
        })
      }
    }
    for (const u of users) {
      const sources = [...new Set(u.rows.map((r) => r.sourceName || tr(r.source)))]
      result.push({
        id: group.id + '\0u' + u.id,
        label: u.label,
        kind: 'user',
        vendor: '',
        s: u.totals,
        base,
        users: [],
        projects: sources
      })
    }
  }
  return result
})
watch(
  () => [props.by, props.unit],
  () => {
    expanded.clear()
    sort.value = 'value'
    order.value = -1
  }
)
</script>
<style scoped>
.usage-table {
  @apply w-full border-separate border-spacing-0 whitespace-nowrap text-right text-xs tabular-nums;
}
.usage-table th,
.usage-table td {
  @apply border-b border-gray-100 px-3 py-2.5 dark:border-dark-700;
}
.usage-table thead th {
  @apply sticky top-0 z-10 bg-gray-50 py-3 font-medium text-gray-600 dark:bg-dark-900 dark:text-dark-300;
}
.usage-table th:first-child {
  @apply sticky left-0 z-[1] min-w-40 bg-white text-left dark:bg-dark-800;
}
.usage-table thead th:first-child {
  @apply z-20 bg-gray-50 dark:bg-dark-900;
}
.usage-table tfoot tr {
  @apply sticky bottom-0 bg-white font-semibold dark:bg-dark-800;
}
.usage-table tr.nested,
.usage-table tr.nested th {
  @apply bg-gray-50 text-gray-500 dark:bg-dark-900 dark:text-dark-300;
}
.usage-table tbody tr:hover {
  @apply bg-primary-50/50 dark:bg-primary-900/10;
}
</style>
