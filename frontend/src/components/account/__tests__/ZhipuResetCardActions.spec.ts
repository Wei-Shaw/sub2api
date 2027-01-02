import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ZhipuResetCardActions from '../ZhipuResetCardActions.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import type { CNQuotaTier, ZhipuResetCards } from '@/api/admin/cnProviders'
import type { Account } from '@/types'

const { listResetCards, useResetCard } = vi.hoisted(() => ({
  listResetCards: vi.fn(),
  useResetCard: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    cnProviders: { listResetCards, useResetCard }
  }
}))

// Use real English locale strings so assertions verify user-facing wording without non-ASCII literals.
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const en = (await vi.importActual<{ default: Record<string, unknown> }>('@/i18n/locales/en')).default
  const lookup = (key: string): string | undefined => {
    const message = key
      .split('.')
      .reduce<unknown>((node, part) => (node as Record<string, unknown> | undefined)?.[part], en)
    return typeof message === 'string' ? message : undefined
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => {
        const message = lookup(key)
        if (message === undefined) return key
        return message.replace(/\{(\w+)\}/g, (_, name: string) => String(params?.[name] ?? ''))
      }
    })
  }
})

const FIXED_NOW = new Date('2026-12-22T03:00:00Z') // 2026-12-22 11:00 CST

const account = {
  id: 9,
  platform: 'zhipu',
  type: 'apikey',
  credentials: { account_mode: 'coding' },
  extra: {
    zhipu_reset_cards_updated_at: '2026-12-22T02:55:00Z',
    zhipu_week_reset_available: true,
    zhipu_week_reset_count: 2,
    zhipu_week_reset_expire_at: '2026-12-22 23:59:59',
    zhipu_5h_reset_available: true,
    zhipu_5h_reset_count: 1,
    zhipu_5h_reset_expire_at: '2026-12-25 12:00:00',
    zhipu_reset_cards_snapshot: {
      week_cards: [
        { expire_time: '2026-12-27 23:59:59' },
        { expire_time: '2026-12-22 23:59:59' },
        { expire_time: '2026-12-20 00:00:00' } // already expired, should be dropped
      ],
      five_hour_cards: [
        { expire_time: '2026-12-25 12:00:00' }
      ]
    }
  }
} as unknown as Account

const busyTiers: CNQuotaTier[] = [
  { window: '5h', used_percent: 100 },
  { window: 'weekly', used_percent: 80 }
]

const mountActions = (props: Record<string, unknown> = {}) =>
  mount(ZhipuResetCardActions, { props: { account, tiers: busyTiers, ...props } })

const confirmUse = async (wrapper: ReturnType<typeof mountActions>, button: 'week' | '5h') => {
  await wrapper.get(`[data-test="zhipu-reset-${button}"]`).trigger('click')
  wrapper.findComponent(ConfirmDialog).vm.$emit('confirm')
  await flushPromises()
}

