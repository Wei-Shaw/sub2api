import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { Account } from '@/types'
import ClaudeResetCreditsCell from '../ClaudeResetCreditsCell.vue'
import OpenAIQuotaResetCell from '../OpenAIQuotaResetCell.vue'

const query = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin/claudeResetCredits', () => ({
  getClaudeResetCredits: query,
  redeemClaudeResetCredit: vi.fn()
}))
vi.mock('@/api/admin/accounts', () => ({
  refreshOpenAIQuota: vi.fn(),
  resetOpenAIQuota: vi.fn(),
  refreshOpenAIReferrals: vi.fn(),
  sendOpenAIReferralInvite: vi.fn()
}))

enableAutoUnmount(afterEach)
const previous = i18n.global.locale.value
afterEach(() => { i18n.global.locale.value = previous })

const global = {
  plugins: [i18n],
  stubs: {
    ConfirmDialog: {
      props: ['show', 'title', 'message'],
      template: '<div v-if="show" data-testid="confirm">{{ title }} {{ message }}</div>'
    }
  }
}

async function switchLanguage(locale: 'ru' | 'en' | 'zh') {
  await loadLocaleMessages(locale)
  i18n.global.locale.value = locale
  await nextTick()
}

const date = new Date(2099, 6, 4, 15, 5)
const expires_at = date.toISOString()
const account = {
  id: 1, platform: 'openai', type: 'oauth',
  extra: { codex_reset_credit_snapshot: { available_count: 2, credits: [{ expires_at }, { expires_at }] } }
} as Account

describe('reset credits: locale and consequences', () => {
  it('distinguishes the held Claude credits after redemption from the current availability', async () => {
    await switchLanguage('ru')
    query.mockResolvedValue({
      available_count: 1, fetched_at: expires_at, eligible: true,
      credits: [
        { resets_left: 1, expires_at, redeemable: true, clears: ['five_hour', 'seven_day'] },
        { resets_left: 2, expires_at, redeemable: false, clears: ['five_hour'] }
      ]
    })
    const wrapper = mount(ClaudeResetCreditsCell, {
      props: { account: { ...account, platform: 'anthropic' } }, global
    })
    await wrapper.get('[data-testid="claude-reset-count"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="claude-reset-redeem"]').trigger('click')
    const dialog = wrapper.get('[data-testid="confirm"]').text()
    expect(dialog).toContain('5 часов, 7 дней')
    expect(dialog).toContain('один сброс')
    expect(dialog).toContain('Останется сбросов: 2')
    const expiry = wrapper.get('[data-testid="claude-reset-expiry"]')
    expect(expiry.text()).toContain('04.07')
    expect(expiry.attributes('title')).toContain('04.07.2099')
    await switchLanguage('en')
    expect(expiry.attributes('title')).toContain('07/04/2099')
  })

  it('shows the Codex credit count before use and does not promise a specific period', async () => {
    await switchLanguage('ru')
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account }, global })
    await wrapper.findAll('button')[1].trigger('click')
    const dialog = wrapper.get('[data-testid="confirm"]').text()
    expect(dialog).toContain('Сейчас доступно кредитов сброса: 2')
    expect(dialog).toContain('один кредит')
    expect(dialog).toContain('лимиты Codex')
    expect(dialog).not.toContain('недельн')
    await wrapper.setProps({ account: { ...account, id: 2, parent_account_id: 1 } })
    const reset = wrapper.findAll('button')[1]
    expect(reset.attributes('disabled')).toBeDefined()
    expect(reset.attributes('title')).toContain('родительский аккаунт')
    expect(reset.attributes('title')).not.toContain('недельн')
  })

  it('reformats the same Codex expiry when the UI language changes', async () => {
    const wrapper = mount(OpenAIQuotaResetCell, { props: { account }, global })
    for (const locale of ['ru', 'en', 'zh', 'ru'] as const) {
      await switchLanguage(locale)
      const options: Intl.DateTimeFormatOptions = {
        month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit'
      }
      const short = new Intl.DateTimeFormat(locale, options).format(date)
      const full = new Intl.DateTimeFormat(locale, { ...options, year: 'numeric' }).format(date)
      expect(wrapper.text()).toContain(short)
      expect(wrapper.findAll('[title]').some(node => node.attributes('title')?.includes(full))).toBe(true)
    }
  })
})
