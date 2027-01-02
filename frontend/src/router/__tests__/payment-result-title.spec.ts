import { describe, expect, it, vi } from 'vitest'

import en from '@/i18n/locales/en'
import ru from '@/i18n/locales/ru'
import zh from '@/i18n/locales/zh'

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ checkAuth: vi.fn(), isAuthenticated: false, isAdmin: false, isSimpleMode: false })
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ siteName: 'Sub2API', backendModeEnabled: false, cachedPublicSettings: null })
}))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/stores/adminCompliance', () => ({ useAdminComplianceStore: () => ({}) }))
vi.mock('@/composables/useNavigationLoading', () => ({
  useNavigationLoadingState: () => ({ startNavigation: vi.fn(), endNavigation: vi.fn() })
}))
vi.mock('@/composables/useRoutePrefetch', () => ({ useRoutePrefetch: () => ({ triggerPrefetch: vi.fn() }) }))
vi.mock('@/router/title', () => ({ resolveRouteDocumentTitle: () => 'Payment result' }))

const statusKeys = ['success', 'subscriptionSuccess', 'processing', 'failed'] as const

describe('/payment/result 浏览器标签标题', () => {
  it('路由标题使用中性 key，而不是成功状态文案', async () => {
    const { default: router } = await import('@/router')
    const record = router.getRoutes().find(route => route.name === 'PaymentResult')

    expect(record?.path).toBe('/payment/result')
    expect(record?.meta.titleKey).toBe('payment.result.title')
    for (const key of statusKeys) {
      expect(record?.meta.titleKey).not.toBe(`payment.result.${key}`)
    }
  })

  it('各语言都提供与状态文案不同的中性标题', () => {
    for (const [locale, messages] of Object.entries({ en, zh, ru })) {
      const title = messages.payment.result.title
      expect(typeof title, `${locale} payment.result.title`).toBe('string')
      expect(title.trim().length, `${locale} payment.result.title`).toBeGreaterThan(0)
      for (const key of statusKeys) {
        expect(title, `${locale} payment.result.title`).not.toBe(messages.payment.result[key])
      }
    }
  })
})
