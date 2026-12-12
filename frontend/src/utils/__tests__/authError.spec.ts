import { describe, expect, it } from 'vitest'
import { buildAuthErrorMessage } from '@/utils/authError'
import { extractApiErrorMessage, extractI18nErrorMessage } from '@/utils/apiError'
import { i18n, loadLocaleMessages } from '@/i18n'

describe('buildAuthErrorMessage', () => {
  it('prefers response detail message when available', () => {
    const message = buildAuthErrorMessage(
      {
        response: {
          data: {
            detail: 'detailed message',
            message: 'plain message'
          }
        },
      },
      { fallback: 'fallback' }
    )
    expect(message).toBe('detailed message')
  })

  it('falls back to response message when detail is unavailable', () => {
    const message = buildAuthErrorMessage(
      {
        response: {
          data: {
            message: 'plain message'
          }
        },
      },
      { fallback: 'fallback' }
    )
    expect(message).toBe('plain message')
  })

  it('falls back to error.message when response payload is unavailable', () => {
    const message = buildAuthErrorMessage(
      {
        message: 'error message'
      },
      { fallback: 'fallback' }
    )
    expect(message).toBe('error message')
  })

  it('uses fallback when no message can be extracted', () => {
    expect(buildAuthErrorMessage({}, { fallback: 'fallback' })).toBe('fallback')
  })

  it('localizes known reasons in Russian and preserves raw details in other locales', async () => {
    const previousLocale = i18n.global.locale.value
    const raw = {
      code: 'ERR_BAD_REQUEST',
      message: 'Axios message',
      response: { data: { code: 400, reason: 'INVALID_VERIFY_CODE', detail: 'Original detail' } },
    }
    const options = { fallback: 'fallback' }

    try {
      await loadLocaleMessages('ru')
      i18n.global.locale.value = 'ru'
      const translated = 'Неверный или просроченный код подтверждения.'
      expect(buildAuthErrorMessage(raw, options)).toBe(translated)
      expect(extractApiErrorMessage(raw, options.fallback)).toBe(translated)
      expect(extractApiErrorMessage({ reason: 'INVALID_VERIFY_CODE' }, options.fallback, {
        INVALID_VERIFY_CODE: 'Field-specific translation',
      })).toBe('Field-specific translation')
      const plain = { reason: 'INVALID_VERIFY_CODE', message: 'Original error' }
      expect(extractI18nErrorMessage(plain, () => 'Scoped translation', 'auth.errors', options.fallback))
        .toBe('Scoped translation')
      expect(extractI18nErrorMessage(plain, (key) => key, 'auth.errors', options.fallback))
        .toBe(translated)
      expect(plain.message).toBe('Original error')

      const provider = { ...raw, response: { data: { reason: 'UPSTREAM_FAILURE', detail: '服务错误' } } }
      expect(buildAuthErrorMessage(provider, options)).toBe('服务错误')
      expect(extractApiErrorMessage({ status: 429, message: 'Raw HTTP error' })).toBe('Raw HTTP error')
      expect(extractApiErrorMessage({ status: 0, code: 'ETIMEDOUT' })).toBe(i18n.global.t('errors.timeout'))

      for (const locale of ['en', 'zh'] as const) {
        i18n.global.locale.value = locale
        expect(buildAuthErrorMessage(raw, options)).toBe('Original detail')
        expect(extractApiErrorMessage(raw, options.fallback)).toBe('Axios message')
      }
    } finally {
      i18n.global.locale.value = previousLocale
    }
  })
})
