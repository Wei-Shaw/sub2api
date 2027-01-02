import { isObject, json } from './packets'

export interface Change {
  old?: number
  next?: number
  type: 'same' | 'add' | 'remove' | 'gap'
  text: string
}

function canonical(raw: string) {
  const obj = json(raw)
  if (obj === undefined) return null
  try {
    const text = JSON.stringify(
      obj,
      (_key, value) => {
        if (!isObject(value)) return value
        const ordered: Record<string, unknown> = Object.create(null)
        for (const key of Object.keys(value).sort()) ordered[key] = value[key]
        return ordered
      },
      2
    )
    return text.split('\n')
  } catch {
    return null
  }
}

// Bounded Myers shortest edit script. We retain the frontier for each depth
// (at most 600 edits) instead of building an N*M matrix of large messages.
function editPath(a: string[], b: string[], budget: number) {
  if (Math.abs(a.length - b.length) > budget) return null
  const offset = budget + 1
  const x = new Int32Array(2 * budget + 3)
  const frontier: Int32Array[] = []
  for (let depth = 0; depth <= budget; depth++) {
    frontier.push(x.slice())
    for (let k = -depth; k <= depth; k += 2) {
      const i = k + offset
      let left = k === -depth || (k !== depth && x[i - 1] < x[i + 1]) ? x[i + 1] : x[i - 1] + 1
      let right = left - k
      while (left < a.length && right < b.length && a[left] === b[right]) {
        left++
        right++
      }
      x[i] = left
      if (left < a.length || right < b.length) continue
      const rows: Change[] = []
      for (let d = depth; d >= 0; d--) {
        const prev = frontier[d]
        const diag = left - right
        const index = diag + offset
        const down = diag === -d || (diag !== d && prev[index - 1] < prev[index + 1])
        const prior = diag + (down ? 1 : -1)
        const l = prev[offset + prior],
          r = l - prior
        while (left > l && right > r) {
          rows.push({ old: left, next: right, type: 'same', text: a[left - 1] })
          left--
          right--
        }
        if (d === 0) break
        if (down) rows.push({ next: right, type: 'add', text: b[--right] })
        else rows.push({ old: left, type: 'remove', text: a[--left] })
      }
      return rows.reverse()
    }
  }
  return null
}

// null means show the complete outbound body. [] means only syntax changed.
export function bodyDiff(received: string, sent: string): Change[] | null {
  const a = canonical(received),
    b = canonical(sent)
  if (!a || !b || a.length + b.length > 300000) return null
  const rows = editPath(a, b, 600)
  if (!rows) return null
  const shown: Change[] = []
  let next = 0
  for (const [i, row] of rows.entries()) {
    if (row.type === 'same') continue
    const start = Math.max(0, i - 3)
    if (start > next && shown.length) shown.push({ type: 'gap', text: '⋯' })
    for (let at = Math.max(next, start); at <= Math.min(rows.length - 1, i + 3); at++)
      shown.push(rows[at])
    next = i + 4
  }
  return shown
}
