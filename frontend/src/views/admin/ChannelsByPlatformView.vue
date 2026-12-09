<template>
  <div class="channels-by-platform space-y-6 p-4 lg:p-8">
    <!-- 顶部：标题 + 演示数据开关 -->
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h1 class="text-2xl font-semibold text-gray-900 dark:text-gray-100">
          {{ t('admin.channels.byPlatform.title') }}
        </h1>
        <p class="mt-1 text-sm text-gray-500 dark:text-dark-400">
          {{ t('admin.channels.byPlatform.description') }}
        </p>
      </div>
      <div class="flex items-center gap-2">
        <!--
          演示数据开关故意做得显眼：这一屏现在还没拿到后端字段，
          主人需要能一眼看出「现在看到的是假数据」，而不是以为线上就长这样。
        -->
        <button
          type="button"
          class="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-colors"
          :title="t('admin.channels.byPlatform.demoToggleHint')"
          :class="isDemo
            ? 'border-amber-300 bg-amber-50 text-amber-700 dark:border-amber-700 dark:bg-amber-900/20 dark:text-amber-300'
            : 'border-gray-200 bg-white text-gray-600 hover:bg-gray-50 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-300'"
          data-testid="demo-toggle"
          @click="toggleDemo"
        >
          <span class="h-1.5 w-1.5 rounded-full" :class="isDemo ? 'bg-amber-500' : 'bg-gray-300 dark:bg-dark-500'" />
          {{ isDemo ? t('admin.channels.byPlatform.demoOn') : t('admin.channels.byPlatform.demoOff') }}
        </button>
        <button type="button" class="btn btn-secondary text-sm" :disabled="loading" @click="load">
          {{ t('admin.channels.byPlatform.refresh') }}
        </button>
      </div>
    </div>

    <!-- 平台筛选 chips：每个 chip 带数量角标 -->
    <div class="flex flex-wrap items-center gap-2" data-testid="platform-chips">
      <button
        type="button"
        class="inline-flex items-center gap-1.5 rounded-full border px-3.5 py-1.5 text-sm transition-colors"
        :class="activePlatform === ''
          ? 'border-primary-500 bg-primary-50 text-primary-700 dark:border-primary-500 dark:bg-primary-900/30 dark:text-primary-300'
          : 'border-gray-200 bg-white text-gray-600 hover:border-gray-300 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-300'"
        @click="activePlatform = ''"
      >
        <span>{{ t('admin.channels.byPlatform.allPlatforms') }}</span>
        <span class="rounded-full bg-gray-100 px-1.5 text-xs tabular-nums text-gray-600 dark:bg-dark-700 dark:text-gray-300">
          {{ totalChannels }}
        </span>
      </button>
      <button
        v-for="option in platformChips"
        :key="option.key || 'unclassified'"
        type="button"
        class="inline-flex items-center gap-1.5 rounded-full border px-3.5 py-1.5 text-sm transition-colors"
        :class="activePlatform === option.key
          ? 'border-primary-500 bg-primary-50 text-primary-700 dark:border-primary-500 dark:bg-primary-900/30 dark:text-primary-300'
          : 'border-gray-200 bg-white text-gray-600 hover:border-gray-300 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-300'"
        :data-platform="option.key"
        @click="activePlatform = option.key"
      >
        <PlatformIcon v-if="option.key" :platform="option.key as GroupPlatform" size="xs" />
        <span>{{ option.label }}</span>
        <span class="rounded-full bg-gray-100 px-1.5 text-xs tabular-nums text-gray-600 dark:bg-dark-700 dark:text-gray-300">
          {{ option.channelCount }}
        </span>
      </button>
    </div>

    <!-- 加载态 -->
    <div v-if="loading" class="card flex items-center justify-center gap-3 p-12 text-sm text-gray-500 dark:text-dark-400">
      <span class="h-4 w-4 animate-spin rounded-full border-2 border-primary-500 border-t-transparent" />
      {{ t('admin.channels.byPlatform.loading') }}
    </div>

    <!-- 出错提示：不弹窗打断，就地在页面上说清楚 --> 
    <div
      v-else-if="loadError"
      class="rounded-xl border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-200"
    >
      {{ t('admin.channels.byPlatform.loadError') }}
      <button type="button" class="ml-2 underline" @click="load">{{ t('admin.channels.byPlatform.refresh') }}</button>
    </div>

    <!-- 空态 -->
    <div
      v-else-if="visibleSections.length === 0"
      class="card flex flex-col items-center justify-center gap-2 p-12 text-center"
    >
      <p class="text-base font-medium text-gray-800 dark:text-gray-200">
        {{ t('admin.channels.byPlatform.empty') }}
      </p>
      <p class="text-sm text-gray-500 dark:text-dark-400">
        {{ t('admin.channels.byPlatform.emptyHint') }}
      </p>
    </div>

    <!-- 主体：平台分组 → 渠道卡片 → 展开的模型表格 -->
    <section
      v-for="section in visibleSections"
      v-else
      :key="section.platform || 'unclassified'"
      class="space-y-3"
      :data-platform-section="section.platform"
    >
      <header class="flex items-center gap-2">
        <PlatformIcon v-if="section.platform" :platform="section.platform as GroupPlatform" size="sm" />
        <h2 class="text-base font-semibold text-gray-900 dark:text-gray-100">
          {{ platformTitle(section.platform) }}
        </h2>
        <span class="text-xs text-gray-500 dark:text-dark-400">
          {{ t('admin.channels.byPlatform.sectionSummary', { channels: section.channels.length, models: section.modelCount }) }}
        </span>
      </header>

      <div class="grid grid-cols-1 gap-3 xl:grid-cols-2">
        <article
          v-for="card in section.channels"
          :key="card.monitor.id"
          class="card overflow-hidden border border-gray-200 dark:border-dark-700"
          :data-channel-id="card.monitor.id"
        >
          <!-- 渠道卡片头部：点整行展开 -->
          <button
            type="button"
            class="flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-gray-50 dark:hover:bg-dark-700/50"
            :aria-expanded="isExpanded(card.monitor.id)"
            @click="toggleChannel(card.monitor.id)"
          >
            <span
              class="inline-block text-gray-400 transition-transform"
              :class="isExpanded(card.monitor.id) ? 'rotate-90' : ''"
              aria-hidden="true"
            >▸</span>
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-2">
                <span class="truncate text-sm font-semibold text-gray-900 dark:text-gray-100">
                  {{ card.monitor.name }}
                </span>
                <span
                  class="shrink-0 rounded-md px-1.5 py-0.5 text-[11px] font-medium"
                  :class="platformBadgeLightClass(card.platform)"
                >
                  {{ platformLabelOf(card.platform) }}
                </span>
                <span
                  v-if="!card.monitor.enabled"
                  class="shrink-0 rounded-md bg-gray-100 px-1.5 py-0.5 text-[11px] text-gray-500 dark:bg-dark-700 dark:text-dark-300"
                >
                  {{ t('admin.channels.statusDisabled') }}
                </span>
              </div>
              <!-- 第二行：模型数 / 最近成功时间 / 上游域名 -->
              <div class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-gray-500 dark:text-dark-400">
                <span>{{ t('admin.channels.byPlatform.modelCount', { count: card.models.length }) }}</span>
                <span class="inline-flex items-center gap-1">
                  <span class="h-1.5 w-1.5 rounded-full" :class="statusDotClass(card.worst)" />
                  {{ t('admin.channels.byPlatform.lastChecked', { time: formatRelativeTime(card.monitor.last_checked_at) }) }}
                </span>
                <span v-if="card.upstreamHost" class="truncate font-mono">{{ card.upstreamHost }}</span>
              </div>
            </div>
            <!-- 右侧缩略健康条：绿/黄/红分段，一眼看出这个渠道的模型构成 -->
            <div class="hidden w-28 shrink-0 flex-col items-end gap-1 sm:flex">
              <HealthSegments :segments="card.segments" :total="card.models.length" />
              <span class="text-[11px] tabular-nums text-gray-500 dark:text-dark-400">
                {{ card.averageRate === null ? t('admin.channels.byPlatform.noSample') : formatRate(card.averageRate) }}
              </span>
            </div>
          </button>

          <!-- 展开：模型表格 -->
          <div v-if="isExpanded(card.monitor.id)" class="border-t border-gray-100 dark:border-dark-700">
            <table class="w-full text-sm">
              <thead class="bg-gray-50/80 dark:bg-dark-800/60">
                <tr class="text-left text-xs font-medium text-gray-500 dark:text-dark-400">
                  <th class="px-4 py-2">{{ t('admin.channels.byPlatform.columns.model') }}</th>
                  <th class="px-3 py-2">{{ t('admin.channels.byPlatform.columns.health') }}</th>
                  <th class="px-3 py-2">{{ t('admin.channels.byPlatform.columns.successRate') }}</th>
                  <th class="px-3 py-2">{{ t('admin.channels.byPlatform.columns.latency') }}</th>
                  <th class="px-3 py-2">{{ t('admin.channels.byPlatform.columns.sellPrice') }}</th>
                  <th class="px-3 py-2">{{ t('admin.channels.byPlatform.columns.officialPrice') }}</th>
                  <th class="px-3 py-2 text-right">{{ t('admin.channels.byPlatform.columns.probe') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="row in card.models"
                  :key="row.model"
                  class="border-t border-gray-50 dark:border-dark-700/60"
                  :data-model="row.model"
                >
                  <td class="px-4 py-2">
                    <div class="font-medium text-gray-800 dark:text-gray-200">{{ row.model }}</div>
                    <div v-if="row.customProbe" class="text-[11px] text-gray-400 dark:text-dark-500">
                      {{ t('admin.channels.byPlatform.customProbeHint', { host: hostOf(row.probeEndpoint) || '—' }) }}
                    </div>
                  </td>
                  <td class="px-3 py-2">
                    <ModelHealthBar
                      :healthy="row.healthy"
                      :success-rate="row.successRate"
                      :window-label="t('admin.channels.byPlatform.windowLabel')"
                    />
                  </td>
                  <td class="px-3 py-2 tabular-nums text-gray-700 dark:text-gray-300">
                    {{ row.successRate === null ? '—' : formatRate(row.successRate) }}
                  </td>
                  <td class="px-3 py-2 tabular-nums text-gray-700 dark:text-gray-300">
                    {{ row.latencyMs === null ? '—' : row.latencyMs + ' ms' }}
                  </td>
                  <td class="px-3 py-2 tabular-nums text-gray-700 dark:text-gray-300">
                    {{ formatPricePair(row.sellPrice) }}
                  </td>
                  <td class="px-3 py-2 tabular-nums text-gray-500 dark:text-dark-400">
                    {{ formatPricePair(row.officialPrice) }}
                  </td>
                  <td class="px-3 py-2 text-right">
                    <button
                      type="button"
                      class="rounded-md border border-gray-200 px-2 py-1 text-xs text-gray-600 hover:bg-gray-50 disabled:cursor-not-allowed disabled:opacity-50 dark:border-dark-600 dark:text-gray-300 dark:hover:bg-dark-700"
                      :disabled="isDemo || !probeDialogAvailable"
                      :title="isDemo ? t('admin.channels.byPlatform.probeDisabledInDemo') : t('admin.channels.byPlatform.probePending')"
                      @click.stop="openProbeSettings(card.monitor.id, row.model)"
                    >
                      {{ t('admin.channels.byPlatform.configureProbe') }}
                    </button>
                  </td>
                </tr>
                <tr v-if="card.models.length === 0">
                  <td colspan="7" class="px-4 py-4 text-center text-xs text-gray-400 dark:text-dark-500">
                    {{ t('admin.channels.byPlatform.noModels') }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </article>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import ModelHealthBar from '@/components/admin/channel/ModelHealthBar.vue'
import HealthSegments from '@/components/admin/channel/ChannelHealthSegments.vue'
import { platformBadgeLightClass, platformLabel } from '@/utils/platformColors'
import { PLATFORM_ORDER, platformLabelOf } from '@/components/admin/channel/platforms'
import type { ModelHealthLevel } from '@/components/admin/channel/health'
import { adminAPI } from '@/api/admin'
import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import type { GroupPlatform } from '@/types'
import {
  buildPlatformSections,
  filterSections,
  hostOf,
  type PlatformSection,
} from '@/features/channels-by-platform/grouping'
import { createDemoMonitors, demoPriceOf } from '@/features/channels-by-platform/mock'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()

const loading = ref(true)
const loadError = ref(false)
const monitors = ref<ChannelMonitor[]>([])
const activePlatform = ref('')
const expanded = ref<Set<number>>(new Set())

// 「每模型探针设置」弹窗在另一个同事的范围内（components/admin/monitor/）。
// 组件还没落地之前按钮先置灰并把原因写进 title，
// 免得点了什么也不发生、主人以为功能坏了。等那个弹窗合并进来把这里换成 import。
const probeDialogAvailable = false

const isDemo = computed(() => route.query.demo === '1')

// 演示模式的价格从 mock 里取；真实接口目前不带价格，先一律 null（界面显示「—」）。
// TODO(后端): 渠道监控列表（或 model-health 接口）加上价格字段之后，
// 把这里换成真实价格，别再读 mock。
const priceOf = computed(() => (isDemo.value ? demoPriceOf : (_model: string) => ({ sell: null, official: null })))

const sections = computed<PlatformSection[]>(() =>
  buildPlatformSections(monitors.value, { priceOf: priceOf.value }),
)

const visibleSections = computed(() => filterSections(sections.value, activePlatform.value))

const totalChannels = computed(() => sections.value.reduce((sum, item) => sum + item.channels.length, 0))

/**
 * chip 列表：先按 PLATFORM_ORDER 排一遍固定平台，再把数据里出现但清单里没有的平台补在后面。
 * 为什么要补：后端以后可能加新平台，清单没更新时这些渠道不能因为「不认识」就从 chip 里消失。
 */
const platformChips = computed(() => {
  const counts = new Map<string, number>()
  for (const section of sections.value) counts.set(section.platform, section.channels.length)

  const ordered = PLATFORM_ORDER
    .filter((entry) => counts.has(entry.key))
    .map((entry) => ({
      key: entry.key as string,
      label: entry.label,
      channelCount: counts.get(entry.key) ?? 0,
    }))

  const known = new Set<string>(PLATFORM_ORDER.map((entry) => entry.key))
  const extra = [...counts.keys()]
    .filter((key) => !known.has(key))
    .sort()
    .map((key) => ({ key, label: platformLabelOf(key), channelCount: counts.get(key) ?? 0 }))

  return [...ordered, ...extra]
})

function platformTitle(platform: string): string {
  // 认不出的平台给个人话标题，而不是空白或英文 key
  return platform ? platformLabel(platform) : t('admin.channels.byPlatform.unclassified')
}

function isExpanded(id: number): boolean {
  return expanded.value.has(id)
}

function toggleChannel(id: number) {
  // 换一个新的 Set 而不是原地 add/delete：
  // Vue 是看引用变化来重新渲染的，Set 原地改动它察觉不到。
  const next = new Set(expanded.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expanded.value = next
}

function toggleDemo() {
  // 用 URL 参数而不是组件自己的变量：这样主人可以把 ?demo=1 的地址直接发给别人，
  // 对方打开看到的是同一份演示数据。
  void router.replace({ query: { ...route.query, demo: isDemo.value ? undefined : '1' } })
}

function statusDotClass(level: ModelHealthLevel): string {
  switch (level) {
    case 'healthy': return 'bg-[#22c55e]'
    case 'warning': return 'bg-[#f59e0b]'
    case 'critical': return 'bg-[#ef4444]'
    default: return 'bg-slate-300 dark:bg-dark-500'
  }
}

function formatRate(rate: number): string {
  return Math.round(rate * 10) / 10 + '%'
}

/** 价格显示成「输入 / 输出」一对，两个都没有数据时给「—」 */
function formatPricePair(pair: { input: number | null; output: number | null } | null): string {
  if (!pair || (pair.input === null && pair.output === null)) return '—'
  // 价格一律美元 / 每 1M tokens，跟定价页和模型广场的口径保持一致
  const fmt = (value: number | null) => (value === null ? '—' : '$' + value)
  return fmt(pair.input) + ' / ' + fmt(pair.output)
}

/**
 * 最近成功时间的「几分钟前」写法。
 * 只做到分钟/小时/天三档：监控本身按分钟跑，秒级精度对判断有没有问题没帮助。
 */
function formatRelativeTime(iso: string | null): string {
  if (!iso) return t('admin.channels.byPlatform.never')
  const time = new Date(iso).getTime()
  if (!Number.isFinite(time)) return t('admin.channels.byPlatform.never')
  const diffMinutes = Math.max(0, Math.round((Date.now() - time) / 60000))
  if (diffMinutes < 1) return t('admin.channels.byPlatform.justNow')
  if (diffMinutes < 60) return t('admin.channels.byPlatform.minutesAgo', { count: diffMinutes })
  const diffHours = Math.round(diffMinutes / 60)
  if (diffHours < 24) return t('admin.channels.byPlatform.hoursAgo', { count: diffHours })
  return t('admin.channels.byPlatform.daysAgo', { count: Math.round(diffHours / 24) })
}

/** 探针设置按钮的落点（弹窗组件未合并前是空实现，按钮也处于置灰状态） */
function openProbeSettings(monitorId: number, model: string) {
  console.info('[channels-by-platform] 探针设置待接入', monitorId, model)
}

/**
 * 拉数据。
 *
 * 这是这一屏跟真实后台唯一的连接点：
 * - ?demo=1 时不发任何请求，直接用 mock，保证没有后端也能看效果；
 * - 否则只调 channelMonitor.list 拉全量渠道。
 *   模型健康以后走独立接口 GET /admin/channel-monitors/model-health?window=24h，
 *   现在后端还没上线，所以拿不到时一律降级成 unknown（灰虚线），不报错、不白屏。
 *   TODO(后端): model-health 接口上线后在这里补一次请求，把结果按 monitor_id 合并进
 *   每个 monitor 的 model_health 字段；grouping.ts 已经按这个字段读数据了。
 */
async function load() {
  loading.value = true
  loadError.value = false

  if (isDemo.value) {
    monitors.value = createDemoMonitors()
    // 演示数据用一个很短的延时，模拟真实网络的「先转圈再出结果」，
    // 免得以后有人拿演示模式去验证加载态却永远看不到。
    await new Promise((resolve) => setTimeout(resolve, 120))
    loading.value = false
    return
  }

  try {
    // page_size 给一个够大的值：这一屏要按平台分组统计「全部」，分页会让角标数字变成「本页几条」
    const response = await adminAPI.channelMonitor.list({ page: 1, page_size: 500 })
    monitors.value = response.items ?? []
  } catch (error) {
    console.warn('[channels-by-platform] 加载渠道监控失败', error)
    loadError.value = true
    monitors.value = []
  } finally {
    loading.value = false
  }
}

onMounted(() => {
  void load()
})

// 演示开关是改 URL 触发的，URL 变了要重新取一次数据
import { watch } from 'vue'
watch(() => route.query.demo, () => { void load() })
</script>
