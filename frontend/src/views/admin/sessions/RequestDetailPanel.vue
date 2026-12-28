<template>
  <header class="pane-title">
    <span
      class="min-w-0 flex-1 truncate font-mono text-xs"
      :title="row.id + ' · ' + (row.request_id || '')"
    >
      {{ shortID(row.id) }} · {{ model(row) }}
      <template v-if="attempt">· {{ tr('account', { id: attempt.account_id }) }}</template>
    </span>
    <button
      v-if="received"
      class="btn btn-secondary btn-sm shrink-0"
      :title="tr('masked')"
      @click="copyToClipboard(curl(attempt?.sent || received, received), tr('masked'))"
    >
      {{ tr('copyCurl') }}
    </button>
    <button
      v-if="closable"
      class="btn btn-ghost p-1.5"
      :aria-label="tr('close')"
      @click="emit('close')"
    >
      <Icon name="x" size="sm" />
    </button>
  </header>
  <div
    class="flex shrink-0 gap-1 overflow-x-auto border-b border-gray-100 px-2 dark:border-dark-700"
    role="tablist"
  >
    <button
      v-for="v in tabs"
      :key="v"
      class="whitespace-nowrap border-b-2 px-3 py-3 text-sm transition-colors"
      :class="
        tab === v
          ? 'border-primary-500 font-semibold text-primary-700 dark:text-primary-400'
          : 'border-transparent text-gray-500 hover:text-gray-900 dark:text-dark-400 dark:hover:text-gray-100'
      "
      role="tab"
      :aria-selected="v === tab"
      @click="tab = v"
    >
      {{ tr(v)
      }}<span v-if="v === 'tools' && reply?.tools.length" class="ml-1 text-xs">{{
        reply.tools.length
      }}</span>
    </button>
  </div>
  <div v-if="!received" class="empty">{{ tr('noBody') }}</div>
  <div v-else ref="body" class="pane-content space-y-3 px-3 py-3" role="tabpanel">
    <template v-if="tab !== 'received' && attempt">
      <div v-if="attempts.length > 1" class="flex flex-wrap gap-2">
        <button
          v-for="(a, i) in attempts"
          :key="i"
          class="btn btn-sm"
          :class="i === index ? 'btn-primary' : 'btn-secondary'"
          @click="choice = i"
        >
          {{ tr('attempt', { n: i + 1 }) }} · {{ a.returned.status || '—' }}
        </button>
      </div>
      <div class="space-y-1 rounded-lg bg-gray-50 p-2.5 text-xs leading-5 dark:bg-dark-900">
        <p class="break-all font-mono">{{ attempt.sent.url }}</p>
        <div class="flex flex-wrap gap-x-3">
          <span
            :class="
              attempt.failed || (attempt.returned.status || 0) >= 400
                ? 'text-red-500'
                : 'text-emerald-600 dark:text-emerald-400'
            "
            >{{ tr('status') }} {{ attempt.returned.status || '—' }}</span
          >
          <span>{{ tr('firstByte') }} {{ elapsed(attempt.first_byte_ms) }}</span>
          <span>{{ tr('latency') }} {{ elapsed(attempt.duration_ms) }}</span>
        </div>
      </div>
    </template>
    <div v-if="tab !== 'received' && !attempt" class="empty">{{ tr('nothingSent') }}</div>
    <template v-else-if="tab === 'tools'">
      <div v-if="!reply?.tools.length" class="empty">{{ tr('noTools') }}</div>
      <section v-for="(tool, i) in reply?.tools" :key="i" class="space-y-2 pb-2">
        <div class="flex flex-wrap items-center gap-2">
          <Icon name="terminal" size="sm" class="text-primary-600" />
          <strong class="break-all font-mono">{{ tool.name }}</strong>
          <span class="muted break-all">{{ tool.id }}</span>
        </div>
        <PacketBlock :title="tr('arguments')" :value="tool.arguments || '{}'" @expand="expand" />
        <PacketBlock
          v-if="tool.result_id"
          :title="tr('result')"
          :value="tool.result || ''"
          :class="{ 'border-red-400': tool.is_error }"
          @expand="expand"
        />
        <button
          v-if="tool.result_id"
          class="btn btn-ghost btn-sm text-primary-600 dark:text-primary-400"
          @click="emit('jump', tool.result_id)"
        >
          {{ tr('jump') }} {{ shortID(tool.result_id) }} <Icon name="chevronRight" size="xs" />
        </button>
        <p v-else class="muted py-1">{{ tr('noResult') }}</p>
      </section>
    </template>
    <template v-else-if="packet">
      <PacketBlock
        :key="'header' + tab + index"
        title="Header"
        :value="headerText(packet)"
        :meta="String(headers.length)"
        @expand="expand"
      >
        <table class="w-full table-fixed text-left text-xs">
          <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
            <tr v-for="h in headers" :key="h.name">
              <th
                class="w-[34%] break-all px-3 py-2 align-top font-medium text-primary-700 dark:text-primary-400"
              >
                {{ h.name }}
              </th>
              <td class="whitespace-pre-wrap break-all px-3 py-2 font-mono">
                <div v-if="h.old !== undefined" class="text-red-500 line-through">{{ h.old }}</div>
                <div
                  v-if="h.value !== undefined"
                  :class="{ 'text-emerald-700 dark:text-emerald-400': h.changed }"
                >
                  {{ h.value }}
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </PacketBlock>
      <template v-if="tab === 'returned' && reply">
        <div class="muted flex flex-wrap gap-x-3 gap-y-1">
          <span v-if="reply.model">{{ tr('upstream') }} {{ reply.model }}</span>
          <span v-if="reply.stop">{{ tr('stop') }} {{ reply.stop }}</span>
          <span v-if="reply.events">{{ tr('events', { n: reply.events }) }}</span>
          <span>{{ tr('input') }} {{ count(reply.input) }}</span>
          <span v-if="reply.cached">{{ tr('cache') }} {{ count(reply.cached) }}</span>
          <span>{{ tr('output') }} {{ count(reply.output) }}</span>
        </div>
        <PacketBlock
          v-if="reply.thinking"
          :title="tr('thinking')"
          :value="reply.thinking"
          @expand="expand"
        />
        <p v-if="reply.encrypted" class="muted">{{ tr('encrypted') }}</p>
        <PacketBlock v-if="reply.text" :title="tr('answer')" :value="reply.text" @expand="expand" />
        <button
          v-for="(tool, i) in reply.tools"
          :key="i"
          class="tool-chip w-full text-left"
          @click="tab = 'tools'"
        >
          <strong>{{ tool.name }}</strong><span class="truncate">{{ tool.preview }}</span>
        </button>
      </template>
      <PacketBlock
        :key="'body' + tab + index"
        title="Body"
        :meta="bytes(packet.size) + (payloadType ? ' · ' + payloadType : '')"
        :value="raw"
        @expand="expand"
      >
        <p v-if="packet.truncated" class="p-3 text-xs text-amber-600">{{ tr('truncated') }}</p>
        <p v-if="packet.omitted" class="muted p-3">{{ tr(packet.omitted) }}</p>
        <p v-else-if="packet.unchanged" class="muted p-3">{{ tr('same') }}</p>
        <p v-else-if="!raw" class="muted p-3">
          {{ tr(tab === 'returned' ? 'noResponse' : 'noBody') }}
        </p>
        <template v-else-if="diff">
          <p class="muted p-3">{{ tr(diff.length ? 'diff' : 'equal') }}</p>
          <div
            v-for="(line, i) in diff"
            :key="i"
            class="grid grid-cols-[3.25rem_3.25rem_1rem_minmax(0,1fr)] gap-1 px-1 py-px font-mono text-xs leading-5"
            :class="colors[line.type]"
          >
            <span class="select-none text-right opacity-60">{{ line.old }}</span>
            <span class="select-none text-right opacity-60">{{ line.next }}</span>
            <span class="select-none text-center">{{
              line.type === 'add' ? '+' : line.type === 'remove' ? '−' : ''
            }}</span>
            <span class="whitespace-pre-wrap [overflow-wrap:anywhere]">{{ line.text }}</span>
          </div>
        </template>
        <BodyTree
          v-else-if="tab === 'received'"
          :raw="raw"
          :added="row.fresh"
          :human="!!row.prompt"
          @expand="expand('Body', raw)"
        />
        <div v-else class="p-3">
          <pre v-html="highlight(preview(raw))" />
          <span v-if="raw.length > 65536" class="muted">{{ tr('large') }}</span>
        </div>
      </PacketBlock>
    </template>
  </div>
  <BaseDialog :show="!!zoom" :title="zoom?.title || ''" width="full" @close="zoom = undefined">
    <div v-if="zoom" class="session-inspector">
      <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
        <div class="tabs">
          <button
            v-for="key in views"
            :key="key"
            class="tab"
            :class="{ 'tab-active': view === key }"
            @click="view = key"
          >
            {{ tr(key) }}
          </button>
        </div>
        <button class="btn btn-secondary btn-sm" @click="copyToClipboard(formatted)">
          <Icon name="copy" size="sm" />{{ tr('copy') }}
        </button>
      </div>
      <pre
        class="max-h-[68dvh] overflow-y-auto rounded-xl bg-gray-50 p-4 dark:bg-dark-900"
        v-html="highlight(formatted)"
      />
    </div>
  </BaseDialog>
