import { shallowRef } from 'vue'
import { getFingerprintModels } from '@/api/admin/accounts'
import type { Account, FingerprintProbeConfig, FingerprintProbePolicy } from '@/types'

export const OPENAI_FINGERPRINT_PROBE_CONFIG_KEY = 'openai_fingerprint_probe_config'
export const FINGERPRINT_PROBE_MAX_INTERVAL_MINUTES = 525600
export const FINGERPRINT_PROBE_POLICIES = ['normal', 'disable', 'lowest_priority'] as const

export const fingerprintModelIds = shallowRef<ReadonlySet<string>>(new Set())
let catalogRequest: Promise<void> | undefined

export function loadFingerprintModels() {
  catalogRequest ??= getFingerprintModels().then((models) => {
    fingerprintModelIds.value = new Set(models)
  }).catch((error) => {
    catalogRequest = undefined
    console.warn('Failed to load fingerprint models:', error)
  })
  return catalogRequest
}

export interface FingerprintProbeForm {
  enabled: boolean
  model: string
  intervalMinutes: string
  policy: FingerprintProbePolicy
}

export function isAccountFingerprintDegraded(account: Account): boolean {
  return account.platform === 'openai' && account.status === 'active' &&
    account.extra?.openai_fingerprint_probe_state?.degraded === true
}

export function readFingerprintProbeForm(config?: FingerprintProbeConfig): FingerprintProbeForm {
  return {
    enabled: config?.enabled ?? false,
    model: config?.model ?? 'gpt-6-astra',
    intervalMinutes: String(config?.interval_minutes ?? 60),
    policy: config?.policy ?? 'normal'
  }
}

export function buildFingerprintProbeConfig(form: FingerprintProbeForm): FingerprintProbeConfig {
  return {
    enabled: form.enabled,
    model: form.model.trim(),
    interval_minutes: Number(form.intervalMinutes),
    policy: form.policy
  }
}

export function validateFingerprintProbeConfig(config: FingerprintProbeConfig): string {
  if (config.enabled && !config.model) return 'admin.accounts.fingerprintProbe.modelRequired'
  if (
    !Number.isInteger(config.interval_minutes) ||
    config.interval_minutes < 1 ||
    config.interval_minutes > FINGERPRINT_PROBE_MAX_INTERVAL_MINUTES
  ) return 'admin.accounts.fingerprintProbe.intervalInvalid'
  return ''
}
