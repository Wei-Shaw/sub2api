/**
 * 把「渠道监控列表 + 每模型健康」整理成这一屏要的结构：
 *   平台 → 渠道 → 模型
 *
 * 单独抽成一个纯函数（不碰网络、不碰 Vue）的原因：
 * 1. 它能上单测，接口没做好之前就能验证分组、排序、缺字段降级是否对；
 * 2. 页面组件里只剩渲染，出问题时一眼看得出是「数据整理错了」还是「摆错了」。
 */
import type { ChannelMonitor, ModelHealthItem, ModelProbe } from '@/api/admin/channelMonitor'
import { resolveHealthLevel, type ModelHealthLevel } from '@/components/admin/channel/health'
import { platformRank, resolveMonitorPlatform } from '@/components/admin/channel/platforms'

/** 一行模型 */
export interface ModelRow {
  model: string
  healthy: ModelHealthLevel
  /** 0-100；null = 没采到样本，界面显示「—」 */
  successRate: number | null
  latencyMs: number | null
  /** 最近一次探测时间；null = 没测过 */
  lastCheckedAt: string | null
  /** 有没有专属探针（自己打自己的上游），还是跟随渠道 */
  customProbe: boolean
  /** 专属探针的上游网址（打码后的 key 不放界面上，避免误传） */
  probeEndpoint: string
  /** 售价（$/1M tokens）。渠道监控本身不带价格，等后端给出前一律 null */
  sellPrice: { input: number | null; output: number | null } | null
  /** 官方价（$/1M tokens） */
  officialPrice: { input: number | null; output: number | null } | null
}

/** 一张渠道卡片 */
export interface ChannelCard {
  monitor: ChannelMonitor
  platform: string
  /** 上游主机名（只给域名，不带路径和 query，避免把 key 拼在地址里的情况漏出去） */
  upstreamHost: string
  /** 该渠道下所有模型 */
  models: ModelRow[]
  /** 卡片右上角那个「绿/黄/红分段」的构成 */
  segments: Record<ModelHealthLevel, number>
  /** 整个渠道的汇总档位（取最差的那一档） */
  worst: ModelHealthLevel
  /** 全部模型的平均成功率；没有任何样本时 null */
  averageRate: number | null
}

/** 一个平台分组 */
export interface PlatformSection {
  platform: string
  channels: ChannelCard[]
  /** 该平台下的模型总数（用于 chip 角标里「N 个模型」那部分） */
  modelCount: number
}

export interface BuildOptions {
  /**
   * 价格来源。价格现在不在渠道监控接口里，页面先传一个空实现，
   * 等后端把价格并进监控列表（或者模型广场那边给了映射）再换掉。
   */
  priceOf?: (model: string) => { sell: { input: number | null; output: number | null } | null; official: { input: number | null; output: number | null } | null }
}

/**
 * 从网址里只取主机名。
 * 为什么不直接显示完整 endpoint：上游地址里经常带 ?key=xxx 之类的查询参数，
 * 原样贴在卡片上就等于把凭据屏幕广播了。
 */
export function hostOf(endpoint: string | null | undefined): string {
  if (!endpoint) return ''
  try {
    return new URL(endpoint).host
  } catch {
    // 不是合法 URL（比如填的是 10.0.0.8:3000）：退回到去掉路径的那一段
    return endpoint.replace(/^https?:\/\//i, '').split('/')[0].split('?')[0]
  }
}

function toNumberOrNull(value: number | null | undefined): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null
}

/**
 * 拿一个渠道里出现的全部模型名。
 *
 * 三个来源取并集：主模型、额外模型、专属探针里配过的模型。
 * 为什么必须并上第三个：主人可以给某个「监控里还没列出来」的模型单独配探针，
 * 只按主/额外模型算的话，那条配置在界面上永远看不见。
 */
export function collectModelNames(monitor: ChannelMonitor): string[] {
  const names = new Set<string>()
  if (monitor.primary_model) names.add(monitor.primary_model)
  for (const model of monitor.extra_models ?? []) {
    if (model) names.add(model)
  }
  for (const probe of monitor.model_probes ?? []) {
    if (probe?.model) names.add(probe.model)
  }
  return [...names]
}

function probeMapOf(probes: ModelProbe[] | undefined): Map<string, ModelProbe> {
  const map = new Map<string, ModelProbe>()
  for (const probe of probes ?? []) {
    if (probe?.model) map.set(probe.model, probe)
  }
  return map
}

function healthMapOf(items: ModelHealthItem[] | undefined): Map<string, ModelHealthItem> {
  const map = new Map<string, ModelHealthItem>()
  for (const item of items ?? []) {
    if (item?.model) map.set(item.model, item)
  }
  return map
}

