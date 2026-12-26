import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import ru from '@/i18n/locales/ru'
import EmailTemplateEditor from '../EmailTemplateEditor.vue'

vi.mock('@/api', () => {
  const template = { subject: 'Cyber Policy Notice', html: '<p>Provider message</p>' }
  return {
    adminAPI: {
      settings: {
        getEmailTemplates: async () => ({
          locales: ['en', 'zh'],
          events: [{
            value: 'content_moderation.cyber_policy_notice',
            label: 'Cyber policy notice',
            description: 'Sent when a request is blocked.',
            category: 'risk_control',
          }],
        }),
        getEmailTemplate: async () => template,
        previewEmailTemplate: async () => template,
      },
    },
  }
})

vi.mock('@/stores', () => ({
  useAppStore: () => ({ showError: vi.fn() }),
}))

describe('EmailTemplateEditor', () => {
  it('translates the policy event while keeping the selected email language', async () => {
    const i18n = createI18n({ legacy: false, locale: 'ru', messages: { ru } })
    const wrapper = mount(EmailTemplateEditor, { global: { plugins: [i18n] } })
    try {
      await flushPromises()
      expect(wrapper.get('#email-template-event option').text()).toBe('Блокировка по правилам кибербезопасности')
      expect(wrapper.text()).toContain('провайдер заблокировал запрос по правилам кибербезопасности')
      expect(wrapper.get<HTMLSelectElement>('#email-template-locale').element.value).toBe('en')
      expect(wrapper.get<HTMLInputElement>('#email-template-subject').element.value).toBe('Cyber Policy Notice')
    } finally {
      wrapper.unmount()
    }
  })
})
