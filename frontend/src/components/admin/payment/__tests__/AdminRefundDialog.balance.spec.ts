import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import type { PaymentOrder } from '@/types/payment'
import AdminRefundDialog from '../AdminRefundDialog.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)

async function openRefund(overrides: Partial<PaymentOrder> = {}) {
  const order: PaymentOrder = {
    id: 1, user_id: 10, amount: 100, pay_amount: 100, fee_rate: 0,
    payment_type: 'stripe', out_trade_no: 'order-1', status: 'COMPLETED',
    order_type: 'balance', created_at: '2026-09-01', expires_at: '2026-09-02',
    refund_amount: 0, ...overrides
  }
  const wrapper = mount(AdminRefundDialog, {
    props: { show: false, order, userBalance: 50 },
    global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } }
  })
  await wrapper.setProps({ show: true })
  return wrapper
}

const warning = 'payment.admin.insufficientBalance'

describe('refund balance warning', () => {
  it('compares the available balance with the edited refund amount', async () => {
    const wrapper = await openRefund()
    expect(wrapper.text()).toContain(warning)
    await wrapper.get('input[type="number"]').setValue('20')
    expect(wrapper.text()).not.toContain(warning)
    await wrapper.get('input[type="number"]').setValue('75')
    expect(wrapper.text()).toContain(warning)
  })

  it('does not warn when the balance exactly covers the refund', async () => {
    const wrapper = await openRefund()
    await wrapper.get('input[type="number"]').setValue('50')
    expect(wrapper.text()).not.toContain(warning)
  })

  it('uses the remaining amount for an already partially refunded order', async () => {
    const wrapper = await openRefund({ status: 'PARTIALLY_REFUNDED', refund_amount: 80 })
    expect((wrapper.get('input[type="number"]').element as HTMLInputElement).value).toBe('20')
    expect(wrapper.text()).not.toContain(warning)
  })

  it('keeps the warning hidden when balance deduction is disabled', async () => {
    const wrapper = await openRefund()
    await wrapper.get('#deduct-balance').setValue(false)
    expect(wrapper.text()).not.toContain(warning)
  })
})

describe('estimated gateway refund', () => {
  const estimate = (wrapper: Awaited<ReturnType<typeof openRefund>>) =>
    wrapper.get('[data-testid="estimated-gateway-refund"]').text()

  it('returns the full paid amount for a full refund of a discounted recharge', async () => {
    const wrapper = await openRefund({ amount: 100, pay_amount: 80, currency: 'CNY' })
    expect(estimate(wrapper)).toContain('80.00')
  })

  it('scales a partial refund by the paid ratio', async () => {
    const wrapper = await openRefund({ amount: 100, pay_amount: 80, currency: 'CNY' })
    await wrapper.get('input[type="number"]').setValue('80')
    expect(estimate(wrapper)).toContain('64.00')
  })

  it('shows the remaining payment when refunding the remainder', async () => {
    const wrapper = await openRefund({
      amount: 100, pay_amount: 80, currency: 'CNY', status: 'PARTIALLY_REFUNDED',
      refund_amount: 80, can_refund_remainder: true
    })
    expect((wrapper.get('input[type="number"]').element as HTMLInputElement).value).toBe('20')
    expect(estimate(wrapper)).toContain('16.00')
  })
})
