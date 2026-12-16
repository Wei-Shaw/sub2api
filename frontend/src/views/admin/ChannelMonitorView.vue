<template>
  <AppLayout>
    <div class="w-full min-w-0 space-y-6 pb-8">
      <header
        class="page-header mb-0 rounded-3xl bg-white p-5 shadow-sm ring-1 ring-gray-900/5 dark:bg-dark-800 dark:ring-dark-700 sm:p-6"
      >
        <h1 class="page-title flex items-center gap-2 text-xl font-black text-gray-900 dark:text-white">
          <span class="inline-flex h-8 w-8 items-center justify-center rounded-xl bg-blue-50 text-blue-500 dark:bg-blue-900/30 dark:text-blue-400">
            <Icon name="chart" size="sm" />
          </span>
          {{ t('admin.channelMonitor.title') }}
        </h1>
        <p class="page-description mt-1.5 text-xs text-gray-500 dark:text-gray-400">
          {{
            isV1Mode
              ? t('channelMonitorV2.admin.descriptionV1')
              : t('channelMonitorV2.admin.descriptionV2')
          }}
        </p>
        <div class="mt-4 border-t border-gray-100 pt-4 dark:border-dark-700">
          <div
            class="tabs inline-flex w-full max-w-xl flex-wrap sm:w-auto"
            role="tablist"
            :aria-label="t('channelMonitorV2.admin.tabAria')"
          >
            <button
              type="button"
              role="tab"
              class="tab flex-1 sm:flex-none"
              :class="adminMonitorTab === 'v2' ? 'tab-active' : ''"
              :aria-selected="adminMonitorTab === 'v2'"
              @click="adminMonitorTab = 'v2'"
            >
              {{ t('channelMonitorV2.admin.tabV2') }}
            </button>
            <button
              type="button"
              role="tab"
              class="tab flex-1 sm:flex-none"
              :class="adminMonitorTab === 'legacy' ? 'tab-active' : ''"
              :aria-selected="adminMonitorTab === 'legacy'"
              @click="adminMonitorTab = 'legacy'"
            >
              {{ isV1Mode ? t('channelMonitorV2.admin.tabV1Active') : t('channelMonitorV2.admin.tabV1History') }}
            </button>
          </div>
        </div>
      </header>

      <MonitorSettingsPanel v-if="adminMonitorTab === 'v2'" />

      <template v-else>
      <!-- V1 主动探测调优：并发 / 超时 / 连接保活，改完约 60 秒内自动生效 -->
      <MonitorTuningPanel />

      <TablePageLayout>
      <template #filters>
        <MonitorFiltersBar
          v-model:search="searchQuery"
          v-model:provider="providerFilter"
          v-model:enabled="enabledFilter"
          :loading="loading"
          @reload="reload"
          @create="openCreateDialog"
          @manage-templates="showTemplateManager = true"
          @search-input="handleSearch"
        />
      </template>

      <!--
        这一页的渠道表格为什么不用公共 DataTable：DataTable 桌面端带虚拟滚动（useVirtualizer），
        它只把当前视口内的行渲染出来，所以「展开行」没法插在某一行的正下方；
        而主人点开 Claude 时看到的模型表格，正好卡在 Claude 和 deepseek 中间。
        DataTable 是全局共用组件（几十个页面在用），不值得为这一页去改它，
        所以这里自己写一张普通表格：本页一页最多 20 条，不需要虚拟滚动。
        另一个好处：<tbody> 里可以给每一行再跟一个 <tr> 专门放展开内容，
        展开的模型表格就一定紧贴在被点的那一行下面。

        注意必须包在 <template #table>（具名插槽）里：TablePageLayout 只渲染它自己的
        filters / table / pagination 三个具名插槽，内容放成默认插槽的话一个都不显示
        （浏览器里就是一张空白卡片）。
      -->

      <template #table>
      <div class="table-wrapper">
        <table class="w-full min-w-[960px] text-sm">
          <thead>
            <!--
              sticky top-0 让表头在表体很长时仍然可见；必须带不透明底色（!bg-white 压过
              TablePageLayout 里那条半透明表头样式），否则滚动时行文字会从表头底下透出来。
            -->
            <tr>
              <th
                v-for="column in headers"
                :key="column.key"
                scope="col"
                class="sticky top-0 z-10 !bg-white px-5 py-4 text-left text-xs font-medium uppercase tracking-wider text-gray-500 dark:!bg-dark-900 dark:text-dark-400"
              >
                {{ column.label }}
              </th>
            </tr>
          </thead>

          <tbody class="divide-y divide-gray-100 dark:divide-dark-800">
            <!-- 加载态：列数固定 8，直接铺骨架行，不再为了骨架去解析表头 -->
            <template v-if="loading">
              <tr v-for="i in 5" :key="`skeleton-${i}`">
                <td v-for="j in 8" :key="`skeleton-cell-${j}`" class="px-5 py-4">
                  <div class="h-4 w-3/4 animate-pulse rounded bg-gray-200 dark:bg-dark-700"></div>
                </td>
              </tr>
            </template>

            <!-- 空态：沿用公共 EmptyState，和别的后台页长得一样 -->
            <tr v-else-if="monitors.length === 0">
              <td :colspan="headers.length" class="px-5 py-12 text-center">
                <EmptyState
                  :title="t('admin.channelMonitor.noMonitorsYet')"
                  :description="t('admin.channelMonitor.createFirstMonitor')"
                  :action-text="t('admin.channelMonitor.createButton')"
                  @action="openCreateDialog"
                />
              </td>
            </tr>

            <template v-else>
              <!-- 一条监控 = 两行：数据行 + （展开时）紧跟其后的探针面板行 -->
              <template v-for="row in monitors" :key="row.id">
                <tr
                  :data-test="`monitor-row-${row.id}`"
                  class="hover:bg-gray-50 dark:hover:bg-dark-800"
                >
                  <td class="px-5 py-4 text-sm">
                    <div class="flex items-center gap-1.5">
                      <span class="font-medium text-gray-900 dark:text-white">{{ row.name }}</span>
                      <HelpTooltip v-if="row.api_key_decrypt_failed" :content="t('admin.channelMonitor.apiKeyDecryptFailed')">
                        <Icon name="exclamationTriangle" size="sm" class="text-red-500" />
                      </HelpTooltip>
                    </div>
                  </td>

                  <!-- provider-cell 这个类名是既有单测（ChannelMonitorView.checkModeBadge）用来定位的，别删 -->
                  <td class="provider-cell px-5 py-4 text-sm">
                    <div class="flex flex-wrap items-center gap-1">
                      <span class="inline-flex items-center rounded-md px-2 py-0.5 text-xs font-medium" :class="providerBadgeClass(row.provider)">
                        {{ providerLabel(row.provider) }}
                      </span>
                      <!-- 三种检测模式并列展示，quota 系配额数据源与纯探活一眼可分 -->
                      <span class="inline-flex items-center rounded-md px-2 py-0.5 text-xs font-medium" :class="checkModeBadgeClass(row.check_mode)">
                        {{ checkModeLabel(row.check_mode) }}
                      </span>
                    </div>
                  </td>

                  <td class="px-5 py-4 text-sm">
                    <MonitorPrimaryModelCell :row="row" />
                  </td>

                  <td class="px-5 py-4 text-sm text-gray-900 dark:text-gray-100">
                    {{ formatAvailability(row) }}
                  </td>

                  <td class="px-5 py-4 text-sm text-gray-900 dark:text-gray-100">
                    {{ formatLatency(row.primary_latency_ms) }}
                  </td>

                  <td class="px-5 py-4 text-sm">
                    <Toggle :modelValue="row.enabled" @update:modelValue="toggleEnabled(row)" />
                  </td>

                  <td class="px-5 py-4 text-sm">
                    <button
                      type="button"
                      class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium text-primary-600 hover:bg-primary-50 dark:text-primary-300 dark:hover:bg-primary-900/30"
                      :aria-expanded="expandedMonitorId === row.id"
                      :aria-label="expandedMonitorId === row.id
                        ? t('channelMonitorV2.modelProbe.collapse')
                        : t('channelMonitorV2.modelProbe.expand')"
                      :data-test="`toggle-probe-${row.id}`"
                      @click="toggleProbePanel(row)"
                    >
                      <svg
                        class="h-3.5 w-3.5 transition-transform"
                        :class="expandedMonitorId === row.id ? 'rotate-90' : ''"
                        viewBox="0 0 20 20"
                        fill="currentColor"
                        aria-hidden="true"
                      >
                        <path d="M7 4l6 6-6 6V4z" />
                      </svg>
                      {{ t('channelMonitorV2.modelProbe.colModel') }}
                    </button>
                  </td>

                  <td class="px-5 py-4 text-sm">
                    <MonitorActionsCell
                      :row="row"
                      :running="runningId === row.id"
                      :duplicating="duplicatingIds.has(row.id)"
                      :clearing="clearingId === row.id"
                      @run="handleRunNow"
                      @duplicate="handleDuplicate"
                      @edit="openEditDialog"
                      @clear="handleClear"
                      @delete="handleDelete"
                    />
                  </td>
                </tr>

                <!--
                  展开行：colspan 吃掉整张表的列数，所以渲染出来就是「这一行下面」的一块内容。
                  同一时间只展开一个（expandedMonitorId 只存一个 id）。
                -->
                <tr v-if="expandedMonitorId === row.id && expandedMonitor" data-test="probe-panel-row">
                  <td :colspan="headers.length" class="px-5 pb-5 pt-0">
                    <div data-test="probe-panel-host">
                      <MonitorModelProbePanel
                        :monitor="expandedMonitor"
                        @set-probe="openProbeDialog(expandedMonitor!, $event)"
                        @toggle-plaza-health="handleTogglePlazaHealth(expandedMonitor!, $event)"
                      />
                    </div>
                  </td>
                </tr>
              </template>
            </template>
          </tbody>
        </table>
      </div>
      </template>

      <template #pagination>
        <Pagination
          v-if="pagination.total > 0"
          :page="pagination.page"
          :total="pagination.total"
          :page-size="pagination.page_size"
          @update:page="onPageChange"
          @update:pageSize="onPageSizeChange"
        />
      </template>
      </TablePageLayout>
      </template>
    </div>

    <MonitorFormDialog
      :show="showDialog"
      :monitor="editing"
      @close="closeDialog"
      @saved="reload"
    />

    <MonitorTemplateManagerDialog
      :show="showTemplateManager"
      @close="showTemplateManager = false"
      @updated="reload"
    />

    <!-- 每模型探针设置弹窗；保存时整份覆盖 model_probes -->
    <MonitorModelProbeDialog
      :show="showProbeDialog"
      :monitor="probeTarget"
      :model="probeModel"
      :saving="probeSaving"
      :error-message="probeError"
      @close="closeProbeDialog"
      @save="(payload) => handleSaveProbe(payload.probes, payload.nextModel)"
      @remove="handleRemoveModel"
    />

    <MonitorRunResultDialog
      :show="showRunResult"
      :results="runResults"
      @close="showRunResult = false"
    />

    <ConfirmDialog
      :show="showDeleteDialog"
      :title="t('common.delete')"
      :message="deleteConfirmMessage"
      :confirm-text="t('common.delete')"
      :cancel-text="t('common.cancel')"
      :danger="true"
      @confirm="confirmDelete"
      @cancel="showDeleteDialog = false"
    />

    <!-- 清除数据：只删该渠道的监控数据（探测明细 + 每日汇总），监控配置本身保留 -->
    <ConfirmDialog
      :show="showClearDialog"
      :title="t('admin.channelMonitor.clearData')"
      :message="clearConfirmMessage"
      :confirm-text="t('admin.channelMonitor.clearDataConfirmButton')"
      :cancel-text="t('common.cancel')"
      :danger="true"
      @confirm="confirmClear"
      @cancel="showClearDialog = false"
    />
  </AppLayout>
