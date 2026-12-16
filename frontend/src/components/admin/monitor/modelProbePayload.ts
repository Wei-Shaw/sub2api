import type {
  ChannelMonitor,
  ModelHealthItem,
  ModelProbe,
  ModelProbePayload,
  MonitorStatus,
  Provider,
  UpdateParams,
} from '@/api/admin/channelMonitor'
import { resolveHealthLevel, type ModelHealthLevel } from '@/components/admin/channel/health'

/** 弹窗里用户刚填的那一条。 */
export interface ProbeDraft {
  followChannel: boolean
  provider: Provider
  endpoint: string
  apiKey: string
  /** 这个模型单独的思考强度；空串 = 跟随渠道（2026-12-11） */
  reasoningEffort?: string
  /** 这个模型单独的流式设置；空串 = 跟随渠道 */
  streamMode?: string
  /** 这个模型单独的请求体处理方式；空串 = 跟随渠道（2026-12-11） */
  bodyOverrideMode?: string
  /** 这个模型单独的请求体 JSON；null/undefined = 跟随渠道 */
  bodyOverride?: Record<string, unknown> | null
}

/**
 * 把「渠道上已有的其他模型探针」+「刚改的这一条」合成一次完整的 model_probes 请求体。
 *
 * 为什么不是「只发这一条」：后端约定 model_probes 是**整份覆盖**。只发一条的话，
 * 同渠道里别的模型之前配好的专属探针会被一并抹掉 —— 用户改一个模型，结果坏了三个。
 *
 * 为什么其他模型的 api_key 发空串：列表接口只回打码 key，前端手里根本没有明文，
 * 空串在 UpdateParams 的语义里就是「不改动已存的」（和顶层 api_key 是同一套约定）。
 */
export function buildModelProbesPayload(
  monitor: ChannelMonitor | null,
  model: string,
  draft: ProbeDraft,
): ModelProbePayload[] {
  // 单个模型只是「一次改一个」的特例：拼请求体的活交给多模型版本，
  // 免得两处各写一套、以后只改了这边忘了那边。
  return buildModelProbesFromDrafts(monitor, [{ model, ...draft }])
}

/**
 * 带模型名的草稿：分组下面一行就是一个模型。
 */
export interface ModelProbeDraft extends ProbeDraft {
  model: string
}

/**
 * 一次改多个模型的探针 → 整份 model_probes 请求体（「绑定分组」下面每模型一行用的就是它）。
 *
 * 规则和单模型版本一模一样：
 * 1) 没点到的模型，之前配了专属探针的**原样保留**（key 发空串 = 不改动已存的）；
 * 2) 点到的模型按草稿发：跟随渠道时三个字段一个都不发，避免留下旧专属值的残影。
 */
export function buildModelProbesFromDrafts(
  monitor: ChannelMonitor | null,
  drafts: ModelProbeDraft[],
): ModelProbePayload[] {
  const touched = new Set(drafts.map((draft) => draft.model))
  const others: ModelProbePayload[] = (monitor?.model_probes ?? [])
    .filter((p) => !touched.has(p.model) && !p.follow_channel)
    .map((p) => ({
      model: p.model,
      provider: p.provider,
      endpoint: p.endpoint,
      // 这两个覆盖项必须原样带上（非空才带）：整份覆盖的语义下漏掉它们，
      // 「改 A 模型的探针」会把 B 模型配好的思考强度/流式一起抹掉。
      ...(p.reasoning_effort ? { reasoning_effort: p.reasoning_effort } : {}),
      ...(p.stream_mode ? { stream_mode: p.stream_mode } : {}),
      ...(p.body_override_mode ? { body_override_mode: p.body_override_mode } : {}),
      ...(p.body_override ? { body_override: p.body_override } : {}),
      api_key: '',
      follow_channel: false,
    }))

  // 跟随渠道时三个字段一律不发：后端以 follow_channel 为准，前端也不该留下专属值的残影。
  const self: ModelProbePayload[] = drafts.map((draft) =>
    draft.followChannel
      ? { model: draft.model, follow_channel: true, api_key: '' }
      : {
          model: draft.model,
          provider: draft.provider,
          endpoint: draft.endpoint.trim(),
          // 明文 key 只在这一处出现一次，随 PUT 上行；任何列表接口都不会返回它。
          api_key: draft.apiKey.trim(),
          follow_channel: false,
          // 只在真的选了才发：空串 = 跟随渠道，发过去也只是把默认值写一遍。
          ...(draft.reasoningEffort ? { reasoning_effort: draft.reasoningEffort as ModelProbePayload['reasoning_effort'] } : {}),
          ...(draft.streamMode ? { stream_mode: draft.streamMode as ModelProbePayload['stream_mode'] } : {}),
          // mode 与 body 必须成对发：只发 body 会让后端存下「mode=跟随、body=旧 JSON」的错位组合
          // （2026-12-11 线上问题：切回跟随渠道后探测还在用旧请求体）。
          ...(draft.bodyOverrideMode
            ? {
                body_override_mode: draft.bodyOverrideMode as ModelProbePayload['body_override_mode'],
                ...(draft.bodyOverride ? { body_override: draft.bodyOverride } : {}),
              }
            : {}),
        },
  )

  return [...others, ...self]
}

