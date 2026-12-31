import type { GroupPlatform } from '@/types'
import { buildCodexApiKeyAuthConfig } from '@/utils/codexAuthConfig'

export const OPENAI_CC_SWITCH_CODEX_MODEL = 'gpt-6.1-sol'
export const GROK_CC_SWITCH_MODEL = 'grok-4.5'

export type CcSwitchClientType = 'claude' | 'gemini' | 'codex-http' | 'codex-websocket'

export interface CcSwitchImportConfig {
  app: string
  endpoint: string
  model?: string
}

export interface CcSwitchImportDeeplinkInput {
  baseUrl: string
  platform?: GroupPlatform | null
  clientType: CcSwitchClientType
  providerName: string
  apiKey: string
  usageScript: string
}

/**
 * CC Switch substitutes the stored endpoint verbatim, with or without /v1.
 * The extractor can return one object or an array of independent display rows.
 * Subscription remaining is the minimum across enabled periods. Show it
 * separately only if the available window details don't already account for it.
 * Keep the script ASCII for the deeplink's btoa encoding.
 */
export const CC_SWITCH_USAGE_SCRIPT = `({
    request: {
      url: "{{baseUrl}}".replace(/\\/+$/, "").replace(/\\/v1$/, "") + "/v1/usage",
      method: "GET",
      headers: { "Authorization": "Bearer {{apiKey}}" }
    },
    extractor: function(response) {
      const text = value => typeof value === "string" && value.trim() ? value : undefined;
      const number = value => Number.isFinite(value) ? value : undefined;
      const { error, quota, rate_limits, subscription } = response ?? {};
      if (!response || error || response.type === "error" || response.success === false
          || response.is_active === false || response.isValid === false) {
        const invalidMessage = text(error?.message) || text(error) || text(response?.invalidMessage)
          || text(response?.message) || text(response?.status) || "Usage query failed";
        return { isValid: false, invalidMessage };
      }

      const name = text(response.planName);
      const unit = text(response.unit) || text(quota?.unit) || "USD";
      const remaining = number(response.remaining) ?? number(quota?.remaining) ?? number(response.balance);
      const rows = [];
      function addLimit(planName, limit, usage, available, extra) {
        const total = number(limit);
        const used = number(usage);
        const left = number(available) ?? (total > 0 && used != null ? Math.max(0, total - used) : undefined);
        if (left != null || used != null) {
          rows.push({ isValid: true, planName, unit, used, total, remaining: left, extra });
        }
      }

      if (subscription) {
        const plan = name || "Subscription";
        if (remaining === -1) {
          const used = number(subscription.daily_usage_usd);
          return { isValid: true, planName: plan, unit, used, extra: "Unlimited (daily usage)" };
        }
        const periods = ["daily", "weekly", "monthly"].filter(p => number(subscription[p + "_limit_usd"]) > 0);
        for (const period of periods) {
          const label = plan + " (" + period + ")";
          const limit = subscription[period + "_limit_usd"];
          const used = subscription[period + "_usage_usd"];
          addLimit(label, limit, used, periods.length === 1 ? remaining : undefined);
        }
        if (remaining != null && !rows.some(row => row.remaining === remaining)) {
          rows.unshift({ isValid: true, planName: plan, unit, remaining });
        }
      } else {
        if (quota) {
          addLimit(name || "API key quota", quota.limit, quota.used, remaining);
        }
        if (Array.isArray(rate_limits)) {
          for (const rate of rate_limits) {
            if (!text(rate?.window)) continue;
            const label = (name || "Rate limit") + " (" + rate.window + ")";
            const reset = text(rate.reset_at);
            addLimit(label, rate.limit, rate.used, rate.remaining, reset && "Resets at " + reset);
          }
        }
        if (!rows.length && remaining != null) {
          const used = number(response.usage?.total?.cost);
          return { isValid: true, planName: name || "Wallet balance", unit, remaining, used };
        }
      }
      if (!rows.length) return { isValid: false, invalidMessage: "Usage data unavailable" };
      return rows.length === 1 ? rows[0] : rows;
    }
  })`