describe('ZhipuResetCardActions', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(FIXED_NOW)
    listResetCards.mockReset()
    useResetCard.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('reads multi-card snapshot sorted earliest first, drops expired cards, and toggles details', async () => {
    const wrapper = mountActions()

    expect(wrapper.get('[data-test="zhipu-reset-cards-week"]').text()).toBe('Weekly 2')
    expect(wrapper.get('[data-test="zhipu-reset-cards-5h"]').text()).toBe('5h 1')
    expect(wrapper.get('[data-test="zhipu-reset-cards-expire"]').text()).toBe('weekly reset card · Expires 12-22 23:59')
    expect(wrapper.get('[data-test="zhipu-reset-cards-expire"]').classes()).toContain('text-red-700')

    const toggle = wrapper.get('[data-test="zhipu-reset-expiry-toggle"]')
    expect(toggle.text()).toBe('+2')
    expect(toggle.attributes('aria-expanded')).toBe('false')
    expect(wrapper.find('[data-test="zhipu-reset-expiry-details"]').exists()).toBe(false)

    await toggle.trigger('click')
    expect(toggle.attributes('aria-expanded')).toBe('true')
    const details = wrapper.get('[data-test="zhipu-reset-expiry-details"]')
    const items = details.findAll('span.truncate').map((node) => node.text())
    expect(items).toEqual([
      'weekly reset card · 12-22 23:59',
      '5h reset card · 12-25 12:00',
      'weekly reset card · 12-27 23:59'
    ])
  })

  it('falls back to legacy summary extra keys when zhipu_reset_cards_snapshot is absent', () => {
    const legacyAccount = {
      ...account,
      extra: {
        zhipu_reset_cards_updated_at: '2026-12-22T02:55:00Z',
        zhipu_week_reset_available: true,
        zhipu_week_reset_count: 2,
        zhipu_week_reset_expire_at: '2026-12-27 23:59:59',
        zhipu_5h_reset_available: false,
        zhipu_5h_reset_count: 0,
        zhipu_5h_reset_expire_at: null
      }
    } as unknown as Account
    const wrapper = mountActions({ account: legacyAccount })

    expect(wrapper.get('[data-test="zhipu-reset-cards-week"]').text()).toBe('Weekly 2')
    expect(wrapper.get('[data-test="zhipu-reset-cards-5h"]').text()).toBe('5h 0')
    expect(wrapper.get('[data-test="zhipu-reset-cards-expire"]').text()).toBe('weekly reset card · Expires 12-27 23:59')
    expect(wrapper.find('[data-test="zhipu-reset-expiry-toggle"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="zhipu-reset-5h"]').exists()).toBe(false)
  })

  it('shows a refreshable placeholder before the cards were ever queried', async () => {
    const refreshed: ZhipuResetCards = {
      week_cards: [{ record_id: 501, grant_type: 'G', expire_time: '2026-12-29 23:59:59', available: true }],
      five_hour_cards: [],
      fetched_at: 1_790_000_000,
      persisted: true
    }
    listResetCards.mockResolvedValue(refreshed)
    const wrapper = mountActions({ account: { ...account, extra: {} } })

    const unknownBtn = wrapper.get('[data-test="zhipu-reset-cards-unknown"]')
    expect(unknownBtn.text()).toContain('Reset cards --')
    expect(wrapper.find('[data-test="zhipu-reset-cards-chip"]').exists()).toBe(false)
    expect(wrapper.find('[data-test="zhipu-reset-week"]').exists()).toBe(false)

    await unknownBtn.trigger('click')
    await flushPromises()

    expect(listResetCards).toHaveBeenCalledWith(account.id)
    expect(wrapper.emitted('cards-refreshed')).toEqual([[refreshed]])
    expect(wrapper.get('[data-test="zhipu-reset-cards-week"]').text()).toBe('Weekly 1')
    expect(wrapper.find('[data-test="zhipu-reset-week"]').exists()).toBe(true)
  })

  it('prefers the latest card list prop over the snapshot and hides empty types', () => {
    const cards: ZhipuResetCards = {
      week_cards: [{ record_id: 302, grant_type: 'G', expire_time: '2026-12-29 23:59:59', available: true }],
      five_hour_cards: [],
      fetched_at: 1_790_000_000,
      persisted: true
    }
    const wrapper = mountActions({ cards })

    expect(wrapper.get('[data-test="zhipu-reset-cards-week"]').text()).toBe('Weekly 1')
    expect(wrapper.get('[data-test="zhipu-reset-cards-5h"]').text()).toBe('5h 0')
    expect(wrapper.get('[data-test="zhipu-reset-cards-expire"]').text()).toBe('weekly reset card · Expires 12-29 23:59')
    expect(wrapper.find('[data-test="zhipu-reset-week"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="zhipu-reset-5h"]').exists()).toBe(false)
  })

  it('disables a card whose window usage is 0, but allows unknown windows', () => {
    const wrapper = mountActions({
      tiers: [
        { window: '5h', used_percent: 0 },
        { window: 'weekly', used_percent: 35 }
      ]
    })
    const fiveHour = wrapper.get('[data-test="zhipu-reset-5h"]')
    expect(fiveHour.attributes('disabled')).toBeDefined()
    expect(fiveHour.attributes('title')).toBe('Window usage is 0, no reset needed')
    const week = wrapper.get('[data-test="zhipu-reset-week"]')
    expect(week.attributes('disabled')).toBeUndefined()
    expect(week.attributes('title')).toContain('Consume 1 weekly reset card')

    const unknown = mountActions({ tiers: null })
    expect(unknown.get('[data-test="zhipu-reset-week"]').attributes('disabled')).toBeUndefined()
    expect(unknown.get('[data-test="zhipu-reset-5h"]').attributes('disabled')).toBeUndefined()
  })

  it('asks for a danger confirmation spelling out weekly vs 5h consequences', async () => {
    const wrapper = mountActions()

    await wrapper.get('[data-test="zhipu-reset-week"]').trigger('click')
    expect(useResetCard).not.toHaveBeenCalled()
    const dialog = wrapper.findComponent(ConfirmDialog)
    expect(dialog.props('show')).toBe(true)
    expect(dialog.props('danger')).toBe(true)
    expect(dialog.props('title')).toBe('Use a weekly reset card?')
    const weekMessage = dialog.props('message') as string
    expect(weekMessage).toContain('2026-12-22 23:59')
    expect(weekMessage).toContain('also resets the 5-hour window')
    expect(weekMessage).toContain('cannot be undone')

    dialog.vm.$emit('cancel')
    await flushPromises()
    expect(dialog.props('show')).toBe(false)
    expect(useResetCard).not.toHaveBeenCalled()

    await wrapper.get('[data-test="zhipu-reset-5h"]').trigger('click')
    const fiveHourMessage = dialog.props('message') as string
    expect(fiveHourMessage).toContain('2026-12-25 12:00')
    expect(fiveHourMessage).not.toContain('also resets the 5-hour window')
  })

  it('consumes the chosen card after confirmation and emits used', async () => {
    const result = {
      provider: 'zhipu',
      success: true,
      reset_type: 'FIVE_HOUR',
      window: '5h',
      week_resets_left: 2,
      five_hour_resets_left: 0,
      fetched_at: 1,
      account_state_recovered: true
    }
    useResetCard.mockResolvedValue(result)
    const wrapper = mountActions()

    await confirmUse(wrapper, '5h')

    expect(useResetCard).toHaveBeenCalledTimes(1)
    expect(useResetCard).toHaveBeenCalledWith(account.id, { reset_type: 'FIVE_HOUR' })
    expect(wrapper.emitted('used')).toEqual([[result]])
    expect(wrapper.get('[data-test="zhipu-reset-success"]').text()).toBe(
      'Used 1 5h reset card. Remaining: 2 weekly, 0 5h'
    )
  })

  it('shows a warning when post-processing did not finish', async () => {
    useResetCard.mockResolvedValue({
      success: true,
      reset_type: 'WEEK',
      week_resets_left: 1,
      five_hour_resets_left: 1,
      account_state_recovered: false,
      warning_code: 'account_state_recovery_failed'
    })
    const wrapper = mountActions()

    await confirmUse(wrapper, 'week')

    expect(wrapper.find('[data-test="zhipu-reset-warning"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="zhipu-reset-success"]').exists()).toBe(false)
    expect(wrapper.emitted('used')).toHaveLength(1)
  })

  it('shows the upstream error, does not emit, and re-enables the button', async () => {
    useResetCard.mockRejectedValue({ status: 400, message: 'API error: reset card unavailable' })
    const wrapper = mountActions()

    await confirmUse(wrapper, 'week')

    expect(wrapper.get('[data-test="zhipu-reset-error"]').text()).toContain('reset card unavailable')
    expect(wrapper.emitted('used')).toBeUndefined()
    expect(wrapper.get('[data-test="zhipu-reset-week"]').attributes('disabled')).toBeUndefined()
  })

  it('ignores a second confirmation while a reset is in flight', async () => {
    let resolve: (value: unknown) => void = () => {}
    useResetCard.mockReturnValue(new Promise((r) => { resolve = r }))
    const wrapper = mountActions()

    await confirmUse(wrapper, 'week')
    expect(wrapper.get('[data-test="zhipu-reset-week"]').attributes('disabled')).toBeDefined()
    wrapper.findComponent(ConfirmDialog).vm.$emit('confirm')
    await flushPromises()
    expect(useResetCard).toHaveBeenCalledTimes(1)

    resolve({ success: true, reset_type: 'WEEK', week_resets_left: 1, five_hour_resets_left: 1, account_state_recovered: true })
    await flushPromises()
    expect(wrapper.emitted('used')).toHaveLength(1)
  })

  it('renders auto-reset status badge including paused_risk for 1313 limits', () => {
    const enabledAccount = {
      ...account,
      extra: {
        ...account.extra,
        zhipu_auto_reset_enabled: true,
        zhipu_auto_reset_state: {
          status: 'paused_risk' as const,
          error_code: 'ZHIPU_FAIR_USE_1313',
          checked_at: '2026-12-22T04:00:00Z'
        }
      }
    }
    const wrapper = mountActions({ account: enabledAccount })
    const badge = wrapper.get('[data-test="zhipu-auto-reset-state"]')
    expect(badge.text()).toContain('Auto reset paused (1313)')
    expect(badge.text()).toContain('ZHIPU_FAIR_USE_1313')
    wrapper.unmount()

    const disabledWrapper = mountActions()
    expect(disabledWrapper.find('[data-test="zhipu-auto-reset-state"]').exists()).toBe(false)
    disabledWrapper.unmount()
  })
})
