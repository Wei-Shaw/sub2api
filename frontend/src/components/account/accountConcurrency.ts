/**
 * Account concurrency must be at least 1 when saved.
 * An empty draft is a normal in-progress edit and must not be coerced to 1.
 */
export function isSubmittableAccountConcurrency(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 1
}

/** Returns false and reports the field when the draft cannot be saved. */
export function ensureSubmittableAccountConcurrency(
  value: unknown,
  input: HTMLInputElement | null | undefined
): value is number {
  if (isSubmittableAccountConcurrency(value)) return true
  input?.reportValidity()
  return false
}
