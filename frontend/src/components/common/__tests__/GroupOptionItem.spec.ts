import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'

import GroupOptionItem from '../GroupOptionItem.vue'
import { i18n } from '@/i18n'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ cachedPublicSettings: null }),
}))

describe('GroupOptionItem description layout', () => {
  it('shows the same localized rate in options and selected badges', async () => {
    const previous = i18n.global.locale.value
    i18n.global.locale.value = 'ru'
    const wrapper = mount(GroupOptionItem, {
      props: { name: 'Север', platform: 'openai', rateMultiplier: 1.5 },
      global: { stubs: { GroupBadge: true } },
    })
    try {
      expect(wrapper.text()).toContain('1,5×')
      await wrapper.setProps({ userRateMultiplier: 0.875 })
      expect(wrapper.text()).toContain('1,5×')
      expect(wrapper.text()).toContain('0,875×')
      expect(wrapper.text()).not.toContain('1.5x')
    } finally {
      wrapper.unmount()
      i18n.global.locale.value = previous
    }
  })

  it('applies multiline and overflow-safe text styles', () => {
    const description = 'First section\nvery-long-unbroken-description-value-that-must-not-overflow'
    const wrapper = mount(GroupOptionItem, {
      props: {
        name: 'Example group',
        platform: 'openai',
        description,
      },
      global: {
        stubs: {
          GroupBadge: true,
        },
      },
    })

    const descriptionElement = wrapper
      .findAll('span')
      .find((element) => element.text() === description)

    expect(descriptionElement).toBeDefined()
    expect(descriptionElement?.classes()).toContain('whitespace-pre-line')
    expect(descriptionElement?.classes()).toContain('[overflow-wrap:anywhere]')
    expect(descriptionElement?.classes()).toContain('line-clamp-3')
    expect(wrapper.find('[title]').attributes('title')).toBe(description)
  })
})
