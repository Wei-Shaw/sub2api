<template>
  <!--
    模型价格卡 · 风格预览页（仅 dev 路由 /dev/monitor-style）。

    ⚠️ 这一页刻意做成「纯静态」：不读登录态、不发任何网络请求、不依赖后端。
       为什么：它是给主人拍板「长相对不对」用的。只要 dev server 起着，
       直接打开网址就能看到完整的页面，不用先登录、不用先有数据。
       数据全部来自 features/monitor-style-demo/mock.ts。

    版式照着 totokens.cc/monitor 的截图：
      浅灰绿底 → 一张白色大圆角卡 → 平台 tab → 分组胶囊筛选 → 4 列价格卡。
      大卡里再分小节，是为了让「筛选」和「结果」在视觉上待在同一块白色区域里，
      而不是散在页面上。
  -->
  <div class="min-h-screen bg-[#eef4f1] px-4 py-6 dark:bg-dark-950 sm:px-6 lg:px-8">
    <div class="mx-auto max-w-[1240px]">
      <!-- 白色大圆角卡：整个页面的内容都在这一张卡里 -->
      <section
        class="rounded-3xl border border-white/60 bg-white/95 p-4 shadow-[0_8px_40px_rgba(15,23,42,0.06)] sm:p-6 dark:border-dark-800 dark:bg-dark-900"
      >
        <!-- 第一层：平台 tab。选中的 tab 是白底 + 一点阴影，像从卡片里凸出来的一块 -->
        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-100 pb-3 dark:border-dark-800">
          <div class="flex flex-wrap items-center gap-1">
            <button
              v-for="tab in platformTabs"
              :key="tab"
              type="button"
              class="rounded-xl px-3 py-1.5 text-[13px] font-medium transition-colors"
              :class="
                activePlatform === tab
                  ? 'bg-white text-gray-900 shadow-[0_1px_3px_rgba(15,23,42,0.10)] ring-1 ring-gray-200 dark:bg-dark-800 dark:text-dark-50 dark:ring-dark-700'
                  : 'text-gray-400 hover:text-gray-600 dark:text-dark-500 dark:hover:text-dark-300'
              "
              :data-testid="`platform-tab-${tab}`"
              @click="activePlatform = tab"
            >
              {{ tab }}
            </button>
          </div>
          <!-- 只是给主人看的说明：这一页是预览，不进生产 -->
          <span class="text-[11px] text-gray-400 dark:text-dark-500">样式预览 · 静态数据</span>
        </div>

        <!-- 第二层：标题行 + 右侧统计（原样照截图：左边「最低分组价格」，右边「共 8 个分组 · 16 个模型」） -->
        <div class="flex flex-wrap items-baseline justify-between gap-2 pt-4">
          <div class="flex items-baseline gap-2">
            <h1 class="text-[15px] font-semibold text-gray-900 dark:text-dark-50">最低分组价格</h1>
            <span class="text-[11px] text-gray-400 dark:text-dark-500">选中分组后显示该分组下的模型</span>
          </div>
          <span class="text-[11px] text-gray-400 dark:text-dark-500" data-testid="summary-count">
            共 {{ groupFilterTotal }} 个分组 · {{ visibleCards.length }} 个模型
          </span>
        </div>

        <!-- 第三层：胶囊筛选。选中态是淡绿底 + 绿边 + 深绿字，和「本站售价」的绿是同一套色，不自造颜色 -->
        <div class="mt-3 flex flex-wrap gap-1.5" data-testid="group-filters">
          <button
            v-for="filter in groupFilters"
            :key="filter.id"
            type="button"
            class="inline-flex items-center gap-1 rounded-full px-2.5 py-1 text-[12px] transition-colors"
            :class="
              activeGroup === filter.id
                ? 'border border-emerald-300 bg-emerald-50 font-medium text-emerald-700 dark:border-emerald-800 dark:bg-emerald-950/50 dark:text-emerald-300'
                : 'border border-gray-200 bg-white text-gray-500 hover:border-gray-300 hover:text-gray-700 dark:border-dark-700 dark:bg-dark-800 dark:text-dark-400 dark:hover:text-dark-200'
            "
            :data-testid="`group-filter-${filter.id}`"
            @click="activeGroup = filter.id"
          >
            <span>{{ filter.label }}</span>
            <span v-if="filter.ratio" class="text-[11px] text-gray-400 dark:text-dark-500">{{ filter.ratio }}</span>
            <span
              class="rounded-full px-1 text-[10px]"
              :class="
                activeGroup === filter.id
                  ? 'bg-white/70 text-emerald-700 dark:bg-dark-900/60 dark:text-emerald-300'
                  : 'bg-gray-100 text-gray-400 dark:bg-dark-700 dark:text-dark-400'
              "
              >{{ filter.count }}</span
            >
          </button>
        </div>

        <!-- 第四层：卡片网格。宽屏 4 列 → 中屏 2 列 → 手机 1 列 -->
        <div
          v-if="visibleCards.length"
          class="mt-4 grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4"
          data-testid="price-card-grid"
        >
          <ModelPriceCard
            v-for="card in visibleCards"
            :key="card.id"
            :model="card.model"
            :platform="card.platform"
            :group-name="card.groupName"
            :ratio="card.ratio"
            :ours="card.ours"
            :official="card.official"
            :health="card.healthy"
            :success-rate="card.successRate"
            :probes="demoProbes(card)"
            :alt-groups="card.altGroups"
            :ultra-fast-ratio="card.ultraFastRatio"
          />
        </div>

        <!-- 空态：别的平台还没造数据，给出明确的提示而不是留白 -->
        <div
          v-else
          class="mt-4 rounded-2xl border border-dashed border-gray-200 px-6 py-16 text-center text-[13px] text-gray-400 dark:border-dark-700 dark:text-dark-500"
          data-testid="empty-state"
        >
          这个平台暂时没有演示数据
        </div>
      </section>

      <!--
        厂商按钮预览（主人 2026-11-24 15:2x：「7 个要铺满整栏 + 配品牌专属色」）。

        为什么摆在预览页：厂商按钮只出现在 Pro 页（/model-plaza-pro），那一页要登录态 + 真实数据
        才看得到，本地截不到图。这里挂的是**Pro 页用的那个真组件**（VendorTabBar，没有第二份仿写 markup），
        所以截图能代表线上长什么样。
        亮色 / 暗色并排各摆一份：深色那一份裹在 `.dark` 里，一眼能看出 Grok 那格换成了浅灰
        —— 它原来的 #111827 落在深色底上等于看不见（判据见 vendorBrands.ts 的注释）。
      -->
      <section
        class="mt-4 rounded-3xl border border-white/60 bg-white/95 p-4 shadow-[0_8px_40px_rgba(15,23,42,0.06)] sm:p-6 dark:border-dark-800 dark:bg-dark-900"
      >
        <h2 class="text-[13px] font-semibold text-gray-900 dark:text-dark-50">厂商按钮（亮色）</h2>
        <div class="mt-2" data-testid="vendor-tabs-light">
          <VendorTabBar
            :tabs="demoVendorTabs"
            :active="activeVendorDemo"
            group-label="厂商"
            @select="activeVendorDemo = $event"
          />
        </div>

        <h2 class="mt-5 text-[13px] font-semibold text-gray-900 dark:text-dark-50">厂商按钮（深色）</h2>
        <div class="dark mt-2 rounded-2xl bg-dark-950 p-3" data-testid="vendor-tabs-dark">
          <VendorTabBar
            :tabs="demoVendorTabs"
            :active="activeVendorDemo"
            group-label="厂商"
            @select="activeVendorDemo = $event"
          />
        </div>

        <!-- 认不出前缀的模型才有「其他」：它**另起一行**，不去挤那 7 等分里的格子 -->
        <h2 class="mt-5 text-[13px] font-semibold text-gray-900 dark:text-dark-50">
          厂商按钮（有「其他」时另起一行）
        </h2>
        <div class="mt-2" data-testid="vendor-tabs-with-other">
          <VendorTabBar
            :tabs="demoVendorTabsWithOther"
            :active="activeVendorDemo"
            group-label="厂商"
            @select="activeVendorDemo = $event"
          />
        </div>
      </section>

      <!--
        真实容器结构实测（主人 2026-11-24 16:2x：厂商按钮只占左边一段）。

        为什么必须在**这一页**再摆一次、而且照搬 Pro 页那三层：
          上面那三排 VendorTabBar 各自待在一个独立的 div 里，天然就是满宽 ——
          它们照不出真实页面里的毛病（那个毛病来自「作为 flex 子项没有 width」）。
        所以这里把 Pro 页工具栏的三层结构原样搬下来：
          外层 flex 工具栏 → flex-1 min-w-0 的 overflow-x-auto 容器 → VendorTabBar + 自动刷新，
        并在下面把**浏览器量出来的像素宽**直接印在页面上：
          截图里就带着数字，不用靠肉眼估「有没有铺满」。
      -->
      <section
        class="mt-4 rounded-3xl border border-white/60 bg-white/95 p-4 shadow-[0_8px_40px_rgba(15,23,42,0.06)] sm:p-6 dark:border-dark-800 dark:bg-dark-900"
      >
        <h2 class="text-[13px] font-semibold text-gray-900 dark:text-dark-50">
          厂商按钮 · 真实容器结构实测（Pro 页那三层）
        </h2>
        <div ref="proReproBox" class="mt-2" data-testid="vendor-pro-repro">
          <div class="monitor-toolbar flex flex-nowrap items-center gap-1.5 sm:gap-2">
            <div
              class="flex min-w-0 flex-1 flex-nowrap items-center gap-1.5 overflow-x-auto sm:gap-2"
              data-testid="pro-repro-scroller"
            >
              <VendorTabBar
                :tabs="demoVendorTabsWithOther"
                :active="activeVendorDemo"
                group-label="厂商"
                @select="activeVendorDemo = $event"
              />
            </div>
            <span class="btn btn-secondary btn-sm shrink-0" data-testid="pro-repro-refresh">自动刷新</span>
          </div>
        </div>
        <p class="mt-2 text-[11px] text-gray-500 dark:text-dark-400" data-testid="pro-repro-readout">
          {{ proReproReadout }}
        </p>
      </section>
      <!--
        支持分组胶囊的样子（含月卡）：主人 2026-11-24 追加要求 —— 非专属的分组都列上，
        「月卡」这种订阅型通道要和按量打折的分组区分开。
        这里直接喂真组件 ModelPriceCard（不另写一份仿制 markup），所以截图就是线上长相；
        数据是写死的假数据 —— 本页不发任何请求。
      -->
      <section
        class="mt-4 rounded-3xl border border-white/60 bg-white/95 p-4 shadow-[0_8px_40px_rgba(15,23,42,0.06)] sm:p-6 dark:border-dark-800 dark:bg-dark-900"
        data-testid="supporting-groups-demo"
      >
        <h2 class="text-[13px] font-semibold text-gray-900 dark:text-dark-50">
          支持该模型的分组胶囊（含「月卡」订阅通道）
        </h2>
        <p class="mt-1 text-[11px] text-gray-500 dark:text-dark-400">
          普通分组实线边；订阅型（月卡）虚线边 + 一个「月卡」小签 —— 不加新色相，
          颜色留给健康档位与「本站售价」。
        </p>
        <div class="mt-3 max-w-[320px]">
          <ModelPriceCard
            model="gpt-5.1-codex"
            platform="OPENAI"
            group-name="codex-官方0.1折"
            :ratio="0.01"
            :ours="{ input: 0.01, cacheWrite: 0.012, cacheWrite12h: 0.024, cacheRead: 0.001, output: 0.05 }"
            :official="{ input: 1, cacheWrite: 1.2, cacheWrite12h: 2.4, cacheRead: 0.1, output: 5 }"
            :show-health="false"
            :alt-groups="demoSupportingChips"
          />
        </div>
      </section>

      <!-- 页脚说明：告诉主人这一页的性质，避免被当成正式页面 -->
      <p class="mt-4 text-center text-[11px] text-gray-400 dark:text-dark-500">
        预览页仅用于确认版式，数据为演示用假数据，不连接任何接口。
      </p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import ModelPriceCard from '@/components/modelPlaza/ModelPriceCard.vue'
