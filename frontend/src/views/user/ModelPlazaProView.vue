<template>
  <AppLayout>
    <div class="space-y-2 pb-12">
      <!--
        顶部工具栏：厂商按钮 + 自动刷新。

        ⚠️ 这里**刻意既不带标题、也不套卡片**：
        1. 页面级标题与描述由路由的 `titleKey` / `descriptionKey` 交给布局渲染（见 router/index.ts），
           所以内容区再写一遍标题就是重复的「模型广场 Pro」。
        2. 筛选区做成一条裸排（与「渠道状态」等页面的工具栏一致），把页面顶部高度压到最低。

        ⚠️ 这里**刻意不做 `sticky`**：主人明确要求「鼠标往下滚动的时候，这块要跟着往上走，
        不要一直悬浮着挡着」。历史坑：官方顶栏是 `AppHeader` 的 `sticky top-0 z-30`，高度固定 64px，
        本工具栏曾经写 `sticky top-0 z-20`，结果被它压掉最上面 64px —— 标题行整块消失、
        滚动后看起来就是「上面空了一大片」。现在按主人要求直接取消悬浮，这个冲突源也就不存在了；
        想改回悬浮之前先读这段。

        ⚠️ `overflow-x-auto` 会把 `overflow-y` **连带强制成 auto**（CSS 规则：只要有一个轴不是
        visible，另一个轴的 visible 就会被算成 auto），于是任何绝对定位的浮层都会被这个容器的高度
        裁掉。自动刷新的下拉菜单（30 / 60 / 120 三档）就踩过这个坑：当时它只剩第一行「启用自动刷新」，
        三档全被切没了。**所以它必须放在这个滚动容器外面。**
      -->
      <div
        class="monitor-toolbar flex flex-nowrap items-center gap-1.5 sm:gap-2"
        data-testid="pro-toolbar"
      >
        <!-- 可横向滚动的厂商按钮区（厂商多起来时窄屏能左右划） -->
        <div class="flex min-w-0 flex-1 flex-nowrap items-center gap-1.5 overflow-x-auto sm:gap-2">
          <!--
            厂商按钮（2026-11-24 主人定）：
              · 只有**真的有模型**的厂商才出现 —— 不许出现「点了什么都没有」的空按钮；
              · 顺序固定 codex → Claude → DeepSeek → GLM → Gemini → Grok → Qwen，
                认不出前缀的模型落在最后的「其他」（另起一行，不占那 7 格）；
              · 默认选中第一个有数据的（见 activeVendor），重新进页面也会回到它；
              · **7 个按钮等宽铺满整行**、每家配自己的品牌色 —— 排布与配色都在
                `components/modelPlaza/VendorTabBar.vue` 里（抽成组件是为了 dev 预览页能单独看到它）。
                这里只负责「谁被选中」，选中态与品牌色的主题切换细节见那个组件。
          -->
          <VendorTabBar
            v-if="vendorTabs.length"
            :tabs="vendorTabs"
            :active="activeVendor"
            :group-label="t('modelPlazaPro.vendors.aria')"
            @select="selectedVendor = $event"
          />
        </div>

        <!--
          自动刷新开关：官方 `AutoRefreshButton` 原样复用（点开有 30 / 60 / 120 秒三档 +
          实时倒计时，开关与档位记在 localStorage 里，页面切到后台自动暂停）。
          手动刷新按钮已按主人要求删除：有了自动刷新它纯属重复，还占地方。
        -->
        <AutoRefreshButton
          :enabled="autoRefresh.enabled.value"
          :interval-seconds="autoRefresh.intervalSeconds.value"
          :countdown="autoRefresh.countdown.value"
          :intervals="autoRefresh.intervals"
          @update:enabled="autoRefresh.setEnabled"
          @update:interval="autoRefresh.setInterval"
        />
      </div>

      <!-- 首屏骨架 -->
      <div v-if="loading && !data" class="space-y-4" aria-hidden="true">
        <div
          v-for="i in 3"
          :key="i"
          class="h-32 animate-pulse rounded-2xl bg-gray-50 dark:bg-dark-900/30"
        ></div>
      </div>

      <!-- 模型广场 Pro 自身未启用（直接访问 URL 时） -->
      <div
        v-else-if="!proEnabled"
        class="rounded-2xl border border-gray-100 bg-white py-8 dark:border-dark-700/50 dark:bg-dark-800/50"
      >
        <EmptyState :title="t('modelPlazaPro.disabledTitle')" :description="t('modelPlazaPro.disabled')" />
      </div>

      <!--
        依赖的官方开关未开启：官方 `/model-plaza` 接口在 model_plaza_enabled=false 时返回 404。
        这里必须点名是「模型广场」开关，不能报成「Pro 未启用」—— 否则管理员会去开一个本来就开着的开关
        （回归断言见 ModelPlazaProView.spec.ts）。
      -->
      <div
        v-else-if="!data && plazaGateClosed"
        class="rounded-2xl border border-gray-100 bg-white py-8 dark:border-dark-700/50 dark:bg-dark-800/50"
      >
        <EmptyState
          :title="t('modelPlazaPro.plazaGateTitle')"
          :description="t('modelPlazaPro.plazaGate')"
        />
      </div>

      <!--
        广场接口真的挂了（500 / 网络）→ 整页错误态。
        本页现在只依赖这一个数据源：分组、模型、定价、渠道健康全在它里面，它挂了就没有可降级的东西，
        直接给错误 + 重试，不假装还有卡片可看。
      -->
      <div
        v-else-if="!data"
        class="rounded-2xl border border-red-200 bg-red-50 px-5 py-8 text-center text-sm text-red-600 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300"
        role="alert"
      >
        <p>{{ loadError || t('modelPlazaPro.plazaLoadFailed') }}</p>
        <button type="button" class="btn btn-secondary btn-sm mt-3" @click="reload(false)">
          {{ t('modelPlazaPro.retry') }}
        </button>
      </div>

      <!-- 空态：一个模型都没拿到（或当前厂商这一份没解析出模型） -->
      <div
        v-else-if="!visibleCards.length"
        class="rounded-2xl border border-dashed border-gray-300 px-5 py-12 text-center text-sm text-gray-500 dark:border-dark-600 dark:text-dark-400"
      >
        {{ vendorTabs.length ? t('modelPlazaPro.emptyFiltered') : t('modelPlazaPro.empty') }}
      </div>

      <!--
        模型卡片网格：**点哪个厂商就铺哪个厂商的卡**。
        卡片本体（`ModelPriceCard`）一行都没改：健康条在价格上方、本站/官方双框，
        这里只负责「一个模型一张卡」地铺格子（四列在 xl 以上、窄屏一列）。
      -->
      <div
        v-else
        class="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4"
        data-testid="pro-model-grid"
        :data-active-vendor="activeVendor"
      >
        <ModelPriceCard
          v-for="item in visibleCards"
          :key="item.key"
          :model="item.model"
          :platform="item.badgeLabel"
          :group-name="item.groupName"
          :ratio="item.ratio"
          :ours="item.ours"
          :official="item.official"
          :tier-count="item.tierCount"
          :tier-tooltip="item.tierTooltip"
          :tier-rows="item.tierRows"
          :show-official="item.showOfficial"
          :price-unit-label="item.priceUnitLabel || undefined"
          :ratio-from-prices="item.ratioFromPrices"
          :tier-title-label="t('modelPlazaPro.tiers.title')"
          :tier-in-label="t('modelPlazaPro.tiers.in')"
          :tier-out-label="t('modelPlazaPro.tiers.out')"
          :billing-label="item.billingLabel"
          :time-pricing-label="item.timePricingLabel"
          :time-pricing-tooltip="item.timePricingTooltip"
          :alt-groups="item.altGroups"
          :show-health="item.healthAttrs.showHealth"
          :health="item.healthAttrs.health"
          :success-rate="item.healthAttrs.successRate"
          :probes="item.healthAttrs.probes"
          :health-window-label="item.healthAttrs.healthWindowLabel"
          :health-tooltip="item.healthAttrs.healthTooltip"
        />
      </div>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useAutoRefresh } from '@/composables/useAutoRefresh'
