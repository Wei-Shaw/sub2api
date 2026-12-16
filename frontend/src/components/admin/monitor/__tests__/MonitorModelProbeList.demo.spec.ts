import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'
import { describe, expect, it, vi } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import MonitorModelProbeList from '../MonitorModelProbeList.vue'

// 演示模式（?demo=1）这条链路单独盯一下：没有后端时分组接口必然失败，
// 要是这里悄悄改回「先请求接口」，主人本地预览就只剩一个空列表 —— 新界面等于没做。

const { monitorList } = vi.hoisted(() => ({ monitorList: vi.fn() }))

vi.mock('@/api/admin', () => ({
  adminAPI: { channelMonitor: { list: (...args: unknown[]) => monitorList(...args) } },
}))

const { demoChannel } = vi.hoisted(() => ({
  demoChannel: {
    id: 9001,
    name: '演示 · Anthropic 官方线路',
    provider: 'anthropic',
    api_mode: 'chat_completions',
    endpoint: 'https://api.anthropic.com',
    api_key_masked: 'sk-demo-****',
    primary_model: 'claude-sonnet-4-5',
    extra_models: ['claude-haiku-4-5'],
    group_name: '演示分组',
    sort_order: 1,
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 5,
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
    // 演示数据里的渠道全都 group_id = null，所以演示模式下不按分组过滤
    group_id: null,
  } as ChannelMonitor,
}))

vi.mock('@/features/channel-monitor-demo/mock', () => ({
  isChannelMonitorDemo: () => true,
  demoListChannelMonitors: () => ({
    items: [demoChannel],
    total: 1,
    page: 1,
    page_size: 200,
    pages: 1,
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

describe('MonitorModelProbeList (demo mode)', () => {
  it('falls back to the mock data and never calls the real API', async () => {
    const wrapper = mount(MonitorModelProbeList, {
      props: {
        monitor: null,
        groupId: 9101,
        ownModels: ['gpt-5-mini'],
        ownChannelName: '本渠道',
        defaultProvider: 'openai',
      },
    })
    await flushPromises()
    await nextTick()
    await nextTick()

    expect(monitorList).not.toHaveBeenCalled()
    // mock 里的模型列出来了；表单里刚填的模型也在（新建态就靠它设探针）
    expect(wrapper.find('[data-test="group-model-claude-sonnet-4-5"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="group-model-gpt-5-mini"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="expand-gpt-5-mini"]').exists()).toBe(true)
    wrapper.unmount()
  })
})