/**
 * 两份草稿是不是「同一个意思」。
 *
 * 比较前把网址和 key 去掉首尾空白：主人多敲一个空格不算改动，
 * 否则「只是点开看了一眼」的行也会被当成改过，白白往下发一份 payload。
 */
export function isSameProbeDraft(a: ProbeDraft, b: ProbeDraft): boolean {
  return (
    a.followChannel === b.followChannel &&
    a.provider === b.provider &&
    a.endpoint.trim() === b.endpoint.trim() &&
    a.apiKey.trim() === b.apiKey.trim()
  )
}

/**
 * 只挑出用户真的动过的行。
 *
 * 为什么要挑：model_probes 是整份覆盖，一开弹窗就把分组下几十个模型全发一遍，
 * 请求体白白大一圈；更要紧的是「没动过的行」一旦初始化得不对，保存时反而会把
 * 它当成用户的意图写下去。没动过的行交给 buildModelProbesFromDrafts 里那段
 * 「其他模型已有配置原样保留」兜住。
 */
export function changedProbeDrafts(
  entries: { model: string; initial: ProbeDraft; draft: ProbeDraft }[],
): ModelProbeDraft[] {
  return entries
    .filter((entry) => !isSameProbeDraft(entry.initial, entry.draft))
    .map((entry) => ({ model: entry.model, ...entry.draft }))
}

/**
 * 每模型一行那块界面要给父组件交的作业。
 *
 * payload = null 的含义是「这次别动 model_probes」：后端是整份覆盖，
 * 没准备好就发一份空的，等于把渠道上已配好的探针全清掉。
 */
export interface ModelProbeGroupState {
  payload: ModelProbePayload[] | null
  /** 非跟随渠道但没填完的行（存模型名），有值时父组件要拦下保存 */
  invalidModels: string[]
}

/**
 * 模型健康条要的两样东西：四档颜色 + 条上要画多长。
 * why 单独抽出来：面板里原来是一段内联函数，单测根本够不着；
 * 而「没样本时该显示灰虚线还是 0% 飘红」正是最容易被后来人改坏的地方。
 */
export interface ModelHealthBarModel {
  level: ModelHealthLevel
  /** 条上显示的成功率；没样本时给 null，让组件自己显示「—」而不是 0% */
  successRate: number | null
}

/**
 * 这个模型到底有没有采到样本。
 *
 * 为什么单拎出来：后端对「从没探过」的模型回的是 success_rate = 0 + sample_count = 0
 * （不是 null）。只看成功率就会把「未采集」显示成 0.0% / 画成红条，
 * 主人会读成「这个模型全挂了」。所以凡是拿成功率下判断的地方，
 * 一律先过这个函数，以样本数为准。
 */
