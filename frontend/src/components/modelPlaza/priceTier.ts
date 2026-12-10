/**
 * 广场接口的价格 → 价格卡（ModelPriceCard）的入参。
 *
 * 这个文件只负责一件事：**换算口径**。而且必须和 PlazaModelPricingTable 一模一样 ——
 * 同一个模型在「表格形态」和「卡片形态」显示两个价钱，客户第一个反应就是我们算错了。
 *
 * 表格的口径（PlazaModelPricingTable.vue，线上在跑的那套）：
 *   实付价 = 单价(per token) × 本条生效倍率 × 1_000_000   // formatScaled(value * rate, PER_MILLION, 2)
 *   官方价 = 单价(per token)                  × 1_000_000   // formatScaled(value, PER_MILLION, 2)
 *
 * 所以这里也只做同一件事：×1_000_000，实付再乘倍率。**没有第二套换算**。
 * 唯一的差别在「显示成什么字符串」：卡片沿用自己既有的 usd()（最多 4 位小数、末尾 0 去掉），
 * 于是表格写 $3.00 的地方卡片写 $3 —— 数值同一个，卡片样式 2026-11-23 已定稿，
 * 改它会把 ModelPriceCard 的既有单测（$0.96 / $3 / $6）打红。
 */

import { formatScaled, resolveIntervalPrices } from '@/utils/pricing'
import type { UserPricingInterval } from '@/api/channels'
import type { PlazaModel, PlazaTimePricingPeriod } from '@/api/modelPlaza'
import { BILLING_MODE_IMAGE, BILLING_MODE_TOKEN } from '@/constants/channel'
import type { PriceTier } from './types'

/** 1M 这个换算系数两处必须一致；表格里是私有常量，这里单独留一份并靠单测钉住。 */
export const PER_MILLION = 1_000_000

/** 表格里价格保底的小数位（照 PlazaModelPricingTable 的 MIN_DECIMALS）。 */
const MIN_DECIMALS = 2

/** 价格源：广场的 pricing / official_pricing 两种结构都满足这个形状。 */
export interface TokenPriceSource {
  input_price: number | null
  output_price: number | null
  cache_write_price: number | null
  /** 1h 缓存写入（卡片第三格「缓存创建 12h」就是它）。 */
  cache_write_1h_price?: number | null
  cache_read_price: number | null
  intervals?: UserPricingInterval[] | null
}

function emptyTier(): PriceTier {
  return { input: null, cacheWrite: null, cacheWrite12h: null, cacheRead: null, output: null }
}

/** 档位按 min_tokens 升序；后端已升序，这里兜底，和表格的 sortByContext 同款。 */
export function sortIntervals(
  intervals: UserPricingInterval[] | null | undefined
): UserPricingInterval[] {
  return [...(intervals ?? [])].sort((a, b) => a.min_tokens - b.min_tokens)
}

/**
 * per token → per 1M tokens（再乘倍率）。
 * null 保持 null：卡片显示「—」，绝不显示 $0（0 元会被读成免费）。
 */
function perMillion(value: number | null | undefined, rate: number): number | null {
  if (value == null) return null
  return value * rate * PER_MILLION
}

/**
 * 取价格档位：有阶梯就用首档（卡片只摆首档单价，档位说明交给卡片上的小胶囊），
 * 没有阶梯就用基础价。
 */
function pickTier(
  source: TokenPriceSource,
  fillFromBase: boolean
): { input_price: number | null | undefined; output_price: number | null | undefined; cache_write_price: number | null | undefined; cache_write_1h_price?: number | null; cache_read_price: number | null | undefined } {
  const first = sortIntervals(source.intervals)[0]
  if (!first) return source
  // 档位里可以只写倍率、不写绝对价，这时按表格口径用基础价补齐（同一个 resolveIntervalPrices）。
  return fillFromBase ? resolveIntervalPrices(first, source) : first
}

function buildTier(
  source: TokenPriceSource | null | undefined,
  rate: number,
  fillFromBase: boolean
): PriceTier {
  if (!source) return emptyTier()
  const tier = pickTier(source, fillFromBase)
  return {
    input: perMillion(tier.input_price, rate),
    cacheWrite: perMillion(tier.cache_write_price, rate),
    // 「缓存创建 12h」= 后端的 1h 缓存写入；字段缺失就是没这个价，显示「—」，不拿 5m 的价顶。
    cacheWrite12h: perMillion(tier.cache_write_1h_price, rate),
    cacheRead: perMillion(tier.cache_read_price, rate),
    output: perMillion(tier.output_price, rate)
  }
}

