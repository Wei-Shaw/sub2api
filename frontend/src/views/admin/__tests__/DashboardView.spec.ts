import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

import type { DashboardStats } from '@/types'
import DashboardView from '../DashboardView.vue'

const { getSnapshotV2, getUserUsageTrend, getUserSpendingRanking, push } = vi.hoisted(() => ({
  push: vi.fn(),
  getSnapshotV2: vi.fn(),
  getUserUsageTrend: vi.fn(),
  getUserSpendingRanking: vi.fn()
}))

vi.mock('vue-chartjs', () => ({
  Line: { name: 'Line', props: ['data', 'options'], template: '<div class="line-chart" />' }
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    dashboard: {
      getSnapshotV2,
      getUserUsageTrend,
      getUserSpendingRanking
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn()
  })
}))

vi.mock('vue-router', () => ({
  useRouter: () => ({
    push
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

const createDashboardStats = (): DashboardStats => ({
  total_users: 0,
  today_new_users: 0,
  active_users: 0,
  hourly_active_users: 0,
  stats_updated_at: '',
  stats_stale: false,
  total_api_keys: 0,
  active_api_keys: 0,
  total_accounts: 0,
  normal_accounts: 0,
  error_accounts: 0,
  ratelimit_accounts: 0,
  overload_accounts: 0,
  total_requests: 0,
  total_input_tokens: 0,
  total_output_tokens: 0,
  total_cache_creation_tokens: 0,
  total_cache_read_tokens: 0,
  total_tokens: 0,
  total_cost: 0,
  total_actual_cost: 0,
  today_requests: 0,
  today_input_tokens: 0,
  today_output_tokens: 0,
  today_cache_creation_tokens: 0,
  today_cache_read_tokens: 0,
  today_tokens: 0,
  today_cost: 0,
  today_actual_cost: 0,
  average_duration_ms: 0,
  uptime: 0,
  rpm: 0,
  tpm: 0
})

describe('admin DashboardView', () => {
  beforeEach(() => {
    setActivePinia(createPinia())

    getSnapshotV2.mockReset()
    getUserUsageTrend.mockReset()
    getUserSpendingRanking.mockReset()

    getSnapshotV2.mockResolvedValue({
      stats: createDashboardStats(),
      trend: [],
      models: []
    })
    getUserUsageTrend.mockResolvedValue({
      trend: [],
      start_date: '',
      end_date: '',
      granularity: 'hour'
    })
    getUserSpendingRanking.mockResolvedValue({
      ranking: [],
      total_actual_cost: 0,
      total_requests: 0,
      total_tokens: 0,
      start_date: '',
      end_date: ''
    })
  })

  it('switches metrics and ignores a stale tokens response', async () => {
    let resolveTokens!: (value: any) => void
    getUserUsageTrend.mockImplementationOnce(() => new Promise(resolve => { resolveTokens = resolve }))
    getUserUsageTrend.mockResolvedValueOnce({ trend: [{ date: '2026-01-01', user_id: 2, username: 'spender', email: '', requests: 1, tokens: 10, cost: 5, actual_cost: 5 }] })
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
        Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true,
        TokenUsageTrend: true
      } }
    })
    await flushPromises()
    expect(getUserUsageTrend).toHaveBeenCalledWith(expect.objectContaining({ metric: 'tokens', limit: 12 }))
    await wrapper.findAll('button').find(button => button.text() === 'admin.dashboard.actualSpending')!.trigger('click')
    expect(getUserUsageTrend).toHaveBeenCalledWith(expect.objectContaining({ metric: 'actual_cost', limit: 12 }))
    await flushPromises()
    const chart = wrapper.findComponent({ name: 'Line' })
    expect(chart.props('data').datasets[0].data).toEqual([5])
    expect(chart.props('options').scales.y.ticks.callback(5)).toBe('$5.00')
    resolveTokens({ trend: [{ date: '2026-01-01', user_id: 1, username: 'tokens', email: '', requests: 1, tokens: 100, cost: 1, actual_cost: 1 }] })
    await flushPromises()
    expect(chart.props('data').datasets[0].data).toEqual([5])
  })

  afterEach(() => { vi.useRealTimers() })

  it('does not display the previous window after a failed snapshot', async () => {
    getSnapshotV2.mockResolvedValueOnce({ stats: createDashboardStats(), trend: [{ requests: 4 }], models: [{ model: 'old' }] })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true, Line: true
    } } })
    await flushPromises()
    const chart = wrapper.getComponent({ name: 'ModelDistributionChart' })
    const trend = wrapper.getComponent({ name: 'TokenUsageTrend' })
    expect(chart.props('modelStats')).toEqual([{ model: 'old' }])
    expect(trend.props('trendData')).toEqual([{ requests: 4 }])
    getSnapshotV2.mockRejectedValueOnce(new Error('offline'))
    wrapper.getComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
      startDate: '2026-08-01', endDate: '2026-08-05', preset: null
    })
    await flushPromises()
    expect(chart.props('modelStats')).toEqual([])
    expect(trend.props('trendData')).toEqual([])
    wrapper.unmount()
  })

  it('pins the dashboard, metric switches and ranking links until explicit refresh', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-08-04T23:59:55Z'))
    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    await flushPromises()

    const window = { period: '24h', as_of: '2026-08-04T23:59:00.000Z' }
    const requests = [getSnapshotV2, getUserUsageTrend, getUserSpendingRanking]
    for (const request of requests) {
      expect(request.mock.calls[0][0]).toMatchObject(window)
      expect(request.mock.calls[0][0]).not.toHaveProperty('start_date')
      expect(request.mock.calls[0][0]).not.toHaveProperty('end_date')
    }
    expect(getSnapshotV2.mock.calls[0][0].granularity).toBe('hour')
    vi.advanceTimersByTime(120_000)
    await wrapper.findAll('button').find(b => b.text() === 'admin.dashboard.actualSpending')!.trigger('click')
    expect(getUserUsageTrend).toHaveBeenLastCalledWith(expect.objectContaining(window))
    const chart = wrapper.findComponent({ name: 'ModelDistributionChart' })
    expect(chart.props('filters')).toMatchObject(window)
    chart.vm.$emit('ranking-click', { user_id: 12 })
    expect(push).toHaveBeenLastCalledWith({ path: '/admin/usage', query: { ...window, user_id: '12' } })

    await wrapper.findAll('button').find(b => b.text() === 'common.refresh')!.trigger('click')
    await flushPromises()
    for (const request of requests) {
      expect(request).toHaveBeenLastCalledWith(expect.objectContaining({ period: '24h', as_of: '2026-08-05T00:01:00.000Z' }))
    }
    wrapper.findComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
      startDate: '2026-08-01', endDate: '2026-08-05', preset: null
    })
    await flushPromises()
    const calendar = { start_date: '2026-08-01', end_date: '2026-08-05' }
    for (const request of requests) {
      const last = request.mock.calls.at(-1)![0]
      expect(last).toMatchObject(calendar)
      expect(last).not.toHaveProperty('as_of')
      expect(last).not.toHaveProperty('period')
    }
    chart.vm.$emit('ranking-click', { user_id: 12 })
    expect(push).toHaveBeenLastCalledWith({ path: '/admin/usage', query: { ...calendar, user_id: '12' } })
    wrapper.unmount()
  })
})
