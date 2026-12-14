/**
 * 分组「逐模型倍率」表单行。
 * multiplier 为空 = 该模型继续使用分组统一倍率 rate_multiplier。
 */
export interface ModelRateMultiplierRow {
  model: string
  multiplier: number | string | null
}

/** 识别模型时需要的渠道字段（结构化最小集，便于单测直接构造） */
export interface ChannelModelSource {
  group_ids?: number[] | null
  restrict_models?: boolean | null
  model_pricing?: { models?: string[] | null }[] | null
}

export interface GroupModelDetection {
  /** 去重并排序后的模型名 */
  models: string[]
  /** 关联到该分组的渠道数量 */
  channelCount: number
  /** 其中开启了「模型限制」(restrict_models) 的渠道数量 */
  restrictedChannelCount: number
}

function isBlank(value: unknown): boolean {
  if (value === null || value === undefined) return true
  if (typeof value === 'string') return value.trim() === ''
  return false
}

function normalizeModelName(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

/** 接口对象 → 可编辑行（按模型名排序，回显顺序稳定） */
export function createModelRateMultiplierRows(
  source?: Record<string, number> | null
): ModelRateMultiplierRow[] {
  if (!source || typeof source !== 'object') return []

  return Object.entries(source)
    .map(([model, multiplier]) => ({ model: normalizeModelName(model), multiplier }))
    .filter(({ model }) => model !== '')
    .sort((left, right) => left.model.localeCompare(right.model))
    .map(({ model, multiplier }) => ({
      model,
      multiplier: Number.isFinite(multiplier) ? multiplier : null
    }))
}

/**
 * 可编辑行 → 接口字段。
 * 跳过空模型名、空倍率（留空 = 用分组统一倍率）以及非法/负数倍率。
 */
export function serializeModelRateMultipliers(
  rows: readonly ModelRateMultiplierRow[]
): Record<string, number> {
  const payload: Record<string, number> = {}

  for (const row of rows ?? []) {
    const model = normalizeModelName(row?.model)
    if (!model || isBlank(row?.multiplier)) continue

    const parsed = Number(row.multiplier)
    if (!Number.isFinite(parsed) || parsed < 0) continue

    payload[model] = parsed
  }

  return payload
}

/** 提交前拦截：返回第一个负数倍率的模型名；没有负数返回 null */
export function findNegativeModelRateMultiplier(
  rows: readonly ModelRateMultiplierRow[]
): string | null {
  for (const row of rows ?? []) {
    if (isBlank(row?.multiplier)) continue
    const parsed = Number(row.multiplier)
    if (Number.isFinite(parsed) && parsed < 0) {
      return normalizeModelName(row?.model) || '?'
    }
  }
  return null
}

/**
 * 从渠道列表里收集该分组支持的模型名。
 * 只统计「渠道的 group_ids 含该分组」且「模型定价里填了模型」的条目。
 */
export function collectGroupModelsFromChannels(
  channels: readonly ChannelModelSource[] | null | undefined,
  groupId: number | null | undefined
): GroupModelDetection {
  const empty: GroupModelDetection = {
    models: [],
    channelCount: 0,
    restrictedChannelCount: 0
  }
  if (typeof groupId !== 'number' || !Number.isFinite(groupId)) return empty
  if (!channels || channels.length === 0) return empty

  const matched = channels.filter((channel) =>
    (channel?.group_ids ?? []).some((id) => id === groupId)
  )
  if (matched.length === 0) return empty

  const models = new Set<string>()
  for (const channel of matched) {
    for (const pricing of channel.model_pricing ?? []) {
      for (const rawModel of pricing?.models ?? []) {
        const model = normalizeModelName(rawModel)
        if (model) models.add(model)
      }
    }
  }

  return {
    models: [...models].sort((left, right) => left.localeCompare(right)),
    channelCount: matched.length,
    restrictedChannelCount: matched.filter((channel) => channel.restrict_models === true)
      .length
  }
}

/**
 * 把识别到的模型补进现有行：只新增缺失的行，已有行（含用户填过的倍率）原样保留。
 * 新行倍率为空 = 继续使用分组统一倍率；比较时忽略大小写与首尾空格。
 */
export function mergeDetectedModelRows(
  rows: readonly ModelRateMultiplierRow[],
  models: readonly string[]
): { rows: ModelRateMultiplierRow[]; added: number } {
  const next = [...(rows ?? [])]
  const existing = new Set(
    next.map((row) => normalizeModelName(row?.model).toLowerCase()).filter(Boolean)
  )

  let added = 0
  for (const rawModel of models ?? []) {
    const model = normalizeModelName(rawModel)
    if (!model) continue

    const key = model.toLowerCase()
    if (existing.has(key)) continue

    existing.add(key)
    next.push({ model, multiplier: null })
    added += 1
  }

  return { rows: next, added }
}
