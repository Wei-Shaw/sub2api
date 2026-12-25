import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import {
  BUILTIN_PLATFORM_CATALOG,
  resetPlatformCatalog,
  setPlatformCatalog
} from '@/constants/platformCatalog'

const { updateAccountMock, checkMixedChannelRiskMock, previewUpstreamGroup, authIsSimpleMode, showErrorMock } = vi.hoisted(() => ({
  showErrorMock: vi.fn(),
  updateAccountMock: vi.fn(),
  previewUpstreamGroup: vi.fn(),
  checkMixedChannelRiskMock: vi.fn(),
  authIsSimpleMode: { value: true }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showSuccess: vi.fn(),
    showInfo: vi.fn()
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    get isSimpleMode() {
      return authIsSimpleMode.value
    }
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: updateAccountMock,
      previewUpstreamGroup,
      checkMixedChannelRisk: checkMixedChannelRiskMock
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: {
      list: vi.fn().mockResolvedValue([])
    }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn()
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

import EditAccountModal from '../EditAccountModal.vue'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: {
    show: {
      type: Boolean,
      default: false
    }
  },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const ModelWhitelistSelectorStub = defineComponent({
  name: 'ModelWhitelistSelector',
  props: {
    modelMappings: { type: Array, default: () => [] },
    modelValue: {
      type: Array,
      default: () => []
    }
  },
  emits: ['update:modelValue'],
  template: `
    <div>
      <button
        type="button"
        data-testid="rewrite-to-snapshot"
        @click="$emit('update:modelValue', ['gpt-5.2-2025-12-11'])"
      >
        rewrite
      </button>
      <span data-testid="model-whitelist-value">
        {{ Array.isArray(modelValue) ? modelValue.join(',') : '' }}
      </span>
    </div>
  `
})

const SelectStub = defineComponent({
  name: 'SelectStub',
  props: {
    modelValue: {
      type: [String, Number, Boolean, null],
      default: ''
    },
    options: {
      type: Array,
      default: () => []
    }
  },
  emits: ['update:modelValue'],
  template: `
    <select
      v-bind="$attrs"
      :value="modelValue"
      @change="$emit('update:modelValue', $event.target.value)"
    >
      <option v-for="option in options" :key="option.value" :value="option.value">
        {{ option.label }}
      </option>
    </select>
  `
})

const GroupSelectorStub = defineComponent({
  name: 'GroupSelector',
  props: {
    modelValue: {
      type: Array,
      default: () => []
    }
  },
  emits: ['update:modelValue'],
  template: `
    <div data-testid="group-selector">
      <button
        type="button"
        data-testid="set-shadow-group"
        @click="$emit('update:modelValue', [7])"
      >
        group
      </button>
    </div>
  `
})

function buildAccount() {
  return {
    id: 1,
    name: 'OpenAI Key',
    notes: '',
    platform: 'openai',
    type: 'apikey',
    credentials: {
      api_key: 'sk-test',
      base_url: 'https://api.openai.com',
      model_mapping: {
        'gpt-5.2': 'gpt-5.2'
      }
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function buildOpenAISparkShadowAccount() {
  const account = buildAccount()
  return {
    ...account,
    id: 4,
    name: 'OpenAI Spark Shadow',
    type: 'oauth',
    parent_account_id: 1,
    credentials: {
      access_token: 'parent-access-token',
      refresh_token: 'parent-refresh-token',
      api_key: 'sk-parent',
      base_url: 'https://api.openai.com',
      model_mapping: {
        'gpt-5.3-codex-spark': 'gpt-5.3-codex-spark'
      },
      compact_model_mapping: {
        'gpt-5.3-codex-spark': 'gpt-5.3-codex-spark-compact'
      }
    },
    group_ids: []
  } as any
}

function buildVertexAccount() {
  return {
    id: 2,
    name: 'Vertex SA',
    notes: '',
    platform: 'gemini',
    type: 'service_account',
    credentials: {
      service_account_json: '{"type":"service_account","client_email":"sa@example.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\\nMIIE\\n-----END PRIVATE KEY-----\\n"}',
      project_id: 'demo-project',
      client_email: 'sa@example.iam.gserviceaccount.com',
      location: 'us-central1',
      tier_id: 'vertex'
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function buildAntigravityAccount(projectId = 'configured-project') {
  return {
    id: 3,
    name: 'Antigravity OAuth',
    notes: '',
    platform: 'antigravity',
    type: 'oauth',
    credentials: {
      antigravity_project_id: projectId,
      model_mapping: {
        'gemini-2.5-flash': 'gemini-2.5-flash'
      }
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function buildGrokOAuthAccount() {
  return {
    id: 5,
    name: 'Grok OAuth',
    notes: '',
    platform: 'grok',
    type: 'oauth',
    credentials: {
      refresh_token: 'grok-rt',
      base_url: 'https://api.x.ai/v1',
      model_mapping: {
        'grok-latest': 'grok-4.3'
      }
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function buildGrokAPIKeyAccount() {
  return {
    ...buildAccount(),
    id: 6,
    name: 'Grok API Key',
    platform: 'grok',
    credentials: {},
    credentials_status: { has_api_key: true },
    concurrency: 2
  } as any
}

function buildOpenAISetupTokenAccount() {
  return {
    ...buildAccount(),
    type: 'setup-token',
    extra: {
      openai_oauth_responses_websockets_v2_mode: 'ctx_pool',
      openai_oauth_responses_websockets_v2_enabled: true
    }
  } as any
}

function buildOpenAIOAuthParentAccount() {
  return {
    ...buildAccount(),
    id: 7,
    name: 'OpenAI OAuth Parent',
    type: 'oauth',
    parent_account_id: null,
    credentials: { access_token: 'oauth-token' },
    extra: {}
  } as any
}

function mountModal(account = buildAccount(), renderGroupSelector = false) {
  return mount(EditAccountModal, {
    props: {
      show: true,
      account,
      proxies: [],
      groups: []
    },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        Select: SelectStub,
        Icon: true,
        ProxySelector: true,
        GroupSelector: renderGroupSelector ? false : GroupSelectorStub,
        ModelWhitelistSelector: ModelWhitelistSelectorStub
      }
    }
  })
}

describe('EditAccountModal', () => {
  beforeEach(() => {
    authIsSimpleMode.value = true
  })

  afterEach(() => vi.useRealTimers())

  it('uses the saved connection until the administrator changes the upstream', async () => {
    const account = buildAccount()
    account.notes = 'local notes'
    const wrapper = mountModal(account)
    const sync = wrapper.getComponent({ name: 'UpstreamGroupSyncButton' }).get('button')
    previewUpstreamGroup.mockResolvedValue({ name: 'Updated group' })
    await sync.trigger('click')
    await flushPromises()
    expect(previewUpstreamGroup).toHaveBeenLastCalledWith({ account_id: account.id }, expect.anything())
    expect(wrapper.get<HTMLInputElement>('[data-tour="edit-account-form-name"]').element.value).toBe('Updated group')
    expect(wrapper.get<HTMLTextAreaElement>('textarea').element.value).toBe('local notes')

    await wrapper.get('input[placeholder="https://api.openai.com"]').setValue('https://new-relay.example')
    expect(sync.element.disabled).toBe(true)
    await wrapper.get('input[type="password"]').setValue('replacement-key')
    await sync.trigger('click')
    expect(previewUpstreamGroup).toHaveBeenLastCalledWith({
      platform: 'openai', base_url: 'https://new-relay.example', api_key: 'replacement-key', proxy_id: null
    }, expect.anything())
    wrapper.unmount()
  })

  it.each(['apikey', 'oauth'])('can opt a passthrough %s account into model filtering without changing groups', async (type) => {
    const account = buildAccount()
    account.type = type
    account.extra = { openai_passthrough: true }
    account.group_ids = [17]
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
    const wrapper = mountModal(account)

    expect(wrapper.findComponent(ModelWhitelistSelectorStub).exists()).toBe(false)
    await wrapper.get('[data-testid="edit-openai-passthrough-model-filter"]').setValue(true)
    await wrapper.get('[data-testid="rewrite-to-snapshot"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload.extra.openai_passthrough).toBe(true)
    expect(payload.extra.openai_passthrough_model_filter).toBe(true)
    expect(payload.credentials.model_mapping).toEqual({ 'gpt-5.2-2025-12-11': 'gpt-5.2-2025-12-11' })
    expect(payload.group_ids).toEqual([17])
    wrapper.unmount()
  })

  it('loads the saved model filter and removes it when passthrough is disabled', async () => {
    const account = buildAccount()
    account.extra = { openai_passthrough: true, openai_passthrough_model_filter: true }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
    const wrapper = mountModal(account)

    expect(wrapper.get<HTMLInputElement>('[data-testid="edit-openai-passthrough-model-filter"]').element.checked).toBe(true)
    expect(wrapper.findComponent(ModelWhitelistSelectorStub).exists()).toBe(true)
    await wrapper.get('[data-testid="edit-openai-passthrough-toggle"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('openai_passthrough_model_filter')
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials.model_mapping).toEqual(account.credentials.model_mapping)
    wrapper.unmount()
  })

  it('passes existing non-identity mappings to the whitelist selector and preserves them on save', async () => {
    const account = buildAccount()
    account.credentials.model_mapping = { 'gpt-5.2': 'gpt-5.2', 'gpt-latest': 'deepseek-chat' }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
    const wrapper = mountModal(account)
    expect(wrapper.getComponent(ModelWhitelistSelectorStub).props('modelMappings')).toEqual([
      { from: 'gpt-latest', to: 'deepseek-chat' }
    ])
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.model_mapping).toEqual(account.credentials.model_mapping)
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, account: { ...account } })
    expect(wrapper.getComponent(ModelWhitelistSelectorStub).props('modelMappings')).toEqual([
      { from: 'gpt-latest', to: 'deepseek-chat' }
    ])
  })

  it('sets expiry presets from now instead of extending the saved expiry', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2028-02-29T12:34:00'))
    const account = buildAccount()
    account.expires_at = new Date('2030-06-15T09:00:00').getTime() / 1000
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
    const wrapper = mountModal(account)
    const input = wrapper.get<HTMLInputElement>('input[type="datetime-local"]')

    for (const [label, expected] of [
      ['payment.oneMonth', '2028-03-29T12:34'],
      ['payment.oneYear', '2029-02-28T12:34'],
    ]) {
      const button = wrapper.findAll('button').find((candidate) => candidate.text() === label)!
      expect(button.attributes('type')).toBe('button')
      await button.trigger('click')
      expect(input.element.value).toBe(expected)
      expect(updateAccountMock).not.toHaveBeenCalled()
    }

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.expires_at).toBe(new Date('2029-02-28T12:34:00').getTime() / 1000)
    wrapper.unmount()
  })

  it('can clear a selected expiry preset before saving the account', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
    const wrapper = mountModal(account)
    const button = wrapper.findAll('button').find((candidate) => candidate.text() === 'payment.oneYear')!
    await button.trigger('click')
    const input = wrapper.get<HTMLInputElement>('input[type="datetime-local"]')
    expect(input.element.value).not.toBe('')
    await input.setValue('')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.expires_at).toBe(0)
    wrapper.unmount()
  })

  it('allows removing assigned inactive groups and undoing the selection before saving', async () => {
    authIsSimpleMode.value = false
    const account = buildAccount()
    const activeGroup = {
      id: 1,
      name: 'Active group',
      platform: 'openai',
      status: 'active',
      subscription_type: 'standard',
      rate_multiplier: 1
    }
    const inactiveGroup = { ...activeGroup, id: 2, name: 'Paused group', status: 'inactive' }
    account.group_ids = [1, 2]
    account.groups = [
      { ...activeGroup, name: 'Outdated name' },
      inactiveGroup,
      inactiveGroup,
      { ...inactiveGroup, id: 3, name: 'Unassigned paused group' }
    ]
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account, true)
    await wrapper.setProps({ groups: [activeGroup] as any })
    const selector = wrapper.get('[data-tour="account-form-groups"]')
    expect(selector.findAll('input[type="checkbox"]').map(input => input.attributes('value')))
      .toEqual(['1', '2'])
    expect(selector.text()).toContain('Active group')
    expect(selector.text()).not.toContain('Outdated name')
    const pausedCheckbox = selector.get<HTMLInputElement>('input[value="2"]')
    expect(pausedCheckbox.element.checked).toBe(true)

    await pausedCheckbox.setValue(false)
    expect(selector.get<HTMLInputElement>('input[value="2"]').element.checked).toBe(false)
    await pausedCheckbox.setValue(true)
    expect(pausedCheckbox.element.checked).toBe(true)
    await pausedCheckbox.setValue(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.group_ids).toEqual([1])
    expect(account.group_ids).toEqual([1, 2])
  })

  it('reopening the same account rehydrates the OpenAI whitelist from props', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('gpt-5.2')

    await wrapper.get('[data-testid="rewrite-to-snapshot"]').trigger('click')
    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('gpt-5.2-2025-12-11')

    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })

    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('gpt-5.2')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.model_mapping).toEqual({
      'gpt-5.2': 'gpt-5.2'
    })
  })

  it('preserves OpenCode Zen account type and endpoints on submit', async () => {
    const account = buildAccount()
    account.platform = 'opencode_go'
    account.credentials = {
      api_key: 'sk-opencode',
      account_mode: 'zen',
      api_protocol: 'adaptive',
      base_url: 'https://opencode.ai/zen/v1',
      api_base_urls: {
        chat_completions: 'https://opencode.ai/zen/v1',
        anthropic: 'https://opencode.ai/zen',
        responses: 'https://opencode.ai/zen/v1'
      },
      protocol_rules: [
        { pattern: 'grok-*', protocol: 'responses' },
        { pattern: 'gpt-*', protocol: 'responses' },
        { pattern: 'muse-spark-*', protocol: 'responses' },
        { pattern: 'claude-*', protocol: 'anthropic' },
        { pattern: 'qwen*', protocol: 'anthropic' }
      ]
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      account_mode: 'zen',
      api_protocol: 'adaptive',
      base_url: 'https://opencode.ai/zen/v1',
      api_base_urls: {
        chat_completions: 'https://opencode.ai/zen/v1',
        anthropic: 'https://opencode.ai/zen',
        responses: 'https://opencode.ai/zen/v1'
      },
      protocol_rules: [
        { pattern: 'grok-*', protocol: 'responses' },
        { pattern: 'gpt-*', protocol: 'responses' },
        { pattern: 'muse-spark-*', protocol: 'responses' },
        { pattern: 'claude-*', protocol: 'anthropic' },
        { pattern: 'qwen*', protocol: 'anthropic' }
      ]
    })
  })

  it('edits the Ollama Cloud monthly credit in credits mode', async () => {
    const account = buildAccount()
    account.platform = 'ollama_cloud'
    account.credentials = {
      api_key: 'sk-ollama',
      account_mode: 'ollama_credits',
      api_protocol: 'chat_completions',
      base_url: 'https://ollama.com/v1',
      monthly_credit_usd: 60
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    const input = wrapper.get('[data-testid="edit-ollama-monthly-credit-usd"]')
    expect((input.element as HTMLInputElement).value).toBe('60')
    await input.setValue('300')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      account_mode: 'ollama_credits',
      monthly_credit_usd: 300
    })
  })

  it('drops the Ollama Cloud monthly credit in legacy mode', async () => {
    const account = buildAccount()
    account.platform = 'ollama_cloud'
    account.credentials = {
      api_key: 'sk-ollama',
      account_mode: 'ollama_legacy',
      api_protocol: 'chat_completions',
      base_url: 'https://ollama.com/v1',
      monthly_credit_usd: 60
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    expect(wrapper.find('[data-testid="edit-ollama-monthly-credit-usd"]').exists()).toBe(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const credentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(credentials).toMatchObject({ account_mode: 'ollama_legacy' })
    expect('monthly_credit_usd' in credentials).toBe(false)
  })

  it('treats a legacy OpenCode account without account_mode as GO', async () => {
    const account = buildAccount()
    account.platform = 'opencode_go'
    account.credentials = {
      api_key: 'sk-opencode',
      api_protocol: 'adaptive',
      base_url: 'https://opencode.ai/zen/go/v1',
      api_base_urls: {
        chat_completions: 'https://opencode.ai/zen/go/v1',
        anthropic: 'https://opencode.ai/zen/go',
        responses: 'https://opencode.ai/zen/go/v1'
      }
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      account_mode: 'go',
      api_protocol: 'adaptive',
      base_url: 'https://opencode.ai/zen/go/v1'
    })
  })

  describe('providers using the generic form', () => {
    beforeEach(() => {
      setPlatformCatalog({
        platforms: [
          ...BUILTIN_PLATFORM_CATALOG.platforms,
          {
            id: 'acme_router',
            display_name: 'Acme Router',
            gateway: 'openai',
            cn_provider: false,
            multi_protocol: {
              default_mode: 'standard',
              routing: 'by_model',
              modes: [
                {
                  mode: 'standard',
                  base_urls: {
                    chat_completions: 'https://api.acme-router.example/provider/v1',
                    anthropic: 'https://api.acme-router.example/provider'
                  },
                  protocol_rules: [{ pattern: 'claude-*', protocol: 'anthropic' }]
                },
                {
                  mode: 'team',
                  base_urls: {
                    chat_completions: 'https://team.acme-router.example/provider/v1',
                    anthropic: 'https://team.acme-router.example/provider'
                  },
                  protocol_rules: [{ pattern: 'sonnet-*', protocol: 'anthropic' }]
                }
              ]
            }
          }
        ],
        composite_precedence: [...BUILTIN_PLATFORM_CATALOG.composite_precedence, 'acme_router']
      })
      checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
    })

    afterEach(() => {
      resetPlatformCatalog()
    })

    function commandCodeAccount() {
      const account = buildAccount()
      account.platform = 'acme_router'
      account.credentials = {
        api_key: 'sk-cc',
        account_mode: 'standard',
        api_protocol: 'adaptive',
        base_url: 'https://relay.example.com/v1',
        api_base_urls: {
          chat_completions: 'https://relay.example.com/v1',
          anthropic: 'https://relay.example.com'
        },
        protocol_rules: [{ pattern: 'custom-*', protocol: 'anthropic' }]
      }
      updateAccountMock.mockReset().mockResolvedValue(account)
      return account
    }

    it('preserves stored endpoints and rules on submit', async () => {
      const wrapper = mountModal(commandCodeAccount())
      await wrapper.get('form#edit-account-form').trigger('submit.prevent')

      expect(updateAccountMock).toHaveBeenCalledTimes(1)
      expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
        account_mode: 'standard',
        api_protocol: 'adaptive',
        base_url: 'https://relay.example.com/v1',
        api_base_urls: {
          chat_completions: 'https://relay.example.com/v1',
          anthropic: 'https://relay.example.com'
        },
        protocol_rules: [{ pattern: 'custom-*', protocol: 'anthropic' }]
      })
      expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.api_base_urls).not.toHaveProperty('responses')
    })

    it('offers the provider modes and keeps customised endpoints when switching mode', async () => {
      const wrapper = mountModal(commandCodeAccount())
      const modeButtons = wrapper.get('[data-testid="edit-generic-account-mode"]').findAll('button')
      expect(modeButtons.map(button => button.text())).toEqual(['standard', 'team'])
      await modeButtons[1].trigger('click')
      await wrapper.get('form#edit-account-form').trigger('submit.prevent')

      expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
        account_mode: 'team',
        // 自定义端点与规则不是上一模式的默认值，切换模式时保留。
        api_base_urls: {
          chat_completions: 'https://relay.example.com/v1',
          anthropic: 'https://relay.example.com'
        },
        protocol_rules: [{ pattern: 'custom-*', protocol: 'anthropic' }]
      })
    })
  })

  it('preserves adaptive Kimi Responses endpoint on submit', async () => {
    const account = buildAccount()
    account.platform = 'kimi'
    account.credentials = {
      api_key: 'sk-kimi',
      account_mode: 'payg',
      api_protocol: 'adaptive',
      base_url: 'https://api.moonshot.cn/v1',
      api_base_urls: {
        chat_completions: 'https://api.moonshot.cn/v1',
        anthropic: 'https://api.moonshot.cn/anthropic',
        responses: 'https://api.moonshot.cn/v1'
      }
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      account_mode: 'payg',
      api_protocol: 'adaptive',
      base_url: 'https://api.moonshot.cn/v1',
      api_base_urls: {
        chat_completions: 'https://api.moonshot.cn/v1',
        anthropic: 'https://api.moonshot.cn/anthropic',
        responses: 'https://api.moonshot.cn/v1'
      }
    })
  })

  it('preserves adaptive GLM endpoints on submit', async () => {
    const account = buildAccount()
    account.platform = 'zhipu'
    account.credentials = {
      api_key: 'sk-glm',
      account_mode: 'coding',
      api_protocol: 'adaptive',
      base_url: 'https://open.bigmodel.cn/api/coding/paas/v4',
      api_base_urls: {
        chat_completions: 'https://open.bigmodel.cn/api/coding/paas/v4',
        anthropic: 'https://open.bigmodel.cn/api/anthropic'
      }
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      account_mode: 'coding',
      api_protocol: 'adaptive',
      base_url: 'https://open.bigmodel.cn/api/coding/paas/v4',
      api_base_urls: {
        chat_completions: 'https://open.bigmodel.cn/api/coding/paas/v4',
        anthropic: 'https://open.bigmodel.cn/api/anthropic'
      }
    })
  })

  it.each([
    ['explicit Chat Completions', 'chat_completions'],
    ['legacy missing protocol', undefined]
  ])('preserves a custom CN relay for %s accounts', async (_name, storedProtocol) => {
    const account = buildAccount()
    account.platform = 'zhipu'
    account.credentials = {
      api_key: 'sk-glm',
      account_mode: 'payg',
      base_url: 'https://relay.example.com/v1'
    }
    if (storedProtocol) {
      account.credentials.api_protocol = storedProtocol
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const submittedCredentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(submittedCredentials).toMatchObject({
      account_mode: 'payg',
      api_protocol: 'chat_completions',
      base_url: 'https://relay.example.com/v1'
    })
    expect(submittedCredentials).not.toHaveProperty('api_base_urls')
  })

  it('uses the legacy base_url when adaptive endpoints are missing', async () => {
    const account = buildAccount()
    account.platform = 'zhipu'
    account.credentials = {
      api_key: 'sk-glm',
      account_mode: 'payg',
      api_protocol: 'adaptive',
      base_url: 'https://relay.example.com/v1',
      api_base_urls: {
        chat_completions: '   '
      }
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      api_protocol: 'adaptive',
      base_url: 'https://relay.example.com/v1',
      api_base_urls: {
        chat_completions: 'https://relay.example.com/v1',
        anthropic: 'https://open.bigmodel.cn/api/anthropic'
      }
    })
  })

  it('carries a fixed Chat relay into Adaptive when the user switches protocols', async () => {
    const account = buildAccount()
    account.platform = 'zhipu'
    account.credentials = {
      api_key: 'sk-glm',
      account_mode: 'payg',
      api_protocol: 'chat_completions',
      base_url: 'https://relay.example.com/v1'
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    const adaptiveButton = wrapper
      .findAll('button')
      .find(button => button.text().includes('admin.accounts.cnProviders.apiProtocol.adaptive'))
    expect(adaptiveButton).toBeDefined()
    await adaptiveButton!.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      api_protocol: 'adaptive',
      base_url: 'https://relay.example.com/v1',
      api_base_urls: {
        chat_completions: 'https://relay.example.com/v1'
      }
    })
  })

  it.each([
    {
      name: 'Anthropic',
      platform: 'zhipu',
      protocol: 'anthropic',
      baseUrl: 'https://relay.example.com/anthropic',
      expectedBaseUrl: 'https://open.bigmodel.cn/api/paas/v4',
      expectedProtocolUrls: {
        chat_completions: 'https://open.bigmodel.cn/api/paas/v4',
        anthropic: 'https://relay.example.com/anthropic'
      }
    },
    {
      name: 'Responses',
      platform: 'deepseek',
      protocol: 'responses',
      baseUrl: 'https://relay.example.com/responses',
      expectedBaseUrl: 'https://api.deepseek.com',
      expectedProtocolUrls: {
        chat_completions: 'https://api.deepseek.com',
        anthropic: 'https://api.deepseek.com/anthropic',
        responses: 'https://relay.example.com/responses'
      }
    }
  ])('keeps a fixed $name relay in its protocol slot when switching to Adaptive', async (testCase) => {
    const account = buildAccount()
    account.platform = testCase.platform
    account.credentials = {
      api_key: 'sk-cn',
      account_mode: 'payg',
      api_protocol: testCase.protocol,
      base_url: testCase.baseUrl
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    const adaptiveButton = wrapper
      .findAll('button')
      .find(button => button.text().includes('admin.accounts.cnProviders.apiProtocol.adaptive'))
    expect(adaptiveButton).toBeDefined()
    await adaptiveButton!.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      api_protocol: 'adaptive',
      base_url: testCase.expectedBaseUrl,
      api_base_urls: testCase.expectedProtocolUrls
    })
  })

  it('preserves model mappings when editing the whitelist', async () => {
    const account = buildAccount()
    account.credentials.model_mapping = {
      'gpt-5.2': 'gpt-5.2',
      'gpt-latest': 'gpt-5.2'
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('gpt-5.2')

    await wrapper.get('[data-testid="rewrite-to-snapshot"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.model_mapping).toEqual({
      'gpt-5.2-2025-12-11': 'gpt-5.2-2025-12-11',
      'gpt-latest': 'gpt-5.2'
    })
  })

  it('submits OpenAI compact mode and compact-only model mapping', async () => {
    const account = buildAccount()
    account.extra = {
      openai_compact_mode: 'force_on'
    }
    account.credentials = {
      ...account.credentials,
      compact_model_mapping: {
        'gpt-5.4': 'gpt-5.4-openai-compact'
      }
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_compact_mode).toBe('force_on')
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.compact_model_mapping).toEqual({
      'gpt-5.4': 'gpt-5.4-openai-compact'
    })
  })

  it('loads and submits the per-account OpenAI long-context billing toggle', async () => {
    const account = buildAccount()
    account.extra = {
      openai_long_context_billing_enabled: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-long-context-billing-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')

    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_long_context_billing_enabled).toBe(false)
  })

  it('loads and clears the OAuth-only Codex namespace flatten toggle', async () => {
    const account = buildAccount()
    account.type = 'oauth'
    account.extra = {
      openai_responses_flatten_namespaces: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="edit-openai-flatten-namespaces-toggle"]')

    // 关闭后应从 extra 中删除该键，而不是写入 false
    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty(
      'openai_responses_flatten_namespaces'
    )
  })

  it('submits the Codex namespace flatten toggle when switched on', async () => {
    const account = buildAccount()
    account.type = 'oauth'
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="edit-openai-flatten-namespaces-toggle"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_responses_flatten_namespaces).toBe(
      true
    )
  })

  it('loads the Codex request compression toggle and writes false when it is cleared', async () => {
    const account = buildAccount()
    account.type = 'oauth'
    account.extra = { codex_request_compression: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="edit-codex-request-compression-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')

    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_request_compression).toBe(false)
  })

  it('submits the Codex request compression toggle when switched on', async () => {
    const account = buildAccount()
    account.type = 'oauth'
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="edit-codex-request-compression-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_request_compression).toBe(true)
  })

  it('omits the Codex request compression toggle for OpenAI API key accounts', async () => {
    const account = buildAccount()
    account.type = 'apikey'
    const wrapper = mountModal(account)

    expect(wrapper.find('[data-testid="edit-codex-request-compression-toggle"]').exists()).toBe(false)
  })

  it('writes the upstream request id header into extra only when it changes', async () => {
    const account = buildAccount()
    account.extra = { openai_compact_mode: 'force_on' }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const untouched = mountModal(account)
    await untouched.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.upstream_request_id_header).toBeUndefined()

    updateAccountMock.mockClear()
    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="upstream-request-id-header"]').setValue(' X-Oneapi-Request-Id ')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toMatchObject({
      openai_compact_mode: 'force_on',
      upstream_request_id_header: 'X-Oneapi-Request-Id'
    })
  })

  it('removes the upstream request id header from extra when cleared', async () => {
    const account = buildAccount()
    account.extra = { upstream_request_id_header: 'X-Request-ID' }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect((wrapper.get('[data-testid="upstream-request-id-header"]').element as HTMLInputElement).value).toBe('X-Request-ID')
    await wrapper.get('[data-testid="upstream-request-id-header"]').setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toBeDefined()
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('upstream_request_id_header')
  })

  it('writes images_url_to_b64_json into extra when toggled on', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-images-url-to-b64-json-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')
    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.images_url_to_b64_json).toBe(true)
  })

  it('removes images_url_to_b64_json from extra when toggled off', async () => {
    const account = buildAccount()
    account.extra = { images_url_to_b64_json: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-images-url-to-b64-json-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')
    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toBeDefined()
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('images_url_to_b64_json')
  })

  it('writes restricted image size tiers into extra', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="openai-image-size-tier-1K"]').setValue(false)
    await wrapper.get('[data-testid="openai-image-size-tier-2K"]').setValue(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_image_size_tiers).toEqual(['4K'])
  })

  it('removes image size tiers from extra when every tier is selected again', async () => {
    const account = buildAccount()
    account.extra = { openai_image_size_tiers: ['1K', '2K'] }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const tier4K = wrapper.get('[data-testid="openai-image-size-tier-4K"]')
    expect((tier4K.element as HTMLInputElement).checked).toBe(false)
    await tier4K.setValue(true)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toBeDefined()
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('openai_image_size_tiers')
  })

  it('hides the Codex namespace flatten toggle for non-OAuth OpenAI accounts', async () => {
    const account = buildAccount()
    const wrapper = mountModal(account)

    expect(wrapper.find('[data-testid="edit-openai-flatten-namespaces-toggle"]').exists()).toBe(
      false
    )
  })

  it('defaults legacy OpenAI accounts to long-context billing disabled', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-long-context-billing-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_long_context_billing_enabled).toBe(false)
  })

  it('does not render or submit the long-context billing toggle for Spark shadow accounts', async () => {
    const account = buildOpenAISparkShadowAccount()
    account.extra = {
      openai_long_context_billing_enabled: false
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    expect(wrapper.find('[data-testid="openai-long-context-billing-toggle"]').exists()).toBe(false)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty(
      'openai_long_context_billing_enabled'
    )
  })

  it('preserves an explicit OpenAI long-context billing opt-out', async () => {
    const account = buildAccount()
    account.extra = {
      openai_long_context_billing_enabled: false
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-long-context-billing-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_long_context_billing_enabled).toBe(false)
  })

  it('fails closed for malformed OpenAI long-context billing values', async () => {
    const account = buildAccount()
    account.extra = {
      openai_long_context_billing_enabled: 'false'
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.get('[data-testid="openai-long-context-billing-toggle"]').attributes('aria-checked')).toBe('false')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_long_context_billing_enabled).toBe(false)
  })

  it('loads and submits Grok OAuth model mapping edits', async () => {
    const account = buildGrokOAuthAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect(wrapper.text()).toContain('Imagine Image')
    expect(wrapper.text()).toContain('Imagine Video')

    const inputWithValue = (value: string) => {
      const input = wrapper
        .findAll('input')
        .find((input) => (input.element as HTMLInputElement).value === value)
      expect(input).toBeTruthy()
      return input!
    }

    await inputWithValue('grok-latest').setValue('grok')
    await inputWithValue('grok-4.3').setValue('grok-build-0.1')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.model_mapping).toEqual({
      grok: 'grok-build-0.1'
    })
  })

  it('uses the official xAI base URL when a Grok API-key account omits base_url', async () => {
    const account = buildGrokAPIKeyAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect((wrapper.get('input[placeholder="https://api.x.ai/v1"]').element as HTMLInputElement).value)
      .toBe('https://api.x.ai/v1')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.base_url).toBe('https://api.x.ai/v1')
  })

  it('only submits model mapping credentials when saving an OpenAI spark shadow account', async () => {
    authIsSimpleMode.value = false
    const account = buildOpenAISparkShadowAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="set-shadow-group"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.group_ids).toEqual([7])
    expect(payload?.credentials).toEqual({
      model_mapping: {
        'gpt-5.3-codex-spark': 'gpt-5.3-codex-spark'
      },
      compact_model_mapping: {
        'gpt-5.3-codex-spark': 'gpt-5.3-codex-spark-compact'
      }
    })
  })

  it('submits OpenAI APIKey Responses support override mode', async () => {
    const account = buildAccount()
    account.extra = {
      openai_responses_mode: 'force_chat_completions',
      openai_responses_supported: false
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="openai-responses-mode-select"]').setValue('force_responses')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_responses_mode).toBe('force_responses')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_responses_supported).toBe(false)
  })

  it('submits the account upstream billing auto-probe setting', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="upstream-billing-auto-probe"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.upstream_billing_probe_enabled).toBe(true)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty(
      'upstream_billing_probe_enabled'
    )
  })

  it('exposes the upstream billing auto-probe toggle for non-OpenAI API-key accounts', async () => {
    // 探测已放宽到全部 API-key 平台：grok 账号同样能开启并保存。
    const account = buildAccount()
    account.platform = 'grok'
    account.name = 'grok-relay'
    account.credentials = { api_key: 'sk-grok', base_url: 'https://relay.example/v1' }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="upstream-billing-auto-probe"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.upstream_billing_probe_enabled).toBe(true)
  })

  it('opts into group sync independently and clears it when probing stops', async () => {
    const account = buildAccount()
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    const group = wrapper.get('[data-testid="upstream-billing-group-sync"]')
    const probe = wrapper.get('[data-testid="upstream-billing-auto-probe"]')
    const rate = wrapper.get('[data-testid="upstream-billing-rate-sync"]')
    expect(group.attributes('aria-checked')).toBe('false')
    await group.trigger('click')
    expect(probe.attributes('aria-checked')).toBe('true')
    expect(rate.attributes('aria-checked')).toBe('false')
    await wrapper.get('form').trigger('submit.prevent')
    expect(updateAccountMock.mock.lastCall?.[1]).toMatchObject({
      upstream_billing_group_sync_enabled: true, upstream_billing_rate_sync_enabled: false
    })
    await probe.trigger('click')
    expect(group.attributes('aria-checked')).toBe('false')
    wrapper.unmount()
  })

  it('enabling rate sync also enables probing and stops submitting a manual rate', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const syncToggle = wrapper.get('[data-testid="upstream-billing-rate-sync"]')
    const probeToggle = wrapper.get('[data-testid="upstream-billing-auto-probe"]')
    const rateInput = wrapper.get<HTMLInputElement>('[data-testid="account-rate-multiplier"]')
    expect(syncToggle.attributes('aria-checked')).toBe('false')
    expect(probeToggle.attributes('aria-checked')).toBe('false')
    expect(rateInput.element.disabled).toBe(false)
    expect(wrapper.text()).toContain('admin.accounts.billingRateMultiplierHint')
    expect(wrapper.text()).not.toContain('admin.accounts.upstreamBilling.syncRateManagedHint')

    await syncToggle.trigger('click')
    expect(syncToggle.attributes('aria-checked')).toBe('true')
    expect(probeToggle.attributes('aria-checked')).toBe('true')
    expect(rateInput.element.disabled).toBe(true)
    expect(wrapper.text()).toContain('admin.accounts.upstreamBilling.syncRateManagedHint')
    expect(wrapper.text()).not.toContain('admin.accounts.billingRateMultiplierHint')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.upstream_billing_probe_enabled).toBe(true)
    expect(payload?.upstream_billing_rate_sync_enabled).toBe(true)
    expect(payload).not.toHaveProperty('rate_multiplier')
  })

  it('disabling probing also disables rate sync and restores manual rate editing', async () => {
    const account = buildAccount()
    account.extra = {
      upstream_billing_probe_enabled: true,
      upstream_billing_rate_sync_enabled: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const syncToggle = wrapper.get('[data-testid="upstream-billing-rate-sync"]')
    const probeToggle = wrapper.get('[data-testid="upstream-billing-auto-probe"]')
    const rateInput = wrapper.get<HTMLInputElement>('[data-testid="account-rate-multiplier"]')
    expect(syncToggle.attributes('aria-checked')).toBe('true')
    expect(rateInput.element.disabled).toBe(true)

    await probeToggle.trigger('click')
    expect(probeToggle.attributes('aria-checked')).toBe('false')
    expect(syncToggle.attributes('aria-checked')).toBe('false')
    expect(rateInput.element.disabled).toBe(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.upstream_billing_probe_enabled).toBe(false)
    expect(payload?.upstream_billing_rate_sync_enabled).toBe(false)
    expect(payload?.rate_multiplier).toBe(1)
  })

  it('disabling only rate sync keeps automatic probing enabled', async () => {
    const account = buildAccount()
    account.extra = {
      upstream_billing_probe_enabled: true,
      upstream_billing_rate_sync_enabled: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="upstream-billing-rate-sync"]').trigger('click')
    expect(wrapper.get('[data-testid="upstream-billing-auto-probe"]').attributes('aria-checked')).toBe(
      'true'
    )
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.upstream_billing_probe_enabled).toBe(true)
    expect(payload?.upstream_billing_rate_sync_enabled).toBe(false)
    expect(payload?.rate_multiplier).toBe(1)
  })

  it('clears OpenAI APIKey Responses override when set back to auto', async () => {
    const account = buildAccount()
    account.extra = {
      openai_responses_mode: 'force_chat_completions',
      openai_responses_supported: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="openai-responses-mode-select"]').setValue('auto')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('openai_responses_mode')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_responses_supported).toBe(true)
  })

  it('submits OpenAI APIKey endpoint capabilities from credentials', async () => {
    const account = buildAccount()
    account.credentials.openai_capabilities = ['chat_completions']
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.findAll('input[type="checkbox"]').some((input) => (input.element as HTMLInputElement).checked)).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.openai_capabilities).toEqual([
      'chat_completions'
    ])
  })

	it('submits OpenAI quota auto-pause thresholds in extra', async () => {
	  const account = buildAccount()
	  account.extra = {
		auto_pause_5h_threshold: 0.9,
		auto_pause_7d_threshold: 0.8
	  }
	  updateAccountMock.mockReset()
	  checkMixedChannelRiskMock.mockReset()
	  checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
	  updateAccountMock.mockResolvedValue(account)

	  const wrapper = mountModal(account)

	  await wrapper.get('[data-testid="auto-pause-5h-threshold"]').setValue('95')
	  await wrapper.get('[data-testid="auto-pause-7d-threshold"]').setValue('96')
	  await wrapper.get('form#edit-account-form').trigger('submit.prevent')

	  expect(updateAccountMock).toHaveBeenCalledTimes(1)
	  expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.auto_pause_5h_threshold).toBe(0.95)
	  expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.auto_pause_7d_threshold).toBe(0.96)
	})

	it('submits OpenAI quota auto-pause disable flag in extra', async () => {
	  // Toggling the per-account disable flag must persist as auto_pause_5h_disabled
	  // so an admin can exempt one account from auto-pause even when a global default
	  // threshold is configured (otherwise leaving the threshold blank would silently
	  // fall back to the global default).
	  const account = buildAccount()
	  updateAccountMock.mockReset()
	  checkMixedChannelRiskMock.mockReset()
	  checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
	  updateAccountMock.mockResolvedValue(account)

	  const wrapper = mountModal(account)

	  await wrapper.get('[data-testid="auto-pause-5h-disabled"]').trigger('click')
	  await wrapper.get('form#edit-account-form').trigger('submit.prevent')

	  expect(updateAccountMock).toHaveBeenCalledTimes(1)
	  expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.auto_pause_5h_disabled).toBe(true)
	  expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.auto_pause_7d_disabled).toBeUndefined()
	})

  it('preserves Seedance when exactly two endpoint capabilities are selected', async () => {
    const account = buildAccount()
    account.credentials.openai_capabilities = ['chat_completions', 'seedance']
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    expect(wrapper.get<HTMLInputElement>('[data-testid="openai-endpoint-capability-seedance"]').element.checked).toBe(true)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.openai_capabilities).toEqual(['chat_completions', 'seedance'])
  })

  it('keeps at least one OpenAI APIKey endpoint capability selected', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    const chatCheckbox = wrapper.get<HTMLInputElement>(
      '[data-testid="openai-endpoint-capability-chat_completions"]'
    )
    const embeddingsCheckbox = wrapper.get<HTMLInputElement>(
      '[data-testid="openai-endpoint-capability-embeddings"]'
    )

    expect(chatCheckbox.element.checked).toBe(true)
    expect(embeddingsCheckbox.element.checked).toBe(true)

    await embeddingsCheckbox.setValue(false)

    expect(chatCheckbox.element.checked).toBe(true)
    expect(embeddingsCheckbox.element.checked).toBe(false)

    await chatCheckbox.setValue(false)

    expect(chatCheckbox.element.checked).toBe(true)
    expect(embeddingsCheckbox.element.checked).toBe(false)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.openai_capabilities).toEqual([
      'chat_completions'
    ])
  })

  it('disables text generation protocol when only embeddings requests are accepted', async () => {
    const account = buildAccount()
    account.credentials.openai_capabilities = ['embeddings']
    account.extra = {
      openai_responses_mode: 'force_responses',
      openai_responses_supported: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    const responsesModeSelect = wrapper.get<HTMLSelectElement>(
      '[data-testid="openai-responses-mode-select"]'
    )

    expect(responsesModeSelect.element.disabled).toBe(true)
    expect(wrapper.find('[data-testid="openai-responses-mode-not-applicable"]').exists()).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.openai_capabilities).toEqual([
      'embeddings'
    ])
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('openai_responses_mode')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_responses_supported).toBe(true)
  })

  it('submits Codex image tool force-inject mode as bridge override', async () => {
    const account = buildAccount()
    account.extra = {
      codex_image_generation_bridge: false,
      codex_image_generation_bridge_enabled: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageTool')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolDesc')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolEnabledDesc')

    await wrapper.get('button[data-testid="codex-image-tool-enabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_image_generation_bridge).toBe(true)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_bridge_enabled')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_explicit_tool_policy')
  })

  it('submits Codex image tool no-injection mode without strip policy', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('button[data-testid="codex-image-tool-disabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_image_generation_bridge).toBe(false)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_explicit_tool_policy')
  })

  it('submits Codex image tool block mode as strip policy and clears bridge override', async () => {
    const account = buildAccount()
    account.extra = {
      codex_image_generation_bridge: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolBlock')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolBlockDesc')

    await wrapper.get('button[data-testid="codex-image-tool-block"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_image_generation_explicit_tool_policy).toBe('strip')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_bridge')
  })

  it('loads strip policy as block mode and clears both keys when reset to inherit', async () => {
    const account = buildAccount()
    account.extra = {
      codex_image_generation_explicit_tool_policy: 'strip'
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('button[data-testid="codex-image-tool-inherit"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_explicit_tool_policy')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_bridge')
  })

  it('hydrates and submits Codex video_read bridge modes for direct OpenAI OAuth accounts', async () => {
    const account = buildAccount()
    account.type = 'oauth'
    account.extra = {
      codex_video_read_bridge_enabled: true,
      openai: { codex_video_read_bridge: false, keep_me: 'ok' }
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect(wrapper.text()).toContain('admin.accounts.openai.codexVideoReadBridge')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexVideoReadBridgeBadgeEnabled')

    await wrapper.get('button[data-testid="codex-video-read-bridge-disabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_video_read_bridge).toBe(false)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_video_read_bridge_enabled')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai).toEqual({ keep_me: 'ok' })

    updateAccountMock.mockClear()
    await wrapper.get('button[data-testid="codex-video-read-bridge-enabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_video_read_bridge).toBe(true)

    updateAccountMock.mockClear()
    await wrapper.get('button[data-testid="codex-video-read-bridge-inherit"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_video_read_bridge')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_video_read_bridge_enabled')
  })

  it('hydrates and submits Codex video_read bridge explicit opt-in for OpenAI API Key accounts', async () => {
    const account = buildAccount()
    account.type = 'apikey'
    account.extra = {
      openai: { codex_video_read_bridge_enabled: true, keep_me: 'ok' }
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect(wrapper.text()).toContain('admin.accounts.openai.codexVideoReadBridge')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexVideoReadBridgeApiKeyDesc')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexVideoReadBridgeBadgeEnabled')
    expect(wrapper.find('button[data-testid="codex-video-read-bridge-inherit"]').exists()).toBe(false)
    expect(wrapper.find('button[data-testid="codex-video-read-bridge-enabled"]').exists()).toBe(true)
    expect(wrapper.find('button[data-testid="codex-video-read-bridge-disabled"]').exists()).toBe(true)

    await wrapper.get('button[data-testid="codex-video-read-bridge-disabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_video_read_bridge')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_video_read_bridge_enabled')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai).toEqual({ keep_me: 'ok' })

    updateAccountMock.mockClear()
    await wrapper.get('button[data-testid="codex-video-read-bridge-enabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_video_read_bridge).toBe(true)
    wrapper.unmount()

    // Unset API key defaults to disabled badge.
    const defaultAPIKey = buildAccount()
    defaultAPIKey.type = 'apikey'
    defaultAPIKey.extra = {}
    const defaultWrapper = mountModal(defaultAPIKey)
    expect(defaultWrapper.text()).toContain('admin.accounts.openai.codexVideoReadBridgeBadgeDisabled')
    defaultWrapper.unmount()
  })

  it('hides Codex video_read bridge control for setup-token and spark shadow accounts', () => {
    const setupTokenWrapper = mountModal(buildOpenAISetupTokenAccount())
    expect(setupTokenWrapper.find('[data-testid="codex-video-read-bridge-enabled"]').exists()).toBe(false)
    setupTokenWrapper.unmount()

    const shadowAccount = buildAccount()
    shadowAccount.parent_account_id = 99
    const shadowWrapper = mountModal(shadowAccount)
    expect(shadowWrapper.find('[data-testid="codex-video-read-bridge-enabled"]').exists()).toBe(false)
    shadowWrapper.unmount()
  })

  it('setup-token account can select and submit OAuth WS mode', async () => {
    const account = buildOpenAISetupTokenAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="edit-openai-ws-mode-select"]').setValue('http_bridge')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_oauth_responses_websockets_v2_mode).toBe('http_bridge')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_oauth_responses_websockets_v2_enabled).toBe(true)
  })

  it('allows saving apikey account when backend redacted api_key but credentials_status reports it exists', async () => {
    // 新前端 + 新后端：响应已脱敏，credentials 里没有 api_key，credentials_status.has_api_key=true
    const account = buildAccount()
    account.credentials = {
      base_url: 'https://api.openai.com',
      model_mapping: { 'gpt-5.2': 'gpt-5.2' }
    }
    account.credentials_status = { has_api_key: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    // 用户未输入新 key 时，payload 不应带 api_key，由后端合并保留旧值
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).not.toHaveProperty('api_key')
  })

  it('allows saving apikey account against legacy backend without credentials_status', async () => {
    // 新前端 + 旧后端：credentials_status 缺失，但 credentials.api_key 仍是明文，应允许保存
    const account = buildAccount()
    // 显式确保没有 credentials_status
    expect(account.credentials_status).toBeUndefined()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    // 旧后端响应未脱敏，原 api_key 会随 currentCredentials 一起传回去（旧行为，等价于无操作）
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.api_key).toBe('sk-test')
  })

  it('blocks apikey save when neither credentials_status nor legacy api_key indicates existence', async () => {
    const account = buildAccount()
    account.credentials = {
      base_url: 'https://api.openai.com'
    }
    // 既没有 credentials_status 也没有旧的 api_key
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).not.toHaveBeenCalled()
  })

  it('allows saving Vertex SA account when backend redacted service_account_json but credentials_status reports it exists', async () => {
    // 新前端 + 新后端：响应已脱敏，credentials 里没有 service_account_json，credentials_status.has_service_account_json=true
    const account = buildVertexAccount()
    account.credentials = {
      project_id: 'demo-project',
      client_email: 'sa@example.iam.gserviceaccount.com',
      location: 'us-central1',
      tier_id: 'vertex'
    }
    account.credentials_status = { has_service_account_json: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.project_id).toBe('demo-project')
  })

  it('allows saving Vertex SA account against legacy backend without credentials_status', async () => {
    // 新前端 + 旧后端：credentials_status 缺失，但 credentials.service_account_json 仍是明文，应允许保存
    const account = buildVertexAccount()
    expect(account.credentials_status).toBeUndefined()
    expect(account.credentials.service_account_json).toBeTruthy()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
  })

  it('shows quota limit card for Vertex SA account and keeps quota limits on save', async () => {
    const account = buildVertexAccount()
    account.extra = { quota_limit: 200, quota_daily_limit: 20, quota_used: 35.5 }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect(wrapper.findComponent({ name: 'QuotaLimitCard' }).exists()).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const extra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(extra?.quota_limit).toBe(200)
    expect(extra?.quota_daily_limit).toBe(20)
    expect(extra?.quota_weekly_limit).toBeUndefined()
  })

  it('blocks Vertex SA save when neither credentials_status nor legacy json indicates existence', async () => {
    const account = buildVertexAccount()
    account.credentials = {
      project_id: 'demo-project',
      client_email: 'sa@example.iam.gserviceaccount.com',
      location: 'us-central1',
      tier_id: 'vertex'
    }
    // 既没有 credentials_status 也没有旧的 service_account_json
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).not.toHaveBeenCalled()
  })

  it('keeps the redacted Vertex API key when saving without entering a new one', async () => {
    const account = buildVertexAccount()
    account.credentials = {
      auth_mode: 'apikey',
      project_id: 'demo-project',
      location: 'us-central1',
      tier_id: 'vertex'
    }
    account.credentials_status = { has_api_key: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect(wrapper.find('[data-testid="edit-vertex-api-key-input"]').exists()).toBe(true)
    await wrapper.get('[data-testid="edit-vertex-api-key-project-id-input"]').setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const credentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(credentials).toMatchObject({ auth_mode: 'apikey', location: 'us-central1', tier_id: 'vertex' })
    expect(credentials).not.toHaveProperty('api_key')
    expect(credentials).not.toHaveProperty('project_id')
  })

  it('submits a rotated Vertex API key', async () => {
    const account = buildVertexAccount()
    account.credentials = { auth_mode: 'apikey', location: 'global', tier_id: 'vertex' }
    account.credentials_status = { has_api_key: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="edit-vertex-api-key-input"]').setValue(' rotated-key ')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.api_key).toBe('rotated-key')
  })

  it('blocks Vertex API key save when no key exists and none is entered', async () => {
    const account = buildVertexAccount()
    account.credentials = { auth_mode: 'apikey', location: 'global', tier_id: 'vertex' }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).not.toHaveBeenCalled()
  })

  it('loads and submits Antigravity configured project fallback', async () => {
    const account = buildAntigravityAccount('configured-project')
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const input = wrapper.get<HTMLInputElement>('[data-testid="antigravity-project-id-input"]')
    expect(input.element.value).toBe('configured-project')

    await input.setValue('  updated-project  ')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.antigravity_project_id).toBe(
      'updated-project'
    )
  })

  it('clears Antigravity configured project fallback when input is empty', async () => {
    const account = buildAntigravityAccount('configured-project')
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const input = wrapper.get<HTMLInputElement>('[data-testid="antigravity-project-id-input"]')

    await input.setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).not.toHaveProperty(
      'antigravity_project_id'
    )
  })
})

