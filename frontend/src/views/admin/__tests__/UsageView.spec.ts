import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, ref } from 'vue'

import UsageView from '../UsageView.vue'
import type { AdminUsageQueryParams } from '@/api/admin/usage'

const { list, exportList, getStats, getSnapshotV2, getById, getModelStats, listErrorLogs, routeQuery, aoaToSheet, sheetAddAoa, saveAs, xlsxWrite } = vi.hoisted(() => {
  vi.stubGlobal('localStorage', {
    getItem: vi.fn(() => null),
    setItem: vi.fn(),
    removeItem: vi.fn(),
  })

  return {
    list: vi.fn(),
		exportList: vi.fn(),
    getStats: vi.fn(),
    getSnapshotV2: vi.fn(),
    getById: vi.fn(),
    getModelStats: vi.fn(),
    listErrorLogs: vi.fn(),
    routeQuery: {} as Record<string, string>,
		aoaToSheet: vi.fn(() => ({})),
		sheetAddAoa: vi.fn(),
		saveAs: vi.fn(),
		xlsxWrite: vi.fn(() => new Uint8Array([1, 2, 3])),
  }
})

const messages: Record<string, string> = {
  'admin.dashboard.timeRange': 'Time Range',
  'admin.dashboard.day': 'Day',
  'admin.dashboard.hour': 'Hour',
  'admin.usage.failedToLoadUser': 'Failed to load user',
  'admin.usage.user': 'User',
  'admin.usage.username': 'Username',
	'admin.usage.requestId': 'Request ID',
	'admin.usage.upstreamRequestId': 'Upstream ID',
	'usage.requestedModel': 'Requested model',
	'usage.sentUpstreamModel': 'Sent upstream model',
	'usage.upstreamResponseModel': 'Upstream response model',
	'usage.upstreamModelMismatch': 'Upstream model mismatch',
	'common.yes': 'Yes',
	'common.no': 'No',
}

vi.mock('@/api/admin', () => ({
  adminAPI: {
    usage: {
      list,
      getStats,
    },
    dashboard: {
      getSnapshotV2,
      getModelStats,
    },
    users: {
      getById,
    },
  },
}))

vi.mock('@/api/admin/usage', () => ({
  adminUsageAPI: {
		list: exportList,
  },
}))

vi.mock('file-saver', () => ({ saveAs }))

vi.mock('xlsx', () => ({
	utils: {
		aoa_to_sheet: aoaToSheet,
		sheet_add_aoa: sheetAddAoa,
		book_new: vi.fn(() => ({})),
		book_append_sheet: vi.fn(),
	},
	write: xlsxWrite,
}))

vi.mock('@/api/admin/ops', () => ({
  listErrorLogs,
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showWarning: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => messages[key] ?? key,
    }),
  }
})

vi.mock('vue-router', () => ({
  useRoute: () => ({
    query: routeQuery
  })
}))

const AppLayoutStub = { template: '<div><slot /></div>' }
const UsageFiltersStub = defineComponent({
  props: { modelValue: { type: Object, required: true }, modelOptions: Array },
  setup(_, { expose }) {
    const userKeyword = ref('')
    let userSearchRevision = 0
    const setUserKeyword = (email: string) => {
      userSearchRevision += 1
      userKeyword.value = email
    }
    expose({
      getUserSearchRevision: () => userSearchRevision,
      setUserKeyword,
      simulateUserInput: setUserKeyword,
    })
    return { userKeyword }
  },
  template: '<div><span data-test="user-filter-label">{{ userKeyword }}</span><slot name="after-reset" /></div>',
})
const UsageTableStub = {
  props: ['columns'],
  emits: ['userClick'],
  template: '<div data-test="usage-table"><button class="user-click" @click="$emit(\'userClick\', 2)">user</button></div>',
}
const UserTokenRankingStub = {
  emits: ['select-user'],
  template: '<div data-test="ranking"><button class="pick-user" @click="$emit(\'select-user\', 5, \'rank@test.com\')">pick</button></div>',
}
const ModelDistributionChartStub = {
  props: ['metric'],
  emits: ['update:metric'],
  template: `
    <div data-test="model-chart">
      <span class="metric">{{ metric }}</span>
      <button class="switch-metric" @click="$emit('update:metric', 'actual_cost')">switch</button>
    </div>
  `,
}
const GroupDistributionChartStub = {
  props: ['metric'],
  emits: ['update:metric'],
  template: `
    <div data-test="group-chart">
      <span class="metric">{{ metric }}</span>
      <button class="switch-metric" @click="$emit('update:metric', 'actual_cost')">switch</button>
    </div>
  `,
}

