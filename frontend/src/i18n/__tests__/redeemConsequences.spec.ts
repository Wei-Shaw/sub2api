import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { i18n, setLocale } from '@/i18n'
import type { AdminUser, User } from '@/types'
import RedeemView from '@/views/user/RedeemView.vue'
import ProfileInfoCard from '@/components/user/profile/ProfileInfoCard.vue'
import UserBalanceHistoryModal from '@/components/admin/user/UserBalanceHistoryModal.vue'

const mocks = vi.hoisted(() => ({
  user: null as User | null,
  redeem: vi.fn(),
  getHistory: vi.fn(),
  getUserBalanceHistory: vi.fn(),
  refreshUser: vi.fn(),
  showSuccess: vi.fn(),
  showWarning: vi.fn(),
  showError: vi.fn(),
}))
vi.mock('@/api', () => ({
  redeemAPI: mocks,
  authAPI: { getPublicSettings: async () => ({}) },
}))
vi.mock('@/api/admin', () => ({ adminAPI: { users: mocks } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => mocks }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => mocks }))
vi.mock('@/stores/subscriptions', () => ({ useSubscriptionStore: () => ({}) }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ customMenuItems: [] }) }))
vi.mock('@/router', () => ({ default: { currentRoute: { value: { params: {}, meta: {} } } } }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/user/profile/ProfileAvatarCard.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/components/user/profile/ProfileEditForm.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/components/user/profile/ProfileIdentityBindingsSection.vue', () => ({ default: { template: '<div />' } }))

const global = {
  plugins: [i18n],
  stubs: {
    Icon: true,
    BaseDialog: {
      props: ['show', 'title'],
      template: '<section v-if="show"><header>{{ title }}</header><slot /></section>',
    },
    Select: {
      props: ['options'],
      template: '<select><option v-for="o in options" :value="o.value">{{o.label}}</option></select>',
    },
  },
}

const user = { id: 8, email: 'user@example.test', balance: 9, created_at: '2025-01-02T03:04:05Z' }
function record(id: number, type: string, value: number) {
  return { id, type, value, code: 'TEST-CODE-' + id, used_at: '2025-03-04T05:06:07Z' }
}

enableAutoUnmount(afterEach)
beforeEach(async () => {
  vi.clearAllMocks()
  mocks.user = { ...user, concurrency: 2 } as User
  mocks.getHistory.mockResolvedValue({ items: [], total: 0 })
  await setLocale('ru')
})
afterEach(() => {
  localStorage.removeItem('sub2api_locale')
  document.documentElement.removeAttribute('lang')
  document.title = ''
})

describe('displayed limits and redemption records', () => {
  it.each([
    [0, 'Без лимита', 'Без лимита'],
    [1, '1 запрос', '1'],
    [22, '22 запроса', '22'],
    [111, '111 запросов', '111'],
    [undefined, 'Нет данных', 'Нет данных'],
  ] as const)('distinguishes an actual concurrency limit of %s from missing data', async (value, requests, metric) => {
    mocks.user = { ...user, concurrency: value } as User
    const redeem = mount(RedeemView, { global })
    const profile = mount(ProfileInfoCard, { global, props: { user: mocks.user } })
    await flushPromises()
    expect(redeem.get('.card').text()).toContain('Лимит одновременных запросов: ' + requests)
    expect(profile.get('[data-testid="profile-overview-metric-concurrency"] p:last-child').text()).toBe(metric)
  })

  it('does not imply an unlimited account before user data arrives', async () => {
    mocks.user = null
    const redeem = mount(RedeemView, { global })
    const profile = mount(ProfileInfoCard, { global, props: { user: null } })
    await flushPromises()
    expect(redeem.get('.card').text()).toContain('Лимит одновременных запросов: Нет данных')
    expect(profile.get('[data-testid="profile-overview-metric-concurrency"] p:last-child').text()).toBe('Нет данных')
  })

  it('updates both current limits on a language change, but does not relabel a signed history delta', async () => {
    mocks.user = { ...user, concurrency: 0 } as User
    mocks.getHistory.mockResolvedValue({ items: [record(1, 'concurrency', 2)], total: 1 })
    const redeem = mount(RedeemView, { global })
    const profile = mount(ProfileInfoCard, { global, props: { user: mocks.user } })
    await flushPromises()
    expect(redeem.text()).toContain('+2 запроса')
    for (const [locale, unlimited] of [['en', 'Unlimited'], ['zh', '不限制'], ['ru', 'Без лимита']]) {
      await setLocale(locale)
      await flushPromises()
      expect(redeem.get('.card').text()).toContain(unlimited)
      expect(profile.get('[data-testid="profile-overview-metric-concurrency"]').text()).toContain(unlimited)
    }
  })

  it.each([
    ['balance', -7, 'Корректировка баланса по коду', '-7,00'],
    ['concurrency', -2, 'Корректировка лимита одновременных запросов по коду', '-2'],
  ] as const)('describes a negative %s code in the result and both histories', async (type, value, label, amount) => {
    const item = record(1, type, value)
    const page = { items: [item], total: 1 }
    mocks.redeem.mockResolvedValue(item)
    mocks.getHistory.mockResolvedValue(page)
    mocks.getUserBalanceHistory.mockResolvedValue(page)
    const redeem = mount(RedeemView, { global })
    await flushPromises()
    await redeem.get('#code').setValue(item.code)
    await redeem.get('form').trigger('submit')
    await flushPromises()
    expect(mocks.redeem).toHaveBeenCalledTimes(1)
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(redeem.text().split(label)).toHaveLength(3)
    expect(redeem.text()).toContain(label + ': ' + amount)
    const admin = mount(UserBalanceHistoryModal, { global, props: { user: user as AdminUser, show: false } })
    await admin.setProps({ show: true })
    await flushPromises()
    expect(admin.text()).toContain(label)
  })

  it('distinguishes the overall top-up total from transfers of affiliate rewards', async () => {
    const items = [record(1, 'balance', 15), record(2, 'admin_balance', 4), record(3, 'admin_balance', -7),
      record(4, 'affiliate_balance', 6), record(5, 'admin_concurrency', -2)]
    mocks.getUserBalanceHistory.mockResolvedValue({ items, total: items.length, total_recharged: 19 })
    const admin = mount(UserBalanceHistoryModal, { global, props: { user: user as AdminUser, show: false } })
    await admin.setProps({ show: true })
    await flushPromises()
    expect(admin.get('header').text()).toBe('История операций пользователя')
    expect(admin.get('option[value="affiliate_balance"]').text()).toBe('Перевод вознаграждения')
    expect(admin.text()).toContain('Партнёрское вознаграждение переведено на баланс')
    expect(admin.text()).toMatch(/Пополнения без вознаграждений:\s*\$?\s*19[,.]00/)
    expect(admin.text()).toContain('Списание с баланса (администратор)')
  })
})
