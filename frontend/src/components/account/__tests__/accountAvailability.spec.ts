import { describe, expect, it } from 'vitest'
import { currentAccountClosure, formatAccountScheduleResume } from '../accountAvailability'

describe('account schedule reopening', () => {
  it('merges overlapping and touching windows across midnight and the week boundary', () => {
    const now = Date.parse('2026-11-22T23:00:00+08:00')
    const windows = [
      { days: [7], start: '22:00', end: '01:00' },
      { days: [1], start: '00:30', end: '02:00' },
      { days: [1], start: '02:00', end: '03:00' },
      { days: [1], start: '03:01', end: '08:00' }
    ]
    const resumesAt = Date.parse('2026-11-23T03:00:00+08:00')
    expect(currentAccountClosure(windows, now)).toEqual({ resumesAt })
    expect(currentAccountClosure(windows, Date.parse('2026-11-23T01:00:00+08:00'))).toEqual({ resumesAt })
    expect(currentAccountClosure(windows, resumesAt)).toBeUndefined()
    const label = formatAccountScheduleResume(resumesAt, now, 'zh-CN')
    expect(label).toMatch(/11\/23|11月23日/)
    expect(label).toContain('03:00')
  })

  it('has no reopening time during a full week closure', () => {
    const windows = [{ days: [1, 2, 3, 4, 5, 6, 7], start: '00:00', end: '00:00' }]
    expect(currentAccountClosure(windows, Date.parse('2026-11-16T14:00:00+08:00'))).toEqual({ resumesAt: null })
  })
})
