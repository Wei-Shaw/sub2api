import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ru from '@/i18n/locales/ru'
import { emailSeverityOptions } from '../emailSeverity'

describe('email severity options', () => {
  it.each([
    ['zh', ['全部级别', '严重 (P0)', '警告 (P1)', '提示 (P2/P3)']],
    ['ru', ['Все уровни важности', 'Критично (P0)', 'Предупреждение (P1)', 'Информация (P2/P3)']],
    ['en', ['All severities', 'Critical (P0)', 'Warning (P1)', 'Info (P2/P3)']]
  ] as const)('matches email routing in %s without changing stored values', (locale, labels) => {
    const { t } = createI18n({ legacy: false, locale, fallbackLocale: false, messages: { en, zh, ru } }).global
    const options = emailSeverityOptions(t)
    expect(options.map(option => option.value)).toEqual(['', 'critical', 'warning', 'info'])
    expect(options.map(option => option.label)).toEqual(labels)
  })
})
