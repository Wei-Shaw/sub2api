import { computed, ref, shallowRef } from 'vue'
import { useRoute } from 'vue-router'
import { isUsagePeriod, rollingStart, type UsagePeriod } from '@/utils/usagePeriods'
import type { UsageRangeParams } from '@/types'
import { formatDateLocalInput } from '@/utils/format'

function minuteISO(date = new Date()): string {
  date.setUTCSeconds(0, 0)
  return date.toISOString()
}

export function isCalendarDate(date: string) {
  return /^\d{4}-\d{2}-\d{2}$/.test(date) && Number.isFinite(Date.parse(date)) &&
    new Date(date).toISOString().slice(0, 10) === date
}

function parseCutoff(value: string, period: UsagePeriod) {
  // Date.parse alone accepts local times and normalizes impossible dates.
  const cutoff = value.trim()
  if (!/^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/.test(cutoff) ||
      !isCalendarDate(cutoff.slice(0, 10))) return
  const date = new Date(cutoff)
  if (!Number.isFinite(date.getTime())) return
  const iso = minuteISO(date)
  // Neither bound may be Go's zero time, which means an omitted filter.
  if (iso === '0001-01-01T00:00:00.000Z' || rollingStart(date.getTime(), period) === Date.parse('0001-01-01T00:00:00Z')) return
  return iso
}

type CalendarDates = { startDate: string; endDate: string }
export type UsageRangeSelection = CalendarDates | { period: UsagePeriod }

function queryParams(range: UsageRangeSelection, cutoff?: string) {
  return 'period' in range
    ? { period: range.period, as_of: cutoff ?? minuteISO() }
    : { start_date: range.startDate, end_date: range.endDate }
}

export function usageExportName(range: UsageRangeParams, extension: 'csv' | 'xlsx') {
  const window = range.as_of ? `${range.period}_${range.as_of.replace(/:/g, '-')}` : `${range.start_date}_to_${range.end_date}`
  return `usage_${window}.${extension}`
}

export function useUsageRange(initial: UsageRangeSelection = { period: '24h' }) {
  // Store only the actual query. Calendar inputs are a projection, never a second clock.
  const rangeParams = shallowRef(queryParams(initial))
  const granularity = ref(rangeGranularity())
  const pickerProps = computed(() => {
    const range = rangeParams.value
    if (!range.period) return { startDate: range.start_date, endDate: range.end_date }
    const end = Date.parse(range.as_of)
    return {
      period: range.period, asOf: range.as_of,
      startDate: formatDateLocalInput(new Date(rollingStart(end, range.period))),
      endDate: formatDateLocalInput(new Date(end - 1)), // exclusive cutoff, including at midnight
    }
  })
  const rangeKey = computed(() => {
    const r = rangeParams.value
    return r.period ? `${r.period}/${r.as_of}` : `${r.start_date}/${r.end_date}`
  })

  // Compare date-only labels in UTC, not elapsed local time across a DST transition.
  function rangeGranularity(): 'hour' | 'day' {
    const r = rangeParams.value
    return r.period || Date.parse(r.end_date) - Date.parse(r.start_date) <= 86_400_000 ? 'hour' : 'day'
  }

  function select(range: UsageRangeSelection, cutoff?: string) {
    if ('period' in range && cutoff !== undefined) {
      cutoff = parseCutoff(cutoff, range.period)
      if (!cutoff) return false
    }
    rangeParams.value = queryParams(range, cutoff)
    granularity.value = rangeGranularity()
    return true
  }

  // Refresh moves only a rolling cutoff, preserving a manually chosen granularity.
  function refresh() {
    const { period, as_of } = rangeParams.value
    if (!period) return false
    const next = queryParams({ period })
    if (next.as_of === as_of) return false
    rangeParams.value = next
    return true
  }

  return { pickerProps, rangeKey, rangeParams, granularity, select, refresh }
}

// Read the dashboard link once. Subsequent selections belong to this page.
export function useLinkedUsageRange(onInvalidCutoff: () => void, allowPartialDates = false) {
  const range = useUsageRange()
  const { period, as_of, start_date, end_date } = useRoute().query
  const rolling = isUsagePeriod(period)
  if (rolling || as_of !== undefined) {
    if (start_date !== undefined || end_date !== undefined || !rolling ||
        typeof as_of !== 'string' || !range.select({ period }, as_of)) onInvalidCutoff()
  } else if (start_date !== undefined || end_date !== undefined) {
    // Older admin links may supply only one date. Cleanup still requires both.
    const startDate = start_date === undefined && allowPartialDates ? range.pickerProps.value.startDate : start_date
    const endDate = end_date === undefined && allowPartialDates ? range.pickerProps.value.endDate : end_date
    if (typeof startDate === 'string' && typeof endDate === 'string' && startDate && endDate) {
      range.select({ startDate, endDate })
    }
  }
  return range
}
