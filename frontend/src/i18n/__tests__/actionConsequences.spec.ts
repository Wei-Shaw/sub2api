import { afterEach, beforeAll, describe, expect, it } from 'vitest'
import { i18n, loadLocaleMessages } from '@/i18n'

const original = i18n.global.locale.value
beforeAll(async () => { await loadLocaleMessages('ru') })
afterEach(() => { i18n.global.locale.value = original })

function text(key: string, values: Record<string, string | number> = {}) {
  i18n.global.locale.value = 'ru'
  const result = i18n.global.t(key, values)
  expect(result).not.toBe(key)
  return result.replace(/\s/g, ' ')
}

describe('Russian action consequences', () => {
  it('distinguishes a total quota reset from resetting counters for separate time windows', () => {
    const total = text('keys.resetQuotaConfirmMessage', { name: 'Example', used: '1,25 $' })
    expect(total).toContain('Example')
    expect(total).toContain('1,25 $')
    expect(total).toMatch(/исчерпан.*снова станет активным/i)
    const periods = text('keys.resetRateLimitConfirmMessage', { name: 'Example' })
    expect(periods).toContain('Example')
    expect(periods).toMatch(/5 часов.*сутки.*7 дней/)
    expect(periods).toMatch(/общ.*не измен/i)
    expect(text('keys.bulkEdit.hint')).toMatch(/может снова стать активным.*статус/i)
  })

  it('distinguishes inheriting a platform quota from disabling the per-user RPM limit', () => {
    expect(text('admin.settings.authSourceDefaults.platformQuotasOverrideHint')).toMatch(/пустым.*общую настройку.*0.*с баланса/i)
    expect(text('admin.settings.defaults.defaultPlatformQuotasHint')).toContain('с баланса')
    expect(text('admin.users.bulkLimits.rpmUnlimitedValue')).toMatch(/ограничения в группах сохранятся/i)
    expect(text('admin.users.bulkLimits.rpmValue', { value: 60 })).toContain('60')
  })

  it('distinguishes account-specific reserves, subscription assignments, and billing', () => {
    expect(text('admin.accounts.quotaControl.windowCost.stickyReserveHint')).toMatch(/0.*10 USD/)
    expect(text('admin.accounts.quotaControl.rpmLimit.stickyBufferHint')).toMatch(/сессий.*20 %.*/)
    expect(text('admin.groups.imagePricing.batchSectionHint')).toMatch(/0,8.*20 %.*удержания/)
    expect(text('admin.subscriptions.batchAssign.existingHint')).toMatch(/срок.*примечани/)
    expect(text('admin.ops.settings.recipientsHint')).toMatch(/пуст.*отключится/)
  })

  it('directs a sender to refresh the count instead of sending another invitation', () => {
    const confirmation = text('admin.accounts.openaiReferral.refreshFailed')
    expect(confirmation).toMatch(/отправлено.*Обновить.*повторно.*не нужно/i)
    expect(text('admin.accounts.openaiReferral.queryHint')).toContain('сколько приглашений осталось')
    expect(text('admin.accounts.openaiReferral.cacheFailed')).toContain(text('common.refresh'))
  })

  it('explains which selections and filters do not restrict the global delete action', () => {
    expect(text('admin.redeem.deleteAllUnusedConfirm')).toMatch(/всех типов.*поиск.*не учитываются.*нельзя/i)
    expect(text('admin.redeem.deleteAll')).not.toMatch(/все/i)
  })
})