import AutoRefreshButton from '@/components/common/AutoRefreshButton.vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import ModelPriceCard from '@/components/modelPlaza/ModelPriceCard.vue'
import VendorTabBar from '@/components/modelPlaza/VendorTabBar.vue'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import { FeatureFlags, isFeatureFlagEnabled } from '@/utils/featureFlags'
import { formatPeakRateWindow, hasPeakRate, serverTimezoneLabel } from '@/utils/peak-rate'
import { getModelPlaza } from '@/api/modelPlaza'
import type { ModelPlazaGroup, ModelPlazaResponse, PlazaModel } from '@/api/modelPlaza'
import type { GroupChip, PriceTier } from '@/components/modelPlaza/types'
import { BILLING_MODE_IMAGE } from '@/constants/channel'
import {
  cardHealthAttrs,
  isChannelHealthEnabled,
  type CardHealthAttrs,
} from '@/components/modelPlaza/channelHealth'
import {
  PLAZA_TAB_IMAGE,
  PLAZA_VENDOR_BADGES,
  PLAZA_VENDOR_LABELS,
  PLAZA_VENDOR_ORDER,
  PLAZA_VENDOR_OTHER,
  buildImageModels,
  buildVendorModels,
  type PlazaTabKey,
  type PlazaVendorModel,
  type PlazaVendorTabItem,
} from '@/components/modelPlaza/vendorTabs'
import {
  billingModeLabelKey,
  billingModeOf,
  isTokenBilling,
  tierRows,
  tierSummary,
  timePricingSummary,
  toOfficialPriceTier,
  toPriceTier,
  type PlazaTierRow,
} from '@/components/modelPlaza/priceTier'

