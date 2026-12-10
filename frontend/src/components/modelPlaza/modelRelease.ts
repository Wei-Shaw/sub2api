/**
 * 模型卡片的固定排序：按「发布时间由最近到往后」（2026-12-10 主人要求）。
 *
 * 主人原话：
 *   「模型卡片的位置需要固定，顺序以模型发布的时间由最近到往后依次排序」
 *
 * 两个硬约束，决定了这里只能这么写：
 *  1. **位置必须固定**：同一份数据刷新十次，卡片不能换位置。所以排序键必须是**模型名自身**
 *     推出来的（纯函数），不能依赖接口返回顺序、也不能用「谁样本多」这种会变的东西 ——
 *     自动刷新每 30 秒跑一次，用会变的键排出来的顺序会一直跳。
 *  2. **平台里没有「发布时间」这个字段**（已确认：`backend/data/model_pricing.json` 只有价格
 *     与能力位，`groups[].models` 只有名字、定价、倍率，数据库里也没有 released_at）。
 *     想让卡片按发布日期排，只有两条路：手工维护一张「日期表」，或者从模型名里读版本号。
 *
 * 这里选第二条 + 预留第一条的入口：
 *  · 先查 `MODEL_RELEASE_OVERRIDES`（手工表，键是模型名的**小写全名**，值是排序权重，
 *    越大越新）。哪天主人说「这个模型要排最前面」，在这里加一行就行，不用改排序逻辑；
 *  · 没登记就读模型名里的版本号：`gpt-6.2-sol` → 6.2、`claude-opus-4-5` → 4.5、
 *    `gemini-4-argon` → 4、`qwen3-max` → 3。版本号越大 = 发布越晚，正好就是主人要的方向；
 *  · 名字里连版本号都没有（`codex-auto-review`、`codex-mini-latest`）→ 权重 0，排在最后。
 *
 * ⚠️ 版本号 ≠ 发布日期，这是**近似**，必须在交付说明里讲清楚：
 *    模型命名里带 `-latest` 的、或同一代里的小改款（`gpt-6.2-sol` vs `gpt-6.2-astra`）
 *    先后无法从名字看出来 —— 那种情况用上面的手工表定序。
 */

/**
 * 手工定序表：`模型名(小写)` → 权重（越大越新）。
 *
 * 留空的理由：现在线上每个模型名都带版本号，自动读版本已经能满足「新的在前」；
 * 一旦出现两个同名不同代的模型、或主人对某个位置有明确要求，在这里加一行即可。
 * 例：`'codex-auto-review': 620` 会让它排到 gpt-6.2 那一代里去。
 */
export const MODEL_RELEASE_OVERRIDES: Readonly<Record<string, number>> = {}

/** 版本号权重：主版本 ×100 + 次版本，方便和手工表同一个量级。 */
const VERSION_MAJOR_WEIGHT = 100

/**
 * 从模型名里读出版本号权重。读不出返回 0（排最后）。
 *
 * 认的写法：
 *  · `gpt-6.2-sol` / `gemini-3.5-flash` / `grok-4.7` —— 带小数点的，直接取；
 *  · `claude-opus-4-5` / `claude-fable-5-2` —— 版本被拆成两段，第二段是 1~2 位数就拼成 4.5；
 *  · `qwen3-max` / `claude-haiku-4-5` —— 数字紧贴字母也认；
 *  · 前面有 `-v`（`deepseek-v4.1-flash`）照样认。
 *
 * 为什么第二段要限「< 20」：`gpt-6.2-20250101` 这种日期后缀不能被当成次版本号，
 * 否则会排出 6.20250101 这种荒唐的权重。
 */
export function modelVersionRank(modelName: string | null | undefined): number {
  const name = String(modelName ?? '')
    .trim()
    .toLowerCase()
  if (!name) return 0

  const override = MODEL_RELEASE_OVERRIDES[name]
  if (typeof override === 'number' && Number.isFinite(override)) return override

  // 第一段：主版本（允许紧贴字母，如 qwen3）
  const major = /(\d+)(?:\.(\d+))?/.exec(name)
  if (!major) return 0
  const majorNum = Number(major[1])
  const minorInline = major[2]
  if (minorInline !== undefined) {
    return majorNum * VERSION_MAJOR_WEIGHT + Number(minorInline)
  }

  // 第二段：被横线拆开的次版本（claude-opus-4-5 → 4.5）
  const rest = name.slice(major.index + major[1].length)
  const split = /^[-_](\d{1,2})(?!\d)/.exec(rest)
  if (split) return majorNum * VERSION_MAJOR_WEIGHT + Number(split[1])

  return majorNum * VERSION_MAJOR_WEIGHT
}

/**
 * 按发布时间（版本权重降序）排一遍，**权重相同保持传入顺序**。
 *
 * 为什么显式比 `index` 而不靠 `Array.prototype.sort` 的稳定性：
 * 稳定排序是 ES2019 才写进标准的，而「同一份数据两次排序结果结构一致」是主人的硬要求
 * （卡片位置要固定）。这里自己带上原始下标，任何引擎都一样。
 */
export function sortByReleaseDesc<T>(
  items: readonly T[],
  nameOf: (item: T) => string
): T[] {
  return items
    .map((item, index) => ({ item, index, rank: modelVersionRank(nameOf(item)) }))
    .sort((a, b) => {
      if (b.rank !== a.rank) return b.rank - a.rank
      return a.index - b.index
    })
    .map((entry) => entry.item)
}