import VendorTabBar from '@/components/modelPlaza/VendorTabBar.vue'
import {
  PLAZA_VENDOR_LABELS,
  PLAZA_VENDOR_ORDER,
  PLAZA_VENDOR_OTHER,
  type PlazaVendor,
  type PlazaVendorTabItem,
} from '@/components/modelPlaza/vendorTabs'
import {
  monitorDemoGroupFilters,
  monitorDemoGroupMembers,
  monitorDemoPlatforms,
  monitorStyleCards
} from '@/features/monitor-style-demo/mock'
import type { MonitorDemoCard } from '@/features/monitor-style-demo/mock'
import type { GroupChip } from '@/components/modelPlaza/types'

/**
 * 预览页专属：把 mock 里的「样本数 + 健康档位」编成一排 h / w / c 编码，喂给卡片的 `probes`。
 *
 * ⚠️ 为什么只有这一页能造：这一页本来就是假数据（页面自己写着「样式预览 · 静态数据」、
 * 不发任何请求），造一排给主人看版式是它的本职。
 * **组件与正式页面一个点都不造** —— 后端 channel_health 目前只有 state / success_rate /
 * sample_count，没有逐次序列；正式页拿不到 `probes` 时健康行就空着（灰虚线空框），
 * 绝不拿样本数猜一排「看着像真的」出来。
 *
 * 编码规则：h = 成功、w = 降级、c = 失败；最左边最旧、最右边最新。
 */