// 写成类型收窄（health is ...）而不是只回 boolean：调用方过完这一关，
// success_rate 就能直接被 TS 当成 number 用，不必到处写 `!` 或再判一次 null。
export function hasProbeSamples(health: {
  success_rate: number | null
  sample_count: number
}): health is { success_rate: number; sample_count: number } {
  return (
    Number.isFinite(health.sample_count) &&
    health.sample_count > 0 &&
    health.success_rate !== null &&
    Number.isFinite(health.success_rate)
  )
}

/**
 * status + successRate + sampleCount → 健康条档位。
 *
 * 阈值**不在这里定义**，直接调 channel/health.ts 的 resolveHealthLevel，
 * 保证监控页、按平台看渠道、以后的模型广场用的是同一套 95 / 80 标准 ——
 * 否则同一套界面上会出现两种绿。
 *
 * 没有样本（sampleCount <= 0 或 successRate 为 null）一律判 unknown，两个原因：
 * 1) 刚建的渠道 sample_count 是 0、success_rate 是 0，照原样算会被判成 critical，
 *    满屏飘红让人以为全挂了；实际只是「还没探测过」。
 * 2) 即使最近一次探活成功了（status = operational），没有窗口成功率也只说明
 *    「探了一次通了」，谈不上健康度 —— resolveHealthLevel 会把 healthy 和 unknown
 *    取更差的（healthy），于是画出绿条配一个「—」，比灰虚线更误导。
 */
export function toModelHealthBarModel(health: {
  status: MonitorStatus | ''
  success_rate: number | null
  sample_count: number
}): ModelHealthBarModel {
  if (!hasProbeSamples(health)) return { level: 'unknown', successRate: null }
  return {
    level: resolveHealthLevel(health.status, health.success_rate),
    successRate: health.success_rate,
  }
}

/**
 * 「改模型名」要发的请求体（2026-11-26 主人要求：渠道探测里每个模型的模型名要能由管理员改）。
 *
 * 为什么单独抽成纯函数：改名要同时改三处，漏一处就会出问题 ——
 *   1) `primary_model`（改的就是主模型时）或 `extra_models` 里那一项；
 *   2) `model_probes` 里那条同名探针（不改就是一条指向不存在模型的孤儿行，
 *      下次保存渠道时后端会因为「探针模型不在主/扩展模型里」整单报错）；
 *   3) 其他地方一律不动（interval / 模板快照 / 分组绑定都不许被顺手改掉）。
 * 纯函数单测够得着，界面上只负责把结果发出去。
 *
 * ⚠️ 这是**真改名**：改完探测就按新名字请求上游。
 * 上游不认识的名字会一直探不通 —— 弹窗里要把这句话写给管理员看。
 */
export type RenameModelReason = 'empty' | 'same' | 'duplicate' | 'missing'

export type RenameModelResult =
  | { ok: true; payload: UpdateParams }
  | { ok: false; reason: RenameModelReason }

/** 渠道自己声明的模型清单（主模型 + 扩展模型，去掉配额占位符 'quota'）。 */
function declaredModels(monitor: ChannelMonitor | null): string[] {
  const primary = (monitor?.primary_model ?? '').trim()
  const extras = (monitor?.extra_models ?? []).map((m) => (m ?? '').trim())
  return [primary, ...extras].filter((m) => m !== '' && m !== 'quota')
}

/**
 * 把一个模型名改成新名字，产出 PUT 请求体。
 *
 * 只发**真正要改的**字段：
 *   - 改的是主模型 → 发 `primary_model`；
 *   - 改的是扩展模型 → 发整份 `extra_models`（后端是整份覆盖，必须带全）；
 *   - 有条同名探针 → 连 `model_probes` 一起发（同样是整份覆盖，别的模型原样带上，
 *     `api_key` 发空串 = 后端约定「不改动已存的 key」）。
 */
