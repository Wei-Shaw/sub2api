import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { restartService } = vi.hoisted(() => ({ restartService: vi.fn() }))
vi.mock('@/api/admin/system', () => ({
  restartService,
  performUpdate: vi.fn().mockResolvedValue({ need_restart: true })
}))
vi.mock('@/stores', () => ({
  useAuthStore: () => ({ isAdmin: true }),
  useAppStore: () => ({
    currentVersion: '0.2.30', latestVersion: '0.2.31', hasUpdate: true, buildType: 'release',
    fetchVersion: vi.fn(), clearVersionCache: vi.fn()
  })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copied: false, copyToClipboard: vi.fn() }) }))

enableAutoUnmount(afterEach)

describe('VersionBadge restart', () => {
  const fetchHealth = vi.fn()
  const reload = vi.fn()

  beforeEach(() => {
    vi.resetModules()
    vi.useFakeTimers()
    vi.stubEnv('VITE_API_BASE_URL', 'https://backend.example/api/v1/')
    vi.stubGlobal('fetch', fetchHealth.mockReset())
    restartService.mockReset()
    reload.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
    vi.unstubAllEnvs()
  })

  async function restart(bootId?: string) {
    restartService.mockResolvedValue({ boot_id: bootId })
    const { default: VersionBadge } = await import('../VersionBadge.vue')
    const wrapper = mount(VersionBadge)
    await wrapper.get('button').trigger('click')
    const click = async (label: string) => {
      const button = wrapper.findAll('button').find((b) => b.text().includes(label))
      expect(button).toBeDefined()
      await button!.trigger('click')
      await vi.advanceTimersByTimeAsync(0)
    }
    await click('version.updateNow')
    vi.stubGlobal('window', Object.create(window, {
      location: { value: { origin: window.location.origin, reload } }
    }))
    await click('version.restartNow')
    expect(restartService).toHaveBeenCalledOnce()
    return wrapper
  }

  function healthy(bootId?: string) {
    return new Response('{"status":"ok"}', {
      headers: bootId ? { 'X-Sub2API-Boot-ID': bootId } : {}
    })
  }

  it('polls the configured gateway until the replacement worker is ready', async () => {
    fetchHealth.mockResolvedValueOnce(healthy('old'))
      .mockResolvedValueOnce(new Response('<html>SPA</html>'))
      .mockResolvedValueOnce(new Response('{"status":"draining"}', { status: 503 }))
      .mockResolvedValueOnce(healthy('new'))
    await restart('old')
    await vi.advanceTimersByTimeAsync(1600)
    expect(fetchHealth).toHaveBeenCalledWith('https://backend.example/health', expect.objectContaining({ cache: 'no-store' }))
    expect(reload).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(500)
    expect(reload).toHaveBeenCalledOnce()
  })

  it('uses the gateway for a legacy restart without a boot ID', async () => {
    fetchHealth.mockResolvedValueOnce(healthy())
    await restart()
    await vi.advanceTimersByTimeAsync(8000)
    expect(fetchHealth.mock.calls[0][0]).toBe('https://backend.example/health')
    expect(reload).toHaveBeenCalledOnce()
  })

  it('allows a rollback to a healthy legacy worker after a stalled probe', async () => {
    fetchHealth.mockImplementationOnce((_url: string, init: RequestInit) =>
      new Promise((_resolve, reject) => {
        init.signal?.addEventListener('abort', () => reject(new Error('timeout')))
      })
    ).mockResolvedValueOnce(healthy())
    await restart('old')
    await vi.advanceTimersByTimeAsync(3600)
    expect(fetchHealth).toHaveBeenCalledTimes(2)
    expect(reload).toHaveBeenCalledOnce()
  })

  it('keeps the fallback reload bounded even if the old worker stays healthy', async () => {
    fetchHealth.mockImplementation(() => healthy('old'))
    await restart('old')
    await vi.advanceTimersByTimeAsync(30000)
    expect(reload).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(10000)
    expect(reload).toHaveBeenCalledOnce()
  })

  it('stops pending probes when the badge is unmounted', async () => {
    fetchHealth.mockImplementation(() => new Promise(() => {}))
    const wrapper = await restart('old')
    await vi.advanceTimersByTimeAsync(600)
    expect(fetchHealth).toHaveBeenCalledOnce()
    wrapper.unmount()
    expect(fetchHealth.mock.calls[0][1].signal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(31000)
    expect(fetchHealth).toHaveBeenCalledOnce()
    expect(reload).not.toHaveBeenCalled()
  })
})