const DEMO_BAR_LIMIT = 16

function demoProbes(card: MonitorDemoCard): string[] | null {
  if (card.healthy === 'unknown' || card.probeCount <= 0) return null
  const total = Math.min(card.probeCount, DEMO_BAR_LIMIT)
  const codes: string[] = []
  for (let i = 0; i < total; i += 1) {
    const failed = card.healthy === 'critical' && i % 3 === 0
    const warn = card.healthy === 'warning' && i % 4 === 1
    codes.push(failed ? 'c' : warn ? 'w' : 'h')
  }
  return codes
}

// 平台 tab：截图里一共四个。这里直接复用 mock 里的常量，避免两处各写一份对不上。
const platformTabs = monitorDemoPlatforms

/**
 * 当前选中的平台。
 * 除 OpenAI 外没有演示数据，选中后会走到空态分支 —— 这是故意的：
 * 空态也要让人看一眼好不好看，免得以后真实环境里一片空白。
 */
const activePlatform = ref<string>(platformTabs[0])

// 当前选中的分组胶囊，默认「全部」
const activeGroup = ref<string>('all')

const groupFilters = monitorDemoGroupFilters

// 只统计当前平台的分组数量，换个平台数字要跟着变，否则和卡片对不上
const groupFilterTotal = computed(() => (activePlatform.value === platformTabs[0] ? groupFilters.length : 0))

