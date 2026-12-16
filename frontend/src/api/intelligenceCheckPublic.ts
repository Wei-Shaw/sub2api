/**
 * Public Intelligence Check API endpoints
 * 「智力检测」作品墙：所有登录用户可见。
 * 后端已脱敏（不含账号 id / 账号名 / 上游标识），但会带出模型名与智力等级 ——
 * 这面墙的意义正是「哪个模型、用什么智力等级，答得怎么样」。
 */

import { apiClient } from './client'

/** 脱敏后的作品墙卡片。 */
export interface IntelligenceCheckPublicCard {
  /** 这条跑测记录的主键：前端当列表键与缩略图缓存键用（作品地址里本来就带它）。 */
  id: number
  /**
   * 展示序号（按**账号**固定，跨天不变）。
   * 公开接口刻意不带 account_id，前端靠这个号区分「不同的账号」；
   * 同一账号在今天与昨天的卡片上拿到的是同一个号。后端认不出这个账号时为 0。
   */
  index: number
  status: string
  verdict: string
  latency_ms: number
  error_code?: string
  has_artifact: boolean
  artifact_url?: string
  created_at: string
  /** 本次跑测实际请求的模型名（如 glm-5.3-flashx）；记录里没有时后端不返回。 */
  model_id?: string
  /** 本次跑测使用的智力等级（如 low / medium / high / xhigh / max）。 */
  reasoning_effort?: string
}

export interface IntelligenceCheckPublicWall {
  items: IntelligenceCheckPublicCard[]
  total: number
  page?: number
  page_size?: number
  pages?: number
}

/** 作品墙查询参数：since 是时间窗口下界，语义与 admin 侧完全一致。 */
export interface IntelligenceCheckPublicQuery {
  since?: string
  page?: number
  page_size?: number
}

/**
 * 取脱敏作品墙：窗口内的**全部**跑测记录（不再是每个账号只取最新一条）。
 *
 * 2026-12-01 主人要求：用户端也要「按天」展示，所以服务端按 since 过滤 + 分页返回，
 * 由前端按本地自然日分格，一格里只放那一天的记录，绝不跨天凑数。
 */
export async function listPublicRuns(
  params: IntelligenceCheckPublicQuery = {}
): Promise<IntelligenceCheckPublicWall> {
  const { data } = await apiClient.get<IntelligenceCheckPublicWall>('/intelligence-check/runs', {
    params
  })
  return data
}

/**
 * 取作品原文。
 * 后端以 text/plain 返回且带禁止脚本的 CSP，这里必须显式声明 responseType 并禁用
 * axios 的默认 JSON 解析，否则 HTML 会被当成 JSON 解析失败。
 * @param id - 跑测记录 ID（从卡片的 artifact_url 中解析）
 */
export async function getPublicArtifact(id: number): Promise<string> {
  const { data } = await apiClient.get<string>(`/intelligence-check/runs/${id}/artifact`, {
    responseType: 'text',
    transformResponse: [(value: string) => value]
  })
  return typeof data === 'string' ? data : ''
}

export const intelligenceCheckPublicAPI = {
  listPublicRuns,
  getPublicArtifact
}

export default intelligenceCheckPublicAPI
