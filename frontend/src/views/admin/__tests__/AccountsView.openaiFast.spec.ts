import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'

import AccountsView from '../AccountsView.vue'

const {
  listAccounts,
  listWithEtag,
  bulkUpdate,
  getBatchTodayStats,
  getUpstreamBillingProbeSettings,
  getAllProxies,
  getAllGroups,
  showError,
  showSuccess
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  listWithEtag: vi.fn(),
  bulkUpdate: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getUpstreamBillingProbeSettings: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list: listAccounts,
      listWithEtag,
      bulkUpdate,
      getBatchTodayStats,
      getBatchUsage: vi.fn().mockResolvedValue({ usage: {}, errors: {} }),
      getUpstreamBillingProbeSettings,
      getById: vi.fn(),
      delete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh: vi.fn(),
      setSchedulable: vi.fn(),
      refreshCredentials: vi.fn(),
      previewUpstreamGroup: vi.fn(),
      update: vi.fn()
    },
    proxies: { getAllWithCount: getAllProxies },
    groups: { getAll: getAllGroups }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showWarning: vi.fn(), showSuccess, showInfo: vi.fn() })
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
        <slot name="cell-select" :row="row" />
        <slot name="cell-openai_fast" :row="row" />
      </div>
    </div>
  `
})

const BulkActionsBarStub = defineComponent({
  props: { selectedIds: { type: Array, default: () => [] } },
  emits: ['toggle-openai-fast'],
  template: `
    <div>
      <button data-test="bulk-fast-on" @click="$emit('toggle-openai-fast', true)">fast-on</button>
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
        AccountBulkActionsBar: BulkActionsBarStub,
        AccountTableActions: { template: '<div><slot name="after" /></div>' },
        AccountTableFilters: true,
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

const openAIAccount = {
  id: 42,
  name: 'codex-main',
  platform: 'openai',
  type: 'oauth',
  status: 'active',
  schedulable: true,
  concurrency: 2,
  priority: 1,
  group_ids: [],
  extra: { openai_force_fast: false },
  credentials: {}
}

describe('AccountsView OpenAI Fast toggle hardening', () => {
  beforeEach(() => {
    localStorage.clear()
    listAccounts.mockReset().mockResolvedValue({
      items: [{ ...openAIAccount, extra: { openai_force_fast: false } }],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    listWithEtag.mockReset().mockResolvedValue({
      notModified: true,
      etag: '"etag-initial"',
      data: null
    })
    bulkUpdate.mockReset()
    getBatchTodayStats.mockReset().mockResolvedValue({ stats: {} })
    getUpstreamBillingProbeSettings.mockReset().mockResolvedValue({ enabled: false })
    getAllProxies.mockReset().mockResolvedValue([])
    getAllGroups.mockReset().mockResolvedValue([])
    showError.mockReset()
    showSuccess.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('updates toggle state and clears auto-refresh ETag only when bulkUpdate confirms success', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))

    bulkUpdate.mockResolvedValue({
      success: 1,
      failed: 0,
      success_ids: [42],
      failed_ids: [],
      results: [{ account_id: 42, success: true }]
    })

    const wrapper = mountView()
    await flushPromises()

    // Seed an auto-refresh ETag before toggling.
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)

    const toggle = wrapper.get('[data-testid="account-fast-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await toggle.trigger('click')
    await flushPromises()

    expect(bulkUpdate).toHaveBeenCalledWith([42], { extra: { openai_force_fast: true } })
    expect(toggle.attributes('aria-checked')).toBe('true')
    expect(showError).not.toHaveBeenCalled()

    // After the silent window + interval, the next poll must send etag: null rather than the stale pre-toggle ETag.
    listWithEtag.mockClear()
    await vi.advanceTimersByTimeAsync(22000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledWith(
      1,
      20,
      expect.objectContaining({ lite: '1' }),
      expect.objectContaining({ etag: null })
    )

    wrapper.unmount()
  })

  it('reloads and shows an error instead of flipping UI when bulkUpdate reports failure', async () => {
    bulkUpdate.mockResolvedValue({
      success: 0,
      failed: 1,
      success_ids: [],
      failed_ids: [42],
      results: [{ account_id: 42, success: false, error: 'failed' }]
    })

    const wrapper = mountView()
    await flushPromises()
    expect(listAccounts).toHaveBeenCalledTimes(1)

    const toggle = wrapper.get('[data-testid="account-fast-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await toggle.trigger('click')
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('admin.accounts.failedToToggleOpenAIFast')
    expect(toggle.attributes('aria-checked')).toBe('false')
    expect(listAccounts).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('clears auto-refresh ETag after bulk Fast toggle succeeds', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
    localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))

    bulkUpdate.mockResolvedValue({
      success: 1,
      failed: 0,
      success_ids: [42],
      failed_ids: [],
      results: [{ account_id: 42, success: true }]
    })

    const wrapper = mountView()
    await flushPromises()

    // Seed auto-refresh ETag.
    await vi.advanceTimersByTimeAsync(6000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledTimes(1)

    await wrapper.get('input[type="checkbox"]').trigger('change')
    await wrapper.get('[data-test="bulk-fast-on"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="account-fast-toggle"]').attributes('aria-checked')).toBe('true')
    expect(showSuccess).toHaveBeenCalledTimes(1)

    listWithEtag.mockClear()
    await vi.advanceTimersByTimeAsync(22000)
    await flushPromises()
    expect(listWithEtag).toHaveBeenCalledWith(
      1,
      20,
      expect.objectContaining({ lite: '1' }),
      expect.objectContaining({ etag: null })
    )

    wrapper.unmount()
  })
})
