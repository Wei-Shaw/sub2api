/**
 * Pro 页顶部「厂商按钮」的分档规则。
 *
 * 为什么单独一个文件、而且是纯函数：厂商判断是这一版最容易错的一件事 ——
 * 库里 codex / DeepSeek / GLM / Gemini / Grok / Qwen 六个分组的 `platform` **全都是
 * `openai`**（只有 Claude 是 `anthropic`），照 `group.platform` 分类会把 6 个厂商混成一个
 * 「openai」；所以只能按**模型名前缀**判断，并把这个规则钉在单测里。
 */

import type { ModelPlazaGroup, PlazaModel } from '@/api/modelPlaza'
import { BILLING_MODE_IMAGE } from '@/constants/channel'
import type { GroupChip } from './types'
import { sortByReleaseDesc } from './modelRelease'

/** Pro 页的厂商分档。前 7 个是主人点名要的按钮，`other` 是认不出前缀时的兜底。 */
export type PlazaVendor =
  | 'codex'
  | 'Claude'
  | 'DeepSeek'
  | 'GLM'
  | 'Gemini'
  | 'Grok'
  | 'Qwen'
  | 'other'

/**
 * 认不出前缀的模型统一落这一档：**不猜、不硬塞**给某个厂商。
 * 视图把它排在最后，而且只有真的有模型时才出现（不在报告里偷偷丢掉）。
 */
export const PLAZA_VENDOR_OTHER: PlazaVendor = 'other'

/**
 * 「生图」这一档（2026-12-10 主人：「上方加一个生图，为生图模型单开一个与现有的
 * codex、Claude 等一样的界面」）。
 *
 * 为什么不做成第八个 `PlazaVendor`：厂商那一套的语义是「模型名开头是哪家公司的产品线」，
 * 而「生图」是**按计费方式切的另一刀**（同一批 `gpt-image-*` 属于 OpenAI，但它按张卖钱）。
 * 把两种分类混进同一个联合类型，后面每处 `Record<PlazaVendor, …>`（品牌色、徽章名）
 * 都得为它编一个假值 —— 所以这里只给它一个「页签 key」，厂商那套原样不动。
 */
export const PLAZA_TAB_IMAGE = 'image' as const

/** 页签 key = 7 个厂商 + 「其他」 + 「生图」。 */
export type PlazaTabKey = PlazaVendor | typeof PLAZA_TAB_IMAGE

/**
 * 按钮顺序（主人 2026-11-24 定死，别改）。
 * ⚠️ 这里只列 7 个真厂商：`other` 由视图追加到末尾，免得它夹在中间。
 */
export const PLAZA_VENDOR_ORDER: readonly PlazaVendor[] = [
  'codex',
  'Claude',
  'DeepSeek',
  'GLM',
  'Gemini',
  'Grok',
  'Qwen'
]

/**
 * 按钮文字。品牌名中英一致，所以不进 i18n；`other` 需要翻译，这里留空串，
 * 由视图用 `modelPlazaPro.vendors.other` 覆盖。
 */
export const PLAZA_VENDOR_LABELS: Record<PlazaVendor, string> = {
  codex: 'codex',
  Claude: 'Claude',
  DeepSeek: 'DeepSeek',
  GLM: 'GLM',
  Gemini: 'Gemini',
  Grok: 'Grok',
  Qwen: 'Qwen',
  other: ''
}

/**
 * 卡片左上角徽章用的**厂商官方名**（2026-11-26 主人：「Claude 的就显示 Anthropic，
 * codex 就显示 OpenAI，就这样显示官方的名称」）。
 *
 * 为什么不复用上面的按钮文字：按钮上是**产品线**的叫法（codex / Claude / GLM…），
 * 客户在卡片上要认的是「这是哪家公司的模型」，所以徽章写公司名。
 * 按钮文字一个都没改 —— 主人只点名了卡片左上角那一处。
 */
export const PLAZA_VENDOR_BADGES: Record<PlazaVendor, string> = {
  codex: 'OpenAI',
  Claude: 'Anthropic',
  DeepSeek: 'DeepSeek',
  // 智谱的官方英文名
  GLM: 'Zhipu',
  // Gemini 是 Google 的模型线
  Gemini: 'Google',
  // Grok 是 xAI 的
  Grok: 'xAI',
  // Qwen（通义千问）是阿里云的
  Qwen: 'Alibaba',
  // 兜底档由视图用 i18n 文案覆盖
  other: ''
}

/**
 * 顶部按钮的一项：`key` 用来判选中、`label` 是按钮上的字。
 * 「其他」的文案要过 i18n，所以标签由视图算好后传进按钮组件，不在这个纯逻辑文件里做翻译。
 */
