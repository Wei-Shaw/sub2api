import { describe, expect, it } from 'vitest'
import { bodyDiff } from '../diff'
import { curl, format, headerRows, headerText, highlight, preview } from '../packets'
import { groupHistory, chunks, mergeRows } from '../history'
import { columns, csv, facts, family, groups, interval, summary } from '../usage'
import type { Packet, RequestRow, UsageRow } from '@/api/admin/sessions'

describe('session inspection', () => {
  it('normalizes JSON syntax, annotates line numbers and skips distant context', () => {
    expect(bodyDiff('{"z":1,"k":"\\u003c"}', '{"k":"<","z":1}')).toEqual([])
    expect(bodyDiff('plain', 'other')).toBeNull()
    const left = Array.from({ length: 50 }, (_, i) => i)
    const right = left.slice()
    right[5] = 99
    right[45] = 88
    const diff = bodyDiff(JSON.stringify(left), JSON.stringify(right))!
    expect(diff.filter((r) => r.type === 'gap')).toHaveLength(1)
    expect(diff.filter((r) => r.type === 'same')).toHaveLength(12)
    expect(diff.find((r) => r.type === 'remove')).toMatchObject({ old: 7, text: '  5,' })
    expect(diff.find((r) => r.type === 'add')).toMatchObject({ next: 7, text: '  99,' })
    expect(bodyDiff('[]', JSON.stringify(Array(601).fill('x')))).toBeNull()
  })
  it('handles insertions, removals, and repeated lines', () => {
    for (const [a, b] of [
      ['[1,2,3]', '[2,3]'],
      ['[2,3]', '[1,2,3]'],
      ['{"a":1}', '{"b":2}'],
      ['[1,1,1]', '[1,0,1]'],
      ['[]', '[1]']
    ]) {
      const rows = bodyDiff(a, b)!
      expect(rows.filter((r) => r.type !== 'add').map((r) => r.text)).toEqual(
        JSON.stringify(JSON.parse(a), null, 2).split('\n')
      )
      expect(rows.filter((r) => r.type !== 'remove').map((r) => r.text)).toEqual(
        JSON.stringify(JSON.parse(b), null, 2).split('\n')
      )
    }
  })
  it('keeps redactions, omits transport headers and quotes shell arguments', () => {
    const a: Packet = {
      url: 'https://example.invalid/v1/messages?q=test',
      method: 'POST',
      size: 42,
      headers: {
        Authorization: ['Bearer [REDACTED #1]'],
        'Content-Length': ['42'],
        'X-Test': ['one', 'two']
      },
      body: "it's a sample"
    }
    const b: Packet = {
      ...a,
      headers: { authorization: ['Bearer [REDACTED #2]'], Extra: ['yes'] },
      body: '',
      unchanged: true
    }
    expect(headerText(a)).toContain('POST /v1/messages?q=test HTTP/1.1\r\n')
    expect(headerText(a)).toContain('X-Test: one\r\nX-Test: two')
    expect(headerText({ status: 429, size: 0, headers: {} })).toBe('HTTP/1.1 429 Too Many Requests')
    expect(headerRows(b, a)).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          name: 'authorization',
          changed: true,
          old: 'Bearer [REDACTED #1]'
        }),
        expect.objectContaining({ name: 'X-Test', changed: true, value: undefined }),
        expect.objectContaining({ name: 'Extra', changed: true, old: undefined })
      ])
    )
    expect(curl(b, a)).toContain("'it'\\''s a sample'")
    expect(curl(b, a)).toContain('[REDACTED #2]')
    expect(curl(a, a)).not.toContain('Content-Length')
  })
  it('previews long strings, preserves raw SSE and never renders input HTML', () => {
    const raw = 'data: {"text":"a\\nb"}\n\ndata: [DONE]'
    expect(format(raw, 'raw')).toBe(raw)
    expect(format(raw, 'wrap')).toContain('a\nb')
    expect(format(raw, 'pretty')).toContain('  "text": "a\\nb"')
    const long = JSON.stringify({ text: 'x'.repeat(6000) })
    expect(preview(long)).toContain('…')
    expect(format(long, 'pretty')).toContain('x'.repeat(6000))
    expect(highlight('<img src=x onerror=alert(0)>')).not.toContain('<img')
  })
  it('groups continuations, subagents and auxiliaries without conflating their history', () => {
    const item = (i: number, n: number, overrides: Partial<RequestRow> = {}) =>
      ({
        id: String(i),
        started: '2026-01-01T00:00:0' + i + 'Z',
        message_count: n,
        tools: [],
        ...overrides
      }) as RequestRow
    const data = [
      item(1, 1),
      item(2, 3, { prompt: 'hi' }),
      item(3, 20, { agent: 'x' }),
      item(4, 22, { agent: 'x' }),
      item(5, 5, { auxiliary: true }),
      item(6, 5),
      item(7, 1, { incremental: true, prompt: 'follow up' })
    ]
    const turns = groupHistory(data)
    expect(turns.map((r) => r.index)).toEqual([0, 1, 2])
    expect(turns[1].items.map((r) => r.fresh)).toEqual([2, null, 2, 2, 2])
    expect(chunks(turns[1], false).map((r) => r.items.length)).toEqual([1, 2, 1])
    expect(chunks(turns[1], true)).toHaveLength(4)
    expect(turns[2].items[0].fresh).toBe(1)
    expect(mergeRows([item(1, 1, { live: true })], data)).toHaveLength(7)
    expect(groupHistory(data, 77).map((turn) => turn.index)).toEqual([75, 76, 77])
    expect(turns[1].main).toBe(2)
    expect(turns[1].items.at(-1)?.order).toBe(2)
    expect(turns[2].items[0].order).toBe(1)
    const ordered = mergeRows(
      [],
      [
        item(5, 1, { started: '2026-01-02T00:00:00.000002Z' }),
        item(4, 1, { started: '2026-01-02T00:00:00.000009Z' }),
        item(6, 1, { started: '2026-01-02T00:00:02+08:00' })
      ]
    )
    expect(ordered.map((r) => r.id)).toEqual(['6', '5', '4'])
  })
})