const mountRouteFilteredUsageView = () => mount(UsageView, {
  global: { stubs: {
    AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
    UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
    UserBalanceHistoryModal: true, Pagination: true, Select: true,
    DateRangePicker: true, Icon: true, TokenUsageTrend: true,
    ModelDistributionChart: true, GroupDistributionChart: true,
    EndpointDistributionChart: true, UserTokenRanking: true, OpsErrorLogTable: true,
  } },
})

describe('admin UsageView route filters', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    Object.keys(routeQuery).forEach((key) => delete routeQuery[key])
    list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockReset().mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockReset().mockResolvedValue({ models: [] })
    getById.mockReset()
  })

  afterEach(() => {
    Object.keys(routeQuery).forEach((key) => delete routeQuery[key])
    vi.useRealTimers()
  })

  it('uses the ranking cutoff across delayed requests, filter changes and errors until refresh', async () => {
    vi.setSystemTime(new Date('2026-08-05T00:01:59.990Z'))
    const range = { period: '24h', as_of: '2026-08-04T23:57:00.000Z' }
    Object.assign(routeQuery, { period: '24h', as_of: '2026-08-05T07:57:35.123+08:00' })
    listErrorLogs.mockReset().mockResolvedValue({ items: [], total: 0 })
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    const controls = wrapper.findComponent(UsageFiltersStub)
    controls.vm.$emit('update:modelValue', { billing_type: 0 })
    controls.vm.$emit('change')
    await wrapper.vm.$nextTick()
    for (const request of [list, getStats, getSnapshotV2, getModelStats]) {
      expect(request).toHaveBeenCalled()
      for (const [query] of request.mock.calls) {
        expect(query).toMatchObject(range)
        expect(query).not.toHaveProperty('start_date')
        expect(query).not.toHaveProperty('end_date')
      }
    }
    for (const name of ['ModelDistributionChart', 'GroupDistributionChart', 'EndpointDistributionChart']) {
      const chart = wrapper.findComponent({ name })
      expect(chart.props('filters')).toMatchObject({ ...range, billing_type: 0 })
      expect(chart.props('startDate')).toBeUndefined()
      expect(chart.props('endDate')).toBeUndefined()
    }
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    expect(listErrorLogs).toHaveBeenCalledWith(expect.objectContaining({
      start_time: '2026-08-03T23:57:00.000Z', end_time: range.as_of
    }))
    controls.vm.$emit('refresh')
    await flushPromises()
    for (const request of [list, getStats, getSnapshotV2, getModelStats]) {
      expect(request.mock.calls.at(-1)![0]).toMatchObject({ period: '24h', as_of: '2026-08-05T00:02:00.000Z' })
    }
    expect(listErrorLogs).toHaveBeenLastCalledWith(expect.objectContaining({ end_time: '2026-08-05T00:02:00.000Z' }))
    wrapper.unmount()
  })

  it('resets both pages and discards failed modules only when the cutoff changes', async () => {
    vi.setSystemTime(new Date('2026-08-05T00:01:00Z'))
    list.mockResolvedValue({ items: [{ id: 1 }], total: 200 })
    listErrorLogs.mockReset().mockResolvedValue({ items: [{ id: 2 }], total: 100 })
    getSnapshotV2.mockResolvedValue({ trend: [{ requests: 4 }], groups: [{ id: 3 }] })
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    const refresh = () => wrapper.getComponent(UsageFiltersStub).vm.$emit('refresh')
    const errors = wrapper.getComponent({ name: 'OpsErrorLogTable' })
    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 3)
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    errors.vm.$emit('update:page', 2)
    await flushPromises()
    refresh()
    await flushPromises()
    expect(list.mock.lastCall![0].page).toBe(3)
    expect(listErrorLogs.mock.lastCall![0].page).toBe(2)
    expect(errors.props('total')).toBe(100)
    expect(wrapper.getComponent({ name: 'TokenUsageTrend' }).props('trendData')).toEqual([{ requests: 4 }])

    vi.advanceTimersByTime(60_000)
    for (const request of [list, listErrorLogs, getStats, getSnapshotV2]) request.mockRejectedValueOnce(new Error('offline'))
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'new' }] })
    refresh()
    await flushPromises()
    expect(list.mock.lastCall![0].page).toBe(1)
    expect(listErrorLogs.mock.lastCall![0].page).toBe(1)
    expect(errors.props()).toMatchObject({ rows: [], total: 0, page: 1 })
    expect(wrapper.getComponent({ name: 'UsageTable' }).props('data')).toEqual([])
    expect(wrapper.findComponent({ name: 'Pagination' }).exists()).toBe(false)
    expect(wrapper.getComponent({ name: 'UsageStatsCards' }).props('stats')).toBeNull()
    expect(wrapper.getComponent({ name: 'TokenUsageTrend' }).props('trendData')).toEqual([])
    expect(wrapper.getComponent({ name: 'GroupDistributionChart' }).props('groupStats')).toEqual([])
    expect(wrapper.getComponent({ name: 'ModelDistributionChart' }).props('modelStats')).toEqual([{ model: 'new' }])
    wrapper.unmount()
  })

  it.each(['upstream', 'mapping'])('refreshes requested model options while showing the %s chart', async (source) => {
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'old' }] })
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    expect(getSnapshotV2.mock.lastCall![0].include_model_stats).toBe(false)

    const chart = wrapper.getComponent({ name: 'ModelDistributionChart' })
    const controls = wrapper.getComponent(UsageFiltersStub)
    chart.vm.$emit('update:source', source)
    await flushPromises()
    getModelStats.mockResolvedValue({ models: [{ model: 'chart-only' }] })
    getSnapshotV2.mockImplementation(({ include_model_stats }) => ({
      models: include_model_stats ? [{ model: 'new' }] : []
    }))
    if (source === 'upstream') {
      vi.advanceTimersByTime(60_000)
      controls.vm.$emit('refresh')
    } else {
      wrapper.getComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
        startDate: '2026-08-01', endDate: '2026-08-07', preset: null
      })
    }
    await flushPromises()
    expect(controls.props('modelOptions')).toEqual(['new'])
    expect(chart.props(`${source}ModelStats`)).toEqual([{ model: 'chart-only' }])
    chart.vm.$emit('update:source', 'requested')
    await flushPromises()
    expect(chart.props('modelStats')).toEqual([{ model: 'new' }])
    wrapper.unmount()
  })

  it.each(['upstream', 'mapping'])('keeps current filter options when switching to %s during a range change', async (source) => {
    let resolveOld!: (data: { models: { model: string }[] }) => void
    let resolveCurrent!: typeof resolveOld
    getModelStats.mockReturnValueOnce(new Promise(resolve => { resolveOld = resolve }))
      .mockReturnValueOnce(new Promise(resolve => { resolveCurrent = resolve }))
      .mockResolvedValueOnce({ models: [{ model: 'chart-only' }] })
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    const controls = wrapper.getComponent(UsageFiltersStub)
    const chart = wrapper.getComponent({ name: 'ModelDistributionChart' })
    wrapper.getComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
      startDate: '2026-08-01', endDate: '2026-08-07', preset: null
    })
    chart.vm.$emit('update:source', source)
    await flushPromises()
    expect(chart.props('loading')).toBe(false)
    expect(chart.props(`${source}ModelStats`)).toEqual([{ model: 'chart-only' }])
    resolveCurrent({ models: [{ model: 'current' }] })
    await flushPromises()
    expect(controls.props('modelOptions')).toEqual(['current'])
    resolveOld({ models: [{ model: 'stale' }] })
    await flushPromises()
    expect(controls.props('modelOptions')).toEqual(['current'])
    wrapper.unmount()
  })

  it('ignores a late snapshot after switching back to requested models', async () => {
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    const chart = wrapper.getComponent({ name: 'ModelDistributionChart' })
    chart.vm.$emit('update:source', 'mapping')
    await flushPromises()
    let resolveSnapshot!: (data: { models: { model: string }[] }) => void
    getSnapshotV2.mockReturnValueOnce(new Promise(resolve => { resolveSnapshot = resolve }))
    const controls = wrapper.getComponent(UsageFiltersStub)
    controls.vm.$emit('refresh')
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'latest' }] })
    chart.vm.$emit('update:source', 'requested')
    await flushPromises()
    resolveSnapshot({ models: [{ model: 'older' }] })
    await flushPromises()
    expect(controls.props('modelOptions')).toEqual(['latest'])
    wrapper.unmount()
  })

  it('drops previous model options but keeps the active filter when the window changes', async () => {
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'retired' }, { model: 'selected' }] })
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    const controls = wrapper.getComponent(UsageFiltersStub)
    expect(controls.props('modelOptions')).toEqual(['retired', 'selected'])
    controls.vm.$emit('update:modelValue', { model: 'selected' })
    wrapper.getComponent({ name: 'DateRangePicker' }).vm.$emit('change', { startDate: '2026-08-01', endDate: '2026-08-01', preset: null })
    await flushPromises()
    expect(controls.props('modelOptions')).toEqual(['selected'])
    expect(list.mock.lastCall![0]).toMatchObject({ model: 'selected', start_date: '2026-08-01' })
    wrapper.unmount()
  })

  it('falls back to the current rolling minute for an impossible date in a link', async () => {
    vi.setSystemTime(new Date('2026-08-05T00:01:22Z'))
    Object.assign(routeQuery, { period: '24h', as_of: '2026-02-30T12:34:00Z' })
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    expect(list.mock.lastCall![0]).toMatchObject({ period: '24h', as_of: '2026-08-05T00:01:00.000Z' })
    wrapper.unmount()
  })

  it('never passes dates from a mixed rolling link to cleanup', async () => {
    Object.assign(routeQuery, { period: '24h', as_of: '2026-01-01T12:00:00Z', start_date: '2026-01-01', end_date: '2026-01-07', user_id: '42' })
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    expect(list.mock.calls[0][0]).toMatchObject({ period: '24h', user_id: 42 })
    expect(wrapper.getComponent({ name: 'UsageCleanupDialog' }).props()).toMatchObject({ startDate: '', endDate: '' })
    wrapper.unmount()
  })

  it('keeps yesterday-to-today links as local calendar days, including on refresh', async () => {
    vi.setSystemTime(new Date(2026, 7, 5, 12))
    const range = { start_date: '2026-08-04', end_date: '2026-08-05' }
    Object.assign(routeQuery, range)
    listErrorLogs.mockReset().mockResolvedValue({ items: [], total: 0 })
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    wrapper.findComponent(UsageFiltersStub).vm.$emit('refresh')
    for (const request of [list, getStats, getSnapshotV2, getModelStats]) {
      for (const [query] of request.mock.calls) {
        expect(query).toMatchObject(range)
        expect(query).not.toHaveProperty('period')
        expect(query).not.toHaveProperty('as_of')
      }
    }
    expect(listErrorLogs).toHaveBeenLastCalledWith(expect.objectContaining({
      start_time: new Date(2026, 7, 4).toISOString(), end_time: new Date(2026, 7, 5, 23, 59, 59, 999).toISOString()
    }))
    wrapper.unmount()
  })

  it('opens task history without exposing rolling dates for cleanup, including after reset', async () => {
    vi.setSystemTime(new Date('2026-08-05T00:01:59Z'))
    const wrapper = mountRouteFilteredUsageView()
    const controls = wrapper.findComponent(UsageFiltersStub)
    controls.vm.$emit('cleanup')
    await wrapper.vm.$nextTick()
    expect(wrapper.findComponent({ name: 'UsageCleanupDialog' }).props()).toMatchObject({
      show: true, startDate: '', endDate: ''
    })
    wrapper.findComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
      startDate: '2026-08-04', endDate: '2026-08-05', preset: null
    })
    await wrapper.vm.$nextTick()
    controls.vm.$emit('cleanup')
    await wrapper.vm.$nextTick()
    expect(wrapper.findComponent({ name: 'UsageCleanupDialog' }).props()).toMatchObject({
      show: true, startDate: '2026-08-04', endDate: '2026-08-05'
    })
    vi.advanceTimersByTime(61_000)
    controls.vm.$emit('reset')
    controls.vm.$emit('cleanup')
    await wrapper.vm.$nextTick()
    expect(wrapper.findComponent({ name: 'UsageCleanupDialog' }).props()).toMatchObject({
      show: true, startDate: '', endDate: ''
    })
    expect(list.mock.calls.at(-1)![0]).toMatchObject({ period: '24h', as_of: '2026-08-05T00:03:00.000Z' })
    wrapper.unmount()
  })

  it('keeps partial date URLs nonrolling but never cleans up an inferred date', async () => {
    routeQuery.start_date = '2026-06-01'
    const wrapper = mountRouteFilteredUsageView()
    wrapper.findComponent(UsageFiltersStub).vm.$emit('cleanup')
    await wrapper.vm.$nextTick()
    expect(list.mock.calls[0][0]).not.toHaveProperty('as_of')
    expect(wrapper.findComponent({ name: 'UsageCleanupDialog' }).props()).toMatchObject({
      show: true, startDate: '', endDate: ''
    })
    wrapper.unmount()
  })

  it('shows the routed user while applying user_id to usage requests', async () => {
    routeQuery.user_id = '42'
    getById.mockResolvedValue({ id: 42, email: 'route-user@test.com' })

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(getById).toHaveBeenCalledWith(42, true)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 42 }), expect.anything())
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('route-user@test.com')
  })

  it('does not apply a stale routed user label after user_id changes', async () => {
    routeQuery.user_id = '42'
    let resolveLookup!: (user: { id: number; email: string }) => void
    getById.mockReturnValue(new Promise((resolve) => { resolveLookup = resolve }))

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.vm as any).filters.user_id = 84
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).setUserKeyword('current-user@test.com')

    resolveLookup({ id: 42, email: 'stale-user@test.com' })
    await flushPromises()

    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('current-user@test.com')
  })

  it('does not overwrite newer user input when the routed user lookup succeeds', async () => {
    routeQuery.user_id = '42'
    let resolveLookup!: (user: { id: number; email: string }) => void
    getById.mockReturnValue(new Promise((resolve) => { resolveLookup = resolve }))

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).simulateUserInput('new-search@test.com')

    resolveLookup({ id: 42, email: 'route-user@test.com' })
    await flushPromises()

    expect((wrapper.vm as any).filters.user_id).toBe(42)
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('new-search@test.com')
  })

  it('does not overwrite newer user input when the routed user lookup fails', async () => {
    routeQuery.user_id = '42'
    let rejectLookup!: (error: Error) => void
    getById.mockReturnValue(new Promise((_, reject) => { rejectLookup = reject }))

    const wrapper = mountRouteFilteredUsageView()
    await wrapper.vm.$nextTick()
    ;(wrapper.findComponent(UsageFiltersStub).vm as any).simulateUserInput('new-search@test.com')

    rejectLookup(new Error('lookup failed'))
    await flushPromises()

    expect((wrapper.vm as any).filters.user_id).toBe(42)
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('new-search@test.com')
  })

  it('shows the routed user ID when its label lookup fails', async () => {
    routeQuery.user_id = '42'
    getById.mockRejectedValue(new Error('lookup failed'))

    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()

    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 42 }), expect.anything())
    expect(wrapper.find('[data-test="user-filter-label"]').text()).toBe('42')
  })
})

