/**
 * Admin CN providers (Kimi / Zhipu / DeepSeek) API endpoints.
 * Coding-plan rolling-window quota probe + payg balance probe.
 */

import { apiClient } from '../client'

/** 滚动用量窗口档（5 小时 / 每周），对齐后端 service.CNQuotaTier。 */
export interface CNQuotaTier {
  window: '5h' | 'weekly' | 'monthly'
  used_percent: number
  reset_at?: string
}

/** 额度探测结果（Coding Plan / OpenCode Go / Command Code），对齐后端 CNProviderQuotaProbeResult。 */
export interface CNProviderQuotaProbeResult {
  provider: string
  source?: string
  success: boolean
  credential_valid: boolean
  tiers?: CNQuotaTier[]
  plan_level?: string
  status_code?: number
  fetched_at: number
  persisted: boolean
  error?: string
  /** 同一次探测得到的余额（Command Code 积分与窗口同源），其余供应商为空。 */
  balance?: CNProviderBalanceResult
}

/** 单币种余额明细（deepseek 双币种账号含 CNY + USD 两条）。 */
export interface CNProviderBalanceEntry {
  currency: string
  balance: number
}

/** payg 余额探测结果（kimi / deepseek），对齐后端 CNProviderBalanceResult。 */
export interface CNProviderBalanceResult {
  provider: string
  success: boolean
  /** 主币种余额（balances 首条，兼容单币种展示）。 */
  balance: number
  currency?: string
  /** 多币种明细；缺省时按主币种展示。 */
  balances?: CNProviderBalanceEntry[]
  available: boolean
  status_code?: number
  fetched_at: number
  persisted: boolean
  error?: string
}

/** Zhipu reset card type: weekly (also resets the 5h window) or 5-hour. */
export type ZhipuResetType = 'WEEK' | 'FIVE_HOUR'

/** A single available Zhipu reset card (mirrors backend service.ZhipuResetCard). */
export interface ZhipuResetCard {
  record_id: number
  grant_type: string
  /** Upstream expiry string verbatim (Beijing time format, e.g. 2026-10-05 23:59:59). */
  expire_time?: string
  available: boolean
}

/** Available Zhipu reset cards sorted earliest-expiry first (mirrors service.ZhipuResetCards). */
export interface ZhipuResetCards {
  week_cards: ZhipuResetCard[]
  five_hour_cards: ZhipuResetCard[]
  last_week_reset_time?: string
  last_five_hour_reset_time?: string
  fetched_at: number
  persisted: boolean
}

export interface ZhipuResetCardUsePayload {
  reset_type: ZhipuResetType
  /** Omit to let the server pick the earliest-expiring available card. */
  record_id?: number
}

/** Outcome of redeeming a reset card, including post-reset probe and recovery status. */
export interface ZhipuResetCardUseResult {
  provider: string
  success: boolean
  reset_type: ZhipuResetType
  window: 'weekly' | '5h'
  record_id?: number
  expire_time?: string
  week_resets_left: number
  five_hour_resets_left: number
  status_code?: number
  error_code?: string
  error?: string
  fetched_at: number
  cards?: ZhipuResetCards | null
  account_state_recovered: boolean
  probe?: CNProviderQuotaProbeResult | null
  warning_code?: string
}

/** 查询 Coding Plan 滚动窗口用量（5h + weekly）。 */
export async function queryQuota(id: number): Promise<CNProviderQuotaProbeResult> {
  const { data } = await apiClient.get<CNProviderQuotaProbeResult>(
    `/admin/cn-providers/accounts/${id}/quota`
  )
  return data
}

/** 查询 payg 账号余额。 */
export async function queryBalance(id: number): Promise<CNProviderBalanceResult> {
  const { data } = await apiClient.get<CNProviderBalanceResult>(
    `/admin/cn-providers/accounts/${id}/balance`
  )
  return data
}

/** Fetch available Zhipu Coding Plan reset cards (also updates account.extra snapshot). */
export async function listResetCards(id: number): Promise<ZhipuResetCards> {
  const { data } = await apiClient.get<ZhipuResetCards>(
    `/admin/cn-providers/accounts/${id}/reset-quota`
  )
  return data
}

/**
 * Redeem one Zhipu reset card. The server runs list -> use -> refresh list ->
 * forced quota probe -> account state recovery, so allow a generous timeout.
 */
export async function useResetCard(
  id: number,
  payload: ZhipuResetCardUsePayload
): Promise<ZhipuResetCardUseResult> {
  const { data } = await apiClient.post<ZhipuResetCardUseResult>(
    `/admin/cn-providers/accounts/${id}/reset-quota`,
    payload,
    { timeout: 120_000 }
  )
  return data
}

export default {
  queryQuota,
  queryBalance,
  listResetCards,
  useResetCard
}
