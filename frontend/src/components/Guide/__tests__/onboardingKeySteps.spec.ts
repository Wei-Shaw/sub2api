import { describe, expect, it } from 'vitest'
import { getAdminSteps, getUserSteps } from '@/components/Guide/steps'
import { i18n, loadLocaleMessages } from '@/i18n'

describe('Russian onboarding for personal API keys', () => {
  for (const [role, steps] of [['admin', getAdminSteps], ['user', getUserSteps]] as const) {
    for (const target of ['keys-create-btn', 'key-form-submit']) {
      it(`${role}: ${target} does not imply a one-time display or mandatory replacement`, async () => {
        await loadLocaleMessages('ru')
        const t = (key: string) => i18n.global.t(key, {}, { locale: 'ru' })
        const step = steps(t).find(item => item.element === `[data-tour="${target}"]`)
        const text = step?.popover?.description
        expect(text).toBeTruthy()
        expect(text).not.toMatch(/один раз|создать новый|сгенерировать заново/i)
        expect(text).toContain(target === 'keys-create-btn' ? t('keys.createKey') : t('common.create'))
        expect(text).toMatch(/скопир/i)
        if (target === 'keys-create-btn') expect(text).toMatch(/из списка/i)
      })
    }
  }
})
