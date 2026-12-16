import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { AdminGroup } from '@/types'
import GroupsView from '@/views/admin/GroupsView.vue'

const {
  listGroups,
  updateGroup,
  listChannels,
  getModelAllowlistCandidates,
  getUsageSummary,
  getCapacitySummary,
  getLiveCapability,
  getMemberRoutingPreview,
  getAllIncludingInactive,
  showSuccess,
  showError
} = vi.hoisted(() => ({
  listGroups: vi.fn(),
  updateGroup: vi.fn(),
  listChannels: vi.fn(),
  getModelAllowlistCandidates: vi.fn(),
  getUsageSummary: vi.fn(),
  getCapacitySummary: vi.fn(),
  getLiveCapability: vi.fn(),
  getMemberRoutingPreview: vi.fn(),
  getAllIncludingInactive: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: listGroups,
      duplicate: vi.fn(),
      getModelAllowlistCandidates,
      getUsageSummary,
      getCapacitySummary,
      getLiveCapability,
      getAll: vi.fn(),
      getAllIncludingInactive,
      create: vi.fn(),
      update: updateGroup,
      delete: vi.fn(),
      updateSortOrder: vi.fn(),
      getMemberRoutingPreview
    },
    accounts: {
      list: vi.fn(),
      getById: vi.fn()
    },
    channels: {
      list: listChannels
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ isSimpleMode: false })
}))

