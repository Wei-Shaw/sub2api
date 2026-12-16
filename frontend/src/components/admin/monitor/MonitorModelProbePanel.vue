<template>
  <!--
    渠道监控行下方的「模型表格」折叠面板。

    为什么不做成 DataTable 的展开行：DataTable（components/common/DataTable.vue）是全局共用组件，
    桌面端还带虚拟滚动（useVirtualizer），给它加「可展开行」要同时改行高估算、renderRows、
    移动端卡片分支，风险远大于收益，而且会波及所有用到 DataTable 的页面。
    所以改成：渠道监控页自己写一张普通表格，在数据行 <tr> 后面紧跟一个 <tr> 放这个面板，
    面板就一定贴在「被点的那一行正下方」，而不是吊在整张表的最底部。
  -->
  <div class="rounded-xl border border-gray-200 bg-white p-3 dark:border-dark-700 dark:bg-dark-900" data-test="model-probe-panel">
    <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
      <div class="flex flex-wrap items-baseline gap-2">
        <h4 class="text-sm font-semibold text-gray-900 dark:text-gray-100">
          {{ t('channelMonitorV2.modelProbe.panelTitle', { name: monitor.name }) }}
        </h4>
        <span class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('channelMonitorV2.modelProbe.panelCount', { count: rows.length }) }}
        </span>
      </div>

      <!--
        渠道健康：一条渠道只画一条，放在分组标题这一行的右侧（主人 2026-11-23 看图后的要求：
        「检测的条放到渠道健康那一行」）。
        为什么用加权平均：同一渠道里模型之间的样本数能差几百倍，算术平均会被刚建、
        只探过几次的模型带偏，把整条渠道染成黄色。
        为什么没有样本时还要多写一句「未采集」：健康条自己只会显示一个「—」，
        那只说明没数字、不说明原因，配一句话才不会被当成「挂了」。
      -->
      <div class="flex items-center gap-2" data-test="channel-health">
        <span class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('channelMonitorV2.modelProbe.channelHealth') }}
        </span>
        <ModelHealthBar
          :healthy="channelHealth.level"
          :success-rate="channelHealth.successRate"
          :window-label="t('channelMonitorV2.modelProbe.windowLabel')"
        />
        <span
          v-if="channelHealth.successRate === null"
          class="text-[11px] text-gray-400 dark:text-dark-400"
          data-test="channel-health-unknown"
        >
          {{ t('channelMonitorV2.modelProbe.notCollected') }}
        </span>
      </div>
    </div>

    <div class="overflow-x-auto">
      <table class="w-full min-w-[820px] text-left text-sm">
        <thead>
          <tr class="text-xs uppercase tracking-wide text-gray-500 dark:text-gray-400">
            <th class="py-2 pr-3 font-medium">{{ t('channelMonitorV2.modelProbe.colModel') }}</th>
            <th class="py-2 pr-3 font-medium">{{ t('channelMonitorV2.modelProbe.colStatus') }}</th>
            <th class="py-2 pr-3 font-medium">{{ t('channelMonitorV2.modelProbe.colSuccessRate') }}</th>
            <th class="py-2 pr-3 font-medium">{{ t('channelMonitorV2.modelProbe.colLatency') }}</th>
            <th class="py-2 pr-3 font-medium">{{ t('channelMonitorV2.modelProbe.colSource') }}</th>
            <!--
              广场健康度开关（2026-12-10 主人：「每个模型加一个开关，这个打开之后就会打开该渠道的
              监控记录，也就是在模型广场里会在对应的卡片里显示健康度」）。
              打开 = 这个模型的名字进 channel_monitors.plaza_health_models，广场卡片才会画健康条。
            -->
            <th class="py-2 pr-3 font-medium">
              <span class="inline-flex items-center gap-1">
                {{ t('channelMonitorV2.modelProbe.colPlazaHealth') }}
                <HelpTooltip :content="t('channelMonitorV2.modelProbe.plazaHealthHint')">
                  <Icon name="questionCircle" size="sm" class="text-gray-400 dark:text-dark-500" />
                </HelpTooltip>
              </span>
            </th>
            <th class="py-2 font-medium">{{ t('channelMonitorV2.modelProbe.colActions') }}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
          <tr v-for="row in rows" :key="row.model" class="hover:bg-gray-50 dark:hover:bg-dark-800">
            <td class="py-2 pr-3 font-mono text-xs text-gray-900 dark:text-gray-100">{{ row.model }}</td>
            <!-- 检测结果：最近一次探活的状态徽章（正常 / 降级 / 失败 / 未采集） -->
            <td class="py-2 pr-3">
              <span
                class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium"
                :class="statusBadgeClass(row.health.status)"
              >
                {{ row.health.status ? statusLabel(row.health.status) : t('channelMonitorV2.modelProbe.notCollected') }}
              </span>
            </td>
            <!--
              成功率紧跟检测结果：先看这次通没通，紧接着看窗口内的成功率。
              没有样本时显示「未采集」而不是 0.0% —— 0.0% 会被读成「这个模型全挂了」。
            -->
            <td
              class="py-2 pr-3 tabular-nums text-gray-900 dark:text-gray-100"
              :data-test="`success-rate-${row.model}`"
            >
              {{ formatSuccessRate(row.health) }}
            </td>
            <td class="py-2 pr-3 tabular-nums text-gray-900 dark:text-gray-100">
              {{ formatLatency(row.health.latency_ms) }}
            </td>
            <td class="py-2 pr-3">
              <span
                class="inline-flex items-center rounded-md px-2 py-0.5 text-[11px] font-medium"
                :class="row.custom
                  ? 'bg-violet-50 text-violet-700 dark:bg-violet-900/30 dark:text-violet-300'
                  : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'"
                :data-test="`probe-source-${row.model}`"
              >
                {{ row.custom
                  ? t('channelMonitorV2.modelProbe.sourceCustom')
                  : t('channelMonitorV2.modelProbe.sourceChannel') }}
              </span>
            </td>
            <td class="py-2 pr-3">
              <!-- 外面套一层带 data-test 的 span：Toggle 是个 button，测试要按模型名定位它 -->
              <span :data-test="`plaza-health-${row.model}`">
                <Toggle
                  :model-value="plazaHealthSet.has(row.model)"
                  @update:model-value="(next: boolean) => emit('toggle-plaza-health', { model: row.model, enabled: next })"
                />
              </span>
            </td>
            <td class="py-2">
              <!--
                只有一个入口：「设置探针」。改名和删除都搬进了那个弹窗里
                （2026-11-26 主人：「直接在设置探针的界面里去加一个不就行了」），
                一屏两个按钮容易点错，而且改名和改探针本来就是同一次保存。
              -->
              <button
                type="button"
                class="btn btn-secondary btn-sm whitespace-nowrap"
                :data-test="`set-probe-${row.model}`"
                @click="emit('set-probe', row.model)"
              >
                {{ t('channelMonitorV2.modelProbe.setProbe') }}
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <p v-if="missingHealth" class="mt-2 text-xs text-gray-500 dark:text-gray-400">
      {{ t('channelMonitorV2.modelProbe.missingHealth') }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Toggle from '@/components/common/Toggle.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Icon from '@/components/icons/Icon.vue'
import type { ChannelMonitor, ModelHealthItem } from '@/api/admin/channelMonitor'
import { useChannelMonitorFormat } from '@/composables/useChannelMonitorFormat'
// 健康条统一用 channel 目录下那一个：同一套界面只能有一种绿，
// 而且它以后要原样移植到模型广场的模型价格卡上（主人指定放在价格上方）。
import ModelHealthBar from '@/components/admin/channel/ModelHealthBar.vue'
// 渠道级聚合（按样本数加权）+ 四档判定都在 modelProbePayload.ts，纯函数，单测够得着。
import { hasProbeSamples, toChannelHealthBarModel } from './modelProbePayload'

const props = defineProps<{
  monitor: ChannelMonitor
}>()

const emit = defineEmits<{
  (e: 'set-probe', model: string): void
  /** 打开 / 关闭「在模型广场显示这个模型的健康度」 */
  (e: 'toggle-plaza-health', payload: { model: string; enabled: boolean }): void
}>()

const { t } = useI18n()
const { statusLabel, statusBadgeClass, formatLatency } = useChannelMonitorFormat()

interface Row {
  model: string
  health: ModelHealthItem
  custom: boolean
}

/** 没采集过数据的模型用这份兜底，保证表格行数完整、不出现残缺行。 */
function emptyHealth(model: string): ModelHealthItem {
  return {
    model,
    status: '',
    latency_ms: null,
    success_rate: null,
    sample_count: 0,
    last_checked_at: null,
    probe_source: 'channel',
  }
}

// 模型清单来源：新接口的 model_health 优先；没有就退回到「主模型 + extra_models」
// 这两个老字段 —— 这样后端字段还没上线时，列表照样能渲染出正确的模型行（优雅降级）。
const rows = computed<Row[]>(() => {
  const health = props.monitor.model_health ?? []
  const customModels = new Set(
    (props.monitor.model_probes ?? []).filter((p) => !p.follow_channel).map((p) => p.model),
  )
  if (health.length > 0) {
    return health.map((h) => ({
      model: h.model,
      health: h,
      custom: h.probe_source ? h.probe_source === 'custom' : customModels.has(h.model),
    }))
  }
  const legacy = [props.monitor.primary_model, ...(props.monitor.extra_models ?? [])]
    .filter((m) => m && m !== 'quota')
  const byModel = new Map(
    (props.monitor.extra_models_status ?? []).map((s) => [s.model, s]),
  )
  return legacy.map((model) => {
    const s = byModel.get(model)
    return {
      model,
      health: s
        ? { ...emptyHealth(model), status: s.status, latency_ms: s.latency_ms }
        : emptyHealth(model),
      custom: customModels.has(model),
    }
  })
})

/**
 * 已经打开「广场健康度」的模型集合。
 *
 * 为什么用 Set 而不是每行 `includes()` 一遍：一行一次线性查找，14 个模型也不算事，
 * 但模板里每帧都要重算 —— 集合只算一次，模板里就是 O(1)。
 * 后端老响应没有这个字段时按空集合处理（= 全部关着），与后端默认一致。
 */
const plazaHealthSet = computed(() => new Set(props.monitor.plaza_health_models ?? []))

// 渠道健康条的数据：整条渠道聚合一次，不再逐行画条。
const channelHealth = computed(() => toChannelHealthBarModel(rows.value.map((row) => row.health)))

// 完全没有健康数据时给一句提示，免得用户以为「数据丢了」。
const missingHealth = computed(() => (props.monitor.model_health ?? []).length === 0)

/**
 * 成功率单元格：有样本就给 98.7% 这种数字，没样本写「未采集」。
 *
 * 为什么不能直接看 success_rate：后端对「从没探过」的模型回的是 0，不是 null，
 * 照原样 toFixed(1) 就印出「0.0%」—— 主人会读成「这个模型全挂了」。
 * 所以以样本数为准（hasProbeSamples 和健康条、渠道聚合用的是同一套判定）。
 */
function formatSuccessRate(health: ModelHealthItem): string {
  if (!hasProbeSamples(health)) {
    return t('channelMonitorV2.modelProbe.notCollected')
  }
  return `${health.success_rate.toFixed(1)}%`
}
</script>