</template>

<script setup lang="ts">
import { ref, reactive, computed, onMounted, onUnmounted, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import { adminAPI } from '@/api/admin'
import type {
  ChannelMonitor,
  CheckResult,
  ListParams,
  Provider,
} from '@/api/admin/channelMonitor'
import AppLayout from '@/components/layout/AppLayout.vue'
import TablePageLayout from '@/components/layout/TablePageLayout.vue'
import Pagination from '@/components/common/Pagination.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import Icon from '@/components/icons/Icon.vue'
import Toggle from '@/components/common/Toggle.vue'
import MonitorFiltersBar from '@/components/admin/monitor/MonitorFiltersBar.vue'
import MonitorFormDialog from '@/components/admin/monitor/MonitorFormDialog.vue'
import MonitorTemplateManagerDialog from '@/components/admin/monitor/MonitorTemplateManagerDialog.vue'
import MonitorRunResultDialog from '@/components/admin/monitor/MonitorRunResultDialog.vue'
import MonitorPrimaryModelCell from '@/components/admin/monitor/MonitorPrimaryModelCell.vue'
import MonitorActionsCell from '@/components/admin/monitor/MonitorActionsCell.vue'
import MonitorModelProbePanel from '@/components/admin/monitor/MonitorModelProbePanel.vue'
import MonitorModelProbeDialog from '@/components/admin/monitor/MonitorModelProbeDialog.vue'
// 改名 / 删模型的请求体都是纯函数算的（改主模型 / 改扩展模型 / 探针同步），有单测兜着。
import {
  buildDeleteModelPayload,
  buildRenameModelPayload,
} from '@/components/admin/monitor/modelProbePayload'
import type { ModelProbePayload } from '@/api/admin/channelMonitor'
import { demoListChannelMonitors, isChannelMonitorDemo } from '@/features/channel-monitor-demo/mock'
import { getPersistedPageSize } from '@/composables/usePersistedPageSize'
import { useChannelMonitorFormat } from '@/composables/useChannelMonitorFormat'
import MonitorSettingsPanel from '@/features/channel-monitor-v2/MonitorSettingsPanel.vue'
import MonitorTuningPanel from '@/components/admin/monitor/MonitorTuningPanel.vue'
import { isChannelMonitorV1Mode } from '@/utils/featureFlags'

const { t } = useI18n()
const appStore = useAppStore()
const isV1Mode = computed(() => isChannelMonitorV1Mode())
const adminMonitorTab = ref<'v2' | 'legacy'>(isChannelMonitorV1Mode() ? 'legacy' : 'v2')
const {
  providerLabel,
  providerBadgeClass,
  checkModeLabel,
  checkModeBadgeClass,
  formatLatency,
  formatAvailability,
} = useChannelMonitorFormat()

const monitors = ref<ChannelMonitor[]>([])
const loading = ref(false)
const runningId = ref<number | null>(null)
const searchQuery = ref('')
const providerFilter = ref<Provider | ''>('')
const enabledFilter = ref<'' | 'true' | 'false'>('')
const pagination = reactive({ page: 1, page_size: getPersistedPageSize(), total: 0 })

const showDialog = ref(false)
const showTemplateManager = ref(false)
const editing = ref<ChannelMonitor | null>(null)
const showDeleteDialog = ref(false)
const deleting = ref<ChannelMonitor | null>(null)
const showRunResult = ref(false)
const runResults = ref<CheckResult[]>([])
const duplicatingIds = reactive(new Set<number>())
const showClearDialog = ref(false)
const clearingTarget = ref<ChannelMonitor | null>(null)
const clearingId = ref<number | null>(null)

// --- 每模型探针 ---
// 演示模式：URL 带 ?demo=1 就读 mock，不碰真实接口（生产环境不带这个参数）。
const isDemo = isChannelMonitorDemo()
// 当前展开的渠道（同一时间只展开一个，避免页面被一堆表格撑长）。
const expandedMonitorId = ref<number | null>(null)
const showProbeDialog = ref(false)
const probeTarget = ref<ChannelMonitor | null>(null)
const probeModel = ref('')
const probeSaving = ref(false)
const probeError = ref('')



let abortController: AbortController | null = null
let searchTimeout: ReturnType<typeof setTimeout> | null = null

// 表头定义：文案沿用 i18n 里原来的 key（一个都没改），列顺序也保持原样，
// 免得和主人的截图对不上。key 只用来当 v-for 的 key。
const headers = computed(() => [
  { key: 'name', label: t('admin.channelMonitor.columns.name'), sortable: false },
  { key: 'provider', label: t('admin.channelMonitor.columns.provider'), sortable: false },
  { key: 'primary_model', label: t('admin.channelMonitor.columns.primaryModel'), sortable: false },
  { key: 'availability_7d', label: t('admin.channelMonitor.columns.availability7d'), sortable: false },
  { key: 'latency', label: t('admin.channelMonitor.columns.latency'), sortable: false },
  { key: 'enabled', label: t('admin.channelMonitor.columns.enabled'), sortable: false },
  { key: 'model_probe', label: t('channelMonitorV2.modelProbe.colModel'), sortable: false },
  { key: 'actions', label: t('admin.channelMonitor.columns.actions') },
])

/** 当前展开的那个渠道（找不到 = 没展开）。 */
const expandedMonitor = computed<ChannelMonitor | null>(() => {
  if (expandedMonitorId.value === null) return null
  return monitors.value.find((m) => m.id === expandedMonitorId.value) ?? null
})

function toggleProbePanel(row: ChannelMonitor) {
  expandedMonitorId.value = expandedMonitorId.value === row.id ? null : row.id
}

function openProbeDialog(monitor: ChannelMonitor, model: string) {
  probeTarget.value = monitor
  probeModel.value = model
  probeError.value = ''
  showProbeDialog.value = true
}

function closeProbeDialog() {
  showProbeDialog.value = false
  probeError.value = ''
}

/**
 * 保存某个模型的探针（**改名也在这条路上**，2026-11-26 主人要求两件事合成一次保存）。
 *
 * 一次 PUT 同时提交：模型清单里的新名字 + 这个模型的探针。
 * 为什么要合并：分开两次请求的话，中间失败会留下「名字改了、探针还是旧的」的半成品状态；
 * 而且 model_probes 是整份覆盖，合并成一单反而更不容易互相抹掉。
 * 请求体本身由纯函数算（buildRenameModelPayload / buildModelProbesPayload），这里只发请求 + 刷新。
 */
async function handleSaveProbe(payload: ModelProbePayload[], nextModel?: string) {
  const target = probeTarget.value
  if (!target || probeSaving.value) return
  probeSaving.value = true
  probeError.value = ''
  try {
    if (isDemo) {
      // 演示模式不写库：只更新内存里的这一行，让主人看得到效果。
      target.model_probes = payload.map((item) => ({
        model: item.model,
        provider: item.provider,
        endpoint: item.endpoint,
        api_key_masked: item.api_key ? 'sk-demo-****-new' : undefined,
        follow_channel: item.follow_channel,
      }))
      appStore.showSuccess(t('channelMonitorV2.modelProbe.saveSuccess'))
    } else {
      const current = probeModel.value
      const wanted = (nextModel ?? current).trim()
      const combined: Record<string, unknown> = { model_probes: payload.filter(Boolean) }

      if (wanted !== current) {
        const renamed = buildRenameModelPayload(target, current, wanted)
        if (!renamed.ok) {
          probeError.value =
            renamed.reason === 'duplicate'
              ? t('channelMonitorV2.modelProbe.renameDuplicate')
              : renamed.reason === 'empty'
                ? t('channelMonitorV2.modelProbe.renameEmpty')
                : renamed.reason === 'same'
                  ? t('channelMonitorV2.modelProbe.renameSame')
                  : t('channelMonitorV2.modelProbe.renameMissing')
          return
        }
        Object.assign(combined, renamed.payload)
        // 探针数组里的那条还得跟着改成新名字，否则改名 + 改探针一起提交时会留下旧名字的探针行。
        combined.model_probes = payload.map((item) =>
          item.model === current ? { ...item, model: wanted } : item,
        )
      }

      await adminAPI.channelMonitor.update(target.id, combined)
      appStore.showSuccess(
        wanted !== current
          ? t('channelMonitorV2.modelProbe.renameSuccess')
          : t('channelMonitorV2.modelProbe.saveSuccess'),
      )
      await reload()
    }
    closeProbeDialog()
  } catch (err: unknown) {
    // 错误留在弹窗里给用户改，不直接关窗（关掉就得重新填一遍 key）。
    probeError.value = extractApiErrorMessage(err, t('channelMonitorV2.modelProbe.saveFailed'))
  } finally {
    probeSaving.value = false
  }
}

/**
 * 从渠道里删掉一个模型（2026-11-26 主人：「我要怎么删除对应的模型呢」）。
 *
 * 规则全在纯函数 buildDeleteModelPayload 里：主模型不让删（后端 primary_model 必填），
 * 扩展模型删掉时把它的专属探针一起删（否则留下孤儿行，下次保存整条渠道会 400）。
 */
async function handleRemoveModel(model: string) {
  const target = probeTarget.value
  if (!target || probeSaving.value) return

  const built = buildDeleteModelPayload(target, model)
  if (!built.ok) {
    probeError.value =
      built.reason === 'primary'
        ? t('channelMonitorV2.modelProbe.deletePrimaryBlocked')
        : t('channelMonitorV2.modelProbe.deleteMissing')
    return
  }

  probeSaving.value = true
  probeError.value = ''
  try {
    if (isDemo) {
      target.extra_models = (target.extra_models ?? []).filter((m) => (m ?? '').trim() !== model)
    } else {
      await adminAPI.channelMonitor.update(target.id, built.payload)
      await reload()
    }
    appStore.showSuccess(t('channelMonitorV2.modelProbe.deleteSuccess'))
    closeProbeDialog()
  } catch (err: unknown) {
    probeError.value = extractApiErrorMessage(err, t('channelMonitorV2.modelProbe.deleteFailed'))
  } finally {
    probeSaving.value = false
  }
}

/**
 * 打开 / 关闭「这个模型在模型广场显示健康度」（2026-12-10 主人要求）。
 *
 * 一次 PATCH 发**整份白名单**（后端语义是整体替换）：先在本地算出下一份清单再提交，
 * 提交成功后服务器回的那份才是准的 —— 所以这里不做「先改本地再回滚」的花活，
 * 直接等接口回来用返回值覆盖那一行；失败就提示，开关自然弹回原位。
 *
 * 为什么不在弹窗里攒着一起保存：主人点的是「开关」，期待的是「点完立刻生效」，
 * 而不是「先点保存」。这个字段只影响广场展示，不存在和探针一起保存的一致性问题。
 */
async function handleTogglePlazaHealth(
  monitor: ChannelMonitor,
  payload: { model: string; enabled: boolean },
) {
  const current = monitor.plaza_health_models ?? []
  const next = payload.enabled
    ? Array.from(new Set([...current, payload.model]))
    : current.filter((name) => name !== payload.model)
  try {
    const updated = await adminAPI.channelMonitor.update(monitor.id, {
      plaza_health_models: next,
    })
    // 用后端返回的清单覆盖本地那一行（它已经做过「只保留渠道里真的有的模型」的裁剪）。
    monitor.plaza_health_models = updated.plaza_health_models ?? next
  } catch (err: unknown) {
    appStore.showError(
      extractApiErrorMessage(err, t('channelMonitorV2.modelProbe.plazaHealthToggleFailed')),
    )
  }
}

const deleteConfirmMessage = computed(() => {
  const name = deleting.value?.name || ''
  return t('admin.channelMonitor.deleteConfirm', { name })
})

const clearConfirmMessage = computed(() => {
  const name = clearingTarget.value?.name || ''
  return t('admin.channelMonitor.clearDataConfirm', { name })
})

async function reload() {
  if (abortController) abortController.abort()
  const ctrl = new AbortController()
  abortController = ctrl
  loading.value = true
  try {
    // 演示模式：完全不发请求，直接喂 mock，保证「没有后端也能看效果」。
    if (isDemo) {
      const demo = demoListChannelMonitors({
        page: pagination.page,
        page_size: pagination.page_size,
        provider: providerFilter.value || undefined,
        search: searchQuery.value,
      })
      monitors.value = demo.items
      pagination.total = demo.total
      return
    }
    const params: ListParams = {
      page: pagination.page,
      page_size: pagination.page_size,
    }
    if (providerFilter.value) params.provider = providerFilter.value
    if (enabledFilter.value === 'true') params.enabled = true
    if (enabledFilter.value === 'false') params.enabled = false
    if (searchQuery.value.trim()) params.search = searchQuery.value.trim()

    const res = await adminAPI.channelMonitor.list(params, { signal: ctrl.signal })
    if (ctrl.signal.aborted || abortController !== ctrl) return
    monitors.value = res.items || []
    pagination.total = res.total
  } catch (err: unknown) {
    const e = err as { name?: string; code?: string }
    if (e?.name === 'AbortError' || e?.code === 'ERR_CANCELED') return
    appStore.showError(extractApiErrorMessage(err, t('admin.channelMonitor.loadError')))
  } finally {
    if (abortController === ctrl) {
      loading.value = false
      abortController = null
    }
  }
}

function handleSearch() {
  if (searchTimeout) clearTimeout(searchTimeout)
  searchTimeout = setTimeout(() => {
    pagination.page = 1
    reload()
  }, 300)
}

function onPageChange(page: number) {
  pagination.page = page
  reload()
}

function onPageSizeChange(size: number) {
  pagination.page_size = size
  pagination.page = 1
  reload()
}

function openCreateDialog() {
  editing.value = null
  showDialog.value = true
}

function openEditDialog(row: ChannelMonitor) {
  editing.value = row
  showDialog.value = true
}

function closeDialog() {
  showDialog.value = false
  editing.value = null
}

async function toggleEnabled(row: ChannelMonitor) {
  const next = !row.enabled
  try {
    await adminAPI.channelMonitor.update(row.id, { enabled: next })
    row.enabled = next
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  }
}

async function handleRunNow(row: ChannelMonitor) {
  if (!isV1Mode.value) {
    appStore.showError(t('admin.channelMonitor.runFailed'))
    return
  }
  if (runningId.value != null) return
  runningId.value = row.id
  try {
    const res = await adminAPI.channelMonitor.runNow(row.id)
    runResults.value = res.results || []
    showRunResult.value = true
    appStore.showSuccess(t('admin.channelMonitor.runSuccess'))
    // Refresh row to get latest status from backend
    void reload()
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('admin.channelMonitor.runFailed')))
  } finally {
    runningId.value = null
  }
}

