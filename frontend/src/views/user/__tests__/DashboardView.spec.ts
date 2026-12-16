import { afterEach, describe, expect, it, vi } from 'vitest'
import type * as VueI18n from 'vue-i18n'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import DashboardView from '../DashboardView.vue'
import UserDashboardCharts from '@/components/user/dashboard/UserDashboardCharts.vue'

const { query, getDashboardTrend, getDashboardModels } = vi.hoisted(() => ({
  query: vi.fn().mockResolvedValue({ items: [] }),
  getDashboardTrend: vi.fn().mockResolvedValue({ trend: [] }),
  getDashboardModels: vi.fn().mockResolvedValue({ models: [] }),
}))
vi.mock('@/api/usage', () => ({
  usageAPI: { query, getDashboardTrend, getDashboardModels, getDashboardStats: async () => ({}) },
}))
vi.mock('@/api/user', () => ({ getMyPlatformQuotas: async () => ({ platform_quotas: [] }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: {}, refreshUser: vi.fn() }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<slot />' } }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof VueI18n>(),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } }),
}))

enableAutoUnmount(afterEach)
afterEach(() => vi.useRealTimers())

describe('user dashboard range', () => {
  it('updates recent usage with both charts, retaining the cutoff on granularity changes', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date(2026, 8, 13, 12, 43, 59))
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        UserDashboardStats: true, UserDashboardQuickActions: true, UserDashboardRecentUsage: true,
        TokenUsageTrend: true, Select: true, Icon: true,
      } },
    })
    await flushPromises()
    expect(getDashboardModels).toHaveBeenLastCalledWith({ start_date: '2026-09-07', end_date: '2026-09-13' })
    const charts = wrapper.getComponent(UserDashboardCharts)
    const trigger = () => wrapper.get('.date-picker-trigger')
    await trigger().trigger('click')
    await wrapper.findAll('.date-picker-preset').find(b => b.text() === 'dates.last24Hours')!.trigger('click')
    await wrapper.get('.date-picker-apply').trigger('click')
    await flushPromises()
    const pinned = { period: '24h', as_of: new Date(2026, 8, 13, 12, 43).toISOString() }
    expect(trigger().text()).toContain('12:43')
    expect(getDashboardTrend).toHaveBeenLastCalledWith({ ...pinned, granularity: 'hour' })
    expect(getDashboardModels).toHaveBeenLastCalledWith(pinned)
    expect(query).toHaveBeenLastCalledWith(expect.objectContaining(pinned))
    expect(query.mock.lastCall![0]).not.toHaveProperty('start_date')

    vi.setSystemTime(new Date(2026, 8, 14, 0, 2))
    charts.vm.$emit('update:granularity', 'day')
    charts.vm.$emit('granularityChange')
    await flushPromises()
    expect(getDashboardTrend).toHaveBeenLastCalledWith({ ...pinned, granularity: 'day' })
    charts.vm.$emit('refresh')
    await flushPromises()
    const refreshed = { period: '24h', as_of: new Date().toISOString() }
    expect(getDashboardTrend).toHaveBeenLastCalledWith({ ...refreshed, granularity: 'day' })
    expect(getDashboardModels).toHaveBeenLastCalledWith(refreshed)
    expect(query).toHaveBeenLastCalledWith(expect.objectContaining(refreshed))

    await trigger().trigger('click')
    await wrapper.get('input[type="date"]').trigger('change')
    await wrapper.get('.date-picker-apply').trigger('click')
    await flushPromises()
    const calendar = { start_date: '2026-09-13', end_date: '2026-09-14' }
    expect(getDashboardModels).toHaveBeenLastCalledWith(calendar)
    expect(query).toHaveBeenLastCalledWith(expect.objectContaining(calendar))
    expect(trigger().text()).not.toContain('dates.last24Hours')
  })
})