describe('admin UsageView native compaction filter', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockReset().mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockReset().mockResolvedValue({ models: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('propagates the filter to list/stats/model/snapshot requests and clears it on reset', async () => {
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120)
    await flushPromises()

    list.mockClear()
    getStats.mockClear()
    getModelStats.mockClear()
    getSnapshotV2.mockClear()

    ;(wrapper.vm as any).filters.native_compaction_v2 = true
    ;(wrapper.vm as any).applyFilters()
    await flushPromises()

    expect((wrapper.vm as any).breakdownFilters.native_compaction_v2).toBe(true)
    expect(list).toHaveBeenCalledWith(
      expect.objectContaining({ native_compaction_v2: true }),
      expect.anything()
    )
    expect(getStats).toHaveBeenCalledWith(expect.objectContaining({ native_compaction_v2: true }))
    expect(getModelStats).toHaveBeenCalledWith(expect.objectContaining({ native_compaction_v2: true }))
    expect(getSnapshotV2).toHaveBeenCalledWith(expect.objectContaining({ native_compaction_v2: true }))

    list.mockClear()
    getStats.mockClear()
    getModelStats.mockClear()
    getSnapshotV2.mockClear()

    ;(wrapper.vm as any).resetFilters()
    await flushPromises()

    expect((wrapper.vm as any).filters.native_compaction_v2).toBeNull()
    expect((wrapper.vm as any).breakdownFilters).not.toHaveProperty('native_compaction_v2')
    expect(list).toHaveBeenCalledWith(
      expect.objectContaining({ native_compaction_v2: null }),
      expect.anything()
    )
    expect(getStats).toHaveBeenCalledWith(expect.objectContaining({ native_compaction_v2: null }))
    expect(getModelStats).toHaveBeenCalledWith(expect.objectContaining({ native_compaction_v2: null }))
    expect(getSnapshotV2).toHaveBeenCalledWith(expect.objectContaining({ native_compaction_v2: null }))
  })
})