function withV1Endpoint(baseUrl: string): string {
  const normalizedBaseUrl = baseUrl.replace(/\/+$/, '')
  return normalizedBaseUrl.endsWith('/v1') ? normalizedBaseUrl : `${normalizedBaseUrl}/v1`
}

function withoutTrailingSlashes(baseUrl: string): string {
  return baseUrl.replace(/\/+$/, '')
}

export function resolveCcSwitchImportConfig(
  platform: GroupPlatform | undefined | null,
  clientType: CcSwitchClientType,
  baseUrl: string
): CcSwitchImportConfig {
  switch (platform || 'anthropic') {
    case 'antigravity':
      return {
        app: clientType === 'gemini' ? 'gemini' : 'claude',
        endpoint: `${baseUrl.replace(/\/+$/, '')}/antigravity`
      }
    case 'openai':
      return {
        app: 'codex',
        // CC Switch's Codex provider appends the OpenAI-compatible path itself.
        // Passing /v1 here can make the client request /v1/v1/....
        endpoint: withoutTrailingSlashes(baseUrl),
        model: OPENAI_CC_SWITCH_CODEX_MODEL
      }
    case 'composite':
      // Composite keys serve /v1/messages, /v1/responses and /v1beta, so the
      // client chosen in the import dialog decides the CC Switch app.
      if (clientType === 'gemini') {
        return {
          app: 'gemini',
          endpoint: baseUrl
        }
      }
      if (clientType === 'codex-http' || clientType === 'codex-websocket') {
        return {
          app: 'codex',
          endpoint: withoutTrailingSlashes(baseUrl),
          model: OPENAI_CC_SWITCH_CODEX_MODEL
        }
      }
      return {
        app: 'claude',
        endpoint: baseUrl
      }
    case 'gemini':
      return {
        app: 'gemini',
        endpoint: baseUrl
      }
    case 'grok':
      return {
        app: 'grokbuild',
        endpoint: withV1Endpoint(baseUrl),
        model: GROK_CC_SWITCH_MODEL
      }
    default:
      return {
        app: 'claude',
        endpoint: baseUrl
      }
  }
}

export function buildCcSwitchImportDeeplink(input: CcSwitchImportDeeplinkInput): string {
  const config = resolveCcSwitchImportConfig(input.platform, input.clientType, input.baseUrl)
  const entries: [string, string][] = [
    ['resource', 'provider'],
    ['app', config.app],
    ['name', input.providerName],
    ['homepage', input.baseUrl],
    ['endpoint', config.endpoint],
    ['apiKey', input.apiKey],
    ['configFormat', 'json'],
    ['usageEnabled', 'true'],
    ['usageScript', btoa(input.usageScript)],
    ['usageAutoInterval', '30']
  ]

  if (config.model) {
    entries.splice(2, 0, ['model', config.model])
  }

  if (config.app === 'codex') {
    // CC Switch's embedded-config import preserves provider auth and headers.
    // It deliberately leaves global [features] settings to the user.
    const transport = input.clientType === 'codex-http' || input.clientType === 'codex-websocket'
      ? `supports_websockets = ${input.clientType === 'codex-websocket'}\n`
      : ''
    const codexConfig = `model_provider = "sub2api"
model = ${JSON.stringify(config.model)}
web_search = "live"

[model_providers.sub2api]
name = "Sub2API"
base_url = ${JSON.stringify(config.endpoint)}
wire_api = "responses"
${transport}${buildCodexApiKeyAuthConfig(input.apiKey)}
`
    const payload = JSON.stringify({ config: codexConfig })
    const bytes = new TextEncoder().encode(payload)
    entries.push(['config', btoa(Array.from(bytes, (byte) => String.fromCharCode(byte)).join(''))])
  }

  return `ccswitch://v1/import?${new URLSearchParams(entries).toString()}`
}
