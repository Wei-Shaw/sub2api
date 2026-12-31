import { mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { nextTick } from 'vue'
import { expect, it, vi } from 'vitest'
import { useAdminComplianceStore } from '@/stores/adminCompliance'
import { useOnboardingStore } from '@/stores/onboarding'
import { useOnboardingTour } from '../useOnboardingTour'

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ user: { id: 1140, role: 'admin' }, isSimpleMode: false })
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/api/admin/compliance', () => ({ default: { getStatus: async () => ({ required: false }) } }))
vi.mock('@/i18n', () => ({ getLocale: () => 'en' }))

it('waits for administrator confirmation and yields to a renewed requirement', async () => {
  vi.useFakeTimers()
  const wrapper = mount({
    setup() {
      useOnboardingTour({ autoStart: true })
      return () => null
    }
  }, { global: { plugins: [createPinia()] } })
  const compliance = useAdminComplianceStore()
  const tour = useOnboardingStore()
  try {
    await vi.advanceTimersByTimeAsync(1500)
    expect(tour.isDriverActive()).toBe(false)
    compliance.requireAcknowledgement()
    await vi.advanceTimersByTimeAsync(1500)
    expect(tour.isDriverActive()).toBe(false)
    await compliance.fetchStatus()
    await nextTick()
    await vi.advanceTimersByTimeAsync(1500)
    expect(tour.isDriverActive()).toBe(true)
    compliance.requireAcknowledgement()
    await nextTick()
    expect(tour.isDriverActive()).toBe(false)
  } finally {
    tour.getDriverInstance()?.destroy()
    wrapper.unmount()
    vi.useRealTimers()
  }
})