const { t } = useI18n()
const appStore = useAppStore()

const data = ref<ModelPlazaResponse | null>(null)
const loading = ref(true)
const refreshing = ref(false)

/**
 * 自动刷新：**整机制复用官方 V1 渠道状态页那套**（`useAutoRefresh` + `AutoRefreshButton`），
 * 档位、倒计时、localStorage 记忆、「页面切到后台就暂停」的行为与官方逐字一致，
 * 不新造第二套刷新逻辑，也不改官方任何一个文件。
 *
 * 官方对照（`views/user/ChannelStatusV1View.vue`）：
 *   intervals: [30, 60, 120] / defaultEnabled: true / shouldPause: () => document.hidden || loading
 * 这里只多一个 `refreshing` 条件：上一轮还在飞的时候不要叠一次自动刷新。
 */
const autoRefresh = useAutoRefresh({
  storageKey: 'model-plaza-pro-auto-refresh',
  intervals: [30, 60, 120] as const,
  defaultInterval: 60,
  defaultEnabled: true,
  // 静默刷新：不闪骨架屏，卡片上的价格与健康条原地更新。
  onRefresh: () => reload(false),
  shouldPause: () => document.hidden || loading.value || refreshing.value,
})

/** 非 404 的失败文案（整页错误态显示它；404 走「模型广场门禁」那条空态）。 */
const loadError = ref('')
/**
 * 官方 `/model-plaza` 接口返回 404 = 依赖的「模型广场」开关未开启。
 *
 * 注意：这里**不能**叫 `disabled`、更不能报成「模型广场 Pro 未启用」——本页自身的门禁由
 * `proEnabled` 判断。曾出现「Pro 开关明明开着、页面却说没启用」的误报，根因就是把官方
 * 门禁的 404 当成了本功能的门禁，把管理员指向了一个本来就开着的开关。
 */
const plazaGateClosed = ref(false)
/** 本页自身的功能开关（public settings 的 `model_plaza_pro_enabled`）。 */
const proEnabled = computed(() => isFeatureFlagEnabled(FeatureFlags.modelPlazaPro))

let controller: AbortController | null = null
let sequence = 0

/**
 * 广场分组：分组自带模型清单与定价，是本页**唯一**的数据来源。
 *
 * ⚠️ 这一版把原来那套「渠道监控矩阵」（脉冲走势 + 分组成功率）整块删了：
 * 它只服务于被删掉的渠道卡，留着就是白打一次网络请求、还多一个会独立失败的数据源。
 * 卡片上的健康条不靠它 —— 那个数据来自广场接口自己的 `channel_health`（见 channelHealth.ts）。
 */
const plazaGroups = computed<ModelPlazaGroup[]>(() => data.value?.groups ?? [])

/**
 * 厂商 → 该厂商的模型行：**一个模型一行**（同一模型在多个分组里各有一份时只留最便宜的那份）。
 * 分档与去重规则都在 `components/modelPlaza/vendorTabs.ts` 这个纯函数里，便于单测钉死。
 */