export interface PlazaVendorTabItem {
  key: PlazaTabKey
  label: string
}

/**
 * 前缀 → 厂商。
 * · `gpt-` 与 `codex-` 都归 codex（gpt-5.1-codex / codex-mini-latest 是同一家）；
 * · `qwen` **不带横线**：库里同时存在 qwen3-max 与 qwen-max 两种写法；
 * · 匹配前统一 trim + 转小写，免得大小写或首尾空格把模型甩进「其他」。
 */
const VENDOR_PREFIXES: readonly (readonly [string, PlazaVendor])[] = [
  ['gpt-', 'codex'],
  ['codex-', 'codex'],
  ['claude-', 'Claude'],
  ['deepseek-', 'DeepSeek'],
  ['glm-', 'GLM'],
  ['gemini-', 'Gemini'],
  ['grok-', 'Grok'],
  ['qwen', 'Qwen']
]

/** 模型名 → 厂商；认不出来返回 `other`。 */
export function plazaVendorOf(modelName: string | null | undefined): PlazaVendor {
  const name = String(modelName ?? '').trim().toLowerCase()
  for (const [prefix, vendor] of VENDOR_PREFIXES) {
    if (name.startsWith(prefix)) return vendor
  }
  return PLAZA_VENDOR_OTHER
}

/** 分组维度的回落倍率：用户专属 > 分组统一（与 PlazaModelPricingTable 的 effectiveRate 同款）。 */
export function plazaGroupRate(group: ModelPlazaGroup): number {
  return group.user_rate_multiplier ?? group.rate_multiplier
}

/**
 * 本条模型的**生效倍率**：模型级 > 用户专属 > 分组统一。
 * 和 PlazaModelPricingTable 的 modelRate 同款，保证「卡片上比出来的最低价」与表格实付列同源。
 */
export function plazaModelRate(model: PlazaModel, group: ModelPlazaGroup): number {
  const value = model.rate_multiplier
  if (typeof value === 'number' && Number.isFinite(value)) return value
  return plazaGroupRate(group)
}

/**
 * 一张卡片的数据来源：模型 + 它的价格取自哪个分组（决定卡片上的分组名、倍率与价格）。
 */
export interface PlazaVendorModel {
  vendor: PlazaVendor
  model: PlazaModel
  group: ModelPlazaGroup
  /** 生效倍率（越小越便宜）。 */
  rate: number
  /**
   * 卡片底部「也支持该模型的分组」那一排胶囊：**支持这个模型且不是专属的全部分组**，
   * 已经按倍率升序排好（便宜的在前）。注意它**包含卡片头部那一个**（规则见
   * supportingGroupChipsOf 的注释，主人 2026-11-24 16:2x 定的），所以 codex 是 3 枚、
   * 只有 1 个分组的厂商是 1 枚（头部重复一次）。
   *
   * 为什么放在这里而不是让视图自己算：视图只拿得到「挑中的那一份」，
   * 看不到这个模型在别的分组里的出现记录；在这里顺手带上，视图一行都不用再算倍率，
   * 也就不会出现「另一个地方又写一套换算」的老毛病。
   */
  altGroups: GroupChip[]
}

/** 倍率缺失 / 非有限值时当成无穷大：它永远选不上「最便宜的那份」。 */
function sortableRate(rate: number): number {
  return Number.isFinite(rate) ? rate : Number.POSITIVE_INFINITY
}

/**
 * 按倍率从小到大比大小。
 *
 * 为什么不直接写 `a - b`：NaN / Infinity 参与减法会得到 NaN，
 * 排序函数返回 NaN 的行为各引擎不一致，结果就不稳定了。
 * 这里先把它们归一到「无穷大」再比，和「挑最便宜」用的是同一套判据。
 */
function compareRate(a: number, b: number): number {
  const left = sortableRate(a)
  const right = sortableRate(b)
  if (left === right) return 0
  return left < right ? -1 : 1
}

/** 一次「某个模型出现在某个分组里」的记录：挑最便宜那份要用它，排下面那排分组胶囊也要用它。 */
interface ModelOccurrence {
  group: ModelPlazaGroup
  model: PlazaModel
  /** 生效倍率（模型级 > 用户专属 > 分组统一） */
  rate: number
}

