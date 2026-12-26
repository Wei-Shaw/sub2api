import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountTableFilters from '../AccountTableFilters.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

describe('AccountTableFilters', () => {
  const mountFilters = (filters: Record<string, unknown> = {}) =>
    mount(AccountTableFilters, {
      props: {
        searchQuery: '',
        filters: {
          platform: '',
          type: '',
          status: '',
          privacy_mode: '',
          group: '',
          ...filters
        },
        groups: []
      },
      global: {
        stubs: {
          SearchInput: {
            props: ['modelValue', 'placeholder'],
            template: '<input data-testid="search-input" :value="modelValue" />'
          },
          Select: {
            props: ['modelValue', 'options'],
            template: '<select :value="modelValue"></select>'
          },
          Icon: true
        }
      }
    })

  it('collapses filter dropdowns on mobile by default and toggles open on click', async () => {
    const wrapper = mountFilters()

    const toggle = wrapper.get('[data-testid="mobile-filters-toggle"]')
    const selects = wrapper.get('[data-testid="account-filter-selects"]')
    expect(toggle.attributes('aria-expanded')).toBe('false')
    expect(selects.classes()).toContain('hidden')
    expect(wrapper.find('[data-testid="mobile-filters-badge"]').exists()).toBe(false)

    await toggle.trigger('click')
    expect(toggle.attributes('aria-expanded')).toBe('true')
    expect(selects.classes()).toContain('grid')
  })

  it('shows active filter count badge and resets all filters cleanly', async () => {
    const wrapper = mountFilters({ platform: 'openai', status: 'active' })

    expect(wrapper.get('[data-testid="mobile-filters-badge"]').text()).toBe('2')

    await wrapper.get('[data-testid="mobile-filters-toggle"]').trigger('click')
    await wrapper.get('[data-testid="mobile-filters-reset"]').trigger('click')

    expect(wrapper.emitted('update:filters')?.[0]?.[0]).toMatchObject({
      platform: '',
      type: '',
      status: '',
      privacy_mode: '',
      group: ''
    })
    expect(wrapper.emitted('change')).toHaveLength(1)
  })
})