const vendorModels = computed(() => buildVendorModels(plazaGroups.value))

/**
 * 生图模型（2026-12-10 主人：「上方加一个生图，为生图模型单开一个与现有的 codex、Claude 等
 * 一样的界面」）。
 *
 * 这批模型以前被 buildVendorModels 直接挡掉（Pro 页不出它们的卡），现在改成**挪到「生图」页签**：
 * 它们不按 token 卖，和文字模型摆在一屏里没法比价，但完全不给看也不对。
 */
const imageModels = computed(() => buildImageModels(plazaGroups.value))

/**
 * 顶部按钮：**只有真的有模型**的档才出现（避免「点了什么都没有」的空按钮）；
 * 顺序 `生图 → codex → Claude → DeepSeek → GLM → Gemini → Grok → Qwen`，
 * 认不出前缀的模型落最后那一档「其他」（有数据才出现，不在界面上偷偷丢掉它们）。
 *
 * 为什么「生图」排第一：主人说的是「上方加一个生图」，视觉上要让人一进页面就看到它；
 * 但**默认选中仍然落在第一个文字厂商**（见 activeVendor），不会一进来就把文字模型顶掉。
 */
const vendorTabs = computed(() => {
  const tabs: PlazaVendorTabItem[] = []
  if (imageModels.value.length) {
    tabs.push({ key: PLAZA_TAB_IMAGE, label: t('modelPlazaPro.vendors.image') })
  }
  for (const vendor of [...PLAZA_VENDOR_ORDER, PLAZA_VENDOR_OTHER]) {
    if ((vendorModels.value.get(vendor)?.length ?? 0) === 0) continue
    tabs.push({
      key: vendor,
      label:
        vendor === PLAZA_VENDOR_OTHER ? t('modelPlazaPro.vendors.other') : PLAZA_VENDOR_LABELS[vendor],
    })
  }
  return tabs
})

/**
 * 当前选中的厂商。
 *
 * ⚠️ 默认 = **第一个有数据的厂商**，而且**每次进页面都重置**：全项目没有任何 `<keep-alive>`
 * （已全仓 grep 确认），路由切换会销毁本组件，`selectedVendor` 重新从这个 null 初始化。
 * **禁止**把选中厂商持久化到 localStorage / sessionStorage / pinia / URL query，
 * 否则「重新进页面回到第一个厂商」这条需求立刻失效（回归测试见 spec 里那条护栏）。
 *
 * 另外：选中的厂商在刷新后没了（比如分组下架）时自动回落到第一个有数据的，
 * 不会卡在一个空页面上。
 */
const selectedVendor = ref<PlazaTabKey | null>(null)
/**
 * 默认选中项 = **第一个「文字厂商」**（跳过「生图」）。
 *
 * 理由：这一页原来的落点就是 codex，主人习惯了一进来先看文字模型的价；
 * 「生图」只是多开的一档，不该抢默认位置。想改回「第一个页签」（= 生图）把
 * `fallbackTab()` 里的 filter 去掉即可。
 */
function fallbackTab(tabs: readonly PlazaVendorTabItem[]): PlazaTabKey | null {
  const textVendor = tabs.find((tab) => tab.key !== PLAZA_TAB_IMAGE)
  return (textVendor ?? tabs[0])?.key ?? null
}
const activeVendor = computed<PlazaTabKey | null>(() => {
  const tabs = vendorTabs.value
  if (!tabs.length) return null
  const picked = selectedVendor.value
  return picked && tabs.some((tab) => tab.key === picked) ? picked : fallbackTab(tabs)
})

/**
 * 渠道健康总开关（公开设置 model_plaza_channel_health_enabled）。
 *
 * 关着时后端连 channel_health 都不返回，所以卡片整行不画（不画灰条）。
 * 判据与普通广场的 PlazaGroupSection 共用同一个函数，两页行为必须一致。
 */
const healthEnabled = computed(() => isChannelHealthEnabled(appStore.cachedPublicSettings))

