/**
 * Admin Channel Monitor API endpoints
 * Handles channel monitor (uptime/health) management for administrators
 */

import { apiClient } from '../client'

export type Provider =
  | 'openai'
  | 'anthropic'
  | 'gemini'
  | 'grok'
  | 'antigravity'
  | 'kimi'
  | 'zhipu'
  | 'deepseek'
  | 'minimax'
  | 'opencode_go'
  | 'ollama_cloud'
export type MonitorStatus = 'operational' | 'degraded' | 'failed' | 'error'
/**
 * 探针请求体处理模式（后端 channel_monitor_types.go 的同名常量）。
 *
 * 2026-11-26 新增 `reply`：主人要求「渠道探测只需要回复信息就判定渠道健康」。
 * 它仍然用 adapter 默认请求体（模型名是真的），只是不要求模型答对数学题 ——
 * 上游回 2xx 且有文字就算这条渠道通。
 */
export type BodyOverrideMode = 'off' | 'merge' | 'replace' | 'reply'
export type APIMode = 'chat_completions' | 'responses'
/**
 * probe = LLM 探活（默认）；quota = 仅查关联账号用量（零 LLM 成本）；
 * quota_probe = 探活 + 配额快照挂主模型行。
 */
export type CheckMode = 'probe' | 'quota' | 'quota_probe'

/** 配额快照中的单个用量窗口（与后端 domain.MonitorQuotaTier 一致）。 */
export interface MonitorQuotaTier {
  /** 5h | 7d | 7d-sonnet | 7d-fable | 30d | daily | weekly | total */
  window: string
  /** 同窗口多档时的机器标识（gemini shared/pro/flash、grok requests/tokens、antigravity 模型名） */
  label?: string
  used_percent: number
  used?: number
  limit?: number
  /** RFC3339；空表示无重置时间 */
  reset_at?: string
}

export interface MonitorBalance {
  currency: string
  balance: number
}

/** 归一化配额快照（与后端 domain.MonitorQuotaSnapshot 一致）。 */
export interface MonitorQuotaSnapshot {
  /** usage | cn_quota | cn_balance */
  source: string
  success: boolean
  tiers?: MonitorQuotaTier[]
  balance?: number | null
  balances?: MonitorBalance[]
  currency?: string
  plan_level?: string
  /** 401/403 鉴权失败标记（推导为 failed 状态） */
  credential_invalid?: boolean
  error?: string
  fetched_at: string
}

