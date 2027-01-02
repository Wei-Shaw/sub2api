import { mount } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { i18n, loadLocaleMessages } from '@/i18n'
import { formatScaled } from '@/utils/pricing'
import type { PlazaModel } from '@/api/modelPlaza'
import PlazaModelPricingTable from '../PlazaModelPricingTable.vue'
import SupportedModelChip from '@/components/channels/SupportedModelChip.vue'

vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))

const original = i18n.global.locale.value
afterEach(() => { i18n.global.locale.value = original })

function model(): PlazaModel {
  const values = {
    input_price: 1.25e-8, output_price: 0, cache_write_price: 0.000002,
    cache_write_1h_price: 1.5e-6, cache_write_12h_price: 2.5e-6, cache_read_price: null,
    image_input_price: null, image_output_price: null, per_request_price: null
  }
  return {
    name: 'model-test', platform: 'openai', official_pricing: values,
    pricing: { billing_mode: 'token', ...values, intervals: [
      { ...values, min_tokens: 0, max_tokens: 100001 },
      { ...values, input_price: 2.5e-8, min_tokens: 100001, max_tokens: null }
    ] }
  }
}

it('keeps exact thresholds, cache durations and prices in the Russian model table', async () => {
  await loadLocaleMessages('ru')
  i18n.global.locale.value = 'ru'
  const wrapper = mount(PlazaModelPricingTable, {
    props: { models: [model()], rateMultiplier: 1 }, global: { plugins: [i18n] }
  })
  try {
    const text = wrapper.text().replace(/\s/g, ' ')
    expect.soft(text).not.toContain('со скидкой')
    expect.soft(text).toContain('≤100 001')
    expect.soft(text).toContain('>100 001')
    expect.soft(text).toContain('0,0125 $')
    expect.soft(text).toContain('0,025 $')
    expect.soft(text).toContain('0,00 $')
    expect.soft(text).toContain('(1 ч 1,50 $)')
    expect.soft(text).toContain('(12 ч 2,50 $)')
    expect.soft(formatScaled(1.25e-10, 1)).toBe('0,000000000125\u00a0$')
    expect.soft(formatScaled(null, 1)).toBe('-')
  } finally {
    wrapper.unmount()
  }
})

it('reformats an open pricing tooltip without changing the model or the underlying price', async () => {
  await Promise.all([loadLocaleMessages('en'), loadLocaleMessages('zh'), loadLocaleMessages('ru')])
  i18n.global.locale.value = 'en'
  const item = model()
  const wrapper = mount(SupportedModelChip, {
    attachTo: document.body, props: { model: item }, global: { plugins: [i18n] }
  })
  try {
    await wrapper.get('[tabindex="0"]').trigger('mouseenter')
    for (const locale of ['en', 'ru', 'zh', 'ru'] as const) {
      i18n.global.locale.value = locale
      await nextTick()
      const text = document.body.querySelector('[role="tooltip"]')?.textContent?.replace(/\s/g, ' ')
      expect.soft(text).toContain(locale === 'ru' ? '0,0125 $ / 1 млн токенов' : '$0.0125')
      expect.soft(text).toContain(locale === 'ru' ? '(0; 100 001]' : '(0, 100001]')
      expect.soft(text).not.toContain('availableChannels.pricing.')
    }
    expect(item.pricing?.input_price).toBe(1.25e-8)
  } finally {
    wrapper.unmount()
  }
})
