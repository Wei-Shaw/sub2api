import type {
  ChannelMonitor,
  ModelHealthItem,
  ModelProbe,
  MonitorStatus,
  Provider,
} from '@/api/admin/channelMonitor'

/**
 * 渠道监控演示数据（`/admin/channels/monitor?demo=1`）。
 *
 * 为什么要有它：这次改的前端要对着「后端字段还没实现」的状态先跑起来看效果。
 * 没有后端、没有数据库时，只要 URL 带上 `?demo=1`，列表就读这份数据，
 * 不发任何网络请求 —— 生产环境不带这个参数，走的还是真实接口。
 *
 * 数据刻意做成三种状态都有（健康 / 异常 / 未采集），因为展开后的模型表格
 * 最容易出问题的就是「没数据」这一档：不能报错，要老老实实显示「未采集」。
 */

/** 一个模型在演示数据里的样子：健康数据 + 探针配置。 */
interface DemoModelSeed {
  model: string
  provider: Provider
  status: MonitorStatus | ''
  latency: number | null
  successRate: number | null
  samples: number
  /** 该模型是否配了专属探针（演示里大部分跟随渠道） */
  custom?: boolean
}

function healthOf(seed: DemoModelSeed, checkedAt: string): ModelHealthItem {
  return {
    model: seed.model,
    provider: seed.provider,
    status: seed.status,
    latency_ms: seed.latency,
    success_rate: seed.successRate,
    sample_count: seed.samples,
    last_checked_at: seed.samples > 0 ? checkedAt : null,
    probe_source: seed.custom ? 'custom' : 'channel',
  }
}

function probeOf(seed: DemoModelSeed, provider: Provider): ModelProbe | null {
  if (!seed.custom) return null
  // 专属探针才回一条；跟随渠道的模型不生成条目，和真实后端「只存专属的」约定一致。
  return {
    model: seed.model,
    provider,
    endpoint: 'https://gateway.example.com/v1',
    api_key_masked: 'sk-demo-****-9f2a',
    follow_channel: false,
  }
}

interface DemoMonitorSeed {
  id: number
  name: string
  provider: Provider
  endpoint: string
  checkMode: ChannelMonitor['check_mode']
  models: DemoModelSeed[]
}

// 12 个模型铺开：4 个健康、4 个降级、2 个失败、2 个从未采集。
const DEMO_MONITORS: DemoMonitorSeed[] = [
  {
    id: 9001,
    name: '演示 · Anthropic 官方线路',
    provider: 'anthropic',
    endpoint: 'https://api.anthropic.com',
    checkMode: 'probe',
    models: [
      { model: 'claude-sonnet-4-5', provider: 'anthropic', status: 'operational', latency: 812, successRate: 99.8, samples: 1440 },
      { model: 'claude-haiku-4-5', provider: 'anthropic', status: 'operational', latency: 431, successRate: 99.9, samples: 1440 },
      { model: 'claude-opus-4-1', provider: 'anthropic', status: 'operational', latency: 1502, successRate: 98.4, samples: 1210, custom: true },
      { model: 'claude-sonnet-4-0', provider: 'anthropic', status: 'operational', latency: 905, successRate: 99.1, samples: 1330 },
      { model: 'claude-3-7-sonnet', provider: 'anthropic', status: 'degraded', latency: 2380, successRate: 91.2, samples: 908 },
      { model: 'claude-3-5-haiku', provider: 'anthropic', status: 'degraded', latency: 1870, successRate: 88.5, samples: 640 },
      { model: 'claude-3-opus', provider: 'anthropic', status: 'failed', latency: null, successRate: 12.0, samples: 88 },
      { model: 'claude-3-5-sonnet', provider: 'anthropic', status: 'error', latency: null, successRate: 0, samples: 41 },
      { model: 'claude-3-haiku', provider: 'anthropic', status: '', latency: null, successRate: null, samples: 0 },
      { model: 'claude-3-sonnet', provider: 'anthropic', status: '', latency: null, successRate: null, samples: 0 },
    ],
  },
  {
    id: 9002,
    name: '演示 · 自建网关（多平台混跑）',
    provider: 'openai',
    endpoint: 'https://relay.example.com/v1',
    checkMode: 'probe',
    models: [
      { model: 'gpt-5', provider: 'openai', status: 'operational', latency: 640, successRate: 99.5, samples: 2100, custom: true },
      { model: 'gpt-5-mini', provider: 'openai', status: 'operational', latency: 288, successRate: 99.9, samples: 2100 },
      { model: 'deepseek-v3.2', provider: 'deepseek', status: 'degraded', latency: 1340, successRate: 93.7, samples: 1750, custom: true },
      { model: 'kimi-k2', provider: 'kimi', status: 'failed', latency: null, successRate: 5.6, samples: 120 },
    ],
  },
]

