import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import ModelMappingAutoExtendToggle from '../ModelMappingAutoExtendToggle.vue'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params?.models !== undefined ? `${key}:${String(params.models)}` : key,
    }),
  }
})

describe('ModelMappingAutoExtendToggle', () => {
  it('toggles the opt-in flag', async () => {
    const wrapper = mount(ModelMappingAutoExtendToggle, { props: { modelValue: false } })
    const toggle = wrapper.get('[data-testid="model-mapping-auto-extend-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await toggle.trigger('click')

    expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([true])
  })

  it('shows the last run reported by the job', () => {
    const wrapper = mount(ModelMappingAutoExtendToggle, {
      props: {
        modelValue: true,
        state: { checked_at: '2026-12-14T05:20:00Z', last_added: ['gpt-6.3-astra', 7] },
      },
    })

    expect(wrapper.get('[data-testid="model-mapping-auto-extend-last-run"]').text()).toBe(
      'admin.accounts.modelMappingAutoExtendLastRun:gpt-6.3-astra',
    )
  })

  it('hides the last run line before the first check', () => {
    const wrapper = mount(ModelMappingAutoExtendToggle, { props: { modelValue: true, state: {} } })

    expect(wrapper.find('[data-testid="model-mapping-auto-extend-last-run"]').exists()).toBe(false)
  })
})