export interface ChannelMonitor {
  id: number
  name: string
  provider: Provider
  api_mode: APIMode
  endpoint: string
  api_key_masked: string
  /**
   * True when the stored encrypted API key cannot be decrypted (e.g. the
   * encryption key has changed). Admin must re-edit the monitor to provide
   * a fresh key. Backend skips checks for these monitors.
   */
  api_key_decrypt_failed?: boolean
  primary_model: string
  extra_models: string[]
  group_name: string
  sort_order: number
  enabled: boolean
  interval_seconds: number
  /** 每次调度在 interval 基础上 ± [0, jitter] 的随机偏移（秒），0 = 固定间隔 */
  jitter_seconds: number
  last_checked_at: string | null
  created_by: number
  created_at: string
  updated_at: string
  /** Latest status of the primary model (empty when no history yet) */
  primary_status: MonitorStatus | ''
  /** Latest latency of the primary model in ms (null when no history yet) */
  primary_latency_ms: number | null
  /** Primary model 7-day availability percentage (0-100) */
  availability_7d: number
  /** Latest status per extra model (used for hover tooltip) */
  extra_models_status: ExtraModelStatus[]
  /** 请求自定义快照字段（高级设置） */
  template_id: number | null
  extra_headers: Record<string, string>
  body_override_mode: BodyOverrideMode
  body_override: Record<string, unknown> | null
  /** 检测模式：probe（默认）/ quota / quota_probe */
  check_mode: CheckMode
  /** 配额模式关联的账号 ID；探活模式为 null */
  account_id: number | null
  /**
   * 绑定的模型广场分组 ID（**唯一权威来源**）；null = 未绑定。
   *
   * 模型广场 Pro 的卡片靠它 join 出模型与定价明细。未绑定（或绑定的分组已被
   * 删除/停用）时卡片照常渲染，只是没有模型与定价 —— 不会整行消失。
   *
   * 它取代了早期的三级降级猜测（account_id → group_name 同名 → 监控名同名）：
   * 那套猜测在同名分组存在时会稳定认领到已软删的那条，使卡片显示「0 个模型」。
   */
  group_id: number | null
  /** 主模型最近一次配额快照（配额模式；无历史时为 null） */
  latest_quota?: MonitorQuotaSnapshot | null
  /**
   * 每个模型各自的探针配置（列表接口只回配置，**绝不回明文 key**）。
   *
   * 后端字段待实现：缺席时前端按「全部跟随渠道」处理，页面照常渲染 —— 所以这里
   * 是可选字段，不做强制校验，老接口/老数据都能优雅降级。
   */
  model_probes?: ModelProbe[]
  /**
   * 要在「模型广场」卡片上显示健康度的模型名清单（2026-12-10 主人要求）。
   *
   * 空数组（或缺席）= 这个渠道一个模型都不展示；管理员在「模型探针」那张表里逐个打开。
   * 后端老版本没有这个字段时按空数组处理 —— 也就是「不展示」，与后端默认一致。
   */
  plaza_health_models?: string[]
  /**
   * 每个模型的近期健康数据（健康条 / 最近状态 / 延迟 / 成功率）。
   * 同样是可选字段：缺席时展开面板显示「未采集」而不是报错。
   */
  model_health?: ModelHealthItem[]
  /**
   * 平台分类（openai / anthropic / gemini / grok / deepseek / kimi / zhipu / minimax ...）。
   *
   * 主人要的是「创建时先按平台分一个大类，比如 codex、deepseek、Google」，
   * 所以后端单独给了这一列给「按平台分组」用；缺省时前端退回 provider 兜底
   * （provider 的取值跟平台名基本一致，回退不会分错）。
   */
  platform?: string
}

export interface ExtraModelStatus {
  model: string
  status: MonitorStatus | ''
  latency_ms: number | null
}

/**
 * 单个模型的独立探针配置。
 *
 * 语义：
 * - follow_channel = true 时，provider/endpoint/api_key 三个字段**全部忽略**，
 *   直接复用渠道监控自身的配置（后端也不该记住任何专属值）；
 * - follow_channel = false 时才是「专属探针」：这个模型单独打自己的上游，
 *   不影响同渠道的其他模型。
 */
export interface ModelProbe {
  model: string
  /** 跟随渠道时不发（或发渠道值都行，后端以 follow_channel 为准） */
  provider?: Provider
  /** 上游 base URL；跟随渠道时留空 */
  endpoint?: string
  /**
   * 明文 key —— **只在保存时上行**，任何列表/详情接口都不会返回它。
   * 前端回显只认 api_key_masked。
   */
  api_key?: string
  /** 只读回显用：后端把专属 key 打码后回给前端 */
  api_key_masked?: string
  /** 已存在但无法解密（加密密钥换过），需要主人重新填一次 */
  api_key_decrypt_failed?: boolean
  follow_channel: boolean
  /**
   * 这个模型单独的思考强度（2026-12-11 主人要求）。
   * 空串/未设置 = 跟随渠道（渠道 body_override 里怎么写就怎么发）。
   */
  reasoning_effort?: ReasoningEffort | ''
  /** 这个模型单独的流式设置；空串/未设置 = 跟随渠道。 */
  stream_mode?: StreamMode | ''
  /**
   * 这个模型单独的请求体处理方式（2026-12-11）。
   * 空串 = 跟随渠道；off/merge/replace/reply 与渠道级同义。
   */
  body_override_mode?: BodyOverrideMode | ''
  /** 这个模型单独的请求体 JSON；null/未设置 = 跟随渠道。 */
  body_override?: Record<string, unknown> | null
}

