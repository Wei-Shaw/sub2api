export const OPENAI_FAST_SUPPORTED_TYPES = new Set(['oauth', 'setup-token', 'apikey'])

export function supportsOpenAIFast(
  account: { platform?: string | null; type?: string | null } | null | undefined
): boolean {
  return (
    account?.platform === 'openai' &&
    typeof account.type === 'string' &&
    OPENAI_FAST_SUPPORTED_TYPES.has(account.type)
  )
}

export function isOpenAIFastEnabled(
  account: {
    platform?: string | null
    type?: string | null
    extra?: Record<string, unknown> | null
  } | null | undefined
): boolean {
  return supportsOpenAIFast(account) && account?.extra?.openai_force_fast === true
}