function handleClear(row: ChannelMonitor) {
  clearingTarget.value = row
  showClearDialog.value = true
}

async function confirmClear() {
  const row = clearingTarget.value
  showClearDialog.value = false
  if (!row || clearingId.value != null) return
  clearingId.value = row.id
  try {
    const res = await adminAPI.channelMonitor.clearHistory(row.id)
    appStore.showSuccess(
      t('admin.channelMonitor.clearDataSuccess', {
        history: res.deleted_history,
        rollups: res.deleted_rollups,
      }),
    )
    // 清空后可用率/延迟会归零，回读一次列表才能看到真实的新状态
    await reload()
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('admin.channelMonitor.clearDataFailed')))
  } finally {
    clearingId.value = null
    clearingTarget.value = null
  }
}

async function handleDuplicate(row: ChannelMonitor) {
  if (row.api_key_decrypt_failed) {
    appStore.showError(t('admin.channelMonitor.duplicateKeyUnavailable'))
    return
  }
  if (duplicatingIds.has(row.id)) return

  duplicatingIds.add(row.id)
  try {
    const duplicate = await adminAPI.channelMonitor.duplicate(row.id)
    appStore.showSuccess(t('admin.channelMonitor.duplicateSuccess', { name: duplicate.name }))
    await reload()
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('admin.channelMonitor.duplicateFailed')))
  } finally {
    duplicatingIds.delete(row.id)
  }
}

