import { beforeEach, describe, expect, it, vi } from 'vitest'

const list = vi.hoisted(() => vi.fn())
const authState = vi.hoisted(() => ({
  isAuthenticated: true,
  user: undefined as { id: number } | undefined,
  token: undefined as string | undefined
}))
vi.mock('@/api/keys', () => ({ keysAPI: { list } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => authState }))

beforeEach(() => {
  vi.resetModules()
  list.mockReset()
  authState.isAuthenticated = true
  authState.user = undefined
  authState.token = undefined
})

describe('batch image access lookup', () => {
  it('retries a failed lookup when another consumer requests access', async () => {
    list.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce({
      items: [{ status: 'active', group: { platform: 'gemini', allow_batch_image_generation: true } }], pages: 1,
    })
    const { useBatchImageAccess } = await import('../useBatchImageAccess')
    const access = useBatchImageAccess()
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(access.batchImageAccessLoaded.value).toBe(false)
    expect(await useBatchImageAccess().refreshBatchImageAccess()).toBe(true)
    expect(list).toHaveBeenCalledTimes(2)
    expect(access.canUseBatchImage.value).toBe(true)
  })

  it('continues caching a successful lookup with no eligible keys', async () => {
    list.mockResolvedValue({ items: [], pages: 1 })
    const { useBatchImageAccess } = await import('../useBatchImageAccess')
    const access = useBatchImageAccess()
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(access.batchImageAccessLoaded.value).toBe(true)
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(list).toHaveBeenCalledTimes(1)
  })

  it('does not poison the cache when checked before login', async () => {
    authState.isAuthenticated = false
    list.mockResolvedValueOnce({
      items: [{ status: 'active', group: { platform: 'gemini', allow_batch_image_generation: true } }],
      pages: 1
    })
    const { useBatchImageAccess } = await import('../useBatchImageAccess')
    const access = useBatchImageAccess()

    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(access.batchImageAccessLoaded.value).toBe(false)

    authState.isAuthenticated = true
    authState.user = { id: 101 }
    expect(await access.refreshBatchImageAccess()).toBe(true)
    expect(list).toHaveBeenCalledTimes(1)
    expect(access.canUseBatchImage.value).toBe(true)
  })

  it('invalidates cached access when switching authenticated accounts', async () => {
    authState.user = { id: 1 }
    list
      .mockResolvedValueOnce({
        items: [{ status: 'active', group: { platform: 'gemini', allow_batch_image_generation: true } }],
        pages: 1
      })
      .mockResolvedValueOnce({ items: [], pages: 1 })

    const { useBatchImageAccess } = await import('../useBatchImageAccess')
    const access = useBatchImageAccess()

    expect(await access.refreshBatchImageAccess()).toBe(true)
    expect(access.canUseBatchImage.value).toBe(true)

    authState.user = { id: 2 }
    expect(await access.refreshBatchImageAccess()).toBe(false)
    expect(list).toHaveBeenCalledTimes(2)
    expect(access.canUseBatchImage.value).toBe(false)
  })

  it('ignores stale responses when a forced refresh supersedes an in-flight request', async () => {
    let resolveFirst!: (val: unknown) => void
    let resolveSecond!: (val: unknown) => void
    list
      .mockReturnValueOnce(new Promise((resolve) => { resolveFirst = resolve }))
      .mockReturnValueOnce(new Promise((resolve) => { resolveSecond = resolve }))

    const { useBatchImageAccess } = await import('../useBatchImageAccess')
    const access = useBatchImageAccess()

    const firstPromise = access.refreshBatchImageAccess()
    const secondPromise = access.refreshBatchImageAccess(true)

    resolveSecond({
      items: [{ status: 'active', group: { platform: 'gemini', allow_batch_image_generation: true } }],
      pages: 1
    })
    expect(await secondPromise).toBe(true)
    expect(access.canUseBatchImage.value).toBe(true)

    resolveFirst({ items: [], pages: 1 })
    await firstPromise
    expect(access.canUseBatchImage.value).toBe(true)
    expect(access.batchImageAccessLoading.value).toBe(false)
  })
})
