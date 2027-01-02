export const ANTHROPIC_SETUP_TOKEN_PREFIX = 'sk-ant-oat01-'
export const ANTHROPIC_SESSION_KEY_PREFIX = 'sk-ant-sid01-'
export const ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN = 31536000 // 365 days in seconds

export type AnthropicAuthValidationCode =
  | 'session_key_mismatch'
  | 'auth_code_mismatch'
  | 'setup_token_mismatch'
  | 'invalid_prefix'
  | 'multiple_not_allowed'

export interface AnthropicAuthValidationResult {
  code: AnthropicAuthValidationCode
  messageKey: string
}

export function parseAnthropicTokenLines(input: string): string[] {
  return input
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line.length > 0)
}

export function validateAnthropicSetupTokenInput(
  input: string,
  options?: { allowMultiple?: boolean }
): AnthropicAuthValidationResult | null {
  const tokens = parseAnthropicTokenLines(input)
  if (tokens.length === 0) {
    return null
  }

  for (const token of tokens) {
    if (token.startsWith(ANTHROPIC_SESSION_KEY_PREFIX)) {
      return {
        code: 'session_key_mismatch',
        messageKey: 'admin.accounts.oauth.setupTokenSessionKeyMismatch'
      }
    }
    if (token.includes('#')) {
      return {
        code: 'auth_code_mismatch',
        messageKey: 'admin.accounts.oauth.setupTokenAuthCodeMismatch'
      }
    }
    if (
      !token.startsWith(ANTHROPIC_SETUP_TOKEN_PREFIX) ||
      token.length <= ANTHROPIC_SETUP_TOKEN_PREFIX.length ||
      /\s/.test(token)
    ) {
      return {
        code: 'invalid_prefix',
        messageKey: 'admin.accounts.oauth.setupTokenInvalidPrefix'
      }
    }
  }

  if (options?.allowMultiple === false && tokens.length > 1) {
    return {
      code: 'multiple_not_allowed',
      messageKey: 'admin.accounts.oauth.setupTokenSingleOnly'
    }
  }

  return null
}

export function validateAnthropicCookieInput(input: string): AnthropicAuthValidationResult | null {
  const keys = parseAnthropicTokenLines(input)
  if (keys.length === 0) {
    return null
  }

  for (const key of keys) {
    if (key.startsWith(ANTHROPIC_SETUP_TOKEN_PREFIX)) {
      return {
        code: 'setup_token_mismatch',
        messageKey: 'admin.accounts.oauth.cookieSetupTokenMismatch'
      }
    }
    if (key.includes('#')) {
      return {
        code: 'auth_code_mismatch',
        messageKey: 'admin.accounts.oauth.cookieAuthCodeMismatch'
      }
    }
  }

  return null
}

export function validateAnthropicManualCodeInput(
  input: string
): AnthropicAuthValidationResult | null {
  const trimmed = input.trim()
  if (!trimmed) {
    return null
  }

  if (trimmed.startsWith(ANTHROPIC_SETUP_TOKEN_PREFIX)) {
    return {
      code: 'setup_token_mismatch',
      messageKey: 'admin.accounts.oauth.manualSetupTokenMismatch'
    }
  }

  if (trimmed.startsWith(ANTHROPIC_SESSION_KEY_PREFIX)) {
    return {
      code: 'session_key_mismatch',
      messageKey: 'admin.accounts.oauth.manualSessionKeyMismatch'
    }
  }

  return null
}

export function buildAnthropicDirectSetupTokenCredentials(
  accessToken: string,
  options?: { nowSeconds?: number; clearRefreshToken?: boolean }
): Record<string, unknown> {
  const nowSeconds = options?.nowSeconds ?? Math.floor(Date.now() / 1000)
  const credentials: Record<string, unknown> = {
    access_token: accessToken.trim(),
    token_type: 'Bearer',
    scope: 'user:inference',
    expires_in: ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN,
    expires_at: nowSeconds + ANTHROPIC_SETUP_TOKEN_DEFAULT_EXPIRES_IN
  }
  if (options?.clearRefreshToken) {
    credentials.refresh_token = ''
  }
  return credentials
}