/** 本站售价：per 1M tokens，并且乘上这条模型的生效倍率（和表格实付列同口径）。 */
export function toPriceTier(source: TokenPriceSource | null | undefined, rate = 1): PriceTier {
  return buildTier(source, rate, true)
}

/** 官方参考价：同样换算到 per 1M tokens，但不乘倍率、阶梯也不做档内补价（照表格官方列）。 */
export function toOfficialPriceTier(source: TokenPriceSource | null | undefined): PriceTier {
  return buildTier(source, 1, false)
}

/**
 * 一张卡「分档输出」那一块的一行：阈值 + 这一档的实付单价（per 1M tokens）。
 *
 * 为什么阈值用后端给的 tier_label / 区间拼，而不是自己算百分比：价格表那边也是这么拼的
 * （tierLabel 同款），两个页面说同一句话，不给客户两套说法。
 */
export interface PlazaTierRow {
  /** 左列：`≤272K` / `>272K` / 后端自带的档位名 */
  label: string
  /** 这一档的输入实付价（per 1M tokens，已乘倍率）；缺价是 null */
  input: number | null
  /** 这一档的输出实付价（per 1M tokens，已乘倍率）；缺价是 null */
  output: number | null
}

/**
 * 分档输出：把每一档都摊开（2026-12-10 主人：「卡片中的分档输出需要在下方的卡面中显示出来」）。
 *
 * 与 tierSummary 的分工：
 *  · tierSummary 只给「共 N 档」胶囊 + 悬停明细（字符串），手机上悬停不了；
 *  · 这里给**结构化**的每一档，卡片直接排成一行一行摆在卡面上，不靠悬停。
 *
 * 口径与价格框完全一致：resolveIntervalPrices 补价（档内只写倍率时按基础价算）×
 * 生效倍率 × 1M。所以第 1 行的数字必然等于价格框里摆的那一档，对得上账。
 *
 * 只有一档（或压根没有阶梯）返回空数组：单档的 `≤1M` 那行是噪音。
 */
export function tierRows(
  source: TokenPriceSource | null | undefined,
  rate = 1
): PlazaTierRow[] {
  if (!source) return []
  const list = sortIntervals(source.intervals)
  if (list.length < 2) return []
  return list.map((iv) => {
    const tier = resolveIntervalPrices(iv, source)
    return {
      label: tierLabel(iv),
      input: perMillion(tier.input_price, rate),
      output: perMillion(tier.output_price, rate)
    }
  })
}

/**
 * 多档说明：胶囊上写「共 N 档」，鼠标停上去看每一档的阈值与单价。
 */
export interface PlazaTierSummary {
  /** 一共几档（卡片只在 ≥2 档时挂胶囊）。 */
  count: number
  /** 悬停明细，每行「阈值：输入 $x / 输出 $y」，都是 per 1M tokens 的实付价。 */
  hint: string
}

/** 价格按表格的口径格式化成字符串（保底 2 位小数），只用于悬停明细。 */
function paid(value: number | null | undefined, rate: number): string {
  if (value == null) return '—'
  return formatScaled(value * rate, PER_MILLION, MIN_DECIMALS)
}

/** 档位文案：优先用后端给的 tier_label，否则按区间生成（和表格 tierLabel 同款）。 */
function tierLabel(iv: UserPricingInterval): string {
  if (iv.tier_label) return iv.tier_label
  return iv.max_tokens == null
    ? `>${formatTokenCount(iv.min_tokens)}`
    : `≤${formatTokenCount(iv.max_tokens)}`
}

function formatTokenCount(n: number): string {
  if (n >= 1_000_000) return `${trimZero(n / 1_000_000)}M`
  if (n >= 1_000) return `${trimZero(n / 1_000)}K`
  return String(n)
}

function trimZero(n: number): string {
  return String(Math.round(n * 100) / 100)
}

/**
 * 多档模型（intervals ≥ 2）的档位说明；不到两档返回 null —— 卡片就不用挂小胶囊。
 * 用实付口径的 pricing：卡片摆的是我们收的价，档位自然也要说我们这边有几档。
 */
