import {
  computed,
  onBeforeUnmount,
  onMounted,
  onActivated,
  onDeactivated,
  reactive,
  ref,
  shallowRef,
  watch
} from 'vue'
import { useStorage } from '@vueuse/core'
import {
  sessionsAPI,
  type RequestDetail,
  type RequestRow,
  type SessionPage
} from '@/api/admin/sessions'
import { groupHistory, mergeRows, type Tab } from './history'
import { useSessionStream, type Changes } from './useSessionStream'

export function useSessionBrowser() {
  const query = reactive({ hours: 24, user_id: 0, client: '', q: '', live: false, limit: 200 })
  const mode = useStorage<'tree' | 'chat'>('sub2api.sessions.mode', 'tree')
  const realtime = ref(true)
  const auxiliary = ref(true)
  const page = shallowRef<SessionPage>()
  const users = shallowRef<{ id: number; name: string }[]>([])
  const sessionID = ref('')
  const turnID = ref('')
  const requestID = ref('')
  const tab = ref<Tab>('received')
  const more = ref(false)
  const history = shallowRef<RequestRow[]>([])
  const detail = shallowRef<RequestDetail>()
  const session = computed(() => page.value?.items.find((v) => v.id === sessionID.value))
  const turns = computed(() => groupHistory(history.value, more.value ? session.value?.turns : 0))
  const turn = computed(() => turns.value.find((v) => v.id === turnID.value))
  const requests = computed(
    () => turn.value?.items.filter((v) => auxiliary.value || !v.auxiliary) || []
  )
  const rows = computed(() =>
    turns.value.flatMap((t) => t.items).filter((v) => auxiliary.value || !v.auxiliary)
  )
  const selected = computed(() => rows.value.find((v) => v.id === requestID.value))
  type Job = 'list' | 'history' | 'detail'
  const busy = reactive({ list: false, history: false, detail: false })
  const errors = reactive({ list: false, history: false, detail: false })
  const pending: Partial<Record<Job, AbortController>> = {}
  let disposed = false
  let inactive = false
  let debounce: ReturnType<typeof setTimeout>
  let refreshTask: ReturnType<typeof setTimeout> | undefined
  const again = new Set<Job>()
  let refreshHistory = false

  function cancel(job: Job) {
    again.delete(job)
    pending[job]?.abort()
    delete pending[job]
    busy[job] = false
    errors[job] = false
  }

  async function run<T>(
    job: Job,
    fetch: (signal: AbortSignal) => Promise<T>,
    apply: (v: T) => void,
    background = false
  ) {
    if (disposed || inactive) return
    if (background && pending[job]) {
      again.add(job)
      return
    }
    cancel(job)
    const token = new AbortController()
    pending[job] = token
    busy[job] = !background
    try {
      const data = await fetch(token.signal)
      if (!token.signal.aborted) apply(data)
    } catch {
      if (!token.signal.aborted) errors[job] = true
    } finally {
      if (pending[job] === token) {
        delete pending[job]
        busy[job] = false
        if (again.delete(job) && realtime.value && !inactive && !document.hidden) {
          if (job === 'list') void loadList(true)
          if (job === 'history') void loadHistory(false, true)
          if (job === 'detail') void loadDetail(true)
        }
      }
    }
  }

  function loadDetail(background = false) {
    const id = requestID.value
    if (!id) return
    return run(
      'detail',
      (signal) => sessionsAPI.detail(id, signal),
      (value) => {
        detail.value = value
      },
      background
    )
  }

  function chooseRequest(id: string, view?: Tab) {
    const row = rows.value.find((v) => v.id === id)
    if (id && !row) return
    if (row) turnID.value = row.turn
    if (view) tab.value = view
    if (requestID.value === id) return
    cancel('detail')
    requestID.value = id
    detail.value = undefined
    if (id) void loadDetail()
  }

  function chooseTurn(id: string, auto = true) {
    turnID.value = id
    const reqs = requests.value
    chooseRequest(auto && reqs.length ? reqs[reqs.length - 1].id : '')
  }

  function loadHistory(earlier = false, background = false) {
    const sid = sessionID.value
    if (!sid) return
    const before = earlier ? history.value.find((v) => !v.live)?.id : undefined
    return run(
      'history',
      (signal) => sessionsAPI.history(sid, query.hours, before, signal),
      (value) => {
        const old = history.value
        const hadLive = selected.value?.live
        history.value = earlier ? mergeRows(value.items, old) : mergeRows(old, value.items)
        if (earlier || !old.length) more.value = value.more
        if (earlier && turnID.value) {
          const anchor = requestID.value || turnID.value
          const nextTurn = turns.value.find((t) => t.items.some((row) => row.id === anchor))
          if (nextTurn) turnID.value = nextTurn.id
        }
        if (!old.length && mode.value === 'tree' && turns.value.length) {
          chooseTurn(turns.value[turns.value.length - 1].id)
        } else if (
          requestID.value &&
          (hadLive ||
            detail.value?.summary.live ||
            (tab.value === 'tools' && value.items.length > 0))
        ) {
          void loadDetail(true)
        }
      },
      background
    )
  }

  function chooseSession(id: string) {
    cancel('history')
    chooseTurn('', false)
    sessionID.value = id
    history.value = []
    more.value = false
    if (id) void loadHistory()
  }

  function loadList(background = false) {
    return run(
      'list',
      (signal) => sessionsAPI.list({ ...query }, signal),
      (value) => {
        const prior = session.value
        const changed = refreshHistory
        refreshHistory = false
        page.value = value
        if (!sessionID.value) return
        if (!session.value) {
          chooseSession('')
        } else if (
          changed ||
          !prior ||
          prior.latest !== session.value.latest ||
          prior.requests !== session.value.requests ||
          prior.live !== session.value.live
        ) {
          void loadHistory(false, true)
        }
      },
      background
    )
  }

  function refresh() {
    void loadList()
    if (sessionID.value) void loadHistory()
    if (requestID.value) void loadDetail()
  }

  function onKey(e: KeyboardEvent) {
    if (
      inactive ||
      !['ArrowDown', 'ArrowUp'].includes(e.key) ||
      e.altKey ||
      e.ctrlKey ||
      e.metaKey ||
      e.shiftKey ||
      e.defaultPrevented
    )
      return
    if (
      (e.target as Element | null)?.closest?.(
        'input, textarea, select, [contenteditable], [role="dialog"], [role="listbox"], [aria-haspopup="true"]'
      ) ||
      document.querySelector('[aria-modal="true"]')
    )
      return
    const items = mode.value === 'tree' ? requests.value : rows.value
    if (!items.length) return
    const i = items.findIndex((row) => row.id === requestID.value)
    const next =
      i < 0 ? (e.key === 'ArrowDown' ? 0 : items.length - 1) : i + (e.key === 'ArrowDown' ? 1 : -1)
    e.preventDefault()
    if (items[next]) chooseRequest(items[next].id)
  }

  watch(
    () => query.q,
    () => {
      clearTimeout(debounce)
      cancel('list')
      debounce = setTimeout(() => {
        query.limit = 200
        void loadList()
      }, 270)
    }
  )
  watch(
    () => [query.hours, query.client, query.user_id, query.live],
    (value, old) => {
      clearTimeout(debounce)
      query.limit = 200
      if (value[0] !== old[0]) chooseSession('')
      void loadList()
    }
  )
  watch(mode, (v) => {
    if (v === 'tree' && !turnID.value && turns.value.length)
      chooseTurn(turns.value[turns.value.length - 1].id)
  })
  watch(auxiliary, (show) => {
    if (!show && requestID.value && !selected.value) chooseRequest('')
  })
  function receive(change: Changes) {
    if (change.progress?.includes(requestID.value)) void loadDetail(true)
    if (!change.reset && !change.rows?.length && !change.removed?.length) return
    if (
      sessionID.value &&
      (change.reset ||
        change.removed?.length ||
        change.rows?.some((row) => row.session === sessionID.value))
    )
      refreshHistory = true
    // Session previews remain on the HTTP API. Collapse bursts into one
    // query and keep a trailing refresh if a request is already pending.
    if (refreshTask) return
    refreshTask = setTimeout(() => {
      refreshTask = undefined
      if (!disposed && !inactive && realtime.value && !document.hidden) void loadList(true)
    }, 150)
  }
  onMounted(() => {
    void sessionsAPI
      .users()
      .then((v) => {
        if (!disposed) users.value = v
      })
      .catch(() => {})
    window.addEventListener('keydown', onKey)
  })
  onDeactivated(() => {
    inactive = true
    clearTimeout(refreshTask)
    refreshTask = undefined
    clearTimeout(debounce)
    for (const job of ['list', 'history', 'detail'] as const) cancel(job)
  })
  onActivated(() => {
    if (!inactive) return
    inactive = false
    if (!realtime.value) {
      if (!page.value) refresh()
      else if (requestID.value && !detail.value) void loadDetail()
    }
  })
  onBeforeUnmount(() => {
    disposed = true
    for (const job of ['list', 'history', 'detail'] as const) cancel(job)
    clearTimeout(refreshTask)
    clearTimeout(debounce)
    window.removeEventListener('keydown', onKey)
  })
  const { connection, reconnect } = useSessionStream(() => realtime.value, refresh, receive)
  return {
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
    loadHistory,
    loadDetail
  }
}
