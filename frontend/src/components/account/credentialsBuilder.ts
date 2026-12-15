import { openAIPlanTypeKey, openAIPlanTypeLabel, openAIPlanTypes } from '@/utils/planType'
import {
  BUILTIN_PLATFORM_CATALOG,
  getProviderMode,
  getProviderProfile,
  type ProviderProtocolRule
} from '@/constants/platformCatalog'

/** Ollama Cloud credits 模式的月度信用额度（USD）：仅接受正有限数，否则返回 null。 */
export function parseOllamaMonthlyCreditUsd(input: string): number | null {
  const value = Number.parseFloat(input)
  return Number.isFinite(value) && value > 0 ? value : null
}

export function applyInterceptWarmup(
  credentials: Record<string, unknown>,
  enabled: boolean,
  mode: 'create' | 'edit'
): void {
  if (enabled) {
    credentials.intercept_warmup_requests = true
  } else if (mode === 'edit') {
    delete credentials.intercept_warmup_requests
  }
}

export const ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY = 'antigravity_project_id'

export function applyAntigravityProjectID(
  credentials: Record<string, unknown>,
  projectId: string,
  mode: 'create' | 'edit'
): void {
  const trimmed = projectId.trim()
  if (trimmed) {
    credentials[ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY] = trimmed
  } else if (mode === 'edit') {
    delete credentials[ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY]
  }
}

// ========== 请求头覆写（API-key 平台 + grok 的 api_key/oauth 账号） ==========

export const HEADER_OVERRIDE_ENABLED_CREDENTIAL_KEY = 'header_override_enabled'
export const HEADER_OVERRIDES_CREDENTIAL_KEY = 'header_overrides'

export interface HeaderOverrideRow {
  name: string
  value: string
}

/** 请求头覆写资格（与后端 IsHeaderOverrideEligible 保持一致） */
export function isHeaderOverrideCapable(platform: string, type: string): boolean {
  if (platform === 'anthropic' || platform === 'openai' || isMultiProtocolApiKeyPlatform(platform)) {
    return type === 'apikey'
  }
  if (platform === 'grok') {
    return type === 'apikey' || type === 'oauth'
  }
  return false
}

/** 禁止覆写的请求头（与后端 headerOverrideBlockedNames 保持一致） */
const HEADER_OVERRIDE_BLOCKED_NAMES = new Set([
  'host',
  'content-length',
  'content-type',
  'transfer-encoding',
  'connection',
  'keep-alive',
  'proxy-authenticate',
  'proxy-authorization',
  'proxy-connection',
  'te',
  'trailer',
  'upgrade',
  'authorization',
  'x-api-key',
  'x-goog-api-key',
  'cookie',
  'accept-encoding',
  'sec-websocket-key',
  'sec-websocket-version',
  'sec-websocket-extensions',
  'sec-websocket-protocol',
  'sec-websocket-accept',
  'session_id',
  'conversation_id',
  'x-codex-turn-state',
  'x-codex-turn-metadata',
  'chatgpt-account-id',
  'x-claude-code-session-id',
  'x-client-request-id',
  'x-grok-conv-id'
])

