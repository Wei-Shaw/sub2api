import type { GroupChip, ModelHealthState, PriceTier } from './types'

/**
 * 预览页的假数据（`/dev/monitor-style`）。
 *
 * 为什么单独放一份：这张页面只是给主人拍板「长相对不对」用的，
 * 所以它**不发任何网络请求**：不读登录态、不拉接口、不碰分组配置。
 * 数据全部写死在这里，dev server 一启动就能打开，断网也一样能看。
 */

/** 一张价格卡需要的全部数据。 */
export interface MonitorDemoCard {
  /** 唯一 key，Vue 列表渲染要用 */
  id: string
  /** 模型名，例如 gpt-6.2-astra */
  model: string
  /** 平台名，决定左上角 @OPENAI 徽章 */
  platform: string
  /** 分组名（截图里那行小字：gpt系列） */
  groupName: string
  /** 该分组相对官方价的倍率 */
  ratio: number
  /** 本站售价（左侧那个绿标题的框） */
  ours: PriceTier
  /** 官方售价（右侧那个灰一点的框） */
  official: PriceTier
  /** 健康档位：绿 / 黄 / 红 / 灰 */
  healthy: ModelHealthState
  /** 成功率百分比；unknown 时给 null（界面显示「—」而不是 0%，0% 会让人以为真挂了） */
  successRate: number | null
  /** 最近 24 小时的探测点数，卡片顶部那排小点阵用它 */
  probeCount: number
  /** 底部「也支持该模型的分组」 */
  altGroups: GroupChip[]
  /** 底部「Ultra Fast 倍率」，没有就不传 */
  ultraFastRatio?: number
}

// 价格照主人给的截图填：astra / sol / terra / luna 四档，官方价按倍率倒推回来。
const ASTRA: PriceTier = { input: 0.96, cacheWrite: 1.2, cacheWrite12h: 2.4, cacheRead: 0.048, output: 4.8 }
const ASTRA_OFFICIAL: PriceTier = { input: 1.25, cacheWrite: 1.5, cacheWrite12h: 3, cacheRead: 0.06, output: 6 }
const SOL: PriceTier = { input: 0.24, cacheWrite: 0.3, cacheWrite12h: 0.6, cacheRead: 0.012, output: 1.2 }
const SOL_OFFICIAL: PriceTier = { input: 0.3, cacheWrite: 0.375, cacheWrite12h: 0.75, cacheRead: 0.015, output: 1.5 }
const TERRA: PriceTier = { input: 1.44, cacheWrite: 1.8, cacheWrite12h: 3.6, cacheRead: 0.072, output: 7.2 }
const TERRA_OFFICIAL: PriceTier = { input: 1.875, cacheWrite: 2.25, cacheWrite12h: 4.5, cacheRead: 0.09, output: 9 }
const LUNA: PriceTier = { input: 0.048, cacheWrite: 0.06, cacheWrite12h: 0.12, cacheRead: 0.0024, output: 0.24 }
const LUNA_OFFICIAL: PriceTier = { input: 0.06, cacheWrite: 0.075, cacheWrite12h: 0.15, cacheRead: 0.003, output: 0.3 }

