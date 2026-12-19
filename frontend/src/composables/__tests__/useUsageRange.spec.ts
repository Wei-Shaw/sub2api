import { afterEach, describe, expect, it, vi } from 'vitest'
import { useUsageRange } from '../useUsageRange'

afterEach(() => vi.useRealTimers())

describe('usage ranges', () => {
  it('pins the last complete minute across midnight until an explicit refresh or re-selection', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-31T23:59:59.999Z'))
    const range = useUsageRange()
    vi.setSystemTime(new Date('2027-01-01T00:01:30Z'))
    expect(range.rangeParams.value).toStrictEqual({ period: '24h', as_of: '2026-12-31T23:59:00.000Z' })
    range.refresh()
    expect(range.rangeParams.value).toStrictEqual({ period: '24h', as_of: '2027-01-01T00:01:00.000Z' })
    vi.setSystemTime(new Date('2027-01-01T00:02:01Z'))
    range.select({ ...range.dates.value, preset: 'last24Hours' })
    expect(range.rangeParams.value).toStrictEqual({ period: '24h', as_of: '2027-01-01T00:02:00.000Z' })
  })

  it.each(['2026-08-04T23:57:35Z', '2026-08-05T07:57:59.999999+08:00', '2026-08-04T20:27:01-03:30'])(
    'pins %s to the same UTC minute', (input) => {
      const range = useUsageRange()
      expect(range.selectRolling(input)).toBe(true)
      expect(range.rangeParams.value).toEqual({ period: '24h', as_of: '2026-08-04T23:57:00.000Z' })
    }
  )

  it('rejects invalid dates, missing timezones and zero bounds without changing the selection', () => {
    const range = useUsageRange()
    const initial = range.asOf.value
    for (const input of ['2026-02-30T00:00:00Z', '2026-01-01T00:00:00', '2026-01-01T24:00:00Z',
      '0001-01-01T00:00:30Z', '0001-01-02T08:00:59+08:00']) {
      expect(range.selectRolling(input)).toBe(false)
      expect(range.asOf.value).toBe(initial)
    }
  })

  it('keeps manual calendar dates even if they exactly match the rolling window', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(2026, 0, 1, 12, 45, 58))
    const range = useUsageRange()
    range.select({ ...range.dates.value, preset: null })
    range.refresh()
    expect(range.rangeParams.value).toStrictEqual({ start_date: '2025-12-31', end_date: '2026-01-01' })
  })
})