/** RFC 7230 token：合法的 HTTP header 名称字符集 */
const HEADER_NAME_PATTERN = /^[!#$%&'*+\-.^_`|~0-9A-Za-z]+$/

function isValidHeaderOverrideName(name: string): boolean {
  return HEADER_NAME_PATTERN.test(name)
}

/** 与后端 maxHeaderOverride* 常量保持一致 */
const HEADER_OVERRIDE_MAX_ENTRIES = 64
const HEADER_OVERRIDE_MAX_NAME_LENGTH = 200
const HEADER_OVERRIDE_MAX_VALUE_LENGTH = 8192

/** header value 不允许包含控制字符（与后端 httpguts.ValidHeaderFieldValue 对齐） */
// eslint-disable-next-line no-control-regex
const HEADER_VALUE_INVALID_PATTERN = /[\x00-\x08\x0a-\x1f\x7f]/

/** 长度限制按 UTF-8 字节计（与后端 Go len() 对齐，避免多字节值前端放行后端 400） */
const HEADER_TEXT_ENCODER = new TextEncoder()
function utf8ByteLength(value: string): number {
  return HEADER_TEXT_ENCODER.encode(value).length
}

// ---------- 请求头覆写变量（与后端 account_header_override_vars.go 保持一致） ----------

/** 可用变量名：转发时替换为本次请求的网关身份，仅 api_key 账号解析 */
export const HEADER_OVERRIDE_VARIABLES = ['user_id', 'api_key_id', 'group_id', 'request_id'] as const
export type HeaderOverrideVariable = (typeof HEADER_OVERRIDE_VARIABLES)[number]

const HEADER_OVERRIDE_VARIABLE_OPEN = '{{'
const HEADER_OVERRIDE_VARIABLE_CLOSE = '}}'
const HEADER_OVERRIDE_VARIABLE_SET: ReadonlySet<string> = new Set(HEADER_OVERRIDE_VARIABLES)

/** 变量在覆写值中的写法。花括号会被 vue-i18n 当作插值解析，因此只在代码里拼接。 */
export function headerOverrideVariableToken(name: HeaderOverrideVariable): string {
  return `${HEADER_OVERRIDE_VARIABLE_OPEN}${name}${HEADER_OVERRIDE_VARIABLE_CLOSE}`
}

/** 插入变量时建议的请求头名（值留给管理员按上游约定修改） */
export const HEADER_OVERRIDE_VARIABLE_SUGGESTED_NAMES: Record<HeaderOverrideVariable, string> = {
  user_id: 'x-gateway-user-id',
  api_key_id: 'x-gateway-api-key-id',
  group_id: 'x-gateway-group-id',
  request_id: 'x-gateway-request-id'
}

export function headerOverrideHasVariable(value: string): boolean {
  return value.includes(HEADER_OVERRIDE_VARIABLE_OPEN)
}

export type HeaderOverrideTemplatePart =
  | { kind: 'literal'; text: string }
  | { kind: 'variable'; name: HeaderOverrideVariable }

/**
 * 解析覆写值模板。任何 "{{" 都必须构成完整且已知的变量（名称两侧允许空白），
 * 否则返回 null —— 与后端保存校验同一规则，拼错的变量名不会被静默当成字面量。
 */
export function parseHeaderOverrideTemplate(value: string): HeaderOverrideTemplatePart[] | null {
  const parts: HeaderOverrideTemplatePart[] = []
  let rest = value
  for (;;) {
    const open = rest.indexOf(HEADER_OVERRIDE_VARIABLE_OPEN)
    if (open < 0) {
      if (rest) parts.push({ kind: 'literal', text: rest })
      return parts
    }
    if (open > 0) parts.push({ kind: 'literal', text: rest.slice(0, open) })
    rest = rest.slice(open + HEADER_OVERRIDE_VARIABLE_OPEN.length)
    const close = rest.indexOf(HEADER_OVERRIDE_VARIABLE_CLOSE)
    if (close < 0) return null
    const name = rest.slice(0, close).trim()
    if (!HEADER_OVERRIDE_VARIABLE_SET.has(name)) return null
    parts.push({ kind: 'variable', name: name as HeaderOverrideVariable })
    rest = rest.slice(close + HEADER_OVERRIDE_VARIABLE_CLOSE.length)
  }
}

export type HeaderOverrideRowError =
  | 'invalidName'
  | 'blockedName'
  | 'duplicateName'
  | 'invalidValue'
  | 'invalidVariable'
  | 'variableNotAllowed'

export interface HeaderOverrideValidationOptions {
  /** 账号是否允许使用变量（仅 api_key 账号；OAuth 账号不会把网关身份发给上游） */
  allowVariables?: boolean
}

/**
 * 逐行校验，返回与 rows 等长的错误数组（无错误为 null）。
 * 名称为空但值非空 / 名称非法 → invalidName；禁止覆写 → blockedName；
 * 大小写不敏感重名 → duplicateName（后出现的行）；值含控制字符或超长 → invalidValue；
 * 变量写法或变量名不对 → invalidVariable；账号类型不支持变量 → variableNotAllowed。
 */
export function getHeaderOverrideRowErrors(
  rows: HeaderOverrideRow[],
  options: HeaderOverrideValidationOptions = {}
): Array<HeaderOverrideRowError | null> {
  const allowVariables = options.allowVariables ?? true
  const seen = new Set<string>()
  return rows.map((row) => {
    const name = row.name.trim()
    const value = row.value.trim()
    if (!name) return value ? 'invalidName' : null
    if (!isValidHeaderOverrideName(name) || name.length > HEADER_OVERRIDE_MAX_NAME_LENGTH) {
      return 'invalidName'
    }
    const lower = name.toLowerCase()
    if (HEADER_OVERRIDE_BLOCKED_NAMES.has(lower)) return 'blockedName'
    if (seen.has(lower)) return 'duplicateName'
    seen.add(lower)
    if (
      HEADER_VALUE_INVALID_PATTERN.test(value) ||
      utf8ByteLength(value) > HEADER_OVERRIDE_MAX_VALUE_LENGTH
    ) {
      return 'invalidValue'
    }
    if (headerOverrideHasVariable(value)) {
      if (!allowVariables) return 'variableNotAllowed'
      if (parseHeaderOverrideTemplate(value) === null) return 'invalidVariable'
    }
    return null
  })
}

/** 校验请求头覆写行，返回首个错误的 i18n key（无错误返回 null）。 */
export function validateHeaderOverrideRows(
  rows: HeaderOverrideRow[],
  options: HeaderOverrideValidationOptions = {}
): HeaderOverrideRowError | 'tooManyEntries' | null {
  const firstError = getHeaderOverrideRowErrors(rows, options).find((error) => error !== null)
  if (firstError) return firstError
  const named = rows.filter((row) => row.name.trim()).length
  if (named > HEADER_OVERRIDE_MAX_ENTRIES) return 'tooManyEntries'
  return null
}

/** 行数组 → credentials 存储对象（名称小写化，丢弃空行） */
export function buildHeaderOverridesObject(rows: HeaderOverrideRow[]): Record<string, string> {
  const result: Record<string, string> = {}
  for (const row of rows) {
    const name = row.name.trim().toLowerCase()
    if (!name) continue
    result[name] = row.value.trim()
  }
  return result
}

/** credentials 存储对象 → 行数组（按名称排序保证稳定展示） */
export function splitHeaderOverridesObject(record: unknown): HeaderOverrideRow[] {
  if (!record || typeof record !== 'object' || Array.isArray(record)) return []
  return Object.entries(record as Record<string, unknown>)
    .filter(([, value]) => typeof value === 'string')
    .map(([name, value]) => ({ name, value: value as string }))
    .sort((a, b) => a.name.localeCompare(b.name))
}

/**
 * 解析粘贴的 JSON 文本为请求头覆写行。
 * 仅接受扁平 JSON 对象；值允许 string/number/boolean（统一转字符串），
 * 其余类型或非对象输入返回 null 表示格式非法。键为空白的条目直接丢弃。
 */
export function parseHeaderOverridesJson(text: string): HeaderOverrideRow[] | null {
  let parsed: unknown
  try {
    parsed = JSON.parse(text)
  } catch {
    return null
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null
  const rows: HeaderOverrideRow[] = []
  for (const [rawName, rawValue] of Object.entries(parsed as Record<string, unknown>)) {
    const name = rawName.trim()
    if (!name) continue
    if (
      typeof rawValue !== 'string' &&
      typeof rawValue !== 'number' &&
      typeof rawValue !== 'boolean'
    ) {
      return null
    }
    rows.push({ name, value: String(rawValue).trim() })
  }
  return rows.sort((a, b) => a.name.localeCompare(b.name))
}

/** 请求头覆写行 → 便于迁移/备份的 JSON 文本（跳过名称为空的占位行） */
export function serializeHeaderOverrideRows(rows: HeaderOverrideRow[]): string {
  const record: Record<string, string> = {}
  for (const row of rows) {
    const name = row.name.trim()
    if (!name) continue
    record[name] = row.value.trim()
  }
  return JSON.stringify(record, null, 2)
}

// ========== Grok 自定义转发地址（base_url 仅改写转发端点，凭证生命周期不受影响） ==========

/** OAuth 账号建号/刷新默认写入的 CLI 网关 host——只有它视同"未定制"。 */
const GROK_DEFAULT_GATEWAY_HOST = 'cli-chat-proxy.grok.com'

/**
 * 判断 Grok 账号存储的 base_url 是否为主动指定的上游端点。
 * 运营方可在官方 API / 区域 API / 第三方转发地址之间手动切换（应对单端点
 * 不可用），这些值都必须回显（开关开启 + 显示地址）。仅默认 CLI 网关
 * （建号/刷新自动写入）、空值与无法解析的值视为"未定制"（与后端
 * GetGrokBaseURL 的回落语义对齐），用于 OAuth 账号编辑时决定开关初始状态。
 */
export function isCustomGrokBaseUrl(value: unknown): boolean {
  if (typeof value !== 'string') return false
  const trimmed = value.trim()
  if (!trimmed) return false
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return false
  }
  return parsed.hostname.toLowerCase() !== GROK_DEFAULT_GATEWAY_HOST
}

export interface GrokBaseUrlPreset {
  /** i18n 子键：admin.accounts.grokCustomBaseUrl.presets.<labelKey> */
  labelKey?: 'cli' | 'official'
  /** 字面标签（如区域标识 us-east-1），专有名词不参与 i18n */
  label?: string
  url: string
}

/**
 * Grok 快捷端点（仅供快速填充，输入框仍可自由填写任意转发地址）。
 * 官方端点偶发不可用时，运营方靠这组预设在端点间手动切换。
 */
export const GROK_BASE_URL_PRESETS: GrokBaseUrlPreset[] = [
  { labelKey: 'cli', url: 'https://cli-chat-proxy.grok.com/v1' },
  { labelKey: 'official', url: 'https://api.x.ai/v1' },
  { label: 'us-east-1', url: 'https://us-east-1.api.x.ai/v1' },
  { label: 'us-west-2', url: 'https://us-west-2.api.x.ai/v1' },
  { label: 'eu-west-1', url: 'https://eu-west-1.api.x.ai/v1' }
]

// ========== 多协议 API Key 供应商（国产厂商与聚合平台） ==========
// 默认端点、原生协议能力与内置分流规则来自平台清单（constants/platformCatalog，
// 即后端 ProviderProfile），新登记的供应商无需在此补充。
// 账号类型（account_mode，如 payg 按量付费 / coding 编程套餐）决定额度监控方式与
// 默认端点；API 协议（chat_completions / anthropic / responses）决定转发端点与
// 格式，两者正交。同协议请求零转换直通，跨协议组合才走转换链。

export type CnAccountMode = 'payg' | 'coding'
export type OpenCodeAccountMode = 'zen' | 'go'
export type OllamaCloudAccountMode = 'ollama_legacy' | 'ollama_credits'
export type CnProviderPlatform = 'kimi' | 'zhipu' | 'deepseek' | 'minimax'

/** adaptive 按入站协议（或按模型规则）选择原生端点。 */
export type CnApiProtocol = 'adaptive' | 'chat_completions' | 'anthropic' | 'responses'
export type CnNativeApiProtocol = Exclude<CnApiProtocol, 'adaptive'>

const NATIVE_API_PROTOCOLS: CnNativeApiProtocol[] = ['chat_completions', 'anthropic', 'responses']

export function isCNProviderPlatform(platform: string): platform is CnProviderPlatform {
  return platform === 'kimi' || platform === 'zhipu' || platform === 'deepseek' || platform === 'minimax'
}

/** 平台是否为多协议 API Key 供应商（平台清单中带 profile）。 */
export function isMultiProtocolApiKeyPlatform(platform: string): boolean {
  return !!getProviderProfile(platform)
}

/** 供应商在该接入模式下是否提供某协议的原生端点（未知模式按默认模式）。 */
export function providerSupportsProtocol(platform: string, mode: string | undefined, protocol: CnNativeApiProtocol): boolean {
  return !!getProviderMode(platform, mode)?.base_urls[protocol]
}

/** 供应商是否提供原生 Responses 端点（DeepSeek / Kimi / MiniMax / OpenCode 等）。 */
export function cnSupportsNativeResponses(platform: string, mode?: string): boolean {
  return providerSupportsProtocol(platform, mode, 'responses')
}

/** 该接入模式下可直连的原生协议（按 chat_completions、anthropic、responses 顺序）。 */
export function providerNativeProtocols(platform: string, mode?: string): CnNativeApiProtocol[] {
  return NATIVE_API_PROTOCOLS.filter(protocol => providerSupportsProtocol(platform, mode, protocol))
}

/** 供应商按模型名选择上游协议（多模型聚合平台），此时 adaptive 账号携带分流规则。 */
export function providerRoutesByModel(platform: string): boolean {
  return getProviderProfile(platform)?.routing === 'by_model'
}

/** 供应商未显式配置 api_protocol 时的默认协议（与后端 Account.GetAPIProtocol 对齐）。 */
export function defaultProviderApiProtocol(platform: string): CnApiProtocol {
  const configured = getProviderProfile(platform)?.default_api_protocol
  if (
    configured === 'adaptive' ||
    configured === 'chat_completions' ||
    configured === 'anthropic' ||
    configured === 'responses'
  ) {
    return configured
  }
  return providerRoutesByModel(platform) ? 'adaptive' : 'chat_completions'
}

/** 上游模型目录给出每个模型支持的协议；未命中分流规则的模型据此选协议。 */
export function providerHasModelCatalog(platform: string): boolean {
  return getProviderProfile(platform)?.model_catalog === true
}

/** 接入模式的展示名；未知模式原样显示。 */
export function providerModeLabel(mode: string, t: (key: string) => string): string {
  switch (mode) {
    case 'payg':
      return t('admin.accounts.cnProviders.accountMode.payg')
    case 'coding':
      return t('admin.accounts.cnProviders.accountMode.coding')
    case 'zen':
      return t('admin.accounts.opencodeGo.accountMode.zen')
    case 'go':
      return t('admin.accounts.opencodeGo.accountMode.go')
    case 'ollama_legacy':
      return t('admin.accounts.ollamaCloud.accountMode.legacy')
    case 'ollama_credits':
      return t('admin.accounts.ollamaCloud.accountMode.credits')
    default:
      return mode
  }
}

/** 供应商的接入模式，默认模式在前。 */
export function providerAccountModes(platform: string): string[] {
  return getProviderProfile(platform)?.modes.map(item => item.mode) ?? []
}

/** 规范化接入模式：不在该供应商模式列表中的值回落默认模式。 */
export function resolveProviderAccountMode(platform: string, value: unknown): string {
  const profile = getProviderProfile(platform)
  if (!profile) return typeof value === 'string' ? value : ''
  if (typeof value === 'string' && profile.modes.some(item => item.mode === value)) return value
  return profile.default_mode
}

function builtinModeBaseUrl(platform: string, mode: string, protocol: CnNativeApiProtocol): string {
  const profile = BUILTIN_PLATFORM_CATALOG.platforms.find(spec => spec.id === platform)?.multi_protocol
  return profile?.modes.find(item => item.mode === mode)?.base_urls[protocol] ?? ''
}

export const OPENCODE_GO_BASE_URL = builtinModeBaseUrl('opencode_go', 'go', 'chat_completions')
export const OPENCODE_GO_ANTHROPIC_BASE_URL = builtinModeBaseUrl('opencode_go', 'go', 'anthropic')
export const OPENCODE_ZEN_BASE_URL = builtinModeBaseUrl('opencode_go', 'zen', 'chat_completions')
export const OPENCODE_ZEN_ANTHROPIC_BASE_URL = builtinModeBaseUrl('opencode_go', 'zen', 'anthropic')

// Ollama Cloud 默认端点（平台清单，与后端 provider profile 同源）。anthropic 档不带 /v1：
// 后端按协议拼接 /v1/messages。
export const OLLAMA_BASE_URL = builtinModeBaseUrl('ollama_cloud', 'ollama_legacy', 'chat_completions')
export const OLLAMA_ANTHROPIC_BASE_URL = builtinModeBaseUrl('ollama_cloud', 'ollama_legacy', 'anthropic')

export function isOpenCodeGoPlatform(platform: string): boolean {
  return platform === 'opencode_go'
}

export const OPENCODE_GO_PROTOCOL_RULES_KEY = 'protocol_rules'

export interface OpenCodeGoProtocolRule {
  pattern: string
  /** 首选协议：入站协议不在模型支持的协议中时使用。 */
  protocol: CnNativeApiProtocol
  /** 模型同时支持的其他协议（不含 protocol）；入站协议在其中时同协议直通，免去协议转换。 */
  extraProtocols?: CnNativeApiProtocol[]
}

function isNativeOpenCodeGoProtocol(value: unknown): value is CnNativeApiProtocol {
  return value === 'chat_completions' || value === 'anthropic' || value === 'responses'
}

/** 从 protocols 列表中取出首选协议以外的原生协议（去重、保持顺序）。 */
function extraRuleProtocols(protocol: CnNativeApiProtocol, protocols: unknown): CnNativeApiProtocol[] {
  if (!Array.isArray(protocols)) return []
  const extra: CnNativeApiProtocol[] = []
  for (const item of protocols) {
    if (isNativeOpenCodeGoProtocol(item) && item !== protocol && !extra.includes(item)) extra.push(item)
  }
  return extra
}

function buildRule(pattern: string, protocol: CnNativeApiProtocol, protocols?: unknown): OpenCodeGoProtocolRule {
  const extra = extraRuleProtocols(protocol, protocols)
  return extra.length > 0 ? { pattern, protocol, extraProtocols: extra } : { pattern, protocol }
}

/** 规则支持的协议集合，首项为首选协议。 */
export function protocolRuleSet(rule: OpenCodeGoProtocolRule): CnNativeApiProtocol[] {
  return [rule.protocol, ...extraRuleProtocols(rule.protocol, rule.extraProtocols)]
}

function normalizeProfileRules(rules: ProviderProtocolRule[] | undefined): OpenCodeGoProtocolRule[] {
  return (rules ?? [])
    .filter(rule => rule.pattern && isNativeOpenCodeGoProtocol(rule.protocol))
    .map(rule => buildRule(rule.pattern, rule.protocol as CnNativeApiProtocol, rule.protocols))
}

function builtinProtocolRules(platform: string, mode: string): OpenCodeGoProtocolRule[] {
  const profile = BUILTIN_PLATFORM_CATALOG.platforms.find(spec => spec.id === platform)?.multi_protocol
  return normalizeProfileRules(profile?.modes.find(item => item.mode === mode)?.protocol_rules)
}

export const DEFAULT_OPENCODE_GO_PROTOCOL_RULES: OpenCodeGoProtocolRule[] = builtinProtocolRules('opencode_go', 'go')
export const DEFAULT_OPENCODE_ZEN_PROTOCOL_RULES: OpenCodeGoProtocolRule[] = builtinProtocolRules('opencode_go', 'zen')

/** 供应商该接入模式的内置分流规则（首条命中生效；未知模式按默认模式）。 */
export function defaultProviderProtocolRules(platform: string, mode?: string): OpenCodeGoProtocolRule[] {
  return normalizeProfileRules(getProviderMode(platform, mode)?.protocol_rules)
}

export function resolveOpenCodeAccountMode(value: unknown): OpenCodeAccountMode {
  return value === 'zen' ? 'zen' : 'go'
}

export function defaultOpenCodeProtocolRules(mode: string = 'go'): OpenCodeGoProtocolRule[] {
  return defaultProviderProtocolRules('opencode_go', mode === 'zen' ? 'zen' : 'go')
}

export function cloneOpenCodeGoProtocolRules(
  rules: OpenCodeGoProtocolRule[] = DEFAULT_OPENCODE_GO_PROTOCOL_RULES
): OpenCodeGoProtocolRule[] {
  return rules.map(rule => buildRule(rule.pattern, rule.protocol, rule.extraProtocols))
}

export function parseOpenCodeGoProtocolRules(raw: unknown): OpenCodeGoProtocolRule[] | null {
  if (raw == null) return null
  if (!Array.isArray(raw)) return cloneOpenCodeGoProtocolRules()
  const rules: OpenCodeGoProtocolRule[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const pattern = typeof (item as { pattern?: unknown }).pattern === 'string'
      ? (item as { pattern: string }).pattern.trim()
      : ''
    const protocols = (item as { protocols?: unknown }).protocols
    let protocol = (item as { protocol?: unknown }).protocol
    // 与后端一致：只给了 protocols 时首项即首选协议。
    if ((protocol == null || protocol === '') && Array.isArray(protocols)) protocol = protocols[0]
    if (!pattern || !isNativeOpenCodeGoProtocol(protocol)) continue
    rules.push(buildRule(pattern, protocol, protocols))
  }
  return rules
}

export function applyOpenCodeGoProtocolRules(
  credentials: Record<string, unknown>,
  rules: OpenCodeGoProtocolRule[],
  mode: 'create' | 'edit'
): void {
  const serialized = rules
    .filter(rule => isNativeOpenCodeGoProtocol(rule.protocol))
    .map(rule => {
      const entry: { pattern: string; protocol: CnNativeApiProtocol; protocols?: CnNativeApiProtocol[] } = {
        pattern: rule.pattern.trim().toLowerCase(),
        protocol: rule.protocol
      }
      const protocols = protocolRuleSet(rule)
      if (protocols.length > 1) entry.protocols = protocols
      return entry
    })
    .filter(rule => rule.pattern.length > 0)
  if (serialized.length > 0 || mode === 'edit') {
    credentials[OPENCODE_GO_PROTOCOL_RULES_KEY] = serialized
  }
}

export interface CnBaseUrlPreset {
  mode: CnAccountMode
  protocol: CnApiProtocol
  /** 专有名词，不参与 i18n */
  label: string
  url: string
}

/** 各供应商按账号类型 × API 协议分档的快捷端点（点击快速填充，输入框仍可自由填写）。 */
export const CN_BASE_URL_PRESETS: Record<CnProviderPlatform, CnBaseUrlPreset[]> = {
  kimi: [
    { mode: 'payg', protocol: 'chat_completions', label: 'Moonshot', url: 'https://api.moonshot.cn/v1' },
    { mode: 'payg', protocol: 'anthropic', label: 'Moonshot Anthropic', url: 'https://api.moonshot.cn/anthropic' },
    { mode: 'payg', protocol: 'responses', label: 'Moonshot Responses', url: 'https://api.moonshot.cn/v1' },
    { mode: 'coding', protocol: 'chat_completions', label: 'Kimi For Coding', url: 'https://api.kimi.com/coding/v1' },
    { mode: 'coding', protocol: 'anthropic', label: 'Kimi Coding Anthropic', url: 'https://api.kimi.com/coding' },
    { mode: 'coding', protocol: 'responses', label: 'Kimi Coding Responses', url: 'https://api.kimi.com/coding/v1' }
  ],
  zhipu: [
    { mode: 'payg', protocol: 'chat_completions', label: 'GLM PaaS', url: 'https://open.bigmodel.cn/api/paas/v4' },
    { mode: 'payg', protocol: 'anthropic', label: 'GLM Anthropic', url: 'https://open.bigmodel.cn/api/anthropic' },
    { mode: 'coding', protocol: 'chat_completions', label: 'GLM Coding', url: 'https://open.bigmodel.cn/api/coding/paas/v4' },
    { mode: 'coding', protocol: 'anthropic', label: 'GLM Coding Anthropic', url: 'https://open.bigmodel.cn/api/anthropic' }
  ],
  deepseek: [
    { mode: 'payg', protocol: 'chat_completions', label: 'DeepSeek', url: 'https://api.deepseek.com' },
    { mode: 'payg', protocol: 'anthropic', label: 'DeepSeek Anthropic', url: 'https://api.deepseek.com/anthropic' },
    { mode: 'payg', protocol: 'responses', label: 'DeepSeek Responses', url: 'https://api.deepseek.com' }
  ],
  minimax: [
    { mode: 'payg', protocol: 'chat_completions', label: 'MiniMax CN', url: 'https://api.minimaxi.com/v1' },
    { mode: 'payg', protocol: 'anthropic', label: 'MiniMax CN Anthropic', url: 'https://api.minimaxi.com/anthropic' },
    { mode: 'payg', protocol: 'responses', label: 'MiniMax CN Responses', url: 'https://api.minimaxi.com/v1' },
    { mode: 'payg', protocol: 'chat_completions', label: 'MiniMax Intl', url: 'https://api.minimax.io/v1' },
    { mode: 'payg', protocol: 'anthropic', label: 'MiniMax Intl Anthropic', url: 'https://api.minimax.io/anthropic' },
    { mode: 'payg', protocol: 'responses', label: 'MiniMax Intl Responses', url: 'https://api.minimax.io/v1' },
    { mode: 'coding', protocol: 'chat_completions', label: 'MiniMax Coding CN', url: 'https://api.minimaxi.com/v1' },
    { mode: 'coding', protocol: 'anthropic', label: 'MiniMax Coding CN Anthropic', url: 'https://api.minimaxi.com/anthropic' },
    { mode: 'coding', protocol: 'responses', label: 'MiniMax Coding CN Responses', url: 'https://api.minimaxi.com/v1' },
    { mode: 'coding', protocol: 'chat_completions', label: 'MiniMax Coding Intl', url: 'https://api.minimax.io/v1' },
    { mode: 'coding', protocol: 'anthropic', label: 'MiniMax Coding Intl Anthropic', url: 'https://api.minimax.io/anthropic' },
    { mode: 'coding', protocol: 'responses', label: 'MiniMax Coding Intl Responses', url: 'https://api.minimax.io/v1' }
  ]
}

/**
 * 返回指定供应商 + 接入模式 + API 协议的默认 base url（来自平台清单）。
 * 该模式不提供原生 Responses 时回落 Chat Completions 基址；不提供 Anthropic 时为空串。
 */
export function defaultCNBaseUrl(
  platform: string,
  mode: string,
  protocol: CnApiProtocol = 'chat_completions'
): string {
  const baseUrls = getProviderMode(platform, mode)?.base_urls
  if (!baseUrls) return ''
  const chatBaseUrl = baseUrls.chat_completions ?? ''
  switch (protocol) {
    case 'anthropic':
      return baseUrls.anthropic ?? ''
    case 'responses':
      return baseUrls.responses || chatBaseUrl
    default:
      return chatBaseUrl
  }
}

/** 返回自适应模式下各原生协议的默认端点；不提供的协议为空串。 */
export function defaultCNAdaptiveBaseUrls(
  platform: string,
  mode: string
): Record<CnNativeApiProtocol, string> {
  const baseUrls = getProviderMode(platform, mode)?.base_urls ?? {}
  return {
    chat_completions: baseUrls.chat_completions ?? '',
    anthropic: baseUrls.anthropic ?? '',
    responses: baseUrls.responses ?? ''
  }
}

// ===== 国产供应商用量单元格可见性（单一事实源） =====
// CNProviderQuotaCell / CNProviderBalanceCell 与 AccountUsageCell 的占位符判定
// 共用，避免多处复制条件后一处改另一处漏改。

/** 用量单元格可见性判定所需的账号字段。 */
export interface CNUsageCellAccount {
  platform: string
  type: string
  credentials?: Record<string, unknown>
}

// Command Code、Cline 的积分与用量接口只查官方主机上的 API Key 账号（与后端
// commandCodeUsageSupported / clineAccountAPISupported 一致）：自定义中转的 Key 不发往
// 官方接口，后端直接拒绝探测，单元格只会显示一行报错。
const OFFICIAL_ACCOUNT_API_PLATFORMS = ['command_code', 'cline']

function cnUsageCellAccountMode(account: CNUsageCellAccount): string {
  const mode = account.credentials?.account_mode
  return typeof mode === 'string' ? mode : ''
}

/** 与后端 Account.GetAPIProtocol 一致：按模型分流的供应商未指定原生协议时为 adaptive。 */
function accountUsesAdaptiveProtocol(platform: string, mode: string, protocol: unknown): boolean {
  if (protocol === 'adaptive') return true
  if (protocol === 'chat_completions' || protocol === 'anthropic') return false
  if (protocol === 'responses' && cnSupportsNativeResponses(platform, mode)) return false
  return providerRoutesByModel(platform)
}

/**
 * 账号实际使用的 Chat Completions 端点（与后端 Account.GetOpenAIBaseURL 一致）：adaptive
 * 账号优先分协议端点，其次 base_url，都没填时为平台清单的默认端点。
 */
function accountChatBaseUrl(account: CNUsageCellAccount, mode: string): string {
  const credentials = account.credentials
  const baseUrls = credentials?.api_base_urls
  if (baseUrls && typeof baseUrls === 'object' && accountUsesAdaptiveProtocol(account.platform, mode, credentials?.api_protocol)) {
    const chat = (baseUrls as Record<string, unknown>).chat_completions
    if (typeof chat === 'string' && chat.trim()) return chat.trim()
  }
  const baseUrl = credentials?.base_url
  if (typeof baseUrl === 'string' && baseUrl.trim()) return baseUrl.trim()
  return defaultCNBaseUrl(account.platform, mode)
}

/** 官方主机即平台清单默认端点的主机，且必须是 https。 */
function officialAccountAPISupported(account: CNUsageCellAccount, mode: string): boolean {
  if (account.type !== 'apikey') return false
  try {
    const target = new URL(accountChatBaseUrl(account, mode))
    const official = new URL(defaultCNBaseUrl(account.platform, mode))
    return target.protocol === 'https:' && target.hostname === official.hostname
  } catch {
    return false
  }
}

export function cnQuotaCellVisible(account: CNUsageCellAccount): boolean {
  const { platform } = account
  const mode = cnUsageCellAccountMode(account)
  if (platform === 'opencode_go') return mode !== 'zen'
  // Command Code、Cline：订阅窗口与积分由一次探测同时刷新。
  if (OFFICIAL_ACCOUNT_API_PLATFORMS.includes(platform)) return officialAccountAPISupported(account, mode)
  return (platform === 'kimi' || platform === 'zhipu' || platform === 'minimax') && mode === 'coding'
}

export function cnBalanceCellVisible(account: CNUsageCellAccount): boolean {
  const { platform } = account
  const mode = cnUsageCellAccountMode(account)
  if (OFFICIAL_ACCOUNT_API_PLATFORMS.includes(platform)) return officialAccountAPISupported(account, mode)
  return (platform === 'kimi' || platform === 'deepseek') && mode !== 'coding'
}

/**
 * 将请求头覆写写入 credentials。
 * create 模式：关闭时不写入任何字段；edit 模式：关闭时删除字段（全量替换语义）。
 */
export function applyHeaderOverride(
  credentials: Record<string, unknown>,
  enabled: boolean,
  rows: HeaderOverrideRow[],
  mode: 'create' | 'edit'
): void {
  if (enabled) {
    credentials[HEADER_OVERRIDE_ENABLED_CREDENTIAL_KEY] = true
    credentials[HEADER_OVERRIDES_CREDENTIAL_KEY] = buildHeaderOverridesObject(rows)
  } else if (mode === 'edit') {
    delete credentials[HEADER_OVERRIDE_ENABLED_CREDENTIAL_KEY]
    delete credentials[HEADER_OVERRIDES_CREDENTIAL_KEY]
  }
}

// ===== OpenAI plan_type (ChatGPT 订阅档位) 手动覆盖 =====

export interface PlanTypeOption {
  value: string
  label: string
  // 兼容 common/Select.vue 的 SelectOption(含索引签名)
  [key: string]: unknown
}

/**
 * plan_type 值的友好显示标签（ChatGPT 档位命名）。
 * 与 PlatformTypeBadge 共用 openAIPlanTypeLabel，避免两处映射漂移；
 * canonical 值 chatgptpro 显示为 Pro 200，team 显示为 Business。未知值原样返回。
 */
export function planTypeDisplayLabel(value: string): string {
  return openAIPlanTypeLabel(value) || value
}

/**
 * 从凭据里读取 plan_type，仅接受字符串（脏数据 42/true 等一律视为空，
 * 避免被当作合法自定义项保留）。
 */
export function readPlanType(credentials: Record<string, unknown> | undefined | null): string {
  const v = credentials?.plan_type
  return typeof v === 'string' ? v : ''
}

/** Build SKU-preserving choices; aliases replace only the same canonical SKU. */
export function buildPlanTypeOptions(current: string, clearLabel: string): PlanTypeOption[] {
  const cur = (current || '').trim()
  const key = openAIPlanTypeKey(cur)
  const opts: PlanTypeOption[] = [{ value: '', label: clearLabel }]
  for (const preset of openAIPlanTypes) {
    const value = cur && key === openAIPlanTypeKey(preset) ? cur : preset
    opts.push({ value, label: planTypeDisplayLabel(value) })
  }
  if (cur && !opts.some(option => option.value === cur)) {
    opts.push({ value: cur, label: planTypeDisplayLabel(cur) })
  }
  return opts
}

/**
 * 把手动选择的 plan_type 写入凭据：非空则设置，空则删除该键（清空/自动识别）。
 * 直接修改传入对象并返回。
 */
export function applyPlanType(
  credentials: Record<string, unknown>,
  planType: string
): Record<string, unknown> {
  const pt = (planType || '').trim()
  if (pt) {
    credentials.plan_type = pt
  } else {
    delete credentials.plan_type
  }
  return credentials
}

// ========== 账号级客户端身份伪装（API-key 平台，不影响 OAuth 既有收口） ==========

export const CLIENT_IDENTITY_PRESET_CREDENTIAL_KEY = 'client_identity_preset'
export const CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY = 'client_identity_version'
export const CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY = 'client_identity_user_agent'

export type ClientIdentityPreset = '' | 'claude_code' | 'codex_cli' | 'custom'

export interface ClientIdentityConfig {
  preset: ClientIdentityPreset
  version: string
  userAgent: string
}

export type ClientIdentityValidationError =
  | 'invalidClaudeVersion'
  | 'invalidCodexVersion'
  | 'customUserAgentRequired'
  | 'invalidUserAgent'

const CLIENT_IDENTITY_MAX_VERSION_LENGTH = 64
const CLIENT_IDENTITY_MAX_USER_AGENT_LENGTH = 512
const CLAUDE_IDENTITY_VERSION_PATTERN = /^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$/
const CODEX_IDENTITY_VERSION_PATTERN = /^[0-9]+(\.[0-9]+){1,3}(-[0-9A-Za-z.]+)?$/

/** 账号级客户端身份伪装资格（与后端 IsClientIdentitySpoofEligible 保持一致） */
export function isClientIdentitySpoofCapable(platform: string, type: string): boolean {
  if (platform === 'anthropic' || platform === 'openai' || isMultiProtocolApiKeyPlatform(platform)) {
    return type === 'apikey'
  }
  return false
}

/** 按平台返回开启身份伪装时的推荐默认预设 */
export function defaultClientIdentityPresetForPlatform(platform: string): Exclude<ClientIdentityPreset, ''> {
  if (platform === 'openai') {
    return 'codex_cli'
  }
  return 'claude_code'
}

export function createEmptyClientIdentityConfig(): ClientIdentityConfig {
  return {
    preset: '',
    version: '',
    userAgent: ''
  }
}

/**
 * 从 credentials 提取客户端身份伪装配置。
 * 若尚未配置新字段但 OpenAI 账号存在历史 `credentials.user_agent`，自动回显为 custom 模式。
 */
export function extractClientIdentityConfig(
  credentials: unknown,
  platform?: string
): ClientIdentityConfig {
  if (!credentials || typeof credentials !== 'object' || Array.isArray(credentials)) {
    return createEmptyClientIdentityConfig()
  }
  const creds = credentials as Record<string, unknown>
  const rawPreset = typeof creds[CLIENT_IDENTITY_PRESET_CREDENTIAL_KEY] === 'string'
    ? (creds[CLIENT_IDENTITY_PRESET_CREDENTIAL_KEY] as string).trim().toLowerCase()
    : ''
  const rawVersion = typeof creds[CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY] === 'string'
    ? (creds[CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY] as string).trim()
    : ''
  const rawUA = typeof creds[CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY] === 'string'
    ? (creds[CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY] as string).trim()
    : ''

  if (rawPreset === 'claude_code' || rawPreset === 'codex_cli') {
    return {
      preset: rawPreset,
      version: rawVersion,
      userAgent: ''
    }
  }
  if (rawPreset === 'custom') {
    return {
      preset: 'custom',
      version: '',
      userAgent: rawUA
    }
  }

  // 兼容历史 OpenAI 账号手改库留下的 credentials.user_agent
  if (platform === 'openai' && typeof creds.user_agent === 'string' && creds.user_agent.trim()) {
    return {
      preset: 'custom',
      version: '',
      userAgent: creds.user_agent.trim()
    }
  }

  return createEmptyClientIdentityConfig()
}

/** 校验客户端身份伪装配置，返回首个错误的 i18n key（无错误返回 null） */
export function validateClientIdentityConfig(
  config: ClientIdentityConfig
): ClientIdentityValidationError | null {
  const preset = config.preset
  if (!preset) return null

  if (preset === 'claude_code') {
    const version = config.version.trim()
    if (
      version &&
      (utf8ByteLength(version) > CLIENT_IDENTITY_MAX_VERSION_LENGTH ||
        !CLAUDE_IDENTITY_VERSION_PATTERN.test(version))
    ) {
      return 'invalidClaudeVersion'
    }
    return null
  }

  if (preset === 'codex_cli') {
    const version = config.version.trim()
    if (
      version &&
      (utf8ByteLength(version) > CLIENT_IDENTITY_MAX_VERSION_LENGTH ||
        !CODEX_IDENTITY_VERSION_PATTERN.test(version))
    ) {
      return 'invalidCodexVersion'
    }
    return null
  }

  if (preset === 'custom') {
    const ua = config.userAgent.trim()
    if (!ua) return 'customUserAgentRequired'
    if (
      HEADER_VALUE_INVALID_PATTERN.test(ua) ||
      utf8ByteLength(ua) > CLIENT_IDENTITY_MAX_USER_AGENT_LENGTH
    ) {
      return 'invalidUserAgent'
    }
    return null
  }

  return null
}

/** 实时生成当前配置对应的出站 User-Agent 预览文案 */
export function previewClientIdentityUserAgent(config: ClientIdentityConfig): string {
  if (config.preset === 'claude_code') {
    const ver = config.version.trim() || '<auto>'
    return `claude-cli/${ver} (external, cli)`
  }
  if (config.preset === 'codex_cli') {
    const ver = config.version.trim() || '<auto>'
    return `codex_cli_rs/${ver} (Ubuntu 22.4.0; x86_64) xterm-256color`
  }
  if (config.preset === 'custom') {
    return config.userAgent.trim()
  }
  return ''
}

/**
 * 将客户端身份伪装配置写入 credentials。
 * - create：关闭时不写字段；
 * - edit：关闭时删除相关字段（并同步清理旧的 credentials.user_agent，避免关闭后历史值仍生效）；
 * - bulk：关闭时显式写空串以覆盖 JSONB 顶层合并。
 */
export function applyClientIdentity(
  credentials: Record<string, unknown>,
  enabled: boolean,
  config: ClientIdentityConfig,
  mode: 'create' | 'edit' | 'bulk'
): void {
  if (enabled && config.preset) {
    credentials[CLIENT_IDENTITY_PRESET_CREDENTIAL_KEY] = config.preset
    if (config.preset === 'claude_code' || config.preset === 'codex_cli') {
      credentials[CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY] = config.version.trim()
      if (mode === 'bulk') {
        credentials[CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY] = ''
      } else {
        delete credentials[CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY]
      }
    } else if (config.preset === 'custom') {
      credentials[CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY] = config.userAgent.trim()
      if (mode === 'bulk') {
        credentials[CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY] = ''
      } else {
        delete credentials[CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY]
      }
    }
    if (mode === 'edit') {
      delete credentials.user_agent
    } else if (mode === 'bulk') {
      credentials.user_agent = ''
    }
    return
  }

  if (mode === 'edit') {
    delete credentials[CLIENT_IDENTITY_PRESET_CREDENTIAL_KEY]
    delete credentials[CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY]
    delete credentials[CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY]
    delete credentials.user_agent
  } else if (mode === 'bulk') {
    credentials[CLIENT_IDENTITY_PRESET_CREDENTIAL_KEY] = ''
    credentials[CLIENT_IDENTITY_VERSION_CREDENTIAL_KEY] = ''
    credentials[CLIENT_IDENTITY_USER_AGENT_CREDENTIAL_KEY] = ''
    credentials.user_agent = ''
  }
}