</template>
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import { useClipboard } from '@/composables/useClipboard'
import type { RequestDetail } from '@/api/admin/sessions'
import { count, elapsed, model, shortID, bytes, type Row, type Tab } from './history'
import { bodyDiff } from './diff'
import { curl, format, headerRows, headerText, highlight, preview, type View } from './packets'
import BodyTree from './BodyTree.vue'
import PacketBlock from './PacketBlock.vue'

const props = defineProps<{ data: RequestDetail; row: Row; closable: boolean }>()
const emit = defineEmits<{ close: []; jump: [id: string] }>()
const tab = defineModel<Tab>('tab', { required: true })
const { t } = useI18n()
const tr = (key: string, params: Record<string, number> = {}) => t('admin.sessions.' + key, params)
const { copyToClipboard } = useClipboard()
const tabs = ['received', 'sent', 'returned', 'tools'] as const
const views = ['pretty', 'wrap', 'raw'] as const
const view = ref<View>('pretty')
const zoom = ref<{ title: string; raw: string }>()
const body = ref<HTMLElement>()
const choice = ref(-1)
const attempts = computed(() => props.data.packets?.attempts || [])
const index = computed(() =>
  choice.value < 0 ? attempts.value.length - 1 : Math.min(choice.value, attempts.value.length - 1)
)
const attempt = computed(() => attempts.value[index.value])
const reply = computed(() => props.data.replies[index.value])
const received = computed(() => props.data.packets?.received)
const packet = computed(() =>
  tab.value === 'sent'
    ? attempt.value?.sent
    : tab.value === 'returned'
      ? attempt.value?.returned
      : received.value
)
const headers = computed(() =>
  packet.value ? headerRows(packet.value, tab.value === 'sent' ? received.value : undefined) : []
)
const raw = computed(
  () => (packet.value?.unchanged ? received.value?.body : packet.value?.body) || ''
)
const payloadType = computed(() =>
  /^\s*[[{]/.test(raw.value) ? 'JSON' : /^(data|event):/m.test(raw.value) ? 'SSE' : ''
)
const diff = computed(() =>
  tab.value === 'sent' && received.value?.body && !packet.value?.unchanged
    ? bodyDiff(received.value.body, raw.value)
    : null
)
const colors = {
  same: '',
  gap: 'bg-gray-50 text-gray-400 dark:bg-dark-900',
  add: 'bg-emerald-50 text-emerald-800 dark:bg-emerald-900/30 dark:text-emerald-300',
  remove: 'bg-red-50 text-red-700 dark:bg-red-900/30 dark:text-red-300'
}
const formatted = computed(() => (zoom.value ? format(zoom.value.raw, view.value) : ''))
function expand(title: string, value: string) {
  zoom.value = { title, raw: value }
}
watch([tab, index], () => {
  if (body.value) body.value.scrollTop = 0
})
</script>
