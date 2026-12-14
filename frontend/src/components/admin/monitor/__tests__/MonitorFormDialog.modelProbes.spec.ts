import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import MonitorFormDialog from '../MonitorFormDialog.vue'

// 端到端那一段接线：弹窗里点开一行、填完、点保存 —— 发出去的那个请求里到底有没有 model_probes。
// 光测子组件只能证明它「凑出了」payload，证不了父组件真的把它发出去。

const { monitorList, monitorUpdate, monitorCreate, listTemplates, getGroups } = vi.hoisted(() => ({
  monitorList: vi.fn(),
  monitorUpdate: vi.fn(),
  monitorCreate: vi.fn(),
  listTemplates: vi.fn(),
  getGroups: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitor: {
      list: (...args: unknown[]) => monitorList(...args),
      update: (...args: unknown[]) => monitorUpdate(...args),
      create: (...args: unknown[]) => monitorCreate(...args),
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

const BaseDialogStub = defineComponent({
  props: { show: { type: Boolean, default: false }, title: { type: String, default: '' } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>',
})

const GROUP_ID = 55

function makeMonitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 42,
    name: 'relay-a',
    provider: 'openai',
    api_mode: 'chat_completions',
    endpoint: 'https://relay.example.com/v1',
    api_key_masked: 'sk-chan-****',
    primary_model: 'gpt-5',
    extra_models: ['gpt-5-mini', 'kimi-k2'],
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
    group_id: GROUP_ID,
    model_probes: [
      {
        model: 'gpt-5',
        provider: 'openai',
        endpoint: 'https://relay.example.com/v1',
        api_key_masked: 'sk-dedicated-****',
        follow_channel: false,
      },
    ],
    ...overrides,
  }
}

async function settle() {
  await flushPromises()
  await new Promise((resolve) => setTimeout(resolve, 0))
  await flushPromises()
}

beforeEach(() => {
  monitorList.mockReset().mockResolvedValue({
    items: [makeMonitor(), makeMonitor({ id: 8, name: 'relay-b', primary_model: 'claude-sonnet-4-5', extra_models: [], model_probes: [] })],
    total: 2,
    page: 1,
    page_size: 200,
    pages: 1,
  })
  monitorUpdate.mockReset().mockResolvedValue(makeMonitor())
  monitorCreate.mockReset().mockResolvedValue(makeMonitor({ id: 99 }))
  listTemplates.mockReset().mockResolvedValue({ items: [] })
  getGroups.mockReset().mockResolvedValue([{ id: GROUP_ID, name: '分组 A' }])
})

describe('MonitorFormDialog per-model probes', () => {
  it('sends the expanded row as model_probes when the monitor is saved', async () => {
    const wrapper = mount(MonitorFormDialog, {
      props: { show: true, monitor: makeMonitor() },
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
    await settle()

    // 绑定的分组已经选好，下面应该已经列出这个分组的每个模型
    expect(wrapper.find('[data-test="group-model-kimi-k2"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="group-model-claude-sonnet-4-5"]').exists()).toBe(true)

    await wrapper.get('[data-test="expand-kimi-k2"]').trigger('click')
    await wrapper.get('[data-test="follow-channel-kimi-k2"]').setValue(false)
    await wrapper.get('[data-test="provider-kimi-k2"]').setValue('kimi')
    await wrapper.get('[data-test="endpoint-kimi-k2"]').setValue('https://api.moonshot.cn')
    await wrapper.get('[data-test="api-key-kimi-k2"]').setValue('sk-live-kimi')
    await settle()

    await wrapper.get('#channel-monitor-form').trigger('submit')
    await settle()

    expect(monitorUpdate).toHaveBeenCalledTimes(1)
    const [id, params] = monitorUpdate.mock.calls[0]
    expect(id).toBe(42)
    expect(params.model_probes).toEqual([
      {
        model: 'gpt-5',
        provider: 'openai',
        endpoint: 'https://relay.example.com/v1',
        api_key: '',
        follow_channel: false,
      },
      {
        model: 'kimi-k2',
        provider: 'kimi',
        endpoint: 'https://api.moonshot.cn',
        api_key: 'sk-live-kimi',
        follow_channel: false,
      },
    ])
    // 别的渠道的模型不该被塞进这个渠道的 model_probes 里
    expect(params.model_probes.some((item: { model: string }) => item.model === 'claude-sonnet-4-5')).toBe(false)
  })

  it('does not touch model_probes when the user changed nothing', async () => {
    const wrapper = mount(MonitorFormDialog, {
      props: { show: true, monitor: makeMonitor() },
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
    await settle()
    await wrapper.get('#channel-monitor-form').trigger('submit')
    await settle()

    expect(monitorUpdate).toHaveBeenCalledTimes(1)
    // 一个字段都没动 → 请求里连 model_probes 这个键都不该出现（整份覆盖，发了就可能清空）
    expect(Object.keys(monitorUpdate.mock.calls[0][1])).not.toContain('model_probes')
  })
})
