export const rollingLabels = {
  '1h': 'dates.lastHour',
  '6h': 'dates.last6Hours',
  '12h': 'dates.last12Hours',
  '24h': 'dates.last24Hours',
} as const

export type UsagePeriod = keyof typeof rollingLabels
export const rollingPeriods = Object.keys(rollingLabels) as UsagePeriod[]

export function isUsagePeriod(value: unknown): value is UsagePeriod {
  return typeof value === 'string' && Object.prototype.hasOwnProperty.call(rollingLabels, value)
}

export function rollingStart(end: number, period: UsagePeriod = '24h') {
  return end - parseInt(period, 10) * 3_600_000
}
