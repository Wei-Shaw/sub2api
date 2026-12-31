import { describe, expect, it } from 'vitest'
import {
  CC_SWITCH_USAGE_SCRIPT,
  GROK_CC_SWITCH_MODEL,
  OPENAI_CC_SWITCH_CODEX_MODEL,
  buildCcSwitchImportDeeplink
} from '@/utils/ccswitchImport'
import type { GroupPlatform } from '@/types'

function paramsFromDeeplink(deeplink: string): URLSearchParams {
  const query = deeplink.split('?')[1] || ''
  return new URLSearchParams(query)
}

describe('ccswitchImport utils', () => {
  it('defaults OpenAI CC Switch imports to the current Codex model', () => {
    expect(OPENAI_CC_SWITCH_CODEX_MODEL).toBe('gpt-6.1-sol')
  })

  it('defaults Grok Build imports to the current Grok model', () => {
    expect(GROK_CC_SWITCH_MODEL).toBe('grok-4.5')
  })

  const baseInput = {
    baseUrl: 'https://api.example.com',
    providerName: 'Sub2API',
    apiKey: 'sk-test',
    usageScript: 'return true'
  }

  it.each([
    ['https://api.example.com', 'https://api.example.com'],
    ['https://api.example.com/', 'https://api.example.com'],
    ['https://api.example.com/v1', 'https://api.example.com/v1'],
    ['https://api.example.com/v1/', 'https://api.example.com/v1']
  ])('keeps Codex imports on the configured endpoint for base URL %s', (baseUrl, endpoint) => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        baseUrl,
        platform: 'openai',
        clientType: 'claude'
      })
    )

    expect(params.get('resource')).toBe('provider')
    expect(params.get('app')).toBe('codex')
    expect(params.get('endpoint')).toBe(endpoint)
    expect(params.get('model')).toBe(OPENAI_CC_SWITCH_CODEX_MODEL)
    expect(atob(params.get('usageScript') || '')).toBe(baseInput.usageScript)
    const payload = JSON.parse(atob(params.get('config') || '')) as { config: string }
    expect(params.get('configFormat')).toBe('json')
    expect(payload.config).toContain(`base_url = "${endpoint}"`)
    expect(payload.config).toContain(`model = "${OPENAI_CC_SWITCH_CODEX_MODEL}"`)
    expect(payload.config.split('[model_providers.')[0]).toContain('web_search = "live"')
    expect(payload.config).toContain('requires_openai_auth = false')
    expect(payload.config).not.toContain('supports_websockets')
    expect(payload.config).toContain('experimental_bearer_token = "sk-test"')
    expect(payload.config).toContain('"x-openai-actor-authorization" = "local-image-extension"')
    // Global feature choices are preserved by CC Switch, not imported per provider.
    expect(payload.config).not.toContain('[features]')
  })

  it('encodes embedded Codex configuration as UTF-8 and escapes TOML strings', () => {
    const apiKey = 'sk-"test\\key'
    const params = paramsFromDeeplink(buildCcSwitchImportDeeplink({
      ...baseInput,
      apiKey,
      baseUrl: 'https://example.com/网关',
      platform: 'openai',
      clientType: 'claude'
    }))
    const bytes = Uint8Array.from(atob(params.get('config') || ''), (char) => char.charCodeAt(0))
    const payload = JSON.parse(new TextDecoder().decode(bytes)) as { config: string }
    expect(payload.config).toContain('base_url = "https://example.com/网关"')
    expect(payload.config).toContain(`experimental_bearer_token = ${JSON.stringify(apiKey)}`)
    expect(params.get('apiKey')).toBe(apiKey)
  })

  it.each([
    'https://api.example.com',
    'https://api.example.com/',
    'https://api.example.com/v1',
    'https://api.example.com/v1/'
  ])('imports Grok Build with one /v1 suffix for base URL %s', (baseUrl) => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        baseUrl,
        platform: 'grok',
        clientType: 'claude'
      })
    )

    expect(params.get('app')).toBe('grokbuild')
    expect(params.get('endpoint')).toBe('https://api.example.com/v1')
    expect(params.get('model')).toBe(GROK_CC_SWITCH_MODEL)
    expect(params.has('config')).toBe(false)
  })

  it.each([
    { platform: 'anthropic' as GroupPlatform, clientType: 'claude' as const, app: 'claude' },
    { platform: 'gemini' as GroupPlatform, clientType: 'gemini' as const, app: 'gemini' }
  ])('does not add a model parameter for $platform imports', ({ platform, clientType, app }) => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        platform,
        clientType
      })
    )

    expect(params.get('app')).toBe(app)
    expect(params.get('endpoint')).toBe(baseInput.baseUrl)
    expect(params.has('model')).toBe(false)
    expect(params.has('config')).toBe(false)
  })

  it('keeps Antigravity imports on the selected client endpoint without a model parameter', () => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        platform: 'antigravity',
        clientType: 'gemini'
      })
    )

    expect(params.get('app')).toBe('gemini')
    expect(params.get('endpoint')).toBe(`${baseInput.baseUrl}/antigravity`)
    expect(params.has('model')).toBe(false)
    expect(params.has('config')).toBe(false)
  })

  it('imports composite keys as Claude Code when Claude Code is chosen', () => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        platform: 'composite',
        clientType: 'claude'
      })
    )

    expect(params.get('app')).toBe('claude')
    expect(params.get('endpoint')).toBe(baseInput.baseUrl)
    expect(params.has('model')).toBe(false)
    expect(params.has('config')).toBe(false)
  })

  it('imports composite keys as Gemini CLI when Gemini CLI is chosen', () => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        platform: 'composite',
        clientType: 'gemini'
      })
    )

    expect(params.get('app')).toBe('gemini')
    expect(params.get('endpoint')).toBe(baseInput.baseUrl)
    expect(params.has('config')).toBe(false)
  })

  it('imports composite keys as Codex over HTTP when Codex is chosen', () => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        baseUrl: 'https://api.example.com/',
        platform: 'composite',
        clientType: 'codex-http'
      })
    )

    expect(params.get('app')).toBe('codex')
    expect(params.get('endpoint')).toBe('https://api.example.com')
    expect(params.get('model')).toBe(OPENAI_CC_SWITCH_CODEX_MODEL)
    const payload = JSON.parse(atob(params.get('config') || '')) as { config: string }
    expect(payload.config).toContain('base_url = "https://api.example.com"')
    expect(payload.config).toContain(`model = "${OPENAI_CC_SWITCH_CODEX_MODEL}"`)
    expect(payload.config).toContain('wire_api = "responses"')
    expect(payload.config).toContain('\nsupports_websockets = false\n')
    expect(payload.config).toContain('experimental_bearer_token = "sk-test"')
  })
})