export function tierSummary(
  source: TokenPriceSource | null | undefined,
  rate = 1
): PlazaTierSummary | null {
  if (!source) return null
  const list = sortIntervals(source.intervals)
  if (list.length < 2) return null
  const lines = list.map((iv) => {
    const tier = resolveIntervalPrices(iv, source)
    return `${tierLabel(iv)}：输入 ${paid(tier.input_price, rate)} / 输出 ${paid(tier.output_price, rate)}`
  })
  return { count: list.length, hint: lines.join('\n') }
}

/** 计费模式：老响应没有 billing_mode 时按 token 处理（和表格 billingMode 同款兜底）。 */
export function billingModeOf(m: PlazaModel): string {
  return m.pricing?.billing_mode || BILLING_MODE_TOKEN
}

/** 是不是 token 计费：只有 token 计费才谈得上「按上下文长度分档」和这张卡的五个价目格。 */
export function isTokenBilling(m: PlazaModel): boolean {
  return billingModeOf(m) === BILLING_MODE_TOKEN
}

/**
 * 组内模型顺序：和 PlazaModelPricingTable 的 sortedModels 同一套规矩
 * （token 计费在前 → 官方输出价从高到低 → 同价按名称降序），
 * 免得同一个分组在两种页面排出两个顺序。
 */
export function sortPlazaModels(models: PlazaModel[]): PlazaModel[] {
  return [...models].sort((a, b) => {
    const ta = isTokenBilling(a)
    const tb = isTokenBilling(b)
    if (ta !== tb) return ta ? -1 : 1
    const pa = a.official_pricing?.output_price ?? null
    const pb = b.official_pricing?.output_price ?? null
    if (pa != null && pb != null && pa !== pb) return pb - pa
    if (pa != null && pb == null) return -1
    if (pa == null && pb != null) return 1
    return b.name.localeCompare(a.name)
  })
}

/**
 * 计费方式文案 key（除 token 外都要在卡片上挂一枚小胶囊）。
 *
 * 为什么放在这里而不是视图里：卡片那五个价目格只认 token 单价 ——
 * 按次 / 按图 / 按视频计费的模型五个格子全是「—」，不标一句就会被读成「价格丢了」。
 * 文案 key 与 PlazaModelPricingTable 的 billingModeLabel 逐个对齐，
 * 两个页面说同一句话，不给客户两套术语。
 *
 * 返回 null = token 计费，卡片不挂胶囊。
 */
export function billingModeLabelKey(mode: string): string | null {
  if (mode === BILLING_MODE_TOKEN) return null
  return mode === BILLING_MODE_IMAGE ? 'modelPlaza.table.perImage' : 'modelPlaza.table.perRequest'
}


/**
 * 分时倍率说明：胶囊上写「有分时价」，鼠标停上去看每一段的时间窗与倍率。
 *
 * 为什么卡片必须带这一条：价格表给每个分时时段单独开一行，同一条数据切到卡片后
 * 只剩首档标准价，用户会以为分时价丢了。这里把「还有几段、几点到几点、乘多少」补回来。
 */
export interface PlazaTimePricingSummary {
  /** 配置了几段（卡片只在 ≥1 段时挂胶囊）。 */
  count: number
  /** 悬停明细：首行可能是「仅周一至周五」，其后每行「时间窗 ×倍率」。 */
  hint: string
}

/** 「00:30–08:30」；整分钟的 HH:mm:ss 省略秒（和价格表 formatTimeWindow 同款）。 */
function formatTimeWindow(p: PlazaTimePricingPeriod): string {
  const clock = (v: string) => v.replace(/^(\d{2}:\d{2}):00$/, '$1')
  return clock(p.start_time) + '–' + clock(p.end_time)
}

export function timePricingSummary(
  m: PlazaModel | null | undefined
): PlazaTimePricingSummary | null {
  const periods = m?.time_pricing?.periods ?? []
  if (!periods.length) return null
  const lines = periods.map((p) => formatTimeWindow(p) + ' ×' + p.multiplier)
  if (m?.time_pricing?.weekdays_only) lines.unshift('仅周一至周五')
  return { count: periods.length, hint: lines.join('\n') }
}
