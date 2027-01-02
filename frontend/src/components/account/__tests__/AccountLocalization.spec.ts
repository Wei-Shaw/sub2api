import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { Account } from '@/types'
import AccountCapacityCell from '../AccountCapacityCell.vue'
import BulkEditAccountModal from '../BulkEditAccountModal.vue'

const { showError, bulkUpdate } = vi.hoisted(() => ({ showError: vi.fn(), bulkUpdate: vi.fn() }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { bulkUpdate } } }))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn() }))

const original = i18n.global.locale.value
afterEach(() => {
  i18n.global.locale.value = original
  vi.clearAllMocks()
})

describe.each(['ru', 'en', 'zh'] as const)('account localization (%s)', (locale) => {
  it('keeps the complete character list both inline and on submit', async () => {
    await loadLocaleMessages(locale)
    i18n.global.locale.value = locale
    const wrapper = mount(BulkEditAccountModal, {
      props: {
        show: true, accountIds: [1, 2], selectedPlatforms: ['anthropic'],
        selectedTypes: ['apikey'], proxies: [], groups: []
      },
      global: {
        plugins: [i18n, createPinia()],
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          ConfirmDialog: true, Select: true, ProxySelector: true, GroupSelector: true,
          ModelWhitelistSelector: true, Icon: true
        }
      }
    })
    try {
      await wrapper.get('#bulk-edit-header-override-enabled').setValue(true)
      await wrapper.get('#bulk-edit-header-override-body > button').trigger('click')
      const body = wrapper.get('#bulk-edit-header-override-body')
      const addRow = body.findAll('button').find(btn =>
        btn.text().includes(i18n.global.t('admin.accounts.headerOverride.addRow'))
      )
      expect(addRow).toBeDefined()
      await addRow!.trigger('click')
      await body.get('input[type="text"]').setValue('bad name')
      const inline = body.get('[data-testid="header-override-row-error"]').text()
      await wrapper.get('#bulk-edit-account-form').trigger('submit')
      await flushPromises()
      expect(bulkUpdate).not.toHaveBeenCalled()
      expect(showError).toHaveBeenCalledWith(inline)
      expect(inline).toContain("!#$%&'*+-.^_`|~")
    } finally {
      wrapper.unmount()
    }
  })

  it('keeps both RPM states and the buffer at each boundary', async () => {
    await loadLocaleMessages(locale)
    i18n.global.locale.value = locale
    const account = {
      platform: 'anthropic', type: 'oauth', concurrency: 1, current_rpm: 100,
      base_rpm: 100, rpm_sticky_buffer: 20, rpm_strategy: 'tiered'
    } as Account
    const wrapper = mount(AccountCapacityCell, { props: { account }, global: { plugins: [i18n] } })
    const sticky = wrapper.get('[title]').attributes('title')
    await wrapper.setProps({ account: { ...account, current_rpm: 119 } })
    expect(wrapper.get('[title]').attributes('title')).toBe(sticky)
    await wrapper.setProps({ account: { ...account, current_rpm: 120 } })
    const blocked = wrapper.get('[title]').attributes('title')
    expect(sticky).not.toBe(blocked)
    expect(sticky).toContain('20')
    expect(blocked).toContain('20')
    wrapper.unmount()
  })
})