describe('CC Switch usage script', () => {
  // Mirror CC Switch: decode the imported script, substitute the template vars and evaluate it.
  function importUsage(baseUrl: string, platform: GroupPlatform = 'anthropic') {
    const params = new URL(buildCcSwitchImportDeeplink({
      baseUrl,
      platform,
      clientType: platform === 'gemini' ? 'gemini' : 'claude',
      providerName: 'Sub2API',
      apiKey: 'sk-test',
      usageScript: CC_SWITCH_USAGE_SCRIPT
    })).searchParams
    const script = atob(params.get('usageScript') || '')
      .split('{{baseUrl}}').join(params.get('endpoint') || '')
      .split('{{apiKey}}').join(params.get('apiKey') || '')
    // eslint-disable-next-line no-new-func
    return new Function(`return ${script}`)() as {
      request: { url: string; method: string; headers: Record<string, string> }
      extractor: (response: unknown) => unknown
    }
  }

  it.each([
    'https://api.example.com',
    'https://api.example.com/',
    'https://api.example.com/v1',
    'https://api.example.com/v1/'
  ])('queries exactly one /v1/usage for base URL %s', (baseUrl) => {
    expect(importUsage(baseUrl).request).toMatchObject({
      url: 'https://api.example.com/v1/usage',
      method: 'GET',
      headers: { Authorization: 'Bearer sk-test' }
    })
  })

  it('works against the endpoint every platform import stores', () => {
    for (const platform of ['anthropic', 'openai', 'grok', 'gemini'] as GroupPlatform[]) {
      const { request } = importUsage('https://api.example.com', platform)
      expect(request.url).toBe('https://api.example.com/v1/usage')
    }
  })

  const { extractor } = importUsage('https://api.example.com')

  it('preserves the wallet name, balance and cost without treating the balance as a limit', () => {
    const wallet = extractor({
      planName: '钱包余额', remaining: 0, balance: 4, unit: 'CNY', usage: { total: { cost: 7.5 } }
    })
    expect(wallet).toMatchObject({ isValid: true, planName: '钱包余额', remaining: 0, unit: 'CNY', used: 7.5 })
    expect(wallet).not.toHaveProperty('total')
    expect(extractor({ is_active: true, balance: 4 })).toMatchObject({
      isValid: true, planName: 'Wallet balance', remaining: 4, unit: 'USD'
    })
  })

  it('accepts nested quota fields and preserves an explicit zero ahead of fallbacks', () => {
    const quota = { limit: 50, used: 12, remaining: 38, unit: 'credits' }
    expect(extractor({ quota })).toMatchObject({
      isValid: true, planName: 'API key quota', used: 12, total: 50, remaining: 38, unit: 'credits'
    })
    expect(extractor({ quota, remaining: 0, unit: 'USD' })).toMatchObject({ remaining: 0, unit: 'USD' })
    expect(extractor({ quota: { remaining: 0 }, balance: 10 })).toMatchObject({
      isValid: true, planName: 'API key quota', remaining: 0, unit: 'USD'
    })
  })

  it('derives remaining for a rate-only key and clamps overspend to zero', () => {
    const rate = { window: '5h', limit: 20, used: 8 }
    expect(extractor({ rate_limits: [rate] })).toMatchObject({
      isValid: true, planName: 'Rate limit (5h)', used: 8, total: 20, remaining: 12, unit: 'USD'
    })
    expect(extractor({ rate_limits: [{ ...rate, used: 25 }] })).toMatchObject({ isValid: true, remaining: 0 })
  })

  it('keeps key quota and rate windows separate with their own remaining and reset times', () => {
    const reset = '2026-12-31T09:00:00+08:00'
    const rate_limits = [
      { window: '5h', limit: 20, used: 8, remaining: 10, reset_at: reset },
      { window: '1d', limit: 80, used: 0 },
      { window: '7d', limit: 200, used: 190, remaining: 0 }
    ]
    const windows = [
      { planName: 'Rate limit (5h)', remaining: 10, used: 8, total: 20, extra: expect.stringContaining(reset) },
      { planName: 'Rate limit (1d)', remaining: 80, used: 0, total: 80 },
      { planName: 'Rate limit (7d)', remaining: 0, used: 190, total: 200 }
    ]
    expect(extractor({ rate_limits })).toMatchObject(windows)
    const quota = { limit: 500, used: 70, remaining: 430 }
    expect(extractor({ quota, remaining: 430, rate_limits })).toMatchObject([
      { planName: 'API key quota', remaining: 430, used: 70, total: 500 }, ...windows
    ])
  })

  it('shows an exhausted day alongside the other active subscription windows', () => {
    expect(extractor({
      planName: 'Pro', remaining: 0, isValid: true,
      subscription: {
        daily_limit_usd: 10, daily_usage_usd: 10,
        weekly_limit_usd: 50, weekly_usage_usd: 32,
        monthly_limit_usd: 100, monthly_usage_usd: 0
      }
    })).toMatchObject([
      { isValid: true, planName: 'Pro (daily)', remaining: 0, used: 10, total: 10 },
      { isValid: true, planName: 'Pro (weekly)', remaining: 18, used: 32, total: 50 },
      { isValid: true, planName: 'Pro (monthly)', remaining: 100, used: 0, total: 100 }
    ])
  })

  it('preserves reported subscription availability when window details are missing', () => {
    expect(extractor({ planName: 'Pro', remaining: 0, subscription: { daily_limit_usd: null } }))
      .toMatchObject({ isValid: true, planName: 'Pro', remaining: 0 })
    expect(extractor({ remaining: 0, subscription: { daily_limit_usd: 0, weekly_limit_usd: 50 } }))
      .toMatchObject({ isValid: true, planName: 'Subscription (weekly)', total: 50, remaining: 0 })
  })

  it('labels unlimited subscriptions without showing the negative sentinel as a balance', () => {
    const unlimited = extractor({ planName: 'Pro', remaining: -1, subscription: { daily_usage_usd: 2 } })
    expect(unlimited).toMatchObject({
      isValid: true, planName: 'Pro', used: 2, extra: expect.stringContaining('Unlimited')
    })
    expect(unlimited).not.toHaveProperty('remaining')
  })

  it.each([
    [{ error: { message: 'Invalid key' }, isValid: true, remaining: 9 }, 'Invalid key'],
    [{ error: 'Unavailable' }, 'Unavailable'],
    [{ type: 'error', message: 'Query failed', balance: 2 }, 'Query failed'],
    [{ success: false, invalidMessage: 'Disabled', remaining: 1 }, 'Disabled'],
    [{ isValid: false, balance: 4, message: 'Expired' }, 'Expired'],
    [{ is_active: false, isValid: true, quota: { remaining: 2 }, status: 'disabled' }, 'disabled']
  ])('reports query errors and explicit invalidity for %j', (response, invalidMessage) => {
    expect(extractor(response)).toMatchObject({ isValid: false, invalidMessage })
  })

  it.each([
    null,
    {},
    { rate_limits: [null, { window: '5h', limit: 20 }] },
    { isValid: true, usage: { total: { cost: 2 } } }
  ])('does not invent a balance for an incomplete response %j', (response) => {
    expect(extractor(response)).toMatchObject({ isValid: false, invalidMessage: expect.stringMatching(/\S/) })
  })
})
