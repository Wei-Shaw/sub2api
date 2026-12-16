<template>
  <!--
    Pro 页顶部的「厂商按钮」一排。

    为什么抽成组件：这一排的两件事（7 个等宽铺满、每家配品牌色）是主人这一轮点名要的，
    抽出来之后 —— ① Pro 页只管「谁被选中」，不掺排布与配色；
    ② dev 预览页能单独把它摆出来截图给主人看，不必先造出 Pro 页要的登录态与数据。
  -->
  <!--
    ⚠️ 这一排曾经**只占左边一段、右边一大片空白**（主人 2026-11-24 16:2x 的截图）。
    根因不在按钮，而在这一层的宽度：它被放进 Pro 页工具栏的
    `<div class="flex min-w-0 flex-1 ... overflow-x-auto">` 里，作为 flex 子项时
    没有 `width`/`flex-grow`，浏览器就按「内容有多宽就多宽」来定它的宽度 ——
    而按钮是 `w-full min-w-0 truncate`，max-content 只有 7 个词那么宽，
    于是整排缩在左边，容器剩下的空间全空着。

    修法就是补一个 `w-full`（= 跟外层那个可滚容器同宽）；同时**保留** `min-w-[42rem]`：
    窄屏（<640px）时它比容器宽，外层 `overflow-x-auto` 就能左右划，
    「DeepSeek」这种长名字不会被压到看不清。两个都要，少一个就退化回老毛病。

    为什么根节点只有一个（不是并列两个 `v-for` 的 div）：两行必须处在**同一个纵向容器**里，
    「其他」才会永远排在下面一行；并列摆开的话它们会并排挤在 flex 行里，「其他」跑到右边去。
  -->
  <nav
    class="flex w-full min-w-[42rem] flex-col gap-1.5 sm:min-w-0"
    role="tablist"
    :aria-label="groupLabel"
  >
    <!--
      一行 = 一个 7 列网格。
      · 为什么用 grid 而不是 flex：「等宽」在网格里是**列宽天然相等**，不用给每个按钮算 flex-basis；
        每个按钮再 `w-full` 撑满自己那一列，7 个就一定铺满整行 —— 不会挤在左边留一大片空白。
      · 为什么窄屏不换行、而是保持 42rem 宽让外层横向滚：这一排是「选厂商」的主开关，
        拆成两行会把下面的模型卡片顶下去；压在一行里「DeepSeek」这种长名字会窄到看不清。
        所以给整排一个最小宽度，屏幕不够就左右划（外层工具栏本来就是 overflow-x-auto）。
      · 「其他」**另起一行**（见 rows 计算），不占这 7 格里的任何一格，免得把等宽挤坏。
    -->
    <div
      v-for="row in rows"
      :key="row.id"
      class="grid w-full gap-1.5"
      :style="{ gridTemplateColumns: `repeat(${row.tabs.length}, minmax(0, 1fr))` }"
      :data-testid="row.testId"
      :data-cols="row.tabs.length"
    >
      <button
        v-for="tab in row.tabs"
        :key="tab.key"
        type="button"
        role="tab"
        class="vendor-tab tab inline-flex w-full min-w-0 items-center justify-center gap-1.5 border border-gray-200 bg-white !px-1.5 !py-1.5 text-xs dark:border-dark-700 dark:bg-dark-800"
        :class="isActive(tab.key) ? 'tab-active vendor-tab-active' : ''"
        :style="vendorBrandVars(tab.key)"
        :aria-selected="isActive(tab.key)"
        :data-vendor="tab.key"
        @click="emit('select', tab.key)"
      >
        <!--
          左边的图标（2026-12-10 主人：「他们的左侧圆点变为对应的 logo」）。
          颜色由按钮下发的 --vb / --vb-dark 决定（未选中是品牌色、选中跟文字色），
          组件自己不判主题；没有官方矢量 logo 的厂商（目前只有 GLM）退化成首字母方块。
        -->
        <VendorLogo :vendor="tab.key" />
        <span class="min-w-0 truncate">{{ tab.label }}</span>
      </button>
    </div>
  </nav>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { PLAZA_VENDOR_OTHER, type PlazaTabKey, type PlazaVendorTabItem } from './vendorTabs'
import { vendorBrandVars } from './vendorBrands'
import VendorLogo from './VendorLogo.vue'

