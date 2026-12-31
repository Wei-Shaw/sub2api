import type { ChannelModelPricing } from '@/api/admin/channels'
import { apiIntervalsToForm, createDefaultTimePricingForm, findModelConflict, perTokenToMTok, type PricingFormEntry } from './types'

export function accountPriceToForm(p: ChannelModelPricing): PricingFormEntry {
  return {
    models: [...(p.models || [])],
    billing_mode: p.billing_mode,
    input_price: perTokenToMTok(p.input_price),
    output_price: perTokenToMTok(p.output_price),
    cache_write_price: perTokenToMTok(p.cache_write_price),
    cache_write_1h_price: perTokenToMTok(p.cache_write_1h_price),
    cache_write_12h_price: perTokenToMTok(p.cache_write_12h_price),
    cache_read_price: perTokenToMTok(p.cache_read_price),
    reasoning_effort_multipliers: p.reasoning_effort_multipliers ? { ...p.reasoning_effort_multipliers } : null,
    image_input_price: perTokenToMTok(p.image_input_price),
    image_output_price: perTokenToMTok(p.image_output_price),
    per_request_price: p.per_request_price,
    intervals: apiIntervalsToForm(p.intervals || []),
    time_pricing: createDefaultTimePricingForm()
  }
}

// Preserve unrelated models, including those sharing a row with an imported ID.
export function mergeUpstreamPricing(current: PricingFormEntry[], incoming: PricingFormEntry[]): PricingFormEntry[] | null {
  const ids = new Set(incoming.flatMap(p => p.models))
  const kept = current.flatMap(entry => {
    const models = entry.models.filter(id => !ids.has(id))
    if (models.length === entry.models.length) return [entry]
    return models.length ? [{ ...entry, models }] : []
  })
  const merged = [...kept, ...incoming]
  return findModelConflict(merged.flatMap(p => p.models)) ? null : merged
}
