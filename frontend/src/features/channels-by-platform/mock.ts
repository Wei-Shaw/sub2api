/**
 * 「渠道管理 · 按平台看」这一屏的演示数据。
 *
 * 为什么要有它：后端还在做 platform 列和 model-health 接口，没有后端的时候
 * 也得让主人能点开看效果。真实数据走 adminAPI.channelMonitor，演示数据只在
 * URL 带 ?demo=1 时才用，生产默认永远走真接口。
 *
 * 数据刻意造得「不漂亮」：有绿的、有黄的、有红的、还有几条根本没采到数据的灰。
 * 只给一路绿会让人误以为界面没做判断。
 */
import type { ChannelMonitor, ModelHealthItem, ModelProbe } from '@/api/admin/channelMonitor'

/** 演示用的一条模型 + 健康数据 */
interface DemoModelSeed {
  model: string
  /** 直接用健康档位写，比造假时间戳好读 */
  healthy: 'healthy' | 'warning' | 'critical' | 'unknown'
  success_rate: number | null
  latency_ms: number | null
  sample_count: number
  /** 售价（$/1M tokens），纯展示用 */
  sell: { input: number; output: number } | null
  official: { input: number; output: number } | null
  /** 有专属探针的模型，展开表格里会显示「专属」 */
  customProbe?: { provider: string; endpoint: string }
}

interface DemoChannelSeed {
  id: number
  name: string
  /** 后端 platform 列（openai / anthropic / gemini / deepseek / grok / kimi / ...） */
  platform: string
  provider: string
  endpoint: string
  last_checked_at: string
  enabled: boolean
  models: DemoModelSeed[]
}

const HOUR_AGO = new Date(Date.now() - 6 * 60 * 1000).toISOString()

const DEMO_CHANNELS: DemoChannelSeed[] = [
  {
    id: 9101,
    name: 'OpenAI 官方直连（Codex 专用）',
    platform: 'openai',
    provider: 'openai',
    endpoint: 'https://api.openai.com',
    last_checked_at: HOUR_AGO,
    enabled: true,
    models: [
      {
        model: 'gpt-6.2-astra',
        healthy: 'healthy',
        success_rate: 99.4,
        latency_ms: 820,
        sample_count: 1440,
        sell: { input: 0.96, output: 4.8 },
        official: { input: 1.2, output: 6 },
      },
      {
        model: 'gpt-6.2-sol',
        healthy: 'healthy',
        success_rate: 98.1,
        latency_ms: 1240,
        sample_count: 1440,
        sell: { input: 0.24, output: 1.2 },
        official: { input: 0.3, output: 1.5 },
      },
      {
        model: 'gpt-6.1-sol',
        healthy: 'warning',
        success_rate: 88.2,
        latency_ms: 2180,
        sample_count: 1432,
        sell: { input: 0.18, output: 0.9 },
        official: { input: 0.25, output: 1.25 },
      },
      {
        model: 'gpt-6-luna',
        // 还没开始探测 —— 灰虚线，跟「坏了」是两回事
        healthy: 'unknown',
        success_rate: null,
        latency_ms: null,
        sample_count: 0,
        sell: { input: 0.06, output: 0.3 },
        official: { input: 0.08, output: 0.4 },
      },
    ],
  },
  {
    id: 9102,
    name: 'OpenAI 备用池（第三方中转）',
    platform: 'openai',
    provider: 'openai',
    endpoint: 'https://relay.example-openai.cn',
    last_checked_at: new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString(),
    enabled: true,
    models: [
      {
        model: 'gpt-6.2-astra',
        healthy: 'critical',
        success_rate: 61.5,
        latency_ms: 5400,
        sample_count: 720,
        sell: null,
        official: { input: 1.2, output: 6 },
        customProbe: { provider: 'openai', endpoint: 'https://relay.example-openai.cn' },
      },
      {
        model: 'gpt-6.1-terra',
        healthy: 'warning',
        success_rate: 91.0,
        latency_ms: 3100,
        sample_count: 720,
        sell: null,
        official: { input: 0.5, output: 2.5 },
      },
    ],
  },
  {
    id: 9103,
    name: 'Anthropic 官方（Claude）',
    platform: 'anthropic',
    provider: 'anthropic',
    endpoint: 'https://api.anthropic.com',
    last_checked_at: HOUR_AGO,
    enabled: true,
    models: [
      {
        model: 'claude-opus-4.6',
        healthy: 'healthy',
        success_rate: 99.8,
        latency_ms: 960,
        sample_count: 2880,
        sell: { input: 3.6, output: 18 },
        official: { input: 4.5, output: 22.5 },
      },
      {
        model: 'claude-sonnet-4.6',
        healthy: 'healthy',
        success_rate: 97.6,
        latency_ms: 720,
        sample_count: 2880,
        sell: { input: 0.72, output: 3.6 },
        official: { input: 0.9, output: 4.5 },
      },
      {
        model: 'claude-haiku-4.5',
        healthy: 'warning',
        success_rate: 84.3,
        latency_ms: 1500,
        sample_count: 1440,
        sell: { input: 0.24, output: 1.2 },
        official: { input: 0.3, output: 1.5 },
      },
    ],
  },
  {
    id: 9104,
    name: 'Google Gemini（Vertex）',
    platform: 'gemini',
    provider: 'gemini',
    endpoint: 'https://generativelanguage.googleapis.com',
    last_checked_at: HOUR_AGO,
    enabled: true,
    models: [
      {
        model: 'gemini-3.0-pro',
        healthy: 'healthy',
        success_rate: 96.9,
        latency_ms: 1100,
        sample_count: 960,
        sell: { input: 0.6, output: 2.4 },
        official: { input: 0.75, output: 3 },
      },
      {
        model: 'gemini-3.0-flash',
        healthy: 'critical',
        success_rate: 72.4,
        latency_ms: 2600,
        sample_count: 960,
        sell: { input: 0.08, output: 0.32 },
        official: { input: 0.1, output: 0.4 },
      },
    ],
  },
  {
    id: 9105,
    name: 'DeepSeek 官方',
    platform: 'deepseek',
    provider: 'deepseek',
    endpoint: 'https://api.deepseek.com',
    last_checked_at: HOUR_AGO,
    enabled: true,
    models: [
      {
        model: 'deepseek-chat',
        healthy: 'healthy',
        success_rate: 99.1,
        latency_ms: 640,
        sample_count: 1440,
        sell: { input: 0.14, output: 0.56 },
        official: { input: 0.27, output: 1.1 },
      },
      {
        model: 'deepseek-reasoner',
        healthy: 'unknown',
        success_rate: null,
        latency_ms: null,
        sample_count: 0,
        sell: { input: 0.55, output: 2.19 },
        official: { input: 0.55, output: 2.19 },
      },
    ],
  },
  {
    id: 9106,
    name: 'xAI Grok',
    platform: 'grok',
    provider: 'grok',
    endpoint: 'https://api.x.ai',
    last_checked_at: new Date(Date.now() - 40 * 60 * 1000).toISOString(),
    enabled: false,
    models: [
      {
        model: 'grok-4.5',
        healthy: 'warning',
        success_rate: 89.5,
        latency_ms: 1900,
        sample_count: 480,
        sell: { input: 1.5, output: 6 },
        official: { input: 2, output: 8 },
      },
    ],
  },
  {
    id: 9107,
    name: 'Kimi（Moonshot）',
    platform: 'kimi',
    provider: 'kimi',
    endpoint: 'https://api.moonshot.cn',
    last_checked_at: HOUR_AGO,
    enabled: true,
    models: [
      {
        model: 'kimi-k3',
        healthy: 'healthy',
        success_rate: 98.7,
        latency_ms: 700,
        sample_count: 720,
        sell: { input: 0.28, output: 1.12 },
        official: { input: 0.4, output: 1.6 },
      },
    ],
  },
]