vi.mock('@/stores/onboarding', () => ({
  useOnboardingStore: () => ({
    isCurrentStep: vi.fn(() => false),
    nextStep: vi.fn()
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

const baseGroup: AdminGroup = {
  id: 42,
  name: 'Primary',
  description: null,
  platform: 'openai',
  rate_multiplier: 1.5,
  rpm_limit: 0,
  is_exclusive: false,
  status: 'active',
  subscription_type: 'standard',
  daily_limit_usd: null,
  weekly_limit_usd: null,
  monthly_limit_usd: null,
  allow_image_generation: false,
  allow_batch_image_generation: false,
  image_rate_independent: false,
  image_rate_multiplier: 1,
  batch_image_discount_multiplier: 0.5,
  batch_image_hold_multiplier: 0.6,
  image_price_1k: null,
  image_price_2k: null,
  image_price_4k: null,
  video_rate_independent: false,
  video_rate_multiplier: 1,
  video_price_480p: null,
  video_price_720p: null,
  video_price_1080p: null,
  web_search_price_per_call: null,
  peak_rate_enabled: false,
  peak_start: '',
  peak_end: '',
  peak_rate_multiplier: 1,
  claude_code_only: false,
  fallback_group_id: null,
  fallback_group_id_on_invalid_request: null,
  allow_messages_dispatch: false,
  default_mapped_model: '',
  messages_dispatch_model_config: undefined,
  require_oauth_only: false,
  require_privacy_set: false,
  created_at: '2026-07-16T00:00:00Z',
  updated_at: '2026-07-16T00:00:00Z',
  model_routing: null,
  model_routing_enabled: false,
  mcp_xml_inject: true,
  supported_model_scopes: [],
  account_count: 1,
  active_account_count: 1,
  rate_limited_account_count: 0,
  model_allowlist: undefined,
  sort_order: 10
}

// 该分组已有的逐模型倍率：claude-haiku = 0（免费），gpt-4o = 1.5
const groupWithMultipliers: AdminGroup = {
  ...baseGroup,
  model_rate_multipliers: { 'gpt-4o': 1.5, 'claude-haiku': 0 }
}

const channelsContainingGroup = [
  {
    id: 7,
    name: 'openai-main',
    group_ids: [42],
    restrict_models: true,
    model_pricing: [
      { models: ['gpt-4o', 'gpt-4o-mini'] },
      { models: ['claude-haiku'] }
    ]
  },
  {
    id: 8,
    name: 'other-group-channel',
    group_ids: [99],
    restrict_models: true,
    model_pricing: [{ models: ['should-not-appear'] }]
  }
]

const AppLayoutStub = defineComponent({ template: '<main><slot /></main>' })

const TablePageLayoutStub = defineComponent({
  template: '<section><slot name="filters" /><slot name="table" /><slot name="pagination" /></section>'
})

const DataTableStub = defineComponent({
  props: {
    data: { type: Array, default: () => [] },
    columns: { type: Array, default: () => [] },
    loading: { type: Boolean, default: false }
  },
  template:
    '<div><div v-for="row in data" :key="row.id"><slot name="cell-actions" :row="row" /></div></div>'
})

const BaseDialogStub = defineComponent({
  props: {
    show: { type: Boolean, default: false }
  },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

function mountView() {
  return mount(GroupsView, {
    global: {
      stubs: {
        AppLayout: AppLayoutStub,
        TablePageLayout: TablePageLayoutStub,
        DataTable: DataTableStub,
        Pagination: true,
        BaseDialog: BaseDialogStub,
        ConfirmDialog: true,
        EmptyState: true,
        Select: true,
        PlatformIcon: true,
        Icon: true,
        GroupCapacityBadge: true,
        GroupRateMultipliersModal: true,
        GroupRPMOverridesModal: true,
        VueDraggable: true
      }
    }
  })
}

type ViewWrapper = ReturnType<typeof mountView>

async function openEditDialog(wrapper: ViewWrapper) {
  const editButton = wrapper.findAll('button').find((button) => button.text() === 'common.edit')
  expect(editButton, 'edit button should exist').toBeTruthy()
  await editButton!.trigger('click')
  await flushPromises()
}

function readRows(wrapper: ViewWrapper): { models: string[]; multipliers: string[]; count: number } {
  const models: string[] = []
  const multipliers: string[] = []
  for (let index = 0; ; index += 1) {
    const modelInput = wrapper.find(
      `[data-testid="edit-model-rate-multiplier-model-${index}"]`
    )
    if (!modelInput.exists()) break
    models.push((modelInput.element as HTMLInputElement).value)
    multipliers.push(
      (
        wrapper.get(`[data-testid="edit-model-rate-multiplier-value-${index}"]`)
          .element as HTMLInputElement
      ).value
    )
  }
  return { models, multipliers, count: models.length }
}

describe('GroupsView per-model rate multipliers', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.spyOn(console, 'error').mockImplementation(() => {})
    for (const fn of [
      listGroups,
      updateGroup,
      listChannels,
      getModelAllowlistCandidates,
      getUsageSummary,
      getCapacitySummary,
      getLiveCapability,
      getMemberRoutingPreview,
      getAllIncludingInactive,
      showSuccess,
      showError
    ]) {
      fn.mockReset()
    }
    getAllIncludingInactive.mockResolvedValue([])

    listGroups.mockResolvedValue({
      items: [groupWithMultipliers],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    updateGroup.mockResolvedValue(groupWithMultipliers)
    getModelAllowlistCandidates.mockResolvedValue([])
    getUsageSummary.mockResolvedValue([])
    getCapacitySummary.mockResolvedValue([])
    getLiveCapability.mockResolvedValue({ supported: false })
    listChannels.mockResolvedValue({ items: channelsContainingGroup, total: 2 })
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('renders the saved per-model multipliers when the edit dialog opens', async () => {
    const wrapper = mountView()
    await flushPromises()

    await openEditDialog(wrapper)

    const rows = readRows(wrapper)
    expect(rows.models).toEqual(['claude-haiku', 'gpt-4o'])
    expect(rows.multipliers).toEqual(['0', '1.5'])
    wrapper.unmount()
  })

  it('shows no row when the group has no per-model multipliers', async () => {
    listGroups.mockResolvedValue({
      items: [{ ...baseGroup, model_rate_multipliers: {} }],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    const wrapper = mountView()
    await flushPromises()

    await openEditDialog(wrapper)

    expect(readRows(wrapper).count).toBe(0)
    expect(wrapper.get('[data-testid="edit-model-rate-multipliers"]').text()).toContain(
      'admin.groups.modelRateMultipliers.empty'
    )
    wrapper.unmount()
  })

  it('detects models from the channels of the group and keeps filled multipliers', async () => {
    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    await wrapper.get('[data-testid="edit-detect-models"]').trigger('click')
    await flushPromises()

    expect(listChannels).toHaveBeenCalledWith(1, 100)
    const rows = readRows(wrapper)
    expect(rows.models).toEqual(['claude-haiku', 'gpt-4o', 'gpt-4o-mini'])
    // 已有行的倍率不被覆盖；新补的行倍率为空 = 用分组统一倍率
    expect(rows.multipliers).toEqual(['0', '1.5', ''])
    expect(rows.models).not.toContain('should-not-appear')

    const message = wrapper.get('[data-testid="edit-model-detection-message"]').text()
    expect(message).toContain('modelRateMultipliers.detectAdded')
    expect(message).toContain('modelRateMultipliers.detectHintRestricted')

    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()
    expect(updateGroup).toHaveBeenCalledWith(
      42,
      expect.objectContaining({ model_rate_multipliers: { 'claude-haiku': 0, 'gpt-4o': 1.5 } })
    )
    wrapper.unmount()
  })

  it('submits an empty object after the last row is removed', async () => {
    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    await wrapper.get('[data-testid="edit-remove-model-rate-multiplier-0"]').trigger('click')
    await wrapper.get('[data-testid="edit-remove-model-rate-multiplier-0"]').trigger('click')
    expect(readRows(wrapper).count).toBe(0)

    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()
    expect(updateGroup).toHaveBeenCalledWith(
      42,
      expect.objectContaining({ model_rate_multipliers: {} })
    )
    wrapper.unmount()
  })

  it('reports a clear empty state when the group is not bound to any channel', async () => {
    listChannels.mockResolvedValue({ items: [channelsContainingGroup[1]], total: 1 })
    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    await wrapper.get('[data-testid="edit-detect-models"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="edit-model-detection-message"]').text()).toBe(
      'admin.groups.modelRateMultipliers.detectNoChannels'
    )
    expect(readRows(wrapper).count).toBe(2)
    wrapper.unmount()
  })

  it('reports an empty state when the bound channels have no model pricing', async () => {
    listChannels.mockResolvedValue({
      items: [{ id: 9, name: 'no-pricing', group_ids: [42], restrict_models: false, model_pricing: [] }],
      total: 1
    })
    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    await wrapper.get('[data-testid="edit-detect-models"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="edit-model-detection-message"]').text()).toBe(
      'admin.groups.modelRateMultipliers.detectNoModels'
    )
    expect(readRows(wrapper).count).toBe(2)
    wrapper.unmount()
  })

  it('blocks saving a negative multiplier', async () => {
    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    await wrapper.get('[data-testid="edit-model-rate-multiplier-value-1"]').setValue('-1')
    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()

    expect(updateGroup).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith(
      expect.stringContaining('modelRateMultipliers.negativeError')
    )
    wrapper.unmount()
  })

  // 2026-11-13 主人要求：「全部分组」是底层默认分组 —— 别的分组都删了它也要在。
  // 界面这一层的责任是**不给删除入口**（后端还会再拒一次），否则管理员点了报错
  // 会以为平台坏了。用例同时验证普通分组照旧能删，防止把保护写宽。
  it('offers no delete action for the system default group, but keeps it for ordinary groups', async () => {
    listGroups.mockResolvedValue({
      items: [{ ...baseGroup, id: 7, name: '全部分组', is_system_default: true }],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    const wrapper = mountView()
    await flushPromises()

    const deleteButtons = wrapper
      .findAll('button')
      .filter((button) => button.text() === 'common.delete')
    expect(deleteButtons).toHaveLength(0)
    // 换成一把锁 + 悬停说明
    const lock = wrapper.find('[title="admin.groups.systemDefaultUndeletable"]')
    expect(lock.exists()).toBe(true)
    expect(lock.text()).toContain('admin.groups.systemDefaultBadge')
    wrapper.unmount()
  })

  // 「全部分组」的路由预览（2026-11-13）：只有系统默认分组才显示这个区块，
  // 查询结果按后端给的顺序渲染（低倍率优先的排序由后端负责，前端不许重排）。
  it('shows the routing preview only for the system default group and renders the backend order', async () => {
    listGroups.mockResolvedValue({
      items: [{ ...baseGroup, id: 7, name: '全部分组', is_system_default: true }],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    getMemberRoutingPreview.mockResolvedValue({
      group_id: 7,
      group_name: '全部分组',
      model: 'claude-fable-5-2',
      strategy: 'lowest_rate',
      member_count: 3,
      candidates: [],
      order: [
        { GroupID: 12, GroupName: 'Claude-便宜线', Platform: 'anthropic', RateMultiplier: 0.15, ModelRateOverride: true, SupportsModel: true },
        { GroupID: 13, GroupName: 'Claude-贵线', Platform: 'anthropic', RateMultiplier: 0.9, ModelRateOverride: false, SupportsModel: true }
      ]
    })

    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    const block = wrapper.find('[data-testid="edit-member-routing-preview"]')
    expect(block.exists()).toBe(true)

    await wrapper.get('[data-testid="member-routing-model"]').setValue('claude-fable-5-2')
    await wrapper.get('[data-testid="member-routing-preview-button"]').trigger('click')
    await flushPromises()

    expect(getMemberRoutingPreview).toHaveBeenCalledWith(7, 'claude-fable-5-2', 'lowest_rate')
    const rows = wrapper.findAll('[data-testid="member-routing-row"]')
    expect(rows).toHaveLength(2)
    // 顺序必须与后端一致：便宜的在前
    expect(rows[0].text()).toContain('Claude-便宜线')
    expect(rows[0].text()).toContain('0.15x')
    expect(rows[0].text()).toContain('admin.groups.memberRouting.perModel')
    expect(rows[1].text()).toContain('Claude-贵线')
    expect(rows[1].text()).toContain('admin.groups.memberRouting.unified')
    expect(wrapper.get('[data-testid="member-routing-summary"]').text()).toContain('memberRouting.summary')
    wrapper.unmount()
  })

  it('hides the routing preview for an ordinary group', async () => {
    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    expect(wrapper.find('[data-testid="edit-member-routing-preview"]').exists()).toBe(false)
    wrapper.unmount()
  })

  // 2026-11-14 主人反馈：「这里面没有包含所有的渠道，且不能让管理员随时调整倍率」。
  // 这条用例锁住新的成员一览：所有分组都列出来、不参与的标原因、参与的行能就地改倍率并保存。
  it('lists every group for the umbrella and saves only the changed participating rates', async () => {
    listGroups.mockResolvedValue({
      items: [{ ...baseGroup, id: 44, name: '全部分组', platform: 'composite', is_system_default: true }],
      total: 1,
      page: 1,
      page_size: 20,
      pages: 1
    })
    getAllIncludingInactive.mockResolvedValue([
      { ...baseGroup, id: 7, name: 'codex-官方0.5折', platform: 'openai', status: 'active', subscription_type: 'standard', is_exclusive: false, rate_multiplier: 0.05 },
      { ...baseGroup, id: 19, name: 'Claude-官方0.2折', platform: 'anthropic', status: 'active', subscription_type: 'standard', is_exclusive: false, rate_multiplier: 0.02 },
      { ...baseGroup, id: 40, name: '月卡-主力-$50', platform: 'composite', status: 'active', subscription_type: 'subscription', is_exclusive: false, rate_multiplier: 1 },
      { ...baseGroup, id: 43, name: '自用-codex+作图', platform: 'openai', status: 'active', subscription_type: 'standard', is_exclusive: true, rate_multiplier: 0.05 },
      { ...baseGroup, id: 44, name: '全部分组', platform: 'composite', status: 'inactive', subscription_type: 'standard', is_exclusive: false, is_system_default: true, rate_multiplier: 1 }
    ])
    updateGroup.mockResolvedValue(baseGroup)

    const wrapper = mountView()
    await flushPromises()
    await openEditDialog(wrapper)

    expect(wrapper.find('[data-testid="umbrella-members"]').exists()).toBe(true)
    const rows = wrapper.findAll('[data-testid="umbrella-member-row"]')
    // 只列参与的：5 个分组里只有 #7 和 #19 该出现
    expect(rows).toHaveLength(2)
    expect(rows[0].text()).toContain('codex-官方0.5折')
    expect(rows[1].text()).toContain('Claude-官方0.2折')
    // 订阅计费（月卡）与专属分组**不能出现在里面**（主人 2026-11-14 明确要求）
    const text = wrapper.get('[data-testid="umbrella-members"]').text()
    expect(text).not.toContain('月卡-主力')
    expect(text).not.toContain('自用-codex')
    expect(text).not.toContain('全部分组')
    expect(wrapper.get('[data-testid="umbrella-summary"]').text()).toContain('umbrella.summary')

    // 改一个参与行的倍率并保存：只提交这一个分组
    await wrapper.get('[data-testid="umbrella-rate-7"]').setValue('0.08')
    await wrapper.get('[data-testid="umbrella-save-rates"]').trigger('click')
    await flushPromises()
    expect(updateGroup).toHaveBeenCalledTimes(1)
    expect(updateGroup).toHaveBeenCalledWith(7, { rate_multiplier: 0.08 })
    expect(showSuccess).toHaveBeenCalledWith(expect.stringContaining('umbrella.saved'))
    wrapper.unmount()
  })

  it('keeps the delete action for a normal group', async () => {
    const wrapper = mountView()
    await flushPromises()

    const deleteButtons = wrapper
      .findAll('button')
      .filter((button) => button.text() === 'common.delete')
    expect(deleteButtons.length).toBeGreaterThan(0)
    expect(wrapper.find('[title="admin.groups.systemDefaultUndeletable"]').exists()).toBe(false)
    wrapper.unmount()
  })
})