describe('EditAccountModal OpenAI 自动使用重置卡', () => {
  beforeEach(() => {
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
  })

  afterEach(() => vi.useRealTimers())

  it('按最早未过期卡预览，并随分钟、小时和天的草稿实时更新', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-06T00:00:00Z'))
    const account = buildOpenAIOAuthParentAccount()
    account.extra = {
      auto_reset_credit_enabled: true,
      auto_reset_credit_expiry_enabled: true,
      auto_reset_credit_expiry_minutes: 1000,
      codex_reset_credit_snapshot: {
        available_count: 2,
        credits: [
          { expires_at: '2026-11-09T12:00:00Z' },
          { expires_at: '2026-11-05T12:00:00Z' },
          { expires_at: '2026-11-07T12:00:00Z' }
        ]
      }
    }
    const wrapper = mountModal(account)
    const triggerTime = () => wrapper.get('[data-testid="auto-reset-credit-trigger-at"]').attributes('datetime')
    expect(triggerTime()).toBe('2026-11-06T19:20:00.000Z')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-value"]').setValue('2')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-unit"]').setValue('60')
    expect(triggerTime()).toBe('2026-11-07T10:00:00.000Z')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-value"]').setValue('1')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-unit"]').setValue('1440')
    expect(triggerTime()).toBe('2026-11-06T12:00:00.000Z')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-value"]').setValue('0')
    expect(wrapper.get('[data-testid="auto-reset-credit-expiry-preview"]').text()).toContain('autoResetCredit.expiryInvalid')
    expect(wrapper.find('[data-testid="auto-reset-credit-trigger-at"]').exists()).toBe(false)
    expect(updateAccountMock).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="auto-reset-credit-expiry-enabled"]').setValue(false)
    expect(wrapper.find('[data-testid="auto-reset-credit-expiry-preview"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each([
    undefined,
    { available_count: 0, credits: [{ expires_at: '2026-11-07T12:00:00Z' }] },
    { available_count: 1, credits: [] },
    { available_count: 1, credits: [{ expires_at: 'invalid' }] },
    { available_count: 1, credits: [{ expires_at: '2026-11-07' }] },
    { available_count: 1, credits: [{ expires_at: '2026-11-07T12:00:00' }] },
    { available_count: 1, credits: [{ expires_at: '2027-02-30T12:00:00Z' }] },
    { available_count: 1, credits: [{}] },
    { available_count: 1, credits: [{ expires_at: '2026-11-06T00:00:00Z' }] }
  ])('缺失、无可用或无效卡信息时不编造触发时间：%j', (snapshot) => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-06T00:00:00Z'))
    const account = buildOpenAIOAuthParentAccount()
    account.extra = {
      auto_reset_credit_enabled: true,
      auto_reset_credit_expiry_enabled: true,
      codex_reset_credit_snapshot: snapshot
    }
    const wrapper = mountModal(account)
    expect(wrapper.get('[data-testid="auto-reset-credit-expiry-preview"]').text()).toContain('autoResetCredit.expiryPreviewUnavailable')
    expect(wrapper.find('[data-testid="auto-reset-credit-trigger-at"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('到达触发时间后提示下次检查，过期后移除时间，并在关闭弹窗后停止时钟', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-06T00:00:00Z'))
    const account = buildOpenAIOAuthParentAccount()
    account.extra = {
      auto_reset_credit_enabled: true,
      auto_reset_credit_expiry_enabled: true,
      auto_reset_credit_expiry_minutes: 1,
      codex_reset_credit_snapshot: {
        available_count: 1, credits: [{ expires_at: '2026-11-06T00:02:00Z' }]
      }
    }
    const wrapper = mountModal(account)
    expect(wrapper.get('[data-testid="auto-reset-credit-trigger-at"]').attributes('datetime')).toBe('2026-11-06T00:01:00.000Z')
    await vi.advanceTimersByTimeAsync(60_000)
    expect(wrapper.get('[data-testid="auto-reset-credit-expiry-preview"]').text()).toContain('autoResetCredit.expiryPreviewDue')
    expect(wrapper.find('[data-testid="auto-reset-credit-trigger-at"]').exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(60_000)
    expect(wrapper.get('[data-testid="auto-reset-credit-expiry-preview"]').text()).toContain('autoResetCredit.expiryPreviewUnavailable')
    await wrapper.setProps({ show: false })
    expect(vi.getTimerCount()).toBe(0)
    wrapper.unmount()
  })

  it('仅对 OpenAI OAuth 母账号显示，默认关闭且阈值为 100/100', () => {
    const parent = mountModal(buildOpenAIOAuthParentAccount())
    expect(parent.find('[data-testid="auto-reset-credit-settings"]').exists()).toBe(true)
    expect((parent.get('[data-testid="auto-reset-credit-5h-threshold"]').element as HTMLInputElement).value).toBe('100')
    expect((parent.get('[data-testid="auto-reset-credit-7d-threshold"]').element as HTMLInputElement).value).toBe('100')
    expect((parent.get('[data-testid="auto-reset-credit-5h-condition"]').element as HTMLInputElement).checked).toBe(true)
    expect((parent.get('[data-testid="auto-reset-credit-7d-condition"]').element as HTMLInputElement).checked).toBe(true)
    expect(parent.get('[data-testid="auto-reset-credit-5h-threshold"]').attributes('disabled')).toBeDefined()
    expect((parent.get('[data-testid="auto-reset-credit-expiry-enabled"]').element as HTMLInputElement).checked).toBe(false)
    parent.unmount()

    for (const account of [buildAccount(), buildOpenAISetupTokenAccount(), buildOpenAISparkShadowAccount()]) {
      const wrapper = mountModal(account)
      expect(wrapper.find('[data-testid="auto-reset-credit-settings"]').exists()).toBe(false)
      wrapper.unmount()
    }
  })

  it('独立保存两个阈值，并禁止把运行态回写到管理请求', async () => {
    const account = buildOpenAIOAuthParentAccount()
    account.extra = {
      codex_auto_reset_credit_state: {
        status: 'success',
        trigger_window: '5h',
        available_count: 1
      }
    }
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-reset-credit-5h-threshold"]').setValue('75.5')
    await wrapper.get('[data-testid="auto-reset-credit-7d-threshold"]').setValue('92')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const extra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(extra).toMatchObject({
      auto_reset_credit_enabled: true,
      auto_reset_credit_5h_disabled: false,
      auto_reset_credit_7d_disabled: false,
      auto_reset_credit_expiry_enabled: false,
      auto_reset_credit_expiry_minutes: 60,
      auto_reset_credit_5h_threshold: 0.755,
      auto_reset_credit_7d_threshold: 0.92
    })
    expect(extra).not.toHaveProperty('codex_auto_reset_credit_state')
    wrapper.unmount()
  })

  it('只选择 7d 时保存触发条件并禁用 5h 阈值', async () => {
    const account = buildOpenAIOAuthParentAccount()
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-reset-credit-5h-condition"]').setValue(false)
    expect(wrapper.get('[data-testid="auto-reset-credit-5h-threshold"]').attributes('disabled')).toBeDefined()
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toMatchObject({
      auto_reset_credit_enabled: true,
      auto_reset_credit_5h_disabled: true,
      auto_reset_credit_7d_disabled: false,
      auto_reset_credit_7d_threshold: 1
    })
    wrapper.unmount()
  })

  it('开启后不能取消所有触发条件', async () => {
    showErrorMock.mockClear()
    const wrapper = mountModal(buildOpenAIOAuthParentAccount())
    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-reset-credit-5h-condition"]').setValue(false)
    await wrapper.get('[data-testid="auto-reset-credit-7d-condition"]').setValue(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(showErrorMock).toHaveBeenCalledWith('admin.accounts.autoResetCredit.conditionRequired')
    expect(updateAccountMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('开启后拒绝超出 0.1–100 范围的任一阈值', async () => {
    const wrapper = mountModal(buildOpenAIOAuthParentAccount())
    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-reset-credit-5h-threshold"]').setValue('0')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('取消勾选 5h 时忽略已禁用的 5h 无效草稿并保留原有阈值', async () => {
    const account = buildOpenAIOAuthParentAccount()
    account.extra = {
      auto_reset_credit_enabled: true,
      auto_reset_credit_5h_threshold: 0.85,
      auto_reset_credit_7d_threshold: 0.95
    }
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="auto-reset-credit-5h-threshold"]').setValue('0')
    await wrapper.get('[data-testid="auto-reset-credit-5h-condition"]').setValue(false)
    await wrapper.get('[data-testid="auto-reset-credit-7d-threshold"]').setValue('100')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toMatchObject({
      auto_reset_credit_enabled: true,
      auto_reset_credit_5h_disabled: true,
      auto_reset_credit_7d_disabled: false,
      auto_reset_credit_5h_threshold: 0.85,
      auto_reset_credit_7d_threshold: 1
    })
    wrapper.unmount()
  })

  it('无历史阈值时取消勾选 5h 省略无效草稿，关闭总开关允许保存且切换账号同步勾选态', async () => {
    const account = buildOpenAIOAuthParentAccount()
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-reset-credit-5h-threshold"]').setValue('0')
    await wrapper.get('[data-testid="auto-reset-credit-5h-condition"]').setValue(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const firstExtra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(firstExtra).toMatchObject({
      auto_reset_credit_enabled: true,
      auto_reset_credit_5h_disabled: true,
      auto_reset_credit_7d_disabled: false,
      auto_reset_credit_7d_threshold: 1
    })
    expect(firstExtra).not.toHaveProperty('auto_reset_credit_5h_threshold')

    // 关闭总开关后即使双条件都取消勾选也允许保存
    await wrapper.get('[data-testid="auto-reset-credit-7d-condition"]').setValue(false)
    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(2)
    expect(updateAccountMock.mock.calls[1]?.[1]?.extra).toMatchObject({
      auto_reset_credit_enabled: false,
      auto_reset_credit_5h_disabled: true,
      auto_reset_credit_7d_disabled: true
    })

    // 切换回无 *_disabled 字段的存量账号时默认双选
    await wrapper.setProps({ account: { ...buildOpenAIOAuthParentAccount(), id: 88, extra: {} } })
    expect((wrapper.get('[data-testid="auto-reset-credit-5h-condition"]').element as HTMLInputElement).checked).toBe(true)
    expect((wrapper.get('[data-testid="auto-reset-credit-7d-condition"]').element as HTMLInputElement).checked).toBe(true)
    wrapper.unmount()
  })

  it('非 OpenAI OAuth 母账号即使残留历史自动用卡脏字段也不阻塞提交且剥离脏键', async () => {
    for (const account of [buildAccount(), buildOpenAISparkShadowAccount()]) {
      updateAccountMock.mockReset().mockResolvedValue(account)
      account.extra = {
        ...account.extra,
        auto_reset_credit_enabled: true,
        auto_reset_credit_5h_disabled: true,
        auto_reset_credit_7d_disabled: true,
        auto_reset_credit_5h_threshold: 0.8,
        auto_reset_credit_7d_threshold: 0.9,
        auto_reset_credit_expiry_enabled: true,
        auto_reset_credit_expiry_minutes: 4320,
        codex_auto_reset_credit_state: { status: 'available', available_count: 1 }
      }
      const wrapper = mountModal(account)
      await wrapper.get('form#edit-account-form').trigger('submit.prevent')
      expect(updateAccountMock).toHaveBeenCalledTimes(1)
      const submittedExtra = updateAccountMock.mock.calls[0]?.[1]?.extra
      expect(submittedExtra).not.toHaveProperty('auto_reset_credit_enabled')
      expect(submittedExtra).not.toHaveProperty('auto_reset_credit_5h_disabled')
      expect(submittedExtra).not.toHaveProperty('auto_reset_credit_7d_disabled')
      expect(submittedExtra).not.toHaveProperty('auto_reset_credit_5h_threshold')
      expect(submittedExtra).not.toHaveProperty('auto_reset_credit_7d_threshold')
      expect(submittedExtra).not.toHaveProperty('auto_reset_credit_expiry_enabled')
      expect(submittedExtra).not.toHaveProperty('auto_reset_credit_expiry_minutes')
      expect(submittedExtra).not.toHaveProperty('codex_auto_reset_credit_state')
      wrapper.unmount()
    }
  })

  it.each([
    { value: 15, unit: 1, minutes: 15 },
    { value: 2, unit: 60, minutes: 120 },
    { value: 365, unit: 1440, minutes: 525600 }
  ])('到期策略独立使用 $value × $unit 分钟并往返保存', async ({ value, unit, minutes }) => {
    const account = buildOpenAIOAuthParentAccount()
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-reset-credit-5h-condition"]').setValue(false)
    await wrapper.get('[data-testid="auto-reset-credit-7d-condition"]').setValue(false)
    await wrapper.get('[data-testid="auto-reset-credit-expiry-enabled"]').setValue(true)
    await wrapper.get('[data-testid="auto-reset-credit-expiry-value"]').setValue(String(value))
    await wrapper.get('[data-testid="auto-reset-credit-expiry-unit"]').setValue(String(unit))
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    const extra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(extra).toMatchObject({
      auto_reset_credit_enabled: true, auto_reset_credit_5h_disabled: true,
      auto_reset_credit_7d_disabled: true, auto_reset_credit_expiry_enabled: true,
      auto_reset_credit_expiry_minutes: minutes
    })
    wrapper.unmount()
    const loaded = mountModal({ ...account, extra })
    expect((loaded.get('[data-testid="auto-reset-credit-expiry-value"]').element as HTMLInputElement).value).toBe(String(value))
    expect((loaded.get('[data-testid="auto-reset-credit-expiry-unit"]').element as HTMLSelectElement).value).toBe(String(unit))
    await loaded.setProps({ account: { ...buildOpenAIOAuthParentAccount(), id: 999, extra: {} } })
    expect((loaded.get('[data-testid="auto-reset-credit-expiry-enabled"]').element as HTMLInputElement).checked).toBe(false)
    expect((loaded.get('[data-testid="auto-reset-credit-expiry-value"]').element as HTMLInputElement).value).toBe('1')
    expect((loaded.get('[data-testid="auto-reset-credit-expiry-unit"]').element as HTMLSelectElement).value).toBe('60')
    loaded.unmount()
  })

  it('到期条件关闭后忽略无效草稿并保留原提前量', async () => {
    const account = buildOpenAIOAuthParentAccount()
    account.extra = {
      auto_reset_credit_enabled: true,
      auto_reset_credit_expiry_enabled: true,
      auto_reset_credit_expiry_minutes: 1000
    }
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="auto-reset-credit-expiry-value"]').setValue('')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-enabled"]').setValue(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toMatchObject({
      auto_reset_credit_expiry_enabled: false,
      auto_reset_credit_expiry_minutes: 1000
    })
    wrapper.unmount()
  })

  it.each(['0', '-1', '1.5', '525601', ''])('拒绝无效的到期提前分钟数 %s', async (value) => {
    const wrapper = mountModal(buildOpenAIOAuthParentAccount())
    await wrapper.get('[data-testid="auto-reset-credit-enabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-enabled"]').setValue(true)
    await wrapper.get('[data-testid="auto-reset-credit-expiry-unit"]').setValue('1')
    await wrapper.get('[data-testid="auto-reset-credit-expiry-value"]').setValue(value)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})

describe('EditAccountModal gemini explicit cache upstream switch', () => {
  function buildGeminiApiKeyAccount(credentials: Record<string, unknown>) {
    return {
      id: 21,
      name: 'Gemini upstream gateway',
      notes: '',
      platform: 'gemini',
      type: 'apikey',
      credentials: { api_key: 'sk-upstream', ...credentials },
      credentials_status: { has_api_key: true },
      extra: {},
      proxy_id: null,
      concurrency: 1,
      priority: 1,
      rate_multiplier: 1,
      status: 'active',
      group_ids: [],
      expires_at: null,
      auto_pause_on_expired: false
    } as any
  }

  beforeEach(() => {
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
  })

  it('hides the switch for the official AI Studio address', () => {
    const wrapper = mountModal(buildGeminiApiKeyAccount({ base_url: 'https://generativelanguage.googleapis.com' }))
    expect(wrapper.find('[data-testid="explicit-cache-upstream-section"]').exists()).toBe(false)
  })

  it('loads and saves the switch and ttl limit for a custom upstream', async () => {
    const account = buildGeminiApiKeyAccount({
      base_url: 'https://upstream.example.com',
      explicit_cache_upstream: true,
      explicit_cache_upstream_max_ttl_seconds: 1800
    })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    expect(wrapper.find('[data-testid="explicit-cache-upstream-section"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="explicit-cache-upstream-toggle"]').attributes('aria-checked')).toBe('true')
    const ttlInput = wrapper.get('[data-testid="explicit-cache-upstream-max-ttl"]')
    expect((ttlInput.element as HTMLInputElement).value).toBe('1800')

    await ttlInput.setValue('3600')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      explicit_cache_upstream: true,
      explicit_cache_upstream_max_ttl_seconds: 3600
    })
  })

  it('removes both fields when the switch is turned off', async () => {
    const account = buildGeminiApiKeyAccount({
      base_url: 'https://upstream.example.com',
      explicit_cache_upstream: true,
      explicit_cache_upstream_max_ttl_seconds: 1800
    })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="explicit-cache-upstream-toggle"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    const credentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(credentials).not.toHaveProperty('explicit_cache_upstream')
    expect(credentials).not.toHaveProperty('explicit_cache_upstream_max_ttl_seconds')
  })
})

describe('EditAccountModal temp-unschedulable rule scope', () => {
  function buildAccountWithTempUnschedRules(rules: Array<Record<string, unknown>>) {
    const account = buildAccount()
    return {
      ...account,
      credentials: {
        ...account.credentials,
        temp_unschedulable_enabled: true,
        temp_unschedulable_rules: rules
      }
    } as any
  }

  const checkedScopes = (wrapper: ReturnType<typeof mountModal>) =>
    wrapper
      .findAll('[data-testid^="temp-unsched-scope-"][aria-checked="true"]')
      .map((radio) => radio.attributes('data-testid'))

  const savedRules = () =>
    updateAccountMock.mock.calls[0]?.[1]?.credentials?.temp_unschedulable_rules

  beforeEach(() => {
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
  })

  it('shows rules without scope the way the backend treats them and keeps that on save', async () => {
    const account = buildAccountWithTempUnschedRules([
      { error_code: 401, keywords: ['unauthorized'], duration_minutes: 10 },
      { error_code: 503, keywords: ['unavailable'], duration_minutes: 30 }
    ])
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    expect(checkedScopes(wrapper)).toEqual(['temp-unsched-scope-account', 'temp-unsched-scope-model'])

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(savedRules().map((rule: { scope: string }) => rule.scope)).toEqual(['account', 'model'])
    wrapper.unmount()
  })

  it('respects an explicit scope and saves the card the operator picks', async () => {
    const account = buildAccountWithTempUnschedRules([
      { error_code: 401, keywords: ['unauthorized'], duration_minutes: 10, scope: 'model' },
      { error_code: 503, keywords: ['unavailable'], duration_minutes: 30, scope: ' Account ' }
    ])
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    expect(checkedScopes(wrapper)).toEqual(['temp-unsched-scope-model', 'temp-unsched-scope-account'])

    await wrapper.findAll('[data-testid="temp-unsched-scope-model"]')[1].trigger('click')
    expect(checkedScopes(wrapper)).toEqual(['temp-unsched-scope-model', 'temp-unsched-scope-model'])

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(savedRules().map((rule: { scope: string }) => rule.scope)).toEqual(['model', 'model'])
    wrapper.unmount()
  })

  it('defaults a newly added rule to model scope', async () => {
    const wrapper = mountModal(buildAccountWithTempUnschedRules([]))

    const addRule = wrapper
      .findAll('button')
      .find((button) => button.text().includes('admin.accounts.tempUnschedulable.addRule'))
    await addRule!.trigger('click')

    expect(checkedScopes(wrapper)).toEqual(['temp-unsched-scope-model'])
    wrapper.unmount()
  })
})

describe('EditAccountModal ollama_cloud regressions', () => {
  beforeEach(() => {
    resetPlatformCatalog()
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
  })

  it('defaults missing api_protocol to adaptive and loads extra.allowed_models whitelist', async () => {
    const account = {
      ...buildAccount(),
      platform: 'ollama_cloud',
      type: 'apikey',
      credentials: {
        api_key: 'sk-ollama',
        account_mode: 'ollama_legacy'
      },
      extra: {
        allowed_models: ['qwen3.5:397b', 'gpt-oss:120b']
      }
    } as any
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('qwen3.5:397b,gpt-oss:120b')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const payload = updateAccountMock.mock.calls[0]?.[1]
    const submitted = payload?.credentials
    expect(submitted).toMatchObject({
      account_mode: 'ollama_legacy',
      api_protocol: 'adaptive',
      base_url: 'https://ollama.com/v1',
      model_mapping: {
        'qwen3.5:397b': 'qwen3.5:397b',
        'gpt-oss:120b': 'gpt-oss:120b'
      },
      api_base_urls: {
        chat_completions: 'https://ollama.com/v1',
        responses: 'https://ollama.com/v1',
        anthropic: 'https://ollama.com'
      }
    })
    expect(payload?.extra?.allowed_models).toBeUndefined()
    wrapper.unmount()
  })

  it('preserves custom base_url in chat_completions protocol and clears threshold override when switching to credits', async () => {
    const account = {
      ...buildAccount(),
      platform: 'ollama_cloud',
      type: 'apikey',
      credentials: {
        api_key: 'sk-ollama',
        account_mode: 'ollama_legacy',
        api_protocol: 'chat_completions',
        base_url: 'https://ollama-relay.internal/v1',
        account_scheduling_threshold: 85,
        model_mapping: { 'qwen3.5:397b': 'qwen3.5:397b' }
      },
      extra: {}
    } as any
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    const creditsBtn = wrapper
      .get('[data-testid="edit-generic-account-mode"]')
      .findAll('button')
      .find((btn) => btn.text().includes('admin.accounts.ollamaCloud.accountMode.credits'))
    expect(creditsBtn).toBeDefined()
    await creditsBtn!.trigger('click')
    await flushPromises()

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const submitted = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(submitted).toMatchObject({
      account_mode: 'ollama_credits',
      api_protocol: 'chat_completions',
      base_url: 'https://ollama-relay.internal/v1',
      monthly_credit_usd: 60,
      account_scheduling_threshold: null
    })
    wrapper.unmount()
  })

  it('loads, toggles, and clears openai_ignore_default_service_tier_downgrade on OpenAI API key accounts', async () => {
    const account = {
      ...buildAccount(),
      platform: 'openai',
      type: 'apikey',
      credentials: {
        api_key: 'sk-relay',
        base_url: 'http://127.0.0.1:8080/v1'
      },
      extra: {
        openai_ignore_default_service_tier_downgrade: true
      }
    } as any
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-ignore-default-service-tier-downgrade-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')
    expect(
      wrapper.find('[data-testid="openai-ignore-default-service-tier-downgrade-custom-base-url-hint"]').exists()
    ).toBe(false)

    await toggle.trigger('click')
    expect(toggle.attributes('aria-checked')).toBe('false')
    expect(
      wrapper.find('[data-testid="openai-ignore-default-service-tier-downgrade-custom-base-url-hint"]').exists()
    ).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty(
      'openai_ignore_default_service_tier_downgrade'
    )
    wrapper.unmount()
  })

  it('enables openai_ignore_default_service_tier_downgrade and hides toggle on OpenAI OAuth', async () => {
    const apiKeyAccount = {
      ...buildAccount(),
      platform: 'openai',
      type: 'apikey',
      credentials: {
        api_key: 'sk-relay',
        base_url: 'https://codex-relay.example.com/v1'
      },
      extra: {}
    } as any
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(apiKeyAccount)

    const wrapper = mountModal(apiKeyAccount)
    expect(
      wrapper.find('[data-testid="openai-ignore-default-service-tier-downgrade-custom-base-url-hint"]').exists()
    ).toBe(true)
    await wrapper.get('[data-testid="openai-ignore-default-service-tier-downgrade-toggle"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(
      updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_ignore_default_service_tier_downgrade
    ).toBe(true)
    wrapper.unmount()

    const oauthAccount = {
      ...buildAccount(),
      platform: 'openai',
      type: 'oauth',
      extra: {}
    } as any
    const oauthWrapper = mountModal(oauthAccount)
    expect(
      oauthWrapper.find('[data-testid="openai-ignore-default-service-tier-downgrade-toggle"]').exists()
    ).toBe(false)
    oauthWrapper.unmount()
  })

  it('切回官方地址时停用并清除中转档位设置', async () => {
    const account = {
      ...buildAccount(),
      platform: 'openai' as const,
      type: 'apikey' as const,
      credentials: { api_key: 'sk-test', base_url: 'https://relay.example/v1' },
      extra: { openai_ignore_default_service_tier_downgrade: true }
    }
    updateAccountMock.mockReset().mockResolvedValue(account)
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-ignore-default-service-tier-downgrade-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')
    await wrapper.get('input[placeholder="https://api.openai.com"]').setValue('https://api.openai.com/v1')
    expect(toggle.attributes('disabled')).toBeDefined()
    expect(toggle.attributes('aria-checked')).toBe('false')
    await wrapper.get('input[placeholder="https://api.openai.com"]').setValue('https://another-relay.example/v1')
    expect(toggle.attributes('disabled')).toBeUndefined()
    expect(toggle.attributes('aria-checked')).toBe('false')
    await wrapper.get('input[placeholder="https://api.openai.com"]').setValue('https://api.openai.com/v1')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty(
      'openai_ignore_default_service_tier_downgrade'
    )
    wrapper.unmount()
  })

  it('resyncs openai_ignore_default_service_tier_downgrade when switching account prop while mounted', async () => {
    const enabledAccount = {
      ...buildAccount(),
      id: 101,
      platform: 'openai',
      type: 'apikey',
      credentials: { api_key: 'sk-1', base_url: 'http://127.0.0.1:8080/v1' },
      extra: { openai_ignore_default_service_tier_downgrade: true }
    } as any
    const disabledAccount = {
      ...buildAccount(),
      id: 102,
      platform: 'openai',
      type: 'apikey',
      credentials: { api_key: 'sk-2', base_url: 'https://api.openai.com' },
      extra: {}
    } as any

    const wrapper = mountModal(enabledAccount)
    expect(
      wrapper.get('[data-testid="openai-ignore-default-service-tier-downgrade-toggle"]').attributes('aria-checked')
    ).toBe('true')

    await wrapper.setProps({ account: disabledAccount })
    expect(
      wrapper.get('[data-testid="openai-ignore-default-service-tier-downgrade-toggle"]').attributes('aria-checked')
    ).toBe('false')
    wrapper.unmount()
  })
})

describe('EditAccountModal typesafe regressions', () => {
  beforeEach(() => {
    resetPlatformCatalog()
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset().mockResolvedValue({ has_risk: false })
  })

  it('loads extra.allowed_models whitelist for typesafe accounts', async () => {
    const account = {
      ...buildAccount(),
      platform: 'typesafe',
      type: 'apikey',
      credentials: {
        api_key: 'ts-secret',
        base_url: 'https://api.typesafe.ai'
      },
      extra: {
        allowed_models: ['jev-1.16.0', 'clef-2']
      }
    } as any
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('jev-1.16.0,clef-2')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const payload = updateAccountMock.mock.calls[0]?.[1]
    const submitted = payload?.credentials
    expect(submitted).toMatchObject({
      base_url: 'https://api.typesafe.ai',
      model_mapping: {
        'jev-1.16.0': 'jev-1.16.0',
        'clef-2': 'clef-2'
      }
    })
    expect(payload?.extra?.allowed_models).toBeUndefined()
    wrapper.unmount()
  })
})
