import { beforeEach, describe, expect, it, vi } from 'vitest'

const { get, post, del } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  del: vi.fn()
}))

vi.mock('@/api/client', () => ({
  apiClient: { get, post, delete: del }
}))

import {
  clearModelFingerprintIsolation,
  getModelFingerprint,
  probeModelFingerprint,
  probeModelFingerprintBatch
} from '@/api/admin/accounts'

describe('admin account model fingerprint API', () => {
  beforeEach(() => {
    get.mockReset()
    post.mockReset()
    del.mockReset()
  })

  it('fetches, probes, batch-probes, and clears downgrade isolation', async () => {
    const result = {
      account_id: 68,
      isolation_active: true,
      isolated_above_model: 'gpt-5.6-luna',
      snapshot: {
        status: 'downgraded',
        target_model: 'gpt-6.2-astra',
        detected_model: 'gpt-5.6-luna',
        confidence: 1,
        downgraded: true,
        checked_at: '2026-12-06T04:20:00Z',
        duration_ms: 8200
      }
    }
    get.mockResolvedValueOnce({ data: result })
    post.mockResolvedValueOnce({ data: result })
    post.mockResolvedValueOnce({ data: { results: [result] } })
    del.mockResolvedValueOnce({ data: { ...result, isolation_active: false } })

    await expect(getModelFingerprint(68)).resolves.toEqual(result)
    await expect(probeModelFingerprint(68, { model_id: 'gpt-6.2-astra' })).resolves.toEqual(result)
    await expect(probeModelFingerprintBatch([68], { model_id: 'gpt-6.2-astra' })).resolves.toEqual([result])
    await expect(clearModelFingerprintIsolation(68)).resolves.toEqual({ ...result, isolation_active: false })

    expect(get).toHaveBeenCalledWith('/admin/accounts/68/model-fingerprint')
    expect(post).toHaveBeenNthCalledWith(
      1,
      '/admin/accounts/68/model-fingerprint/probe',
      { model_id: 'gpt-6.2-astra' },
      { timeout: 60_000 }
    )
    expect(post).toHaveBeenNthCalledWith(
      2,
      '/admin/accounts/model-fingerprint/batch',
      { account_ids: [68], model_id: 'gpt-6.2-astra' },
      { timeout: 120_000 }
    )
    expect(del).toHaveBeenCalledWith('/admin/accounts/68/model-fingerprint/isolation')
  })
})
