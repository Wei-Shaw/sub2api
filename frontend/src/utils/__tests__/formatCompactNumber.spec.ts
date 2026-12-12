import { describe, expect, it, vi } from 'vitest'
import { formatBytes, formatCompactNumber, formatCostFixed, formatCurrency, formatNumber, formatNumberLocaleString, formatPercent, formatTokensK } from '../format'
import { formatCacheTokens } from '../formatters'

const { locale } = vi.hoisted(() => ({ locale: { value: 'en' } }))
vi.mock('@/i18n', () => ({ getLocale: () => locale.value }))

describe('formatCompactNumber', () => {
  it('formats boundary values with K/M/B', () => {
    expect(formatCompactNumber(0)).toBe('0')
    expect(formatCompactNumber(999)).toBe('999')
    expect(formatCompactNumber(1000)).toBe('1.0K')
    expect(formatCompactNumber(999999)).toBe('1000.0K')
    expect(formatCompactNumber(1000000)).toBe('1.0M')
    expect(formatCompactNumber(1000000000)).toBe('1.0B')
  })

  it('supports disabling billion unit (requests style)', () => {
    expect(formatCompactNumber(1000000000, { allowBillions: false })).toBe('1000.0M')
  })

  it('returns 0 for nullish input', () => {
    expect(formatCompactNumber(null)).toBe('0')
    expect(formatCompactNumber(undefined)).toBe('0')
  })

  it('uses Russian separators and compact units for display', () => {
    locale.value = 'ru'
    try {
      expect(formatNumber(12345)).toBe('12,3 тыс.')
      expect(formatNumberLocaleString(12345.5)).toBe('12 345,5')
      expect(formatCompactNumber(1250)).toBe('1,3 тыс.')
      expect(formatCompactNumber(1_000_000_000, { allowBillions: false })).toBe('1 000,0 млн')
      expect(formatTokensK(1250)).toBe('1,3 тыс.')
      expect(formatCacheTokens(1250)).toBe('1,3 тыс.')
      expect(formatCostFixed(1234.5, 2)).toBe('1 234,50')
      expect(formatCurrency(0.005)).toBe('0,005000 $')
      expect(formatCurrency(null)).toBe('0,00 $')
      expect(formatPercent(0.6518, 2)).toBe('65,18 %')
      expect(formatPercent(0, 0)).toBe('0 %')
      expect(formatBytes(1536)).toBe('1,5 КБ')
    } finally {
      locale.value = 'en'
    }
  })

  it('keeps the English currency and number formats', () => {
    expect(formatNumberLocaleString(12345.5)).toBe((12345.5).toLocaleString())
    expect(formatTokensK(1250)).toBe('1.3K')
    expect(formatCacheTokens(1250)).toBe('1.3K')
    expect(formatCostFixed(1234.5, 2)).toBe('1234.50')
    expect(formatCurrency(0.005)).toBe('$0.005000')
    expect(formatCurrency(null)).toBe('$0.00')
  })
})
