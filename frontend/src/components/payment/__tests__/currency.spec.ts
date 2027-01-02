import { describe, expect, it, vi } from 'vitest'
import { currencySymbol, formatPaymentAmount } from '../currency'

const { appLocale } = vi.hoisted(() => ({ appLocale: { value: 'en' } }))
vi.mock('@/i18n', () => ({ getLocale: () => appLocale.value }))

describe('formatPaymentAmount', () => {
  it('uses the currency default fraction digits', () => {
    expect(formatPaymentAmount(100, 'JPY', 'en-US')).not.toContain('.00')
    expect(formatPaymentAmount(100, 'KRW', 'en-US')).not.toContain('.00')
    expect(formatPaymentAmount(100, 'HKD', 'en-US')).toContain('.00')
  })

  it('uses the Russian locale for the active interface and respects an explicit override', () => {
    appLocale.value = 'ru'
    try {
      expect(formatPaymentAmount(1234.56, 'USD')).toBe('1 234,56 $')
      expect(formatPaymentAmount(1234.56, 'USD', 'ru')).toBe('1 234,56 $')
      expect(formatPaymentAmount(1234.56, 'USD', 'en-US')).toBe('$1,234.56')
    } finally {
      appLocale.value = 'en'
    }
  })
})

describe('currencySymbol', () => {
  it('maps common payment currencies and falls back safely', () => {
    expect(currencySymbol('USD')).toBe('$')
    expect(currencySymbol('cny')).toBe('¥')
    expect(currencySymbol('EUR')).toBe('€')
    expect(currencySymbol('')).toBe('¥')
    expect(currencySymbol('XYZ')).toBe('XYZ')
  })
})
