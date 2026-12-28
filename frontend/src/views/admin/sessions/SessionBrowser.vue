<template>
  <div class="toolbar">
    <slot />
    <div class="tabs" role="group" :aria-label="tr('session')">
      <button
        v-for="v in modes"
        :key="v"
        class="tab"
        :class="{ 'tab-active': mode === v }"
        :aria-pressed="mode === v"
        @click="mode = v"
      >
        {{ tr(v) }}
      </button>
    </div>
    <Select class="w-36" v-model="query.hours" :options="periods" :aria-label="tr('range')" />
    <Select
      class="w-40"
      v-model="query.user_id"
      :options="userOptions"
      searchable
      :aria-label="tr('allUsers')"
    />
    <Select class="w-40" v-model="query.client" :options="clients" :aria-label="tr('allClients')" />
    <div class="relative min-w-48 flex-1">
      <Icon
        name="search"
        size="sm"
        class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-gray-400"
      />
      <input
        v-model.trim="query.q"
        class="input pl-9"
        type="search"
        :placeholder="tr('search')"
        :aria-label="tr('search')"
        maxlength="128"
      />
    </div>
    <button
      class="btn btn-sm"
      :class="query.live ? 'btn-primary' : 'btn-secondary'"
      :aria-pressed="query.live"
      @click="query.live = !query.live"
    >
      {{ tr('running') }}
    </button>
    <button
      class="btn btn-sm"
      :class="auxiliary ? 'btn-primary' : 'btn-secondary'"
      :aria-pressed="auxiliary"
      @click="auxiliary = !auxiliary"
    >
      {{ tr('auxiliary') }}
    </button>
    <span class="muted ml-auto hidden 2xl:inline">{{ tr('keys') }}</span>
    <button class="btn btn-secondary btn-sm" :aria-pressed="realtime" @click="realtime = !realtime">
      <span
        class="live-dot"
        :class="{ 'opacity-30': !realtime, '!bg-amber-500': realtime && connection !== 'live' }"
      />{{ tr(realtime ? connection : 'paused') }}
    </button>
    <button
      v-if="realtime && connection === 'disconnected'"
      class="btn btn-ghost btn-sm"
      @click="reconnect"
    >
      {{ tr('retry') }}
    </button>
  </div>
  <div
    v-if="errors.list || errors.history || errors.detail"
    role="alert"
    class="mb-3 flex items-center justify-between gap-2 text-sm text-red-600"
  >
    {{ tr('error')
    }}<button class="btn btn-secondary btn-sm" @click="refresh">{{ tr('retry') }}</button>
  </div>
  <p v-if="page?.dropped" class="mb-2 text-xs text-amber-600">
    {{ tr('skipped', { n: page.dropped }) }}
  </p>
  <div v-if="page && !page.enabled && !page.items.length" class="card empty min-h-64">
    <Icon name="chatBubble" size="xl" />
    <h2 class="font-semibold text-gray-900 dark:text-gray-100">{{ tr('disabled') }}</h2>
    <p class="max-w-xl">{{ tr('enable') }}</p>
  </div>
  <div v-else class="card overflow-hidden">
    <nav
      class="flex min-h-10 items-center gap-2 overflow-x-auto whitespace-nowrap border-b border-gray-100 bg-gray-50/70 px-4 py-2 text-xs dark:border-dark-700 dark:bg-dark-900/50"
    >
      <button class="text-primary-600 dark:text-primary-400" @click="chooseSession('')">
        {{ tr('all') }}
      </button>
      <template v-if="session"
        ><Icon name="chevronRight" size="xs" /><button
          class="text-primary-600 dark:text-primary-400"
          @click="chooseTurn('', false)"
        >
          {{ session.label }} · {{ session.user }}
        </button></template
      >
      <template v-if="turn"
        ><Icon name="chevronRight" size="xs" /><button
          class="text-primary-600 dark:text-primary-400"
          @click="chooseRequest('')"
        >
          {{ turnName(turn) }}
        </button></template
      >
      <template v-if="selected"
        ><Icon name="chevronRight" size="xs" /><strong class="font-mono" :title="selected.id"
          >{{ tr('request') }} {{ shortID(selected.id) }}</strong
        ></template
      >
    </nav>
    <div
      class="session-columns"
      :class="[mode, { 'with-detail': requestID }]"
      :data-level="requestID ? 4 : turnID && mode === 'tree' ? 3 : sessionID ? 2 : 1"
    >
      <section class="pane session-list">
        <h2 class="pane-title">
          {{ tr('session')
          }}<span class="muted">{{ page?.items.length }}{{ page?.more ? '+' : '' }}</span
          ><LoadingSpinner v-if="busy.list" size="sm" />
        </h2>
        <div class="pane-content">
          <button
            v-for="item in page?.items"
            :key="item.id"
            class="record"
            :class="{ selected: item.id === sessionID }"
            :aria-pressed="item.id === sessionID"
            @click="chooseSession(item.id)"
          >
            <span class="flex items-center gap-2">
              <span
                class="flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-primary-100 text-xs font-semibold text-primary-800 dark:bg-primary-900/60 dark:text-primary-300"
                >{{ (item.user || String(item.user_id)).slice(0, 1).toUpperCase() }}</span
              >
              <strong class="truncate">{{ item.user || '#' + item.user_id }}</strong>
              <span class="muted min-w-0 truncate" :title="item.key_name">{{ item.label }}</span>
              <span v-if="item.live" class="live-dot ml-auto" :title="tr('progress')" />
              <span v-else class="muted ml-auto shrink-0">{{ ago(item.latest) }}</span>
            </span>
            <span class="muted mt-1.5 block leading-5"
              >{{ clientName(item.client) }} · {{ tr('turns', { n: item.turns }) }} ·
              {{ tr('requests', { n: item.requests }) }}
              <template v-if="item.tools"> · {{ tr('calls', { n: item.tools }) }}</template>
              <span v-if="item.failures" class="badge badge-danger">{{
                tr('failed', { n: item.failures })
              }}</span>
            </span>
            <span v-if="item.prompt" class="mt-1 line-clamp-2 text-xs leading-5">{{
              item.prompt
            }}</span>
          </button>
          <div v-if="page && !page.items.length" class="empty">{{ tr('noSessions') }}</div>
          <button
            v-if="page?.more && query.limit < 2000"
            class="btn btn-ghost w-full"
            @click="loadMore"
          >
            {{ tr('more') }}
          </button>
        </div>
      </section>
      <template v-if="mode === 'tree'">
        <section class="pane turns">
          <h2 class="pane-title">
            <span class="truncate">{{
              session
                ? session.label + ' · ' + session.user + ' · ' + clientName(session.client)
                : tr('question')
            }}</span>
            <span v-if="session" class="muted shrink-0">{{
              tr('turns', { n: session.turns })
            }}</span>
          </h2>
          <div v-if="busy.history && !history.length" class="empty"><LoadingSpinner /></div>
          <div v-else-if="!session" class="empty">{{ tr('chooseSession') }}</div>
          <div v-else class="pane-content">
            <div class="muted border-b border-gray-100 px-3 py-2 dark:border-dark-700">
              <span v-if="history.length" class="block truncate"
                >{{ tr('model') }}
                <b class="font-mono">{{ model(history[history.length - 1]) }}</b></span
              >
              <span
                class="mt-1 block truncate font-mono"
                :title="history[0]?.client_session || session.id"
                >{{ history[0]?.client_session || session.id }}</span
              >
            </div>
            <button
              v-for="item in reversed"
              :key="item.id"
              class="record"
              :class="{ selected: item.id === turnID }"
              @click="chooseTurn(item.id)"
            >
              <span class="flex items-center justify-between gap-1">
                <strong>{{ turnName(item) }}</strong>
                <span class="muted">{{ time(item.items[0].started) }}</span>
                <span
                  class="badge ml-auto shrink-0"
                  :class="
                    item.live ? 'badge-primary' : item.failed ? 'badge-danger' : 'badge-success'
                  "
                  >{{ tr(item.live ? 'progress' : item.failed ? 'endedError' : 'done') }}</span
                >
              </span>
              <span class="mt-1 line-clamp-3 text-sm">{{
                item.prompt || tr(item.index ? 'earlierPrompt' : 'priorPrompt')
              }}</span>
              <span class="muted mt-1.5 block leading-5"
                >{{
                  tr('requests', {
                    n: auxiliary ? item.items.length : item.items.filter((r) => !r.auxiliary).length
                  })
                }}
                <template v-if="item.tools"> · {{ tr('calls', { n: item.tools }) }}</template>
                <template v-if="item.agents.size">
                  · {{ tr('agents', { n: item.agents.size }) }}</template
                >
              </span>
            </button>
            <button
              v-if="more"
              class="btn btn-ghost w-full"
              :disabled="busy.history"
              @click="loadHistory(true)"
            >
              {{ tr('earlier') }}
            </button>
          </div>
        </section>
        <section class="pane request-list">
          <h2 class="pane-title">
            <template v-if="turn">
              <span class="shrink-0">{{ turnName(turn) }}</span>
              <span class="muted"
                >{{ tr('requests', { n: requests.length })
                }}<template v-if="turn.items.length > requests.length">
                  · {{ tr('hiddenAux', { n: turn.items.length - requests.length }) }}</template
                ></span
              >
            </template>
            <span v-else>{{ tr('request') }}</span>
          </h2>
          <div v-if="!turn" class="empty">{{ tr('chooseTurn') }}</div>
          <div v-else-if="!requests.length" class="empty">{{ tr('noRequests') }}</div>
          <div v-else ref="requestList" class="pane-content">
            <button
              v-for="r in requests"
              :key="r.id"
              class="record"
              :class="{ 'pl-7': r.agent, selected: r.id === requestID }"
              :data-request="r.id"
              @click="chooseRequest(r.id)"
            >
              <span class="flex items-center gap-1.5">
                <span v-if="!r.agent && !r.auxiliary" class="muted">#{{ r.order }}</span>
                <strong class="truncate font-mono text-xs" :title="r.model">{{ model(r) }}</strong>
                <span v-if="r.live" class="live-dot" />
                <span class="muted ml-auto">{{ time(r.started) }}</span>
              </span>
              <span class="mt-1 flex flex-wrap gap-1">
                <span v-if="r.agent" class="badge badge-purple" :title="r.agent">{{
                  tr('sub')
                }}</span>
                <span v-if="r.auxiliary" class="badge badge-gray">{{ tr('aux') }}</span>
                <span v-if="r.failed" class="badge badge-danger">{{
                  r.status || tr('failed', { n: 1 })
                }}</span>
                <span v-if="r.attempts > 1" class="badge badge-warning">{{
                  tr('attempts', { n: r.attempts })
                }}</span>
                <span v-if="r.websocket" class="badge badge-gray">WS</span>
              </span>
              <span v-for="(tool, i) in r.tools" :key="i" class="tool-chip mt-1"
                ><b>{{ tool.name }}</b
                ><span class="truncate">{{ tool.preview }}</span></span
              >
              <span
                v-if="r.answer && !r.tools.length"
                class="mt-1 line-clamp-2 text-xs leading-5"
                >{{ r.answer }}</span
              >
              <span class="muted mt-1 block leading-5">
                <template v-if="r.message_count"
                  >{{
                    r.fresh === null
                      ? tr('messages', { n: r.message_count })
                      : tr('new', { n: r.fresh })
                  }}
                  ·
                </template>
                <template v-if="r.cached">{{ tr('cache') }} {{ count(r.cached) }} · </template>
                {{ tr('input') }} {{ count(r.input) }} · {{ tr('output') }} {{ count(r.output) }} ·
                {{ elapsed(r.duration_ms) }}
              </span>
            </button>
          </div>
        </section>
      </template>
      <ConversationPane
        v-else
        :session="session"
        :turns="turns"
        :selected="requestID"
        :more="more"
        :auxiliary="auxiliary"
        :loading="busy.history"
        @select="chooseRequest"
        @earlier="loadHistory(true)"
      />
      <section v-if="mode === 'tree' || requestID" class="pane packet-details">
        <RequestDetailPanel
          v-if="detail && selected"
          v-model:tab="tab"
          :key="selected.id"
          :data="detail"
          :row="selected"
          :closable="mode === 'chat'"
          @close="chooseRequest('')"
          @jump="jump"
        />
        <div v-else-if="busy.detail" class="empty"><LoadingSpinner /></div>
        <div v-else class="empty">
          <Icon name="terminal" size="xl" />
          <span>{{ tr('chooseRequest') }}</span>
          <button v-if="requestID" class="btn btn-secondary" @click="chooseRequest('')">
            {{ tr('close') }}
          </button>
        </div>
      </section>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Select from '@/components/common/Select.vue'
