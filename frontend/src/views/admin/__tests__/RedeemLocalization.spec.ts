import { flushPromises, mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { i18n, loadLocaleMessages } from '@/i18n'
import RedeemView from '../RedeemView.vue'

const list = vi.hoisted(() => vi.fn())
const generate = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin', () => ({
  adminAPI: { redeem: { list, generate }, groups: { getAll: vi.fn().mockResolvedValue([]) } }
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))

it('renders code amounts, days and status labels without losing the underlying values', async () => {
  const previous = i18n.global.locale.value
  await Promise.all([loadLocaleMessages('ru'), loadLocaleMessages('en'), loadLocaleMessages('zh')])
  const items = [
    { id: 1, type: 'balance', value: 1234.5, status: 'unused' },
    { id: 2, type: 'balance', value: 0.00000001, status: 'active' },
    { id: 3, type: 'subscription', value: 0, validity_days: 1, status: 'used' },
    { id: 4, type: 'subscription', value: 0, validity_days: 22, status: 'future_status' },
    { id: 5, type: 'subscription', value: 0, validity_days: 0, status: 'expired' }
  ]
  list.mockResolvedValue({ items, total: items.length, page: 1, page_size: 20, pages: 1 })
  i18n.global.locale.value = 'ru'
  const wrapper = mount(RedeemView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="table" /></div>' },
        DataTable: {
          inheritAttrs: false,
          props: ['data'],
          template: `<div v-for="row in data" :key="row.id">
            <slot name="cell-value" :row="row" :value="row.value" />
            <slot name="cell-status" :row="row" :value="row.status" />
          </div>`
        },
        ConfirmDialog: true, Select: true, Icon: true, Teleport: true
      }
    }
  })
  try {
    await flushPromises()
    for (const locale of ['ru', 'en', 'zh', 'ru'] as const) {
      i18n.global.locale.value = locale
      await nextTick()
      const text = wrapper.text().replace(/\s/g, ' ')
      expect.soft(text).not.toContain('admin.redeem.status.')
      expect.soft(text).toContain('future_status')
      if (locale === 'ru') {
        expect.soft(text).toContain('1 234,50 $')
        expect.soft(text).toContain('0,00000001 $')
        expect.soft(text).toContain('1 день')
        expect.soft(text).toContain('22 дня')
        expect.soft(text).toContain('30 дней')
        expect.soft(text).toContain('Активен')
      } else {
        expect.soft(text).toContain('$1234.50')
      }
    }
    expect(items[1].value).toBe(0.00000001)
  } finally {
    wrapper.unmount()
    i18n.global.locale.value = previous
  }
})

async function openGenerator(language: 'ru' | 'en' | 'zh') {
  await loadLocaleMessages(language)
  i18n.global.locale.value = language
  list.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 0 })
  generate.mockReset().mockResolvedValue([])
  const wrapper = mount(RedeemView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /></div>' },
        Select: {
          props: ['modelValue', 'options'],
          template: `<select :value="modelValue" @change="$emit('update:modelValue', $event.target.value)">
            <option v-for="item in options" :key="item.value" :value="item.value">{{ item.label }}</option>
          </select>`
        },
        ConfirmDialog: true, Icon: true, Teleport: true
      }
    }
  })
  await flushPromises()
  await wrapper.get('button.btn-primary').trigger('click')
  return wrapper
}

it.each([
  ['ru', '1,25', 1.25], ['ru', '1.25', 1.25], ['ru', '0,01', 0.01],
  ['en', '1.25', 1.25], ['zh', '1.25', 1.25]
] as const)('generates the entered %s balance amount %s without changing the count', async (language, value, amount) => {
  const previous = i18n.global.locale.value
  const wrapper = await openGenerator(language)
  try {
    const input = wrapper.get<HTMLInputElement>('form input')
    await input.setValue(value)
    expect(input.element.value).toBe(value)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(generate).toHaveBeenCalledWith(1, 'balance', amount, undefined, undefined, undefined)
  } finally {
    wrapper.unmount()
    i18n.global.locale.value = previous
  }
})

it('rejects ambiguous balance input and keeps concurrency and subscription durations numeric', async () => {
  const previous = i18n.global.locale.value
  const wrapper = await openGenerator('ru')
  try {
    for (const value of ['0', '', '0,001', '5,0.0', '1 250', '-10', '7,']) {
      await wrapper.get('form input').setValue(value)
      await wrapper.get('form').trigger('submit')
      await flushPromises()
      expect(generate).not.toHaveBeenCalled()
      expect(wrapper.get('form [role="alert"]').text()).toContain('0,01')
    }
    await wrapper.get('form select').setValue('subscription')
    expect(wrapper.get('form input').attributes('type')).toBe('number')
    expect(wrapper.get<HTMLInputElement>('form input').element.value).toBe('30')
    await wrapper.get('form select').setValue('concurrency')
    const concurrency = wrapper.get('form input')
    expect(concurrency.attributes('type')).toBe('number')
    expect(concurrency.attributes('step')).toBe('1')
    await concurrency.setValue('3')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(generate).toHaveBeenCalledWith(1, 'concurrency', 3, undefined, undefined, undefined)
  } finally {
    wrapper.unmount()
    i18n.global.locale.value = previous
  }
})
