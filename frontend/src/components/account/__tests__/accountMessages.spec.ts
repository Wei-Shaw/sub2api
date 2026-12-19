import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { afterEach, describe, expect, it } from 'vitest'
import { i18n, loadLocaleMessages } from '@/i18n'
import type { Account } from '@/types'
import AccountCapacityCell from '../AccountCapacityCell.vue'
import HeaderOverrideEditor from '../HeaderOverrideEditor.vue'

enableAutoUnmount(afterEach)

describe('account capacity and header validation', () => {
  it.each([
    ['ru', 'только привязанные сессии', 'Запросы приостановлены', 'Буфер: 20'],
    ['en', 'Sticky only', 'Blocked', 'Buffer: 20'],
    ['zh', '仅粘性会话', '已阻塞', '缓冲区: 20']
  ] as const)('shows both RPM states, the buffer and header symbols in %s', async (locale, sticky, blocked, buffer) => {
    const previous = i18n.global.locale.value
    await loadLocaleMessages(locale)
    i18n.global.locale.value = locale
    try {
      const global = { plugins: [createPinia(), i18n] }
      const account = {
        platform: 'anthropic', type: 'oauth', concurrency: 1,
        base_rpm: 100, current_rpm: 100, rpm_sticky_buffer: 20, rpm_strategy: 'tiered'
      } as Account
      const cell = mount(AccountCapacityCell, { props: { account }, global })
      const tooltip = () => cell.get('[title]').attributes('title')
      expect(tooltip()).toContain(sticky)
      expect(tooltip()).toContain(buffer)
      await cell.setProps({ account: { ...account, current_rpm: 120 } })
      expect(tooltip()).toContain(blocked)
      expect(tooltip()).toContain(buffer)

      const editor = mount(HeaderOverrideEditor, {
        props: { rows: [{ name: 'bad name', value: '' }] }, global
      })
      expect(editor.get('[data-testid="header-override-row-error"]').text()).toContain("!#$%&'*+-.^_`|~")
    } finally {
      i18n.global.locale.value = previous
    }
  })
})
