/**
 * 广场卡片上的「渠道健康条」怎么来的。
 *
 * 两块事：
 * 1) 总开关 —— 公开设置 model_plaza_channel_health_enabled。关着时后端连 channel_health
 *    字段都不返回（见 backend/internal/service/model_plaza_channel_health_attach.go），
 *    所以前端关着就不画这一行：不画灰条、也不写「未采集」——压根没有数据源，
 *    写「未采集」会让人以为我们采集坏了。
 * 2) 档位归一 —— 后端给的是 healthy/warning/critical/unknown 四档，直接喂给卡片，
 *    认不出来的值一律当 unknown（卡片画灰虚线），不会让整张卡炸。
 */

import type { ModelHealthState } from './types'
import type { PlazaModelChannelHealth } from '@/api/modelPlaza'

/** 四档白名单，和 ModelHealthBar 的 STATE_STYLE 是同一套。 */
const HEALTH_STATES: readonly string[] = ['healthy', 'warning', 'critical', 'unknown']

/**
 * 成功率统计窗口的文案。
 * 数字来源：后端 plazaChannelHealthWindowDays = 7（近 7 天），不是 24 小时 ——
 * 卡片的默认文案是「近 24 小时」，广场这里必须覆盖掉，不然标的是错的窗口。
 */
export const HEALTH_WINDOW_LABEL = '近 7 天'

/**
 * 公开设置里的总开关。
 *
 * 为什么不直接写 appStore.cachedPublicSettings.model_plaza_channel_health_enabled：
 * PublicSettings 类型在 src/types/index.ts，不在本次任务的写入范围里，字段还没登记，
 * 直接访问过不了 typecheck。这里只声明要读的那一个键；
 * 等 types/index.ts 补上官方字段，这个函数可以删掉改成直接读。
 */
export function isChannelHealthEnabled(settings: unknown): boolean {
  const flag = (settings as { model_plaza_channel_health_enabled?: boolean } | null | undefined)
    ?.model_plaza_channel_health_enabled
  return flag === true
}

/**
 * 后端档位 → 卡片认识的四档。
 *
 * 为什么 state 和 healthy 都认：后端 DTO 的 json tag 是 `state`
 * （backend/internal/handler/model_plaza_handler.go 的 modelPlazaChannelHealth），
 * 而任务书写的是 `healthy`。两个都认，不管上游发哪个字段，颜色都对得上；
 * 都认不出来就当 unknown（灰虚线），绝不猜成绿。
 */
export function toHealthState(ch: PlazaModelChannelHealth | null | undefined): ModelHealthState {
  const raw = ch?.state ?? ch?.healthy
  return HEALTH_STATES.includes(raw as string) ? (raw as ModelHealthState) : 'unknown'
}

/**
 * 健康行那排竖条的**逐次探测序列**。
 *
 * ✅ **主契约是状态名**（后端 task-17 直接取 channel_monitor_histories.status）：
 *    operational → 绿 / degraded → 黄 / failed、error → 红。
 *    h / w / c 继续兼容，但**只是 dev 预览页的简写**，不是后端契约。
 * 认不出来的值（后端以后新加的状态）、空串、null 一律**原样往下传**，由卡片画成一根中性灰条 ——
 * 「这一次读不懂」只影响这一根，绝不让整排消失。
 *
 * ⚠️ 字段现状：api/modelPlaza.ts 的 `PlazaModelChannelHealth` 里还没登记 probes
 * （那个文件不在本次改动范围内），所以这里按「未知形状」防御性地读，等官方类型补上再改成直接访问。
 *
 * 只有「整个字段缺失 / 不是数组 / 空数组」才返回 null —— 那才叫**没有逐次数据**，界面就空着
 * （灰虚线框）。为什么不用 sample_count 造一排：造出来的点和真实记录长得一模一样，
 * 等于把编的数据当结果展示。
 */
export function probesOf(ch: PlazaModelChannelHealth | null | undefined): string[] | null {
  const raw = (ch as { probes?: unknown } | null | undefined)?.probes
  if (!Array.isArray(raw) || raw.length === 0) return null
  return raw.map((item) => String(item ?? '').trim().toLowerCase())
}

/**
 * 健康条的悬停说明：说清「这条数据来自哪条渠道、采了多少次」。
 * 空白渠道名（后端拿不到时给空串）就退回空串，让组件用自己的默认文案。
 */
export function healthTooltipOf(ch: PlazaModelChannelHealth | null | undefined): string {
  if (!ch) return ''
  const name = ch.channel_name?.trim()
  if (!name) return ''
  const samples = ch.sample_count > 0 ? ` · ${ch.sample_count} 次探测` : ''
  return `${name} · ${HEALTH_WINDOW_LABEL}${samples}`
}

/** 卡片需要的健康相关 props，一次性拼好，省得模板里写一长串三元。 */
export interface CardHealthAttrs {
  showHealth: boolean
  health: ModelHealthState
  successRate: number | null
  /**
   * 逐次探测序列（健康行那排竖条的唯一数据源）。
   * null = 后端还没给这个字段（或这条渠道确实没采到）→ 卡片一根都不画。
   *
   * 这里**没有** probeCount 了：以前把 sample_count 传下去、让卡片按「样本数 + 档位」
   * 造一排点，那是编数据（后端根本没有逐次序列），2026-11-24 已删。
   */
  probes: string[] | null
  healthWindowLabel: string
  healthTooltip: string
}

/**
 * 拼卡片入参。
 * - 总开关关着 → showHealth=false（卡片整行不画）；
 * - 开关开着但这条模型没有 channel_health → 同样不画（后端就是「有就画、没有就不画」）；
 * - 有数据 → 档位/成功率照搬，成功率 null 时卡片自己显示「—」；
 * - probes（逐次序列）拿到就画竖条、拿不到就空着（灰虚线框）—— 绝不拿 sample_count 造。
 */
export function cardHealthAttrs(
  ch: PlazaModelChannelHealth | null | undefined,
  enabled: boolean
): CardHealthAttrs {
  if (!enabled || !ch) {
    return {
      showHealth: false,
      health: 'unknown',
      successRate: null,
      probes: null,
      healthWindowLabel: '',
      healthTooltip: ''
    }
  }
  return {
    showHealth: true,
    health: toHealthState(ch),
    successRate: ch.success_rate ?? null,
    probes: probesOf(ch),
    healthWindowLabel: HEALTH_WINDOW_LABEL,
    healthTooltip: healthTooltipOf(ch)
  }
}
