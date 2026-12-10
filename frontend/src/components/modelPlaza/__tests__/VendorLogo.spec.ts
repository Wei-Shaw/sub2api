import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'

import VendorLogo from '../VendorLogo.vue'
import {
  VENDOR_LOGO_IMAGES,
  VENDOR_LOGO_INVERT_IN_DARK,
  VENDOR_LOGO_PATHS,
} from '../vendorLogos'

/**
 * 厂商图标（2026-12-10 主人两轮要求）：
 *   第一轮「左边的圆点变成对应的 logo」；第二轮「这几个图标一些肉眼看起来是不对的，
 *   比如说 Claude、GLM、qwen」。
 *
 * 这里钉三件事，都是「改回去就会立刻被发现」的那些：
 *   1. 那五家必须用**官方彩色图标**（base64 内联），不能再退回手抄的单色 path；
 *   2. 剩下两家（OpenAI 的结、生图的四角星）继续用 svg path，吃 currentColor；
 *   3. 黑色标志在暗色主题下要反相，否则等于看不见。
 */
describe('VendorLogo', () => {
  it('Claude / DeepSeek / GLM / Grok / Qwen 用的是官方彩色图标（<img> + data:image/png）', () => {
    for (const vendor of ['Claude', 'DeepSeek', 'GLM', 'Grok', 'Qwen'] as const) {
      expect(VENDOR_LOGO_IMAGES[vendor], `${vendor} 缺官方图标`).toMatch(/^data:image\/png;base64,/)
      const wrapper = mount(VendorLogo, { props: { vendor } })
      const img = wrapper.get('[data-testid="vendor-logo-img"]')
      expect(img.attributes('src')).toBe(VENDOR_LOGO_IMAGES[vendor])
      // 官方图形是彩色的，不许再被 currentColor 染成品牌色
      expect(img.attributes('fill')).toBeUndefined()
    }
  })

  it('codex 与「生图」仍然走单色 svg path（这两家本来就是几何单色标志）', () => {
    for (const vendor of ['codex', 'image'] as const) {
      expect(VENDOR_LOGO_PATHS[vendor], `${vendor} 缺 svg path`).toBeTruthy()
      const wrapper = mount(VendorLogo, { props: { vendor } })
      expect(wrapper.find('[data-testid="vendor-logo"]').exists()).toBe(true)
    }
  })

  it('黑色标志在暗色主题下带反相类（Claude / Grok），彩色标志不带', () => {
    expect(VENDOR_LOGO_INVERT_IN_DARK).toContain('Claude')
    expect(VENDOR_LOGO_INVERT_IN_DARK).toContain('Grok')

    const dark = mount(VendorLogo, { props: { vendor: 'Claude' } })
    expect(dark.get('[data-testid="vendor-logo-img"]').classes()).toContain('vendor-logo-invert-dark')

    const colored = mount(VendorLogo, { props: { vendor: 'Qwen' } })
    expect(colored.get('[data-testid="vendor-logo-img"]').classes()).not.toContain(
      'vendor-logo-invert-dark'
    )
  })

  it('认不出前缀的「其他」档：退化成一枚首字母方块，不留空', () => {
    const wrapper = mount(VendorLogo, { props: { vendor: 'other' } })
    expect(wrapper.get('[data-testid="vendor-logo-letter"]').text()).toBe('·')
  })
})