/** 思考强度可选项：与上游 reasoning.effort 取值一致。 */
export type ReasoningEffort = 'minimal' | 'low' | 'medium' | 'high' | 'xhigh'
/** 流式设置：stream = 流式，non_stream = 非流式。 */
export type StreamMode = 'stream' | 'non_stream'

/**
 * PUT /admin/channel-monitors/{id} 里携带的 model_probes 条目。
 *
 * 单独定义成「请求体」类型，是为了让“明文 key 只走保存”这件事在类型上看得见：
 * 所有读取路径用的都是 ModelProbe（key 是 masked），只有这里能带 api_key。
 */
export interface ModelProbePayload extends ModelProbe {
  api_key: string
}

/** 单个模型的健康统计（探针结果聚合；后端字段待实现）。 */
export interface ModelHealthItem {
  model: string
  /** 所属平台；缺席时按渠道平台兜底 */
  provider?: Provider
  status: MonitorStatus | ''
  latency_ms: number | null
  /** 近期成功率百分比 0-100；null = 未采集 */
  success_rate: number | null
  /** 近期样本数；0 = 未采集 */
  sample_count: number
  last_checked_at: string | null
  /** 该模型是否在用专属探针（与 model_probes 互为冗余，方便列表直接渲染） */
  probe_source?: 'channel' | 'custom'
}

export interface ListParams {
  page?: number
  page_size?: number
  provider?: Provider
  enabled?: boolean
  search?: string
}

export interface ListResponse {
  items: ChannelMonitor[]
  total: number
  page: number
  page_size: number
  pages: number
}

export interface CreateParams {
  name: string
  provider: Provider
  api_mode?: APIMode
  /** 探活模式必填（可含路径前缀的 HTTPS base URL）；quota 模式可留空 */
  endpoint: string
  /** 探活模式必填；quota 模式可留空 */
  api_key: string
  /** 缺省 probe；antigravity 仅支持 quota */
  check_mode?: CheckMode
  /** 配额模式必填：数据源账号（provider 需与账号平台一致）。
   * update 语义：>0=换绑，0=解绑（切回 probe 模式时前端发 0 清空存量关联）；
   * create 绝不发 0——后端会把 0 存成 &0 触发外键违约。 */
  account_id?: number | null
  primary_model: string
  extra_models?: string[]
  group_name?: string
  /**
   * 绑定的模型广场分组 ID（模型广场 Pro 卡片的分组归属只认它）。
   *
   * update 语义：>0 = 换绑，0 = 解绑，null/undefined = 不动（与 account_id 同构）。
   * create 语义：>0 = 绑定；null/undefined/0 一律按「不绑定」处理 ——
   * 后端会把 <=0 归一成未绑定，所以这里**不会**像 account_id 那样触发外键违约。
   */
  group_id?: number | null
  sort_order?: number
  enabled?: boolean
  interval_seconds: number
  jitter_seconds?: number
  template_id?: number | null
  extra_headers?: Record<string, string>
  body_override_mode?: BodyOverrideMode
  body_override?: Record<string, unknown> | null
}

