import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createPinia } from 'pinia'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { PaymentOrder, SubscriptionPlan } from '@/types/payment'
import { planValiditySuffix } from '@/components/payment/validity'
import OrderTable from '@/components/payment/OrderTable.vue'
import SubscriptionPlanCard from '@/components/payment/SubscriptionPlanCard.vue'
import AdminRefundDialog from '../AdminRefundDialog.vue'

const originalLocale = i18n.global.locale.value
enableAutoUnmount(afterEach)
beforeEach(async () => {
  await Promise.all([loadLocaleMessages('ru'), loadLocaleMessages('en'), loadLocaleMessages('zh')])
  i18n.global.locale.value = 'ru'
})
afterEach(() => { i18n.global.locale.value = originalLocale })
const order: PaymentOrder = {
  id: 1, user_id: 99, amount: 14, pay_amount: 100, currency: 'CNY', fee_rate: 0,
  payment_type: 'alipay', out_trade_no: 'TEST-1', status: 'PENDING', order_type: 'balance',
  created_at: '2026-03-16T00:00:00Z', expires_at: '2026-03-16T00:15:00Z', refund_amount: 0
}

async function refund(orderType: PaymentOrder['order_type'], warning = '') {
  const wrapper = mount(AdminRefundDialog, {
    props: { show: false, order: { ...order, status: 'COMPLETED', order_type: orderType }, warning, requireForce: !!warning },
    global: {
      plugins: [i18n],
      stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } }
    }
  })
  await wrapper.setProps({ show: true })
  return wrapper
}

describe('order amounts and refund effects', () => {
  it('does not imply payment or credit on a pending or cancelled order', async () => {
    const wrapper = mount(OrderTable, {
      props: { orders: [order, { ...order, id: 2, order_type: 'subscription', status: 'CANCELLED' }], loading: false },
      global: { plugins: [i18n], stubs: { DataTable: {
        props: ['data', 'columns'],
        template: '<div><b v-for="col in columns" :key="col.key">{{ col.label }}</b><p v-for="row in data" :key="row.id"><slot name="cell-pay_amount" :value="row.pay_amount" :row="row" /><slot name="cell-status" :value="row.status" /></p></div>'
      } } }
    })
    expect(wrapper.text()).not.toMatch(/Оплачено|Зачисленная сумма/)
    expect(wrapper.text()).toContain('Сумма платежа')
    expect(wrapper.findAll('p')[0].text()).toContain('Сумма пополнения')
    expect(wrapper.findAll('p')[1].text()).toContain('Цена подписки')
    for (const [locale, label] of [['en', 'Subscription price'], ['zh', '订阅价格'], ['ru', 'Цена подписки']] as const) {
      i18n.global.locale.value = locale
      await nextTick()
      expect(wrapper.findAll('p')[1].text()).toContain(label)
    }
  })

  it('explains that a partial refund can still remove all the days in the order', async () => {
    const wrapper = await refund('subscription', 'cannot find active subscription for deduction, use force')
    expect(wrapper.get('label[for="deduct-balance"]').text()).toMatch(/срок подписки/i)
    expect(wrapper.text()).toContain('даже при частичном возврате')
    expect(wrapper.text()).not.toMatch(/Списать с баланса|cannot find active subscription/)
    expect(wrapper.text()).toMatch(/активн.*подписк.*не найден/i)
    await wrapper.get('input[type="number"]').setValue('2')
    await wrapper.get('#deduct-balance').setValue(false)
    expect(wrapper.text()).toMatch(/срок подписки не изменится/i)
    await wrapper.get('#force-refund').setValue(true)
    await wrapper.get('textarea').setValue('Test')
    await wrapper.get('form').trigger('submit')
    expect(wrapper.emitted('confirm')?.[0]).toEqual([{ amount: 2, reason: 'Test', force: true, deduct_balance: false }])
  })

  it('explains a balance deduction using the refund amount and preserves unknown warnings', async () => {
    const wrapper = await refund('balance', 'user balance is insufficient for deduction, use force')
    expect(wrapper.text()).toContain('сумму возврата')
    expect(wrapper.text()).toContain('весь доступный остаток')
    await wrapper.setProps({ warning: 'cannot fetch user balance, use force' })
    expect(wrapper.text()).toContain('Не удалось получить баланс')
    const diagnostic = 'Acquirer diagnostic 42'
    await wrapper.setProps({ warning: diagnostic })
    expect(wrapper.text()).toContain(diagnostic)
    await wrapper.get('#deduct-balance').setValue(false)
    expect(wrapper.text()).toContain('не спишутся')
  })

  it.each([
    [1, 'day', '1 день'], [2, 'days', '2 дня'], [11, 'day', '11 дней'], [21, 'days', '21 день'],
    [1, 'week', '1 неделя'], [22, 'weeks', '22 недели'], [14, 'weeks', '14 недель'],
    [1, 'month', 'месяц'], [2, 'months', '2 месяца'], [5, 'months', '5 месяцев']
  ] as const)('uses the right unit and case for %s %s', (days, unit, expected) => {
    const plan = { validity_days: days, validity_unit: unit }
    expect(planValiditySuffix(plan, i18n.global.t)).toBe(expected)
    expect(planValiditySuffix(plan, i18n.global.t, false)).toBe(expected === 'месяц' ? '1 месяц' : expected)
  })

  it('formats the tariff multiplier and quota without changing the amount in the selected plan', async () => {
    const plan = {
      id: 1, group_id: 10, name: 'Test', price: 10, group_platform: 'openai',
      daily_limit_usd: 1.75, weekly_limit_usd: 0.0042, monthly_limit_usd: 0,
      features: [], rate_multiplier: 0.035, validity_days: 30, validity_unit: 'day', for_sale: true
    } as SubscriptionPlan
    const wrapper = mount(SubscriptionPlanCard, { props: { plan }, global: { plugins: [i18n, createPinia()] } })
    expect(wrapper.text()).toContain('×0,035')
    expect(wrapper.text()).toContain('1,75\u00a0$')
    expect(wrapper.text()).toContain('0,0042\u00a0$')
    expect(wrapper.text()).toContain('0\u00a0$')
    i18n.global.locale.value = 'en'
    await nextTick()
    expect(wrapper.text()).toContain('×0.035')
    expect(wrapper.text()).toContain('$1.75')
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('select')?.[0]).toEqual([plan])
  })
})
