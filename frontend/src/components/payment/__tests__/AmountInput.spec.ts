import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import AmountInput from '../AmountInput.vue'

const inputLocale = vi.hoisted(() => ({ value: 'en' }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal()),
  useI18n: () => ({
    locale: inputLocale,
    t: (key: string, params?: Record<string, unknown>) =>
      params && 'amount' in params ? `${key} ${String(params.amount)}` : key,
  }),
}))
enableAutoUnmount(afterEach)
afterEach(() => { inputLocale.value = 'en' })

function mountInput(value: number | null = null) {
  return mount(AmountInput, { props: { modelValue: value } })
}

describe('recharge amount input', () => {
  it.each(['7,50', '7.50', ',50', '.50'])('keeps localized editing and a numeric quote for %s', async (value) => {
    inputLocale.value = 'ru'
    const wrapper = mount(AmountInput, { props: { modelValue: null, currency: 'CNY' } })
    const input = wrapper.get('input')
    expect(wrapper.text()).toContain('CNY')
    for (let i = 1; i <= value.length; i++) {
      const current = value.slice(0, i)
      await input.setValue(current)
      const modelValue = wrapper.emitted('update:modelValue')?.at(-1)?.[0] as number | null
      await wrapper.setProps({ modelValue })
      expect(input.element.value).toBe(current)
      if (/[.,]$/.test(current)) expect(modelValue).toBeNull()
    }
    expect(wrapper.props('modelValue')).toBe(value.startsWith('7') ? 7.5 : 0.5)
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    await wrapper.setProps({ currency: 'USD' })
    expect(wrapper.text()).toContain('USD')
    expect(wrapper.text()).not.toContain('CNY')
    await input.setValue('')
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([null])
  })

  it.each(['7,50.0', '7,5,0', '1 234,56', '-7,50', '1e3', '7,501', ',', '7,'])('blocks a stale Russian quote for %s', async (value) => {
    inputLocale.value = 'ru'
    const wrapper = mountInput(100)
    const input = wrapper.get('input')
    await input.setValue(value)
    expect(input.element.value).toBe(value)
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([null])
    expect(wrapper.get('[role="alert"]').text()).toContain('common.invalidDecimalAmount')
    await wrapper.get('[data-testid="quick-amount-20"]').trigger('click')
    expect(input.element.value).toBe('20')
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([20])
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })

  it.each(['ru', 'en', 'zh'])('retains the zero, dot amount and preset contract in %s', async (language) => {
    inputLocale.value = language
    const wrapper = mountInput()
    const input = wrapper.get('input')
    await input.setValue('0')
    await input.setValue('7.50')
    await wrapper.get('[data-testid="quick-amount-50"]').trigger('click')
    expect(wrapper.emitted('update:modelValue')).toEqual([[null], [7.5], [50]])
  })

  it.each(['10abc', '10.555', '-10', '1e2'])('restores the accepted amount after rejecting %s', async (value) => {
    const wrapper = mountInput(10)
    const input = wrapper.get('input')
    await input.setValue(value)
    expect((input.element as HTMLInputElement).value).toBe('10')
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
  })

  it('restores the last typed amount rather than a stale prop', async () => {
    const wrapper = mountInput()
    const input = wrapper.get('input')
    await input.setValue('12.50')
    await input.setValue('12.500')
    expect((input.element as HTMLInputElement).value).toBe('12.50')
    expect(wrapper.emitted('update:modelValue')).toEqual([[12.5]])
  })

  it('preserves decimal editing and allows clearing the amount', async () => {
    const wrapper = mountInput()
    const input = wrapper.get('input')
    for (const value of ['0', '0.', '0.5', '0.50', '']) await input.setValue(value)
    expect(wrapper.emitted('update:modelValue')).toEqual([[null], [null], [0.5], [0.5], [null]])
    expect((input.element as HTMLInputElement).value).toBe('')
  })
})

describe('recharge bonus hints on quick amounts', () => {
  const tiers = [
    { min_amount: 100, bonus_percent: 20 },
    { min_amount: 500, bonus_percent: 30 },
  ]

  it('renders no badge or second line when no tiers are configured', () => {
    const wrapper = mount(AmountInput, { props: { modelValue: null, amounts: [50, 100, 500] } })
    expect(wrapper.find('[data-testid="quick-amount-bonus-badge"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="quick-amount-credited"]').exists()).toBe(false)
  })

  it('bonus mode: price tag only on amounts that hit a tier, credited totals on every button', () => {
    const wrapper = mount(AmountInput, { props: { modelValue: null, amounts: [50, 100, 500], bonusTiers: tiers } })
    const below = wrapper.get('[data-testid="quick-amount-50"]')
    const first = wrapper.get('[data-testid="quick-amount-100"]')
    const second = wrapper.get('[data-testid="quick-amount-500"]')

    expect(below.find('[data-testid="quick-amount-bonus-badge"]').exists()).toBe(false)
    expect(below.get('[data-testid="quick-amount-credited"]').text()).toContain('$50.00')
    expect(first.get('[data-testid="quick-amount-bonus-badge"]').text()).toBe('+20%')
    expect(first.get('[data-testid="quick-amount-credited"]').text()).toContain('$120.00')
    expect(second.get('[data-testid="quick-amount-bonus-badge"]').text()).toBe('+30%')
    expect(second.get('[data-testid="quick-amount-credited"]').text()).toContain('$650.00')
  })

  it('bonus mode: matches tiers by the entered amount but credits by the multiplier', () => {
    const wrapper = mount(AmountInput, {
      props: { modelValue: null, amounts: [1000], bonusTiers: tiers, multiplier: 0.14 },
    })
    const button = wrapper.get('[data-testid="quick-amount-1000"]')
    expect(button.get('[data-testid="quick-amount-bonus-badge"]').text()).toBe('+30%')
    // 1000 × 0.14 = 140 base, +30% = 182
    expect(button.get('[data-testid="quick-amount-credited"]').text()).toContain('$182.00')
  })

  it('discount mode: tag reads N% OFF and the second line shows the discounted payment', () => {
    const wrapper = mount(AmountInput, {
      props: { modelValue: null, amounts: [50, 500], bonusTiers: tiers, bonusMode: 'discount', currency: 'USD' },
    })
    const below = wrapper.get('[data-testid="quick-amount-50"]')
    const hit = wrapper.get('[data-testid="quick-amount-500"]')
    expect(below.find('[data-testid="quick-amount-bonus-badge"]').exists()).toBe(false)
    expect(below.get('[data-testid="quick-amount-credited"]').text()).toContain('50.00')
    expect(hit.get('[data-testid="quick-amount-bonus-badge"]').text()).toBe('30% OFF')
    // 500 × (1 − 30%) = 350
    expect(hit.get('[data-testid="quick-amount-credited"]').text()).toContain('350.00')
  })
})
