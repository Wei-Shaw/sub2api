<template>
  <section
    class="overflow-hidden rounded-2xl border bg-white shadow-card dark:bg-dark-800/50"
    :class="[platformBorderStrongClass(group.platform)]"
  >
    <!-- 分组头部:名称/平台/倍率徽章/专属/订阅徽章 + 描述 -->
    <header class="border-b border-gray-100 px-5 py-4 dark:border-dark-700/60">
      <div class="flex flex-wrap items-center gap-2">
        <GroupBadge
          :name="group.name"
          :platform="group.platform as GroupPlatform"
          :subscription-type="(group.subscription_type || 'standard') as SubscriptionType"
          :rate-multiplier="group.rate_multiplier"
          :user-rate-multiplier="group.user_rate_multiplier ?? null"
          :peak-rate-enabled="group.peak_rate_enabled"
          :peak-start="group.peak_start"
          :peak-end="group.peak_end"
          :peak-rate-multiplier="group.peak_rate_multiplier"
          always-show-rate
        />
        <span
          v-if="group.is_exclusive"
          class="inline-flex items-center gap-1 rounded-md bg-purple-50 px-2 py-0.5 text-xs font-medium text-purple-600 dark:bg-purple-900/20 dark:text-purple-400"
        >
          <Icon name="shield" size="xs" class="h-3 w-3" />
          {{ t('modelPlaza.badges.exclusive') }}
        </span>
        <span
          v-if="group.subscription_type === 'subscription'"
          class="inline-flex items-center rounded-md bg-violet-50 px-2 py-0.5 text-xs font-medium text-violet-600 dark:bg-violet-900/20 dark:text-violet-400"
        >
          {{ t('modelPlaza.badges.subscription') }}
        </span>
      </div>
      <p v-if="group.description" class="mt-2 text-sm text-gray-500 dark:text-dark-400">
        {{ group.description }}
      </p>
      <p
        v-if="peakNote"
        class="mt-1.5 inline-flex items-center gap-1 text-xs text-amber-600 dark:text-amber-400"
      >
        <Icon name="clock" size="xs" class="h-3 w-3" />
        {{ peakNote }}
      </p>
      <p
        v-if="longContextNote"
        class="mt-1.5 flex items-center gap-1 text-xs text-gray-500 dark:text-dark-400"
      >
        <Icon name="infoCircle" size="xs" class="h-3 w-3" />
        {{ longContextNote }}
      </p>
    </header>

    <!--
      模型卡片流：一个模型一张卡（列表页的定位是「比价」，卡片比一行表格更好扫）。
      分组标题照旧留在上面的 header 里：分组名 / 倍率 / 描述一个都没少。
      列数跟预览页对齐：手机 1 列 → 中屏 2 列 → 宽屏 4 列。
    -->
    <div v-if="cards.length > 0" class="grid grid-cols-1 gap-3 p-4 sm:grid-cols-2 xl:grid-cols-4">
      <ModelPriceCard
        v-for="card in cards"
        :key="card.key"
        :model="card.model"
        :platform="card.platform"
        :group-name="card.groupName"
        :ratio="card.ratio"
        :ours="card.ours"
        :official="card.official"
        :tier-count="card.tierCount"
        :tier-tooltip="card.tierTooltip"
        :show-health="card.healthAttrs.showHealth"
        :health="card.healthAttrs.health"
        :success-rate="card.healthAttrs.successRate"
        :probes="card.healthAttrs.probes"
        :health-window-label="card.healthAttrs.healthWindowLabel"
        :health-tooltip="card.healthAttrs.healthTooltip"
      />
    </div>
    <p v-else class="px-5 py-4 text-center text-sm text-gray-400 dark:text-dark-500">
      {{ t('modelPlaza.detail.noModels') }}
    </p>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import GroupBadge from '@/components/common/GroupBadge.vue'