describe('admin UsageView distribution metric toggles', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getById.mockReset()
    getModelStats.mockReset()

    list.mockResolvedValue({
      items: [],
      total: 0,
      pages: 0,
    })
    getStats.mockResolvedValue({
      total_requests: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_tokens: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({
      trend: [],
      models: [],
      groups: [],
    })
    getModelStats.mockResolvedValue({ models: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('keeps previous model stats visible during refresh until new data arrives', async () => {
    vi.setSystemTime(new Date('2026-08-05T00:01:00Z'))
    // 首次加载返回 A
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'A', total_tokens: 10 }] })

    const wrapper = mount(UsageView, {
      global: { stubs: {
        AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
        UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
        UserBalanceHistoryModal: true, AuditLogModal: true, Pagination: true, Select: true,
        DateRangePicker: true, Icon: true, TokenUsageTrend: true,
        ModelDistributionChart: ModelDistributionChartStub, GroupDistributionChart: GroupDistributionChartStub,
        EndpointDistributionChart: true, UserTokenRanking: true,
      } },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'A', total_tokens: 10 }])

    // 刷新:让第二次 getModelStats 处于 pending,断言旧数据 A 仍在(不被清空成 [])
    let resolveSecond: (v: any) => void = () => {}
    getModelStats.mockReturnValueOnce(new Promise((res) => { resolveSecond = res }))
    ;(wrapper.vm as any).refreshData()
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'A', total_tokens: 10 }])

    // 新数据到达后替换为 B
    resolveSecond({ models: [{ model: 'B', total_tokens: 20 }] })
    await flushPromises()
    expect((wrapper.vm as any).requestedModelStats).toEqual([{ model: 'B', total_tokens: 20 }])
  })

  it('keeps model and group metric toggles independent without refetching chart data', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: true,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: ModelDistributionChartStub,
          GroupDistributionChart: GroupDistributionChartStub,
          UserTokenRanking: true,
        },
      },
    })

    vi.advanceTimersByTime(120)
    await flushPromises()

    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
    expect(getSnapshotV2).toHaveBeenCalledWith(expect.objectContaining({
      period: '24h',
      as_of: list.mock.calls[0][0].as_of,
      granularity: 'hour'
    }))

    const modelChart = wrapper.find('[data-test="model-chart"]')
    const groupChart = wrapper.find('[data-test="group-chart"]')

    expect(modelChart.find('.metric').text()).toBe('tokens')
    expect(groupChart.find('.metric').text()).toBe('tokens')

    await modelChart.find('.switch-metric').trigger('click')
    await flushPromises()

    expect(modelChart.find('.metric').text()).toBe('actual_cost')
    expect(groupChart.find('.metric').text()).toBe('tokens')
    expect(getSnapshotV2).toHaveBeenCalledTimes(1)

    await groupChart.find('.switch-metric').trigger('click')
    await flushPromises()

    expect(modelChart.find('.metric').text()).toBe('actual_cost')
    expect(groupChart.find('.metric').text()).toBe('actual_cost')
    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
  })
})

