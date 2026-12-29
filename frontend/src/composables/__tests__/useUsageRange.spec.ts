import { afterEach, describe, expect, it, vi } from 'vitest'
import { rollingStart } from '@/utils/usagePeriods'
import { usageExportName, useUsageRange } from '../useUsageRange'

afterEach(() => vi.useRealTimers())

describe('usage ranges', () => {
  it.each([
    ['1h', '2026-03-08T06:30:00.000Z'], ['6h', '2026-03-08T01:30:00.000Z'],
    ['12h', '2026-03-07T19:30:00.000Z'], ['24h', '2026-03-07T07:30:00.000Z'],
  ] as const)('pins and refreshes %s independently', (period, start) => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-03-08T07:30:56Z'))
    const range = useUsageRange()
    const initialKey = range.rangeKey.value
    range.select({ period })
    expect(range.rangeParams.value).toEqual({ period, as_of: '2026-03-08T07:30:00.000Z' })
    expect(rollingStart(Date.parse(range.pickerProps.value.asOf!), period)).toBe(Date.parse(start))
    expect(range.rangeKey.value === initialKey).toBe(period === '24h')
    expect(range.granularity.value).toBe('hour')
    range.granularity.value = 'day'
    vi.advanceTimersByTime(121000)
    expect(range.refresh()).toBe(true)
    expect(range.granularity.value).toBe('day')
    expect(range.rangeParams.value).toEqual({ period, as_of: '2026-03-08T07:32:00.000Z' })
    expect(usageExportName(range.rangeParams.value, 'csv')).toBe(`usage_${period}_2026-03-08T07-32-00.000Z.csv`)
  })

  it('pins the last complete minute across midnight until an explicit refresh or re-selection', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-31T23:59:59.999Z'))
    const range = useUsageRange()
    vi.setSystemTime(new Date('2027-01-01T00:01:30Z'))
    expect(range.rangeParams.value).toStrictEqual({ period: '24h', as_of: '2026-12-31T23:59:00.000Z' })
    range.refresh()
    expect(range.rangeParams.value).toStrictEqual({ period: '24h', as_of: '2027-01-01T00:01:00.000Z' })
    vi.setSystemTime(new Date('2027-01-01T00:02:01Z'))
    range.select({ period: '24h' })
    expect(range.rangeParams.value).toStrictEqual({ period: '24h', as_of: '2027-01-01T00:02:00.000Z' })
  })

  it.each(['2026-08-04T23:57:35Z', '2026-08-05T07:57:59.999999+08:00', '2026-08-04T20:27:01-03:30'])(
    'pins %s to the same UTC minute', (input) => {
      const range = useUsageRange()
      expect(range.select({ period: '24h' }, input)).toBe(true)
      expect(range.rangeParams.value).toEqual({ period: '24h', as_of: '2026-08-04T23:57:00.000Z' })
    }
  )

  it('rejects invalid dates, missing timezones and zero bounds without changing the selection', () => {
    const range = useUsageRange()
    const initial = range.rangeParams.value.as_of
    for (const input of ['2026-02-30T00:00:00Z', '2026-01-01T00:00:00', '2026-01-01T24:00:00Z',
      '0001-01-01T00:00:30Z', '0001-01-02T08:00:59+08:00']) {
      expect(range.select({ period: '24h' }, input)).toBe(false)
      expect(range.rangeParams.value.as_of).toBe(initial)
    }
  })

  it('projects an exclusive midnight cutoff onto the last included date', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(2027, 0, 1, 0, 0, 37))
    const range = useUsageRange()
    expect(range.pickerProps.value).toMatchObject({ startDate: '2026-12-31', endDate: '2026-12-31' })
    expect(range.refresh()).toBe(false)
  })

  it('keeps manual calendar dates even if they exactly match the rolling window', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(2026, 0, 1, 12, 45, 58))
    const range = useUsageRange()
    const { startDate, endDate } = range.pickerProps.value
    range.select({ startDate, endDate })
    range.refresh()
    expect(range.rangeParams.value).toStrictEqual({ start_date: '2025-12-31', end_date: '2026-01-01' })
  })
})
