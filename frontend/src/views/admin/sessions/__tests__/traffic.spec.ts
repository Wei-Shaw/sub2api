import { describe, expect, it } from 'vitest'
import type { TrafficPage, TrafficRow } from '@/api/admin/sessions'
import { mergeTraffic } from '../traffic'

const now = Date.now()
const row = (id: string, extra: Partial<TrafficRow> = {}) =>
  ({
    id,
    started: new Date(now).toISOString(),
    user_id: 3,
    client: 'Codex',
    group_id: 8,
    live: false,
    ...extra
  }) as TrafficRow
const empty: TrafficPage = {
  all_groups: true,
  enabled: true,
  retention_days: 7,
  dropped: 0,
  items: [],
  next: ''
}
const filter = { hours: 24, user_id: 0, client: '', live: false, hide_auxiliary: false }

describe('session traffic deltas', () => {
  it('pins live rows above one page and preserves the correct history cursor on completion', () => {
    const stored = Array.from({ length: 100 }, (_, i) =>
      row(String(1000 - i), { started: new Date(now - 1000 * (i + 1)).toISOString() })
    )
    const page = { ...empty, items: stored }
    const first = mergeTraffic(page, { rows: [row('new', { live: true })], dropped: 0 }, filter)
    expect(first.items[0].id).toBe('new')
    expect(first.items).toHaveLength(101)
    expect(first.next).toBe('')
    const done = mergeTraffic(first, { rows: [row('new', { status: 200 })], dropped: 0 }, filter)
    expect(done.items).toHaveLength(100)
    expect(done.next).toBe(stored[98].id)
    const stale = mergeTraffic(done, { rows: [row('new', { live: true })], dropped: 0 }, filter)
    expect(stale.items[0].live).toBe(false)
    expect(stale.next).toBe(done.next)
  })
  it('removes completed live-only rows, stale rows and calls that later resolve to hidden auxiliary requests', () => {
    const pending = row('watched', { live: true })
    const page = { ...empty, items: [pending] }
    const visible = mergeTraffic(
      page,
      {
        rows: [
          row('watched', { live: true, auxiliary: true }),
          row('other', { user_id: 42 }),
          row('ignored', { client: 'API' }),
          row('expired', { started: new Date(now - 48 * 3600000).toISOString() }),
          row('keep')
        ],
        dropped: 1
      },
      { ...filter, user_id: 3, client: 'Codex', hide_auxiliary: true }
    )
    expect(visible.items.map((r) => r.id)).toEqual(['keep'])
    expect(visible.dropped).toBe(1)
    expect(
      mergeTraffic(page, { rows: [row('watched')], dropped: 0 }, { ...filter, live: true }).items
    ).toEqual([])
    expect(mergeTraffic(page, { removed: ['watched'], dropped: 1 }, filter).items).toEqual([])
  })
  it('keeps local row ordering stable on ties and does not lose microseconds', () => {
    const stamp = new Date(now).toISOString().slice(0, -1)
    const rows = [
      row('c', { started: stamp + '000100Z' }),
      row('a', { started: stamp + '000900Z' }),
      row('b', { started: stamp + '000900Z' })
    ]
    expect(mergeTraffic(empty, { rows, dropped: 0 }, filter).items.map((r) => r.id)).toEqual([
      'b',
      'a',
      'c'
    ])
  })
})