/**
 * 卡片底部「也支持该模型的分组」那一排胶囊。
 *
 * ⚠️ 规则在 2026-11-24 16:2x 被主人改过一次，别再照旧注释理解：
 * 主人原话「渠道这里只要不是专属的都填到里面」—— 所以现在是
 * **支持这个模型的所有分组里，`is_exclusive !== true` 的那些，一个不漏**，
 * **包含卡片头部已经显示的那一个**（旧规则是把头部那个剔掉、只列「其他分组」）。
 *
 * 后果（线上真实数据，如实写在这）：codex 的每个模型在 0.1/0.3/0.5 折三个分组里都有一份
 * → 每题 3 枚；其余 6 家（Claude/DeepSeek/GLM/Gemini/Grok/Qwen）每个模型只属于 1 个分组
 * → 每题 1 枚，也就是「头部那个分组又重复出现一次」。
 * 如果主人嫌重复，要把规则改回「只列其他分组」，只需要在本函数里加回一处判断：
 * 先记住头部那个分组的 id，然后 `if (item.group.id === chosenId) continue`，
 * 调用处把 best.group.id 传进来即可，别的地方都不用动。
 *
 * 专属分组（is_exclusive）**一律排除**：它只发给特定用户，
 * 摆在公开定价卡上会让人以为「我也能买这个价」。
 *
 * 排序按**倍率升序**（便宜的排前面，主人 2026-11-24 定的）；倍率缺失/NaN 的排最后
 * （compareRate 会把它们归一成无穷大）。去重按**分组 id**：
 * 同一个分组里出现两条同名模型（脏数据）时只出一枚胶囊，
 * 但两个不同分组同名同价该各出一枚 —— 它们确实是两条不同的通道。
 */
function supportingGroupChipsOf(occurrences: readonly ModelOccurrence[]): GroupChip[] {
  const seen = new Set<number>()
  const chips: GroupChip[] = []
  for (const item of [...occurrences].sort((a, b) => compareRate(a.rate, b.rate))) {
    if (item.group.is_exclusive === true) continue
    if (seen.has(item.group.id)) continue
    seen.add(item.group.id)
    chips.push({
      name: item.group.name,
      ratio: item.rate,
      // 订阅型分组在推导路径上也要能认出来（界面上要点一句「月卡」）；
      // 不是订阅型就**不写这个键**（可选字段，undefined = 不是），
      // 免得每条胶囊都挂一个 false，界面上没有意义、断言里全是噪音。
      ...(item.group.subscription_type === 'subscription' ? { subscription: true } : {}),
    })
  }
  return chips
}

/**
 * 一张卡底部那排胶囊的数据源：**优先用后端给的 `supporting_groups`**，字段缺失才自己推导。
 *
 * 为什么要两套（2026-11-24 主人追加的需求）：
 *   · 后端新契约在每个模型上带回 supporting_groups —— 它含**只绑了账号、没挂渠道**的分组
 *     （月卡-主力-$50 / 月卡-高额-$200 / 月卡-引流-$10 / 全部分组）。这些分组在 groups[].models
 *     里根本不出现，前端自己推导**永远推不出来**，所以有就必须用它；
 *   · 但这个字段是后加的：后端还没上线、或用户浏览器里还挂着老响应时它是 undefined。
 *     这时一定要回退到「按 occurrences 推导」（就是上面那个函数），
 *     否则卡片底部会整块消失 —— 那比少列几个分组更糟（看起来像功能坏了）。
 *
 * 顺序：**照后端给的**（它已按倍率升序排好）。不再自己排一遍，免得两个地方两套口径、
 * 哪天后端改了顺序前端又给排回去，对不上账。
 *
 * 边界：空数组也当「没算出来」走回退 —— 卡片头部那个分组必然支持这个模型，
 * 真返回空数组只可能是后端漏算，此时宁可显示前端自己推导的那一枚。
 */
function chipsFor(model: PlazaModel, occurrences: readonly ModelOccurrence[]): GroupChip[] {
  const given = model.supporting_groups
  if (Array.isArray(given) && given.length) {
    // 倍率改取**这个模型在该分组的生效倍率**（2026-12-12）：
    // 后端 supporting_groups 带的是分组统一倍率（它自己的注释写着「要精确到模型的价钱，
    // 看卡片自己的 rate_multiplier」）。卡片现在按倍率拆开了，胶囊再写分组统一倍率就会自相矛盾 ——
    // 线上实例：gpt-6.2-astra 在「codex-官方0.1折」组的生效倍率是 0.03（逐模型倍率覆盖了分组 0.01），
    // 胶囊却写 0.01x，看起来就像「有两个价、数据被覆盖了」。
    const localRate = new Map<string, number>()
    for (const item of occurrences) localRate.set(item.group.name, item.rate)
    return given.map((item) => ({
      name: item.name,
      ratio: localRate.has(item.name) ? (localRate.get(item.name) as number) : item.rate_multiplier,
      // 和推导路径保持同一种写法：只有真的是订阅型才带上这个键（可选字段，undefined = 不是）
      ...(item.subscription === true ? { subscription: true } : {}),
    }))
  }
  return supportingGroupChipsOf(occurrences)
}

