import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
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

enableAutoUnmount(afterEach)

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
    listErrorLogs.mockReset().mockResolvedValue({ items: [], total: 0 })
  })

  afterEach(() => {
    Object.keys(routeQuery).forEach((key) => delete routeQuery[key])
    vi.useRealTimers()
  })

  it('marks the fast list total as a lower bound and clears it on the last page', async () => {
    list.mockResolvedValueOnce({ items: [], total: 21, pages: 2, total_is_lower_bound: true })
      .mockResolvedValueOnce({ items: [], total: 37, pages: 2 })
    const wrapper = mountRouteFilteredUsageView()
    await flushPromises()
    const pagination = wrapper.getComponent({ name: 'Pagination' })
    expect(pagination.props('totalIsLowerBound')).toBe(true)
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ exact_total: false }), expect.anything())

    pagination.vm.$emit('update:page', 2)
    await flushPromises()
    expect(pagination.props('total')).toBe(37)
    expect(pagination.props('totalIsLowerBound')).toBe(false)
  })

  const requests = [list, getStats, getSnapshotV2, getModelStats]
  const calendar = { startDate: '2026-08-04', endDate: '2026-08-05' }

  async function mountRangeView() {
    const wrapper = mountRouteFilteredUsageView()
    vi.advanceTimersByTime(120) // include the delayed dashboard snapshot
    await flushPromises()
    const component = (name: string) => wrapper.getComponent({ name })
    const controls = wrapper.getComponent(UsageFiltersStub)
    const chart = component('ModelDistributionChart')
    const pickDates = (range = calendar) => component('DateRangePicker').vm.$emit('change', range)
    const openErrors = () => wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    return { wrapper, component, controls, chart, pickDates, openErrors }
  }

  it.each([
    ['6h', '2026-08-04T17:57:00.000Z'],
    ['24h', '2026-08-03T23:57:00.000Z'],
  ])('pins a %s ranking link across filters, charts and errors until refresh', async (period, start_time) => {
    vi.setSystemTime(new Date('2026-08-05T00:01:59.990Z'))
    Object.assign(routeQuery, { period, as_of: '2026-08-05T07:57:35.123+08:00' })
    const { controls, component, openErrors } = await mountRangeView()
    const range = { period, as_of: '2026-08-04T23:57:00.000Z' }
    controls.vm.$emit('update:modelValue', { billing_type: 0, request_type: 'sync', native_compaction_v2: false })
    controls.vm.$emit('change')
    await flushPromises()
    for (const request of requests) {
      expect(request.mock.lastCall![0]).toMatchObject({ billing_type: 0, stream: false, native_compaction_v2: false })
      for (const [params] of request.mock.calls) {
        expect(params).toMatchObject(range)
        expect(params).not.toHaveProperty('start_date')
        expect(params).not.toHaveProperty('end_date')
      }
    }
    for (const name of ['ModelDistributionChart', 'GroupDistributionChart', 'EndpointDistributionChart']) {
      expect(component(name).props()).toMatchObject({
        filters: { ...range, billing_type: 0 }, startDate: undefined, endDate: undefined,
      })
    }
    await openErrors()
    expect(listErrorLogs.mock.lastCall![0]).toMatchObject({ start_time, end_time: range.as_of })
    controls.vm.$emit('refresh')
    await flushPromises()
    const as_of = '2026-08-05T00:02:00.000Z'
    for (const request of requests) expect(request.mock.lastCall![0]).toMatchObject({ period, as_of })
    expect(listErrorLogs.mock.lastCall![0].end_time).toBe(as_of)
  })

  it('resets both pages and discards failed modules only when the cutoff changes', async () => {
    vi.setSystemTime(new Date('2026-08-05T00:01:00Z'))
    list.mockResolvedValue({ items: [{ id: 1 }], total: 200 })
    listErrorLogs.mockResolvedValue({ items: [{ id: 2 }], total: 100 })
    getSnapshotV2.mockResolvedValue({ trend: [{ requests: 4 }], groups: [{ id: 3 }] })
    const { wrapper, component, controls, chart, openErrors } = await mountRangeView()
    const errors = component('OpsErrorLogTable')
    component('Pagination').vm.$emit('update:page', 3)
    await openErrors()
    errors.vm.$emit('update:page', 2)
    await flushPromises()
    controls.vm.$emit('refresh')
    await flushPromises()
    expect(list.mock.lastCall![0].page).toBe(3)
    expect(listErrorLogs.mock.lastCall![0].page).toBe(2)
    expect(errors.props('total')).toBe(100)
    expect(component('TokenUsageTrend').props('trendData')).toEqual([{ requests: 4 }])

    vi.advanceTimersByTime(60_000)
    for (const request of [list, listErrorLogs, getStats, getSnapshotV2]) request.mockRejectedValueOnce(new Error('offline'))
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'new' }] })
    controls.vm.$emit('refresh')
    await flushPromises()
    expect(list.mock.lastCall![0].page).toBe(1)
    expect(listErrorLogs.mock.lastCall![0].page).toBe(1)
    expect(errors.props()).toMatchObject({ rows: [], total: 0, page: 1 })
    expect(component('UsageTable').props('data')).toEqual([])
    expect(wrapper.findComponent({ name: 'Pagination' }).exists()).toBe(false)
    expect(component('UsageStatsCards').props('stats')).toBeNull()
    expect(component('TokenUsageTrend').props('trendData')).toEqual([])
    expect(component('GroupDistributionChart').props('groupStats')).toEqual([])
    expect(chart.props('modelStats')).toEqual([{ model: 'new' }])
  })

  it.each(['upstream', 'mapping'])('updates filter options independently of the %s chart', async (source) => {
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'old' }] })
    const { chart, controls, pickDates } = await mountRangeView()
    expect(getSnapshotV2.mock.lastCall![0].include_model_stats).toBe(false)
    chart.vm.$emit('update:source', source)
    await flushPromises()
    getModelStats.mockResolvedValue({ models: [{ model: 'chart-only' }] })
    getSnapshotV2.mockImplementation(({ include_model_stats }) => ({
      models: include_model_stats ? [{ model: 'new' }] : [],
    }))
    vi.advanceTimersByTime(60_000)
    if (source === 'upstream') controls.vm.$emit('refresh')
    else pickDates()
    await flushPromises()
    expect(controls.props('modelOptions')).toEqual(['new'])
    expect(chart.props(`${source}ModelStats`)).toEqual([{ model: 'chart-only' }])
    chart.vm.$emit('update:source', 'requested')
    await flushPromises()
    expect(chart.props('modelStats')).toEqual([{ model: 'new' }])
  })

  function pendingModels(request: typeof getModelStats) {
    let finish!: (data: { models: { model: string }[] }) => void
    request.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    return async (model: string) => {
      finish({ models: [{ model }] })
      await flushPromises()
    }
  }

  it.each(['upstream', 'mapping'])('ignores the old range when switching to %s mid-request', async (source) => {
    const stale = pendingModels(getModelStats)
    const current = pendingModels(getModelStats)
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'chart-only' }] })
    const { controls, chart, pickDates } = await mountRangeView()
    pickDates()
    chart.vm.$emit('update:source', source)
    await flushPromises()
    expect(chart.props('loading')).toBe(false)
    expect(chart.props(`${source}ModelStats`)).toEqual([{ model: 'chart-only' }])
    await current('current')
    expect(controls.props('modelOptions')).toEqual(['current'])
    await stale('stale')
    expect(controls.props('modelOptions')).toEqual(['current'])
  })

  it('ignores a late snapshot after switching back to requested models', async () => {
    const { chart, controls } = await mountRangeView()
    chart.vm.$emit('update:source', 'mapping')
    await flushPromises()
    const stale = pendingModels(getSnapshotV2)
    controls.vm.$emit('refresh')
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'latest' }] })
    chart.vm.$emit('update:source', 'requested')
    await flushPromises()
    await stale('older')
    expect(controls.props('modelOptions')).toEqual(['latest'])
  })

  it('drops previous model options but keeps the selected filter when the window changes', async () => {
    getModelStats.mockResolvedValueOnce({ models: [{ model: 'retired' }, { model: 'selected' }] })
    const { controls, pickDates } = await mountRangeView()
    expect(controls.props('modelOptions')).toEqual(['retired', 'selected'])
    controls.vm.$emit('update:modelValue', { model: 'selected' })
    pickDates()
    await flushPromises()
    expect(controls.props('modelOptions')).toEqual(['selected'])
    expect(list.mock.lastCall![0]).toMatchObject({ model: 'selected', start_date: calendar.startDate })
  })

  it.each([
    { period: '24h', as_of: '2026-02-30T12:34:00Z' },
    { period: '24h', as_of: '2026-01-01T12:00:00Z', start_date: '2026-01-01', end_date: '2026-01-07' },
  ])('falls back to the current minute without allowing cleanup for %o', async (query) => {
    vi.setSystemTime(new Date('2026-08-05T00:01:22Z'))
    Object.assign(routeQuery, query, { user_id: '42' })
    const { component } = await mountRangeView()
    expect(list.mock.lastCall![0]).toMatchObject({ period: '24h', user_id: 42, as_of: '2026-08-05T00:01:00.000Z' })
    expect(component('UsageCleanupDialog').props()).toMatchObject({ startDate: '', endDate: '' })
  })

  it('keeps adjacent dates as calendar days, including in error records after refresh', async () => {
    vi.setSystemTime(new Date(2026, 7, 5, 12))
    const range = { start_date: calendar.startDate, end_date: calendar.endDate }
    Object.assign(routeQuery, range)
    const { controls, openErrors } = await mountRangeView()
    await openErrors()
    controls.vm.$emit('refresh')
    for (const request of requests) {
      for (const [params] of request.mock.calls) {
        expect(params).toMatchObject(range)
        expect(params).not.toHaveProperty('period')
        expect(params).not.toHaveProperty('as_of')
      }
    }
    expect(listErrorLogs.mock.lastCall![0]).toMatchObject({
      start_time: new Date(2026, 7, 4).toISOString(), end_time: new Date(2026, 7, 5, 23, 59, 59, 999).toISOString(),
    })
  })

  it.each([undefined, '2026-06-01'])('enables cleanup only for explicit dates (initial start: %s)', async (start) => {
    vi.setSystemTime(new Date('2026-08-05T00:01:10Z'))
    if (start) routeQuery.start_date = start
    const { controls, component, pickDates } = await mountRangeView()
    const noDates = { startDate: '', endDate: '' }
    const checkCleanup = async (dates: typeof calendar) => {
      controls.vm.$emit('cleanup')
      await flushPromises()
      expect(component('UsageCleanupDialog').props()).toMatchObject({ show: true, ...dates })
    }
    if (start) expect(list.mock.lastCall![0]).not.toHaveProperty('as_of')
    await checkCleanup(noDates)
    pickDates()
    await checkCleanup(calendar)
    vi.advanceTimersByTime(120_000)
    controls.vm.$emit('reset')
    await checkCleanup(noDates)
    expect(list.mock.lastCall![0]).toMatchObject({ period: '24h', as_of: '2026-08-05T00:03:00.000Z' })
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

  const mountErrorsView = async () => {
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
    return wrapper
  }

  const deferErrorList = () => {
    type Page = { items: { id: number }[]; total: number }
    let resolve!: (page: Page) => void
    let reject!: (error: Error) => void
    listErrorLogs.mockReturnValueOnce(new Promise<Page>((res, rej) => {
      resolve = res
      reject = rej
    }))
    return { resolve, reject }
  }

  it('forwards model/account_id/group_id to listErrorLogs on the errors tab', async () => {
    const wrapper = await mountErrorsView()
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
    wrapper.unmount()
  })

  it('keeps the latest error rows and total when requests finish in reverse order', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    listErrorLogs.mockResolvedValueOnce({ items: [{ id: 22 }], total: 22 })
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    const vm = wrapper.vm as any
    vm.filters.user_id = 2
    vm.applyFilters()
    await flushPromises()
    expect(listErrorLogs).toHaveBeenLastCalledWith(expect.objectContaining({ user_id: 2 }))

    first.resolve({ items: [{ id: 11 }], total: 11 })
    await flushPromises()
    expect(vm.errRows).toEqual([{ id: 22 }])
    expect(vm.errTotal).toBe(22)
    wrapper.unmount()
  })

  it('ignores a stale failure while the next error page is loading', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    const second = deferErrorList()
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    const vm = wrapper.vm as any
    vm.onErrPage(2)
    first.reject(new Error('stale'))
    await flushPromises()
    expect(vm.appStore.showError).not.toHaveBeenCalled()
    expect(vm.errLoading).toBe(true)

    second.resolve({ items: [{ id: 21 }], total: 21 })
    await flushPromises()
    expect(vm.errLoading).toBe(false)
    expect(vm.errRows).toEqual([{ id: 21 }])
    wrapper.unmount()
  })

  it('discards pending results when filters change on another tab', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    const tabs = wrapper.findAll('[data-testid="usage-detail-tab"]')
    await tabs[1].trigger('click')
    await tabs[0].trigger('click')
    const vm = wrapper.vm as any
    vm.filters.user_id = 2
    vm.applyFilters()
    first.resolve({ items: [{ id: 11 }], total: 11 })
    await flushPromises()
    expect(listErrorLogs).toHaveBeenCalledTimes(1)
    expect(vm.errRows).toEqual([])
    expect(vm.errTotal).toBe(0)

    await tabs[1].trigger('click')
    await flushPromises()
    expect(listErrorLogs).toHaveBeenCalledTimes(2)
    expect(listErrorLogs).toHaveBeenLastCalledWith(expect.objectContaining({ user_id: 2 }))
    wrapper.unmount()
  })

  it('does not notify after the view is unmounted', async () => {
    const wrapper = await mountErrorsView()
    const first = deferErrorList()
    await wrapper.findAll('[data-testid="usage-detail-tab"]')[1].trigger('click')
    const { showError } = (wrapper.vm as any).appStore
    wrapper.unmount()
    first.reject(new Error('unmounted'))
    await flushPromises()
    expect(showError).not.toHaveBeenCalled()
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
			wrapper.findComponent({ name: 'DateRangePicker' }).vm.$emit('change', { startDate: '2026-07-01', endDate: '2026-07-03' })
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

	it('resets progress before the next page arrives and cancels without an error or download', async () => {
		const wrapper = mountRouteFilteredUsageView()
		const vm = wrapper.vm as any
		try {
			await vm.exportToExcel()
			expect(vm.exportProgress.progress).toBe(100)
			expect(saveAs).toHaveBeenCalledTimes(1)

			exportList.mockImplementationOnce((_params, { signal }: { signal: AbortSignal }) =>
				new Promise((_resolve, reject) => {
					signal.addEventListener('abort', () => reject(new Error('canceled')), { once: true })
				})
			)
			const pending = vm.exportToExcel()
			await flushPromises()
			expect(exportList).toHaveBeenCalledTimes(2)
			expect(vm.exportProgress).toMatchObject({ show: true, progress: 0, current: 0, total: 0, estimatedTime: '' })
			vm.cancelExport()
			await pending

			expect(vm.appStore.showError).not.toHaveBeenCalled()
			expect(saveAs).toHaveBeenCalledTimes(1)
			expect(vm.exportProgress.show).toBe(false)
			expect(vm.exporting).toBe(false)
			await vm.exportToExcel()
			expect(saveAs).toHaveBeenCalledTimes(2)
		} finally {
			wrapper.unmount()
		}
	})

	it('still reports genuine export failures', async () => {
		const wrapper = mountRouteFilteredUsageView()
		const vm = wrapper.vm as any
		const log = vi.spyOn(console, 'error').mockImplementation(() => {})
		try {
			exportList.mockRejectedValueOnce(new Error('network failure'))
			await vm.exportToExcel()
			expect(vm.appStore.showError).toHaveBeenCalledWith('Export Failed')
			expect(saveAs).not.toHaveBeenCalled()
			expect(vm.exportProgress.show).toBe(false)
			expect(vm.exporting).toBe(false)
		} finally {
			log.mockRestore()
			wrapper.unmount()
		}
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

	it('writes compressed xlsx output with buffer mode to avoid binary-string array conversion', async () => {
		const wrapper = mountRouteFilteredUsageView()
		wrapper.getComponent({ name: 'DateRangePicker' }).vm.$emit('change', {
			startDate: '2026-08-01', endDate: '2026-08-04',
		})
		await (wrapper.vm as any).exportToExcel()
		await flushPromises()

		expect(xlsxWrite).toHaveBeenCalledWith(expect.anything(), {
			bookType: 'xlsx',
			type: 'buffer',
			compression: true,
		})
		expect(saveAs).toHaveBeenCalledTimes(1)
		const [blob, filename] = saveAs.mock.calls[0]
		expect(blob).toBeInstanceOf(Blob)
		expect((blob as Blob).type).toBe(
			'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'
		)
		expect(filename).toBe('usage_2026-08-01_to_2026-08-04.xlsx')
	})

	it('produces a readable ZIP-compressed xlsx payload with SheetJS buffer output', async () => {
		const actualXLSX = await vi.importActual<typeof import('xlsx')>('xlsx')
		const ws = actualXLSX.utils.aoa_to_sheet([
			['Time', 'Model'],
			['2026-12-24T00:00:00Z', 'gpt-5.6-sol'],
		])
		const wb = actualXLSX.utils.book_new()
		actualXLSX.utils.book_append_sheet(wb, ws, 'Usage')

		const output = actualXLSX.write(wb, {
			bookType: 'xlsx',
			type: 'buffer',
			compression: true,
		})

		expect(ArrayBuffer.isView(output)).toBe(true)
		expect(Array.from(output.slice(0, 4))).toEqual([0x50, 0x4b, 0x03, 0x04])
		expect(Array.from(output.slice(8, 10))).toEqual([0x08, 0x00])
		const parsed = actualXLSX.read(output, { type: 'array' })
		expect(actualXLSX.utils.sheet_to_json(parsed.Sheets.Usage, { header: 1 })).toEqual([
			['Time', 'Model'],
			['2026-12-24T00:00:00Z', 'gpt-5.6-sol'],
		])
	})
})