import ConversationPane from './ConversationPane.vue'
import RequestDetailPanel from './RequestDetailPanel.vue'
import { count, elapsed, model, shortID, time, type Turn } from './history'
import { useSessionBrowser } from './useSessionBrowser'

const { t } = useI18n()
const tr = (key: string, params: Record<string, number> = {}) => t('admin.sessions.' + key, params)
const {
  query,
  mode,
  realtime,
  connection,
  reconnect,
  auxiliary,
  page,
  users,
  sessionID,
  turnID,
  requestID,
  session,
  turn,
  turns,
  requests,
  history,
  more,
  detail,
  tab,
  selected,
  busy,
  errors,
  chooseSession,
  chooseTurn,
  chooseRequest,
  refresh,
  loadList,
  loadHistory
} = useSessionBrowser()
const requestList = ref<HTMLElement>()
const modes = ['tree', 'chat'] as const
const reversed = computed(() => [...turns.value].reverse())
const periods = computed(() =>
  ['hour', 'day', 'week', 'month'].map((p, i) => ({ label: tr(p), value: [1, 24, 168, 720][i] }))
)
const clientName = (name: string) => (name === 'API' ? tr('program') : name)
const clients = computed(() => [
  { value: '', label: tr('allClients') },
  ...['Claude Code', 'Codex', 'DSH', 'Antigravity', 'API'].map((value) => ({
    value,
    label: clientName(value)
  }))
])
const userOptions = computed(() => {
  const names = new Map(users.value.map((u) => [u.id, u.name]))
  for (const row of page.value?.items || []) {
    if (!names.has(row.user_id)) names.set(row.user_id, row.user)
  }
  return [
    { value: 0, label: tr('allUsers') },
    ...Array.from(names, ([value, name]) => ({ value, label: name || '#' + value })).sort((a, b) =>
      a.label.localeCompare(b.label)
    )
  ]
})
const turnName = (v: Turn) => (v.index ? tr('turn', { n: v.index }) : tr('continued'))

