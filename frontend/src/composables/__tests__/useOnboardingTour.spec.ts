import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { createI18n } from 'vue-i18n'
import type { Config } from 'driver.js'
import enMessages from '@/i18n/locales/en/misc'
import ruMessages from '@/i18n/locales/ru/misc'
import { useOnboardingTour } from '../useOnboardingTour'

const { createDriver } = vi.hoisted(() => ({
  createDriver: vi.fn((config: Config) => ({
    drive: vi.fn(),
    destroy: () => config.onDestroyed?.(undefined, {}, { config, state: {}, driver: {} as never }),
  })),
}))

vi.mock('driver.js', () => ({ driver: createDriver }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: { role: 'user' } }) }))
vi.mock('@/stores/onboarding', () => ({
  useOnboardingStore: () => ({
    getDriverInstance: () => null,
    isDriverActive: () => false,
    setDriverInstance: vi.fn(),
    setControlMethods: vi.fn(),
    clearControlMethods: vi.fn(),
  }),
}))
vi.mock('@/components/Guide/steps', () => ({ getUserSteps: () => [{}], getAdminSteps: () => [] }))

const TourHost = defineComponent({
  setup: () => useOnboardingTour({ autoStart: false }),
  template: '<div />',
})

describe('useOnboardingTour', () => {
  it.each([
    ['en', '{{current}} of {{total}}'],
    ['ru', '{{current}} из {{total}}'],
  ])('passes the localized %s progress template to driver.js', async (locale, progressText) => {
    const i18n = createI18n({
      legacy: false,
      locale,
      messages: {
        en: { onboarding: { progressText: enMessages.onboarding.progressText }, common: { next: 'Next', back: 'Back', confirm: 'Confirm' } },
        ru: { onboarding: { progressText: ruMessages.onboarding.progressText }, common: { next: 'Далее', back: 'Назад', confirm: 'Подтвердить' } },
      },
    })
    const wrapper = mount(TourHost, { global: { plugins: [i18n] } })

    try {
      await wrapper.vm.startTour()
      expect(createDriver).toHaveBeenLastCalledWith(expect.objectContaining({
        showProgress: true,
        progressText,
      }))
    } finally {
      createDriver.mock.results.at(-1)?.value.destroy()
      createDriver.mockClear()
      wrapper.unmount()
    }
  })
})
