import { describe, expect, it, vi } from 'vitest'
import { i18n, loadLocaleMessages } from '../../i18n'
import { extractApiErrorMessage } from '../apiError'

const reasons = [
  'OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID',
  'OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_ACCOUNT_INVALID',
  'OPENAI_TIER_CUSTOM_ENDPOINT_REQUIRED',
  'OPENAI_AUTO_RESET_CREDIT_CONDITION_INVALID',
  'OPENAI_AUTO_RESET_CREDIT_CONDITION_REQUIRED',
]

describe('OpenAI account validation errors', () => {
  it.each(['en', 'zh', 'ru'] as const)('shows localized validation errors in %s', async (locale) => {
    const previousLocale = i18n.global.locale.value
    await loadLocaleMessages(locale)
    i18n.global.locale.value = locale

    try {
      for (const reason of reasons) {
        const key = `errors.api.${reason}`
        expect(i18n.global.te(key, locale), key).toBe(true)
        const message = i18n.global.t(key)
        const error = Object.freeze({ status: 400, code: 400, reason, message: 'Backend validation message' })
        expect(extractApiErrorMessage(error), reason).toBe(message)
        expect(message, reason).not.toBe(reason)
        expect(message, reason).not.toBe(error.message)
        expect(extractApiErrorMessage({ code: 'ERR_BAD_REQUEST', response: { data: error } }), reason).toBe(message)
      }
    } finally {
      i18n.global.locale.value = previousLocale
    }
  })

  it('identifies the incompatible account and preserves the server detail', async () => {
    const previousLocale = i18n.global.locale.value
    await loadLocaleMessages('ru')
    i18n.global.locale.value = 'ru'
    try {
      const error = Object.freeze({
        reason: 'OPENAI_BULK_TARGET_INVALID',
        message: 'account 92: a forced Responses route requires the chat_completions endpoint capability',
        metadata: { account_id: '92' },
      })
      for (const shape of [error, { response: { data: error } }]) {
        const message = extractApiErrorMessage(shape)
        expect(message).toContain('К аккаунту № 92')
        expect(message).toContain('requires the chat_completions endpoint capability')
      }
      expect(error.reason).toBe('OPENAI_BULK_TARGET_INVALID')
    } finally {
      i18n.global.locale.value = previousLocale
    }
  })

  it('keeps the server message if the translation is missing', () => {
    const reason = 'OPENAI_TIER_CUSTOM_ENDPOINT_REQUIRED'
    const hasTranslation = vi.spyOn(i18n.global, 'te').mockReturnValue(false)
    try {
      expect(extractApiErrorMessage({ status: 400, reason, message: 'Backend validation message' })).toBe('Backend validation message')
    } finally {
      hasTranslation.mockRestore()
    }
  })

})