describe('admin UsageView request ID column visibility', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.mocked(localStorage.getItem).mockReset().mockReturnValue(null)
    vi.mocked(localStorage.setItem).mockReset()
    list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockReset().mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockReset().mockResolvedValue({ models: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('keeps request ID hidden by default and allows enabling it from column settings', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })
    await wrapper.vm.$nextTick()

    const usageTable = wrapper.findComponent(UsageTableStub)
    expect(usageTable.props('columns')).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id' })]),
    )

    await wrapper.get('button[title="admin.users.columnSettings"]').trigger('click')
    const requestIdToggle = wrapper.findAll('button').find((button) => button.text() === 'Request ID')
    expect(requestIdToggle).toBeDefined()
    await requestIdToggle!.trigger('click')

    expect(usageTable.props('columns')).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'request_id', label: 'Request ID' })]),
    )
    expect(localStorage.setItem).toHaveBeenCalledWith(
      'usage-hidden-columns-version',
      'upstream-request-id-hidden-by-default',
    )
  })

  it('keeps upstream ID hidden by default and allows enabling it from column settings', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })
    await wrapper.vm.$nextTick()

    const usageTable = wrapper.findComponent(UsageTableStub)
    expect(usageTable.props('columns')).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'upstream_request_id' })]),
    )

    await wrapper.get('button[title="admin.users.columnSettings"]').trigger('click')
    const upstreamToggle = wrapper.findAll('button').find((button) => button.text() === 'Upstream ID')
    expect(upstreamToggle).toBeDefined()
    await upstreamToggle!.trigger('click')

    expect(usageTable.props('columns')).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'upstream_request_id', label: 'Upstream ID' })]),
    )
  })

  it('shows username column by default and allows hiding it from column settings', async () => {
    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })
    await wrapper.vm.$nextTick()

    const usageTable = wrapper.findComponent(UsageTableStub)
    expect(usageTable.props('columns')).toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'username', label: 'Username' })]),
    )

    await wrapper.get('button[title="admin.users.columnSettings"]').trigger('click')
    const usernameToggle = wrapper.get('[data-testid="usage-column-toggle-username"]')
    await usernameToggle.trigger('click')

    expect(usageTable.props('columns')).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ key: 'username' })]),
    )
  })
})

