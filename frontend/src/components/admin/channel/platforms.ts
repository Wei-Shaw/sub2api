/**
 * 「按平台看渠道」这一屏要用的固定清单。
 *
 * 为什么不直接把 types/index.ts 里的 GroupPlatform 拿来当清单：那个类型是「分组能挂的平台」，
 * 里面还有 composite（组合分组）这种不是一个真实上游的东西；而这一屏是给主人看
 * 「OpenAI 的渠道 / DeepSeek 的渠道」的，所以顺序和文案单独定，但取值一律复用 GroupPlatform，
 * 保证图标（PlatformIcon）、配色（utils/platformColors）跟别处完全一致。
 */
import type { GroupPlatform } from '@/types'

export interface PlatformGroupEntry {
  /** 后端 platform 列的取值；空串表示「没分类」，归到「其他」那一组 */
  key: GroupPlatform | ''
  /** 徽章和 chip 上显示的短名 */
  label: string
}

/**
 * 顺序按主人常看的排：Codex（OpenAI）打头，然后是另外两家海外大厂，再是国产。
 * 注意：openai 这一格主人平时叫「codex」，但取值必须是后端认识的 openai，
 * 所以 label 写 OpenAI，副标题由页面用 i18n 补「Codex 系」的说明。
 */
export const PLATFORM_ORDER: readonly PlatformGroupEntry[] = [
  { key: 'openai', label: 'OpenAI' },
  { key: 'anthropic', label: 'Anthropic' },
  { key: 'gemini', label: 'Google' },
  { key: 'deepseek', label: 'DeepSeek' },
  { key: 'grok', label: 'xAI Grok' },
  { key: 'kimi', label: 'Kimi' },
  { key: 'zhipu', label: '智谱 GLM' },
  { key: 'minimax', label: 'MiniMax' },
  { key: 'antigravity', label: 'Antigravity' },
  { key: 'opencode_go', label: 'OpenCode' },
] as const

/** 没带 platform / 带了不认识的值时，统一落到这一组，别让渠道从界面上消失 */
export const UNCLASSIFIED_PLATFORM_KEY = ''

/**
 * 算出某个渠道监控该归到哪个平台。
 *
 * 后端 platform 列是后加的，老数据回填前是空串；provider 的取值（openai/anthropic/gemini/...）
 * 跟平台名本来就基本一致，所以 platform 空时直接用 provider 兜底 —— 这样在后端上线之前
 * 这一屏也能正确分组，而不是全部挤进「其他」。
 */
export function resolveMonitorPlatform(monitor: { platform?: string; provider?: string }): string {
  const platform = (monitor.platform ?? '').trim()
  if (platform) return platform
  return (monitor.provider ?? '').trim()
}

export function platformLabelOf(platform: string): string {
  const hit = PLATFORM_ORDER.find(item => item.key === platform)
  return hit ? hit.label : platform || '—'
}

/** 排序用：认得的平台按 PLATFORM_ORDER 排，不认得的排最后（同类按名字排，保证每次刷新顺序稳定） */
export function platformRank(platform: string): number {
  const index = PLATFORM_ORDER.findIndex(item => item.key === platform)
  return index >= 0 ? index : PLATFORM_ORDER.length
}