import { mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { Account } from '@/types'
import AccountUsageCell from '../AccountUsageCell.vue'
import UsageProgressBar from '../UsageProgressBar.vue'

vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { getUsage: vi.fn() } } }))

it('preserves small amounts, precision and the localized total label in account usage', async () => {
  await Promise.all([loadLocaleMessages('ru'), loadLocaleMessages('en')])
  const previous = i18n.global.locale.value
  i18n.global.locale.value = 'ru'
  const wrapper = mount(AccountUsageCell, {
    props: {
      account: { id: 1, type: 'apikey', platform: 'openai', quota_used: 0.1, quota_limit: 12 } as Account,
      todayStats: { requests: 2, tokens: 10, cost: 0.002, user_cost: 0.009 },
      todayStatsLoading: false
    },
    global: { plugins: [i18n] }
  })
  const bar = mount(UsageProgressBar, {
    props: {
      label: 'Pro', utilization: 1.983255, precisePercent: true, color: 'indigo',
      windowStats: { requests: 2, tokens: 10, cost: 0.002, user_cost: 0.009 }, estimatedTotalCost: 0.125
    },
    global: { plugins: [i18n] }
  })
  try {
    expect.soft(wrapper.text()).toContain('Всего')
    for (const target of [wrapper, bar]) {
      const text = target.text().replace(/\s/g, ' ')
      expect.soft(text).toContain('0,002 $')
      expect.soft(text).toContain('0,009 $')
    }
    expect.soft(bar.text()).toContain('1,98\u00a0%')
    expect.soft(bar.get('[data-test="estimated-total-cost"]').text()).toContain('0,13\u00a0$')
    await bar.setProps({ utilization: 0.00001 })
    expect.soft(bar.text()).toContain('<0,01\u00a0%')
    i18n.global.locale.value = 'en'
    await nextTick()
    expect.soft(bar.text()).toContain('<0.01%')
    expect.soft(bar.text()).toContain('Est. total $0.13')
  } finally {
    wrapper.unmount()
    bar.unmount()
    i18n.global.locale.value = previous
  }
})
