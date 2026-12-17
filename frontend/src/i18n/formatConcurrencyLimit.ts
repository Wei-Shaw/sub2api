// A missing limit is not an unlimited one. Signed changes in the history are not limits.
export function formatConcurrencyLimit(
  value: number | null | undefined,
  t: (key: string) => string,
  formatCount: (count: number) => string = String,
): string {
  if (value == null || !Number.isInteger(value) || value < 0) return t('common.noData')
  return value === 0 ? t('profile.concurrencyUnlimited') : formatCount(value)
}