function handleDelete(row: ChannelMonitor) {
  deleting.value = row
  showDeleteDialog.value = true
}

async function confirmDelete() {
  if (!deleting.value) return
  try {
    await adminAPI.channelMonitor.del(deleting.value.id)
    appStore.showSuccess(t('admin.channelMonitor.deleteSuccess'))
    showDeleteDialog.value = false
    deleting.value = null
    reload()
  } catch (err: unknown) {
    appStore.showError(extractApiErrorMessage(err, t('common.error')))
  }
}

watch(adminMonitorTab, (tab) => {
  if (tab === 'legacy' && monitors.value.length === 0) void reload()
})
onMounted(() => {
  if (adminMonitorTab.value === 'legacy') void reload()
})
onUnmounted(() => {
  if (searchTimeout) clearTimeout(searchTimeout)
  abortController?.abort()
})

</script>

<style scoped>
/*
  为什么这里要写 :deep(.table-wrapper)：外层的 TablePageLayout 把它的直接子元素
  写死了 flex-1 + overflow-y-auto，而我这张表是普通文档流（没有虚拟滚动），
  会被 flex 压到布局高度，下半截就看不见。改成块级 + 视口高度上限：
  表短的时候按内容撑开，表长的时候整张表一起滚（表头 sticky 跟着走）。
*/
:deep(.table-wrapper) {
  @apply block max-h-[70vh] overflow-auto;
}

:deep(.table-wrapper table) {
  @apply w-full;
  min-width: max-content;
}
</style>