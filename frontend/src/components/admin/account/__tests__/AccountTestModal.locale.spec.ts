import { DOMWrapper, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { expect, it, vi } from 'vitest'
import en from '@/i18n/locales/en'
import ru from '@/i18n/locales/ru'
import type { Account } from '@/types'
import AccountTestModal from '../AccountTestModal.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: { accounts: { getAvailableModels: vi.fn().mockResolvedValue([]) } }
}))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))

it('localizes a custom test-model option in the open picker without changing its ID', async () => {
  const i18n = createI18n({ legacy: false, locale: 'ru', fallbackLocale: false, messages: { en, ru } })
  const fetch = vi.fn()
  vi.stubGlobal('fetch', fetch)
  const wrapper = mount(AccountTestModal, {
    props: { show: false, account: { id: 99, name: 'Test', platform: 'openai', type: 'apikey', status: 'active' } as Account },
    global: {
      plugins: [i18n],
      stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' }, TextArea: true, Icon: true }
    }
  })
  try {
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.text()).toContain('В списке нет подходящих моделей для этого аккаунта.')
    await wrapper.get('button.select-trigger').trigger('click')
    const body = new DOMWrapper(document.body)
    const id = 'Fake-Model/v1'
    await body.get('.select-search-input').setValue('  ' + id + '  ')
    expect(body.get('[role="option"]').text()).toBe('Использовать модель "' + id + '"')
    i18n.global.locale.value = 'en'
    await nextTick()
    expect(body.get('[role="option"]').text()).toBe('Use model "' + id + '"')
    await body.get('[role="option"]').trigger('click')
    expect(wrapper.get('button.select-trigger').text()).toBe(id)
    expect(fetch).not.toHaveBeenCalled()
  } finally {
    wrapper.unmount()
    vi.unstubAllGlobals()
  }
})
