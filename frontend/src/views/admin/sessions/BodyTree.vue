<template>
  <div class="p-3" @dblclick.stop="emit('expand')">
    <template v-if="entries && object">
      <div
        v-if="list"
        class="mb-3 rounded-lg bg-emerald-50 px-3 py-2 text-xs text-emerald-800 dark:bg-emerald-900/20 dark:text-emerald-200"
      >
        {{ t('admin.sessions.history', { fresh, old: list.length - fresh }) }}
      </div>
      <pre>{</pre>
      <div
        v-for="([key, value], i) in entries"
        :key="key"
        class="ml-3 min-w-0 font-mono text-xs leading-5"
      >
        <template v-if="key === listKey && list">
          <span class="text-primary-700 dark:text-primary-400">{{ JSON.stringify(key) }}</span>: [
          <span class="muted">{{ t('admin.sessions.messages', { n: list.length }) }}</span>
          <details
            v-for="(item, j) in list"
            :key="j"
            :open="j >= list.length - fresh"
            class="my-1 rounded-lg border px-2 py-1"
            :class="itemColor(j)"
            @toggle="visit($event, key + j)"
          >
            <summary class="cursor-pointer truncate" :title="itemTitle(item)">
              #{{ j }} {{ itemTitle(item) }}
            </summary>
            <pre
              v-if="visited.has(key + j) || j >= list.length - fresh"
              class="mt-1"
              v-html="paint(item)"
            />
          </details>
          ]{{ i + 1 < entries.length ? ',' : '' }}
        </template>
        <template v-else-if="!nested && hasConversation(key, value) && isObject(value)">
          <span class="text-primary-700 dark:text-primary-400">{{ JSON.stringify(key) }}</span>:
          <BodyTree
            :raw="raw"
            :nested="value"
            :added="added"
            :human="human"
            @expand="emit('expand')"
          />
        </template>
        <details v-else-if="heavy(key, value)" @toggle="visit($event, key)">
          <summary class="cursor-pointer truncate">
            <span class="text-primary-700 dark:text-primary-400">{{ JSON.stringify(key) }}</span>:
            {{ Array.isArray(value) ? '[' + value.length + ']' : '{…}' }}
          </summary>
          <pre v-if="visited.has(key)" v-html="paint(value)" />
        </details>
        <pre
          v-else
        ><span class="text-primary-700 dark:text-primary-400">{{JSON.stringify(key)}}</span>: <span v-html="paint(value)"/>{{i + 1 < entries.length?',':''}}</pre>
      </div>
      <pre>}</pre>
    </template>
    <pre v-else v-html="highlight(preview(raw))" />
  </div>
</template>

<script setup lang="ts">
import { computed, reactive } from 'vue'
import { useI18n } from 'vue-i18n'
import { highlight, isObject, json, preview } from './packets'
const props = defineProps<{
  raw: string
  added: number | null
  human: boolean
  nested?: Record<string, unknown>
}>()
const emit = defineEmits<{ expand: [] }>()
const { t } = useI18n()
const visited = reactive(new Set<string>())
const object = computed(() => {
  if (props.nested) return props.nested
  const v = json(props.raw)
  return isObject(v) ? v : undefined
})
const listKey = computed(() =>
  ['messages', 'input', 'contents'].find((k) => Array.isArray(object.value?.[k]))
)
const list = computed(() =>
  listKey.value ? (object.value?.[listKey.value] as unknown[]) : undefined
)
const entries = computed(() => (object.value ? Object.entries(object.value) : null))
const fresh = computed(() => Math.min(props.added ?? 3, list.value?.length || 0))
function visit(e: Event, key: string) {
  if ((e.target as HTMLDetailsElement).open) visited.add(key)
}
function hasConversation(k: string, v: unknown) {
  return (
    isObject(v) &&
    ((k === 'request' && Array.isArray(v.contents)) || (k === 'response' && Array.isArray(v.input)))
  )
}
function heavy(k: string, v: unknown) {
  return (
    [
      'system',
      'tools',
      'instructions',
      'systemInstruction',
      'metadata',
      'functions',
      'tool_choice',
      'request'
    ].includes(k) ||
    (Array.isArray(v) && v.length > 5)
  )
}
function paint(v: unknown) {
  try {
    return highlight(preview(JSON.stringify(v)))
  } catch {
    return '…'
  }
}
function label(value: unknown) {
  return typeof value === 'string' || typeof value === 'number' ? String(value) : ''
}
function itemTitle(item: unknown) {
  if (!isObject(item)) return label(item).slice(0, 140)
  const type = label(item.role || item.type)
  const content = item.content ?? item.parts ?? item.output
  const first = Array.isArray(content) ? content[0] : content
  const snippet = isObject(first) ? label(first.text || first.type) : label(first)
  return (type + '  ' + snippet.slice(0, 140)).trim()
}
function itemColor(index: number) {
  const n = list.value?.length || 0
  if (index === n - 1 && props.human)
    return 'border-amber-300 bg-amber-50/60 dark:border-amber-700 dark:bg-amber-900/20'
  if (index >= n - fresh.value)
    return 'border-emerald-300 bg-emerald-50/40 dark:border-emerald-700 dark:bg-emerald-900/20'
  return 'border-gray-100 text-gray-500 dark:border-dark-700 dark:text-dark-400'
}
</script>
