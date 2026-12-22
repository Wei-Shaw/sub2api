import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import Pagination from '../Pagination.vue'
import en from '@/i18n/locales/en/dashboard'
import ru from '@/i18n/locales/ru/dashboard'
import zh from '@/i18n/locales/zh/dashboard'

describe('Pagination with a lower bound from the server', () => {
  it.each([
    ['zh', '显示第 1 至 20 项，至少 21 项', '第 1 页，至少 2 页', '显示第 1 至 20 项，共 21 项', '第 1 / 2 页', '下一页'],
    ['en', 'Showing 1 to 20 of at least 21 results', 'Page 1 of at least 2', 'Showing 1 to 20 of 21 results', 'Page 1 of 2', 'Next'],
    ['ru', 'Показано 1–20, всего не менее 21', 'Страница 1, всего не менее 2', 'Показано 1–20 из 21', 'Страница 1 из 2', 'Вперёд']
  ])('distinguishes exact and lookahead totals on mobile and desktop (%s)', async (locale, minimum, pages, exact, exactPages, next) => {
    const wrapper = mount(Pagination, {
      props: { page: 1, pageSize: 20, total: 21, totalIsLowerBound: true, showPageSizeSelector: false },
      global: {
        plugins: [createI18n({ legacy: false, locale, messages: { en, ru, zh } })],
        stubs: { Icon: true, Select: true }
      }
    })
    expect(wrapper.get('p').text()).toBe(minimum)
    expect(wrapper.text()).toContain(pages)
    await wrapper.get(`button[aria-label="${next}"]`).trigger('click')
    expect(wrapper.emitted('update:page')).toEqual([[2]])

    await wrapper.setProps({ totalIsLowerBound: false })
    expect(wrapper.get('p').text()).toBe(exact)
    expect(wrapper.text()).toContain(exactPages)
    expect(wrapper.text()).not.toContain(minimum)
  })
})
