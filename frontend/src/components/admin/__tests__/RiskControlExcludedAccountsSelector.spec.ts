import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import RiskControlExcludedAccountsSelector from '../RiskControlExcludedAccountsSelector.vue'
import type { ContentModerationExcludedAccount } from '@/api/admin/riskControl'

const { searchAccounts, showError } = vi.hoisted(() => ({
  searchAccounts: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    riskControl: {
      searchAccounts,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
  }),
}))

vi.mock('@/utils/apiError', () => ({
  extractApiErrorMessage: (_err: unknown, fallback: string) => fallback,
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) =>
        key.replace(/\{(\w+)\}/g, (_, token) => String(params?.[token] ?? `{${token}}`)),
    }),
  }
})

describe('RiskControlExcludedAccountsSelector', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    searchAccounts.mockReset()
    showError.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('disables search input when selected groups mode has no checked groups', () => {
    const wrapper = mount(RiskControlExcludedAccountsSelector, {
      props: {
        modelValue: [],
        allGroups: false,
        groupIds: [],
      },
      global: {
        stubs: { Icon: true },
      },
    })

    const input = wrapper.get('[data-test="excluded-account-search"]')
    expect((input.element as HTMLInputElement).disabled).toBe(true)
    expect(input.attributes('placeholder')).toBe(
      'admin.riskControl.excludedAccounts.selectGroupFirst'
    )
    wrapper.unmount()
  })

  it('searches across selected anthropic and openai groups and adds OAuth or API Key accounts', async () => {
    const candidates: ContentModerationExcludedAccount[] = [
      { id: 12, name: 'Claude-OAuth-Pro', platform: 'anthropic', type: 'oauth' },
      { id: 35, name: 'OpenAI-Key-Enterprise', platform: 'openai', type: 'apikey' },
    ]
    searchAccounts.mockResolvedValue(candidates)

    let currentModel: ContentModerationExcludedAccount[] = []
    const wrapper = mount(RiskControlExcludedAccountsSelector, {
      props: {
        modelValue: currentModel,
        allGroups: false,
        groupIds: [3, 8, 9],
        'onUpdate:modelValue': (val: ContentModerationExcludedAccount[]) => {
          currentModel = val
          void wrapper.setProps({ modelValue: val })
        },
      },
      global: {
        stubs: { Icon: true },
      },
    })

    const input = wrapper.get('[data-test="excluded-account-search"]')
    await input.setValue('pro')
    vi.advanceTimersByTime(300)
    await flushPromises()

    expect(searchAccounts).toHaveBeenCalledWith({
      search: 'pro',
      all_groups: false,
      group_ids: [3, 8, 9],
      limit: 20,
    })

    const option12 = wrapper.get('[data-test="excluded-account-option-12"]')
    expect(option12.text()).toContain('Claude-OAuth-Pro')
    expect(option12.text()).toContain('OAuth')
    await option12.trigger('click')
    await flushPromises()

    expect(currentModel).toEqual([candidates[0]])
    expect(wrapper.get('[data-test="excluded-account-chip-12"]').text()).toContain('Claude-OAuth-Pro')

    const option35 = wrapper.get('[data-test="excluded-account-option-35"]')
    expect(option35.text()).toContain('API Key')
    await option35.trigger('click')
    await flushPromises()

    expect(currentModel).toHaveLength(2)

    await wrapper.get('[data-test="excluded-account-remove-12"]').trigger('click')
    await flushPromises()
    expect(currentModel).toEqual([candidates[1]])

    await wrapper.get('[data-test="excluded-accounts-clear"]').trigger('click')
    await flushPromises()
    expect(currentModel).toEqual([])
    wrapper.unmount()
  })
})
