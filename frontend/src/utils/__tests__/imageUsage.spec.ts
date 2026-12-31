import { describe, expect, it } from 'vitest'
import { formatImageBillingSize, formatImageSizeBreakdown } from '../imageUsage'

const t = (key: string) => key

describe('imageUsage 8K tier formatting', () => {
  it('recognizes 1K, 2K, 4K, 8K, and mixed as standard billing sizes', () => {
    for (const tier of ['1K', '2K', '4K', '8K', 'mixed']) {
      expect(formatImageBillingSize({ image_size: tier }, t)).toBe(tier)
    }
    expect(formatImageBillingSize({ image_size: 'custom' }, t)).toBe(
      'usage.imageSizeLegacyUnstandardized: custom'
    )
    expect(formatImageBillingSize({ image_size: null }, t)).toBe('usage.imageSizeNotRecorded')
  })

  it('includes 8K counts in image size breakdowns', () => {
    expect(formatImageSizeBreakdown({ image_size_breakdown: { '8K': 2 } })).toBe('8K x 2')
    expect(formatImageSizeBreakdown({ image_size_breakdown: { '4K': 1, '8K': 2 } })).toBe(
      '4K x 1, 8K x 2'
    )
  })
})
