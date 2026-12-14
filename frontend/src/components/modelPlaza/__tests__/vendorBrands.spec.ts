import { describe, expect, it } from 'vitest'
import { PLAZA_VENDOR_ORDER, PLAZA_VENDOR_OTHER, type PlazaVendor } from '../vendorTabs'
import {
  VENDOR_BRANDS,
  VENDOR_TINT_ALPHA,
  VENDOR_TINT_ALPHA_DARK,
  vendorBrandVars,
} from '../vendorBrands'

/**
 * 期望表照抄主人 2026-11-24 给的色值表（亮色 + 深色两份）。
 *
 * 为什么在测试里再抄一遍而不是 `expect(VENDOR_BRANDS).toEqual(VENDOR_BRANDS)`：
 * 那样是自我印证 —— 源表被改错也照样绿。这里是对外契约。
 */
const EXPECTED: Record<PlazaVendor, { brand: string; brandDark: string }> = {
  codex: { brand: '#10A37F', brandDark: '#2DD4A8' },
  Claude: { brand: '#D97757', brandDark: '#E89A7C' },
  DeepSeek: { brand: '#4D6BFE', brandDark: '#8FA2FF' },
  GLM: { brand: '#3A5BFF', brandDark: '#8B9BFF' },
  Gemini: { brand: '#4285F4', brandDark: '#8AB4F8' },
  Grok: { brand: '#111827', brandDark: '#E5E7EB' },
  Qwen: { brand: '#615CED', brandDark: '#A5A1F4' },
  other: { brand: '#6B7280', brandDark: '#9CA3AF' },
}

const HEX6 = /^#[0-9a-fA-F]{6}$/
const HEX8 = /^#[0-9a-fA-F]{8}$/

describe('vendorBrands —— 厂商品牌专属色', () => {
  it('7 个厂商 + 兜底档都有一份品牌色，且与主人给的色值表逐条一致', () => {
    expect(Object.keys(VENDOR_BRANDS).sort()).toEqual([...PLAZA_VENDOR_ORDER, PLAZA_VENDOR_OTHER].sort())
    for (const vendor of [...PLAZA_VENDOR_ORDER, PLAZA_VENDOR_OTHER] as PlazaVendor[]) {
      expect(VENDOR_BRANDS[vendor]).toEqual(EXPECTED[vendor])
    }
  })

  it('色值是 6 位 hex，淡底是「同一个品牌色 + 透明度后缀」的 8 位 hex', () => {
    for (const vendor of [...PLAZA_VENDOR_ORDER, PLAZA_VENDOR_OTHER] as PlazaVendor[]) {
      const { brand, brandDark } = VENDOR_BRANDS[vendor]
      expect(brand).toMatch(HEX6)
      expect(brandDark).toMatch(HEX6)
      expect(VENDOR_TINT_ALPHA).toBe('14')
      expect(VENDOR_TINT_ALPHA_DARK).toBe('2e')
      const vars = vendorBrandVars(vendor)
      expect(vars['--vb-tint']).toBe(`${brand}${VENDOR_TINT_ALPHA}`)
      expect(vars['--vb-tint-dark']).toBe(`${brandDark}${VENDOR_TINT_ALPHA_DARK}`)
      expect(vars['--vb-tint']).toMatch(HEX8)
      expect(vars['--vb-tint-dark']).toMatch(HEX8)
    }
  })

  it('亮暗两套是同一个色相的两个亮度：深色下换提亮版，绝不能和亮色那份一模一样', () => {
    for (const vendor of [...PLAZA_VENDOR_ORDER, PLAZA_VENDOR_OTHER] as PlazaVendor[]) {
      const { brand, brandDark } = VENDOR_BRANDS[vendor]
      expect(brandDark).not.toBe(brand)
    }
  })

  it('xAI 黑在深色主题下换成浅灰（#111827 落在深底上等于看不见）', () => {
    expect(vendorBrandVars('Grok')).toEqual({
      '--vb': '#111827',
      '--vb-dark': '#E5E7EB',
      '--vb-tint': '#11182714',
      '--vb-tint-dark': '#E5E7EB2e',
    })
  })

  it('认不出前缀的兜底档用中性灰，不冒充任何一家的品牌色', () => {
    const brandColors = PLAZA_VENDOR_ORDER.map((vendor) => VENDOR_BRANDS[vendor].brand)
    expect(brandColors).not.toContain(VENDOR_BRANDS[PLAZA_VENDOR_OTHER].brand)
  })

  it('真厂商之间不撞色（7 个按钮要一眼分得开）', () => {
    const brands = PLAZA_VENDOR_ORDER.map((vendor) => VENDOR_BRANDS[vendor].brand)
    expect(new Set(brands).size).toBe(PLAZA_VENDOR_ORDER.length)
  })
})
