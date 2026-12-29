import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import OpsDashboardHeader from '../OpsDashboardHeader.vue'
import type { OpsDashboardOverview } from '@/api/admin/ops'

const mockGetAllGroups = vi.fn().mockResolvedValue([])
vi.mock('@/api', () => ({ adminAPI: { groups: { getAll: (...args: unknown[]) => mockGetAllGroups(...args) } } }))
vi.mock('@/api/admin/ops', () => ({ opsAPI: { getRealtimeTrafficSummary: vi.fn().mockResolvedValue({ enabled: true, summary: null }) } }))
vi.mock('@/stores', () => ({ useAdminSettingsStore: () => ({ opsRealtimeMonitoringEnabled: true, setOpsRealtimeMonitoringEnabledLocal: vi.fn() }) }))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => params ? `${key}:${JSON.stringify(params)}` : key })
}))

const overview = { tps: { avg: 242.7 } } as OpsDashboardOverview
function mountHeader(value = overview) {
  return mount(OpsDashboardHeader, {
    props: { overview: value, platform: '', groupId: null, timeRange: '1h', queryMode: 'auto', loading: false, lastUpdated: null },
    global: { stubs: { Select: true, HelpTooltip: true, BaseDialog: true, Icon: true } }
  })
}

describe('OpsDashboardHeader output TPS', () => {

  it('shows per-request P50, slower-tail percentiles and sample count separately from traffic TPS', async () => {
    const wrapper = mountHeader({ ...overview, output_tps: { p5: 2.35, p10: 3.7, p50: 55, avg: 277.75, sample_count: 4 } })
    await flushPromises()
    const card = wrapper.get('[data-testid="output-tps-card"]')
    expect(card.get('[data-testid="output-tps-p50"]').text()).toBe('55.0')
    expect(card.get('[data-testid="output-tps-p5"]').text()).toBe('2.4')
    expect(card.get('[data-testid="output-tps-p10"]').text()).toBe('3.7')
    expect(card.get('[data-testid="output-tps-avg"]').text()).toBe('277.8')
    expect(card.get('[data-testid="output-tps-samples"]').text()).toContain('4')
    expect(card.text()).toContain('tok/s (P50)')
    expect(card.text()).not.toContain('242.7')
    await wrapper.setProps({ fullscreen: true, overview: { ...overview, output_tps: { p5: 0.01, p10: 0.02, p50: 0.04, avg: 0.05, sample_count: 1 } } })
    expect(card.get('[data-testid="output-tps-p50"]').text()).toBe('0.0')
    expect(card.get('[data-testid="output-tps-samples"]').text()).toContain('1')
    wrapper.unmount()
  })

  it.each([undefined, null, { p5: null, p10: null, p50: null, avg: null, sample_count: 0 }])('shows missing output TPS as unavailable, not zero: %s', async (output_tps) => {
    const wrapper = mountHeader({ ...overview, output_tps })
    await flushPromises()
    for (const metric of ['p5', 'p10', 'p50', 'avg']) {
      expect(wrapper.get(`[data-testid="output-tps-${metric}"]`).text()).toBe('—')
    }
    expect(wrapper.get('[data-testid="output-tps-samples"]').text()).toContain(output_tps == null ? '—' : '0')
    wrapper.unmount()
  })

})

describe('OpsDashboardHeader composite group filtering', () => {
  it('keeps composite groups selectable when a concrete platform is selected and preserves selected composite group on platform switch', async () => {
    mockGetAllGroups.mockResolvedValueOnce([
      { id: 1, name: 'OpenAI Direct', platform: 'openai' },
      { id: 2, name: 'DeepSeek Direct', platform: 'deepseek' },
      { id: 3, name: 'All-in-One Composite', platform: 'composite' }
    ])

    const wrapper = mount(OpsDashboardHeader, {
      props: { overview, platform: 'deepseek', groupId: 3, timeRange: '1h', queryMode: 'auto', loading: false, lastUpdated: null },
      global: { stubs: { Select: true, HelpTooltip: true, BaseDialog: true, Icon: true } }
    })
    await flushPromises()

    const groupSelect = wrapper.findAllComponents({ name: 'Select' })[1]
    const options = groupSelect.props('options') as Array<{ value: number | null; label: string }>
    expect(options.map((o) => o.value)).toEqual([null, 2, 3])

    // Switching platform while a composite group is selected should keep that composite group.
    await wrapper.setProps({ platform: 'openai' })
    await flushPromises()
    expect(wrapper.emitted('update:group')).toBeUndefined()
    const openaiOptions = groupSelect.props('options') as Array<{ value: number | null; label: string }>
    expect(openaiOptions.map((o) => o.value)).toEqual([null, 1, 3])

    // Switching platform while a non-composite group is selected should clear groupId.
    await wrapper.setProps({ groupId: 1 })
    await wrapper.setProps({ platform: 'deepseek' })
    await flushPromises()
    expect(wrapper.emitted('update:group')).toEqual([[null]])

    wrapper.unmount()
  })
})
