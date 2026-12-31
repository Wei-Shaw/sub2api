import type { AlertSeverity } from '../types'

export function emailSeverityOptions(t: (key: string) => string): Array<{ value: AlertSeverity | ''; label: string }> {
  return [
    { value: '', label: t('admin.ops.email.minSeverityAll') },
    { value: 'critical', label: `${t('common.critical')} (P0)` },
    { value: 'warning', label: `${t('common.warning')} (P1)` },
    { value: 'info', label: `${t('common.info')} (P2/P3)` }
  ]
}