function ago(value: string) {
  const minutes = Math.floor((Date.now() - Date.parse(value)) / 60000)
  if (minutes < 1) return tr('now')
  if (minutes < 60) return tr('agoMinutes', { n: minutes })
  if (minutes < 1440) return tr('agoHours', { n: Math.floor(minutes / 60) })
  return new Date(value).toLocaleDateString()
}

function loadMore() {
  query.limit += 200
  void loadList()
}

async function jump(id: string) {
  if (!history.value.some((r) => r.id === id)) await loadHistory()
  chooseRequest(id, 'received')
}

watch([requestID, mode], async () => {
  await nextTick()
  requestList.value?.querySelector('.selected')?.scrollIntoView?.({ block: 'nearest' })
})
</script>

<style scoped>
.session-columns {
  display: grid;
  grid-template-columns: 250px 250px 290px minmax(360px, 1fr);
  height: calc(100dvh - 15rem);
  min-height: 31rem;
  overflow-x: auto;
}
.session-columns.chat {
  grid-template-columns: 250px minmax(320px, 1fr);
}
.session-columns.chat.with-detail {
  grid-template-columns: 250px minmax(320px, 1fr) minmax(420px, 46%);
}
@media (max-width: 1450px) {
  .session-columns.tree {
    grid-template-columns: minmax(170px, 20%) minmax(160px, 18%) minmax(185px, 22%) minmax(
        310px,
        1fr
      );
  }
  .session-columns.chat.with-detail {
    grid-template-columns: minmax(170px, 20%) minmax(270px, 1fr) minmax(340px, 46%);
  }
}
@media (max-width: 930px) {
  .session-columns,
  .session-columns.chat,
  .session-columns.chat.with-detail {
    display: flex;
    height: 63dvh;
    min-height: 24rem;
  }
  .session-columns > .pane {
    display: none;
    flex: 1;
    border: none;
  }
  [data-level='1'] > .session-list,
  [data-level='2'] > .turns,
  [data-level='2'] > .conversation,
  [data-level='3'] > .request-list,
  [data-level='4'] > .packet-details {
    display: flex;
  }
}
</style>
