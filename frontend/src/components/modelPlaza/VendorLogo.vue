<template>
  <!--
    厂商按钮左边那个图标（2026-12-10 主人：「顶部的 codex、Claude 等字体他们的左侧圆点
    变为对应的 logo」）。

    三种情况，一个组件全包：
      1. 有官方矢量 logo 的厂商 → 画 svg path，颜色继承外层文字色（currentColor），
         选中/未选中的品牌色切换完全交给 CSS，组件自己不判断主题；
      2. 没有官方 logo 的（目前只有智谱/GLM）→ 退化成一枚品红色小方块 + 首字母；
      3. 认不出前缀的兜底档 → 一枚中性灰小圆点（和以前一样）。

    为什么不用 <img src="xxx.svg">：图标要跟着品牌色变色，图片做不到；
    而且多一次网络请求，按钮一多就变成一排 404 占位。
  -->
  <svg
    v-if="path"
    class="vendor-logo"
    :class="sizeClass"
    viewBox="0 0 24 24"
    fill="currentColor"
    aria-hidden="true"
    role="presentation"
    data-testid="vendor-logo"
    :data-vendor-logo="vendor"
  >
    <path :d="path" />
  </svg>

  <span
    v-else-if="letter"
    class="vendor-letter"
    :class="sizeClass"
    aria-hidden="true"
    data-testid="vendor-logo-letter"
    :data-vendor-logo="vendor"
    >{{ letter }}</span
  >

  <span v-else class="vendor-dot" aria-hidden="true" data-testid="vendor-logo-dot"></span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { PlazaTabKey } from './vendorTabs'
import { VENDOR_LETTER_MARKS, VENDOR_LOGO_PATHS } from './vendorLogos'

const props = withDefaults(
  defineProps<{
    /** 厂商 key（codex / Claude / … / other） */
    vendor: PlazaTabKey
    /** 尺寸档：tab 里用小号，其它地方可以传 md */
    size?: 'sm' | 'md'
  }>(),
  { size: 'sm' }
)

const path = computed(() => VENDOR_LOGO_PATHS[props.vendor] ?? '')
const letter = computed(() => VENDOR_LETTER_MARKS[props.vendor] ?? '')
const sizeClass = computed(() => (props.size === 'md' ? 'h-4 w-4' : 'h-3.5 w-3.5'))
</script>

<style scoped>
/*
  图标尺寸靠 Tailwind 类给（h-3.5 / h-4），这里只负责「不会被 flex 压扁」。
  颜色**不在这里写死**：未选中是按钮的 --vb 品牌色、选中是按钮自己的文字色，
  都由 VendorTabBar 那边下发的 CSS 变量决定，组件保持中性。
*/
.vendor-logo {
  flex: none;
  display: block;
}

/* 没有官方 logo 时的首字母方块：只用品牌色描边 + 极淡底，不抢主文字。 */
.vendor-letter {
  flex: none;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 0.25rem;
  border: 1px solid currentColor;
  font-size: 9px;
  line-height: 1;
  font-weight: 700;
}

/* 兜底圆点沿用老样式（品牌色实心点）。 */
.vendor-dot {
  width: 0.5rem;
  height: 0.5rem;
  flex: none;
  border-radius: 9999px;
  background-color: currentColor;
}
</style>