export function buildRenameModelPayload(
  monitor: ChannelMonitor | null,
  oldModel: string,
  nextModel: string,
): RenameModelResult {
  const from = (oldModel ?? '').trim()
  const to = (nextModel ?? '').trim()

  if (to === '') return { ok: false, reason: 'empty' }
  if (to === from) return { ok: false, reason: 'same' }

  const models = declaredModels(monitor)
  if (!models.includes(from)) return { ok: false, reason: 'missing' }
  if (models.includes(to)) return { ok: false, reason: 'duplicate' }

  const payload: UpdateParams = {}
  const primary = (monitor?.primary_model ?? '').trim()
  if (primary === from) {
    payload.primary_model = to
  } else {
    payload.extra_models = (monitor?.extra_models ?? []).map((m) =>
      (m ?? '').trim() === from ? to : m,
    )
  }

  const probes = monitor?.model_probes ?? []
  if (probes.some((probe) => probe.model === from)) {
    payload.model_probes = toProbePayloadRows(probes, from, to)
  }

  return { ok: true, payload }
}

/**
 * 探针行 → 请求体行。`renameFrom → renameTo` 给改名用；删除时传进来的是已过滤的列表。
 *
 * `api_key` 一律发空串：后端约定「空串 = 不改动已存的 key」，
 * 列表接口从来不回明文 key，这里也不可能带出去。
 */
function toProbePayloadRows(
  probes: readonly ModelProbe[],
  renameFrom?: string,
  renameTo?: string,
): ModelProbePayload[] {
  return probes.map<ModelProbePayload>((probe) => ({
    model: renameFrom !== undefined && probe.model === renameFrom ? (renameTo ?? probe.model) : probe.model,
    provider: probe.provider,
    endpoint: probe.endpoint ?? '',
    api_key: '',
    follow_channel: probe.follow_channel,
  }))
}

/** 删除模型会遇到的两种情况（其余都允许）。 */
export type DeleteModelReason = 'missing' | 'primary'

export type DeleteModelResult =
  | { ok: true; payload: UpdateParams }
  | { ok: false; reason: DeleteModelReason }

/**
 * 从渠道里删掉一个模型（2026-11-26 主人：「我要怎么删除对应的模型呢」）。
 *
 * 规则：
 *   · **主模型不能删** —— 后端创建/更新渠道时 primary_model 是必填，删掉它这条渠道就没模型可探了；
 *     真要换，先把别的模型改/设成主模型（或者直接改主模型的名字）。
 *   · 扩展模型可以删：从 extra_models 里去掉这一项，并**把它的专属探针一起删掉**
 *     （留着就是指向不存在模型的孤儿行，下次保存整条渠道会 400）。
 *   · 别的模型、别的探针一个字都不动。
 */
export function buildDeleteModelPayload(
  monitor: ChannelMonitor | null,
  model: string,
): DeleteModelResult {
  const name = (model ?? '').trim()
  const models = declaredModels(monitor)
  if (!models.includes(name)) return { ok: false, reason: 'missing' }

  const primary = (monitor?.primary_model ?? '').trim()
  if (primary === name) return { ok: false, reason: 'primary' }

  const payload: UpdateParams = {
    extra_models: (monitor?.extra_models ?? []).filter((m) => (m ?? '').trim() !== name),
  }

  const probes = monitor?.model_probes ?? []
  if (probes.some((probe) => probe.model === name)) {
    payload.model_probes = toProbePayloadRows(probes.filter((probe) => probe.model !== name))
  }

  return { ok: true, payload }
}

/** 一个渠道自己声明的模型：主模型 + 扩展模型（配额模式的占位符 'quota' 不是模型）。 */
export function listMonitorModels(
  monitor: Pick<ChannelMonitor, 'primary_model' | 'extra_models'>,
): string[] {
  const models = [monitor.primary_model, ...(monitor.extra_models ?? [])]
    .map((model) => (model ?? '').trim())
    .filter((model) => model !== '' && model !== 'quota')
  // 同一个模型同时写在主模型和扩展模型里时只留一行，否则分组下面会出现重复行。
  return [...new Set(models)]
}

/**
 * 「绑定分组」下面那一行要展示的东西：模型名 + 它属于哪个渠道 + 这个弹窗能不能改它。
 *
 * 为什么 editable 不恒为 true：model_probes 是挂在**单个渠道监控**下面的
 * （PUT /admin/channel-monitors/{id}），这个弹窗只能保存当前这个渠道的模型。
 * 分组里别的渠道的模型要是也能在这里改，保存下去只会写进当前渠道 ——
 * 界面上看着改了，其实改错了对象。所以那些行只展示，并写清楚它属于哪个渠道。
 */
