/**
 * VendorTabBar 挂载单测：这一排「在 Pro 页那个 flex 容器里到底怎么摆」。
 *
 * 为什么必须单独挂一次、不能只靠 dev 预览页看：
 *   · 预览页把三个 VendorTabBar 各自摆在**独立的一格**里 —— 它们天然就是满宽，
 *     那个页面照不出「被挤成按内容宽」的毛病（主人 2026-11-24 16:2x 的截图是在真页面上截的）；
 *   · jsdom **不算真实布局**（量不到像素宽度），所以这里退一步：把真实页面结构原样搬下来，
 *     断言结构上该有的东西 —— 根只有一个、两行是同一个纵向容器里的兄弟、
 *     根带着 `w-full`（撑满外层可滚容器）与 `min-w-[42rem]`（窄屏改为横向滚）。
 *     真实像素宽度由 dev 预览页里那段「同结构实测」在浏览器里量出来（见 MonitorStylePreviewView.vue），
 *     截图里直接印着数字，不靠肉眼估。
 */
import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import type { PropType } from 'vue'

import VendorTabBar from '../VendorTabBar.vue'
import {
  PLAZA_VENDOR_LABELS,
  PLAZA_VENDOR_ORDER,
  PLAZA_VENDOR_OTHER,
  type PlazaVendorTabItem,
} from '../vendorTabs'

/** 7 个真厂商；withOther=true 时再追加「其他」（它就是那个必须另起一行的一档）。 */
function tabs(withOther: boolean): PlazaVendorTabItem[] {
  const list: PlazaVendorTabItem[] = PLAZA_VENDOR_ORDER.map((key) => ({
    key,
    label: PLAZA_VENDOR_LABELS[key],
  }))
  if (withOther) list.push({ key: PLAZA_VENDOR_OTHER, label: '其他' })
  return list
}

/**
 * 把 Pro 页工具栏那三层结构原样搬过来：
 *   外层 flex 工具栏 → `flex min-w-0 flex-1 overflow-x-auto` 的可滚容器 → VendorTabBar + 自动刷新。
 * **少了外面那两层，量出来的就是假象** —— 宽度问题的根因正是「作为 flex 子项没有 width」。
 */
const ProToolbarRepro = defineComponent({
  components: { VendorTabBar },
  props: {
    items: { type: Array as PropType<PlazaVendorTabItem[]>, required: true },
  },
  template: `
    <div class="flex flex-nowrap items-center gap-1.5">
      <div
        class="flex min-w-0 flex-1 flex-nowrap items-center gap-1.5 overflow-x-auto"
        data-testid="scroller"
      >
        <VendorTabBar :tabs="items" :active="null" group-label="厂商" />
      </div>
      <button type="button" data-testid="refresh">自动刷新</button>
    </div>
  `,
})

describe('VendorTabBar —— 在 Pro 页那个 flex 容器里要铺满整行', () => {
  it('组件只有**一个**根元素，而且它是外层可滚容器里唯一的孩子', () => {
    const wrapper = mount(ProToolbarRepro, { props: { items: tabs(true) } })
    const scroller = wrapper.get('[data-testid="scroller"]')
    // 旧写法（主行 + 「其他」行两个并列 div 当根）会在这里被抓住：那样外层会有两个孩子
    expect(scroller.element.children).toHaveLength(1)
    const roots = wrapper.findAll('[role="tablist"]')
    expect(roots).toHaveLength(1)
    expect(scroller.element.firstElementChild).toBe(roots[0].element)
  })

  it('根自己撑满外层（w-full），窄屏那套 min-w-[42rem] + 横向滚没被弄丢', () => {
    const wrapper = mount(ProToolbarRepro, { props: { items: tabs(true) } })
    const root = wrapper.get('[role="tablist"]')
    // w-full 管「桌面端铺满」：flex 子项没有 width 时，浏览器按内容宽定尺寸 → 缩在左边
    expect(root.classes()).toContain('w-full')
    expect(root.classes()).toContain('flex')
    expect(root.classes()).toContain('flex-col')
    // min-w-[42rem] 管「窄屏别把字压扁」：整排比容器宽时由外层 overflow-x-auto 左右划
    expect(root.classes()).toContain('min-w-[42rem]')
    expect(root.classes()).toContain('sm:min-w-0')
  })

  it('主行与「其他」行是同一个纵向容器里的兄弟，「其他」永远在下面一行', () => {
    const wrapper = mount(ProToolbarRepro, { props: { items: tabs(true) } })
    const root = wrapper.get('[role="tablist"]')
    const primary = wrapper.get('[data-testid="pro-vendor-grid"]')
    const other = wrapper.get('[data-testid="pro-vendor-grid-other"]')
    // 两行的父节点必须是同一个（= 组件根）。并列当根的话它们会被 flex 摆成左右并排
    expect(primary.element.parentElement).toBe(root.element)
    expect(other.element.parentElement).toBe(root.element)
    // DOM 顺序 = 视觉上的上下顺序
    expect(primary.element.nextElementSibling).toBe(other.element)
    // 两行都是 7 列网格 + w-full：列宽天然相等，按钮再 w-full 撑满自己那一列
    // 2026-12-10：多了「生图」这一档，列数改成按实际按钮数等分（data-cols），不再写死 7 列。
    expect(primary.attributes('data-cols')).toBe('7')
    expect(primary.classes()).toContain('w-full')
    expect(other.classes()).toContain('w-full')
    // 「其他」自己只占 1 格，不去挤坏那 7 等分
    expect(other.findAll('[data-vendor]')).toHaveLength(1)
    expect(other.get('[data-vendor]').attributes('data-vendor')).toBe(PLAZA_VENDOR_OTHER)
  })

  it('没有「其他」的时候只有一行，7 个按钮一个不多一个不少', () => {
    const wrapper = mount(ProToolbarRepro, { props: { items: tabs(false) } })
    expect(wrapper.find('[data-testid="pro-vendor-grid-other"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="pro-vendor-grid"]').findAll('[data-vendor]')).toHaveLength(7)
  })
})
