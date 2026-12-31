import { mount } from '@vue/test-utils'
import { expect, it } from 'vitest'
import { nextTick } from 'vue'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { Account } from '@/types'
import AccountCapacityCell from '../AccountCapacityCell.vue'

it('localizes periods and USD amounts on account capacity badges on language change', async () => {
  await Promise.all([loadLocaleMessages('ru'), loadLocaleMessages('en'), loadLocaleMessages('zh')])
  const previous = i18n.global.locale.value
  const account = {
    platform: 'anthropic', type: 'apikey', concurrency: 1,
    quota_daily_used: 0.00117, quota_daily_limit: 2.5,
    quota_weekly_used: 0, quota_weekly_limit: 42, quota_used: 0.5, quota_limit: 100
  } as Account
  const wrapper = mount(AccountCapacityCell, { props: { account }, global: { plugins: [i18n] } })
  try {
    for (const locale of ['ru', 'en', 'zh', 'ru'] as const) {
      i18n.global.locale.value = locale
      await nextTick()
      const text = wrapper.text().replace(/\s/g, ' ')
      if (locale === 'ru') {
        expect.soft(text).toContain('Сут.0,00117 $/2,50 $')
        expect.soft(text).toContain('Нед.0,00 $/42,00 $')
        expect.soft(text).toContain('0,50 $/100,00 $')
      } else {
        expect.soft(text).toContain('D$0.00/$2.50')
        expect.soft(text).toContain('W$0.00/$42.00')
      }
    }
    await wrapper.setProps({ account: {
      ...account, type: 'oauth', current_window_cost: 0.0000000001, window_cost_limit: 7.5
    } })
    expect.soft(wrapper.text().replace(/\s/g, ' ')).toContain('0,0000000001 $/7,50 $')
  } finally {
    wrapper.unmount()
    i18n.global.locale.value = previous
  }
})