/** 演示数据里每个模型的价格；展开表格要用，单独存一份免得重复抠 */
export interface DemoModelPrice {
  sell: { input: number; output: number } | null
  official: { input: number; output: number } | null
}

const PRICE_INDEX = new Map<string, DemoModelPrice>()
for (const channel of DEMO_CHANNELS) {
  for (const model of channel.models) {
    // 同一个模型出现在多个渠道时，以先出现的为准（跟实际计费一样：排在前面的更便宜）
    if (!PRICE_INDEX.has(model.model)) {
      PRICE_INDEX.set(model.model, { sell: model.sell, official: model.official })
    }
  }
}

export function demoPriceOf(model: string): DemoModelPrice {
  return PRICE_INDEX.get(model) ?? { sell: null, official: null }
}

/**
 * 造一份「后端已经实现 platform / model_probes / model_health 之后」的返回。
 * 字段名严格按约定来，这样页面代码跟真接口完全一致，切过去不用改一行。
 */
export function createDemoMonitors(): ChannelMonitor[] {
  return DEMO_CHANNELS.map((channel) => {
    const probes: ModelProbe[] = channel.models
      .filter((model) => model.customProbe)
      .map((model) => ({
        model: model.model,
        provider: model.customProbe!.provider as ChannelMonitor['provider'],
        endpoint: model.customProbe!.endpoint,
        api_key_masked: 'sk-****demo',
        follow_channel: false,
      }))

    const health: ModelHealthItem[] = channel.models.map((model) => ({
      model: model.model,
      status: toMonitorStatus(model.healthy),
      latency_ms: model.latency_ms,
      success_rate: model.success_rate,
      sample_count: model.sample_count,
      last_checked_at: model.sample_count > 0 ? channel.last_checked_at : null,
      probe_source: model.customProbe ? 'custom' : 'channel',
    }))

    const [primary, ...rest] = channel.models

    return {
      id: channel.id,
      name: channel.name,
      provider: channel.provider as ChannelMonitor['provider'],
      platform: channel.platform,
      api_mode: 'chat_completions',
      endpoint: channel.endpoint,
      api_key_masked: 'sk-****demo',
      primary_model: primary?.model ?? '',
      extra_models: rest.map((model) => model.model),
      group_name: '',
      sort_order: channel.id,
      enabled: channel.enabled,
      interval_seconds: 60,
      jitter_seconds: 0,
      last_checked_at: channel.last_checked_at,
      created_by: 170,
      created_at: channel.last_checked_at,
      updated_at: channel.last_checked_at,
      primary_status: primary ? toMonitorStatus(primary.healthy) : '',
      primary_latency_ms: primary?.latency_ms ?? null,
      availability_7d: primary?.success_rate ?? 0,
      extra_models_status: rest.map((model) => ({
        model: model.model,
        status: toMonitorStatus(model.healthy),
        latency_ms: model.latency_ms,
      })),
      template_id: null,
      extra_headers: {},
      body_override_mode: 'off',
      body_override: null,
      check_mode: 'probe',
      account_id: null,
      group_id: null,
      model_probes: probes,
      model_health: health,
    } satisfies ChannelMonitor
  })
}

/**
 * 演示用的「档位 → 后端状态」换算。
 * 真接口里后端只会回 operational/degraded/failed/error 四态，
 * 页面再根据成功率把它折成颜色（见 components/admin/channel/health.ts）。
 */
function toMonitorStatus(level: string): ChannelMonitor['primary_status'] {
  switch (level) {
    case 'healthy': return 'operational'
    case 'warning': return 'degraded'
    case 'critical': return 'failed'
    default: return ''
  }
}
