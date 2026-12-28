import type { ModelPrice, UsageRow } from '@/api/admin/sessions'

export type Unit = 'tokens' | 'count' | 'cost'
export type Dimension = 'employee' | 'project' | 'byModel'
export type Source = 'group' | 'personal' | 'program' | 'self'

export interface Fact extends UsageRow {
  source: Source
  sourceID: string
  sourceName: string
  family: string
  cost: number
  value: number
}
export const percent = (n: number, d: number) => (d ? ((100 * n) / d).toFixed(1) + '%' : '—')
export const ratio = (n: number, d: number) => (d ? n / d : 0)
export const money = (n: number) =>
  '¥' + n.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })
export const quantity = (n: number, unit: Unit) => (unit === 'cost' ? money(n) : n.toLocaleString())
export const userName = (r: UsageRow) => r.user || '#' + r.user_id

export function family(name: string) {
  return (
    name.replace(/(?:[-_.](?:low|medium|high|xhigh|\d{4}-\d{2}-\d{2}|\d{8})|\s*\[1m\])+$/i, '') ||
    name
  )
}

export function sourceOf(row: UsageRow): Source {
  if (!row.key_id) return 'self'
  if (/^(?:个人|personal\b|private\b)/i.test(row.key_name)) return 'personal'
  if (/^(?:程序|program\b|service\b)/i.test(row.key_name)) return 'program'
  if (row.group_id) return 'group'
  return row.coding ? 'personal' : 'program'
}

export function facts(
  rows: UsageRow[],
  catalog: Record<string, ModelPrice>,
  overrides: ModelPrice[],
  unit: Unit,
  merge: boolean
): Fact[] {
  const prices = [...overrides].sort((a, b) => b.prefix.length - a.prefix.length)
  return rows.map((row) => {
    const source = sourceOf(row)
    const sourceName =
      source === 'group'
        ? row.group || '#' + row.group_id
        : source === 'personal'
          ? row.key_name.replace(/[\s#_-]*\d+$/, '')
          : row.key_name
    const sourceID = source + ':' + (source === 'group' ? row.group_id : sourceName)
    const model = row.model.toLowerCase()
    const rate = prices.find((p) => model.startsWith(p.prefix.toLowerCase())) || catalog[row.model]
    const cost = rate
      ? (rate.input * row.input + rate.cached * row.cached + rate.output * row.output) / 1e6
      : 0
    const value =
      unit === 'tokens'
        ? row.input + row.cached + row.output
        : unit === 'cost'
          ? cost
          : row.requests
    return {
      ...row,
      source,
      sourceID,
      sourceName,
      family: merge ? family(row.model) : row.model,
      cost,
      value
    }
  })
}

export function summary(rows: Fact[]) {
  const out = {
    requests: 0,
    failures: 0,
    input: 0,
    cached: 0,
    output: 0,
    cost: 0,
    duration: 0,
    value: 0,
    coding: 0,
    business: 0,
    latest: '',
    users: new Set<number>(),
    sources: new Set<string>(),
    models: new Set<string>(),
    families: new Set<string>()
  }
  for (const r of rows) {
    out.requests += r.requests
    out.failures += r.failures
    out.input += r.input
    out.cached += r.cached
    out.output += r.output
    out.cost += r.cost
    out.duration += r.duration_ms
    out.value += r.value
    out[r.coding ? 'coding' : 'business'] += r.value
    out.users.add(r.user_id)
    if (r.source === 'group') out.sources.add(r.sourceID)
    out.models.add(r.model)
    out.families.add(family(r.model))
    if (r.last_used > out.latest) out.latest = r.last_used
  }
  return out
}
export type Totals = ReturnType<typeof summary>
export interface Group {
  id: string
  label: string
  rows: Fact[]
  totals: Totals
}

export function groups(items: Fact[], by: 'employee' | 'project' | 'byModel' | 'variant'): Group[] {
  const buckets = new Map<string, Group>()
  for (const row of items) {
    const [id, label] =
      by === 'employee'
        ? [String(row.user_id), userName(row)]
        : by === 'project'
          ? [row.sourceID, row.sourceName]
          : by === 'variant'
            ? [row.model, row.model]
            : [row.family, row.family]
    let group = buckets.get(id)
    if (!group) {
      group = { id, label, rows: [], totals: summary([]) }
      buckets.set(id, group)
    }
    group.rows.push(row)
  }
  for (const group of buckets.values()) group.totals = summary(group.rows)
  return [...buckets.values()].sort(
    (a, b) => b.totals.value - a.totals.value || a.label.localeCompare(b.label)
  )
}

export function columns(rows: Fact[], other: string) {
  const ordered = groups(rows, 'byModel')
  if (ordered.length <= 11) return ordered
  const tail = ordered.slice(11).flatMap((g) => g.rows)
  return [
    ...ordered.slice(0, 11),
    { id: '\0other', label: other, rows: tail, totals: summary(tail) }
  ]
}

export function cellMap(group: Group, columns: Group[]) {
  const shown = new Set(columns.map((c) => c.id))
  const byModel = new Map<string, Fact[]>()
  for (const row of group.rows) {
    const id = shown.has(row.family) ? row.family : '\0other'
    const items = byModel.get(id) || []
    items.push(row)
    byModel.set(id, items)
  }
  return columns.map((c) => summary(byModel.get(c.id) || []))
}

export function csv(data: (string | number)[][]) {
  const cell = (v: string | number) => {
    let s = String(v)
    if (typeof v === 'string' && /^(?:[\s\p{Cc}]*[=+\-@]|[\t\r\n])/u.test(s)) s = "'" + s
    return '"' + s.replace(/"/g, '""') + '"'
  }
  return '\uFEFF' + data.map((row) => row.map(cell).join(',')).join('\r\n')
}

export function day(value: Date) {
  return [
    value.getFullYear(),
    String(value.getMonth() + 1).padStart(2, '0'),
    String(value.getDate()).padStart(2, '0')
  ].join('-')
}
export function interval(range: string, from: string, to: string, now = new Date()) {
  const offset = (n: number) => day(new Date(now.getFullYear(), now.getMonth(), now.getDate() - n))
  if (range === 'custom') return { from, to }
  if (range === 'yesterday') return { from: offset(1), to: offset(1) }
  return {
    from: offset(({ today: 1, week: 7, month: 30, quarter: 90 }[range] || 7) - 1),
    to: offset(0)
  }
}
