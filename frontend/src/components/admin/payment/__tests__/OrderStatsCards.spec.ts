import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import ru from '@/i18n/locales/ru/misc'
import OrderStatsCards from '../OrderStatsCards.vue'

describe('OrderStatsCards', () => {
  it('uses the Russian interface language for revenue and order counts', async () => {
    const i18n = createI18n({ legacy: false, locale: 'ru', messages: { ru } })
    const stats = {
      today_amount: { USD: 1234.56 }, total_amount: { JPY: 2000 }, avg_amount: {},
      today_count: 0, total_count: 22, daily_series: [], payment_methods: [], top_users: {},
    }
    const wrapper = mount(OrderStatsCards, {
      props: { stats },
      global: { plugins: [i18n], stubs: { Icon: true } },
    })
    expect(wrapper.text()).toContain('1 234,56 $')
    expect(wrapper.text()).toContain('Заказов: 22')
    for (const count of [0, 1, 2, 5, 11, 21, 22]) {
      await wrapper.setProps({ stats: { ...stats, today_count: count } })
      const labels = wrapper.findAll('p').map(label => label.text())
      expect(labels).toContain(`Заказов: ${count}`)
    }
    wrapper.unmount()
  })
})