const DEMO_CHECKED_AT = '2026-11-23T11:05:00Z'

/** 演示用的两个渠道监控：带 model_health / model_probes，字段形状与真实接口一致。 */
export const demoChannelMonitors: ChannelMonitor[] = DEMO_MONITORS.map((seed) => {
  const health = seed.models.map((m) => healthOf(m, DEMO_CHECKED_AT))
  const probes = seed.models
    .map((m) => probeOf(m, m.provider))
    .filter((p): p is ModelProbe => p !== null)
  const primary = health[0]
  const extra = health.slice(1)
  return {
    id: seed.id,
    name: seed.name,
    provider: seed.provider,
    api_mode: 'chat_completions',
    endpoint: seed.endpoint,
    api_key_masked: 'sk-demo-****-1b7c',
    primary_model: primary.model,
    extra_models: extra.map((m) => m.model),
    group_name: '演示分组',
    sort_order: seed.id - 9000,
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 5,
    last_checked_at: DEMO_CHECKED_AT,
    created_by: 1,
    created_at: '2026-09-01T00:00:00Z',
    updated_at: DEMO_CHECKED_AT,
    primary_status: primary.status,
    primary_latency_ms: primary.latency_ms,
    availability_7d: 99.2,
    extra_models_status: extra.map((m) => ({ model: m.model, status: m.status, latency_ms: m.latency_ms })),
    template_id: null,
    extra_headers: {},
    body_override_mode: 'off',
    body_override: null,
    check_mode: seed.checkMode,
    account_id: null,
    group_id: null,
    latest_quota: null,
    model_probes: probes,
    model_health: health,
  }
})

/** 演示模式开关：URL 带 `?demo=1` 才开。生产环境没有这个参数，走的仍是真实接口。 */
export function isChannelMonitorDemo(): boolean {
  if (typeof window === 'undefined') return false
  try {
    return new URLSearchParams(window.location.search).get('demo') === '1'
  } catch {
    // 极端情况下 location 不可用（测试环境/沙箱），当作非演示，走真实接口更安全。
    return false
  }
}

/** 演示模式下的「列表接口」：按名字/平台做同样的过滤，分页沿用真实接口的形状。 */
export function demoListChannelMonitors(params: {
  page?: number
  page_size?: number
  provider?: Provider
  search?: string
}): { items: ChannelMonitor[]; total: number; page: number; page_size: number; pages: number } {
  const page = params.page ?? 1
  const pageSize = params.page_size ?? 20
  const keyword = (params.search ?? '').trim().toLowerCase()
  const filtered = demoChannelMonitors.filter((m) => {
    if (params.provider && m.provider !== params.provider) return false
    if (keyword && !m.name.toLowerCase().includes(keyword)) return false
    return true
  })
  const start = (page - 1) * pageSize
  return {
    items: filtered.slice(start, start + pageSize),
    total: filtered.length,
    page,
    page_size: pageSize,
    pages: Math.max(1, Math.ceil(filtered.length / pageSize)),
  }
}

export default demoChannelMonitors
