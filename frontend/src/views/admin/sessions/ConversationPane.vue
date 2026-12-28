<template>
  <section class="pane conversation">
    <h2 class="pane-title">
      <span v-if="session" class="truncate"
        >{{ session.label }} · {{ session.user }} · {{ session.client }}</span
      >
      <span v-else>{{ t('admin.sessions.chat') }}</span>
      <span v-if="session" class="muted shrink-0"
        >{{ t('admin.sessions.turns', { n: session.turns }) }} ·
        {{ t('admin.sessions.requests', { n: session.requests }) }}</span
      >
    </h2>
    <div v-if="!session" class="empty">{{ t('admin.sessions.chooseSession') }}</div>
    <div v-else-if="loading && !turns.length" class="empty"><LoadingSpinner /></div>
    <div
      v-else
      ref="chat"
      class="pane-content bg-gray-50/70 px-4 pb-3 dark:bg-dark-900/50"
      @scroll="scroll"
    >
      <button v-if="more" class="btn btn-ghost my-2 w-full" :disabled="loading" @click="earlier">
        {{ t('admin.sessions.earlier') }}
      </button>
      <template v-for="{ turn, groups } in conversation" :key="turn.id">
        <div v-if="groups.length" class="muted my-3 flex items-center gap-2">
          <span class="h-px flex-1 bg-gray-200 dark:bg-dark-700" />
          {{
            turn.index ? t('admin.sessions.turn', { n: turn.index }) : t('admin.sessions.continued')
          }}
          · {{ time(turn.items[0].started) }}
          <span class="h-px flex-1 bg-gray-200 dark:bg-dark-700" />
        </div>
        <div v-if="turn.prompt" class="mb-3 flex flex-col items-end">
          <span class="muted mb-1">{{ session.user }} · {{ time(turn.items[0].started) }}</span>
          <button
            class="max-w-[90%] whitespace-pre-wrap rounded-xl rounded-tr-sm bg-primary-100 px-3.5 py-2.5 text-left leading-6 text-primary-900 [overflow-wrap:anywhere] hover:ring-1 hover:ring-primary-400 dark:bg-primary-900/40 dark:text-primary-100"
            :class="{ 'ring-1 ring-primary-500': selected === turn.id }"
            @click="emit('select', turn.id, 'received')"
          >
            {{ turn.prompt }}
          </button>
        </div>
        <p v-else-if="groups.length" class="muted mb-3 text-center">
          {{ t(turn.index ? 'admin.sessions.earlierPrompt' : 'admin.sessions.priorPrompt') }}
        </p>
        <template v-for="group in groups" :key="group.items[0].id">
          <details
            v-if="group.agent"
            :open="
              group.items.some((row) => row.live || row.id === selected) ||
              expanded.has(group.items[0].id)
            "
            class="mb-3 rounded-xl border border-gray-200 px-3 dark:border-dark-700"
            @toggle="toggle($event, group.items[0].id)"
          >
            <summary class="cursor-pointer truncate py-2 text-xs">
              <span class="badge badge-purple">{{ t('admin.sessions.sub') }}</span>
              <span :title="group.agent">{{ group.agent.slice(-8) }}</span> ·
              {{ t('admin.sessions.requests', { n: group.items.length }) }}
              <template v-if="group.tools">
                · {{ t('admin.sessions.calls', { n: group.tools }) }}</template
              >
              <span v-if="group.live" class="live-dot ml-1" />
            </summary>
            <ChatMessage
              v-for="row in group.items"
              :key="row.id"
              :data-request="row.id"
              :row="row"
              :active="selected === row.id"
              @select="forward"
            />
          </details>
          <ChatMessage
            v-else
            :data-request="group.items[0].id"
            :row="group.items[0]"
            :active="selected === group.items[0].id"
            @select="forward"
          />
        </template>
      </template>
    </div>
  </section>
</template>
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { SessionRow } from '@/api/admin/sessions'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import ChatMessage from './ChatMessage.vue'
import { chunks, time, type Turn, type Tab } from './history'
const props = defineProps<{
  session?: SessionRow
  turns: Turn[]
  selected: string
  auxiliary: boolean
  more: boolean
  loading: boolean
}>()
const emit = defineEmits<{ select: [id: string, tab: Tab]; earlier: [] }>()
const { t } = useI18n()
const chat = ref<HTMLElement>()
const expanded = new Set<string>()
const conversation = computed(() =>
  props.turns.map((turn) => ({ turn, groups: chunks(turn, props.auxiliary) }))
)
let follow = true
let beforeHeight = 0
function forward(id: string, tab: Tab) {
  emit('select', id, tab)
}
function scroll() {
  const el = chat.value
  if (el) follow = el.scrollHeight - el.clientHeight - el.scrollTop < 60
}
function toggle(e: Event, id: string) {
  if ((e.target as HTMLDetailsElement).open) expanded.add(id)
  else expanded.delete(id)
}
function earlier() {
  beforeHeight = chat.value?.scrollHeight || 0
  emit('earlier')
}
watch(
  () => props.session?.id,
  () => {
    follow = true
    expanded.clear()
    beforeHeight = 0
  }
)
watch(
  conversation,
  async () => {
    await nextTick()
    const el = chat.value
    if (!el) return
    if (beforeHeight) {
      el.scrollTop += el.scrollHeight - beforeHeight
      beforeHeight = 0
    } else if (follow) el.scrollTop = el.scrollHeight
  },
  { flush: 'post' }
)
watch(
  () => props.selected,
  async (id) => {
    if (!id) return
    await nextTick()
    const active = chat.value?.querySelector<HTMLElement>('[data-request="' + id + '"]')
    active?.scrollIntoView?.({ block: 'nearest' })
  }
)
</script>
