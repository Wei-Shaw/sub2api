<template>
  <div class="toolbar">
    <slot />
    <Select class="w-36" v-model="filters.hours" :options="periods" :aria-label="tr('range')" />
    <Select
      class="w-40"
      v-model="filters.user_id"
      :options="people"
      searchable
      :aria-label="tr('allUsers')"
    />
    <Select
      class="w-40"
      v-model="filters.client"
      :options="clients"
      :aria-label="tr('allClients')"
    />
    <div class="relative min-w-52 flex-1">
      <Icon
        name="search"
        size="sm"
        class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-gray-400"
      />
      <input
        v-model.trim="filters.q"
        class="input pl-9"
        type="search"
        maxlength="128"
        :placeholder="tr('trafficSearch')"
        :aria-label="tr('trafficSearch')"
      />
    </div>
    <button
      class="btn btn-sm"
      :class="filters.live ? 'btn-primary' : 'btn-secondary'"
      :aria-pressed="filters.live"
      @click="filters.live = !filters.live"
    >
      {{ tr('running') }}
    </button>
    <button
      class="btn btn-sm"
      :class="!filters.hide_auxiliary ? 'btn-primary' : 'btn-secondary'"
      :aria-pressed="!filters.hide_auxiliary"
      @click="filters.hide_auxiliary = !filters.hide_auxiliary"
    >
      {{ tr('auxiliary') }}
    </button>
    <button v-if="changed" class="btn btn-ghost btn-sm" @click="reset">
      {{ tr('trafficReset') }}
    </button>
    <button v-if="cursors.length" class="btn btn-sm btn-secondary" @click="navigate('latest')">
      {{ tr('trafficLatest') }}
    </button>
    <button
      v-else
      class="btn btn-sm btn-secondary"
      :aria-pressed="realtime"
      @click="realtime = !realtime"
    >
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
  <div v-if="failed" role="alert" class="mb-3 flex items-center gap-2 text-sm text-red-600">
    {{ tr('error')
    }}<button class="btn btn-secondary btn-sm" @click="reload()">{{ tr('retry') }}</button>
  </div>
  <p v-if="page?.dropped" class="mb-2 text-xs text-amber-600">
    {{ tr('skipped', { n: page.dropped }) }}
  </p>
  <div v-if="page && !page.enabled && !items.length" class="card empty min-h-64">
    <Icon name="chatBubble" size="xl" />
    <h2 class="font-semibold text-gray-900 dark:text-gray-100">{{ tr('disabled') }}</h2>
    <p class="max-w-xl">{{ tr('enable') }}</p>
  </div>
  <div v-else class="card traffic-grid" :class="{ split: current }">
    <section class="pane traffic-list">
      <header class="pane-title flex-wrap">
        <span>{{ tr('traffic') }}</span>
        <span class="muted"
          >{{ tr('requests', { n: items.length }) }}{{ page?.next ? '+' : '' }}</span
        >
        <span v-if="liveCount" class="badge badge-primary">{{
          tr('trafficLive', { n: liveCount })
        }}</span>
        <span v-if="failureCount" class="badge badge-danger">{{
          tr('failed', { n: failureCount })
        }}</span>
        <span v-if="page?.enabled" class="muted font-normal">
          {{ tr(page.all_groups ? 'trafficAll' : 'trafficLimited') }} ·
          {{
            page.retention_days
              ? tr('trafficRetention', { n: page.retention_days })
              : tr('trafficNoExpiry')
          }}
        </span>
        <span v-else-if="page" class="muted font-normal">{{ tr('disabled') }}</span>
        <LoadingSpinner v-if="loading" size="sm" />
        <div v-if="page?.next || cursors.length" class="ml-auto flex items-center gap-1">
          <button
            v-if="cursors.length"
            class="btn btn-sm btn-ghost"
            :disabled="loading"
            @click="navigate('newer')"
          >
            {{ tr('trafficNewer') }}
          </button>
          <span class="muted">{{ tr('trafficPage', { n: cursors.length + 1 }) }}</span>
          <button
            v-if="page?.next"
            class="btn btn-sm btn-ghost"
            :disabled="loading"
            @click="navigate('older')"
          >
            {{ tr('trafficOlder') }}
          </button>
        </div>
      </header>
      <div ref="rows" class="pane-content">
        <div
          class="fields traffic-labels muted sticky top-0 z-10 border-b border-gray-100 bg-gray-50 px-4 py-2 dark:border-dark-700 dark:bg-dark-900"
        >
          <span>{{ tr('trafficTime') }}</span><span>{{ tr('trafficWho') }}</span
          ><span>{{ tr('trafficModel') }}</span
          ><span>{{ tr('trafficRoute') }}</span
          ><span class="text-right">{{ tr('trafficUsage') }}</span>
        </div>
        <button
          v-for="r in items"
          :key="r.id"
          class="record fields traffic-row"
          :class="{ selected: r.id === current }"
          :data-traffic-id="r.id"
          :aria-pressed="r.id === current"
          @click="open(r.id)"
        >
          <span class="traffic-time">
            <time
              class="font-mono text-xs tabular-nums"
              :datetime="r.started"
              :title="new Date(r.started).toLocaleString()"
              >{{ when(r.started) }}</time
            >
            <span
              class="badge w-fit"
              :class="r.live ? 'badge-primary' : r.failed ? 'badge-danger' : 'badge-success'"
            >
              {{ r.live ? tr('progress') : r.status || tr(r.failed ? 'endedError' : 'done') }}
            </span>
          </span>
          <span class="traffic-who">
            <strong class="truncate" :title="r.user">{{ r.user || '#' + r.user_id }}</strong>
            <span class="muted truncate" :title="r.key_name"
              >{{ clientName(r.client) }} · Key #{{ r.key_id }}</span
            >
          </span>
          <span class="traffic-model">
            <span class="truncate font-mono text-xs font-semibold" :title="r.model || r.route">{{
              r.model || tr('trafficNoModel')
            }}</span>
            <span class="muted flex items-center gap-1 overflow-hidden">
              <span
                v-if="r.upstream_model && r.upstream_model !== r.model"
                class="truncate font-mono text-primary-600 dark:text-primary-400"
                :title="r.upstream_model"
                >→ {{ r.upstream_model }}</span
              >
              <span v-else-if="r.route" class="truncate" :title="r.route">{{ r.route }}</span>
              <span v-else class="font-mono">{{ shortID(r.id) }}</span>
              <span v-if="r.auxiliary" class="shrink-0 rounded bg-gray-100 px-1 dark:bg-dark-700">{{
                tr('aux')
              }}</span>
              <span v-if="r.agent" class="shrink-0">{{ tr('sub') }}</span>
              <span v-if="r.websocket" class="shrink-0">WS</span>
              <span v-if="r.no_body" class="shrink-0">{{ tr('trafficMeta') }}</span>
            </span>
          </span>
          <span class="traffic-route">
            <span>{{ tr('trafficGroup', { id: r.group_id }) }}</span>
            <span class="muted truncate"
              >{{
                r.account_id
                  ? tr('account', { id: r.account_id })
                  : r.live
                    ? '—'
                    : tr('trafficNoAccount')
              }}<template v-if="r.attempts > 1">
                · {{ tr('attempts', { n: r.attempts }) }}</template
              ></span
            >
          </span>
          <span class="traffic-usage text-right tabular-nums">
            <span>{{ elapsed(r.duration_ms) }}</span>
            <span class="muted">{{ tr('output') }} {{ count(r.output) }}</span>
          </span>
        </button>
        <div v-if="!items.length" class="empty min-h-56">
          <LoadingSpinner v-if="loading" />
          <span v-else-if="page">{{ tr('trafficEmpty') }}</span>
        </div>
      </div>
    </section>
    <section v-if="current" class="pane packet-details">
      <RequestDetailPanel
        v-if="detail && selected"
        :key="current"
        v-model:tab="tab"
        :data="detail"
        :row="selected"
        closable
        @close="open('')"
        @jump="open($event)"
      />
      <div v-else class="empty">
        <template v-if="detailError">
          <span role="alert">{{ tr('error') }}</span>
          <button class="btn btn-secondary" @click="open(current)">{{ tr('retry') }}</button>
        </template>
        <LoadingSpinner v-else />
        <button class="btn btn-secondary" @click="open('')">{{ tr('close') }}</button>
      </div>
    </section>
  </div>