/** 一张价格卡要的全部入参：一次算好，模板里不再重复算。 */
interface ProPriceCard {
  key: string
  /** 模型名（卡片大标题） */
  model: string
  /**
   * 卡片左上角徽章文案 = **厂商名**（不是平台名）。
   *
   * 平台的锅：codex / DeepSeek / GLM / Gemini / Grok / Qwen 六个分组的 platform 全是 openai，
   * 传平台名的话六家会一起显示成 @openAI（2026-11-26 主人指出的就是这个）。
   * 厂商判定见 vendorTabs.ts 的 plazaVendorOf（按模型名前缀）。
   */
  badgeLabel: string
  /** 分组名（= 这个模型最低价所在的那个分组） */
  groupName: string
  /** 本条生效倍率（卡片算不出「本站输入 ÷ 官方输入」时的兜底） */
  ratio: number
  /** 本站售价（per 1M tokens，已乘倍率） */
  ours: PriceTier
  /** 官方售价（per 1M tokens） */
  official: PriceTier
  /** 实付价一共几档（≥2 才显示「共 N 档」胶囊） */
  tierCount: number
  tierTooltip: string
  /** 非 token 计费的计费方式文案；token 计费为空串（不画胶囊） */
  billingLabel: string
  /** 分时倍率胶囊文案；没配分时倍率为空串 */
  timePricingLabel: string
  timePricingTooltip: string
  /**
   * 底部「也支持该模型的分组」：**除开卡片头部那个分组之外**、同样提供这个模型的分组，
   * 已经按倍率升序排好（便宜的在前）。只有一个分组支持它时是空数组，卡片整块不画。
   *
   * 数据由 `vendorTabs.buildVendorModels` 一次算好挂在行上，这里原样透传 ——
   * 倍率口径（模型级 > 用户专属 > 分组统一）只能有一处，视图不再自己算一遍。
   */
  altGroups: GroupChip[]
  healthAttrs: CardHealthAttrs
  /** 每一档的实付单价（≥2 档时卡片会把它们摊开列在价格框下面） */
  tierRows: PlazaTierRow[]
  /** 要不要画官方售价那个灰框（生图卡不画） */
  showOfficial: boolean
  /** 「本站售价」框右上角的单位：token 卡 = 每 1M tokens，生图卡 = 每 次 */
  priceUnitLabel: string
  /** 倍率是否由卡片「本站输入 ÷ 官方输入」推导（生图卡 false：两个数不同量纲） */
  ratioFromPrices: boolean
}

/**
 * 生图卡「输入」格里那个数 = **一次（一张）实付多少钱**（2026-12-12 主人：
 * 「输入则是实际的按次收费的辰数实际收费」）。
 *
 * 取价顺序与后端实收口径一致（`plazaImageDisplayPricing` / `getImageUnitPrice`）：
 *   分组配的 1K/2K/4K 图片价（后端已合成分档）> 渠道默认按次价。
 * 两者都没有就返回 null —— 卡片显示「—」，**绝不拿 token 单价顶上**（那正是这次要修的错）。
 */
function perCallUnitPrice(model: PlazaModel): number | null {
  const pricing = model.pricing
  if (!pricing) return null
  const tier = (pricing.intervals ?? []).find((iv) => iv.per_request_price != null)
  if (tier?.per_request_price != null) return tier.per_request_price
  return pricing.per_request_price ?? null
}

/**
 * 高峰窗口描述（复用官方 peak-rate 文案与时区标注）。
 *
 * 口径来源：普通广场页把这句话放在**分组头的说明行**；Pro 页的卡片流没有描述行
 * （加一行会把一屏的卡片顶下去），所以高峰只跟「分时倍率」一起出现 ——
 * 卡片价格摆的是标准档价，与高峰窗口重叠时还会再乘高峰倍率，这件事必须能查到，
 * 就挂在分时价胶囊的悬停说明里（见 toPriceCard）。
 */
function peakWindowOf(group: ModelPlazaGroup): string {
  if (!hasPeakRate(group)) return ''
  return formatPeakRateWindow(
    group,
    serverTimezoneLabel(appStore.cachedPublicSettings?.server_utc_offset),
  )
}