describe('admin UsageView handleUserClick', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getById.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('opens user via include_deleted when clicking a usage row user', async () => {
    getById.mockResolvedValue({ id: 2, email: 'd@test.com', deleted_at: '2026-05-28T00:00:00Z' })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          UsageStatsCards: true,
          UsageFilters: UsageFiltersStub,
          UsageTable: UsageTableStub,
          UsageExportProgress: true,
          UsageCleanupDialog: true,
          UserBalanceHistoryModal: true,
          AuditLogModal: true,
          Pagination: true,
          Select: true,
          DateRangePicker: true,
          Icon: true,
          TokenUsageTrend: true,
          ModelDistributionChart: true,
          GroupDistributionChart: true,
          EndpointDistributionChart: true,
          UserTokenRanking: true,
        },
      },
    })

    vi.advanceTimersByTime(120)
    await flushPromises()

    await wrapper.find('[data-test="usage-table"] .user-click').trigger('click')
    await flushPromises()

    expect(getById).toHaveBeenCalledWith(2, true)
  })
})

describe('admin UsageView errors tab filter forwarding', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getModelStats.mockReset()
    listErrorLogs.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockResolvedValue({ models: [] })
    listErrorLogs.mockResolvedValue({ items: [], total: 0, pages: 0 })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('forwards model/account_id/group_id to listErrorLogs on the errors tab', async () => {
    const wrapper = mount(UsageView, {
      global: { stubs: {
        AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
        UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
        UserBalanceHistoryModal: true, AuditLogModal: true, Pagination: true, Select: true,
        DateRangePicker: true, Icon: true, TokenUsageTrend: true,
        ModelDistributionChart: true, GroupDistributionChart: true, EndpointDistributionChart: true,
        UserTokenRanking: true, OpsErrorLogTable: true, OpsErrorDetailModal: true,
      } },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    // 模拟用户在过滤器里选择了模型/账户/分组
    const vm = wrapper.vm as any
    vm.filters.model = 'gpt-5.3-codex'
    vm.filters.account_id = 7
    vm.filters.group_id = 3
    await flushPromises()

    // 切换到「错误请求」标签（第二个 tab 按钮）触发 loadAdminErrors
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    await tabs[1].trigger('click')
    await flushPromises()

    expect(listErrorLogs).toHaveBeenCalledWith(expect.objectContaining({
      view: 'all',
      model: 'gpt-5.3-codex',
      account_id: 7,
      group_id: 3,
    }))
  })
})

describe('admin UsageView ranking tab', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    list.mockReset()
    getStats.mockReset()
    getSnapshotV2.mockReset()
    getModelStats.mockReset()

    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStats.mockResolvedValue({
      total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
      total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
    })
    getSnapshotV2.mockResolvedValue({ trend: [], models: [], groups: [] })
    getModelStats.mockResolvedValue({ models: [] })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('mounts ranking lazily and drill-down sets user filter then jumps back to usage tab', async () => {
    const wrapper = mount(UsageView, {
      global: { stubs: {
        AppLayout: AppLayoutStub, UsageStatsCards: true, UsageFilters: UsageFiltersStub,
        UsageTable: true, UsageExportProgress: true, UsageCleanupDialog: true,
        UserBalanceHistoryModal: true, Pagination: true, Select: true,
        DateRangePicker: true, Icon: true, TokenUsageTrend: true,
        ModelDistributionChart: true, GroupDistributionChart: true, EndpointDistributionChart: true,
        UserTokenRanking: UserTokenRankingStub, OpsErrorLogTable: true, OpsErrorDetailModal: true,
      } },
    })
    vi.advanceTimersByTime(120)
    await flushPromises()

    // 懒挂载:切到排行 tab 前不渲染
    expect(wrapper.find('[data-test="ranking"]').exists()).toBe(false)

    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    expect(tabs).toHaveLength(3)
    await tabs[2].trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-test="ranking"]').exists()).toBe(true)

    // 下钻:设置 user_id、切回用量明细 tab 并按新筛选重新拉取列表
    list.mockClear()
    await wrapper.find('[data-test="ranking"] .pick-user').trigger('click')
    await flushPromises()

    expect((wrapper.vm as any).activeTab).toBe('usage')
    expect((wrapper.vm as any).filters.user_id).toBe(5)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ user_id: 5 }), expect.anything())
  })
})

