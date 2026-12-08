import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import OllamaCloudUsageCell from '../OllamaCloudUsageCell.vue'
import UsageProgressBar from '../UsageProgressBar.vue'
import type { Account, OllamaCloudUsageState } from '@/types'

const { refreshOllamaCloudUsage } = vi.hoisted(() => ({
  refreshOllamaCloudUsage: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      refreshOllamaCloudUsage
    }
  }
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

const usageState = (): OllamaCloudUsageState => ({
  account_id: 7,
  eligible: true,
  mode: 'ollama_legacy',
  configured: true,
  auto_refresh_enabled: false,
  encryption_key_configured: true,
  snapshot: {
    status: 'ok',
    fetched_at: '2026-07-22T12:00:00Z',
    last_attempt_at: '2026-07-22T12:00:00Z',
    next_refresh_at: '2026-07-22T13:00:00Z',
    data: {
      plan: 'max',
      five_hour: { used_percent: 5.6, reset_at: '2026-07-23T03:00:00Z' },
      seven_day: { used_percent: 14.2, reset_at: '2026-07-29T00:00:00Z' },
      balance: '$0',
      models: [
        { model: 'gpt-oss:120b-cloud', window: 'five_hour', requests: 2 },
        { model: 'gpt-oss:120b-cloud', window: 'seven_day', requests: 12 }
      ]
    }
  }
})

const account = (state = usageState()): Account => ({
  id: 7,
  name: 'ollama',
  platform: 'openai',
  type: 'apikey',
  ollama_cloud_usage: state,
  proxy_id: null,
  concurrency: 1,
  priority: 1,
  status: 'active',
  error_message: null,
  last_used_at: null,
  expires_at: null,
  auto_pause_on_expired: false,
  created_at: '2026-07-22T00:00:00Z',
  updated_at: '2026-07-22T00:00:00Z',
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

describe('OllamaCloudUsageCell', () => {
  beforeEach(() => {
    refreshOllamaCloudUsage.mockReset()
  })

  it('renders native 5h and 7d windows with the configured-account query action', () => {
    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account() } })
    const cell = wrapper.get('[data-testid="ollama-cloud-usage-cell"]')
    expect(cell.classes()).toEqual(expect.arrayContaining(['min-w-0', 'max-w-full']))
    expect(cell.classes()).not.toContain('min-w-[12rem]')

    const bars = wrapper.findAllComponents(UsageProgressBar)
    expect(bars).toHaveLength(2)
    expect(bars[0].props()).toMatchObject({
      label: '5h',
      utilization: 5.6,
      resetsAt: '2026-07-23T03:00:00Z'
    })
    expect(bars[1].props()).toMatchObject({
      label: '7d',
      utilization: 14.2,
      resetsAt: '2026-07-29T00:00:00Z'
    })

    expect(wrapper.find('[data-testid="ollama-cloud-usage-details"]').exists()).toBe(false)
    const query = wrapper.get('[data-testid="ollama-cloud-usage-query"]')
    expect(query.classes()).toEqual(expect.arrayContaining(['text-blue-600', 'hover:bg-blue-50']))
    expect(query.text()).toContain('admin.accounts.usageWindow.activeQuery')
    expect(wrapper.text()).not.toContain('max')
    expect(wrapper.text()).not.toContain('gpt-oss:120b-cloud')
    // legacy 模式追加 balance 文本（不含信用池分母）。
    const balance = wrapper.get('[data-testid="ollama-cloud-balance"]')
    expect(balance.text()).toBe('admin.accounts.ollamaCloud.balance: $0')
  })

  it('renders legacy 5h/7d window bars and skips the pool bar', () => {
    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account() } })

    expect(wrapper.find('[data-testid="ollama-cloud-monthly-pool"]').exists()).toBe(false)
    const bars = wrapper.findAllComponents(UsageProgressBar)
    expect(bars.map(bar => bar.props('label'))).toEqual(['5h', '7d'])
    expect(wrapper.find('[data-testid="ollama-cloud-snapshot-time"]').exists()).toBe(false)
  })

  it('renders the monthly pool bar for credits mode instead of window bars', () => {
    const state = usageState()
    state.mode = 'ollama_credits'
    state.monthly_credit_usd = 60
    state.snapshot!.data!.balance = '$12.00'

    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account(state) } })

    expect(wrapper.find('[data-testid="ollama-cloud-five-hour"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="ollama-cloud-seven-day"]').exists()).toBe(false)
    const bars = wrapper.findAllComponents(UsageProgressBar)
    expect(bars).toHaveLength(1)
    expect(bars[0].props()).toMatchObject({
      // (60 - 12) / 60 = 80%
      label: 'admin.accounts.ollamaCloud.monthlyPoolShort',
      utilization: 80,
      color: 'amber'
    })
    expect(wrapper.get('[data-testid="ollama-cloud-balance"]').text())
      .toBe('admin.accounts.ollamaCloud.balance: $12.00 / $60')
    expect(wrapper.get('[data-testid="ollama-cloud-snapshot-time"]').text())
      .toContain('admin.accounts.ollamaCloud.updatedAt')
  })

  it('falls back to the raw balance text when the credits pool is missing', () => {
    const state = usageState()
    state.mode = 'ollama_credits'
    state.snapshot!.data!.balance = '$12.00'

    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account(state) } })

    expect(wrapper.find('[data-testid="ollama-cloud-monthly-pool"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="ollama-cloud-balance"]').text())
      .toBe('admin.accounts.ollamaCloud.balance: $12.00')
  })

  it('rejects ambiguous compound balance strings while accepting negative USD balances', () => {
    const compound = usageState()
    compound.mode = 'ollama_credits'
    compound.monthly_credit_usd = 60
    compound.snapshot!.data!.balance = '$9.50 / $20.00'
    const compoundWrapper = mount(OllamaCloudUsageCell, { props: { account: account(compound) } })
    expect(compoundWrapper.findAllComponents(UsageProgressBar)).toHaveLength(0)

    const negative = usageState()
    negative.mode = 'ollama_credits'
    negative.monthly_credit_usd = 60
    negative.snapshot!.data!.balance = '-$1.50'
    const negWrapper = mount(OllamaCloudUsageCell, { props: { account: account(negative) } })
    const bars = negWrapper.findAllComponents(UsageProgressBar)
    expect(bars).toHaveLength(1)
    expect(bars[0].props('utilization')).toBe(100)
  })

  it('reacts to an account snapshot update', async () => {
    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account() } })
    const next = usageState()
    next.snapshot!.data!.five_hour!.used_percent = 43

    await wrapper.setProps({ account: account(next) })

    expect(wrapper.findAllComponents(UsageProgressBar)[0].props('utilization')).toBe(43)
  })

  it('queries through the edit-page refresh endpoint and emits the updated state', async () => {
    const next = usageState()
    next.snapshot!.data!.five_hour!.used_percent = 43
    refreshOllamaCloudUsage.mockResolvedValueOnce(next)
    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account() } })

    await wrapper.get('[data-testid="ollama-cloud-usage-query"]').trigger('click')
    await flushPromises()

    expect(refreshOllamaCloudUsage).toHaveBeenCalledWith(7)
    expect(wrapper.findAllComponents(UsageProgressBar)[0].props('utilization')).toBe(43)
    expect(wrapper.emitted<OllamaCloudUsageState[]>('updated')?.[0]?.[0]).toEqual(next)
  })

  it('hides the query action until a browser session is configured', () => {
    const state = usageState()
    state.configured = false

    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account(state) } })

    expect(wrapper.find('[data-testid="ollama-cloud-usage-query"]').exists()).toBe(false)
  })

  it('explains an ineligible account via the backend reason code', () => {
    const state = usageState()
    state.eligible = false
    state.eligible_reason = 'unsupported_base_url'
    state.snapshot = undefined

    const wrapper = mount(OllamaCloudUsageCell, { props: { account: account(state) } })

    const hint = wrapper.get('[data-testid="ollama-cloud-usage-ineligible"]')
    expect(hint.text()).toBe('admin.accounts.ollamaCloud.eligibleReason.unsupported_base_url')
    expect(hint.attributes('title')).toBe('admin.accounts.ollamaCloud.eligibleReason.unsupported_base_url')
  })

  it('keeps the dash placeholder when no state is available', () => {
    const wrapper = mount(OllamaCloudUsageCell, {
      props: { account: account(null as unknown as OllamaCloudUsageState) }
    })

    expect(wrapper.find('[data-testid="ollama-cloud-usage-ineligible"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="ollama-cloud-usage-cell"]').exists()).toBe(false)
    expect(wrapper.get('span').classes()).toContain('text-sm')
  })

  it('renders monthly window and no_plan badge and allows query without session on ollama_cloud', async () => {
    const monthlyState = usageState()
    monthlyState.configured = false
    monthlyState.snapshot = {
      status: 'no_plan',
      last_attempt_at: '2026-07-22T12:00:00Z',
      next_refresh_at: '2026-07-22T13:00:00Z',
      data: {
        monthly: { used_percent: 32.5, reset_at: '2026-08-01T00:00:00Z' },
        balance: '$0.00'
      }
    }
    const nextState = usageState()
    nextState.configured = false
    refreshOllamaCloudUsage.mockResolvedValueOnce(nextState)

    const ollamaAccount = { ...account(monthlyState), platform: 'ollama_cloud' as Account['platform'] }
    const wrapper = mount(OllamaCloudUsageCell, { props: { account: ollamaAccount } })

    expect(wrapper.get('[data-testid="ollama-cloud-monthly"]').exists()).toBe(true)
    expect(wrapper.findComponent(UsageProgressBar).props()).toMatchObject({
      label: 'admin.accounts.ollamaCloud.monthlyShort',
      utilization: 32.5,
      resetsAt: '2026-08-01T00:00:00Z'
    })
    expect(wrapper.get('[data-testid="ollama-cloud-no-plan"]').text()).toBe('admin.accounts.ollamaCloud.noPlan')

    const query = wrapper.get('[data-testid="ollama-cloud-usage-query"]')
    await query.trigger('click')
    await flushPromises()
    expect(refreshOllamaCloudUsage).toHaveBeenCalledWith(7)
    expect(wrapper.emitted<OllamaCloudUsageState[]>('updated')?.[0]?.[0]).toEqual(nextState)
  })
})
