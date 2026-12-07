import { getLocale } from '@/i18n'
import { formatCompactNumber, formatNumberLocaleString } from './format'

/**
 * 格式化缓存 token 数量（1K/1M 缩写）
 */
export function formatCacheTokens(tokens: number): string {
  if (tokens >= 1000) return formatCompactNumber(tokens, { allowBillions: false })
  return formatNumberLocaleString(tokens)
}

/**
 * 自适应精度格式化倍率：保留至多 4 位小数并去掉末尾多余的 0，
 * 但至少保留 2 位小数（0.035 -> "0.035"，0.3 -> "0.30"，1 -> "1.00"）
 */
export function formatMultiplier(val: number): string {
  const value = val < 0.0001 ? val.toPrecision(2) : val.toFixed(4).replace(/(\.\d{2}\d*?)0+$/, '$1')
  return getLocale() === 'ru' ? value.replace('.', ',') : value
}
