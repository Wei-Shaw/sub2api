import { afterEach, describe, expect, it, vi } from 'vitest'
import type * as VueI18n from 'vue-i18n'
import { enableAutoUnmount, flushPromises, mount, RouterLinkStub } from '@vue/test-utils'
import DashboardView from '../DashboardView.vue'
import UserDashboardCharts from '@/components/user/dashboard/UserDashboardCharts.vue'

const { query, getDashboardTrend, getDashboardModels } = vi.hoisted(() => ({
  query: vi.fn().mockResolvedValue({ items: [{
    id: 1, model: 'example', created_at: '2026-09-13T08:00:00Z',
    input_tokens: 1, output_tokens: 2, actual_cost: 0.01, total_cost: 0.01,
  }] }),
  getDashboardTrend: vi.fn().mockResolvedValue({ trend: [] }),
  getDashboardModels: vi.fn().mockResolvedValue({ models: [] }),
}))
vi.mock('@/api/usage', () => ({
  usageAPI: { query, getDashboardTrend, getDashboardModels, getDashboardStats: async () => ({}) },
}))
vi.mock('@/api/user', () => ({ getMyPlatformQuotas: async () => ({ platform_quotas: [] }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: {}, isSimpleMode: false, refreshUser: vi.fn() }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<slot />' } }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof VueI18n>(),
  useI18n: () => ({ t: (key: string, params?: { time: string }) => params?.time ?? key, locale: { value: 'en' } }),
}))

enableAutoUnmount(afterEach)
afterEach(() => vi.useRealTimers())

describe('user dashboard range', () => {
  it('updates recent usage with both charts, retaining the cutoff on granularity changes', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 8, 13, 12, 43, 59))
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        UserDashboardStats: true, UserDashboardQuickActions: true, RouterLink: RouterLinkStub,
        TokenUsageTrend: true, Select: true, Icon: true,
      } },
    })
    await flushPromises()
    const charts = wrapper.getComponent(UserDashboardCharts)
    const trigger = () => wrapper.get('.date-picker-trigger')
    const pick = async (label: string) => {
      await trigger().trigger('click')
      await wrapper.findAll('.date-picker-preset').find(b => b.text() === 'dates.' + label)!.trigger('click')
      await flushPromises()
      expect(trigger().attributes('aria-expanded')).toBe('false')
    }
    const check = (range: Record<string, string>, granularity: string) => {
      expect(getDashboardTrend).toHaveBeenLastCalledWith({ ...range, granularity })
      expect(getDashboardModels).toHaveBeenLastCalledWith(range)
      expect(query.mock.lastCall![0]).toStrictEqual({ ...range, page: 1, page_size: 5 })
      expect(wrapper.getComponent(RouterLinkStub).props('to')).toEqual({ path: '/usage', query: range })
    }
    check({ start_date: '2026-09-07', end_date: '2026-09-13' }, 'day')
    await pick('last24Hours')
    const pinned = { period: '24h', as_of: new Date(2026, 8, 13, 12, 43).toISOString() }
    check(pinned, 'hour')
    expect(trigger().text()).toContain('12:43')
    expect(wrapper.text()).not.toContain('dashboard.last7Days')

    vi.setSystemTime(new Date(2026, 8, 14, 0, 2))
    charts.vm.$emit('update:granularity', 'day')
    charts.vm.$emit('granularityChange')
    await flushPromises()
    check(pinned, 'day')
    charts.vm.$emit('refresh')
    await flushPromises()
    const as_of = new Date().toISOString()
    check({ period: '24h', as_of }, 'day')

    await trigger().trigger('click')
    await wrapper.get('.date-picker-apply').trigger('click')
    await flushPromises()
    check({ start_date: '2026-09-13', end_date: '2026-09-14' }, 'hour')
    expect(trigger().text()).not.toContain('dates.last24Hours')
    for (const [label, period] of [['lastHour', '1h'], ['last6Hours', '6h'], ['last12Hours', '12h']]) {
      await pick(label)
      check({ period, as_of }, 'hour')
      expect(trigger().text()).toContain('dates.' + label)
    }
    await pick('last30Days')
    check({ start_date: '2026-08-16', end_date: '2026-09-14' }, 'day')
  })
})
