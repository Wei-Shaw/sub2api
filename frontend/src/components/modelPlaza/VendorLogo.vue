<template>
  <!--
    厂商按钮左边那个图标（2026-12-10 主人：「顶部的 codex、Claude 等字体他们的左侧圆点
    变为对应的 logo」；当天下午又指出「这几个图标一些肉眼看起来是不对的，比如说
    Claude、GLM、qwen」—— 于是把 Claude / DeepSeek / GLM / Grok / Qwen 换成了各家**官方图标**）。

    四种情况，一个组件全包：
      1. 有官方彩色图标的（Claude / DeepSeek / GLM / Grok / Qwen）→ <img> 直接用官方图形，
         颜色是品牌原色，不跟着按钮变色（主人要的是「看得出是哪家」，不是一枚装饰点）；
      2. 纯几何单色标志（codex=OpenAI 结、image=四角星）→ 画 svg path，吃 currentColor，
         未选中是品牌色、暗色主题下用提亮版；
      3. 只有首字母的（目前只剩「其他」一档）→ 一枚方框首字母；
      4. 什么都没有 → 一枚小圆点（理论上不会走到）。

    为什么官方图标走 <img> 而不是继续硬编 path：那五家的标志都是多段曲面，
    手抄成单色 path 时不是丢细节就是认不出（之前的 Qwen 就变成了另一套点阵）。
    base64 内联在 vendorLogos.ts 里，**没有额外网络请求**。
  -->
  <img
    v-if="image"
    class="vendor-logo-img"
    :class="[sizeClass, invertInDark ? 'vendor-logo-invert-dark' : '']"
    :src="image"
    alt=""
    aria-hidden="true"
    draggable="false"
    data-testid="vendor-logo-img"
    :data-vendor-logo="vendor"
  />

  <svg
    v-else-if="path"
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
import {
  VENDOR_LETTER_MARKS,
  VENDOR_LOGO_IMAGES,
  VENDOR_LOGO_INVERT_IN_DARK,
  VENDOR_LOGO_PATHS,
} from './vendorLogos'

const props = withDefaults(
  defineProps<{
    /** 厂商 key（codex / Claude / … / other / image） */
    vendor: PlazaTabKey
    /** 尺寸档：tab 里用小号，其它地方可以传 md */
    size?: 'sm' | 'md'
  }>(),
  { size: 'sm' }
)

const image = computed(() => VENDOR_LOGO_IMAGES[props.vendor] ?? '')
const path = computed(() => VENDOR_LOGO_PATHS[props.vendor] ?? '')
const letter = computed(() => VENDOR_LETTER_MARKS[props.vendor] ?? '')
/**
 * 暗色主题下要不要反相：Claude 与 xAI 的标志本身是黑的，
 * 直接摆在深色底上等于看不见（和当初 xAI 品牌色 #111827 掉进深底的坑是同一类问题）。
 */
const invertInDark = computed(() => VENDOR_LOGO_INVERT_IN_DARK.includes(props.vendor))
const sizeClass = computed(() => (props.size === 'md' ? 'h-4 w-4' : 'h-3.5 w-3.5'))
</script>

<style scoped>
/*
  图标尺寸靠 Tailwind 类给（h-3.5 / h-4），这里只负责「不会被 flex 压扁」。
  单色 path 的颜色**不在这里写死**：未选中是按钮的 --vb 品牌色、选中是按钮自己的文字色，
  都由 VendorTabBar 那边下发的 CSS 变量决定，组件保持中性。
*/
.vendor-logo {
  flex: none;
  display: block;
}

/* 官方彩色图标：方形等比、不拉伸；圆角跟着图形自己的 α 走，不额外加底色。 */
.vendor-logo-img {
  flex: none;
  display: block;
  object-fit: contain;
  border-radius: 2px;
}

/* 暗色主题：黑色标志反相成白色（只对 VENDOR_LOGO_INVERT_IN_DARK 里那两家生效）。 */
.dark .vendor-logo-invert-dark {
  filter: invert(1);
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
