import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import ChannelStatusV1View from '../ChannelStatusV1View.vue'
import MonitorCard from '@/components/user/monitor/MonitorCard.vue'

const api = vi.hoisted(() => ({ list: vi.fn(), status: vi.fn() }))
vi.mock('@/api/channelMonitor', () => api)
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ cachedPublicSettings: { channel_monitor_enabled: true }, showError: vi.fn() }) }))
vi.mock('@/utils/featureFlags', () => ({ isChannelMonitorQuotaVisible: () => false }))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key, te: () => true }),
}))

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  vi.resetAllMocks()
})
afterEach(() => {
  vi.useRealTimers()
  localStorage.clear()
})

function monitor(id: number, availability: number | null) {
  return {
    id, name: 'Channel ' + id, provider: 'openai', primary_model: 'example',
    primary_status: 'operational', availability_7d: 99, availability_24h: availability,
    extra_models: [], timeline: [],
  }
}

async function mountView() {
  const wrapper = mount(ChannelStatusV1View, {
    global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' },
      MonitorDetailDialog: true, MonitorTimeline: true, MonitorMetricPair: true,
      AutoRefreshButton: true, ProviderIcon: true, Icon: true,
    } },
  })
  await flushPromises()
  const cards = () => wrapper.findAllComponents(MonitorCard)
  return {
    wrapper,
    cards,
    ids: () => cards().map(card => card.props('item').id),
    toggle: () => wrapper.get('section button[aria-pressed]'),
  }
}

describe('channel status 24-hour availability', () => {
  it('shows recent availability alongside the selected window and distinguishes zero from no checks', async () => {
    api.list.mockResolvedValue({ items: [monitor(1, null), monitor(2, 0), monitor(3, 93.125)] })
    const { cards } = await mountView()
    expect(cards()[0].text()).toMatch(/channelStatus\.last24h\s*-/)
    expect(cards()[1].text()).toContain('0.00%')
    expect(cards()[2].text()).toContain('93.13%')
    expect(cards()[2].text()).toContain('99.00%')
    expect(api.status).not.toHaveBeenCalled()
  })

  it('keeps default order until requested, remembers the choice and sorts fresh data without a detail request', async () => {
    api.list.mockResolvedValue({ items: [monitor(1, null), monitor(2, 0), monitor(3, 98), monitor(4, 98)] })
    const first = await mountView()
    expect(first.toggle().attributes('aria-pressed')).toBe('false')
    expect(first.ids()).toEqual([1, 2, 3, 4])
    await first.toggle().trigger('click')
    expect(first.ids()).toEqual([3, 4, 2, 1])
    first.wrapper.unmount()

    const next = await mountView()
    expect(next.toggle().attributes('aria-pressed')).toBe('true')
    expect(next.ids()).toEqual([3, 4, 2, 1])
    api.list.mockResolvedValue({ items: [monitor(1, null), monitor(2, 100), monitor(3, 0)] })
    await vi.advanceTimersByTimeAsync(60000)
    await flushPromises()
    expect(next.ids()).toEqual([2, 3, 1])
    await next.toggle().trigger('click')
    expect(next.ids()).toEqual([1, 2, 3])
    expect(api.list).toHaveBeenCalledTimes(3)
    expect(api.status).not.toHaveBeenCalled()
  })
})
