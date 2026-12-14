import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import MonitorModelProbePanel from '../MonitorModelProbePanel.vue'

// 这个用例盯的是主人 2026-11-23 看图后要的两条版面改动，都属于「改回去很容易」的那种：
// 1) 健康条只能有一条，在「渠道健康」那一行，表格里不能再逐行画；
// 2) 成功率要跟在「检测结果」后面，没有样本时写「未采集」而不是 0.0%。

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    // 用 key 当文案：断言不用依赖任何一手翻译，也不会因为改中文措辞就红。
    useI18n: () => ({ t: (key: string) => key }),
  }
})

function makeMonitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 7,
    name: 'relay-a',
    provider: 'anthropic',
    api_mode: 'chat_completions',
    endpoint: 'https://relay.example.com/v1',
    api_key_masked: 'sk-chan-****',
    primary_model: 'claude-sonnet-4-5',
    extra_models: ['claude-3-7-sonnet', 'claude-3-haiku'],
    group_name: '',
    sort_order: 0,
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 0,
    last_checked_at: null,
    created_by: 1,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: '2026-09-01T00:00:00Z',
    primary_status: 'operational',
    primary_latency_ms: 812,
    availability_7d: 99.2,
    extra_models_status: [],
    template_id: null,
    extra_headers: {},
    body_override_mode: 'off',
    body_override: null,
    check_mode: 'probe',
    account_id: null,
    group_id: null,
    model_health: [
      {
        model: 'claude-sonnet-4-5',
        provider: 'anthropic',
        status: 'operational',
        latency_ms: 812,
        success_rate: 99.8,
        sample_count: 1440,
        last_checked_at: '2026-11-23T11:05:00Z',
        probe_source: 'channel',
      },
      {
        model: 'claude-3-7-sonnet',
        provider: 'anthropic',
        status: 'degraded',
        latency_ms: 2380,
        success_rate: 91.2,
        sample_count: 900,
        last_checked_at: '2026-11-23T11:05:00Z',
        probe_source: 'custom',
      },
      {
        // 后端对「从没探过」的模型回的是 0% + 0 样本（不是 null）：
        // 表格里必须显示「未采集」，绝不能印出 0.0% —— 那会被读成「这个模型全挂了」
        model: 'claude-3-haiku',
        provider: 'anthropic',
        status: '',
        latency_ms: null,
        success_rate: 0,
        sample_count: 0,
        last_checked_at: null,
        probe_source: 'channel',
      },
      {
        // 另一种形状：老接口压根没有成功率这一列（null）
        model: 'claude-3-sonnet',
        provider: 'anthropic',
        status: '',
        latency_ms: null,
        success_rate: null,
        sample_count: 0,
        last_checked_at: null,
        probe_source: 'channel',
      },
    ],
    ...overrides,
  }
}

const mountPanel = (monitor: ChannelMonitor = makeMonitor()) =>
  mount(MonitorModelProbePanel, { props: { monitor } })

