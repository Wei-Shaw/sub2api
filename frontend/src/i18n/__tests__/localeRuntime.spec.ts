import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/router', () => ({
  default: { currentRoute: { value: { name: 'Setup', params: {}, meta: { titleKey: 'setup.title' } } } }
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ siteName: 'Sub2API' }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isAdmin: false }) }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))

const localeKey = 'sub2api_locale'

afterEach(() => {
  localStorage.removeItem(localeKey)
  document.documentElement.removeAttribute('lang')
  document.title = ''
  vi.restoreAllMocks()
  vi.resetModules()
})

// Import after changing browser state because the initial locale is chosen at module load.
describe('locale selection', () => {
  it('uses Russian browser preferences and an initialized English fallback', async () => {
    vi.spyOn(window.navigator, 'language', 'get').mockReturnValue('ru-RU')
    const { getLocale, i18n, initI18n } = await import('../index')
    await initI18n()

    expect(getLocale()).toBe('ru')
    expect(document.documentElement.lang).toBe('ru')
    expect(i18n.global.t('setup.title')).toBe('Настройка Sub2API')
    i18n.global.mergeLocaleMessage('en', { fallbackProbe: 'English fallback' })
    expect(i18n.global.t('fallbackProbe', {}, { missingWarn: false, fallbackWarn: false })).toBe('English fallback')
  })

  it('switches the UI language and restores it after a fresh initialization', async () => {
    vi.spyOn(window.navigator, 'language', 'get').mockReturnValue('zh-CN')
    const { getLocale, i18n, initI18n, setLocale } = await import('../index')
    await initI18n()
    expect(getLocale()).toBe('zh')
    expect(i18n.global.t('home.login')).toBe('登录')

    await setLocale('en')
    expect(i18n.global.t('home.login')).toBe('Login')
    await setLocale('ru')
    await setLocale('unsupported')
    expect(document.title).toBe('Настройка Sub2API - Sub2API')
    expect(document.documentElement.lang).toBe('ru')
    expect(localStorage.getItem(localeKey)).toBe('ru')

    vi.resetModules()
    const restored = await import('../index')
    await restored.initI18n()
    expect(restored.getLocale()).toBe('ru')
    expect(restored.i18n.global.t('setup.title')).toBe('Настройка Sub2API')
  })
})

describe('Russian count forms', () => {
  it('inflects request limits and subscription days without losing signs', async () => {
    localStorage.setItem(localeKey, 'ru')
    const { i18n, initI18n } = await import('../index')
    await initI18n()
    for (const [count, requests, days] of [
      [1, 'запрос', 'день'], [2, 'запроса', 'дня'], [11, 'запросов', 'дней'],
      [21, 'запрос', 'день'], [22, 'запроса', 'дня'], [25, 'запросов', 'дней']
    ] as const) {
      expect(i18n.global.t('redeem.requests', { value: '+' + count }, count)).toBe('+' + count + ' ' + requests)
      for (const key of ['redeem.days', 'redeem.subscriptionDays']) {
        expect(i18n.global.t(key, { days: String(count) }, count)).toBe(count + ' ' + days)
      }
    }
  })
  it('inflects account counts in groups, proxies and the group selector', async () => {
    localStorage.setItem(localeKey, 'ru')
    const { i18n, initI18n } = await import('../index')
    await initI18n()
    const { formatGroupRate } = await import('@/utils/formatters')
    expect(formatGroupRate(0.035)).toBe('0,035×')
    expect(formatGroupRate(0)).toBe('0×')
    const forms = [
      [0, 'аккаунтов'], [1, 'аккаунт'], [2, 'аккаунта'], [5, 'аккаунтов'],
      [11, 'аккаунтов'], [14, 'аккаунтов'], [21, 'аккаунт'], [22, 'аккаунта'], [25, 'аккаунтов']
    ] as const
    for (const [count, unit] of forms) {
      expect(i18n.global.t('admin.groups.accountsUnit', count)).toBe(unit)
      expect(i18n.global.t('admin.groups.accountsCount', { count })).toBe(`${count} ${unit}`)
      expect(i18n.global.t('admin.groups.rateAndAccounts', { rate: formatGroupRate(1.5), count }))
        .toBe(`Коэффициент 1,5× · ${count} ${unit}`)
    }
  })
  it.each([
    [0, '0 моделей'], [1, '1 модель'], [2, '2 модели'], [4, '4 модели'],
    [5, '5 моделей'], [11, '11 моделей'], [21, '21 модель'],
    [22, '22 модели'], [25, '25 моделей'], [101, '101 модель'],
    [1.5, '1,5 модели']
  ])('renders %s correctly', async (count, expected) => {
    localStorage.setItem(localeKey, 'ru')
    const { i18n, initI18n } = await import('../index')
    await initI18n()
    expect(i18n.global.t('admin.accounts.modelCount', { count: count.toLocaleString('ru-RU') }, count)).toBe(expected)
    if (Number.isInteger(count) && count > 0) {
      expect(i18n.global.t('monitorCommon.extraModelsCount', { n: count })).toBe(`+ ${expected}`)
    }
  })

  it('uses the right form for image counts in the request history', async () => {
    localStorage.setItem(localeKey, 'ru')
    // The i18n module reads the saved locale at import time.
    const { i18n, initI18n } = await import('../index')
    await initI18n()
    const forms = [
      [0, 'изображений'], [1, 'изображение'], [2, 'изображения'], [5, 'изображений'],
      [11, 'изображений'], [21, 'изображение'], [22, 'изображения'], [25, 'изображений'],
    ] as const
    expect(forms.map(([count]) => i18n.global.t('usage.imageQuantity', { count }, count)))
      .toEqual(forms.map(([count, unit]) => `${count} ${unit}`))
  })
})

describe('OpenAI account copy', () => {
  it.each(['en', 'zh', 'ru'] as const)('renders new account controls and hints in %s', async (locale) => {
    localStorage.setItem(localeKey, locale)
    // Load after setting the saved locale so initialization starts in that locale.
    const { i18n, initI18n } = await import('../index')
    await initI18n()

    for (const key of [
      'openai.ignoreDefaultServiceTierDowngrade',
      'openai.ignoreDefaultServiceTierDowngradeDesc',
      'openai.ignoreDefaultServiceTierDowngradeCustomBaseUrlHint',
      'autoResetCredit.condition5h',
      'autoResetCredit.condition7d',
      'autoResetCredit.conditionRequired',
      'autoResetCredit.thresholdHint',
    ]) {
      const path = `admin.accounts.${key}`
      expect(i18n.global.te(path, locale), path).toBe(true)
      const message = i18n.global.t(path)
      expect(message.trim(), path).not.toBe('')
      expect(message, path).not.toBe(path)
    }
  })
})
