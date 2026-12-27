export type NumericInputValue = number | string | null | undefined

export function isBlankNumericInput(value: NumericInputValue): boolean {
  if (value === null || value === undefined) return true
  if (typeof value === 'string') return value.trim() === ''
  return Number.isNaN(value)
}

export function resolvePositiveIntInput(value: NumericInputValue, fallback = 1): number {
  if (isBlankNumericInput(value)) return fallback
  const num = typeof value === 'number' ? value : Number(String(value).trim())
  if (!Number.isFinite(num)) return fallback
  return Math.max(1, Math.trunc(num))
}

export function normalizePositiveIntOnBlur(value: NumericInputValue): number | null {
  if (isBlankNumericInput(value)) return null
  const num = typeof value === 'number' ? value : Number(String(value).trim())
  if (!Number.isFinite(num)) return null
  return Math.max(1, Math.trunc(num))
}

export function resolveOptionalPositiveIntInput(value: NumericInputValue): number | null {
  if (isBlankNumericInput(value)) return null
  const num = typeof value === 'number' ? value : Number(String(value).trim())
  if (!Number.isFinite(num) || num < 1) return null
  return Math.trunc(num)
}

export function resolveNonNegativeNumberInput(value: NumericInputValue, fallback = 1): number {
  if (isBlankNumericInput(value)) return fallback
  const num = typeof value === 'number' ? value : Number(String(value).trim())
  if (!Number.isFinite(num)) return fallback
  return Math.max(0, num)
}

export function normalizeNonNegativeNumberOnBlur(value: NumericInputValue): number | null {
  if (isBlankNumericInput(value)) return null
  const num = typeof value === 'number' ? value : Number(String(value).trim())
  if (!Number.isFinite(num)) return null
  return Math.max(0, num)
}
