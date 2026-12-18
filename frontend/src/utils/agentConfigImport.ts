/**
 * vibeunion AgentConfig Bundle export (`.acfg` and
 * `agentconfig://import?v=1&bundle=...`).
 *
 * Without an API key the bundle is `trust: "shared"` and credential-free.
 * With an API key it becomes a password-encrypted `trust: "self"` bundle
 * (PBKDF2-SHA256 + AES-256-GCM) so the importer only needs the password and
 * gets a ready-to-use gateway credential after decrypting.
 * https://github.com/vibeunion/agentconfig
 */

export const SUB2API_AGENTCONFIG_PROVIDER = 'sub2api'
export const AGENTCONFIG_LINK_PREFIX = 'agentconfig://import?v=1&bundle='
const SCHEMA = 'agentconfig-bundle'
const VERSION = 1
const SOURCE = 'sub2api'
const PBKDF2_ITERATIONS = 100_000
const MAX_BUNDLE_BYTES = 1_000_000
const MAX_LINK_BUNDLE_CHARS = 20_000
const MAX_MODEL_ID_CHARS = 256

export type AgentConfigLinkErrorCode = 'missing-base-url' | 'missing-password' | 'too-large'

export class AgentConfigLinkError extends Error {
  readonly code: AgentConfigLinkErrorCode

  constructor(code: AgentConfigLinkErrorCode, message: string) {
    super(message)
    this.name = 'AgentConfigLinkError'
    this.code = code
  }
}

export interface AgentConfigExportInput {
  /** API root, e.g. `https://relay.example.com`. Management prefixes are dropped. */
  baseUrl: string
  /** Concrete model IDs offered by this key. Patterns and blanks are dropped. */
  models?: readonly string[]
  /** Key name shown as the bundle label. */
  label?: string
  /** API key to export in the encrypted secret section. */
  apiKey?: string
  /** Password required when exporting an API key. */
  password?: string
  now?: number
}

const fail = (code: AgentConfigLinkErrorCode, message: string): never => {
  throw new AgentConfigLinkError(code, message)
}

const utf8 = (value: string): Uint8Array => new TextEncoder().encode(value)

const bytesToBase64 = (bytes: Uint8Array): string => {
  let binary = ''
  for (const byte of bytes) binary += String.fromCharCode(byte)
  return btoa(binary)
}

const bytesToBase64Url = (bytes: Uint8Array): string =>
  bytesToBase64(bytes).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '')

const isLoopbackHost = (host: string): boolean => {
  const normalized = host.trim().toLowerCase().replace(/^\[|\]$/g, '')
  return (
    normalized === 'localhost' ||
    normalized === '127.0.0.1' ||
    normalized === '::1' ||
    normalized === '0:0:0:0:0:0:0:1'
  )
}

const withScheme = (input: string): string => {
  if (/^https?:\/\//i.test(input)) return input
  const authority = input.split('/')[0] ?? ''
  const host = authority.startsWith('[')
    ? authority.slice(1, Math.max(authority.indexOf(']'), 1))
    : (authority.split(':')[0] ?? '')
  return `${isLoopbackHost(host) ? 'http' : 'https'}://${input}`
}

/** OpenAI-compatible gateway root: `{origin}/v1`. */
export function agentConfigGatewayEndpoint(baseUrl: string): string {
  const trimmed = baseUrl.trim()
  if (!trimmed) fail('missing-base-url', 'Gateway address is missing')
  const stripped = withScheme(trimmed)
    .replace(/\/+$/, '')
    .replace(/\/v0\/management$/i, '')
    .replace(/\/manage$/i, '')
    .replace(/\/v1$/i, '')
    .replace(/\/+$/, '')
  const url = (() => {
    try {
      return new URL(stripped)
    } catch {
      return fail('missing-base-url', 'Gateway address is missing')
    }
  })()
  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    fail('missing-base-url', 'Gateway address is missing')
  }
  url.hash = ''
  url.search = ''
  const path = url.pathname.replace(/\/+$/, '')
  url.pathname = `${path}/v1`
  return url.toString().replace(/\/+$/, '')
}

