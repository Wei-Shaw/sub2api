import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'

import AccountsView from '../AccountsView.vue'

const {
  listAccounts,
  listWithEtag,
  setSchedulable,
  getBatchTodayStats,
  getUpstreamBillingProbeSettings,
  getAllProxies,
  getAllGroups
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  listWithEtag: vi.fn(),
  setSchedulable: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getUpstreamBillingProbeSettings: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list: listAccounts,
      listWithEtag,
      setSchedulable,
      getBatchTodayStats,
      getBatchUsage: vi.fn().mockResolvedValue({ usage: {}, errors: {} }),
      getUpstreamBillingProbeSettings,
      getById: vi.fn(),
      delete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh: vi.fn(),
      refreshCredentials: vi.fn(),
      previewUpstreamGroup: vi.fn(),
      update: vi.fn()
    },
    proxies: { getAllWithCount: getAllProxies },
    groups: { getAll: getAllGroups }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showWarning: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'test-token', isSimpleMode: false })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const DataTableStub = defineComponent({
  props: { data: { type: Array, default: () => [] }, loading: Boolean },
  template: `
    <div>
      <div v-for="row in data" :key="row.id" :data-account-id="row.id">
        <slot name="cell-schedulable" :row="row" />
      </div>
    </div>
  `
})

function mountView() {
  return mount(AccountsView, {
    attachTo: document.body,
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: DataTableStub,
        AccountTableActions: {
          template: `<div><button data-test="open-create" @click="$emit('create')">create</button><slot name="after" /></div>`
        },
        AccountTableFilters: true,
        AccountBulkActionsBar: true,
        Pagination: true,
        ConfirmDialog: true,
        AccountActionMenu: true,
        ImportDataModal: true,
        ReAuthAccountModal: true,
        AccountTestModal: true,
        AccountStatsModal: true,
        ScheduledTestsPanel: true,
        SyncFromCrsModal: true,
        TempUnschedStatusModal: true,
        ErrorPassthroughRulesModal: true,
        TLSFingerprintProfilesModal: true,
        CreateAccountModal: true,
        EditAccountModal: true,
        BulkEditAccountModal: true,
        PlatformTypeBadge: true,
        AccountCapacityCell: true,
        AccountStatusIndicator: true,
        AccountTodayStatsCell: true,
        AccountGroupsCell: true,
        AccountUsageCell: true,
        UpstreamBillingRateCell: true,
        AccountPriorityCell: true,
        HelpTooltip: true,
        Icon: true,
        Teleport: true,
        TotpStepUpDialog: true
      }
    }
  })
}

const baseRow = {
  id: 42,
  name: 'primary-account',
  platform: 'openai',
  type: 'oauth',
  status: 'active',
  schedulable: true,
  concurrency: 2,
  priority: 1,
  group_ids: [],
  extra: {},
  credentials: {},
  updated_at: '2026-12-26T01:00:00Z'
}

describe('AccountsView foreground sync', () => {
  let activeWrapper: ReturnType<typeof mountView> | null = null

  beforeEach(() => {
    localStorage.clear()
    listAccounts.mockReset().mockResolvedValue({
      items: [{ ...baseRow }],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    listWithEtag.mockReset().mockResolvedValue({
      notModified: true,
      etag: '"etag-1"',
      data: null
    })
    setSchedulable.mockReset()
    getBatchTodayStats.mockReset().mockResolvedValue({ stats: {} })
    getUpstreamBillingProbeSettings.mockReset().mockResolvedValue({ enabled: false })
    getAllProxies.mockReset().mockResolvedValue([])
    getAllGroups.mockReset().mockResolvedValue([])
  })

  afterEach(() => {
    activeWrapper?.unmount()
    activeWrapper = null
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('syncs account changes via ETag when returning to the tab even with auto-refresh disabled', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-26T01:05:00Z'))
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')

    listWithEtag.mockResolvedValueOnce({
      notModified: false,
      etag: '"etag-2"',
      data: {
        items: [{ ...baseRow, schedulable: false, updated_at: '2026-12-26T01:04:50Z' }],
        total: 1,
        page: 1,
        page_size: 20,
        pages: 1
      }
    })

    const wrapper = mountView()
    activeWrapper = wrapper
    await flushPromises()
    getBatchTodayStats.mockClear()

    expect(wrapper.get('[data-account-id="42"] button').attributes('title')).toBe('admin.accounts.schedulableEnabled')

    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()

    expect(listWithEtag).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-account-id="42"] button').attributes('title')).toBe('admin.accounts.schedulableDisabled')
    expect(getBatchTodayStats).toHaveBeenCalledTimes(1)

    // Subsequent foreground return with 304 Not Modified should skip today-stats refetch.
    getBatchTodayStats.mockClear()
    listWithEtag.mockResolvedValueOnce({
      notModified: true,
      etag: '"etag-2"',
      data: null
    })
    vi.advanceTimersByTime(3500)
    window.dispatchEvent(new Event('focus'))
    await flushPromises()

    expect(listWithEtag).toHaveBeenCalledTimes(2)
    expect(listWithEtag).toHaveBeenLastCalledWith(
      1,
      20,
      expect.objectContaining({ lite: '1' }),
      expect.objectContaining({ etag: '"etag-2"' })
    )
    expect(getBatchTodayStats).not.toHaveBeenCalled()
  })

  it('throttles back-to-back visibilitychange and focus events and handles persisted pageshow', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-26T01:10:00Z'))
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')

    const wrapper = mountView()
    activeWrapper = wrapper
    await flushPromises()

    document.dispatchEvent(new Event('visibilitychange'))
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)

    // Non-persisted pageshow should not trigger a sync.
    vi.advanceTimersByTime(3500)
    const nonPersisted = new Event('pageshow') as PageTransitionEvent
    Object.defineProperty(nonPersisted, 'persisted', { value: false })
    window.dispatchEvent(nonPersisted)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)

    // BFCache restore (persisted=true) should trigger a sync.
    const persisted = new Event('pageshow') as PageTransitionEvent
    Object.defineProperty(persisted, 'persisted', { value: true })
    window.dispatchEvent(persisted)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(2)
  })

  it('skips foreground sync while a modal is open and cleans up listeners on unmount', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-26T01:15:00Z'))
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')

    const wrapper = mountView()
    activeWrapper = wrapper
    await flushPromises()

    await wrapper.get('[data-test="open-create"]').trigger('click')
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(listWithEtag).not.toHaveBeenCalled()

    wrapper.unmount()
    activeWrapper = null
    vi.advanceTimersByTime(5000)
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(listWithEtag).not.toHaveBeenCalled()
  })

  it('invalidates cached auto-refresh ETag after a local schedulable toggle', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-26T01:20:00Z'))
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')

    setSchedulable.mockResolvedValue({ ...baseRow, schedulable: false })

    const wrapper = mountView()
    activeWrapper = wrapper
    await flushPromises()

    // Seed an ETag via foreground sync.
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)

    // Local toggle should clear the stale ETag.
    await wrapper.get('[data-account-id="42"] button').trigger('click')
    await flushPromises()
    expect(setSchedulable).toHaveBeenCalledWith(42, false)

    vi.advanceTimersByTime(3500)
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(listWithEtag).toHaveBeenLastCalledWith(
      1,
      20,
      expect.objectContaining({ lite: '1' }),
      expect.objectContaining({ etag: null })
    )
  })
})