/**
 * 「厂商 + 模型」一行 → 一张价格卡的入参。
 *
 * ⚠️ 价格换算**只走 priceTier.ts**（per token → per 1M tokens、首档、倍率），
 * 这里绝不允许再写第二套 ×1_000_000 —— 一旦两边口径分叉，同一个模型在普通广场页
 * 与 Pro 页就会显示两个价，客户第一反应就是我们算错钱。
 *
 * 倍率传的是 vendorTabs 算好的**本条生效倍率**（模型级 > 用户专属 > 分组统一），
 * 与官方价格表的实付列同源；卡片自己会用「本站输入 ÷ 官方输入」再算一遍做展示。
 */
function toPriceCard(row: PlazaVendorModel, imageOnly = false): ProPriceCard {
  const { model, group, rate } = row
  const peakWindow = peakWindowOf(group)
  const mode = billingModeOf(model)
  const billingKey = billingModeLabelKey(mode)
  // 只有 token 计费才有「按上下文长度分档」这回事；按次 / 按图计费的 intervals 是分辨率档，
  // 挂上「共 N 档 · 按上下文长度」会说错话（与普通广场同一条判据）。
  const summary = isTokenBilling(model) ? tierSummary(model.pricing, rate) : null
  const timePricing = timePricingSummary(model)
  const tokenTier = toPriceTier(model.pricing, rate)
  /**
   * 生图卡（2026-12-12 主人）：三件事一起改 ——
   *   ① 计费方式胶囊从「按图片计费」改成「按次计费」；
   *   ② 「输入」格摆**每次实付**（按次单价 × 生效倍率），不再摆 token 单价；
   *   ③ 「缓存输入」写 0（生图不读缓存，摆 token 缓存价是假指标）。
   * 其余格子（缓存创建 / 缓存创建 12h / 输出）保持原样，主人这次没让动。
   */
  const imageCard = imageOnly && mode === BILLING_MODE_IMAGE
  const perCallPrice = imageCard ? perCallUnitPrice(model) : null
  const ours: PriceTier = imageCard
    ? {
        ...tokenTier,
        input: perCallPrice == null ? null : perCallPrice * rate,
        cacheRead: 0,
      }
    : tokenTier
  return {
    // v-for 的 key 必须带倍率：同一个模型现在会按倍率拆成多张卡（2026-12-12），
    // 只用「厂商:平台:模型名」会让两条卡撞 key，切页签/刷新时会复用错 DOM。
    key: `${row.vendor}:${model.platform}:${model.name}:${row.rate}`,
    model: model.name,
    // 徽章显示**厂商官方名**（主人 2026-11-26：「Claude 显示 Anthropic、codex 显示 OpenAI」），
    // 既不是平台名（6 家全是 openai），也不是按钮上的产品线叫法；「其他」那一档用翻译文案。
    badgeLabel:
      row.vendor === PLAZA_VENDOR_OTHER
        ? t('modelPlazaPro.vendors.other')
        : PLAZA_VENDOR_BADGES[row.vendor],
    groupName: group.name,
    ratio: rate,
    ours,
    official: toOfficialPriceTier(model.official_pricing),
    tierCount: summary?.count ?? 0,
    tierTooltip: summary?.hint ?? '',
    // 计费方式胶囊：按次 / 按图模型五个价目格全是「—」，必须有一句话说明「不按 token 算」。
    // 生图卡统一说「按次计费」（主人 2026-12-12：原来的「按图片计费」改成按次）。
    billingLabel: imageCard ? t('modelPlaza.table.perRequest') : billingKey ? t(billingKey) : '',
    timePricingLabel: timePricing
      ? t('modelPlazaPro.pricing.timePricingChip', { count: timePricing.count })
      : '',
    // 悬停里除了每一段的时段与倍率，还要补一句高峰（价格表原来把这句话挂在分时行上）：
    // 卡片摆的是标准档价，与高峰窗口重叠的部分实付还要再乘高峰倍率。
    timePricingTooltip: timePricing
      ? timePricing.hint +
        (peakWindow
          ? t('modelPlaza.table.timePricingRowHintPeak', {
              window: peakWindow,
              multiplier: group.peak_rate_multiplier,
            })
          : '')
      : '',
    // 这排胶囊由 vendorTabs.ts 的 chipsFor 算好：**优先用后端给的 supporting_groups**
    // （含月卡各档与「全部分组」这些只有账号、没挂渠道的分组），字段还没上线时才回退到
    // 按分组出现记录推导。头部那个分组按主人 2026-11-24 16:2x 的要求**也列在里面**。
    altGroups: row.altGroups,
    // 生图卡（2026-12-10 主人：「不需要渠道健康的显示、所有与上游有关的都不显示」）：
    // 健康条整行不画，连「暂无采样」都不写 —— 它的数据源是上游渠道探测，
    // 而生图这条线在上游侧不稳定，摆出来只会让客户以为我们的生图挂了。
    healthAttrs: imageOnly
      ? {
          showHealth: false,
          health: 'unknown' as const,
          successRate: null,
          probes: null,
          healthWindowLabel: '',
          healthTooltip: '',
        }
      : cardHealthAttrs(model.channel_health, healthEnabled.value),
    // 分档输出摊开：只有 token 计费才有「按上下文长度分档」，生图一律不摊（按张卖钱）。
    tierRows: !imageOnly && isTokenBilling(model) ? tierRows(model.pricing, rate) : [],
    // 生图卡不画官方售价（主人明确要求）。
    showOfficial: !imageOnly,
    // 单位跟着格子里的数走：生图卡的输入是「每次实付」，不能还写「每 1M tokens」。
    priceUnitLabel: imageCard ? t('modelPlazaPro.pricing.perCallUnit') : '',
    // 生图卡的倍率直接用分组/模型级生效倍率，不从「本站输入 ÷ 官方输入」推（量纲不同）。
    ratioFromPrices: !imageCard,
  }
}