const props = defineProps<{
  /** 按显示顺序排好的按钮（只会有真的有模型的厂商，「其他」排在最后） */
  tabs: readonly PlazaVendorTabItem[]
  /** 当前选中的厂商 */
  active: PlazaTabKey | null
  /** tablist 的无障碍名字（由视图过 i18n 传进来） */
  groupLabel: string
}>()

const emit = defineEmits<{ select: [vendor: PlazaTabKey] }>()

function isActive(vendor: PlazaTabKey): boolean {
  return props.active === vendor
}

/**
 * 一行铺满：7 个厂商 + 「生图」（有数据才出现）；「其他」另起一行。
 *
 * 列数**不再写死 7**：2026-12-10 加了「生图」这一档，8 个按钮挤在 7 列里会被压扁。
 * 现在按这一行实际有几个按钮来等分（`repeat(N, minmax(0,1fr))`），
 * 有生图就 8 列、没有就还是 7 列 —— 每个按钮永远等宽、永远铺满整行。
 */
const rows = computed(() => {
  const primary = props.tabs.filter((tab) => tab.key !== PLAZA_VENDOR_OTHER)
  const other = props.tabs.filter((tab) => tab.key === PLAZA_VENDOR_OTHER)
  return [
    { id: 'primary', testId: 'pro-vendor-grid', tabs: primary },
    ...(other.length ? [{ id: 'other', testId: 'pro-vendor-grid-other', tabs: other }] : []),
  ]
})
</script>

<style scoped>
/*
  品牌色在这里落地。

  为什么颜色不全部 inline 写死：选中态要「品牌色淡底 + 品牌色描边 + 品牌色加粗字」，
  而亮色/暗色要用**不同的那套 hex**。如果算在 JS 里，组件就得再监听一次主题切换；
  所以 hex 由 inline style 以 CSS 变量下发（--vb / --vb-dark / 两套淡底），
  这里只负责「亮色主题用 --vb，暗色主题用 --vb-dark」这一条切换规则 ——
  主题判定沿用全站的 Tailwind `darkMode: 'class'`（`.dark` 挂在 documentElement 上，见 main.ts），
  不另造一个主题状态源。

  选择器写成 `.vendor-tab.vendor-tab-active`（两个类）是为了压过 `.tab` 自带的 hover 文字色：
  权重相同时谁在后面谁生效，这里靠权重说话，不赌样式注入顺序。

  ⚠️ 暗色那条**不要**写成 `:global(.dark) .vendor-tab...`：
  Vue 的 scoped 编译器会把「`:global(...)` 后面还跟着东西」的整条选择器压成只剩 `.dark { ... }`
  （实测编译产物就是 `.dark{...}`，后半截被吃掉），结果是暗色规则永远不生效 ——
  表现出来就是深色底下 codex 那格仍然是浅绿底、Grok 的圆点还是黑的。
  这里直接写 `.dark .vendor-tab.vendor-tab-active`：scoped 属性只会加在**最后**一个复合选择器上
  （编译成 `.dark .vendor-tab.vendor-tab-active[data-v-x]`），祖先那个 `.dark` 不需要 Scope 也能匹配到，
  正好是我们要的（`html.dark` 或预览页里嵌套的 `.dark` 都能命中）。
*/
.vendor-tab.vendor-tab-active {
  background-color: var(--vb-tint);
  border-color: var(--vb);
  color: var(--vb);
  font-weight: 600;
}

.dark .vendor-tab.vendor-tab-active {
  background-color: var(--vb-tint-dark);
  border-color: var(--vb-dark);
  color: var(--vb-dark);
}

/*
  图标颜色：未选中用品牌色、选中跟按钮文字色（选中态整块已经染上品牌色）。
  颜色不进 VendorLogo 组件，统一在这里下发，组件对主题一无所知。
  ⚠️ #111827（xAI 黑）落在深底上等于看不见，所以暗色那档必须换成 --vb-dark。
*/
.vendor-tab .vendor-logo,
.vendor-tab .vendor-letter {
  color: var(--vb);
}

.dark .vendor-tab .vendor-logo,
.dark .vendor-tab .vendor-letter {
  color: var(--vb-dark);
}

/* 选中时图标跟着文字色走（两块都是品牌色，图标不再单独提亮）。 */
.vendor-tab.vendor-tab-active .vendor-logo,
.vendor-tab.vendor-tab-active .vendor-letter {
  color: var(--vb);
}

.dark .vendor-tab.vendor-tab-active .vendor-logo,
.dark .vendor-tab.vendor-tab-active .vendor-letter {
  color: var(--vb-dark);
}
</style>
