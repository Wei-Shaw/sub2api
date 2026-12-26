import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

import UsageStatsCards from '../UsageStatsCards.vue'
import ru from '@/i18n/locales/ru/admin/overview'

let locale: 'en' | 'ru' = 'en'

const messages: Record<string, string> = {
  'usage.totalRequests': 'Total Requests',
  'usage.inSelectedRange': 'in selected range',
  'usage.totalTokens': 'Total Tokens',
  'usage.in': 'In',
  'usage.out': 'Out',
  'usage.cacheTotal': 'Cache',
  'usage.cacheBreakdown': 'Cache Token Breakdown',
  'usage.cacheCreationTokensLabel': 'Cache Creation',
  'usage.cacheReadTokensLabel': 'Cache Read',
  'usage.totalCost': 'Total Cost',
  'usage.accountCost': 'Cost',
  'usage.standardCost': 'Standard',
  'usage.avgDuration': 'Avg Duration',
}

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      locale: { value: locale },
      t: (key: string, values?: { count: string }) => {
        if (key === 'admin.dashboard.durationMilliseconds') {
          return ru.dashboard.durationMilliseconds.replace('{count}', values?.count ?? '')
        }
        if (key === 'admin.dashboard.durationSeconds') {
          return ru.dashboard.durationSeconds.replace('{count}', values?.count ?? '')
        }
        return messages[key] ?? key
      },
    }),
  }
})

const stats = {
  total_requests: 1,
  total_input_tokens: 100,
  total_output_tokens: 50,
  total_cache_tokens: 34,
  total_cache_creation_tokens: 12,
  total_cache_read_tokens: 22,
  total_tokens: 184,
  total_cost: 0.001,
  total_actual_cost: 0.001,
  total_account_cost: 0.001,
  average_duration_ms: 250,
}

describe('UsageStatsCards', () => {
  it('shows cache token breakdown values', () => {
    const wrapper = mount(UsageStatsCards, {
      props: {
        stats,
      },
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
        },
      },
    })

    const text = wrapper.text()
    expect(text).toContain('Cache: 34')
    expect(text).toContain('Cache Token Breakdown')
    expect(text).toContain('Cache Creation')
    expect(text).toContain('12')
    expect(text).toContain('Cache Read')
    expect(text).toContain('22')
  })

  it('keeps the USD amount and shows Russian separators and units', () => {
    locale = 'ru'
    try {
      const wrapper = mount(UsageStatsCards, {
        props: { stats: { ...stats, total_tokens: 12_500, total_actual_cost: 0.18, average_duration_ms: 1250 } },
        global: { stubs: { Icon: true } },
      })
      const text = wrapper.text().replace(/\u00a0/g, ' ')
      expect(text).toContain('12,50 тыс.')
      expect(text).toContain('0,1800 $')
      expect(text).toContain('1,25 с')
      wrapper.unmount()
    } finally {
      locale = 'en'
    }
  })

  it('keeps the cache tooltip out of the layout while it is hidden', () => {
    const wrapper = mount(UsageStatsCards, {
      props: {
        stats,
      },
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
        },
      },
    })

    // 浮层挂到 body 且默认 display: none，固定宽度不会撑宽窄屏页面
    const tooltip = wrapper.get('[role="tooltip"]')
    expect(tooltip.isVisible()).toBe(false)
  })
})
