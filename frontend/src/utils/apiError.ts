/**
 * Centralized API error message extraction
 *
 * The API client interceptor rejects with a plain object: { status, code, message, error }
 * This utility extracts the user-facing message from any error shape.
 */

import { getLocale, i18n } from '@/i18n'

interface ApiErrorLike {
  status?: number
  code?: number | string
  message?: string
  error?: string
  reason?: string
  metadata?: Record<string, unknown>
  response?: {
    data?: {
      detail?: string
      message?: string
      code?: number | string
      reason?: string
      metadata?: Record<string, unknown>
    }
  }
}

/**
 * Extract the error code from an API error object.
 *
 * Prefers the string `reason` (e.g. "PAYMENT_PROVIDER_MISCONFIGURED") over the
 * numeric HTTP `code`, because reason is granular enough to drive i18n lookup
 * while HTTP code is not.
 */
export function extractApiErrorCode(err: unknown): string | undefined {
  if (!err || typeof err !== 'object') return undefined
  const e = err as ApiErrorLike
  const code = e.reason ?? e.code ?? e.response?.data?.code
  return code != null ? String(code) : undefined
}

/**
 * Extract metadata (interpolation params) from an API error object.
 * Backend errors carry `metadata` with template variables that fill i18n placeholders.
 */
export function extractApiErrorMetadata(err: unknown): Record<string, unknown> | undefined {
  if (!err || typeof err !== 'object') return undefined
  const e = err as ApiErrorLike
  return e.metadata
}

const existingErrorKeys: Record<string, string> = {
  USER_NOT_ACTIVE: 'auth.errors.USER_NOT_ACTIVE',
  EMAIL_BLOCKED: 'auth.errors.EMAIL_BLOCKED',
  INVALID_EMAIL: 'auth.invalidEmail',
  PASSWORD_REQUIRED: 'auth.passwordRequired',
  PASSWORD_TOO_SHORT: 'auth.passwordMinLength',
  REGISTRATION_DISABLED: 'auth.registrationDisabled',
  EMAIL_VERIFY_REQUIRED: 'auth.verifyYourEmail',
  VERIFY_CODE_REQUIRED: 'auth.codeRequired',
  INVITATION_CODE_REQUIRED: 'auth.invitationCodeRequired',
  INVITATION_CODE_INVALID: 'auth.invitationCodeInvalid',
  TOKEN_EXPIRED: 'auth.reloginRequired',
  ACCESS_TOKEN_EXPIRED: 'auth.reloginRequired',
  TOKEN_REVOKED: 'auth.reloginRequired',
  REFRESH_TOKEN_EXPIRED: 'auth.reloginRequired',
}

const accountValidationReasons: Record<string, true> = {
  OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_INVALID: true,
  OPENAI_IGNORE_DEFAULT_SERVICE_TIER_DOWNGRADE_ACCOUNT_INVALID: true,
  OPENAI_TIER_CUSTOM_ENDPOINT_REQUIRED: true,
  OPENAI_BULK_TARGET_INVALID: true,
  OPENAI_AUTO_RESET_CREDIT_CONDITION_INVALID: true,
  OPENAI_AUTO_RESET_CREDIT_CONDITION_REQUIRED: true,
}

/** Localize a known error for display without changing the original error. */
export function extractLocalizedApiErrorMessage(err: unknown): string | undefined {
  if (!err || typeof err !== 'object') return undefined

  const error = err as ApiErrorLike
  const reason = error.reason ?? error.response?.data?.reason
  const locale = getLocale()
  if (typeof reason === 'string' && Object.prototype.hasOwnProperty.call(accountValidationReasons, reason)) {
    const key = `errors.api.${reason}`
    if (!i18n.global.te(key, locale)) return undefined
    if (reason === 'OPENAI_BULK_TARGET_INVALID') {
      const accountID = (error.metadata ?? error.response?.data?.metadata)?.account_id
      const detail = error.response?.data?.message || error.response?.data?.detail || error.message
      if (typeof accountID !== 'string' || !accountID) return detail || reason
      const summary = i18n.global.t(key, { account_id: accountID })
      return detail ? `${summary}\n${detail}` : summary
    }
    return i18n.global.t(key)
  }
  if (locale !== 'ru') return undefined

  let key: string
  if (typeof reason === 'string' && reason) {
    key = Object.prototype.hasOwnProperty.call(existingErrorKeys, reason)
      ? existingErrorKeys[reason]
      : `errors.api.${reason}`
  } else if (error.status === 401 && error.code === 'TOKEN_REFRESH_FAILED') {
    key = 'auth.reloginRequired'
  } else if (error.status === 0 && (error.code === 'ECONNABORTED' || error.code === 'ETIMEDOUT')) {
    key = 'errors.timeout'
  } else if (error.status === 0 && (error.code === 'ERR_NETWORK' || error.code === 'TOKEN_REFRESH_UNAVAILABLE')) {
    key = 'errors.networkError'
  } else {
    return undefined
  }

  return i18n.global.te(key, 'ru') ? i18n.global.t(key) : undefined
}