/** Concrete model ids only. Patterns (`claude-*`) are not model ids. */
export function collectAgentConfigModelIds(models: readonly string[] | undefined): string[] {
  const seen = new Set<string>()
  const ids: string[] = []
  for (const raw of models ?? []) {
    const id = raw.trim()
    if (!id || id.length > MAX_MODEL_ID_CHARS || /[*?\s]/.test(id)) continue
    if (seen.has(id)) continue
    seen.add(id)
    ids.push(id)
  }
  return ids
}

interface EncryptedPayload {
  alg: string
  iterations?: number
  salt?: string
  iv?: string
  ct: string
}

async function encryptSecret(plaintext: string, password: string): Promise<EncryptedPayload> {
  const salt = crypto.getRandomValues(new Uint8Array(16))
  const iv = crypto.getRandomValues(new Uint8Array(12))
  const material = await crypto.subtle.importKey(
    'raw',
    utf8(password),
    'PBKDF2',
    false,
    ['deriveKey']
  )
  const key = await crypto.subtle.deriveKey(
    { name: 'PBKDF2', salt, iterations: PBKDF2_ITERATIONS, hash: 'SHA-256' },
    material,
    { name: 'AES-GCM', length: 256 },
    false,
    ['encrypt']
  )
  const ciphertext = new Uint8Array(
    await crypto.subtle.encrypt({ name: 'AES-GCM', iv }, key, utf8(plaintext))
  )
  return {
    alg: 'PBKDF2-SHA256-AES-256-GCM',
    iterations: PBKDF2_ITERATIONS,
    salt: bytesToBase64(salt),
    iv: bytesToBase64(iv),
    ct: bytesToBase64(ciphertext)
  }
}

/** Build the `.acfg` JSON envelope. */
export async function buildAgentConfigBundle(input: AgentConfigExportInput): Promise<string> {
  const endpoint = agentConfigGatewayEndpoint(input.baseUrl)
  const modelIds = collectAgentConfigModelIds(input.models)
  const label = (input.label?.trim() || 'Sub2API').slice(0, 80)
  const apiKey = input.apiKey?.trim() ?? ''
  const secrets: Record<string, { apiKey: string }> = {}
  if (apiKey) {
    if (!input.password) fail('missing-password', 'A password is required to export an API key')
    secrets[SUB2API_AGENTCONFIG_PROVIDER] = { apiKey }
  }
  const secret = {
    endpoints: { [SUB2API_AGENTCONFIG_PROVIDER]: endpoint },
    customPrompts: {},
    providerHints: [{ provider: SUB2API_AGENTCONFIG_PROVIDER, baseUrl: endpoint }],
    secrets
  }
  const secretJson = JSON.stringify(secret)
  const payload = apiKey
    ? await encryptSecret(secretJson, input.password as string)
    : { alg: 'none', ct: bytesToBase64(utf8(secretJson)) }
  const pub = modelIds.length
    ? { models: modelIds.map((id) => ({ provider: SUB2API_AGENTCONFIG_PROVIDER, id })) }
    : {}
  const bundle = {
    schema: SCHEMA,
    v: VERSION,
    created: input.now ?? Date.now(),
    label,
    src: SOURCE,
    trust: apiKey ? ('self' as const) : ('shared' as const),
    capabilities: modelIds.length ? ['models'] : [],
    payload,
    pub
  }
  const json = JSON.stringify(bundle)
  if (utf8(json).byteLength > MAX_BUNDLE_BYTES) fail('too-large', 'Bundle exceeds 1,000,000 bytes')
  return json
}

/** `agentconfig://import?v=1&bundle=...` ready to paste into a vibeunion importer. */
export async function buildAgentConfigImportUrl(input: AgentConfigExportInput): Promise<string> {
  const json = await buildAgentConfigBundle(input)
  const encoded = bytesToBase64Url(utf8(json))
  if (encoded.length > MAX_LINK_BUNDLE_CHARS) {
    fail('too-large', 'Bundle is too large for an agentconfig deep link')
  }
  return `${AGENTCONFIG_LINK_PREFIX}${encoded}`
}
