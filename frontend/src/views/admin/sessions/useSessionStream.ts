import { onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from 'vue'
import { buildApiUrl } from '@/api/url'
import type { TrafficRow } from '@/api/admin/sessions'

export interface Changes {
  rows?: TrafficRow[]
  removed?: string[]
  progress?: string[]
  dropped: number
  reset?: boolean
}

type Connection = 'connecting' | 'live' | 'reconnecting' | 'disconnected' | 'streamDisabled'

// The server installs the subscription before sending ready. Every successful
// connection starts with an HTTP snapshot so gaps during reconnects are repaired.
export function useSessionStream(
  enabled: () => boolean,
  sync: () => void,
  receive: (batch: Changes) => void
) {
  const connection = ref<Connection>('connecting')
  let socket: WebSocket | undefined
  let timeout: ReturnType<typeof setTimeout> | undefined
  let retry: ReturnType<typeof setTimeout> | undefined
  let active = false
  let attempts = 0
  let initial = true

  const visible = () => active && enabled() && !document.hidden
  function close() {
    clearTimeout(timeout)
    clearTimeout(retry)
    const prev = socket
    socket = undefined
    prev?.close()
  }
  function lost(code: number) {
    close()
    if (!visible()) return
    if (initial || code === 4003) {
      initial = false
      sync()
    }
    if (code === 4001) {
      connection.value = 'streamDisabled'
      return
    }
    if (++attempts > 8) {
      connection.value = 'disconnected'
      return
    }
    connection.value = 'reconnecting'
    retry = setTimeout(connect, Math.min(30000, 500 * 2 ** (attempts - 1)) + Math.random() * 300)
  }
  function connect() {
    if (!visible() || socket) return
    const token = localStorage.getItem('auth_token')?.trim()
    if (!token || typeof WebSocket === 'undefined') {
      connection.value = 'disconnected'
      if (initial) sync()
      initial = false
      return
    }
    try {
      const url = new URL(buildApiUrl('/admin/sessions/ws'), window.location.origin)
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
      const ws = new WebSocket(url.toString(), ['sub2api-admin', `jwt.${token}`])
      socket = ws
      timeout = setTimeout(() => {
        if (socket === ws) lost(1006)
      }, 5000)
      ws.onmessage = ({ data }) => {
        if (socket !== ws || !visible()) return
        let change: Changes & { type: string }
        try {
          change = JSON.parse(data)
        } catch {
          lost(1002)
          return
        }
        if (change?.type === 'ready') {
          clearTimeout(timeout)
          initial = false
          attempts = 0
          connection.value = 'live'
          sync()
        } else if (change?.type === 'changes' && connection.value === 'live') {
          receive(change)
        }
      }
      ws.onclose = ({ code }) => {
        if (socket === ws) lost(code)
      }
    } catch {
      lost(1006)
    }
  }
  function reconnect() {
    close()
    if (!visible()) return
    initial = true
    attempts = 0
    connection.value = 'connecting'
    connect()
  }
  function onStorage(e: StorageEvent) {
    if (e.key === 'auth_token' || e.key === null) reconnect()
  }
  function start() {
    if (active) return
    active = true
    reconnect()
  }
  function stop() {
    active = false
    close()
  }
  watch(enabled, reconnect)
  onMounted(() => {
    document.addEventListener('visibilitychange', reconnect)
    window.addEventListener('online', reconnect)
    window.addEventListener('storage', onStorage)
    start()
  })
  onActivated(start)
  onDeactivated(stop)
  onBeforeUnmount(() => {
    stop()
    document.removeEventListener('visibilitychange', reconnect)
    window.removeEventListener('online', reconnect)
    window.removeEventListener('storage', onStorage)
  })
  return { connection, reconnect }
}
