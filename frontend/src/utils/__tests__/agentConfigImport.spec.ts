import { describe, expect, test } from 'vitest'
import {
  AGENTCONFIG_LINK_PREFIX,
  AgentConfigLinkError,
  SUB2API_AGENTCONFIG_PROVIDER,
  agentConfigGatewayEndpoint,
  buildAgentConfigBundle,
  buildAgentConfigImportUrl,
  collectAgentConfigModelIds
} from '@/utils/agentConfigImport'

const ROOT = 'https://relay.example.com'

const base64ToBytes = (value: string): Uint8Array => {
  const binary = atob(value)
  const bytes = new Uint8Array(binary.length)
  for (let index = 0; index < binary.length; index += 1) bytes[index] = binary.charCodeAt(index)
  return bytes
}

const base64ToString = (value: string): string => new TextDecoder().decode(base64ToBytes(value))

const base64UrlToString = (value: string): string => {
  const padded = value.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - (value.length % 4)) % 4)
  return base64ToString(padded)
}

describe('agentConfigGatewayEndpoint', () => {
  test('points clients at the OpenAI-compatible root', () => {
    expect(agentConfigGatewayEndpoint(ROOT)).toBe(`${ROOT}/v1`)
    expect(agentConfigGatewayEndpoint(`${ROOT}/v1`)).toBe(`${ROOT}/v1`)
    expect(agentConfigGatewayEndpoint(`${ROOT}/v0/management`)).toBe(`${ROOT}/v1`)
    expect(agentConfigGatewayEndpoint(`${ROOT}/manage`)).toBe(`${ROOT}/v1`)
    expect(agentConfigGatewayEndpoint('relay.example.com')).toBe(`${ROOT}/v1`)
    expect(agentConfigGatewayEndpoint('http://127.0.0.1:8317')).toBe('http://127.0.0.1:8317/v1')
    expect(agentConfigGatewayEndpoint('localhost:8317')).toBe('http://localhost:8317/v1')
  })
})

describe('collectAgentConfigModelIds', () => {
  test('keeps concrete ids and drops patterns', () => {
    expect(collectAgentConfigModelIds([' gpt-5.4 ', 'gpt-5.4', 'claude-*', '', 'kimi k2'])).toEqual(['gpt-5.4'])
  })
})

describe('buildAgentConfigImportUrl', () => {
  test('exports a shared deep link that carries the gateway and models', async () => {
    const link = await buildAgentConfigImportUrl({
      baseUrl: `${ROOT}/v0/management`,
      models: ['gpt-5.4', 'claude-*', 'gpt-5.4'],
      label: 'Desk key',
      now: 1_700_000_000_000
    })

    expect(link.startsWith(AGENTCONFIG_LINK_PREFIX)).toBe(true)
    const url = new URL(link)
    expect(url.protocol).toBe('agentconfig:')
    expect(url.host).toBe('import')
    expect(url.searchParams.get('v')).toBe('1')

    const bundle = JSON.parse(base64UrlToString(url.searchParams.get('bundle') ?? '')) as {
      schema: string
      v: number
      label: string
      src: string
      trust: string
      capabilities: string[]
      created: number
      payload: { alg: string; ct: string }
      pub: { models: { provider: string; id: string }[] }
    }
    expect(bundle).toMatchObject({
      schema: 'agentconfig-bundle',
      v: 1,
      label: 'Desk key',
      src: 'sub2api',
      trust: 'shared',
      capabilities: ['models'],
      created: 1_700_000_000_000
    })
    expect(bundle.payload.alg).toBe('none')
    expect(bundle.pub.models).toEqual([{ provider: SUB2API_AGENTCONFIG_PROVIDER, id: 'gpt-5.4' }])
    expect(JSON.parse(base64ToString(bundle.payload.ct))).toEqual({
      endpoints: { sub2api: `${ROOT}/v1` },
      customPrompts: {},
      providerHints: [{ provider: 'sub2api', baseUrl: `${ROOT}/v1` }],
      secrets: {}
    })
  })

  test('exports an encrypted self bundle carrying the API key', async () => {
    const link = await buildAgentConfigImportUrl({
      baseUrl: ROOT,
      label: 'Desk key',
      apiKey: 'sk-agentconfig-secret',
      password: 'backup-pass',
      models: ['gpt-5.4'],
      now: 1
    })
    const url = new URL(link)
    const bundle = JSON.parse(base64UrlToString(url.searchParams.get('bundle') ?? '')) as {
      trust: string
      payload: { alg: string; iterations: number; salt: string; iv: string; ct: string }
    }
    expect(bundle.trust).toBe('self')
    expect(bundle.payload.alg).toBe('PBKDF2-SHA256-AES-256-GCM')
    expect(bundle.payload.iterations).toBe(100_000)

    const material = await crypto.subtle.importKey(
      'raw',
      new TextEncoder().encode('backup-pass'),
      'PBKDF2',
      false,
      ['deriveKey']
    )
    const key = await crypto.subtle.deriveKey(
      {
        name: 'PBKDF2',
        salt: base64ToBytes(bundle.payload.salt),
        iterations: bundle.payload.iterations,
        hash: 'SHA-256'
      },
      material,
      { name: 'AES-GCM', length: 256 },
      false,
      ['decrypt']
    )
    const plain = await crypto.subtle.decrypt(
      { name: 'AES-GCM', iv: base64ToBytes(bundle.payload.iv) },
      key,
      base64ToBytes(bundle.payload.ct)
    )
    const secret = JSON.parse(new TextDecoder().decode(plain)) as {
      secrets: Record<string, { apiKey: string }>
    }
    expect(secret.secrets[SUB2API_AGENTCONFIG_PROVIDER].apiKey).toBe('sk-agentconfig-secret')
  })

  test('requires a password when including an API key', async () => {
    await expect(
      buildAgentConfigImportUrl({ baseUrl: ROOT, apiKey: 'sk-secret' })
    ).rejects.toMatchObject({ code: 'missing-password' })
  })

  test('exports an .acfg envelope without models', async () => {
    const raw = await buildAgentConfigBundle({ baseUrl: ROOT, label: 'Desk key', now: 1 })
    const bundle = JSON.parse(raw) as { capabilities: string[]; pub: Record<string, unknown> }
    expect(bundle.capabilities).toEqual([])
    expect(bundle.pub).toEqual({})
  })

  test('refuses a link with no gateway', async () => {
    await expect(buildAgentConfigImportUrl({ baseUrl: '   ' })).rejects.toThrow(AgentConfigLinkError)
    await expect(buildAgentConfigImportUrl({ baseUrl: '   ' })).rejects.toMatchObject({
      code: 'missing-base-url'
    })
  })

  test('refuses a deep link over the protocol size cap', async () => {
    const models = Array.from({ length: 800 }, (_, index) => `model-${String(index).padStart(4, '0')}-xxxxxxxx`)
    await expect(buildAgentConfigImportUrl({ baseUrl: ROOT, models })).rejects.toMatchObject({
      code: 'too-large'
    })
  })
})
