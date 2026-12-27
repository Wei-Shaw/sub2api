import { describe, expect, it } from 'vitest'
import {
  isBlankNumericInput,
  normalizeNonNegativeNumberOnBlur,
  normalizePositiveIntOnBlur,
  resolveNonNegativeNumberInput,
  resolveOptionalPositiveIntInput,
  resolvePositiveIntInput
} from '../numberInput'

describe('numberInput helpers', () => {
  it('treats empty string, whitespace, null, undefined, and NaN as blank', () => {
    expect(isBlankNumericInput('')).toBe(true)
    expect(isBlankNumericInput('   ')).toBe(true)
    expect(isBlankNumericInput(null)).toBe(true)
    expect(isBlankNumericInput(undefined)).toBe(true)
    expect(isBlankNumericInput(Number.NaN)).toBe(true)
    expect(isBlankNumericInput(0)).toBe(false)
    expect(isBlankNumericInput('0')).toBe(false)
  })

  it('resolves positive integers with fallback on blank and clamps < 1', () => {
    expect(resolvePositiveIntInput('', 1)).toBe(1)
    expect(resolvePositiveIntInput(null, 1)).toBe(1)
    expect(resolvePositiveIntInput(0, 1)).toBe(1)
    expect(resolvePositiveIntInput(-5, 1)).toBe(1)
    expect(resolvePositiveIntInput(3.9, 1)).toBe(3)
    expect(resolvePositiveIntInput('8', 1)).toBe(8)
  })

  it('keeps blank as null on blur so placeholder stays visible', () => {
    expect(normalizePositiveIntOnBlur('')).toBeNull()
    expect(normalizePositiveIntOnBlur(null)).toBeNull()
    expect(normalizePositiveIntOnBlur(0)).toBe(1)
    expect(normalizePositiveIntOnBlur(-3)).toBe(1)
    expect(normalizePositiveIntOnBlur(4.8)).toBe(4)
  })

  it('resolves optional positive integers to null when blank or < 1', () => {
    expect(resolveOptionalPositiveIntInput('')).toBeNull()
    expect(resolveOptionalPositiveIntInput(null)).toBeNull()
    expect(resolveOptionalPositiveIntInput(0)).toBeNull()
    expect(resolveOptionalPositiveIntInput(-1)).toBeNull()
    expect(resolveOptionalPositiveIntInput(2.7)).toBe(2)
  })

  it('preserves explicit zero for non-negative decimals while falling back blank to 1', () => {
    expect(resolveNonNegativeNumberInput('', 1)).toBe(1)
    expect(resolveNonNegativeNumberInput(null, 1)).toBe(1)
    expect(resolveNonNegativeNumberInput(0, 1)).toBe(0)
    expect(resolveNonNegativeNumberInput('0', 1)).toBe(0)
    expect(resolveNonNegativeNumberInput(-0.5, 1)).toBe(0)
    expect(resolveNonNegativeNumberInput(0.25, 1)).toBe(0.25)

    expect(normalizeNonNegativeNumberOnBlur('')).toBeNull()
    expect(normalizeNonNegativeNumberOnBlur(0)).toBe(0)
    expect(normalizeNonNegativeNumberOnBlur(-2)).toBe(0)
    expect(normalizeNonNegativeNumberOnBlur(1.5)).toBe(1.5)
  })
})