/** 8 张卡：4 绿 / 1 黄 / 1 红 / 2 灰，主人在预览页能一次看到四种健康档位。 */
export const monitorStyleCards: MonitorDemoCard[] = [
  {
    id: 'gpt-6.2-astra',
    model: 'gpt-6.2-astra',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.12,
    ours: ASTRA,
    official: ASTRA_OFFICIAL,
    healthy: 'healthy',
    successRate: 99.2,
    probeCount: 96,
    altGroups: [
      { name: 'gpt-plus-稳定', ratio: 0.238 },
      { name: '科研专用', ratio: 0.5 }
    ],
    ultraFastRatio: 3
  },
  {
    id: 'gpt-6.2-sol',
    model: 'gpt-6.2-sol',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.12,
    ours: SOL,
    official: SOL_OFFICIAL,
    healthy: 'healthy',
    successRate: 99.8,
    probeCount: 120,
    altGroups: [{ name: 'gpt-plus-稳定', ratio: 0.238 }],
    ultraFastRatio: 3
  },
  {
    id: 'gpt-6.1-terra',
    model: 'gpt-6.1-terra',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.24,
    ours: TERRA,
    official: TERRA_OFFICIAL,
    healthy: 'warning',
    successRate: 91.4,
    probeCount: 72,
    altGroups: [{ name: '1K生图', ratio: 1 }],
    ultraFastRatio: 2
  },
  {
    id: 'gpt-6.1-sol',
    model: 'gpt-6.1-sol',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.12,
    ours: SOL,
    official: SOL_OFFICIAL,
    healthy: 'critical',
    successRate: 63.5,
    probeCount: 48,
    altGroups: [{ name: '2K/4K生图', ratio: 1 }],
    ultraFastRatio: 3
  },
  {
    id: 'gpt-6-astra',
    model: 'gpt-6-astra',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.12,
    ours: ASTRA,
    official: ASTRA_OFFICIAL,
    healthy: 'healthy',
    successRate: 98.7,
    probeCount: 110,
    altGroups: [{ name: '科研专用', ratio: 0.5 }],
    ultraFastRatio: 3
  },
  {
    id: 'gpt-6-sol',
    model: 'gpt-6-sol',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.12,
    ours: SOL,
    official: SOL_OFFICIAL,
    // 灰色档：还没采到数据。绝不能画成 0%，那是「挂了」的意思。
    healthy: 'unknown',
    successRate: null,
    probeCount: 0,
    altGroups: []
  },
  {
    id: 'gpt-6-luna',
    model: 'gpt-6-luna',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.08,
    ours: LUNA,
    official: LUNA_OFFICIAL,
    healthy: 'healthy',
    successRate: 99.5,
    probeCount: 130,
    altGroups: [{ name: 'gpt-plus-稳定', ratio: 0.238 }]
  },
  {
    id: 'gpt-5.6-sol',
    model: 'gpt-5.6-sol',
    platform: 'OPENAI',
    groupName: 'gpt系列',
    ratio: 0.12,
    ours: SOL,
    official: SOL_OFFICIAL,
    healthy: 'unknown',
    successRate: null,
    probeCount: 0,
    altGroups: []
  }
]

/** 顶部平台 tab（截图里一共四个）。 */
export const monitorDemoPlatforms = ['OpenAI', 'Anthropic', 'Grok', 'Gemini'] as const

/** 第二行胶囊筛选用的分组清单，数字是「该分组下有几个模型」，照截图填。 */
export const monitorDemoGroupFilters = [
  { id: 'all', label: '全部', ratio: '', count: 8 },
  { id: 'img-1k', label: '1K生图', ratio: '1x', count: 3 },
  { id: 'img-2k', label: '2K/4K生图', ratio: '1x', count: 3 },
  { id: 'research', label: '科研专用', ratio: '0.5x', count: 10 },
  { id: 'gpt-plus', label: 'gpt-plus-稳定', ratio: '0.238x', count: 13 },
  { id: 'gpt-pro', label: 'gpt-pro', ratio: '0.4x', count: 6 },
  { id: 'codex', label: 'codex专用', ratio: '0.12x', count: 4 },
  { id: 'claude', label: 'claude镜像', ratio: '0.3x', count: 5 }
] as const

/** 分组 id → 会留下哪些模型（预览页里点胶囊就是本地过滤，不请求后端）。 */
export const monitorDemoGroupMembers: Record<string, string[]> = {
  all: monitorStyleCards.map((card) => card.id),
  'img-1k': ['gpt-6.1-terra'],
  'img-2k': ['gpt-6.1-sol'],
  research: ['gpt-6.2-astra', 'gpt-6-astra'],
  'gpt-plus': ['gpt-6.2-astra', 'gpt-6.2-sol', 'gpt-6-luna'],
  'gpt-pro': ['gpt-6.1-terra', 'gpt-6-luna'],
  codex: ['gpt-6.2-sol', 'gpt-5.6-sol'],
  claude: ['gpt-6-astra', 'gpt-6-sol']
}