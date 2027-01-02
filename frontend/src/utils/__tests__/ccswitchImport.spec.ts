import { describe, expect, it } from 'vitest'
import { getCodexDefaultModel } from '@/constants/codexConfig'
import {
  CC_SWITCH_USAGE_SCRIPT,
  buildCcSwitchImportDeeplink
} from '@/utils/ccswitchImport'
import type { GroupPlatform } from '@/types'

function paramsFromDeeplink(deeplink: string): URLSearchParams {
  const query = deeplink.split('?')[1] || ''
  return new URLSearchParams(query)
}

describe('ccswitchImport utils', () => {
  const baseInput = {
    homepage: 'https://example.com',
    baseUrl: 'https://api.example.com',
    providerName: 'Sub2API',
    apiKey: 'sk-test',
    usageScript: 'return true'
  }

  it('avoids CC Switch’s legacy fallback without changing the manual OpenAI default', () => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        platform: 'openai',
        clientType: 'claude'
      })
    )

    expect(params.get('resource')).toBe('provider')
    expect(params.get('app')).toBe('codex')
    expect(params.get('homepage')).toBe(baseInput.homepage)
    expect(params.get('endpoint')).toBe('https://api.example.com/v1')
    expect(getCodexDefaultModel('openai')).toBe('')
    expect(params.get('model')).toBe('gpt-6.3-astra')
    expect(params.get('name')).toBe(baseInput.providerName)
    expect(atob(params.get('usageScript') || '')).toBe(baseInput.usageScript)
  })

  it.each([
    ['openai', 'custom-openai-model'],
    ['grok', 'custom-grok-model']
  ] as const)('uses the configured Codex default model for %s imports', (platform, model) => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        platform,
        clientType: 'claude',
        codexConfigDefaultModel: `  ${model}  `
      })
    )

    expect(params.get('model')).toBe(model)
    if (platform === 'openai') {
      const payload = JSON.parse(atob(params.get('config') || '')) as { config: string }
      expect(payload.config.split('\n')).toContain(`model = ${JSON.stringify(model)}`)
    }
  })

  it.each([['openai', 'gpt-6.3-astra'], ['grok', 'grok-4.5']] as const)(
    'uses the %s import default for blank configuration',
    (platform, expected) => {
      const params = paramsFromDeeplink(
        buildCcSwitchImportDeeplink({
          ...baseInput,
          platform,
          clientType: 'claude',
          codexConfigDefaultModel: '  '
        })
      )

      expect(params.get('model')).toBe(expected)
    }
  )

  it.each(['anthropic', 'gemini'] as const)('ignores the Codex model for %s clients', (platform) => {
    const params = paramsFromDeeplink(buildCcSwitchImportDeeplink({
      ...baseInput,
      platform,
      clientType: platform === 'gemini' ? 'gemini' : 'claude',
      codexConfigDefaultModel: 'configured-model'
    }))
    expect(params.has('model')).toBe(false)
  })

  it('keeps provider auth and headers in the embedded Codex config', () => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        platform: 'openai',
        clientType: 'codex-http'
      })
    )

    expect(params.get('resource')).toBe('provider')
    expect(params.get('app')).toBe('codex')
    expect(params.get('model')).toBe('gpt-6.3-astra')
    expect(atob(params.get('usageScript') || '')).toBe(baseInput.usageScript)
    const payload = JSON.parse(atob(params.get('config') || '')) as { config: string }
    expect(params.get('configFormat')).toBe('json')
    expect(payload.config).toMatch(/^model = "gpt-6\.3-astra"$/m)
    expect(payload.config).not.toContain('review_model')
    expect(payload.config).toContain('[model_providers.sub2api]\nname = "OpenAI"')
    expect(payload.config).not.toContain('sandbox_workspace_write')
    expect(payload.config).not.toMatch(/^(web_search|network_access)\s*=/m)
    expect(payload.config).toContain('requires_openai_auth = false')
    expect(payload.config).toContain('supports_websockets = false')
    expect(payload.config).not.toContain('model_reasoning_effort')
    expect(payload.config).toContain('experimental_bearer_token = "sk-test"')
    expect(payload.config).toContain('"x-openai-actor-authorization" = "local-image-extension"')
    // Global feature choices are preserved by CC Switch, not imported per provider.
    expect(payload.config).not.toContain('[features]')
  })

  it.each(['openai', 'composite'] as const)('imports an explicit review model independently for %s', (platform) => {
    const review = 'review-"custom"\\path'
    const params = paramsFromDeeplink(buildCcSwitchImportDeeplink({
      ...baseInput,
      platform,
      clientType: 'codex-http',
      codexConfigReviewModel: `  ${review}  `
    }))
    const { config } = JSON.parse(atob(params.get('config')!)) as { config: string }
    const root = config.split('[model_providers.')[0].split('\n')
    expect(root).toContain(`review_model = ${JSON.stringify(review)}`)
    expect(root).toContain(`model = "${params.get('model')}"`)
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
    expect(payload.config).toContain('base_url = "https://example.com/网关/v1"')
    expect(payload.config).toContain('model_catalog_url = "https://example.com/网关/v1/models"')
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
    expect(params.get('model')).toBe(getCodexDefaultModel('grok'))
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

  it.each(['', 'configured-model'])('imports composite keys as Codex over HTTP with model %s', (model) => {
    const params = paramsFromDeeplink(
      buildCcSwitchImportDeeplink({
        ...baseInput,
        baseUrl: 'https://api.example.com/',
        platform: 'composite',
        clientType: 'codex-http',
        codexConfigDefaultModel: model
      })
    )

    expect(params.get('app')).toBe('codex')
    expect(params.get('endpoint')).toBe('https://api.example.com/v1')
    const expectedModel = model || 'gpt-6.1-sol'
    expect(params.get('model')).toBe(expectedModel)
    const payload = JSON.parse(atob(params.get('config') || '')) as { config: string }
    expect(payload.config).toContain('base_url = "https://api.example.com/v1"')
    expect(payload.config).toContain(`model = "${expectedModel}"`)
    expect(payload.config).toContain('name = "OpenAI"')
    expect(payload.config).toContain('model_catalog_url = "https://api.example.com/v1/models"')
    expect(payload.config).not.toContain('[features]')
    expect(payload.config).toContain('wire_api = "responses"')
    expect(payload.config).not.toMatch(/^(web_search|network_access)\s*=/m)
    expect(payload.config).toContain('\nsupports_websockets = false\n')
    expect(payload.config).toContain('experimental_bearer_token = "sk-test"')
  })
})

