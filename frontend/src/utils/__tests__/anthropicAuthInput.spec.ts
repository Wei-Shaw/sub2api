import { describe, expect, it } from 'vitest'
import {
  ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN,
  buildAnthropicDirectSetupTokenCredentials,
  parseAnthropicTokenLines,
  validateAnthropicCookieInput,
  validateAnthropicManualCodeInput,
  validateAnthropicSetupTokenInput
} from '../anthropicAuthInput'

describe('anthropicAuthInput', () => {
  it('parses non-empty trimmed token lines', () => {
    expect(parseAnthropicTokenLines('  sk-ant-oat01-a  \n\n  sk-ant-oat01-b \r\n')).toEqual([
      'sk-ant-oat01-a',
      'sk-ant-oat01-b'
    ])
  })

  describe('validateAnthropicSetupTokenInput', () => {
    it('accepts valid single and multiple sk-ant-oat01- tokens when allowMultiple is true', () => {
      expect(validateAnthropicSetupTokenInput('sk-ant-oat01-validtoken123', { allowMultiple: true })).toBeNull()
      expect(
        validateAnthropicSetupTokenInput(
          'sk-ant-oat01-token1\nsk-ant-oat01-token2',
          { allowMultiple: true }
        )
      ).toBeNull()
    })

    it('rejects multiple lines when allowMultiple is false', () => {
      expect(
        validateAnthropicSetupTokenInput(
          'sk-ant-oat01-token1\nsk-ant-oat01-token2',
          { allowMultiple: false }
        )
      ).toEqual({
        code: 'multiple_not_allowed',
        messageKey: 'admin.accounts.oauth.setupTokenSingleOnly'
      })
    })

    it('guides sessionKey mismatch to Cookie Auto-Auth', () => {
      expect(validateAnthropicSetupTokenInput('sk-ant-sid01-session123')).toEqual({
        code: 'session_key_mismatch',
        messageKey: 'admin.accounts.oauth.setupTokenSessionKeyMismatch'
      })
    })

    it('guides code#state mismatch to Manual Auth', () => {
      expect(validateAnthropicSetupTokenInput('abc123#state456')).toEqual({
        code: 'auth_code_mismatch',
        messageKey: 'admin.accounts.oauth.setupTokenAuthCodeMismatch'
      })
    })

    it('rejects invalid prefix or prefix-only input', () => {
      expect(validateAnthropicSetupTokenInput('sk-ant-api03-key')).toEqual({
        code: 'invalid_prefix',
        messageKey: 'admin.accounts.oauth.setupTokenInvalidPrefix'
      })
      expect(validateAnthropicSetupTokenInput('sk-ant-oat01-')).toEqual({
        code: 'invalid_prefix',
        messageKey: 'admin.accounts.oauth.setupTokenInvalidPrefix'
      })
    })
  })

  describe('validateAnthropicCookieInput', () => {
    it('accepts sk-ant-sid01- session keys', () => {
      expect(validateAnthropicCookieInput('sk-ant-sid01-valid')).toBeNull()
    })

    it('guides sk-ant-oat01- mismatch to Direct Setup Token', () => {
      expect(validateAnthropicCookieInput('sk-ant-oat01-cli-token')).toEqual({
        code: 'setup_token_mismatch',
        messageKey: 'admin.accounts.oauth.cookieSetupTokenMismatch'
      })
    })

    it('guides code#state mismatch to Manual Auth', () => {
      expect(validateAnthropicCookieInput('code123#state456')).toEqual({
        code: 'auth_code_mismatch',
        messageKey: 'admin.accounts.oauth.cookieAuthCodeMismatch'
      })
    })
  })

  describe('validateAnthropicManualCodeInput', () => {
    it('accepts code#state', () => {
      expect(validateAnthropicManualCodeInput('code123#state456')).toBeNull()
    })

    it('guides sk-ant-oat01- mismatch to Direct Setup Token', () => {
      expect(validateAnthropicManualCodeInput('sk-ant-oat01-cli-token')).toEqual({
        code: 'setup_token_mismatch',
        messageKey: 'admin.accounts.oauth.manualSetupTokenMismatch'
      })
    })

    it('guides sk-ant-sid01- mismatch to Cookie Auto-Auth', () => {
      expect(validateAnthropicManualCodeInput('sk-ant-sid01-session')).toEqual({
        code: 'session_key_mismatch',
        messageKey: 'admin.accounts.oauth.manualSessionKeyMismatch'
      })
    })
  })

  it('builds normalized direct setup-token credentials with 1-year expiry', () => {
    const creds = buildAnthropicDirectSetupTokenCredentials('  sk-ant-oat01-token  ', {
      nowSeconds: 1_700_000_000
    })
    expect(creds).toEqual({
      access_token: 'sk-ant-oat01-token',
      token_type: 'Bearer',
      scope: 'user:inference',
      expires_in: ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN,
      expires_at: 1_700_000_000 + ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN
    })

    const reauthCreds = buildAnthropicDirectSetupTokenCredentials('sk-ant-oat01-token', {
      nowSeconds: 1_700_000_000,
      clearRefreshToken: true
    })
    expect(reauthCreds.refresh_token).toBe('')
  })
})
