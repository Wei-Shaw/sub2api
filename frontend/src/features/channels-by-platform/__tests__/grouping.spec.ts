import { describe, expect, it } from 'vitest'

import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import {
  buildPlatformSections,
  collectModelNames,
  filterSections,
  hostOf,
} from '../grouping'

/** 造一条最小可用的渠道监控，只覆盖这一屏真正读到的字段 */
function monitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 1,
    name: '测试渠道',
    provider: 'openai',
    api_mode: 'chat_completions',
    endpoint: 'https://api.openai.com',
    api_key_masked: 'sk-****',
    primary_model: 'gpt-a',
    extra_models: [],
    group_name: '',
    sort_order: 1,
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 0,
    last_checked_at: '2026-11-23T00:00:00Z',
    created_by: 1,
    created_at: '2026-11-23T00:00:00Z',
    updated_at: '2026-11-23T00:00:00Z',
    primary_status: 'operational',
    primary_latency_ms: 800,
    availability_7d: 99,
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

describe('hostOf', () => {
  it('只保留主机名，丢掉路径和查询参数（防止把凭据贴到界面上）', () => {
    expect(hostOf('https://api.openai.com/v1/chat?key=sk-secret')).toBe('api.openai.com')
  })

  it('非法网址退回去掉协议和路径的那一段', () => {
    expect(hostOf('10.0.0.8:3000/v1')).toBe('10.0.0.8:3000')
  })

  it('空值返回空串', () => {
    expect(hostOf('')).toBe('')
    expect(hostOf(null)).toBe('')
  })
})

describe('collectModelNames', () => {
  it('主模型、额外模型、专属探针三处取并集，重复的只留一份', () => {
    const names = collectModelNames(monitor({
      primary_model: 'gpt-a',
      extra_models: ['gpt-b', 'gpt-a'],
      model_probes: [{ model: 'gpt-c', follow_channel: false }],
    }))
    expect(names).toEqual(['gpt-a', 'gpt-b', 'gpt-c'])
  })
})

describe('buildPlatformSections', () => {
  it('按 platform 分组；platform 缺失时用 provider 兜底', () => {
    const sections = buildPlatformSections([
      monitor({ id: 1, platform: 'deepseek', provider: 'deepseek', primary_model: 'ds-chat' }),
      monitor({ id: 2, platform: '', provider: 'openai', primary_model: 'gpt-a' }),
      monitor({ id: 3, platform: 'openai', provider: 'openai', primary_model: 'gpt-b' }),
    ])

    const byPlatform = Object.fromEntries(sections.map((s) => [s.platform, s.channels.length]))
    // OpenAI 在清单里排第一，所以 openai 分组必须排在 deepseek 前面
    expect(sections.map((s) => s.platform)).toEqual(['openai', 'deepseek'])
    expect(byPlatform.openai).toBe(2)
  })

  it('没有 model_health 时降级成 unknown，不抛错', () => {
    const [section] = buildPlatformSections([monitor({ model_health: undefined })])
    // 主模型有 primary_status / availability_7d 兜底，所以不是 unknown
    expect(section.channels[0].models[0].healthy).toBe('healthy')
    // 额外模型没有任何数据 → 灰虚线 unknown
    const withExtra = buildPlatformSections([monitor({ extra_models: ['gpt-x'] })])[0]
    const extraRow = withExtra.channels[0].models.find((row) => row.model === 'gpt-x')!
    expect(extraRow.healthy).toBe('unknown')
    expect(extraRow.successRate).toBeNull()
  })

  it('有 model_health 时按状态和成功率折成四档', () => {
    const [section] = buildPlatformSections([
      monitor({
        model_health: [
          { model: 'gpt-a', status: 'operational', latency_ms: 500, success_rate: 99.5, sample_count: 10, last_checked_at: null },
          { model: 'gpt-b', status: 'degraded', latency_ms: 900, success_rate: 88, sample_count: 10, last_checked_at: null },
          { model: 'gpt-c', status: 'failed', latency_ms: null, success_rate: 40, sample_count: 10, last_checked_at: null },
          { model: 'gpt-d', status: '', latency_ms: null, success_rate: null, sample_count: 0, last_checked_at: null },
        ],
        primary_model: 'gpt-a',
        extra_models: ['gpt-b', 'gpt-c', 'gpt-d'],
      }),
    ])
    const rows = Object.fromEntries(section.channels[0].models.map((row) => [row.model, row.healthy]))
    expect(rows).toEqual({
      'gpt-a': 'healthy',
      'gpt-b': 'warning',
      'gpt-c': 'critical',
      'gpt-d': 'unknown',
    })
    // 渠道整体档位取最差的那一个
    expect(section.channels[0].worst).toBe('critical')
  })

  it('专属探针与跟随渠道要分得出来', () => {
    const [section] = buildPlatformSections([
      monitor({
        extra_models: ['gpt-b'],
        model_probes: [
          { model: 'gpt-b', endpoint: 'https://relay.example.com/v1', follow_channel: false },
        ],
      }),
    ])
    const row = section.channels[0].models.find((item) => item.model === 'gpt-b')!
    expect(row.customProbe).toBe(true)
    expect(row.probeEndpoint).toBe('https://relay.example.com/v1')
    // 没配探针的主模型是「跟随渠道」
    expect(section.channels[0].models.find((item) => item.model === 'gpt-a')!.customProbe).toBe(false)
  })

  it('组内按 sort_order 排序', () => {
    const sections = buildPlatformSections([
      monitor({ id: 1, sort_order: 5, name: '在后' }),
      monitor({ id: 2, sort_order: 1, name: '在前' }),
    ])
    expect(sections[0].channels.map((card) => card.monitor.name)).toEqual(['在前', '在后'])
  })
})

describe('filterSections', () => {
  it('空串表示全部，指定平台时只留那一组', () => {
    const sections = buildPlatformSections([
      monitor({ id: 1, platform: 'openai' }),
      monitor({ id: 2, platform: 'deepseek' }),
    ])
    expect(filterSections(sections, '')).toHaveLength(2)
    expect(filterSections(sections, 'deepseek').map((s) => s.platform)).toEqual(['deepseek'])
  })
})
