import { describe, expect, it, vi } from 'vitest'

import { formatDateLocalInput, formatDateTimeLocalInput, formatDateTimeToMinute, formatReasoningEffortMapping } from '../format'

const { locale } = vi.hoisted(() => ({ locale: { value: 'en' } }))
vi.mock('@/i18n', () => ({ getLocale: () => locale.value }))

describe('formatDateTimeToMinute', () => {
  it('formats local date and time without seconds', () => {
    const value = new Date(2026, 6, 19, 20, 30, 45)

    expect(formatDateTimeToMinute(value, 'en-GB')).toBe('19/07/2026, 20:30')
  })

  it('shows Russian day, month and time while keeping input and export formats stable', () => {
    const value = new Date(2026, 6, 19, 20, 30, 45)
    locale.value = 'ru'
    try {
      expect(formatDateTimeToMinute(value)).toBe('19.07.2026, 20:30')
      expect(formatDateLocalInput(value)).toBe('2026-07-19')
      expect(formatDateTimeLocalInput(value.getTime() / 1000)).toBe('2026-07-19T20:30')
      expect(formatReasoningEffortMapping('medium', 'xhigh')).toBe('Medium → XHigh')
    } finally {
      locale.value = 'en'
    }
  })

  it('returns an empty string for an invalid date', () => {
    expect(formatDateTimeToMinute(new Date('invalid'), 'en-GB')).toBe('')
  })
})