</template>
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Select from '@/components/common/Select.vue'
import RequestDetailPanel from './RequestDetailPanel.vue'
import { count, elapsed, shortID, time } from './history'
import { useTraffic } from './useTraffic'

const { t } = useI18n()
const tr = (key: string, params: Record<string, number> = {}) => t('admin.sessions.' + key, params)
const {
  filters,
  changed,
  cursors,
  realtime,
  connection,
  reconnect,
  page,
  users,
  items,
  current,
  detail,
  selected,
  tab,
  loading,
  failed,
  detailError,
  open,
  reload,
  navigate,
  reset
} = useTraffic()
const liveCount = computed(() => items.value.filter((r) => r.live).length)
const failureCount = computed(() => items.value.filter((r) => r.failed).length)
const periods = computed(() =>
  ['hour', 'day', 'week', 'month'].map((p, i) => ({ label: tr(p), value: [1, 24, 168, 720][i] }))
)
const clientName = (s: string) => (s === 'API' ? tr('program') : s)
const clients = computed(() => {
  const names = new Set([
    'Claude Code',
    'Codex',
    'DSH',
    'Antigravity',
    'API',
    filters.client,
    ...items.value.map((r) => r.client)
  ])
  return [
    { label: tr('allClients'), value: '' },
    ...Array.from(names)
      .filter(Boolean)
      .map((value) => ({ value, label: clientName(value) }))
  ]
})
const people = computed(() => {
  const names = new Map(users.value.map((u) => [u.id, u.name]))
  for (const r of items.value) if (!names.has(r.user_id)) names.set(r.user_id, r.user)
  return [
    { label: tr('allUsers'), value: 0 },
    ...Array.from(names, ([value, name]) => ({ value, label: name || '#' + value })).sort((a, b) =>
      a.label.localeCompare(b.label)
    )
  ]
})
const when = (v: string) => {
  const d = new Date(v)
  return (
    (d.toDateString() === new Date().toDateString()
      ? ''
      : d.getMonth() + 1 + '/' + d.getDate() + ' ') + time(v)
  )
}
const rows = ref<HTMLElement>()
watch(
  [cursors, filters],
  () => {
    if (rows.value) rows.value.scrollTop = 0
  },
  { deep: true }
)
</script>
<style scoped>
.traffic-grid {
  display: grid;
  height: calc(100dvh - 15rem);
  min-height: 30rem;
  overflow: hidden;
  grid-template-columns: minmax(0, 1fr);
}
.traffic-grid.split {
  grid-template-columns: minmax(350px, 46%) minmax(0, 1fr);
}
.traffic-list {
  container-type: inline-size;
}
.traffic-list .fields {
  display: grid;
  grid-template-columns:
    minmax(100px, 0.8fr) minmax(140px, 1.3fr) minmax(180px, 2fr) minmax(120px, 1fr)
    minmax(83px, 0.75fr);
  gap: 1rem;
  align-items: center;
  padding-inline: 1rem;
}
.traffic-row > span {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 0.32rem;
}
@container (max-width:830px) {
  .traffic-list .traffic-labels {
    display: none;
  }
  .traffic-list .traffic-row {
    grid-template-columns: minmax(82px, auto) minmax(0, 1fr) auto;
    grid-template-areas: 'stamp who usage' 'model model route';
    gap: 0.5rem;
    padding-inline: 0.85rem;
  }
  .traffic-time {
    grid-area: stamp;
  }
  .traffic-who {
    grid-area: who;
  }
  .traffic-model {
    grid-area: model;
  }
  .traffic-route {
    grid-area: route;
    text-align: right;
  }
  .traffic-usage {
    grid-area: usage;
  }
}
@media (max-width: 930px) {
  .traffic-grid,
  .traffic-grid.split {
    grid-template-columns: minmax(0, 1fr);
    height: 63dvh;
    min-height: 24rem;
  }
  .traffic-grid.split .traffic-list {
    display: none;
  }
  .traffic-grid .packet-details {
    border: 0;
  }
}
</style>
