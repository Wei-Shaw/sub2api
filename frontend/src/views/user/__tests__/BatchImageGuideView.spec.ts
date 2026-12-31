import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { describe, expect, it, vi } from 'vitest'
import en from '@/i18n/locales/en/batchImage'
import ru from '@/i18n/locales/ru/batchImage'
import zh from '@/i18n/locales/zh/batchImage'
import BatchImageGuideView from '../BatchImageGuideView.vue'

const { copyToClipboard } = vi.hoisted(() => ({ copyToClipboard: vi.fn() }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard }) }))
vi.mock('@/api', () => ({ keysAPI: { list: async () => ({ items: [] }) } }))
vi.mock('@/api/batchImage', () => ({}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ apiBaseUrl: 'https://example.test/api/', fetchPublicSettings: vi.fn() })
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))

async function render() {
  const i18n = createI18n({ legacy: false, locale: 'ru', messages: { ru, en, zh }, missingWarn: false, fallbackWarn: false })
  const wrapper = mount(BatchImageGuideView, {
    global: {
      plugins: [i18n],
      stubs: {
        TablePageLayout: { template: '<div><slot name="filters" /></div>' },
        BaseDialog: {
          props: ['show'],
          template: '<section v-if="show" role="dialog"><slot /><slot name="footer" /></section>'
        },
        Icon: true,
        SearchInput: true,
        teleport: true
      }
    }
  })
  await flushPromises()
  return { wrapper, i18n }
}

describe('Batch image guide', () => {
  it('copies the visible instructions after a language switch and preserves the request format', async () => {
    const { wrapper, i18n } = await render()
    try {
      await wrapper.findAll('button').find(button => button.text() === ru.batchImage.actions.usageGuide)!.trigger('click')
      for (const [locale, description] of [['ru', 'Используйте'], ['zh', '当用户'], ['en', 'Use this skill']] as const) {
        i18n.global.locale.value = locale
        await nextTick()
        const dialog = wrapper.get('[role="dialog"]')
        const text = dialog.get('textarea').element.value
        expect(text).toContain(`name: sub2api-batch-image\ndescription: ${description}`)
        if (locale !== 'zh') expect(text).not.toMatch(/\p{Script=Han}/u)
        expect(text).toContain('GET https://example.test/api/v1/images/batches/{id}/download')
        const body = JSON.parse(text.slice(text.indexOf('\n{\n'), text.indexOf('\n}\n') + 2))
        expect(body.items[0]).toMatchObject({ custom_id: 'img_001', output_count: 1, reference_images: [{ id: 'face', type: 'subject', mime_type: 'image/png' }] })
        await dialog.get('button.btn-primary').trigger('click')
        expect(copyToClipboard).toHaveBeenLastCalledWith(text, expect.any(String))
      }
    } finally {
      wrapper.unmount()
    }
  })

  it('names each filter and announces the selected download state across languages', async () => {
    const { wrapper, i18n } = await render()
    try {
      const filters = wrapper.findAll('button[aria-haspopup]')
      expect(filters.map(button => button.attributes('aria-label'))).toEqual([
        'API-ключ: Все API-ключи', 'Статус задания: Все статусы', 'Статус скачивания: Все статусы скачивания'
      ])
      await filters[2].trigger('click')
      await wrapper.findAll('[role="option"]').find(option => option.text() === 'Не скачано')!.trigger('click')
      expect(filters[2].attributes('aria-label')).toBe('Статус скачивания: Не скачано')
      i18n.global.locale.value = 'en'
      await nextTick()
      expect(filters[2].attributes('aria-label')).toBe('Download status: Not downloaded')
    } finally {
      wrapper.unmount()
    }
  })
})
