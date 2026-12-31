import { describe, expect, it } from 'vitest'
import { accountPriceToForm, mergeUpstreamPricing } from '../upstreamPricing'
import type { ChannelModelPricing } from '@/api/admin/channels'
import { createDefaultTimePricingForm, type PricingFormEntry } from '../types'

function entry(models: string[], input: number): PricingFormEntry {
  return { models, billing_mode: 'token', input_price: input, output_price: 1, cache_write_price: null, cache_read_price: null, image_input_price: null, image_output_price: null, per_request_price: null, intervals: [], time_pricing: createDefaultTimePricingForm() }
}

describe('mergeUpstreamPricing', () => {
  it('converts per-token prices including tier and cache prices to per-million units', () => {
    const price = { models: ['flash'], billing_mode: 'token', input_price: 2e-6, output_price: 8e-6, cache_read_price: 4e-8, intervals: [{ min_tokens: 0, input_price: 4e-6, output_price: 8e-6, cache_read_price: 4e-8 }] } as ChannelModelPricing
    const form = accountPriceToForm(price)
    expect(form.input_price).toBe(2)
    expect(form.cache_read_price).toBe(0.04)
    expect(form.intervals[0].input_price).toBe(4)
    expect(form.intervals[0].cache_read_price).toBe(0.04)
  })
  it('replaces matching prices, preserves unmatched models, and appends new models without mutating inputs', () => {
    const current = [entry(['a', 'b'], 1)]
    const incoming = [entry(['a'], 2), entry(['c'], 3)]
    const before = structuredClone({ current, incoming })
    const result = mergeUpstreamPricing(current, incoming)
    expect(result).not.toBeNull()
    expect(result).toEqual(expect.arrayContaining([expect.objectContaining({ models: ['b'], input_price: 1 }), expect.objectContaining({ models: ['a'], input_price: 2 }), expect.objectContaining({ models: ['c'], input_price: 3 })]))
    expect({ current, incoming }).toEqual(before)
  })

  it('rejects overlapping wildcard rules', () => {
    expect(mergeUpstreamPricing([entry(['gpt-*'], 1)], [entry(['gpt-4'], 2)])).toBeNull()
  })
})
