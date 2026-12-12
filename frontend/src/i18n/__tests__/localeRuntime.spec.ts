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
  })
})
