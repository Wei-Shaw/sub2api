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
  let timer: ReturnType<typeof setInterval>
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
  }
  async function open(id: string, background = false) {
    if (!active || (background && detailTask)) return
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
      if (detailTask === task) detailTask = undefined
    }
  }
  async function reload(background = false) {
    if (!active || (background && (listTask || searchTimer))) return
    cancelList()
    const task = new AbortController()
    listTask = task
    loading.value = !background
    try {
      const next = await sessionsAPI.traffic(
        { ...filters, before: cursors.value.at(-1) || '', limit: 100 },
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
      }
    }
  }
  function navigate(direction: 'latest' | 'older' | 'newer') {
    if (direction === 'older') {
      if (!page.value?.next) return
      cursors.value.push(page.value.next)
    } else if (direction === 'newer') cursors.value.pop()
    else cursors.value = []
    void open('')
    page.value = undefined
    void reload()
  }
  function reset() {
    Object.assign(filters, defaults())
  }
  function schedule() {
    clearTimeout(searchTimer)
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
  watch(realtime, (on) => {
    if (on) void reload()
  })

  function refreshVisible() {
    if (active && !document.hidden && realtime.value && !cursors.value.length) void reload(true)
  }
  function stop() {
    active = false
    clearTimeout(searchTimer)
    searchTimer = undefined
    cancelList()
    cancelDetail()
  }
  onMounted(() => {
    active = true
    void reload()
    void sessionsAPI
      .users()
      .then((v) => {
        users.value = v
      })
      .catch(() => {})
    timer = setInterval(refreshVisible, 2000)
    document.addEventListener('visibilitychange', refreshVisible)
  })
  onDeactivated(stop)
  onActivated(() => {
    if (active) return
    active = true
    if (!page.value || (realtime.value && !cursors.value.length)) void reload()
    else if (current.value && !detail.value) void open(current.value)
  })
  onBeforeUnmount(() => {
    stop()
    clearInterval(timer)
    document.removeEventListener('visibilitychange', refreshVisible)
  })
  return {
    filters,
    changed,
    cursors,
    realtime,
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
