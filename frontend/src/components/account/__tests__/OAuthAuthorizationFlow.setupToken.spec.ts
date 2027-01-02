import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import OAuthAuthorizationFlow from '../OAuthAuthorizationFlow.vue'

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copied: false,
    copyToClipboard: vi.fn()
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    grok: {
      getCapabilities: vi.fn().mockResolvedValue({ password_auth_enabled: false })
    }
  }
}))

function mountFlow(props: Record<string, unknown> = {}) {
  return mount(OAuthAuthorizationFlow, {
    props: {
      addMethod: 'setup-token',
      platform: 'anthropic',
      showCookieOption: true,
      showSetupTokenOption: true,
      allowMultiple: true,
      ...props
    },
    global: {
      stubs: {
        Icon: true
      }
    }
  })
}

describe('OAuthAuthorizationFlow Anthropic direct Setup Token', () => {
  it('shows direct setup_token option only when platform is anthropic and addMethod is setup-token', async () => {
    const wrapper = mountFlow()
    expect(wrapper.find('[data-testid="input-method-setup-token"]').exists()).toBe(true)

    await wrapper.setProps({ addMethod: 'oauth' })
    expect(wrapper.find('[data-testid="input-method-setup-token"]').exists()).toBe(false)

    await wrapper.setProps({ addMethod: 'setup-token', platform: 'openai' })
    expect(wrapper.find('[data-testid="input-method-setup-token"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('resets inputMethod from setup_token back to manual when addMethod switches to oauth', async () => {
    const wrapper = mountFlow()
    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)
    expect((wrapper.vm as any).inputMethod).toBe('setup_token')

    await wrapper.setProps({ addMethod: 'oauth' })
    expect((wrapper.vm as any).inputMethod).toBe('manual')
    wrapper.unmount()
  })

  it('shows batch count badge and emits direct-setup-token on valid sk-ant-oat01- input', async () => {
    const wrapper = mountFlow({ allowMultiple: true })
    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)

    const textarea = wrapper.get('[data-testid="direct-setup-token-input"]')
    await textarea.setValue('sk-ant-oat01-first\nsk-ant-oat01-second')

    expect(wrapper.get('[data-testid="setup-token-count-badge"]').text()).toContain('"count":2')
    expect(wrapper.get('[data-testid="setup-token-batch-hint"]').text()).toContain('"count":2')
    expect(wrapper.find('[data-testid="setup-token-validation-error"]').exists()).toBe(false)

    const submit = wrapper.get('[data-testid="direct-setup-token-submit"]')
    expect((submit.element as HTMLButtonElement).disabled).toBe(false)
    await submit.trigger('click')

    expect(wrapper.emitted('direct-setup-token')).toEqual([
      ['sk-ant-oat01-first\nsk-ant-oat01-second']
    ])
    wrapper.unmount()
  })

  it('shows mismatch/prefix guidance and blocks submit across setup_token, cookie, and manual inputs', async () => {
    const wrapper = mountFlow({ allowMultiple: false })

    // 1. Direct setup_token input validation
    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)
    const setupInput = wrapper.get('[data-testid="direct-setup-token-input"]')
    const setupSubmit = wrapper.get('[data-testid="direct-setup-token-submit"]')

    await setupInput.setValue('sk-ant-sid01-session')
    expect(wrapper.get('[data-testid="setup-token-validation-error"]').text()).toContain(
      'admin.accounts.oauth.setupTokenSessionKeyMismatch'
    )
    expect((setupSubmit.element as HTMLButtonElement).disabled).toBe(true)

    await setupInput.setValue('abc#state')
    expect(wrapper.get('[data-testid="setup-token-validation-error"]').text()).toContain(
      'admin.accounts.oauth.setupTokenAuthCodeMismatch'
    )
    expect((setupSubmit.element as HTMLButtonElement).disabled).toBe(true)

    await setupInput.setValue('invalid-token')
    expect(wrapper.get('[data-testid="setup-token-validation-error"]').text()).toContain(
      'admin.accounts.oauth.setupTokenInvalidPrefix'
    )
    expect((setupSubmit.element as HTMLButtonElement).disabled).toBe(true)

    await setupInput.setValue('sk-ant-oat01-one\nsk-ant-oat01-two')
    expect(wrapper.get('[data-testid="setup-token-validation-error"]').text()).toContain(
      'admin.accounts.oauth.setupTokenSingleOnly'
    )
    expect((setupSubmit.element as HTMLButtonElement).disabled).toBe(true)

    // 2. Cookie input mismatch guidance
    await wrapper.get('input[type="radio"][value="cookie"]').setValue(true)
    const cookieTextarea = wrapper.get('textarea')
    const cookieSubmit = wrapper.get('[data-testid="cookie-auth-submit"]')

    await cookieTextarea.setValue('sk-ant-oat01-token')
    expect(wrapper.get('[data-testid="cookie-validation-error"]').text()).toContain(
      'admin.accounts.oauth.cookieSetupTokenMismatch'
    )
    expect((cookieSubmit.element as HTMLButtonElement).disabled).toBe(true)

    await cookieTextarea.setValue('code#state')
    expect(wrapper.get('[data-testid="cookie-validation-error"]').text()).toContain(
      'admin.accounts.oauth.cookieAuthCodeMismatch'
    )
    expect((cookieSubmit.element as HTMLButtonElement).disabled).toBe(true)

    // 3. Manual auth code mismatch guidance
    await wrapper.get('input[type="radio"][value="manual"]').setValue(true)
    const manualTextarea = wrapper.get('textarea')

    await manualTextarea.setValue('sk-ant-oat01-token')
    expect(wrapper.get('[data-testid="manual-auth-validation-error"]').text()).toContain(
      'admin.accounts.oauth.manualSetupTokenMismatch'
    )

    await manualTextarea.setValue('sk-ant-sid01-session')
    expect(wrapper.get('[data-testid="manual-auth-validation-error"]').text()).toContain(
      'admin.accounts.oauth.manualSessionKeyMismatch'
    )

    wrapper.unmount()
  })
})