/**
 * 当前页签的模型卡（点哪个页签就铺哪一档的卡）。
 *
 * 「生图」走单独一条路（toPriceCard 的 imageOnly=true）：不画官方售价、不画渠道健康、
 * 不摊分档 —— 其余排法（徽章、倍率、本站售价、也支持该模型的分组）与文字模型完全一致，
 * 这样主人切过去不会觉得是「另一个页面」。
 */
const visibleCards = computed<ProPriceCard[]>(() => {
  const vendor = activeVendor.value
  if (!vendor) return []
  if (vendor === PLAZA_TAB_IMAGE) return imageModels.value.map((row) => toPriceCard(row, true))
  return (vendorModels.value.get(vendor) ?? []).map((row) => toPriceCard(row))
})

function isCanceled(error: unknown): boolean {
  const e = error as { name?: string; code?: string } | null
  return e?.name === 'CanceledError' || e?.name === 'AbortError' || e?.code === 'ERR_CANCELED'
}

/**
 * 取广场数据（分组 / 模型 / 定价 / 渠道健康）。
 *
 * ⚠️ 本页现在**只打这一个接口**：原来那套监控矩阵不再请求（少一次网络请求，
 * 也少一个会独立失败的数据源）。所以它挂了就是整页错误态，没有「一侧挂了还有另一侧」
 * 这种降级形态了 —— 界面上也因此不再需要降级横幅。
 */
async function reload(showSpinner = true) {
  controller?.abort()
  const request = new AbortController()
  controller = request
  const id = ++sequence
  if (showSpinner) loading.value = true
  refreshing.value = true
  loadError.value = ''
  plazaGateClosed.value = false
  try {
    const next = await getModelPlaza({ signal: request.signal })
    // 晚到的响应不许覆盖新一轮的结果（切页 / 连点刷新时会出现）。
    if (id !== sequence) return
    data.value = next
  } catch (error) {
    if (id !== sequence || isCanceled(error)) return
    data.value = null
    // 404 = 官方「模型广场」门禁关闭：点名那个开关，别报成「Pro 未启用」。
    plazaGateClosed.value = (error as { status?: number } | null)?.status === 404
    if (!plazaGateClosed.value) {
      loadError.value = extractApiErrorMessage(error, t('modelPlazaPro.plazaLoadFailed'))
      appStore.showError(loadError.value)
    }
  } finally {
    if (id === sequence) {
      loading.value = false
      refreshing.value = false
    }
  }
}

onMounted(() => {
  void reload(true)
  // 官方同款：把「从 localStorage 读回来的开关状态」重新套用一次 —— 顺带启动定时器，
  // 这样上次开过自动刷新的用户下次进来就自动接着刷，不必再点一次。
  autoRefresh.setEnabled(autoRefresh.enabled.value)
})
onBeforeUnmount(() => controller?.abort())
</script>
