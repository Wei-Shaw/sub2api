/**
 * 把后端的 4 态探测结果折算成健康条的 4 档颜色。
 *
 * 后端状态常量（service.ChannelMonitorStatus*）只有 operational / degraded / failed / error 四种，
 * 界面上要的是「一眼看出绿黄红灰」，所以在 thu 里做一次映射，而不是在各个页面里各写一遍 if。
 */
import type { MonitorStatus } from '@/api/admin/channelMonitor'

export type ModelHealthLevel = 'healthy' | 'warning' | 'critical' | 'unknown'

/**
 * 成功率分档阈值。
 * 选 95 / 80 是因为：内部网关探测的正常抖动一般在 1~3 个点，95 以上就当没问题；
 * 掉到 80 以下意味着每 5 次探活就有 1 次失败，这时候已经该有人去看了。
 * 数值放常量而不是散在模板里，方便以后主人说「太严了」时只改这一处。
 */
export const HEALTHY_MIN_SUCCESS_RATE = 95
export const WARNING_MIN_SUCCESS_RATE = 80

/**
 * 一个模型的最终档位：先看最近一次探测状态，再看窗口成功率。
 *
 * 为什么两个都看：最近一次探活可能是「刚好成功一次」，但窗口成功率掉到 60%，
 * 那不代表健康；反过来最近一次失败但窗口 99%，也只是偶发抖动，不该标红。
 * 规则写成「取更差的那个」—— 宁可在界面上多闪一次黄，也不要让主人以为没事。
 */
export function resolveHealthLevel(
  status: MonitorStatus | '' | null | undefined,
  successRate: number | null | undefined,
): ModelHealthLevel {
  const rateLevel = rateToLevel(successRate)
  if (status === 'failed' || status === 'error') return 'critical'
  if (status === 'degraded') return worse(rateLevel, 'warning')
  if (status === 'operational') return worse(rateLevel, 'healthy')
  // 没有最近状态：要么还没探测过，要么是老接口没给这一列
  return rateLevel
}

function rateToLevel(rate: number | null | undefined): ModelHealthLevel {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return 'unknown'
  if (rate >= HEALTHY_MIN_SUCCESS_RATE) return 'healthy'
  if (rate >= WARNING_MIN_SUCCESS_RATE) return 'warning'
  return 'critical'
}

const LEVEL_SEVERITY: Record<ModelHealthLevel, number> = {
  healthy: 0,
  warning: 1,
  critical: 2,
  // unknown 当成最不严重：它不是「坏」，只是「还没有数据」
  unknown: -1,
}

/** 取两档里更差的那一档（unknown 永远让位给有数据的结论） */
export function worse(a: ModelHealthLevel, b: ModelHealthLevel): ModelHealthLevel {
  return LEVEL_SEVERITY[a] >= LEVEL_SEVERITY[b] ? a : b
}

/** 展示用：成功率保留 1 位小数；没有样本时返回空串，让模板显示「—」 */
export function formatSuccessRate(rate: number | null | undefined): string {
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return ''
  return `${Math.round(rate * 10) / 10}%`
}