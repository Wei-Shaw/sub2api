/**
 * 预览页的类型入口（兼容老路径）。
 *
 * 真正的类型已经搬到 components/modelPlaza/types.ts —— 它们是**组件的入参形状**，
 * 正式页面（模型广场）和预览页共用，住在 demo 目录里不合适。
 * 这里只做转出口，让预览页 / mock.ts / 老测试继续用
 * '@/features/monitor-style-demo/types' 这个路径，不用为搬个家改一堆 import。
 */

export type { GroupChip, ModelHealthState, PricePair, PriceTier } from '@/components/modelPlaza/types'