/**
 * 「文字模型那七个厂商按钮里」不出的模型：生图模型。
 *
 * ⚠️ 2026-12-10 起语义变了：主人给生图模型**单独开了一个「生图」页签**，
 * 所以这批模型不再是「不展示」，而是**从厂商那七格里挪到「生图」那一格**
 * （见 buildImageModels）。这个函数因此只用来回答「它属不属于生图那一档」。
 *
 * 两类都算，缺一不可：
 *   1. 模型名前缀 `gpt-image-` —— 线上 codex 组里就是那 5 个：
 *      gpt-image-2 / gpt-image-2.5-flare / gpt-image-2.5-sunburst /
 *      gpt-image-2.6-flare / gpt-image-2.6-sunburst。
 *      为什么按前缀而不是按分组名：分组名会改，模型名是稳定标识；
 *   2. 计费方式是「按图片」（billing_mode = image）的模型 —— 名字不叫 gpt-image-* 的生图模型
 *      也一起算：它们的价格单位根本不是 token，和文字模型摆在一屏里没法比价。
 *
 * 普通模型广场页（表格形态）不受影响，照旧按接口原样列出这些模型。
 */
export const PRO_HIDDEN_MODEL_PREFIXES: readonly string[] = ['gpt-image-']

/** 这个模型在 Pro 页要不要隐藏（生图模型先不展示）。 */
export function isProHiddenModel(model: PlazaModel | null | undefined): boolean {
  const name = String(model?.name ?? '')
    .trim()
    .toLowerCase()
  if (PRO_HIDDEN_MODEL_PREFIXES.some((prefix) => name.startsWith(prefix))) return true
  return model?.pricing?.billing_mode === BILLING_MODE_IMAGE
}

/**
 * 广场分组 → 厂商 → 该厂商的模型行。
 *
 * 出卡规则（2026-12-12 主人改过一次，别照旧注释理解）：
 *  **一行 = 一个模型的一个生效倍率**。同一个模型在 0.1 折和 0.3 折两个分组里各有一份时，
 * 出**两张卡**（价格不同，本来就该分开卖），而不是只留最便宜那张；同倍率的多分组仍只出一张。
 * 旧规则是「一个模型只留最便宜那份」（2026-11-24），后来主人发现「我开了 0.01 和 0.03 的同一个模型，
 * 广场里只有一个卡片」，被读成「数据互相覆盖」，于是改成按倍率拆卡。
 * 倍率相同的时候保留**先出现**的那个分组（后端已按 sort_order 排好），保证同一份输入下结果稳定。
 *
 * 顺带把「也支持它的分组」算好挂在行上（见 PlazaVendorModel.altGroups：
 * 非专属的全列，含头部那个），视图直接传给卡片，不需要再算一遍倍率。
 *
 * 生图模型（gpt-image-* / 按图片计费）在这里被跳过：它们归「生图」页签
 * （判据见 isProHiddenModel，取数见 buildImageModels），所以 codex 那一档是文字模型。
 *
 * @param groups 广场分组（接口原样，未排序）
 */
