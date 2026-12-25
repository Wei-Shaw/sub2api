import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'
import ReAuthAccountModal from '../ReAuthAccountModal.vue'

const { accounts, exchangeCode } = vi.hoisted(() => ({
  accounts: {
    applyOAuthCredentials: vi.fn(),
    update: vi.fn(),
    clearError: vi.fn()
  },
  exchangeCode: vi.fn()
}))

vi.mock('@/api/admin', () => {
  const oauth = {
    generateAuthUrl: async () => ({ auth_url: 'https://example.com', session_id: 'session', state: 'state' }),
    exchangeCode
  }
  return { adminAPI: { accounts, gemini: oauth, antigravity: oauth } }
})
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key })
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() })
}))

async function reauthorize(account: Account) {
  const wrapper = mount(ReAuthAccountModal, {
    props: { show: true, account },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Icon: true,
        OAuthAuthorizationFlow: {
          data: () => ({ authCode: 'code', inputMethod: 'manual' }),
          template: '<button class="generate" @click="$emit(\'generate-url\')" />'
        }
      }
    }
  })

  await wrapper.get('.generate').trigger('click')
  await flushPromises()
  await wrapper.get('.btn-primary').trigger('click')
  await flushPromises()
  return wrapper
}

describe('ReAuthAccountModal Google code exchange', () => {
  beforeEach(() => {
    vi.resetAllMocks()
  })

  it.each(['gemini', 'antigravity'])('applies %s credentials through the merging endpoint', async (platform) => {
    const account = { id: 1, platform, type: 'oauth' } as Account
    const updated = { ...account, status: 'active' }
    accounts.applyOAuthCredentials.mockResolvedValue(updated)
    exchangeCode.mockResolvedValue({ access_token: 'new-access', refresh_token: 'new-refresh', project_id: 'new-project' })
    const wrapper = await reauthorize(account)

    expect(accounts.applyOAuthCredentials).toHaveBeenCalledWith(1, {
      type: 'oauth',
      credentials: expect.objectContaining({
        access_token: 'new-access',
        refresh_token: 'new-refresh',
        project_id: 'new-project'
      })
    })
    expect(accounts.update).not.toHaveBeenCalled()
    expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
    wrapper.unmount()
  })

  it('clears Antigravity identity fields the code exchange did not return', async () => {
    exchangeCode.mockResolvedValue({ access_token: 'new-access', refresh_token: 'new-refresh' })
    const wrapper = await reauthorize({ id: 1, platform: 'antigravity', type: 'oauth' } as Account)

    expect(accounts.applyOAuthCredentials).toHaveBeenCalledWith(1, {
      type: 'oauth',
      credentials: expect.objectContaining({ project_id: '', email: '', plan_type: '' })
    })
    wrapper.unmount()
  })
})
