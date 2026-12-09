import { defineComponent } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import MonitorFormDialog from '../MonitorFormDialog.vue'

// 主人要的是「加探测的界面与现在编辑的探测界面一致」——这句话得能被验证，
// 所以这里把新建态和编辑态的**字段清单**逐个抠出来对比：
// 少了哪个字段、或者顺序被谁挪了，这条用例直接红。

const { listTemplates, listChannels, getGroups } = vi.hoisted(() => ({
  listTemplates: vi.fn(),
  listChannels: vi.fn(),
  getGroups: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitor: {
      create: vi.fn(),
      update: vi.fn(),
      list: (...args: unknown[]) => listChannels(...args),
    },
    channelMonitorTemplate: { list: (...args: unknown[]) => listTemplates(...args) },
    groups: { getAll: (...args: unknown[]) => getGroups(...args) },
    accounts: { list: vi.fn().mockResolvedValue({ items: [] }), getById: vi.fn() },
  },
}))

vi.mock('@/api/keys', () => ({ keysAPI: { list: vi.fn() } }))
vi.mock('@/api/groups', () => ({ userGroupsAPI: { getUserGroupRates: vi.fn() } }))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    cachedPublicSettings: null,
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

// 标题也渲染出来：新建/编辑的标题不一样，正好用来说明「只差这几处」。
const BaseDialogStub = defineComponent({
  props: {
    show: { type: Boolean, default: false },
    title: { type: String, default: '' },
  },
  template: '<div v-if="show"><h3>{{ title }}</h3><slot /><slot name="footer" /></div>',
})

function makeMonitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 42,
    name: 'relay-a',
    provider: 'anthropic',
    api_mode: 'chat_completions',
    endpoint: 'https://relay.example.com',
    api_key_masked: 'sk-chan-****',
    primary_model: 'claude-sonnet-4-5',
    extra_models: ['claude-haiku-4-5'],
    group_name: '',
    sort_order: 1000,
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 0,
    last_checked_at: null,
    created_by: 1,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
    primary_status: '',
    primary_latency_ms: null,
    availability_7d: 0,
    extra_models_status: [],
    template_id: null,
    extra_headers: {},
    body_override_mode: 'off',
    body_override: null,
    check_mode: 'probe',
    account_id: null,
    group_id: null,
    ...overrides,
  }
}

function mountDialog(monitor: ChannelMonitor | null): VueWrapper {
  return mount(MonitorFormDialog, {
    props: { show: true, monitor },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        Toggle: true,
        Select: true,
        ModelTagInput: true,
        MonitorKeyPickerDialog: true,
        MonitorAdvancedRequestConfig: true,
      },
    },
  })
}

/** 表单里所有带 data-testid / data-test 的元素（按渲染顺序）。 */
function fieldInventory(wrapper: VueWrapper): string[] {
  return wrapper
    .findAll('[data-testid], [data-test]')
    .map((el) => el.attributes('data-testid') ?? el.attributes('data-test') ?? '')
}

let wrappers: VueWrapper[] = []
let createDialog: VueWrapper
let editDialog: VueWrapper

beforeEach(async () => {
  listTemplates.mockReset().mockResolvedValue({ items: [] })
  listChannels.mockReset().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 200, pages: 1 })
  getGroups.mockReset().mockResolvedValue([])
  createDialog = mountDialog(null)
  editDialog = mountDialog(makeMonitor())
  wrappers = [createDialog, editDialog]
  await flushPromises()
})

describe('MonitorFormDialog create / edit parity', () => {
  it('renders exactly the same fields, in the same order', () => {
    expect(fieldInventory(createDialog)).toEqual(fieldInventory(editDialog))
  })

  it('never hides a probe field just because the monitor is new', () => {
    const fields = fieldInventory(createDialog)
    // 探活要的四件套 + 绑定分组 + 分组下的每模型一行，新建态必须都在
    expect(fields).toContain('monitor-endpoint')
    expect(fields).toContain('monitor-primary-model')
    expect(fields).toContain('monitor-group-bind')
    expect(fields).toContain('group-model-probe-list')
    expect(fields).toContain('monitor-check-mode')
    expect(fields).toContain('monitor-check-mode-probe')
  })

  it('differs only in the title and the submit button label', () => {
    expect(createDialog.text()).toContain('admin.channelMonitor.createTitle')
    expect(createDialog.text()).toContain('common.create')
    expect(editDialog.text()).toContain('admin.channelMonitor.editTitle')
    expect(editDialog.text()).toContain('common.update')
  })
})
