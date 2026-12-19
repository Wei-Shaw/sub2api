import { getLocale } from '@/i18n'
import { formatCurrency } from '@/utils/format'

/** Keep nonzero sub-cent usage distinguishable from a zero balance. */
export function formatQuotaAmount(amount: number): string {
  if (getLocale() !== 'ru') return `$${amount.toFixed(2)}`
  const abs = Math.abs(amount)
  return formatCurrency(amount, 'USD', {
    minimumFractionDigits: 2,
    fractionDigits: abs > 0 && abs < 0.01 ? 10 : 2
  })
}
