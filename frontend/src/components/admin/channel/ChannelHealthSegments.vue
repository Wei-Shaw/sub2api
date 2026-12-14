<template>
  <!--
    渠道卡片右上角那个小缩略条：绿/黄/红/灰按模型数量分段。
    它回答的是「这个渠道里几个模型正常、几个有问题」，
    所以宽度按段数分，而不是像 ModelHealthBar 那样按百分比画 —— 那是单个模型的健康度。
  -->
  <div
    class="channel-health-segments flex h-1.5 w-full overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700"
    role="img"
    :aria-label="summary"
    :title="summary"
    data-testid="health-segments"
  >
    <span
      v-for="segment in visibleSegments"
      :key="segment.level"
      class="h-full"
      :class="segment.class"
      :style="{ width: segment.width }"
      :data-level="segment.level"
    />
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ModelHealthLevel } from './health'

interface Props {
  /** 每个档位有几个模型 */
  segments: Record<ModelHealthLevel, number>
  /** 模型总数；用来算每段宽度，必须跟 segments 加起来一致 */
  total: number
}

const props = defineProps<Props>()
const { t } = useI18n()

/** 顺序固定：好 → 一般 → 坏 → 未知。颜色跟 ModelHealthBar 用同一套十六进制 */
const ORDER: { level: ModelHealthLevel; class: string }[] = [
  { level: 'healthy', class: 'bg-[#22c55e]' },
  { level: 'warning', class: 'bg-[#f59e0b]' },
  { level: 'critical', class: 'bg-[#ef4444]' },
  { level: 'unknown', class: 'bg-slate-300 dark:bg-dark-500' },
]

const visibleSegments = computed(() => {
  if (props.total <= 0) return []
  return ORDER
    .filter((item) => (props.segments[item.level] ?? 0) > 0)
    .map((item) => ({
      ...item,
      // 用百分比而不是 flex-grow：段与段之间不需要间距，百分比能保证整条正好填满
      width: ((props.segments[item.level] ?? 0) / props.total) * 100 + '%',
    }))
})

/**
 * 悬停说明：「正常 3 · 告警 1 · 异常 0」。为 0 的档位也写出来，
 * 因为「0 个异常」本身就是有用信息，省掉反而要人去猜。
 */
const summary = computed(() =>
  [
    t('admin.channels.byPlatform.health.healthy') + ' ' + (props.segments.healthy ?? 0),
    t('admin.channels.byPlatform.health.warning') + ' ' + (props.segments.warning ?? 0),
    t('admin.channels.byPlatform.health.critical') + ' ' + (props.segments.critical ?? 0),
    t('admin.channels.byPlatform.health.unknown') + ' ' + (props.segments.unknown ?? 0),
  ].join(' · '),
)
</script>
