/**
 * Localized monetary input is text until validated. Never strip punctuation:
 * turning 7,50 into 750 is not an acceptable fallback. Empty/invalid input
 * is not a number; only the calling form may give an empty field a meaning.
 */
export function parseDecimalAmount(value: string | number | null, precision: 2 | 'any' = 2): number | null {
  // Native number inputs and existing API values are already numeric.
  if (typeof value === 'number') return Number.isFinite(value) && value >= 0 ? value : null
  if (value == null || !/^(?:\d+|\d*[.,]\d+)$/.test(value)) return null
  const decimal = value.replace(',', '.')
  if (precision === 2 && (decimal.split('.')[1]?.length ?? 0) > 2) return null
  const amount = Number(decimal)
  if (!Number.isFinite(amount) || (amount === 0 && /[1-9]/.test(decimal))) return null
  return amount
}

// A cleared account rate uses the server default; a typed zero is free.
export function parseAccountRate(value: string | number | null): number | null {
  if (value === null || value === '') return 1
  if (typeof value === 'string' && (value.split(/[.,]/)[1]?.length ?? 0) > 3) return null
  return parseDecimalAmount(value, 'any')
}