describe('MonitorModelProbePanel', () => {
  it('draws exactly one health bar, on the channel health row in the header', () => {
    const wrapper = mountPanel()
    // 头部这一行：渠道健康 + 一条条 + 加权成功率
    const header = wrapper.get('[data-test="channel-health"]')
    expect(header.text()).toContain('channelMonitorV2.modelProbe.channelHealth')
    // (99.8×1440 + 91.2×900) ÷ 2340 = 96.5%
    expect(header.text()).toContain('96.5%')
    // 表格里不再有第二个健康条 —— 这条一断开，「条挪到渠道健康行」就等于没做
    expect(wrapper.findAll('.model-health-bar')).toHaveLength(1)
  })

  it('shows the four-state result first and the success rate right after it', () => {
    const wrapper = mountPanel()
    const headers = wrapper.findAll('thead th').map((th) => th.text())
    expect(headers).toEqual([
      'channelMonitorV2.modelProbe.colModel',
      'channelMonitorV2.modelProbe.colStatus',
      'channelMonitorV2.modelProbe.colSuccessRate',
      'channelMonitorV2.modelProbe.colLatency',
      'channelMonitorV2.modelProbe.colSource',
      // 2026-12-10 新增：每个模型的「广场健康度」开关（列在探针来源和操作之间）
      'channelMonitorV2.modelProbe.colPlazaHealth',
      'channelMonitorV2.modelProbe.colActions',
    ])
  })

  it('prints a percentage when there is data and 「未采集」 when there is none', () => {
    const wrapper = mountPanel()
    expect(wrapper.get('[data-test="success-rate-claude-sonnet-4-5"]').text()).toBe('99.8%')
    // 没样本时必须写「未采集」：写 0.0% 会被读成「这个模型全挂了」。
    // 两种「没样本」的形状都要覆盖：后端回的 0% + 0 样本，以及老接口的 null。
    expect(wrapper.get('[data-test="success-rate-claude-3-haiku"]').text()).toBe(
      'channelMonitorV2.modelProbe.notCollected',
    )
    expect(wrapper.get('[data-test="success-rate-claude-3-sonnet"]').text()).toBe(
      'channelMonitorV2.modelProbe.notCollected',
    )
  })

  it('falls back to 「未采集」 on the channel row when nothing was sampled at all', () => {
    const empty = makeMonitor({
      model_health: makeMonitor().model_health!.map((h) => ({
        ...h,
        status: '' as const,
        latency_ms: null,
        success_rate: null,
        sample_count: 0,
      })),
    })
    const wrapper = mountPanel(empty)
    const header = wrapper.get('[data-test="channel-health"]')
    // 灰虚线 + 一句「未采集」，而不是 0%（0% 会被当成渠道全挂）
    expect(header.get('.model-health-bar').attributes('data-healthy')).toBe('unknown')
    expect(header.get('[data-test="channel-health-unknown"]').text()).toBe(
      'channelMonitorV2.modelProbe.notCollected',
    )
  })

  it('still renders legacy monitors that only have primary/extra models', () => {
    // 后端 model_health 字段还没上线时走这条老路：行数要对，条要是灰的
    const legacy = makeMonitor({ model_health: undefined, extra_models_status: [] })
    const wrapper = mountPanel(legacy)
    expect(wrapper.findAll('tbody tr')).toHaveLength(3)
    expect(wrapper.get('.model-health-bar').attributes('data-healthy')).toBe('unknown')
  })
})

/**
 * 广场健康度开关（2026-12-10 主人：「每个模型加一个开关，打开之后就会在模型广场对应的卡片里
 * 显示健康度」）。
 *
 * 组件只负责「这一个模型现在开没开」和「点了以后把哪个模型、开还是关告诉父组件」；
 * 真正发请求、写库在 ChannelMonitorView 里。这里钉住这两件事就够。
 */
describe('MonitorModelProbePanel —— 广场健康度开关', () => {
  it('按 plaza_health_models 回显：在清单里的开着，不在的关着', () => {
    const wrapper = mountPanel(makeMonitor({ plaza_health_models: ['claude-sonnet-4-5'] }))
    // Toggle 的根是个 button（role=switch），aria-checked 就是「开没开」。
    const on = wrapper.get('[data-test="plaza-health-claude-sonnet-4-5"] [role="switch"]')
    const off = wrapper.get('[data-test="plaza-health-claude-3-haiku"] [role="switch"]')
    expect(on.attributes('aria-checked')).toBe('true')
    expect(off.attributes('aria-checked')).toBe('false')
  })

  it('点一下把「哪个模型 + 开还是关」抛给父组件', async () => {
    const wrapper = mountPanel(makeMonitor({ plaza_health_models: [] }))
    await wrapper.get('[data-test="plaza-health-claude-3-haiku"] [role="switch"]').trigger('click')
    expect(wrapper.emitted('toggle-plaza-health')?.at(-1)?.[0]).toEqual({
      model: 'claude-3-haiku',
      enabled: true,
    })

    // 已经开着的再点一下 → 抛「关」
    const onWrapper = mountPanel(makeMonitor({ plaza_health_models: ['claude-sonnet-4-5'] }))
    await onWrapper.get('[data-test="plaza-health-claude-sonnet-4-5"] [role="switch"]').trigger('click')
    expect(onWrapper.emitted('toggle-plaza-health')?.at(-1)?.[0]).toEqual({
      model: 'claude-sonnet-4-5',
      enabled: false,
    })
  })

  it('后端老响应没有这个字段时不炸（按全部关着处理）', () => {
    const wrapper = mountPanel()
    const cells = wrapper.findAll('[data-test^="plaza-health-"]')
    expect(cells.length).toBeGreaterThan(0)
  })
})