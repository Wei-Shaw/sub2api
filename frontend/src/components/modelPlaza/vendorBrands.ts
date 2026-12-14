/**
 * Pro 页厂商按钮的「品牌专属配色」。
 *
 * 为什么要单独一个文件、而且是纯数据 + 纯函数：
 *  1. 主人要的是「每家配一个网上通用的品牌识别色」，这份表是唯一的色值来源，
 *     视图里再写第二份 hex 就会两边分叉（改一处忘一处）；
 *  2. 这些 hex **不能写成 Tailwind 类名** —— Tailwind 编译期不认识任意色值
 *     （`bg-[#10A37F]` 这种才行，但那就等于把色值散进模板里了）。
 *     所以统一由这个文件产出「CSS 变量」，由 inline style 下发（见 vendorBrandVars）。
 *
 * ⚠️ 亮色 / 暗色**各给一份**，不是偷懒是为可读性：
 *  · xAI 黑 `#111827` 摆在深色底（dark-900 `#0f172a`）上几乎等于看不见，必须换浅色；
 *  · 深蓝紫那几家（DeepSeek / GLM / Gemini / Qwen）在白底上好看，在深底上会和背景糊在一起，
 *    换成同色相的提亮版对比度才够。
 *  两套分别是「品牌色」与「品牌色的亮化版本」，色相不动，所以仍然认得出是哪一家。
 */

import type { PlazaTabKey, PlazaVendor } from './vendorTabs'

/** 一家厂商的两套品牌色。 */
export interface VendorBrand {
  /** 亮色主题下用的品牌色（各家公开的识别色，别自己调） */
  brand: string
  /** 深色主题下用的提亮版（色相不变，只把亮度提上去） */
  brandDark: string
}

/**
 * 厂商 → 品牌色。前 7 个是主人 2026-11-24 给的色值表，逐条照搬。
 * `other` 是认不出前缀的兜底档：给中性灰，**不冒充**任何一家的品牌色。
 */
export const VENDOR_BRANDS: Record<PlazaVendor, VendorBrand> = {
  // OpenAI 绿
  codex: { brand: '#10A37F', brandDark: '#2DD4A8' },
  // Anthropic 陶土橙
  Claude: { brand: '#D97757', brandDark: '#E89A7C' },
  // DeepSeek 蓝
  DeepSeek: { brand: '#4D6BFE', brandDark: '#8FA2FF' },
  // 智谱蓝
  GLM: { brand: '#3A5BFF', brandDark: '#8B9BFF' },
  // Google 蓝
  Gemini: { brand: '#4285F4', brandDark: '#8AB4F8' },
  // xAI 黑：亮色下就是它；暗色下换浅灰 #E5E7EB，否则这一格等于没有颜色
  Grok: { brand: '#111827', brandDark: '#E5E7EB' },
  // 通义紫
  Qwen: { brand: '#615CED', brandDark: '#A5A1F4' },
  // 兜底档：中性灰
  other: { brand: '#6B7280', brandDark: '#9CA3AF' },
}

/** 选中态的淡底 = 品牌色 + 这两位不透明度（8 位 hex 的后两位）。亮色 8%。 */
export const VENDOR_TINT_ALPHA = '14'
/**
 * 深色主题的淡底不透明度：18%，比亮色那档重一点。
 * 为什么暗色要更重：同一个小透明度叠在深底上几乎看不出来，
 * 而叠在深底上的「够深」才是主人要的效果（不能变成一块发光的亮色块，那会盖过下面的模型卡）。
 */
export const VENDOR_TINT_ALPHA_DARK = '2e'

/**
 * 「生图」页签的品牌色（2026-12-10 新增）。
 *
 * 为什么给它单独一个颜色而不是复用某家厂商的：生图那一档里混着 OpenAI / Gemini 等好几家的
 * 生图模型，它属于**另一条产品线**，用任何一家的品牌色都会让人以为「生图 = 某一家」。
 * 这里取紫罗兰（和 7 家厂商的绿/橙/蓝/黑/紫都撞不上，暗色下也提亮过）。
 */
export const PLAZA_TAB_IMAGE_BRAND: VendorBrand = {
  brand: '#7C3AED',
  brandDark: '#A78BFA',
}

/** 页签 key → 品牌色（厂商那 8 档 + 「生图」）。 */
export function tabBrand(key: PlazaTabKey): VendorBrand {
  if (key === 'image') return PLAZA_TAB_IMAGE_BRAND
  return VENDOR_BRANDS[key]
}

/**
 * 一个厂商按钮要下发的 CSS 变量。
 *
 * 为什么不直接 inline 写 `backgroundColor`：选中/未选中是**两个状态**、亮色/暗色又是**两套主题**，
 * 算在 JS 里就得在组件里再监听一次主题切换（多一份会不同步的状态）。
 * 所以 hex 值走 CSS 变量（inline style 下发），「亮色用哪个变量、暗色用哪个变量」交给
 * 组件里的 scoped 样式按 `.dark` 判断 —— 与全站其余 `dark:` 样式同一个判断源（Tailwind `darkMode: 'class'`）。
 */
export function vendorBrandVars(vendor: PlazaTabKey) {
  const { brand, brandDark } = tabBrand(vendor)
  return {
    '--vb': brand,
    '--vb-dark': brandDark,
    '--vb-tint': `${brand}${VENDOR_TINT_ALPHA}`,
    '--vb-tint-dark': `${brandDark}${VENDOR_TINT_ALPHA_DARK}`,
  }
}
