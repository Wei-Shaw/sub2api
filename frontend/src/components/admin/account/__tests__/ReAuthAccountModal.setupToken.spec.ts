import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'
import ReAuthAccountModal from '../ReAuthAccountModal.vue'
import { ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN } from '@/utils/anthropicAuthInput'

const { accounts, showSuccessMock, showErrorMock } = vi.hoisted(() => ({
  accounts: {
    applyOAuthCredentials: vi.fn(),
    exchangeCode: vi.fn(),
    generateAuthUrl: vi.fn()
  },
  showSuccessMock: vi.fn(),
  showErrorMock: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts,
    grok: {
      getCapabilities: vi.fn().mockResolvedValue({ password_auth_enabled: false })
    }
  }
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copied: false,
    copyToClipboard: vi.fn()
  })
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showError: showErrorMock
  })
}))

function mountReAuthModal(account: Account) {
  return mount(ReAuthAccountModal, {
    props: { show: true, account },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Icon: true
      }
    }
  })
}

describe('ReAuthAccountModal Anthropic direct Setup Token', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    accounts.generateAuthUrl.mockResolvedValue({
      auth_url: 'https://claude.ai/oauth/authorize',
      session_id: 'sess-reauth'
    })
  })

  it('shows direct setup_token only for Anthropic setup-token and resets to manual when switching to oauth', async () => {
    const account = { id: 9, name: 'Claude Setup', platform: 'anthropic', type: 'setup-token' } as Account
    const wrapper = mountReAuthModal(account)

    expect(wrapper.find('[data-testid="input-method-setup-token"]').exists()).toBe(true)
    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)
    expect(wrapper.find('[data-testid="direct-setup-token-input"]').exists()).toBe(true)

    // Switch addMethod back to oauth -> direct setup_token disappears and resets to manual
    await wrapper.get('input[type="radio"][value="oauth"]').setValue(true)
    await flushPromises()
    expect(wrapper.find('[data-testid="input-method-setup-token"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="direct-setup-token-input"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('re-authorizes single setup-token via applyOAuthCredentials and clears stale refresh_token', async () => {
    const account = { id: 10, name: 'Claude OAuth', platform: 'anthropic', type: 'oauth' } as Account
    const updated = { ...account, type: 'setup-token', status: 'active' }
    accounts.applyOAuthCredentials.mockResolvedValue(updated)

    const wrapper = mountReAuthModal(account)
    await wrapper.get('input[type="radio"][value="setup-token"]').setValue(true)
    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)
    await wrapper.get('[data-testid="direct-setup-token-input"]').setValue('sk-ant-oat01-reauth-token')
    await wrapper.get('[data-testid="direct-setup-token-submit"]').trigger('click')
    await flushPromises()

    expect(accounts.applyOAuthCredentials).toHaveBeenCalledTimes(1)
    expect(accounts.applyOAuthCredentials).toHaveBeenCalledWith(10, {
      type: 'setup-token',
      credentials: expect.objectContaining({
        access_token: 'sk-ant-oat01-reauth-token',
        token_type: 'Bearer',
        scope: 'user:inference',
        expires_in: ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN,
        refresh_token: ''
      })
    })
    expect(showSuccessMock).toHaveBeenCalledWith('admin.accounts.reAuthorizedSuccess')
    expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
    expect(wrapper.emitted('close')).toHaveLength(1)
    wrapper.unmount()
  })

  it('blocks multi-line setup-token input and mismatched prefixes in single-token re-auth', async () => {
    const account = { id: 11, name: 'Claude Setup', platform: 'anthropic', type: 'setup-token' } as Account
    const wrapper = mountReAuthModal(account)

    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)
    const input = wrapper.get('[data-testid="direct-setup-token-input"]')
    const submit = wrapper.get('[data-testid="direct-setup-token-submit"]')

    await input.setValue('sk-ant-oat01-one\nsk-ant-oat01-two')
    expect(wrapper.get('[data-testid="setup-token-validation-error"]').text()).toContain(
      'admin.accounts.oauth.setupTokenSingleOnly'
    )
    expect((submit.element as HTMLButtonElement).disabled).toBe(true)

    await input.setValue('sk-ant-sid01-cookie')
    expect(wrapper.get('[data-testid="setup-token-validation-error"]').text()).toContain(
      'admin.accounts.oauth.setupTokenSessionKeyMismatch'
    )
    expect((submit.element as HTMLButtonElement).disabled).toBe(true)
    expect(accounts.applyOAuthCredentials).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
