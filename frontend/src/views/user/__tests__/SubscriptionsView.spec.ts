import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import i18n, { loadLocaleMessages } from '@/i18n'
import SubscriptionsView from '../SubscriptionsView.vue'

const getMySubscriptions = vi.hoisted(() => vi.fn())

vi.mock('@/api/subscriptions', () => ({
  default: { getMySubscriptions }
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn() })
}))
vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))

enableAutoUnmount(afterEach)

describe('SubscriptionsView in Russian', () => {
  it('localizes dates, remaining days and quota countdowns in subscription cards', async () => {
    await Promise.all([loadLocaleMessages('ru'), loadLocaleMessages('en')])
    const previousLocale = i18n.global.locale.value
    const now = new Date(2026, 8, 22, 12)
    const date = (days: number, hours = 0, minutes = 0) =>
      new Date(2026, 8, 22 + days, 12 + hours, minutes).toISOString()
    const subscriptions = [
      { id: 1, group_id: 1, expires_at: date(0, 4, 52), starts_at: date(0, -5), daily_window_start: date(0, -2) },
      { id: 2, group_id: 2, expires_at: date(0, 0, 40), starts_at: date(0, -5), daily_window_start: date(0, -2) },
      { id: 3, group_id: 3, expires_at: date(1), starts_at: date(-1), daily_window_start: date(0, -3) },
      { id: 4, group_id: 4, expires_at: date(21), starts_at: date(-3), weekly_window_start: date(0, -7) },
      { id: 5, group_id: 5, expires_at: date(2), starts_at: date(-2), daily_window_start: date(-1, -1), daily_usage_usd: 0.0000000001 },
      { id: 6, group_id: 6, expires_at: date(5), starts_at: date(-2), daily_usage_usd: 0.00117, weekly_usage_usd: 25 }
    ].map(({ id, ...subscription }) => ({
      id,
      status: 'active' as const,
      group: { name: `Plan ${id}`, platform: 'openai' as const, daily_limit_usd: 10, weekly_limit_usd: 50 },
      ...subscription
    }))
    getMySubscriptions.mockResolvedValue(subscriptions)
    i18n.global.locale.value = 'ru'
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(now)

    try {
      const wrapper = mount(SubscriptionsView, {
        global: {
          plugins: [i18n],
          stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true }
        }
      })
      await flushPromises()

      const text = wrapper.text()
      expect(text).toContain('22.09.2026, 16:52 (Сегодня)')
      expect(text).toContain('23.09.2026, 12:00 (Завтра)')
      expect(text).toContain('Остался 21 день (13.10.2026, 12:00)')
      expect(text).toContain('Осталось 2 дня')
      expect(text).toContain('Осталось 5 дней')
      expect(text).toContain('Квота истечёт через 4 ч 52 мин')
      expect(text).toContain('Квота истечёт через 40 мин')
      expect(text).toContain('Сброс через 21 ч 0 мин')
      expect(text).toContain('Сброс через 6 дн. 17 ч')
      expect(text).toContain('Период учёта не действует')
      expect(text).not.toContain('Сброс через Период')
      const amounts = text.replace(/\s/g, ' ')
      expect(amounts).toContain('0,0000000001 $')
      expect(amounts).toContain('0,00117 $')
      expect(amounts).toContain('25,00 $')
    } finally {
      i18n.global.locale.value = previousLocale
      vi.useRealTimers()
    }
  })
})