/**
 * 过滤逻辑。
 *
 * 全部在本地算：先按平台筛（目前只有 OpenAI 有数据），再按分组胶囊筛。
 * 不发请求、不做防抖 —— 数据就在内存里，点一下就重新计算，简单可靠。
 */
const visibleCards = computed(() => {
  const isFirstPlatform = activePlatform.value === platformTabs[0]
  if (!isFirstPlatform) return []
  const members = monitorDemoGroupMembers[activeGroup.value]
  if (!members) return monitorStyleCards
  const allow = new Set(members)
  return monitorStyleCards.filter((card) => allow.has(card.id))
})
/*
  厂商按钮预览用的假按钮清单：直接用生产那 7 个厂商与它们的显示名（不重抄一遍字符串，
  免得这边和 vendorTabs 里的顺序/名字对不上）。
  「其他」不进这一排 —— 它只在有认不出的模型时出现，而且另起一行。
*/
const demoVendorTabs: PlazaVendorTabItem[] = PLAZA_VENDOR_ORDER.map((vendor) => ({
  key: vendor,
  label: PLAZA_VENDOR_LABELS[vendor],
}))

/** 带「其他」的那一份：只用来演示「认不出的模型另起一行」，顺序与线上一致（其他在最后）。 */
const demoVendorTabsWithOther: PlazaVendorTabItem[] = [
  ...demoVendorTabs,
  { key: PLAZA_VENDOR_OTHER, label: '其他' },
]