describe('CC Switch usage script', () => {
  // Mirrors CC Switch: substitute the template vars as text, evaluate, read request.url.
  function usageUrlFor(baseUrl: string, template = CC_SWITCH_USAGE_SCRIPT): string {
    const script = template.split('{{baseUrl}}').join(baseUrl).split('{{apiKey}}').join('sk-test')
    // eslint-disable-next-line no-new-func
    const config = new Function(`return ${script}`)() as { request: { url: string } }
    return config.request.url
  }

  describe.each([
    ['openai', 'codex-http'],
    ['openai', 'codex-websocket'],
    ['composite', 'codex-http'],
    ['composite', 'codex-websocket']
  ] as const)('%s / %s', (platform, clientType) => {
    it.each([
      ['https://example.com', 'https://example.com/v1'],
      ['https://api.example.com', 'https://api.example.com/v1'],
      ['https://api.example.com///', 'https://api.example.com/v1'],
      ['https://api.example.com/v1', 'https://api.example.com/v1'],
      ['https://api.example.com/v1/', 'https://api.example.com/v1'],
      ['https://api.example.com/proxy/sub2api/', 'https://api.example.com/proxy/sub2api/v1'],
      ['https://api.example.com/proxy/sub2api/v1///', 'https://api.example.com/proxy/sub2api/v1']
    ])('keeps the homepage separate and uses one API prefix for %s', (baseUrl, endpoint) => {
      const params = paramsFromDeeplink(buildCcSwitchImportDeeplink({
        homepage: 'https://example.com',
        baseUrl,
        platform,
        clientType,
        providerName: 'Sub2API',
        apiKey: 'sk-test',
        usageScript: CC_SWITCH_USAGE_SCRIPT
      }))
      expect(params.get('homepage')).toBe('https://example.com')
      expect(params.get('endpoint')).toBe(endpoint)
      const { config } = JSON.parse(atob(params.get('config')!)) as { config: string }
      expect(config.split('\n')).toContain(`base_url = "${endpoint}"`)
      expect(config.split('\n')).toContain(`model_catalog_url = "${endpoint}/models"`)
      const script = atob(params.get('usageScript')!)
      expect(usageUrlFor(params.get('endpoint')!, script)).toBe(`${endpoint}/usage`)
    })
  })

  it.each([
    'https://api.example.com',
    'https://api.example.com/',
    'https://api.example.com/v1',
    'https://api.example.com/v1/'
  ])('queries exactly one /v1/usage for base URL %s', (baseUrl) => {
    expect(usageUrlFor(baseUrl)).toBe('https://api.example.com/v1/usage')
  })

  it('works against the endpoint every platform import stores', () => {
    for (const platform of ['anthropic', 'openai', 'grok', 'gemini'] as GroupPlatform[]) {
      const endpoint = paramsFromDeeplink(
        buildCcSwitchImportDeeplink({
          homepage: 'https://example.com',
          baseUrl: 'https://api.example.com',
          platform,
          clientType: platform === 'gemini' ? 'gemini' : 'claude',
          providerName: 'Sub2API',
          apiKey: 'sk-test',
          usageScript: CC_SWITCH_USAGE_SCRIPT
        })
      ).get('endpoint') as string
      expect(usageUrlFor(endpoint)).toBe('https://api.example.com/v1/usage')
    }
  })
})
