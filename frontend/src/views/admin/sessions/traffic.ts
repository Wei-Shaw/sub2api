import type { TrafficPage, TrafficRow, SessionQuery } from '@/api/admin/sessions'
import type { Changes } from './useSessionStream'

export const trafficLimit = 100

// Mirror the gateway's (started_at, id) ordering, including sub-millisecond
// ties. Only completed rows count towards the history cursor.
function newest(a: TrafficRow, b: TrafficRow) {
  const diff = Date.parse(b.started) - Date.parse(a.started)
  if (diff) return diff
  const nanos = (s: string) => (/\.(\d+)/.exec(s)?.[1] ?? '').padEnd(9, '0')
  const aa = nanos(a.started)
  const bb = nanos(b.started)
  if (aa !== bb) return aa > bb ? -1 : 1
  return a.id === b.id ? 0 : a.id > b.id ? -1 : 1
}

export function mergeTraffic(
  page: TrafficPage,
  update: Changes,
  filters: Omit<SessionQuery, 'limit' | 'q'> & { hide_auxiliary: boolean }
): TrafficPage {
  const byID = new Map(page.items.map((row) => [row.id, row]))
  for (const id of update.removed || []) byID.delete(id)
  for (const row of update.rows || []) {
    // A response already present in the snapshot wins over an older live frame.
    const prior = byID.get(row.id)
    if (prior && !prior.live && row.live) continue
    byID.set(row.id, row)
  }
  const live: TrafficRow[] = []
  const done: TrafficRow[] = []
  const since = Date.now() - filters.hours * 3600000
  for (const r of byID.values()) {
    if (
      Date.parse(r.started) < since ||
      (filters.client && filters.client !== r.client) ||
      (filters.user_id && filters.user_id !== r.user_id) ||
      (filters.hide_auxiliary && r.auxiliary) ||
      (filters.live && !r.live)
    )
      continue
    if (r.live) live.push(r)
    else done.push(r)
  }
  live.sort(newest)
  done.sort(newest)
  const next =
    (page.next || done.length > trafficLimit) && done.length >= trafficLimit
      ? done[trafficLimit - 1].id
      : ''
  return {
    ...page,
    items: [...live, ...done.slice(0, trafficLimit)],
    next,
    dropped: update.dropped
  }
}
