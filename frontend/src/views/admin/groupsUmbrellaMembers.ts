/**
 * 「全部分组」的成员（渠道）一览。
 *
 * 口径（2026-11-14 主人两次确认）：
 *   参与 = 启用(active) + 余额计费(standard) + 公开(非专属) + 不是全部分组自己
 *   **订阅计费的（月卡）和专属分组「不能出现在里面」** —— 所以下面只返回参与的，
 *   不参与的连行都不给（不是"列出来标注一下"）。
 *
 * 放在独立文件里是为了能单测：这段规则一旦写歪，管理员看到的"池子里有谁"就是错的。
 */

export interface UmbrellaMemberSource {
  id: number
  name: string
  platform?: string | null
  status?: string | null
  subscription_type?: string | null
  is_exclusive?: boolean | null
  is_system_default?: boolean | null
  rate_multiplier?: number | null
}

/** 不参与的原因（只用于提示文案与测试，界面上不再逐行展示） */
export type UmbrellaMemberReason = 'subscription' | 'exclusive' | 'inactive' | 'self'

export interface UmbrellaMemberRow {
  id: number
  name: string
  platform: string
  /** 倍率输入框的初值（来自分组当前配置） */
  rate: number
  /** 保存成功后用来判断"这一行改过没有" */
  originalRate: number
}

export function classifyUmbrellaMember(
  group: UmbrellaMemberSource
): { participating: boolean; reason: UmbrellaMemberReason | null } {
  if (group.is_system_default) return { participating: false, reason: 'self' }
  const subscription = (group.subscription_type || 'standard').trim()
  if (subscription === 'subscription') return { participating: false, reason: 'subscription' }
  if (group.is_exclusive) return { participating: false, reason: 'exclusive' }
  if ((group.status || '').trim() !== 'active') return { participating: false, reason: 'inactive' }
  return { participating: true, reason: null }
}

/**
 * 只把**参与**的分组转成行（订阅计费 / 专属 / 已停用 / 它自己 都不返回），按分组 ID 升序。
 */
export function buildUmbrellaMemberRows(
  groups: readonly UmbrellaMemberSource[] | null | undefined
): UmbrellaMemberRow[] {
  if (!groups || groups.length === 0) return []
  const rows: UmbrellaMemberRow[] = []
  for (const group of groups) {
    if (!classifyUmbrellaMember(group).participating) continue
    const rate =
      typeof group.rate_multiplier === 'number' && Number.isFinite(group.rate_multiplier)
        ? group.rate_multiplier
        : 1
    rows.push({
      id: group.id,
      name: group.name,
      platform: (group.platform || '').trim(),
      rate,
      originalRate: rate
    })
  }
  rows.sort((left, right) => left.id - right.id)
  return rows
}

/** 被排除掉的有哪些、各几个 —— 只用来生成一句说明，不逐条展示 */
export function summarizeExcludedUmbrellaGroups(
  groups: readonly UmbrellaMemberSource[] | null | undefined
): Record<UmbrellaMemberReason, number> {
  const byReason: Record<UmbrellaMemberReason, number> = {
    subscription: 0,
    exclusive: 0,
    inactive: 0,
    self: 0
  }
  for (const group of groups ?? []) {
    const { participating, reason } = classifyUmbrellaMember(group)
    if (!participating && reason) byReason[reason] += 1
  }
  return byReason
}

/** 找出被改过倍率的行（"保存改动"只提交变化的那几个） */
export function pickChangedUmbrellaRows(
  rows: readonly UmbrellaMemberRow[]
): { id: number; name: string; rate: number }[] {
  const changed: { id: number; name: string; rate: number }[] = []
  for (const row of rows) {
    const rate = Number(row.rate)
    if (!Number.isFinite(rate) || rate < 0) continue
    if (rate === row.originalRate) continue
    changed.push({ id: row.id, name: row.name, rate })
  }
  return changed
}
