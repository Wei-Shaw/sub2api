import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import ModelIcon from '../ModelIcon.vue'

describe('ModelIcon', () => {
  it.each([
    'kimi-k3.2-flash',
    'k3.2-flash',
    'kimi-code/K3.2-FLASH',
    'k3.1-pro',
    'k3.1-pro-highspeed',
    'k3',
    'k3-256k',
    'moonshot-v1-32k'
  ])('renders Moonshot icon for %s', (model) => {
    const wrapper = mount(ModelIcon, { props: { model } })
    const path = wrapper.find('svg.model-icon path')
    expect(path.exists()).toBe(true)
    expect(path.attributes('fill')).toBe('#16191E')
  })

  it.each(['k3.2', 'k3.2-flash-preview', 'k3.1', 'foo-k3-bar'])('falls back for unknown bare alias %s', (model) => {
    const wrapper = mount(ModelIcon, { props: { model } })
    expect(wrapper.find('svg.model-icon').exists()).toBe(false)
    expect(wrapper.find('.model-icon-fallback').exists()).toBe(true)
  })
})