function buildModelRow(
  model: string,
  monitor: ChannelMonitor,
  probe: ModelProbe | undefined,
  health: ModelHealthItem | undefined,
  priceOf: NonNullable<BuildOptions['priceOf']>,
): ModelRow {
  const successRate = toNumberOrNull(health?.success_rate)
  // 老接口没有 model_health：主模型退回到渠道自带的 primary_status / availability_7d，
  // 这不是「猜」，是这两个字段本来就是同一回事（都是主模型的探测结果）。
  const fallbackStatus = model === monitor.primary_model ? monitor.primary_status : ''
  const fallbackRate = model === monitor.primary_model ? toNumberOrNull(monitor.availability_7d) : null

  const status = health ? health.status : fallbackStatus
  const rate = health ? successRate : fallbackRate

  return {
    model,
    healthy: resolveHealthLevel(status, rate),
    successRate: rate,
    latencyMs: toNumberOrNull(health?.latency_ms) ?? (model === monitor.primary_model ? toNumberOrNull(monitor.primary_latency_ms) : null),
    lastCheckedAt: health?.last_checked_at ?? monitor.last_checked_at ?? null,
    // 跟进版本的模型探针是可选字段；没有就是「跟随渠道」
    customProbe: probe ? probe.follow_channel !== true : false,
    probeEndpoint: probe?.endpoint ?? '',
    sellPrice: priceOf(model).sell,
    officialPrice: priceOf(model).official,
  }
}

function buildCard(monitor: ChannelMonitor, options: BuildOptions): ChannelCard {
  const priceOf = options.priceOf ?? (() => ({ sell: null, official: null }))
  const probes = probeMapOf(monitor.model_probes)
  const healths = healthMapOf(monitor.model_health)

  const models = collectModelNames(monitor).map((model) =>
    buildModelRow(model, monitor, probes.get(model), healths.get(model), priceOf),
  )

  const segments: Record<ModelHealthLevel, number> = { healthy: 0, warning: 0, critical: 0, unknown: 0 }
  for (const row of models) segments[row.healthy] += 1

  const rates = models.map((row) => row.successRate).filter((rate): rate is number => rate !== null)
  const averageRate = rates.length
    ? Math.round((rates.reduce((sum, rate) => sum + rate, 0) / rates.length) * 10) / 10
    : null

  // 渠道整体档位取「最差的那一个模型」：
  // 一个渠道里 9 个模型健康、1 个挂了，主人还是应该先看到这张卡片不对。
  const worst: ModelHealthLevel =
    segments.critical > 0 ? 'critical'
      : segments.warning > 0 ? 'warning'
        : segments.healthy > 0 ? 'healthy'
          : 'unknown'

  return {
    monitor,
    platform: resolveMonitorPlatform(monitor),
    upstreamHost: hostOf(monitor.endpoint),
    models,
    segments,
    worst,
    averageRate,
  }
}

/**
 * 主入口：渠道监控列表 → 平台分组。
 *
 * 排序规则：
 * - 平台按 PLATFORM_ORDER（OpenAI 打头，然后 Anthropic / Google / ...）；
 *   认不出的平台排最后并按名字排，保证刷新页面顺序不变；
 * - 组内渠道按 sort_order（后端就是这个字段控制）；相同再按 id，避免抖动。
 */
export function buildPlatformSections(monitors: ChannelMonitor[], options: BuildOptions = {}): PlatformSection[] {
  const byPlatform = new Map<string, ChannelCard[]>()

  for (const monitor of [...monitors].sort((a, b) => a.sort_order - b.sort_order || a.id - b.id)) {
    const card = buildCard(monitor, options)
    const list = byPlatform.get(card.platform) ?? []
    list.push(card)
    byPlatform.set(card.platform, list)
  }

  return [...byPlatform.entries()]
    .map(([platform, channels]) => ({
      platform,
      channels,
      modelCount: channels.reduce((sum, card) => sum + card.models.length, 0),
    }))
    .sort((a, b) => platformRank(a.platform) - platformRank(b.platform) || a.platform.localeCompare(b.platform))
}

/** 顶部 chip 上的计数：全部 + 每个平台各多少个渠道 */
export function countByPlatform(sections: PlatformSection[]): Record<string, number> {
  const counts: Record<string, number> = {}
  for (const section of sections) counts[section.platform] = section.channels.length
  return counts
}

/**
 * 按 chip 过滤。all 时原样返回 —— 用空串当「全部」而不是 null，
 * 是因为平台名本来就是字符串，多一个 null 分支反而容易在模板里写错。
 */
export function filterSections(sections: PlatformSection[], platform: string): PlatformSection[] {
  if (!platform) return sections
  return sections.filter((section) => section.platform === platform)
}
