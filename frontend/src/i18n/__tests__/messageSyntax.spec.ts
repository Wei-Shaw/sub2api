/**
 * 语言包「语法」护栏（2026-12-14 线上事故后补）。
 *
 * 事故经过：给「额外请求体」输入框写了一个 JSON 示例当占位符文案，
 * 直接放进 i18n（`'{\n  "temperature": 0.7 ...}'`）。vue-i18n 把 `{...}`
 * 当占位符语法解析，编译语言包时抛：
 *   SyntaxError: Invalid token in placeholder: '"temperature"'
 * 结果整个语言包加载失败 → 懒加载的 SettingsView 分块也失败 → **系统设置整页空白**。
 *
 * 已有的 localeKeyCompleteness 只比对「key 在两边都存在」，不编译文案，
 * 所以这种错误它抓不到。这里用 vue-i18n 自己的编译器把**每一条**文案都编一遍，
 * 有语法错误的直接红，并报出具体 key 路径。
 */
import { describe, expect, it } from 'vitest'
import { baseCompile } from '@intlify/message-compiler'

import en from '../locales/en'
import zh from '../locales/zh'

type LocaleTree = Record<string, unknown>

function flattenMessages(
  value: unknown,
  prefix = '',
  out: Array<{ key: string; message: string }> = []
): Array<{ key: string; message: string }> {
  if (typeof value === 'string') {
    out.push({ key: prefix, message: value })
    return out
  }
  if (value === null || typeof value !== 'object' || Array.isArray(value)) {
    return out
  }
  for (const [key, child] of Object.entries(value as LocaleTree)) {
    flattenMessages(child, prefix ? `${prefix}.${key}` : key, out)
  }
  return out
}

describe('语言包文案能通过 vue-i18n 编译器（防整页空白）', () => {
  for (const [locale, messages] of [
    ['zh', zh],
    ['en', en],
  ] as const) {
    it(`${locale}：每一条文案都能编译，没有非法占位符`, () => {
      const failures: string[] = []
      for (const { key, message } of flattenMessages(messages as unknown)) {
        try {
          baseCompile(message, {
            onError: (error) => {
              throw error
            },
            onWarn: () => {
              // 警告（比如未使用的占位符）不算致命，交给别的用例管
            },
          })
        } catch (error) {
          const detail = error instanceof Error ? error.message : String(error)
          failures.push(`${key}: ${detail}`)
        }
      }
      expect(
        failures,
        `这些文案里有 vue-i18n 解析不了的占位符/大括号（写 JSON 示例请放在组件里，别塞 i18n）：\n${failures.join('\n')}`
      ).toEqual([])
    })
  }
})