describe('usage matrix', () => {
  it('merges suffixes, applies longest price prefix and collects long-tail models', () => {
    expect(family('text-2026-03-12-high[1m]')).toBe('text')
    const input = Array.from(
      { length: 14 },
      (_, i) =>
        ({
          model: 'text-' + i,
          user: 'A',
          user_id: 1,
          group_id: 2,
          group: 'G',
          key_id: 1,
          key_name: 'K',
          input: 1000000,
          cached: 0,
          output: 0,
          requests: 1,
          failures: 0,
          duration_ms: 0,
          coding: i % 2 === 0,
          last_used: ''
        }) as UsageRow
    )
    const data = facts(
      input,
      {},
      [
        { prefix: 'text', input: 1, cached: 0, output: 0 },
        { prefix: 'text-12', input: 2, cached: 0, output: 0 }
      ],
      'cost',
      true
    )
    const cols = columns(data, 'Other')
    expect(cols).toHaveLength(12)
    expect(cols[11].rows).toHaveLength(3)
    expect(summary(data)).toMatchObject({ cost: 15, business: 7, coding: 8 })
    expect(groups(data, 'employee')).toHaveLength(1)
    expect(groups(data, 'project')).toHaveLength(1)
    expect(groups(data, 'byModel')[0].label).toBe('text-12')
  })
  it('protects spreadsheet cells and uses calendar days', () => {
    const text = csv([[' =1+2', '@cmd', 'a"b', -1]])
    expect(text).toContain(`"' =1+2","'@cmd","a""b","-1"`)
    expect(interval('week', '', '', new Date(2026, 0, 3))).toEqual({
      from: '2025-12-28',
      to: '2026-01-03'
    })
    expect(interval('yesterday', '', '', new Date(2026, 0, 1))).toEqual({
      from: '2025-12-31',
      to: '2025-12-31'
    })
  })
})
