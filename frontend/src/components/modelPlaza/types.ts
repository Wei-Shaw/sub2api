/**
 * 模型价格卡（ModelPriceCard / ModelHealthBar）的入参类型。
 *
 * 为什么从 features/monitor-style-demo/types.ts 搬到这里：
 * 这几个类型是**组件自己的入参形状**，正式页面（模型广场）现在也要用它们。
 * 放在 demo 目录里等于让生产代码反过来依赖「预览用的假数据目录」——
 * 哪天把预览页删了，正式页会跟着编译不过。
 *
 * demo 目录里那份 types.ts 现在只做转出口（re-export），
 * 预览页和它的老 import 路径照旧能用，不用为了搬个家去改一堆 import。
 */

/** 健康四档：绿 / 黄 / 红 / 灰（灰 = 还没采集到数据，不能当成「挂了」）。 */
export type ModelHealthState = 'healthy' | 'warning' | 'critical' | 'unknown'

/** 一组价格（美元 / 每 1M tokens）。缺项用 null，界面显示「—」。 */
export interface PriceTier {
  /** 输入单价 */
  input: number | null
  /** 缓存创建单价 */
  cacheWrite: number | null
  /** 缓存创建 12h 单价 */
  cacheWrite12h: number | null
  /** 缓存输入（读缓存）单价 */
  cacheRead: number | null
  /** 输出单价 */
  output: number | null
}

/** 卡片里那一组「本站 vs 官方」价格。 */
export interface PricePair {
  ours: PriceTier
  official: PriceTier
}

/** 卡片底部「也支持该模型的分组」里的小胶囊。 */
export interface GroupChip {
  name: string
  /** 分组倍率，例如 0.238 表示官方价的 0.238 倍 */
  ratio: number
  /**
   * 这是订阅型分组（月卡）吗？可选，默认不是。
   *
   * 为什么要有这一位：月卡各档（月卡-主力-$50 / 月卡-高额-$200 / 月卡-引流-$10）和「全部分组」
   * **不按倍率卖**，它们是「先买了月卡才能用」的通道。把它和「0.1 折」那种按量付费的分组
   * 摆成一个样子，会让人以为充了钱就能按这个倍率用 —— 所以要在胶囊上点一句「月卡」。
   * 单选一个布尔、而不是给它单独一套配色：卡片一屏几十张，颜色只留给健康档位，
   * 加个浅色小字就够，别把主视觉抢走。
   */
  subscription?: boolean
}
