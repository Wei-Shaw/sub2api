import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const {
  createAccountMock,
  exchangeCodeMock,
  generateAuthUrlMock,
  showSuccessMock,
  showWarningMock,
  showErrorMock
} = vi.hoisted(() => ({
  createAccountMock: vi.fn(),
  exchangeCodeMock: vi.fn(),
  generateAuthUrlMock: vi.fn(),
  showSuccessMock: vi.fn(),
  showWarningMock: vi.fn(),
  showErrorMock: vi.fn()
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showWarning: showWarningMock,
    showError: showErrorMock
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    isSimpleMode: false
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
    accounts: {
      create: createAccountMock,
      exchangeCode: exchangeCodeMock,
      generateAuthUrl: generateAuthUrlMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false })
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: {
      list: vi.fn().mockResolvedValue([])
    },
    grok: {
      getCapabilities: vi.fn().mockResolvedValue({ password_auth_enabled: false })
    }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn().mockResolvedValue([])
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

import CreateAccountModal from '../CreateAccountModal.vue'
import { ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN } from '@/utils/anthropicAuthInput'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const GroupSelectorStub = defineComponent({
  name: 'GroupSelector',
  props: { modelValue: { type: Array, default: () => [] } },
  emits: ['update:modelValue'],
  template:
    '<button type="button" data-testid="select-groups" @click="$emit(\'update:modelValue\', [11, 12])">groups</button>'
})

function mountModal() {
  return mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        ConfirmDialog: true,
        Select: true,
        Icon: true,
        PlatformIcon: true,
        ProxySelector: true,
        ProxyAdBanner: true,
        GroupSelector: GroupSelectorStub,
        ModelWhitelistSelector: true,
        QuotaLimitCard: true,
        HelpTooltip: true,
        UpstreamGroupSyncButton: true
      }
    }
  })
}

async function advanceToAnthropicSetupTokenStep2(wrapper: ReturnType<typeof mountModal>, name = 'CLI Setup') {
  await wrapper.get('input[data-tour="account-form-name"]').setValue(name)
  await wrapper.get('input[type="radio"][value="setup-token"]').setValue(true)
  await wrapper.get('[data-testid="select-groups"]').trigger('click')
  await wrapper.get('form#create-account-form').trigger('submit.prevent')
  await flushPromises()
}

describe('CreateAccountModal Anthropic direct Setup Token', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    createAccountMock.mockResolvedValue({ id: 1 })
    generateAuthUrlMock.mockResolvedValue({
      auth_url: 'https://claude.ai/oauth/authorize',
      session_id: 'sess-1'
    })
  })

  it('creates a single setup-token account with normalized credentials and preserved settings', async () => {
    const wrapper = mountModal()
    await advanceToAnthropicSetupTokenStep2(wrapper, 'My CLI Account')

    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)
    await wrapper.get('[data-testid="direct-setup-token-input"]').setValue('sk-ant-oat01-single-token')
    await wrapper.get('[data-testid="direct-setup-token-submit"]').trigger('click')
    await flushPromises()

    expect(createAccountMock).toHaveBeenCalledTimes(1)
    const payload = createAccountMock.mock.calls[0][0]
    expect(payload.name).toBe('My CLI Account')
    expect(payload.platform).toBe('anthropic')
    expect(payload.type).toBe('setup-token')
    expect(payload.group_ids).toEqual([11, 12])
    expect(payload.auto_pause_on_expired).toBe(true)
    expect(payload.credentials).toMatchObject({
      access_token: 'sk-ant-oat01-single-token',
      token_type: 'Bearer',
      scope: 'user:inference',
      expires_in: ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN
    })
    expect(typeof payload.credentials.expires_at).toBe('number')
    expect(payload.credentials.expires_at).toBeGreaterThan(Math.floor(Date.now() / 1000) + 31_000_000)
    expect(showSuccessMock).toHaveBeenCalledWith('admin.accounts.accountCreated')
    expect(wrapper.emitted('created')).toHaveLength(1)
    expect(wrapper.emitted('close')).toHaveLength(1)
    wrapper.unmount()
  })

  it('supports batch creation with numbered names and reports partial success', async () => {
    createAccountMock
      .mockResolvedValueOnce({ id: 1 })
      .mockRejectedValueOnce({ response: { data: { detail: 'duplicate token' } } })

    const wrapper = mountModal()
    await advanceToAnthropicSetupTokenStep2(wrapper, 'Batch CLI')

    await wrapper.get('[data-testid="input-method-setup-token"]').setValue(true)
    await wrapper
      .get('[data-testid="direct-setup-token-input"]')
      .setValue('sk-ant-oat01-first\nsk-ant-oat01-second')

    expect(wrapper.get('[data-testid="setup-token-count-badge"]').text()).toContain('"count":2')
    await wrapper.get('[data-testid="direct-setup-token-submit"]').trigger('click')
    await flushPromises()

    expect(createAccountMock).toHaveBeenCalledTimes(2)
    expect(createAccountMock.mock.calls[0][0].name).toBe('Batch CLI #1')
    expect(createAccountMock.mock.calls[0][0].credentials.access_token).toBe('sk-ant-oat01-first')
    expect(createAccountMock.mock.calls[1][0].name).toBe('Batch CLI #2')
    expect(createAccountMock.mock.calls[1][0].credentials.access_token).toBe('sk-ant-oat01-second')

    expect(showWarningMock).toHaveBeenCalledWith(
      'admin.accounts.oauth.batchPartialSuccess:{"success":1,"failed":1}'
    )
    expect(wrapper.emitted('created')).toHaveLength(1)
    expect(wrapper.emitted('close')).toBeUndefined()
    wrapper.unmount()
  })

  it('blocks manual code exchange when user pastes sk-ant-oat01- into Manual Auth', async () => {
    const wrapper = mountModal()
    await advanceToAnthropicSetupTokenStep2(wrapper, 'Manual Mismatch')

    // Generate auth url so session_id exists
    const genBtn = wrapper
      .findAll('button')
      .find((b) => b.text().includes('admin.accounts.oauth.generateAuthUrl'))
    expect(genBtn).toBeDefined()
    await genBtn!.trigger('click')
    await flushPromises()

    await wrapper.get('textarea').setValue('sk-ant-oat01-wrong-place')
    await flushPromises()

    expect(wrapper.get('[data-testid="manual-auth-validation-error"]').text()).toContain(
      'admin.accounts.oauth.manualSetupTokenMismatch'
    )

    const completeBtn = wrapper
      .findAll('button')
      .find((b) => b.text().includes('admin.accounts.oauth.completeAuth'))
    expect(completeBtn).toBeDefined()
    expect((completeBtn!.element as HTMLButtonElement).disabled).toBe(true)
    expect(exchangeCodeMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