// Update request: api_key 空串 = 不修改；clear_template=true 时把 template_id 置空；
// account_id=0 显式解绑关联账号（null = 不动，见 CreateParams 注释）
export type UpdateParams = Partial<CreateParams> & {
  clear_template?: boolean
  /**
   * 广场健康度白名单：**整份覆盖**，不发 = 不动。
   *
   * 开关是在「模型探针」那张表里逐个点的，每次点完把整份清单发上去 ——
   * 用整份覆盖而不是「加一个/删一个」两个接口，前端不用区分新增还是取消。
   */
  plaza_health_models?: string[]
  /**
   * 每模型探针配置（后端字段待实现）。
   *
   * 约定：**整份覆盖**，不是增量合并 —— 发了哪几条就以哪几条为准。
   * 所以前端在弹窗里保存时，是把「渠道上已有的其他模型探针 + 刚改的这一条」一起发，
   * 避免把别的模型的配置顺手抹掉。
   */
  model_probes?: ModelProbePayload[]
}

export interface CheckResult {
  model: string
  status: MonitorStatus
  latency_ms: number | null
  ping_latency_ms: number | null
  message: string
  checked_at: string
  /** 配额模式（quota / quota_probe 主模型行）附带的配额快照 */
  quota?: MonitorQuotaSnapshot | null
}

export interface RunNowResponse {
  results: CheckResult[]
}

export interface HistoryItem {
  id: number
  model: string
  status: MonitorStatus
  latency_ms: number | null
  ping_latency_ms: number | null
  message: string
  checked_at: string
  /** 配额快照（配额模式行；探活行为空） */
  quota?: MonitorQuotaSnapshot | null
}

export interface HistoryParams {
  model?: string
  limit?: number
}

export interface HistoryResponse {
  items: HistoryItem[]
}

/** 「清除数据」返回的各表实际删除行数。 */
export interface ClearHistoryResponse {
  deleted_history: number
  deleted_rollups: number
}

/**
 * List channel monitors with pagination and filters
 */
export async function list(
  params: ListParams = {},
  options?: { signal?: AbortSignal }
): Promise<ListResponse> {
  const { data } = await apiClient.get<ListResponse>('/admin/channel-monitors', {
    params,
    signal: options?.signal,
  })
  return data
}

/**
 * Get a channel monitor by ID
 */
export async function get(id: number): Promise<ChannelMonitor> {
  const { data } = await apiClient.get<ChannelMonitor>(`/admin/channel-monitors/${id}`)
  return data
}

/**
 * V1 主动探测的调优参数（并发/超时/连接保活）。
 * 改动后由 runner 在下一次触发时重读，约 60 秒内生效，无需重启服务。
 */
export interface MonitorTuning {
  worker_concurrency: number
  /** 一条渠道里最多同时探测几个模型（2026-12-11） */
  model_concurrency: number
  response_header_timeout_seconds: number
  idle_conn_timeout_seconds: number
  max_idle_conns_per_host: number
  request_timeout_seconds: number
}

export interface MonitorTuningResponse extends MonitorTuning {
  /** 各项允许范围 [min, max]，由后端下发以保证前后端约束一致。 */
  limits?: Record<string, [number, number]>
  effective_immediately_seconds?: number
}

/** 读取当前生效的探测调优参数。 */
export async function getTuning(): Promise<MonitorTuningResponse> {
  const { data } = await apiClient.get<MonitorTuningResponse>('/admin/channel-monitors/tuning')
  return data
}

/** 保存探测调优参数；越界值会被后端夹到合法范围，返回值是最终生效值。 */
export async function updateTuning(params: Partial<MonitorTuning>): Promise<MonitorTuningResponse> {
  const { data } = await apiClient.put<MonitorTuningResponse>('/admin/channel-monitors/tuning', params)
  return data
}

/**
 * Create a new channel monitor
 */
export async function create(params: CreateParams): Promise<ChannelMonitor> {
  const { data } = await apiClient.post<ChannelMonitor>('/admin/channel-monitors', params)
  return data
}

/**
 * Duplicate a monitor without exposing its stored API key to the browser.
 * Keep the operation key after ambiguous failures so a retry replays the
 * original server-side operation instead of creating another monitor.
 */
const duplicateOperationKeys = new Map<string, string>()

interface DuplicateOperationScope {
  adminID: string
  key: string
}

