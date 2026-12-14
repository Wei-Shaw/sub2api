<template>
  <!--
    模型健康条。
    一行 4px 细条 + 右侧小字成功率，故意做得比告警横幅「淡」一点：
    这一屏会同时出现几十条，太刺眼就变成一片红黄噪音，看不出哪条真有问题。
  -->
  <div
    class="model-health-bar inline-flex items-center gap-2 align-middle"
    :class="compact ? '' : 'min-w-[96px]'"
    :title="tooltip"
    :data-healthy="healthy"
    role="img"
    :aria-label="tooltip"
  >
    <!--
      宽度小于 40px 时只留一个圆点：
      渠道卡片右上角的空间很窄，塞一条带文字的进度条会挤成两三个像素，反而看不清。
    -->
    <span
      v-if="showDotOnly"
      class="model-health-dot h-2 w-2 shrink-0 rounded-full"
      :class="dotClass"
      data-testid="health-dot"
    />
    <template v-else>
      <span
        class="model-health-track relative block h-1 flex-1 overflow-hidden rounded-full"
        :class="trackClass"
        data-testid="health-track"
      >
        <!--
          正常/告警/异常都用实心填充条；填充比例就是成功率，
          这样「97%」和「62%」不用读数字也能看出长短差别。
        -->
        <span
          v-if="healthy !== 'unknown'"
          class="model-health-fill block h-full rounded-full transition-[width] duration-300"
          :class="fillClass"
          :style="{ width: fillWidth }"
          data-testid="health-fill"
        />
      </span>
      <span class="model-health-text shrink-0 text-[11px] font-medium tabular-nums" :class="textClass">
        {{ rateText }}
      </span>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatSuccessRate, type ModelHealthLevel } from './health'

interface Props {
  /** 四档健康度；因为未知时是灰虚线，所以别用空串，统一写 'unknown' */
  healthy: ModelHealthLevel
  /** 窗口内成功率 0-100；null / 不传 = 没有样本 */
  successRate?: number | null
  /**
   * 窄宽场景（渠道卡片右上角那种几十像素的地方）。
   * 之所以用 prop 而不是 ResizeObserver 量宽度：这一屏一屏会渲染上百条，
   * 每条挂一个观察器太重，调用方本来就知道自己地方有多窄。
   */
  compact?: boolean
  /** 用于 title 里说清「这是哪段时间的数据」，比如「近 24 小时」 */
  windowLabel?: string
}

const props = withDefaults(defineProps<Props>(), {
  successRate: null,
  compact: false,
  windowLabel: '',
})

const { t } = useI18n()

// 颜色直接写死成十六进制（而不是 tailwind 类名）：
// 这个组件以后要移植到模型广场那边，那边可能有自己的主题配置，
// 用内联样式能保证四档颜色在两处看起来一模一样。
const LEVEL_COLOR: Record<ModelHealthLevel, string> = {
  healthy: '#22c55e',
  warning: '#f59e0b',
  critical: '#ef4444',
  // unknown 的灰色只是「虚线边框和圆点」用，填充条本身不画
  unknown: '#cbd5e1',
}

const fillClass = computed(() => ({
  'bg-[#22c55e]': props.healthy === 'healthy',
  'bg-[#f59e0b]': props.healthy === 'warning',
  'bg-[#ef4444]': props.healthy === 'critical',
}))

const trackClass = computed(() => {
  if (props.healthy === 'unknown') {
    // 未知态用灰色虚线边框表示「还没采到数据」，跟「真的坏了」区分开
    return 'border border-dashed border-slate-300 dark:border-dark-600'
  }
  // 已知状态给一个很淡的同色底，未填充部分才不会显得断了一截
  return props.healthy === 'healthy'
    ? 'bg-green-100 dark:bg-green-900/30'
    : props.healthy === 'warning'
      ? 'bg-amber-100 dark:bg-amber-900/30'
      : 'bg-red-100 dark:bg-red-900/30'
})

const dotClass = computed(() => ({
  'bg-[#22c55e]': props.healthy === 'healthy',
  'bg-[#f59e0b]': props.healthy === 'warning',
  'bg-[#ef4444]': props.healthy === 'critical',
  'border border-dashed border-slate-400 dark:border-dark-500': props.healthy === 'unknown',
}))

const textClass = computed(() => {
  switch (props.healthy) {
    case 'healthy': return 'text-green-600 dark:text-green-400'
    case 'warning': return 'text-amber-600 dark:text-amber-400'
    case 'critical': return 'text-red-600 dark:text-red-400'
    default: return 'text-gray-400 dark:text-dark-400'
  }
})

/**
 * 小于 40px 宽时只显示圆点 —— 用 useSlots / 宽度都拿不到真实宽度，
 * 所以约定：compact 模式下外面套的容器一定小于 40px，直接走圆点分支。
 */
const showDotOnly = computed(() => props.compact)

const fillWidth = computed(() => {
  const rate = props.successRate
  if (rate === null || rate === undefined || !Number.isFinite(rate)) return '0%'
  // 夹在 0~100，防止后端给了 130 这种脏数据把条撑破
  const clamped = Math.min(100, Math.max(0, rate))
  return `${clamped}%`
})

const rateText = computed(() => {
  const text = formatSuccessRate(props.successRate)
  return text || '—'
})

const levelLabel = computed(() => {
  switch (props.healthy) {
    case 'healthy': return t('admin.channels.byPlatform.health.healthy')
    case 'warning': return t('admin.channels.byPlatform.health.warning')
    case 'critical': return t('admin.channels.byPlatform.health.critical')
    default: return t('admin.channels.byPlatform.health.unknown')
  }
})

/**
 * 鼠标悬停时的说明文字：把「档位 + 成功率 + 统计窗口」一起说清楚。
 * 之所以拼成一句自然语言而不是分三行：浏览器的 title 气泡不支持换行排版，
 * 一长串关键词反而看不懂。
 */
const tooltip = computed(() => {
  const rate = formatSuccessRate(props.successRate)
  const parts = [levelLabel.value]
  if (rate) parts.push(rate)
  if (props.windowLabel) parts.push(props.windowLabel)
  return parts.join(' · ')
})

// 下面两个导出是为了让外部（或单测）能拿到颜色，不用去猜十六进制
defineExpose({
  levelColor: (level: ModelHealthLevel) => LEVEL_COLOR[level],
})
</script>
