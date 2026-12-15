import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { defineComponent, h, ref } from 'vue'
import ClientIdentityEditor from '../ClientIdentityEditor.vue'
import type { ClientIdentityConfig } from '../credentialsBuilder'

const i18n = createI18n({
  legacy: false,
  locale: 'en',
  missingWarn: false,
  fallbackWarn: false,
  messages: { en: {} }
})

function mountEditor(initial: ClientIdentityConfig) {
  const model = ref<ClientIdentityConfig>({ ...initial })
  const Host = defineComponent({
    setup: () => () =>
      h(ClientIdentityEditor, {
        modelValue: model.value,
        'onUpdate:modelValue': (next: ClientIdentityConfig) => {
          model.value = next
        }
      })
  })
  const wrapper = mount(Host, {
    global: {
      plugins: [i18n],
      stubs: { Icon: true }
    }
  })
  return { wrapper, model }
}

describe('ClientIdentityEditor', () => {
  it('renders claude_code preset with version input and live preview', async () => {
    const { wrapper, model } = mountEditor({
      preset: 'claude_code',
      version: '',
      userAgent: ''
    })

    expect(wrapper.get('[data-testid="client-identity-preview"]').text()).toContain(
      'claude-cli/<auto> (external, cli)'
    )

    const versionInput = wrapper.get('[data-testid="client-identity-version-input"]')
    await versionInput.setValue('2.1.400')
    expect(model.value.version).toBe('2.1.400')
    expect(wrapper.get('[data-testid="client-identity-preview"]').text()).toContain(
      'claude-cli/2.1.400 (external, cli)'
    )

    await versionInput.setValue('invalid-ver')
    expect(wrapper.find('[data-testid="client-identity-error"]').exists()).toBe(true)
  })

  it('switches to codex_cli and custom presets and validates custom UA', async () => {
    const { wrapper, model } = mountEditor({
      preset: 'claude_code',
      version: '2.1.400',
      userAgent: ''
    })

    await wrapper.get('[data-testid="client-identity-preset-codex_cli"]').trigger('click')
    expect(model.value).toEqual({ preset: 'codex_cli', version: '', userAgent: '' })
    expect(wrapper.get('[data-testid="client-identity-preview"]').text()).toContain(
      'codex_cli_rs/<auto>'
    )

    await wrapper.get('[data-testid="client-identity-preset-custom"]').trigger('click')
    expect(model.value.preset).toBe('custom')
    expect(wrapper.find('[data-testid="client-identity-error"]').exists()).toBe(true)

    await wrapper.get('[data-testid="client-identity-custom-ua-input"]').setValue('RelayAgent/1.0')
    expect(model.value.userAgent).toBe('RelayAgent/1.0')
    expect(wrapper.find('[data-testid="client-identity-error"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="client-identity-preview"]').text()).toContain('RelayAgent/1.0')
  })
})