function getCurrentAdminID(): string | null {
  try {
    const rawUser = globalThis.localStorage?.getItem('auth_user')
    if (!rawUser) return null

    const user: unknown = JSON.parse(rawUser)
    if (typeof user !== 'object' || user === null) return null

    const id = (user as { id?: unknown }).id
    if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) return null
    return String(id)
  } catch {
    return null
  }
}

function duplicateOperationScope(id: number): DuplicateOperationScope | null {
  const adminID = getCurrentAdminID()
  if (!adminID) return null

  return {
    adminID,
    key: `sub2api:admin:channel-monitor-duplicate:${adminID}:${id}`,
  }
}

function getStoredDuplicateOperationKey(storageKey: string): string | null {
  try {
    return globalThis.sessionStorage?.getItem(storageKey) ?? null
  } catch {
    return null
  }
}

function storeDuplicateOperationKey(storageKey: string, key: string | null): void {
  try {
    if (key) globalThis.sessionStorage?.setItem(storageKey, key)
    else globalThis.sessionStorage?.removeItem(storageKey)
  } catch {
    // In-memory retry protection still works when browser storage is unavailable.
  }
}

export async function duplicate(id: number): Promise<ChannelMonitor> {
  const scope = duplicateOperationScope(id)
  let idempotencyKey = scope
    ? duplicateOperationKeys.get(scope.key) ?? getStoredDuplicateOperationKey(scope.key)
    : null
  if (!idempotencyKey) {
    const requestID = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
    idempotencyKey = `channel-monitor-duplicate-${scope?.adminID ?? 'unknown-admin'}-${id}-${requestID}`
  }
  if (scope) {
    duplicateOperationKeys.set(scope.key, idempotencyKey)
    storeDuplicateOperationKey(scope.key, idempotencyKey)
  }

  const { data } = await apiClient.post<ChannelMonitor>(
    `/admin/channel-monitors/${id}/duplicate`,
    undefined,
    { headers: { 'Idempotency-Key': idempotencyKey } }
  )

  if (scope) {
    duplicateOperationKeys.delete(scope.key)
    storeDuplicateOperationKey(scope.key, null)
  }
  return data
}

/**
 * Update an existing channel monitor.
 * api_key field: empty string means "do not modify".
 */
export async function update(id: number, params: UpdateParams): Promise<ChannelMonitor> {
  const { data } = await apiClient.put<ChannelMonitor>(`/admin/channel-monitors/${id}`, params)
  return data
}

/**
 * Delete a channel monitor
 */
export async function del(id: number): Promise<void> {
  await apiClient.delete(`/admin/channel-monitors/${id}`)
}

/**
 * Trigger an immediate manual check for a channel monitor.
 * Returns the latest check results for primary + extra models.
 */
export async function runNow(id: number): Promise<RunNowResponse> {
  const { data } = await apiClient.post<RunNowResponse>(`/admin/channel-monitors/${id}/run`)
  return data
}

/**
 * List historical check results for a monitor.
 */
export async function listHistory(
  id: number,
  params: HistoryParams = {}
): Promise<HistoryResponse> {
  const { data } = await apiClient.get<HistoryResponse>(
    `/admin/channel-monitors/${id}/history`,
    { params }
  )
  return data
}

/**
 * Clear all collected monitoring data for a monitor (probe history + daily rollups).
 * The monitor's own config (endpoint / api_key / interval / enabled) is untouched, so the
 * next probe cycle starts writing fresh data — availability and latency go back to zero.
 */
export async function clearHistory(id: number): Promise<ClearHistoryResponse> {
  const { data } = await apiClient.delete<ClearHistoryResponse>(
    `/admin/channel-monitors/${id}/history`
  )
  return data
}

export const channelMonitorAPI = {
  list,
  get,
  create,
  duplicate,
  update,
  del,
  runNow,
  listHistory,
  clearHistory,
}

export default channelMonitorAPI
