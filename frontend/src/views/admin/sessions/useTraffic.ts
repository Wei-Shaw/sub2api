import {
  computed,
  onMounted,
  onActivated,
  onDeactivated,
  onBeforeUnmount,
  reactive,
  ref,
  shallowRef,
  watch
} from 'vue'
import { sessionsAPI, type TrafficPage, type RequestDetail } from '@/api/admin/sessions'
import type { Row, Tab } from './history'
import { useSessionStream, type Changes } from './useSessionStream'
import { mergeTraffic, trafficLimit } from './traffic'

const defaults = () => ({
  hours: 24,
  user_id: 0,
  client: '',
  q: '',
  live: false,
  hide_auxiliary: false
})
export function useTraffic() {
  const filters = reactive(defaults())
  const changed = computed(() =>
    Object.entries(defaults()).some(([k, v]) => filters[k as keyof typeof filters] !== v)
  )
  const cursors = ref<string[]>([])
  const realtime = ref(true)
  const page = shallowRef<TrafficPage>()
  const users = shallowRef<{ id: number; name: string }[]>([])
  const items = computed(() => page.value?.items || [])
  const current = ref('')
  const detail = shallowRef<RequestDetail>()
  const selected = computed<Row | undefined>(() =>
    detail.value ? { ...detail.value.summary, fresh: null, turn: '', order: 0 } : undefined
  )
  const tab = ref<Tab>('received')
  const loading = ref(false)
  const failed = ref(false)
  const detailError = ref(false)
  let listTask: AbortController | undefined
  let detailTask: AbortController | undefined
  let detailAgain = false
  let queued: Changes[] = []
  let syncAgain = false
  let refreshTask: ReturnType<typeof setTimeout> | undefined
  let searchTimer: ReturnType<typeof setTimeout> | undefined
  let active = false

  function cancelList() {
    listTask?.abort()
    listTask = undefined
    loading.value = false
  }
  function cancelDetail() {
    detailTask?.abort()
    detailTask = undefined
    detailAgain = false
  }
  async function open(id: string, background = false) {
    if (!active) return
    if (background && detailTask) {
      detailAgain = true
      return
    }
    cancelDetail()
    if (!background) {
      current.value = id
      detail.value = undefined
      detailError.value = false
      tab.value = 'received'
    }
    if (!id) return
    const task = new AbortController()
    detailTask = task
    try {
      const data = await sessionsAPI.detail(id, task.signal)
      if (!task.signal.aborted) {
        detail.value = data
        detailError.value = false
      }
    } catch {
      if (!task.signal.aborted) detailError.value = true
    } finally {
      if (detailTask === task) {
        detailTask = undefined
        if (detailAgain && active && realtime.value && !document.hidden)
          void open(current.value, true)
      }
    }
  }
  function requestSnapshot() {
    if (refreshTask || searchTimer) return
    refreshTask = setTimeout(() => {
      refreshTask = undefined
      if (!active || !realtime.value || document.hidden || cursors.value.length) return
      if (listTask) syncAgain = true
      else void reload(true)
    }, 150)
  }
  function apply(change: Changes) {
    if (!page.value || !active || !realtime.value || document.hidden || cursors.value.length) return
    const id = current.value
    if (id && (change.progress?.includes(id) || change.rows?.some((r) => r.id === id))) {
      void open(id, true)
    }
    if (change.removed?.includes(id)) void open('')
    if (change.progress?.length) {
      const ids = new Set(change.progress)
      const now = Date.now()
      page.value = {
        ...page.value,
        items: page.value.items.map((row) =>
          row.live && ids.has(row.id)
            ? { ...row, duration_ms: Math.max(row.duration_ms, now - Date.parse(row.started)) }
            : row
        )
      }
    }
    if (!change.rows?.length && !change.removed?.length) return
    // Search includes private message previews which never cross this socket.
    if (filters.q) requestSnapshot()
    else page.value = mergeTraffic(page.value, change, filters)
  }
  function receive(change: Changes) {
    if (searchTimer || !active || cursors.value.length) return
    if (listTask) {
      if (change.reset || queued.length >= 64) syncAgain = true
      else if (!syncAgain) queued.push(change)
    } else if (change.reset || failed.value || !page.value) void reload(true)
    else apply(change)
  }
  async function reload(background = false) {
    if (!active || (background && (listTask || searchTimer))) return
    cancelList()
    clearTimeout(refreshTask)
    refreshTask = undefined
    syncAgain = false
    queued = []
    const task = new AbortController()
    listTask = task
    loading.value = !background
    try {
      const next = await sessionsAPI.traffic(
        { ...filters, before: cursors.value.at(-1) || '', limit: trafficLimit },
        task.signal
      )
      if (task.signal.aborted) return
      const wasLive = items.value.some((r) => r.id === current.value && r.live)
      page.value = next
      failed.value = false
      if (
        current.value &&
        (wasLive || detail.value?.summary.live || (!detail.value && !detailError.value))
      ) {
        void open(current.value, true)
      }
    } catch {
      if (!task.signal.aborted) failed.value = true
    } finally {
      if (listTask === task) {
        listTask = undefined
        loading.value = false
        if (syncAgain) requestSnapshot()
        else if (!failed.value) for (const change of queued) apply(change)
        queued = []
      }
    }
  }
  function navigate(direction: 'latest' | 'older' | 'newer') {
    const fromHistory = cursors.value.length > 0
    if (direction === 'older') {
      if (!page.value?.next) return
      cursors.value.push(page.value.next)
    } else if (direction === 'newer') cursors.value.pop()
    else cursors.value = []
    void open('')
    page.value = undefined
    if (!fromHistory || cursors.value.length || !realtime.value) void reload()
  }
  function reset() {
    Object.assign(filters, defaults())
  }
  function schedule() {
    clearTimeout(searchTimer)
    clearTimeout(refreshTask)
    refreshTask = undefined
    queued = []
    searchTimer = undefined
    cancelList()
    cursors.value = []
    page.value = undefined
    void open('')
  }
  watch(
    () => filters.q,
    () => {
      schedule()
      searchTimer = setTimeout(() => {
        searchTimer = undefined
        void reload()
      }, 270)
    }
  )
  watch(
    () => [filters.hours, filters.user_id, filters.client, filters.live, filters.hide_auxiliary],
    () => {
      schedule()
      void reload()
    }
  )
  function stop() {
    active = false
    clearTimeout(searchTimer)
    clearTimeout(refreshTask)
    refreshTask = undefined
    queued = []
    searchTimer = undefined
    cancelList()
    cancelDetail()
  }
  onMounted(() => {
    active = true
    void sessionsAPI
      .users()
      .then((v) => {
        users.value = v
      })
      .catch(() => {})
  })
  onDeactivated(stop)
  onActivated(() => {
    if (active) return
    active = true
    if (!realtime.value || cursors.value.length) {
      if (!page.value) void reload()
      else if (current.value && !detail.value) void open(current.value)
    }
  })
  onBeforeUnmount(stop)
  const { connection, reconnect } = useSessionStream(
    () => realtime.value && !cursors.value.length,
    () => {
      if (!searchTimer) void reload()
    },
    receive
  )
  return {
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
  }
}