type TranslateFn = (key: string, params?: Record<string, unknown>) => string
type TranslateWithExistsFn = TranslateFn & { te?: (key: string) => boolean }

/**
 * Translate a value via i18n if a matching key exists, otherwise return the original.
 * Example: "certSerial" → t('admin.settings.payment.field_certSerial') → "证书序列号".
 */
function tryTranslate(t: TranslateFn, key: string, fallback: string): string {
  const translated = t(key)
  if (translated === key) return fallback
  const te = (t as TranslateWithExistsFn).te
  if (te && !te(key)) return fallback
  return translated
}

/**
 * Replace raw config field names in metadata (e.g. "certSerial") with their
 * localized UI labels (e.g. "证书序列号"), using the provider-config field i18n namespace.
 * Handles both single `key` and `/`-joined `keys` patterns used by wxpay errors.
 */
function localizeMetadata(metadata: Record<string, unknown>, t: TranslateFn): Record<string, unknown> {
  const out: Record<string, unknown> = { ...metadata }
  if (typeof out.key === 'string') {
    out.key = tryTranslate(t, `admin.settings.payment.field_${out.key}`, out.key)
  }
  if (typeof out.keys === 'string') {
    out.keys = out.keys
      .split('/')
      .map(k => tryTranslate(t, `admin.settings.payment.field_${k}`, k))
      .join(' / ')
  }
  return out
}

/**
 * Extract a localized error message from an API error by looking up
 * `<namespace>.<REASON>` in i18n and substituting metadata as placeholders.
 *
 * Config-field names in metadata (`key` / `keys`) are automatically translated
 * to their UI labels before substitution, so error messages read like
 * "缺少必填项：证书序列号" instead of "缺少必填项：certSerial".
 *
 * @param err      - The caught error
 * @param t        - Vue i18n translate function
 * @param namespace- i18n key prefix, e.g. "payment.errors"
 * @param fallback - Fallback key or plain string if no localized mapping exists
 */
export function extractI18nErrorMessage(
  err: unknown,
  t: TranslateFn,
  namespace: string,
  fallback: string,
): string {
  const code = extractApiErrorCode(err)
  if (code) {
    const key = `${namespace}.${code}`
    const rawMetadata = extractApiErrorMetadata(err) ?? {}
    const metadata = localizeMetadata(rawMetadata, t)
    const translated = t(key, metadata)
    // Vue i18n returns the key itself when missing; detect that and fall back.
    if (translated !== key) return translated
    // If the framework exposes `te`, use it to double-check.
    const te = (t as TranslateWithExistsFn).te
    if (te && te(key)) return translated
  }
  return extractApiErrorMessage(err, fallback)
}

/**
 * Extract a displayable error message from an API error.
 *
 * @param err - The caught error (unknown type)
 * @param fallback - Fallback message if none can be extracted (use t('common.error') or similar)
 * @param i18nMap - Optional map of error codes to i18n translated strings
 */
export function extractApiErrorMessage(
  err: unknown,
  fallback = 'Unknown error',
  i18nMap?: Record<string, string>,
): string {
  if (!err) return fallback

  // Try i18n mapping by error code first
  if (i18nMap) {
    const code = extractApiErrorCode(err)
    if (code && i18nMap[code]) return i18nMap[code]
  }

  const localized = extractLocalizedApiErrorMessage(err)
  if (localized) return localized

  // Plain object from API client interceptor (most common case)
  if (typeof err === 'object' && err !== null) {
    const e = err as ApiErrorLike
    // Interceptor shape: { message, error }
    if (e.message) return e.message
    if (e.error) return e.error
    // Legacy axios shape: { response.data.detail }
    if (e.response?.data?.detail) return e.response.data.detail
    if (e.response?.data?.message) return e.response.data.message
  }

  // Standard Error
  if (err instanceof Error) return err.message

  // Last resort
  const str = String(err)
  return str === '[object Object]' ? fallback : str
}