describe('admin UsageView Excel export', () => {
	beforeEach(() => {
		vi.useFakeTimers()
		list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
		exportList.mockReset().mockResolvedValue({
			items: [{
				id: 1,
				created_at: '2026-08-04T00:00:00Z',
				user: { id: 7, email: 'alice@test.com', username: 'Alice' },
				model: 'gpt-5.6-sol',
				upstream_model: 'gpt-5.5',
				upstream_response_model: 'gpt-5.4',
				upstream_model_mismatch: true,
				request_type: 'sync',
				input_tokens: 1,
				output_tokens: 1,
				cache_read_tokens: 0,
				cache_creation_tokens: 0,
				duration_ms: 10,
			}],
			total: 1,
			pages: 1,
		})
		getStats.mockReset().mockResolvedValue({
			total_requests: 0, total_input_tokens: 0, total_output_tokens: 0,
			total_cache_tokens: 0, total_tokens: 0, total_cost: 0, total_actual_cost: 0, average_duration_ms: 0,
		})
		getSnapshotV2.mockReset().mockResolvedValue({ trend: [], models: [], groups: [] })
		getModelStats.mockReset().mockResolvedValue({ models: [] })
		aoaToSheet.mockClear()
		sheetAddAoa.mockClear()
		saveAs.mockClear()
		xlsxWrite.mockClear()
	})

	afterEach(() => {
		vi.useRealTimers()
	})

	it('captures every filter and sort before workbook import and reuses the window and filename across pages', async () => {
		vi.setSystemTime(new Date(2026, 7, 5, 12, 10, 44))
		const wrapper = mountRouteFilteredUsageView()
		const controls = wrapper.findComponent(UsageFiltersStub)
		const table = wrapper.findComponent({ name: 'UsageTable' })
		const filters: AdminUsageQueryParams = { user_id: 7, api_key_id: 3, group_id: 5, account_id: 10, model: 'initial',
			billing_type: 0, billing_mode: 'token', native_compaction_v2: true, upstream_model_mismatch: false, request_type: 'sync' }
		controls.vm.$emit('update:modelValue', { ...filters })
		table.vm.$emit('sort', 'model', 'asc')
		exportList.mockImplementationOnce(async () => {
			wrapper.findComponent({ name: 'DateRangePicker' }).vm.$emit('change', { startDate: '2026-07-01', endDate: '2026-07-03', preset: null })
			table.vm.$emit('sort', 'created_at', 'desc')
			return { items: Array(100).fill({}), total: 101 }
		})
		// Vue Test Utils exposes setup bindings at runtime, including the async export handler.
		const view = wrapper.vm as unknown as { exportToExcel: () => Promise<void> }
		const exporting = view.exportToExcel()
		controls.vm.$emit('update:modelValue', { model: 'changed' })
		vi.advanceTimersByTime(120_000)
		controls.vm.$emit('refresh')
		await exporting
		expect(exportList).toHaveBeenCalledTimes(2)
		for (const [index, [query]] of exportList.mock.calls.entries()) {
			expect(query).toMatchObject({ ...filters, stream: false, sort_by: 'model', sort_order: 'asc',
				page: index + 1, page_size: 100, exact_total: true, period: '24h', as_of: new Date(2026, 7, 5, 12, 10).toISOString() })
			expect(query).not.toHaveProperty('start_date')
			expect(query).not.toHaveProperty('end_date')
		}
		const cutoff = new Date(2026, 7, 5, 12, 10).toISOString().replace(/:/g, '-')
		expect(saveAs).toHaveBeenCalledWith(expect.any(Blob), `usage_24h_${cutoff}.xlsx`)
		wrapper.unmount()
	})

	it('exports requested, sent, response, and mismatch as separate admin columns', async () => {
		const wrapper = mountRouteFilteredUsageView()
		vi.advanceTimersByTime(120)
		await flushPromises()
		;(wrapper.vm as any).filters.native_compaction_v2 = true

		await (wrapper.vm as any).exportToExcel()
		await flushPromises()

		expect(exportList).toHaveBeenCalledWith(
			expect.objectContaining({ native_compaction_v2: true }),
			expect.anything()
		)

		const headers = aoaToSheet.mock.calls[0][0][0]
		expect(headers.slice(1, 3)).toEqual(['User', 'Username'])
		expect(headers.slice(5, 9)).toEqual([
			'Requested model',
			'Sent upstream model',
			'Upstream response model',
			'Upstream model mismatch',
		])
		const row = sheetAddAoa.mock.calls[0][1][0]
		expect(row.slice(1, 3)).toEqual(['alice@test.com', 'Alice'])
		expect(row.slice(5, 9)).toEqual(['gpt-5.6-sol', 'gpt-5.5', 'gpt-5.4', 'Yes'])
		expect(saveAs).toHaveBeenCalledTimes(1)
	})

	it('exports numeric cost components for image and text-only requests', async () => {
		exportList.mockResolvedValueOnce({
			items: [
				{ input_cost: 0.001, image_input_cost: 0.020, image_output_cost: 0.120, total_cost: 0.141 },
				{ output_cost: 0.003, cache_read_cost: 0.002, cache_creation_cost: 0.004, total_cost: 0.009 },
			],
			total: 2,
		})
		const wrapper = mountRouteFilteredUsageView()
		await (wrapper.vm as any).exportToExcel()

		const headers = aoaToSheet.mock.calls[0][0][0]
		const rows = sheetAddAoa.mock.calls[0][1]
		const costColumns = [
			'admin.usage.inputCost', 'admin.usage.outputCost', 'usage.imageInputCost',
			'usage.imageOutputCost', 'admin.usage.cacheReadCost', 'admin.usage.cacheCreationCost',
		].map(header => headers.indexOf(header))
		expect(rows.map(row => costColumns.map(column => row[column]))).toEqual([
			[0.001, 0, 0.020, 0.120, 0, 0],
			[0, 0.003, 0, 0, 0.002, 0.004],
		])
	})
})
