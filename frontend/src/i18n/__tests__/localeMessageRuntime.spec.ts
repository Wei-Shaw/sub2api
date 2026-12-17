import { afterEach, expect, it, vi } from 'vitest'
import { baseCompile } from '@intlify/message-compiler'
import { i18n, loadLocaleMessages } from '@/i18n'
import { extractApiErrorMessage } from '@/utils/apiError'
import { formatDate, formatDateTimeLocalInput, parseDateTimeLocalInput } from '@/utils/format'
import ru from '../locales/ru'

const original = i18n.global.locale.value
const counts = [0, 1, 2, 4, 5, 11, 12, 13, 14, 21, 22, 25, 101, 111]
afterEach(() => {
  i18n.global.locale.value = original
  vi.restoreAllMocks()
})

function leaves(obj: Record<string, unknown>, prefix = ''): [string, string][] {
  return Object.entries(obj).flatMap(([part, value]): [string, string][] => {
    const key = prefix ? prefix + '.' + part : part
    return typeof value === 'string' ? [[key, value]] : leaves(value as Record<string, unknown>, key)
  })
}

it.each(['ru', 'en', 'zh'] as const)('renders every interpolation and plural branch in %s', async locale => {
  await loadLocaleMessages(locale)
  const composer = i18n.global
  composer.locale.value = locale
  const warnings = vi.spyOn(console, 'warn')
  const rules = new Intl.PluralRules(locale)
  const failures: string[] = []
  for (const [key, text] of leaves(composer.getLocaleMessage(locale))) {
    if (!/[{}|@]/.test(text)) continue
    const { body } = baseCompile(text, { jit: true, location: false }).ast
    if (!body) throw new Error(key)
    const forms = 'cases' in body ? body.cases : [body]
    if (forms.length > 1 && forms.length !== (locale === 'ru' ? 3 : 2)) {
      failures.push(key + ': unexpected plural separator')
    }
    const names = forms.map(form => form.items.flatMap(item => {
      if ('index' in item) return ['#' + item.index]
      return 'key' in item && typeof item.key === 'string' ? [item.key] : []
    }))
    const all = [...new Set(names.flat())]
    for (const n of forms.length > 1 ? counts : [1]) {
      const provided = Object.fromEntries(all.map(name => [name, '‹' + name + '›']))
      const args = all.some(name => name.startsWith('#')) ? all.map(name => provided[name]) : provided
      const result = Array.isArray(args) ? composer.t(key, args) : composer.t(key, args, n)
      if (!result.trim() || result === key || all.some(name => !result.includes(provided[name]))) {
        failures.push(key + ': missing text or interpolation')
      }
      if (forms.length > 1) {
        const rule = rules.select(n)
        const branch = rule === 'one' ? 0 : locale === 'ru' && rule !== 'few' ? 2 : 1
        const expected = forms[branch]?.static ?? forms[branch]?.items.map(item => {
          if ('value' in item) return item.value
          if ('index' in item) return provided['#' + item.index]
          return typeof item.key === 'string' ? provided[item.key] : ''
        }).join('')
        if (result !== expected) failures.push(key + ': wrong form at ' + n)
      }
    }
  }
  expect(failures).toEqual([])
  expect(warnings.mock.calls.filter(([line]) => /Not found|Fall back to translate/.test(String(line)))).toEqual([])
}, 30000)

it('localizes known API codes and preserves unknown explanations and bulk account details', async () => {
  await loadLocaleMessages('ru')
  i18n.global.locale.value = 'ru'
  for (const reason of Object.keys(ru.errors.api)) {
    const error = { reason, metadata: { account_id: '13' }, message: 'server detail' }
    const text = extractApiErrorMessage(error)
    expect(text, reason).toContain(i18n.global.t('errors.api.' + reason, error.metadata))
    if (reason === 'OPENAI_BULK_TARGET_INVALID') {
      expect(text).toContain('13')
      expect(text).toContain(error.message)
    }
  }
  expect(extractApiErrorMessage({ reason: 'NEW_CODE', message: 'original detail' })).toBe('original detail')
})

it('keeps display dates separate from machine inputs across local midnight', async () => {
  await loadLocaleMessages('ru')
  i18n.global.locale.value = 'ru'
  const value = '2026-01-31T23:15:00Z'
  const options = { year: 'numeric', month: '2-digit', day: '2-digit' } as const
  expect(formatDate(value, { ...options, timeZone: 'UTC' })).toBe('31.01.2026')
  expect(formatDate(value, { ...options, timeZone: 'Europe/Vilnius' })).toBe('01.02.2026')
  const seconds = Date.parse(value) / 1000
  const local = formatDateTimeLocalInput(seconds)
  expect(local).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/)
  expect(parseDateTimeLocalInput(local)).toBe(seconds)
  expect(parseDateTimeLocalInput('2026-02-29T12:00')).toBeNull()
})