import ModelPriceCard from './ModelPriceCard.vue'
import type { ModelPlazaGroup, PlazaModel } from '@/api/modelPlaza'
import type { GroupPlatform, SubscriptionType } from '@/types'
import type { PriceTier } from './types'
import { platformBorderStrongClass, platformLabel } from '@/utils/platformColors'
import { hasPeakRate, formatPeakRateWindow, serverTimezoneLabel } from '@/utils/peak-rate'
import { cardHealthAttrs, isChannelHealthEnabled, type CardHealthAttrs } from './channelHealth'
import { isTokenBilling, sortPlazaModels, tierSummary, toOfficialPriceTier, toPriceTier } from './priceTier'
import { useAppStore } from '@/stores/app'

/**
 * 一个分组 = 一段标题 + 该分组下每个模型一张价格卡。
 *
 * 为什么从「一张价格表」改成「卡片流」（2026-11-24 主人定）：
 * 价格表一行塞 8 列数字，扫价要左右找；卡片把「本站 vs 官方」两个框上下摆在一起，
 * 一眼就能比。PlazaModelPricingTable 没删，别的页面（如专业版明细）还在用它。
 */
const props = defineProps<{
  group: ModelPlazaGroup
}>()

const { t } = useI18n()
const appStore = useAppStore()

/**
 * 渠道健康总开关（公开设置 model_plaza_channel_health_enabled，线上默认 false）。
 * 关着时后端连 channel_health 都不返回，卡片整行不画 —— 见 channelHealth.ts。
 */
const healthEnabled = computed(() => isChannelHealthEnabled(appStore.cachedPublicSettings))

/**
 * 本条模型的生效倍率：模型级 > 用户专属 > 分组统一。
 * 和 PlazaModelPricingTable 的 modelRate 同款，保证两个页面算出来的实付价一模一样。
 */
function modelRate(m: PlazaModel): number {
  const value = m.rate_multiplier
  if (typeof value === 'number' && Number.isFinite(value)) return value
  return props.group.user_rate_multiplier ?? props.group.rate_multiplier
}

/** 一张卡要的全部入参：价格、档位说明、健康条。一次算好，模板里不再重复算。 */
interface PlazaCard {
  key: string
  model: string
  platform: string
  groupName: string
  ratio: number
  ours: PriceTier
  official: PriceTier
  tierCount: number
  tierTooltip: string
  healthAttrs: CardHealthAttrs
}

const cards = computed<PlazaCard[]>(() =>
  sortPlazaModels(props.group.models).map((m) => {
    const rate = modelRate(m)
    // 只有 token 计费才有「按上下文长度分档」这回事；按次/按图模型的 intervals 是分辨率档，
    // 挂上「共 N 档 · 按上下文长度」会说错话。
    const summary = isTokenBilling(m) ? tierSummary(m.pricing, rate) : null
    return {
      key: `${m.platform}:${m.name}`,
      model: m.name,
      platform: platformLabel(m.platform),
      groupName: props.group.name,
      ratio: rate,
      ours: toPriceTier(m.pricing, rate),
      official: toOfficialPriceTier(m.official_pricing),
      tierCount: summary?.count ?? 0,
      tierTooltip: summary?.hint ?? '',
      healthAttrs: cardHealthAttrs(m.channel_health, healthEnabled.value)
    }
  })
)

/** 高峰窗口描述(含倍率与服务器时区标注);分组未启用高峰为空串。 */
const peakWindow = computed(() => {
  if (!hasPeakRate(props.group)) return ''
  return formatPeakRateWindow(
    props.group,
    serverTimezoneLabel(appStore.cachedPublicSettings?.server_utc_offset)
  )
})

const peakNote = computed(() => {
  if (!peakWindow.value) return ''
  return t('modelPlaza.detail.peakNote', {
    window: peakWindow.value,
    multiplier: props.group.peak_rate_multiplier
  })
})

/**
 * 分组关闭了长上下文阶梯、但组内有模型官方带阶梯时提示:实付列只展示基础档,
 * 官方阶梯仅供参考。字段缺失(旧后端)不提示。
 */
const longContextNote = computed(() => {
  if (props.group.long_context_pricing_enabled !== false) return ''
  const hasOfficialLadder = props.group.models.some(
    (m) => (m.official_pricing?.intervals?.length ?? 0) > 1
  )
  return hasOfficialLadder ? t('modelPlaza.detail.longContextDisabledNote') : ''
})
</script>