/** 预览页自己记的选中态：亮色/暗色两份共用，点哪边另一边跟着动，方便对比配色。 */
const activeVendorDemo = ref<PlazaVendor>(PLAZA_VENDOR_ORDER[0])

/**
 * 「支持该模型的分组胶囊」演示数据：照线上 codex 的真实形状 ——
 * 三个按量折扣分组（0.1 / 0.3 / 0.5 折）+ 月卡两档（订阅型）+「全部分组」。
 * 顺序就是后端 supporting_groups 给的顺序（倍率升序，订阅型的倍率是 1）。
 */
const demoSupportingChips: GroupChip[] = [
  { name: 'codex-官方0.1折', ratio: 0.01 },
  { name: 'codex-官方0.3折', ratio: 0.03 },
  { name: 'codex-官方0.5折', ratio: 0.05 },
  { name: '月卡-引流-$10', ratio: 1, subscription: true },
  { name: '月卡-主力-$50', ratio: 1, subscription: true },
  { name: '全部分组', ratio: 1 },
]

/**
 * 「真实容器结构实测」那一块：量出按钮排到底有没有铺满外层可滚容器。
 *
 * 为什么量了还要印在页面上：厂商按钮真正出问题的地方是 Pro 页（要登录态），
 * 本地只能靠这一页复现结构。把浏览器算出来的像素宽直接写在页面上，
 * 截图就自带证据 —— 不然只能靠肉眼说「看着像满了」。
 */
const proReproBox = ref<HTMLElement | null>(null)
const proReproReadout = ref<string>("测量中…")

function measureProRepro(): void {
  const box = proReproBox.value
  if (!box) return
  const scroller = box.querySelector('[data-testid="pro-repro-scroller"]') as HTMLElement | null
  const bar = box.querySelector('[role="tablist"]') as HTMLElement | null
  const grid = box.querySelector('[data-testid="pro-vendor-grid"]') as HTMLElement | null
  if (!scroller || !bar || !grid) {
    proReproReadout.value = "测不到（结构变了，检查 data-testid）"
    return
  }
  const available = scroller.clientWidth
  const barWidth = Math.round(bar.getBoundingClientRect().width)
  const gridWidth = Math.round(grid.getBoundingClientRect().width)
  const percent = available ? Math.round((barWidth / available) * 100) : 0
  proReproReadout.value =
    "可用宽 " + available + "px ｜ 按钮排实宽 " + barWidth + "px（占可用宽 " + percent + "%）" +
    " ｜ 主行网格 " + gridWidth + "px ｜ 7 个按钮各约 " + Math.round(gridWidth / 7) + "px"
}

onMounted(() => {
  // 等一帧再量：字体与滚动条定型前量到的是中间态，数字会和截图对不上
  requestAnimationFrame(() => {
    measureProRepro()
    window.addEventListener("resize", measureProRepro)
  })
})

onBeforeUnmount(() => {
  window.removeEventListener("resize", measureProRepro)
})
</script>

