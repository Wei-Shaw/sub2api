import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { Account } from '@/types'
import CodexManifestAccountsField from '@/components/admin/group/CodexManifestAccountsField.vue'
import AccountTestModal from '@/components/admin/account/AccountTestModal.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: { accounts: { getAvailableModels: vi.fn(async () => [
    { id: 'gemini-2.5-flash-image', display_name: 'Gemini Flash Image' }
  ]) } }
}))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))

const original = i18n.global.locale.value
afterEach(() => {
  i18n.global.locale.value = original
  vi.unstubAllGlobals()
})

async function select(language: 'ru' | 'en' | 'zh') {
  await loadLocaleMessages(language)
  i18n.global.locale.value = language
  await nextTick()
}

it('names the search and unpin controls in the current language; unpinning only changes the selected IDs', async () => {
  await select('ru')
  const config = { enabled: true, account_ids: [5, 6], fallback_to_scheduler: false }
  const wrapper = mount(CodexManifestAccountsField, {
    props: { groupId: 7, modelValue: config, accountNames: { 5: 'Example' } },
    global: { plugins: [i18n], stubs: { Icon: true, Toggle: true } }
  })
  const unpin = wrapper.get('[data-testid="codex-manifest-selected-tags"] button')
  try {
    const labels = { ru: 'Открепить аккаунт № 5', en: 'Unpin account 5', zh: '取消固定账号 5' }
    for (const language of ['ru', 'en', 'zh', 'ru'] as const) {
      await select(language)
      expect.soft(unpin.attributes('aria-label')).toBe(labels[language])
      expect.soft(wrapper.get('[data-testid="codex-manifest-search"]').attributes('aria-label'))
        .toBe(i18n.global.t('admin.groups.codexModelsManifest.accounts'))
    }
    await unpin.trigger('click')
    expect(wrapper.emitted('update:modelValue')?.[0]?.[0]).toEqual({ ...config, account_ids: [6] })
  } finally {
    wrapper.unmount()
  }
})

async function diagnostic(response: Response) {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
  const wrapper = mount(AccountTestModal, {
    props: {
      show: false,
      account: { id: 42, name: 'Example', platform: 'gemini', type: 'apikey', status: 'active' } as Account
    },
    global: {
      plugins: [i18n],
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: true, TextArea: true, Icon: true, Teleport: true
      }
    }
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  const start = wrapper.findAll('button').find(btn => btn.text() === i18n.global.t('admin.accounts.startTest'))
  expect(start).toBeDefined()
  await start!.trigger('click')
  await flushPromises()
  return wrapper
}

describe.each(['ru', 'en', 'zh'] as const)('account test (%s)', (language) => {
  it('localizes a generated HTTP error and preserves the exact status code', async () => {
    await select(language)
    const wrapper = await diagnostic(new Response(null, { status: 503 }))
    try {
      expect(wrapper.text()).toContain(i18n.global.t('admin.accounts.status.active'))
      expect(wrapper.text()).toContain({
        ru: 'Сервер вернул код HTTP 503.', en: 'The server returned HTTP 503.', zh: '服务器返回了 HTTP 503。'
      }[language])
    } finally {
      wrapper.unmount()
    }
  })

  it('has a named button for opening and closing the test image', async () => {
    await select(language)
    const wrapper = await diagnostic(new Response([
      'data: {"type":"test_start","model":"gemini-2.5-flash-image"}',
      'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}',
      'data: {"type":"test_complete","success":true}', ''
    ].join('\n')))
    try {
      const thumbnail = wrapper.get('img')
      expect(thumbnail.attributes('alt')).toBe(i18n.global.t('admin.accounts.imagePreviewAlt', { index: 1 }))
      expect.soft(thumbnail.element.parentElement?.tagName).toBe('BUTTON')
      await thumbnail.trigger('click')
      const preview = wrapper.findAll('img')[1]
      expect(preview.attributes('alt')).toBe(i18n.global.t('admin.accounts.imageLightboxAlt'))
      const close = preview.element.previousElementSibling!
      expect.soft(close.getAttribute('aria-label')).toBe(i18n.global.t('common.close'))
    } finally {
      wrapper.unmount()
    }
  })
})