export function buildVendorModels(
  groups: readonly ModelPlazaGroup[] | null | undefined
): Map<PlazaVendor, PlazaVendorModel[]> {
  // 第一趟：把「厂商 → 模型名 → 它出现在哪些分组里」全部收起来。
  // 为什么要分两趟：卡片顶部要挑最便宜的那份，底部还要按倍率升序列出**所有**非专属分组；
  // 一趟边遍历边挑的话，后面才出现的分组就没机会进底部那排胶囊了。
  const occurrences = new Map<PlazaVendor, Map<string, ModelOccurrence[]>>()

  for (const group of groups ?? []) {
    for (const model of group?.models ?? []) {
      const name = String(model?.name ?? '').trim()
      if (!name) continue
      // 生图模型先不出卡（主人 2026-11-24）：挡在这里，厂商按钮也自然不会为它多出一档。
      if (isProHiddenModel(model)) continue
      const vendor = plazaVendorOf(name)
      const byName = occurrences.get(vendor) ?? new Map<string, ModelOccurrence[]>()
      const list = byName.get(name) ?? []
      list.push({ group, model, rate: plazaModelRate(model, group) })
      byName.set(name, list)
      occurrences.set(vendor, byName)
    }
  }

  // 第二趟：**按「模型 + 渠道（分组）」出卡**（2026-12-12 主人：「同一个模型在三个渠道，
  // 那就显示三个渠道的探测情况」）。
  //
  // 一路改过来的规则，别照旧注释理解：
  //   · 2026-11-24：一个模型只留最便宜那一份 → codex 14 个模型只出 14 张卡；
  //   · 2026-12-12 上半天：按「模型 + 生效倍率」拆 → 同倍率的两个渠道被并成一张；
  //   · 2026-12-12 下午**定稿**：按「模型 + 分组」拆 —— 一个分组就是一个渠道，
  //     卡片上那条健康条是**这个渠道自己**的探测结果（后端按 (分组, 模型) 贴，
  //     见 model_plaza_channel_health_attach.go:30）。按倍率拆会把「两个渠道同价」
  //     并成一张卡，那一张卡只能显示其中一条渠道的探测，主人要的是每个渠道各一条。
  const result = new Map<PlazaVendor, PlazaVendorModel[]>()
  for (const [vendor, byName] of occurrences) {
    const rows: PlazaVendorModel[] = []
    for (const list of byName.values()) {
      const byGroup = new Map<number, ModelOccurrence>()
      for (const item of list) {
        // 同一个分组里出现两条同名模型是脏数据：留先出现的那条即可。
        if (!byGroup.has(item.group.id)) byGroup.set(item.group.id, item)
      }
      for (const best of byGroup.values()) {
        rows.push({
          vendor,
          model: best.model,
          group: best.group,
          rate: best.rate,
          // 胶囊列的是**这个模型能用的全部分组**（含别的渠道），所以传整份 list 而不是本组。
          altGroups: chipsFor(best.model, list)
        })
      }
    }
    // 先按「倍率升序 + 分组 id」排一遍，再过「发布时间降序」的稳定排序：
    // 同一个模型的几张卡按「便宜 → 贵」挨在一起，模型之间仍按版本号由新到旧。
    rows.sort((a, b) => compareRate(a.rate, b.rate) || a.group.id - b.group.id)
    // 顺序：**按发布时间由最近到往后**（主人 2026-12-10 定）。
    // 以前用的是官方价格表那套（token 计费在前 → 官方输出价降序），那一套在 Pro 页
    // 有一个致命问题：官方输出价一改（比如降价），卡片位置就跟着变，同一份数据刷新两次
    // 也可能换位置。现在改成只看模型名里的版本号（modelRelease.ts 的纯函数），
    // 版本号不变 → 位置永远不变，正是主人要的「位置固定」。
    result.set(
      vendor,
      sortByReleaseDesc(rows, (row) => row.model.name)
    )
  }
  return result
}

/**
 * 「生图」页签的模型行（2026-12-10 主人要求单开一个界面）。
 *
 * 与文字模型的两点差别：
 *  1. **收的是被 buildVendorModels 挡掉的那批**（`gpt-image-*` 前缀 或 billing_mode=image）；
 *  2. 不去重到「一个厂商一个模型」—— 生图模型本来就少，按模型名去重即可（同一模型在
 *     多个分组里出现时同样留最便宜的那份，和文字模型一致）。
 *
 * 排序同样按发布时间（版本号）降序 —— 生图模型命名里带 2.5 / 2.6 这种版本，正好能用。
 */
export function buildImageModels(
  groups: readonly ModelPlazaGroup[] | null | undefined
): PlazaVendorModel[] {
  const occurrences = new Map<string, ModelOccurrence[]>()
  for (const group of groups ?? []) {
    for (const model of group?.models ?? []) {
      const name = String(model?.name ?? '').trim()
      if (!name) continue
      if (!isProHiddenModel(model)) continue
      const list = occurrences.get(name) ?? []
      list.push({ group, model, rate: plazaModelRate(model, group) })
      occurrences.set(name, list)
    }
  }

  const rows: PlazaVendorModel[] = []
  for (const list of occurrences.values()) {
    let best = list[0]
    for (const item of list) {
      if (compareRate(item.rate, best.rate) < 0) best = item
    }
    rows.push({
      // 归到具体厂商（gpt-image-* 会落到 codex），只是为了让「备选分组」那排胶囊
      // 还能按厂商口径一致地算；卡片左上角的徽章由视图按厂商名去取。
      vendor: plazaVendorOf(best.model.name),
      model: best.model,
      group: best.group,
      rate: best.rate,
      altGroups: chipsFor(best.model, list),
    })
  }
  return sortByReleaseDesc(rows, (row) => row.model.name)
}
