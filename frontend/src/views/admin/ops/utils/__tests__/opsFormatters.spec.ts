import { describe, expect, it } from 'vitest'

import { formatMemorySizeMB, formatOpsDurationUnit } from '../opsFormatters'

describe('formatOpsDurationUnit', () => {
  it('uses the Russian labels for wait times', () => {
    expect(formatOpsDurationUnit(4, 'hour', 'ru')).toMatch(/^4\sч$/)
    expect(formatOpsDurationUnit(52, 'minute', 'ru')).toMatch(/^52\sмин$/)
    expect(formatOpsDurationUnit(6, 'day', 'ru')).toMatch(/^6\sдн\.$/)
    expect(formatOpsDurationUnit(6, 'day', 'en')).toBe('6d')
  })
})

describe('formatMemorySizeMB', () => {
  it('keeps capacities below one GiB in MB', () => {
    expect(formatMemorySizeMB(61)).toBe('61 MB')
    expect(formatMemorySizeMB(1023)).toBe('1023 MB')
  })

  it('converts capacities at or above one GiB to GB', () => {
    expect(formatMemorySizeMB(1024)).toBe('1 GB')
    expect(formatMemorySizeMB(1536)).toBe('1.5 GB')
    expect(formatMemorySizeMB(32768)).toBe('32 GB')
  })

  it('handles zero and invalid values without producing a misleading unit', () => {
    expect(formatMemorySizeMB(0)).toBe('0 MB')
    expect(formatMemorySizeMB(-1)).toBe('-')
    expect(formatMemorySizeMB(Number.NaN)).toBe('-')
    expect(formatMemorySizeMB(Number.POSITIVE_INFINITY)).toBe('-')
    expect(formatMemorySizeMB(null)).toBe('-')
    expect(formatMemorySizeMB(undefined)).toBe('-')
  })
})
