import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import i18n, { loadLocaleMessages } from '@/i18n'
import SubscriptionsView from '../SubscriptionsView.vue'

const getMySubscriptions = vi.hoisted(() => vi.fn())
vi.mock('@/api/subscriptions', () => ({ default: { getMySubscriptions } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ cachedPublicSettings: { server_utc_offset: '+08:00' } }) }))
vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }) }))

enableAutoUnmount(afterEach)

it('renders suspended and unrecognized subscription states without falling back to message keys', async () => {
  const labels = { ru: 'Приостановлена', en: 'Suspended', zh: '已暂停' }
  const locales = ['ru', 'en', 'zh'] as const
  await Promise.all(locales.map(loadLocaleMessages))
  const previous = i18n.global.locale.value
  getMySubscriptions.mockResolvedValue(['suspended', 'new_status'].map((status, i) => ({
    id: i + 1, group_id: i + 1, status, group: {
      name: 'Plan', platform: 'openai', rate_multiplier: 0.035,
      peak_rate_enabled: true, peak_start: '23:00', peak_end: '01:00', peak_rate_multiplier: 1.5
    }
  })))
  try {
    i18n.global.locale.value = locales[0]
    const wrapper = mount(SubscriptionsView, {
      global: { plugins: [i18n], stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } }
    })
    await flushPromises()
    for (const locale of locales) {
      i18n.global.locale.value = locale
      await nextTick()
      const text = wrapper.text()
      expect.soft(text).toContain(labels[locale])
      expect.soft(text).not.toContain('userSubscriptions.status.')
      expect.soft(text).toContain('new_status')
      expect.soft(text).toContain(locale === 'ru' ? '×0,035' : '×0.035')
      expect.soft(text).toContain(locale === 'ru' ? '×1,5 (UTC+08:00)' : '×1.5 (UTC+08:00)')
    }
  } finally {
    i18n.global.locale.value = previous
  }
})
