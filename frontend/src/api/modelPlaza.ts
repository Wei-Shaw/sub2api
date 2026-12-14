/**
 * Model Plaza API（公开端点，可匿名访问）
 * 以分组为中心的模型价目：分组信息 + 模型渠道定价 + LiteLLM 官方参考价。
 * 带 token 请求时后端会额外返回专属分组与用户专属倍率。
 */

import { apiClient } from './client'
import type { UserPricingInterval, UserSupportedModelPricing } from './channels'

/** 官方参考价（USD per token，与计费目录同源；字段缺失 = 目录未覆盖）。 */
export interface PlazaOfficialPricing {
  input_price: number | null
  output_price: number | null
  /** 5m 缓存写入（= LiteLLM cache_creation）。 */
  cache_write_price: number | null
  /** 1h 缓存写入（LiteLLM cache_creation_above_1hr），多数模型缺失。 */
  cache_write_1h_price?: number | null
  cache_write_12h_price?: number | null
  cache_read_price: number | null
  /** 官方长上下文阶梯（多档模型才有），不受分组开关影响。 */
  intervals?: UserPricingInterval[]
}

/**
 * 多档时的计价基准：
 * - whole_request：整单按所在档单价计价（目录阶梯、渠道区间）；
 * - marginal：仅超出阈值的部分按该档单价计价（平台旧规则）。
 */
export type PlazaLongContextBasis = 'whole_request' | 'marginal'

/** 分时倍率时段：配置时区当天 [start_time, end_time) 内整单实付乘 multiplier。 */
export interface PlazaTimePricingPeriod {
  start_time: string
  end_time: string
  multiplier: number
}

/** 计费会生效的分时倍率（仅倍率 ≠ 1 的时段，已按开始时间升序）。 */
export interface PlazaTimePricing {
  /** IANA 时区名，如 Asia/Shanghai。 */
  timezone: string
  /** true 时时段仅周一至周五生效，周末整天按标准价计费。 */
  weekdays_only?: boolean
  periods: PlazaTimePricingPeriod[]
}

/** 渠道健康档位：绿 / 黄 / 红 / 灰（灰 = 还没采到样本）。 */
export type PlazaChannelHealthState = 'healthy' | 'warning' | 'critical' | 'unknown'

/**
 * 广场模型上的渠道健康（后端白名单字段，只给用户看这几项）。
 * 开关 model_plaza_channel_health_enabled 关着时**整个字段不返回**，
 * 所以前端就是「有就画、没有就不画」。
 */
export interface PlazaModelChannelHealth {
  /** 健康档位。后端 DTO 的 json tag 是 `state`（见 backend model_plaza_handler.go）。 */
  state?: PlazaChannelHealthState
  /**
   * 同 `state` 的别名。
   * 为什么两个都留：任务书里写的是 `healthy`，后端实际发的是 `state`，
   * 两边都认就不会因为记错字段名导致健康条整条不显示。
   */
  healthy?: PlazaChannelHealthState
  /** 窗口内成功率 0~100；没样本是 null（不是 0 —— 0 会被读成「全挂了」）。 */
  success_rate: number | null
  /** 窗口内探测次数；没样本是 0。 */
  sample_count: number
  /** 最近一次探测时间（RFC3339）；没样本是 null。 */
  checked_at: string | null
  /** 数据来自哪条渠道监控。 */
  channel_name: string
  /** 上游站点域名，拿不到是空串。 */
  upstream: string
}

/**
 * 「能把这个模型跑起来的分组」的一项（对应接口的 supporting_groups）。
 *
 * 与分组列表里的 models 的区别：那里**只包含挂了渠道的分组**，而这里连
 * 「只绑了账号、没挂渠道」的分组也算 —— 线上就是月卡各档与「全部分组」这 4 个
 * （它们确实能调用这些模型，只是广场的分组列表里不出现）。
 */
export interface PlazaSupportingGroup {
  name: string
  /** 生效倍率（越小越便宜）；订阅型分组一般是 1。 */
  rate_multiplier: number
  /** 订阅型（月卡）：要先买套餐才能用，不是按量付费的那种折扣通道。 */
  subscription: boolean
}

export interface PlazaModel {
  name: string
  platform: string
  /** 实收口径的展示定价：档位可提供绝对单价或相对基础价倍率；均为标准时段价。 */
  pricing: UserSupportedModelPricing | null
  /**
   * 本行生效倍率，与记账链路同源：用户专属 > 分组逐模型倍率 > 分组统一倍率。
   * 后端未带该字段（老响应）时前端回落分组的 rate_multiplier / user_rate_multiplier。
   */
  rate_multiplier?: number
  official_pricing: PlazaOfficialPricing | null
  /** 仅多档模型返回。 */
  long_context_basis?: PlazaLongContextBasis
  /** 仅配置了分时倍率的模型返回。 */
  time_pricing?: PlazaTimePricing
  /** 渠道健康条（价格上方那一行）；总开关关着时后端不返回这个字段。 */
  channel_health?: PlazaModelChannelHealth | null
  /**
   * 所有能跑这个模型的分组（含只有账号、没挂渠道的月卡 / 全部分组），后端已按倍率升序排好。
   * **可选**：后端这个字段上线之前前端拿不到它，卡片会回退到「按分组出现记录推导」
   * （见 components/modelPlaza/vendorTabs.ts 的 chipsFor），所以不会因为后端没上就变成空白。
   */
  supporting_groups?: PlazaSupportingGroup[]
}

export interface ModelPlazaGroup {
  id: number
  name: string
  description: string
  platform: string
  /** 'standard' | 'subscription' */
  subscription_type: string
  rate_multiplier: number
  /** 登录且管理员为该用户配了专属倍率时返回；生效倍率 = user_rate ?? rate_multiplier。 */
  user_rate_multiplier?: number
  peak_rate_enabled: boolean
  peak_start: string
  peak_end: string
  peak_rate_multiplier: number
  is_exclusive: boolean
  /** 生图独立倍率：true 时图片计费模型的实付倍率取 image_rate_multiplier，不取分组/专属倍率。 */
  image_rate_independent: boolean
  image_rate_multiplier: number
  /** 视频独立倍率开启时，覆盖视频模型的分组/用户专属倍率。 */
  video_rate_independent: boolean
  video_rate_multiplier: number
  /** 分组是否启用长上下文阶梯计费；false 时实付列只展示最低档，官方阶梯仅供参考。 */
  long_context_pricing_enabled: boolean
  models: PlazaModel[]
}

export interface ModelPlazaResponse {
  /** 管理员配置的全局价格说明（Markdown）。 */
  description: string
  groups: ModelPlazaGroup[]
}

/** 获取模型广场数据。开关未启用时后端返回 404。 */
export async function getModelPlaza(options?: { signal?: AbortSignal }): Promise<ModelPlazaResponse> {
  const { data } = await apiClient.get<ModelPlazaResponse>('/model-plaza', {
    signal: options?.signal
  })
  return data
}

export const modelPlazaAPI = { getModelPlaza }

export default modelPlazaAPI
