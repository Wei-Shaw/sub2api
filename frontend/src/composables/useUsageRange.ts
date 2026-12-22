import { computed, shallowRef } from 'vue'
import { useRoute } from 'vue-router'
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

function parseCutoff(value: string) {
  // Date.parse alone accepts local times and normalizes impossible dates.
  const cutoff = value.trim()
  if (!/^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/.test(cutoff) ||
      !isCalendarDate(cutoff.slice(0, 10))) return
  const date = new Date(cutoff)
  if (!Number.isFinite(date.getTime())) return
  const iso = minuteISO(date)
  // Neither bound may be Go's zero time, which means an omitted filter.
  if (iso === '0001-01-01T00:00:00.000Z' || iso === '0001-01-02T00:00:00.000Z') return
  return iso
}

// Local dates are for the picker only. The query window spans 24 elapsed hours, even across DST.
function rollingDates(asOf: string) {
  const end = new Date(asOf)
  return {
    startDate: formatDateLocalInput(new Date(end.getTime() - 24 * 60 * 60 * 1000)),
    endDate: formatDateLocalInput(end),
  }
}

type CalendarDates = { startDate: string; endDate: string }
export type UsageRangeSelection = CalendarDates & { preset: string | null }

export function usageExportName(range: UsageRangeParams, extension: 'csv' | 'xlsx') {
  const window = range.as_of ? `24h_${range.as_of.replace(/:/g, '-')}` : `${range.start_date}_to_${range.end_date}`
  return `usage_${window}.${extension}`
}

export function useUsageRange(initialDates?: CalendarDates) {
  // A selection is either a pinned instant or a pair of calendar dates, never both.
  const selection = shallowRef<string | CalendarDates>(initialDates ?? minuteISO())
  const asOf = computed(() => typeof selection.value === 'string' ? selection.value : undefined)
  const dates = computed(() => typeof selection.value === 'string' ? rollingDates(selection.value) : selection.value)
  const rangeParams = computed(() => asOf.value
    ? { period: '24h' as const, as_of: asOf.value }
    : { start_date: dates.value.startDate, end_date: dates.value.endDate })

  const rangeKey = computed(() => asOf.value ?? `${dates.value.startDate}/${dates.value.endDate}`)

  function selectRolling(cutoff?: string) {
    const next = cutoff === undefined ? minuteISO() : parseCutoff(cutoff)
    if (!next) return false
    selection.value = next
    return true
  }

  function select({ startDate, endDate, preset }: UsageRangeSelection) {
    if (preset === 'last24Hours') selectRolling()
    else selection.value = { startDate, endDate }
  }

  function refresh() {
    const previous = asOf.value
    if (previous) selectRolling()
    return previous !== asOf.value
  }

  return { asOf, dates, rangeKey, rangeParams, select, selectRolling, refresh }
}

// Read the dashboard link once. Subsequent selections belong to this page.
export function useLinkedUsageRange(onInvalidCutoff: () => void, allowPartialDates = false) {
  const range = useUsageRange()
  const { period, as_of, start_date, end_date } = useRoute().query
  if (period === '24h' || as_of !== undefined) {
    if (start_date !== undefined || end_date !== undefined || period !== '24h' ||
        typeof as_of !== 'string' || !range.selectRolling(as_of)) onInvalidCutoff()
  } else if (start_date !== undefined || end_date !== undefined) {
    // Older admin links may supply only one date. Cleanup still requires both.
    const startDate = start_date === undefined && allowPartialDates ? range.dates.value.startDate : start_date
    const endDate = end_date === undefined && allowPartialDates ? range.dates.value.endDate : end_date
    if (typeof startDate === 'string' && typeof endDate === 'string' && startDate && endDate) {
      range.select({ startDate, endDate, preset: null })
    }
  }
  return range
}