export interface GroupModelRow {
  model: string
  /** 拥有这个模型的渠道 id；null = 当前正在编辑（或新建）的这个渠道 */
  channelId: number | null
  channelName: string
  /** true = 这一行的专属探针会跟着当前渠道一起保存 */
  editable: boolean
}

/**
 * 分组下的模型清单 = 分组里每个渠道的模型并起来，再加「当前渠道自己要探的模型」。
 *
 * 为什么还要补 ownModels：新建渠道时它还没出现在列表接口里，只能拿表单里刚填的
 * 主模型 / 扩展模型；编辑时主人也可能刚加了个模型还没保存，不先放进行里
 * 就等于「填了却没地方给它设探针」。
 * 同一个模型挂在多个渠道下时「谁能改」优先 —— 否则渠道列表换个顺序，
 * 同一行的可编辑状态就跟着变，看起来像随机坏的。
 */
export function collectGroupModelRows(
  channels: ChannelMonitor[],
  ownChannelId: number | null,
  ownModels: string[],
  ownChannelName = '',
): GroupModelRow[] {
  const rows = new Map<string, GroupModelRow>()
  const put = (row: GroupModelRow) => {
    const existing = rows.get(row.model)
    if (!existing || (!existing.editable && row.editable)) rows.set(row.model, row)
  }

  for (const channel of channels) {
    const editable = ownChannelId !== null && channel.id === ownChannelId
    for (const model of listMonitorModels(channel)) {
      put({ model, channelId: channel.id, channelName: channel.name, editable })
    }
  }

  for (const model of ownModels.map((m) => m.trim()).filter((m) => m !== '')) {
    put({ model, channelId: ownChannelId, channelName: ownChannelName, editable: true })
  }

  return [...rows.values()]
}

/**
 * 渠道整体成功率 = 该渠道所有模型按「样本数」加权的平均成功率。
 *
 * 为什么不是算术平均：同一条渠道里，「探了 2000 次」的模型和「只探过 3 次」的模型
 * 说话的分量不一样。直接除模型个数，会被那 3 次的偶然结果带偏（挂一次就是 33%），
 * 于是一条整体 99% 的渠道会被一个刚建的模型拉成黄条 —— 主人会以为渠道出事了。
 *
 * 为什么一条样本都没有要返回 null 而不是 0：0 在界面上会被读成「全挂了」，
 * 而真实情况只是「还没探过」。null 一路传给健康条，画出来就是灰虚线 + 「未采集」。
 */
export function weightedSuccessRate(
  items: Array<Pick<ModelHealthItem, 'success_rate' | 'sample_count'>>,
): number | null {
  let weighted = 0
  let samples = 0
  for (const item of items) {
    // 没采到样本（或成功率缺失）的条目跳过：它的 success_rate 不是「实测结果」，
    // 混进加权里就是在编数字 —— 判定复用 hasProbeSamples，三处口径不会跑偏。
    if (!hasProbeSamples(item)) continue
    weighted += item.success_rate * item.sample_count
    samples += item.sample_count
  }
  if (samples === 0) return null
  // 保留 1 位小数：和健康条右侧那行小字的显示口径一致，免得界面出现 98.74999999%
  return Math.round((weighted / samples) * 10) / 10
}

/**
 * 渠道健康行要的「档位 + 成功率」。
 *
 * 档位不在这里定阈值，仍然走 channel/health.ts 的 95 / 80，保证监控页、按平台看渠道、
 * 模型广场看到的是同一种绿；只是渠道级没有「最近一次探测的状态」这一说，
 * 所以状态传空串，让结论完全落在窗口成功率上。
 */
export function toChannelHealthBarModel(
  items: Array<Pick<ModelHealthItem, 'success_rate' | 'sample_count'>>,
): ModelHealthBarModel {
  const successRate = weightedSuccessRate(items)
  if (successRate === null) return { level: 'unknown', successRate: null }
  return { level: resolveHealthLevel('', successRate), successRate }
}
