import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { AdminUser } from '@/types'
import UserPlatformQuotaCell from '@/components/user/UserPlatformQuotaCell.vue'
import UserPlatformQuotaModal from '../UserPlatformQuotaModal.vue'

const calls = vi.hoisted(() => ({
  getPlatformQuotas: vi.fn(),
  updatePlatformQuotas: vi.fn(),
  resetPlatformQuotaWindow: vi.fn(),
  showSuccess: vi.fn(),
}))
vi.mock('@/api/admin', () => ({ adminAPI: { users: calls } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess: calls.showSuccess }) }))

const originalLocale = i18n.global.locale.value
const quota = {
  platform: 'openai' as const, daily_limit_usd: 10, weekly_limit_usd: 15.5, monthly_limit_usd: null,
  daily_usage_usd: 0.0042, weekly_usage_usd: 1.75, monthly_usage_usd: 1234.56
}
enableAutoUnmount(afterEach)
afterEach(() => {
  vi.clearAllMocks()
  vi.restoreAllMocks()
  i18n.global.locale.value = originalLocale
})

async function open() {
  await Promise.all([loadLocaleMessages('ru'), loadLocaleMessages('en')])
  i18n.global.locale.value = 'ru'
  calls.getPlatformQuotas.mockResolvedValue({ platform_quotas: [quota] })
  calls.resetPlatformQuotaWindow.mockResolvedValue({ platform_quotas: [{ ...quota, weekly_usage_usd: 0 }] })
  const wrapper = mount(UserPlatformQuotaModal, {
    props: { show: false, user: { id: 99, email: 'user@example.test' } as AdminUser },
    global: {
      plugins: [i18n],
      stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } }
    }
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('platform quota controls and consumption', () => {
  it('distinguishes clearing the form from removing saved limits, and zero from an empty field', async () => {
    const wrapper = await open()
    expect(wrapper.text()).toMatch(/Пустое поле[^.]*лимит/)
    expect(wrapper.text()).toMatch(/0[^.]*с баланса/)
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    await wrapper.findAll('button').find(b => b.text().startsWith('Очистить'))!.trigger('click')
    expect(confirm.mock.calls[0][0]).toMatch(/только после сохранения/i)
    expect(confirm.mock.calls[0][0]).toContain('без сохранения')
    expect(calls.updatePlatformQuotas).not.toHaveBeenCalled()
    expect(calls.resetPlatformQuotaWindow).not.toHaveBeenCalled()
  })

  it('gives each field and reset button a distinct name, without changing its request', async () => {
    const wrapper = await open()
    const row = wrapper.findAll('tbody tr').find(r => r.find('td').text() === 'openai')!
    const names = row.findAll('input, button').map(node => node.attributes('aria-label'))
    expect(new Set(names).size).toBe(6)
    expect(names.every(name => name?.includes('openai'))).toBe(true)
    const reset = row.findAll('button')[1]
    expect(reset.attributes('aria-label')).toMatch(/недельный счётчик/)
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    await reset.trigger('click')
    await flushPromises()
    expect(confirm.mock.calls[0][0]).toMatch(/недельный счётчик.*openai.*сразу/)
    expect(calls.resetPlatformQuotaWindow).toHaveBeenCalledWith(99, 'openai', 'weekly')
    expect(calls.showSuccess).toHaveBeenCalledWith(expect.stringMatching(/openai.*недельный счётчик/))
    expect(calls.updatePlatformQuotas).not.toHaveBeenCalled()
    for (const locale of ['en', 'zh', 'ru'] as const) {
      await loadLocaleMessages(locale)
      i18n.global.locale.value = locale
      await nextTick()
      expect(reset.attributes('aria-label')).toContain('openai')
      expect(reset.attributes('aria-label')).toContain(i18n.global.t('admin.users.platformQuota.windowWeekly'))
    }
  })

  it('keeps a sub-cent amount visible in the list and dialog without changing numeric input', async () => {
    const wrapper = await open()
    const row = wrapper.findAll('tbody tr').find(r => r.find('td').text() === 'openai')!
    expect(row.text()).toContain('0,0042 / 1,75 / 1\u00a0234,56')
    expect(row.findAll('input')[1].element.value).toBe('15.5')
    i18n.global.locale.value = 'en'
    await nextTick()
    expect(row.text()).toContain('0.00 / 1.75 / 1234.56')
    i18n.global.locale.value = 'ru'
    await nextTick()
    const cell = mount(UserPlatformQuotaCell, {
      props: { quotas: [quota] }, global: { plugins: [i18n] }
    })
    expect(cell.text()).toContain('0,0042/10')
    expect(cell.text()).toContain('1,75/15,5')
    expect(cell.text()).toContain('1\u00a0234,56/—')
    await loadLocaleMessages('en')
    i18n.global.locale.value = 'en'
    await nextTick()
    expect(cell.text()).toContain('1.75/15.5')
  })
})
