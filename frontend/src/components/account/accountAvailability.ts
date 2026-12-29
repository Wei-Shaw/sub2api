import type { AccountUnavailableWindow } from '@/types'

export function hasInvalidAccountUnavailableWindows(windows: AccountUnavailableWindow[]): boolean {
  return windows.some(({ days, start, end }) =>
    !days.length || !start || !end || (start === end && start !== '00:00')
  )
}

const minuteMs = 60_000
const dayMinutes = 24 * 60
const weekMinutes = 7 * dayMinutes
// Keep the same fixed UTC+8 clock as the gateway's account schedule.
const beijingOffsetMs = 8 * 60 * minuteMs

function clockMinutes(value: string): number {
  if (!/^(?:[01]\d|2[0-3]):[0-5]\d$/.test(value)) return NaN
  return Number(value.slice(0, 2)) * 60 + Number(value.slice(3))
}

// No object means open. A null resume means the windows cover the entire week.
export function currentAccountClosure(
  windows: AccountUnavailableWindow[] | undefined,
  now: number
): { resumesAt: number | null } | undefined {
  if (!windows?.length) return
  const beijing = new Date(now + beijingOffsetMs)
  const minute = ((beijing.getUTCDay() + 6) % 7) * dayMinutes
    + beijing.getUTCHours() * 60 + beijing.getUTCMinutes()
  const intervals: { start: number; end: number }[] = []

  for (const window of windows) {
    const start = clockMinutes(window.start)
    const end = clockMinutes(window.end)
    if (!Number.isFinite(start) || !Number.isFinite(end) || (start === end && start !== 0)) continue
    const endWithMidnight = end <= start ? end + dayMinutes : end
    for (const day of window.days) {
      if (day < 1 || day > 7) continue
      for (const week of [-weekMinutes, 0, weekMinutes]) {
        const offset = (day - 1) * dayMinutes + week
        if (offset + endWithMidnight > minute && offset + start < minute + weekMinutes) {
          intervals.push({ start: offset + start, end: offset + endWithMidnight })
        }
      }
    }
  }

  // Adjacent and overlapping windows are one uninterrupted closure.
  intervals.sort((a, b) => a.start - b.start)
  let end = minute
  for (const interval of intervals) {
    if (interval.start > end) break
    end = Math.max(end, interval.end)
  }
  if (end === minute) return
  if (end >= minute + weekMinutes) return { resumesAt: null }
  return { resumesAt: Math.floor(now / minuteMs) * minuteMs + (end - minute) * minuteMs }
}

export function formatAccountScheduleResume(resumesAt: number, now: number, locale: string): string {
  const dayMs = dayMinutes * minuteMs
  const isSameDay = Math.floor((resumesAt + beijingOffsetMs) / dayMs)
    === Math.floor((now + beijingOffsetMs) / dayMs)
  return new Intl.DateTimeFormat(locale, {
    timeZone: 'Asia/Shanghai',
    ...(isSameDay ? {} : { month: 'numeric', day: 'numeric' }),
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23'
  }).format(resumesAt)
}
