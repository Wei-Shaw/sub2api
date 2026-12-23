import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useAccountOAuth } from '../useAccountOAuth'
import { useAntigravityOAuth } from '../useAntigravityOAuth'

const mocks = vi.hoisted(() => ({
  generateAccountAuthUrl: vi.fn(),
  exchangeAccountCode: vi.fn(),
  generateAntigravityAuthUrl: vi.fn(),
  exchangeAntigravityCode: vi.fn(),
  refreshAntigravityToken: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      generateAuthUrl: mocks.generateAccountAuthUrl,
      exchangeCode: mocks.exchangeAccountCode
    },
    antigravity: {
      generateAuthUrl: mocks.generateAntigravityAuthUrl,
      exchangeCode: mocks.exchangeAntigravityCode,
      refreshAntigravityToken: mocks.refreshAntigravityToken
    }
  }
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: mocks.showError }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

beforeEach(() => vi.resetAllMocks())

describe('useAccountOAuth error extraction', () => {
  it.each([
    [{ status: 400, message: 'Selected proxy is unavailable' }, 'Selected proxy is unavailable'],
    [{ response: { data: { detail: 'OAuth session expired' } } }, 'OAuth session expired'],
    [{}, 'Failed to generate auth URL'],
    [null, 'Failed to generate auth URL']
  ])('preserves generateAuthUrl API error for %j', async (err, expected) => {
    mocks.generateAccountAuthUrl.mockRejectedValue(err)
    const oauth = useAccountOAuth()

    expect(await oauth.generateAuthUrl('oauth', 3)).toBe(false)
    expect(oauth.error.value).toBe(expected)
    expect(mocks.showError).toHaveBeenCalledWith(expected)
    expect(oauth.loading.value).toBe(false)
  })

  it('preserves normalized apiClient error in exchangeAuthCode and cookieAuth', async () => {
    mocks.exchangeAccountCode
      .mockRejectedValueOnce({ status: 400, message: 'Invalid authorization code' })
      .mockRejectedValueOnce({ status: 401, message: 'Invalid sessionKey' })

    const oauth = useAccountOAuth()
    oauth.sessionId.value = 'sess-1'
    oauth.authCode.value = 'code-1'

    expect(await oauth.exchangeAuthCode('oauth')).toBeNull()
    expect(oauth.error.value).toBe('Invalid authorization code')
    expect(mocks.showError).toHaveBeenCalledWith('Invalid authorization code')

    expect(await oauth.cookieAuth('oauth', 'sk-ant-sid01-test')).toBeNull()
    expect(oauth.error.value).toBe('Invalid sessionKey')
  })
})

describe('useAntigravityOAuth error extraction', () => {
  it.each([
    [{ status: 400, message: 'Selected proxy is unavailable' }, 'Selected proxy is unavailable'],
    [{ response: { data: { detail: 'Upstream OAuth rejected' } } }, 'Upstream OAuth rejected'],
    [{}, 'admin.accounts.oauth.antigravity.failedToGenerateUrl'],
    [null, 'admin.accounts.oauth.antigravity.failedToGenerateUrl']
  ])('preserves generateAuthUrl API error for %j', async (err, expected) => {
    mocks.generateAntigravityAuthUrl.mockRejectedValue(err)
    const oauth = useAntigravityOAuth()

    expect(await oauth.generateAuthUrl(5)).toBe(false)
    expect(oauth.error.value).toBe(expected)
    expect(mocks.showError).toHaveBeenCalledWith(expected)
    expect(oauth.loading.value).toBe(false)
  })

  it('preserves normalized apiClient error in exchangeAuthCode and validateRefreshToken', async () => {
    mocks.exchangeAntigravityCode.mockRejectedValue({
      status: 400,
      message: 'State mismatch'
    })
    mocks.refreshAntigravityToken.mockRejectedValue({
      status: 401,
      message: 'Refresh token revoked'
    })

    const oauth = useAntigravityOAuth()
    expect(
      await oauth.exchangeAuthCode({ code: 'abc', sessionId: 's1', state: 'st1' })
    ).toBeNull()
    expect(oauth.error.value).toBe('State mismatch')
    expect(mocks.showError).toHaveBeenCalledWith('State mismatch')

    mocks.showError.mockClear()
    expect(await oauth.validateRefreshToken('rt-expired')).toBeNull()
    expect(oauth.error.value).toBe('Refresh token revoked')
    expect(mocks.showError).not.toHaveBeenCalled()
  })
})
