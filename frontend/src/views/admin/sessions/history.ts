import type { RequestRow } from '@/api/admin/sessions'

export type Tab = 'received' | 'sent' | 'returned' | 'tools'
export interface Row extends RequestRow {
  fresh: number | null
  turn: string
  order: number
}
export interface Turn {
  id: string
  index: number
  prompt: string
  items: Row[]
  agents: Set<string>
  main: number
  failed: boolean
  tools: number
  live: boolean
}

export function groupHistory(rows: RequestRow[], totalTurns = 0): Turn[] {
  const turns: Turn[] = []
  const counts = new Map<string, number>()
  let turn: Turn | undefined
  // A history page can begin halfway through a turn. Keep the question
  // numbers stable when older requests are prepended.
  let number = Math.max(
    0,
    totalTurns - rows.filter((r) => !r.agent && !r.auxiliary && r.prompt).length
  )
  for (const row of rows) {
    const actor = row.agent || ''
    const prev = counts.get(actor)
    const n = row.message_count
    const fresh = row.incremental ? n : prev !== undefined && n >= prev ? n - prev : null
    if (!row.auxiliary && n) counts.set(actor, n)
    const prompt = row.agent || row.auxiliary ? '' : row.prompt
    if (!turn || prompt) {
      turn = {
        id: row.id,
        index: prompt ? ++number : number,
        prompt,
        items: [],
        agents: new Set(),
        main: 0,
        failed: false,
        tools: 0,
        live: false
      }
      turns.push(turn)
    }
    if (!actor && !row.auxiliary) {
      turn.main++
      turn.failed = row.failed
    }
    turn.items.push({ ...row, fresh, turn: turn.id, order: turn.main })
    if (actor) turn.agents.add(actor)
    if (row.live) turn.live = true
    turn.tools += row.tools.length
  }
  return turns
}

export function chunks(turn: Turn, aux: boolean) {
  const groups: { agent?: string; items: Row[]; tools: number; live: boolean }[] = []
  for (const row of turn.items) {
    if (!aux && row.auxiliary) continue
    const prev = groups[groups.length - 1]
    if (row.agent && prev?.agent === row.agent) {
      prev.items.push(row)
      prev.tools += row.tools.length
      prev.live ||= row.live
    } else groups.push({ agent: row.agent, items: [row], tools: row.tools.length, live: row.live })
  }
  return groups
}

// Date.parse truncates fractional seconds to milliseconds. Preserve the
// original timestamp precision for adjacent requests in the same millisecond.
function fraction(value: string) {
  return Number((value.match(/\.(\d+)/)?.[1] || '').padEnd(9, '0'))
}

export function mergeRows(rows: RequestRow[], incoming: RequestRow[]) {
  const byID = new Map(rows.filter((item) => !item.live).map((item) => [item.id, item]))
  for (const item of incoming) byID.set(item.id, item)
  return Array.from(byID.values()).sort(
    (a, b) =>
      Date.parse(a.started) - Date.parse(b.started) ||
      fraction(a.started) - fraction(b.started) ||
      a.id.localeCompare(b.id)
  )
}

export const time = (v: string) => new Date(v).toLocaleTimeString([], { hour12: false })
export const elapsed = (ms: number) => (ms < 1000 ? ms + ' ms' : (ms / 1000).toFixed(1) + ' s')
export const count = (n: number) => n.toLocaleString()
export const model = (r: RequestRow) => r.upstream_model || r.model
export const shortID = (id: string) => id.slice(0, 8)
export const bytes = (n: number) =>
  n < 1024
    ? n + ' B'
    : n < 1048576
      ? (n / 1024).toFixed(1) + ' KB'
      : (n / 1048576).toFixed(1) + ' MB'
