import { afterEach, describe, expect, it } from 'vitest'
import { i18n, loadLocaleMessages } from '@/i18n'

// These are the persisted LastError values, not the separate manual refresh rate-limit response.
const reasons = [
  'request_failed', 'empty_response', 'response_host_mismatch', 'redirect_blocked', 'unauthorized',
  'forbidden', 'http_error', 'response_read_failed', 'response_too_large', 'invalid_json'
]

const original = i18n.global.locale.value
afterEach(() => { i18n.global.locale.value = original })

describe.each(['ru', 'en', 'zh'] as const)('OpenCode Go usage snapshot (%s)', (language) => {
  it('explains every persisted failure in the current locale and keeps unknown codes', async () => {
    await loadLocaleMessages(language)
    i18n.global.locale.value = language
    const render = (reason: string) => i18n.global.t(`admin.accounts.opencodeGo.errors.${reason}`, reason)
    for (const reason of reasons) {
      expect.soft(render(reason)).not.toBe(reason)
      expect.soft(i18n.global.te(`admin.accounts.opencodeGo.errors.${reason}`, language)).toBe(true)
    }
    const warn = i18n.global.missingWarn
    const fallbackWarn = i18n.global.fallbackWarn
    try {
      i18n.global.fallbackWarn = false
      i18n.global.missingWarn = false
      expect(render('unknown_diagnostic')).toBe('unknown_diagnostic')
    } finally {
      i18n.global.fallbackWarn = fallbackWarn
      i18n.global.missingWarn = warn
    }
  })
})
