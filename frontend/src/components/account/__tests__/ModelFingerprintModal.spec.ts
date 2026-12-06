import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ModelFingerprintModal from '../ModelFingerprintModal.vue'
import type { Account, OpenAIModelFingerprintResult } from '@/types'

const { getModelFingerprint, probeModelFingerprint, clearModelFingerprintIsolation, showSuccess, showError } =
  vi.hoisted(() => ({
    getModelFingerprint: vi.fn(),
    probeModelFingerprint: vi.fn(),
    clearModelFingerprintIsolation: vi.fn(),
    showSuccess: vi.fn(),
    showError: vi.fn()
  }))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${Object.values(params).join(',')}` : key
    })
  }
})

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getModelFingerprint,
      probeModelFingerprint,
      clearModelFingerprintIsolation
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError })
}))

const makeAccount = (): Account => ({
  id: 68,
  name: 'yeyinokkbsz@163.com',
  platform: 'openai',
  type: 'oauth',
  proxy_id: 1,
  concurrency: 3,
  priority: 1,
  status: 'active',
  error_message: null,
  last_used_at: null,
  expires_at: null,
  auto_pause_on_expired: false,
  created_at: '2026-10-29T00:00:00Z',
  updated_at: '2026-12-06T00:00:00Z',
  schedulable: true,
  rate_limited_at: null,
  rate_limit_reset_at: null,
  overload_until: null,
  temp_unschedulable_until: null,
  temp_unschedulable_reason: null,
  session_window_start: null,
  session_window_end: null,
  session_window_status: null
})

const downgradedResult: OpenAIModelFingerprintResult = {
  account_id: 68,
  isolation_active: true,
  isolated_above_model: 'gpt-5.6-luna',
  isolation_remaining_seconds: 3420,
  snapshot: {
    status: 'downgraded',
    target_model: 'gpt-6.2-astra',
    detected_model: 'gpt-5.6-luna',
    confidence: 1,
    downgraded: true,
    isolated_above_model: 'gpt-5.6-luna',
    detection_method: 'protocol_effort_none+prior_bias',
    protocol_effort_none_accepted: true,
    checked_at: '2026-12-06T03:20:38Z',
    next_recheck_at: '2026-12-06T04:20:38Z',
    duration_ms: 8390,
    samples: [
      { probe: 'rand_num3', answer: '583', matched_models: ['gpt-5.6-luna'] },
      { probe: 'rand_tree', answer: 'Baobab', matched_models: ['gpt-5.6-luna'] }
    ]
  }
}

const BaseDialogStub = {
  props: ['show', 'title'],
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
}

describe('ModelFingerprintModal', () => {
  beforeEach(() => {
    getModelFingerprint.mockReset()
    probeModelFingerprint.mockReset()
    clearModelFingerprintIsolation.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
  })

  it('loads status, renders downgrade details, and lifts isolation', async () => {
    getModelFingerprint.mockResolvedValueOnce(downgradedResult)
    clearModelFingerprintIsolation.mockResolvedValueOnce({
      ...downgradedResult,
      isolation_active: false,
      isolated_above_model: '',
      isolation_remaining_seconds: 0
    })

    const wrapper = mount(ModelFingerprintModal, {
      props: { show: true, account: makeAccount() },
      global: {
        stubs: {
          BaseDialog: BaseDialogStub,
          Icon: { template: '<span />' }
        }
      }
    })
    await flushPromises()

    expect(getModelFingerprint).toHaveBeenCalledWith(68)
    expect(wrapper.get('[data-testid="model-fingerprint-detected"]').text()).toBe('gpt-5.6-luna (100%)')
    expect(wrapper.get('[data-testid="model-fingerprint-status"]').text()).toBe(
      'admin.accounts.modelFingerprint.statusDowngraded'
    )

    await wrapper.get('[data-testid="model-fingerprint-toggle-samples"]').trigger('click')
    expect(wrapper.text()).toContain('rand_num3')
    expect(wrapper.text()).toContain('583')

    await wrapper.get('[data-testid="model-fingerprint-clear-btn"]').trigger('click')
    await flushPromises()
    expect(clearModelFingerprintIsolation).toHaveBeenCalledWith(68)
    expect(wrapper.emitted('updated')).toHaveLength(1)
  })

  it('triggers live probe with selected target model', async () => {
    getModelFingerprint.mockResolvedValueOnce({ account_id: 68, isolation_active: false, snapshot: null })
    probeModelFingerprint.mockResolvedValueOnce({
      account_id: 68,
      isolation_active: false,
      snapshot: {
        status: 'healthy',
        target_model: 'gpt-6.2-sol',
        detected_model: 'gpt-6.2-sol',
        confidence: 1,
        downgraded: false,
        checked_at: '2026-12-06T04:00:00Z',
        duration_ms: 6100
      }
    })

    const wrapper = mount(ModelFingerprintModal, {
      props: { show: true, account: makeAccount() },
      global: {
        stubs: {
          BaseDialog: BaseDialogStub,
          Icon: { template: '<span />' }
        }
      }
    })
    await flushPromises()

    await wrapper.get('[data-testid="model-fingerprint-target-select"]').setValue('gpt-6.2-sol')
    await wrapper.get('[data-testid="model-fingerprint-probe-btn"]').trigger('click')
    await flushPromises()

    expect(probeModelFingerprint).toHaveBeenCalledWith(68, { model_id: 'gpt-6.2-sol', skip_isolation: true })
    expect(wrapper.get('[data-testid="model-fingerprint-detected"]').text()).toBe('gpt-6.2-sol (100%)')
    expect(wrapper.emitted('updated')).toHaveLength(1)
  })
})
