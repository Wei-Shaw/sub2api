<template>
  <!--
    「绑定分组」下面的每模型一行。

    为什么单独抽成一个组件：MonitorFormDialog.vue 已经 959 行，把这块塞进去会把它撑到
    1200+，以后谁都改不动；而且「哪一行展开了、这一行的草稿改了没」这套状态单独放着，
    才好写单测（payload 拼错一次就可能抹掉别人已配好的探针）。
  -->
  <div class="rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-test="group-model-probe-list">
    <p v-if="groupId === null" class="text-xs text-gray-400" data-test="group-model-pick">
      {{ t('channelMonitorV2.modelProbeGroup.pickGroup') }}
    </p>

    <template v-else>
      <div class="flex flex-wrap items-center justify-between gap-2">
        <span class="text-xs font-medium text-gray-700 dark:text-gray-300">
          {{ t('channelMonitorV2.modelProbeGroup.title') }}
        </span>
        <span class="text-xs text-gray-400">
          {{ t('channelMonitorV2.modelProbeGroup.count', { count: rows.length }) }}
        </span>
      </div>
      <p class="mt-1 text-xs text-gray-400">{{ t('channelMonitorV2.modelProbeGroup.hint') }}</p>

      <p v-if="loading" class="mt-2 text-xs text-gray-400">{{ t('common.loading') }}</p>
      <p v-else-if="rows.length === 0" class="mt-2 text-xs text-gray-400" data-test="group-model-empty">
        {{ t('channelMonitorV2.modelProbeGroup.empty') }}
      </p>

      <!--
        一个分组可能几十个模型：全部铺开能把弹窗撑到屏幕外，所以这里给固定高度滚动 +
        每行默认折叠，只有点开的那一行才出现三个输入框。
      -->
      <ul
        v-else
        class="mt-2 max-h-72 divide-y divide-gray-100 overflow-y-auto rounded-md border border-gray-100 dark:divide-dark-700 dark:border-dark-700"
      >
        <li v-for="row in rows" :key="row.model" :data-test="`group-model-${row.model}`">
          <div class="flex items-center gap-2 px-2 py-2">
            <button
              v-if="row.editable"
              type="button"
              class="shrink-0 rounded p-0.5 text-gray-400 hover:text-gray-600 dark:hover:text-gray-200"
              :data-test="`expand-${row.model}`"
              :aria-expanded="expanded[row.model] === true"
              :title="expanded[row.model]
                ? t('channelMonitorV2.modelProbeGroup.collapse')
                : t('channelMonitorV2.modelProbeGroup.expand')"
              @click="toggle(row.model)"
            >
              <Icon :name="expanded[row.model] ? 'chevronUp' : 'chevronDown'" size="xs" />
            </button>
            <span v-else class="w-3.5 shrink-0" />

            <span class="font-mono text-xs text-gray-900 dark:text-gray-100">{{ row.model }}</span>
            <span
              class="inline-flex items-center rounded-md px-1.5 py-0.5 text-[11px] font-medium"
              :class="isDedicated(row.model)
                ? 'bg-violet-50 text-violet-700 dark:bg-violet-900/30 dark:text-violet-300'
                : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300'"
              :data-test="`source-${row.model}`"
            >
              {{ isDedicated(row.model)
                ? t('channelMonitorV2.modelProbe.sourceCustom')
                : t('channelMonitorV2.modelProbe.sourceChannel') }}
            </span>
            <!-- 别的渠道的模型：只展示，写清楚它属于谁，免得主人在这里改半天发现没保存 -->
            <span
              v-if="!row.editable"
              class="ml-auto text-[11px] text-gray-400"
              :data-test="`other-channel-${row.model}`"
            >
              {{ t('channelMonitorV2.modelProbeGroup.otherChannel', { name: row.channelName }) }}
            </span>
          </div>

          <!-- 展开后的三个字段：与「设置探针」弹窗同一套语义（跟随渠道时整体置灰） -->
          <div
            v-if="row.editable && expanded[row.model] && drafts[row.model]"
            class="space-y-3 border-t border-gray-100 bg-gray-50/60 px-2 py-3 dark:border-dark-700 dark:bg-dark-800/40"
          >
            <label class="flex cursor-pointer items-start gap-2">
              <input
                v-model="drafts[row.model].followChannel"
                type="checkbox"
                :data-test="`follow-channel-${row.model}`"
                class="mt-0.5 h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500 dark:border-dark-600 dark:bg-dark-800"
              />
              <span class="space-y-0.5">
                <span class="block text-xs font-medium text-gray-900 dark:text-gray-100">
                  {{ t('channelMonitorV2.modelProbe.followChannel') }}
                </span>
                <span class="block text-[11px] text-gray-500 dark:text-gray-400">
                  {{ t('channelMonitorV2.modelProbe.followChannelHint') }}
                </span>
              </span>
            </label>

            <div class="space-y-1">
              <label class="block text-xs font-medium text-gray-700 dark:text-gray-300">
                {{ t('channelMonitorV2.modelProbe.provider') }}
              </label>
              <select
                v-model="drafts[row.model].provider"
                class="input w-full"
                :disabled="drafts[row.model].followChannel"
                :data-test="`provider-${row.model}`"
              >
                <option v-for="p in PROVIDERS" :key="p" :value="p">
                  {{ t(`monitorCommon.providers.${p}`) }}
                </option>
              </select>
            </div>

            <div class="space-y-1">
              <label class="block text-xs font-medium text-gray-700 dark:text-gray-300">
                {{ t('channelMonitorV2.modelProbe.endpoint') }}
              </label>
              <div class="flex gap-2">
                <input
                  v-model="drafts[row.model].endpoint"
                  type="url"
                  inputmode="url"
                  autocomplete="off"
                  spellcheck="false"
                  class="input flex-1 font-mono text-sm"
                  :disabled="drafts[row.model].followChannel"
                  :placeholder="drafts[row.model].followChannel
                    ? channelEndpoint
                    : t('channelMonitorV2.modelProbe.endpointPlaceholder')"
                  :data-test="`endpoint-${row.model}`"
                />
                <button
                  type="button"
                  class="btn btn-secondary shrink-0"
                  :disabled="drafts[row.model].followChannel || !officialEndpoint(row.model)"
                  :title="officialEndpoint(row.model) || t('channelMonitorV2.modelProbe.noOfficialEndpoint')"
                  :data-test="`use-official-${row.model}`"
                  @click="useOfficialEndpoint(row.model)"
                >
                  {{ t('channelMonitorV2.modelProbe.useOfficial') }}
                </button>
              </div>
            </div>

            <div class="space-y-1">
              <label class="block text-xs font-medium text-gray-700 dark:text-gray-300">
                {{ t('channelMonitorV2.modelProbe.apiKey') }}
              </label>
              <div class="flex gap-2">
                <input
                  v-model="drafts[row.model].apiKey"
                  :type="showKey[row.model] ? 'text' : 'password'"
                  autocomplete="new-password"
                  spellcheck="false"
                  class="input flex-1 font-mono text-sm"
                  :disabled="drafts[row.model].followChannel"
                  :placeholder="keyPlaceholder(row.model)"
                  :data-test="`api-key-${row.model}`"
                />
                <button
                  type="button"
                  class="btn btn-secondary shrink-0"
                  :disabled="drafts[row.model].followChannel"
                  :data-test="`toggle-key-visible-${row.model}`"
                  @click="toggleKeyVisible(row.model)"
                >
                  {{ showKey[row.model]
                    ? t('channelMonitorV2.modelProbe.hideKey')
                    : t('channelMonitorV2.modelProbe.showKey') }}
                </button>
              </div>
              <p
                v-if="!drafts[row.model].followChannel && maskedKey(row.model)"
                class="text-[11px] text-gray-500 dark:text-gray-400"
              >
                {{ t('channelMonitorV2.modelProbe.keySaved', { key: maskedKey(row.model) }) }}
              </p>
              <p
                v-if="rowError(row.model)"
                class="text-[11px] text-red-600 dark:text-red-400"
                :data-test="`row-error-${row.model}`"
              >
                {{ rowError(row.model) }}
              </p>
            </div>
          </div>
        </li>
      </ul>

      <p
        v-if="invalidModels.length > 0"
        class="mt-2 text-xs text-red-600 dark:text-red-400"
        data-test="group-model-invalid"
      >
        {{ t('channelMonitorV2.modelProbeGroup.invalidRow', { model: invalidModels[0] }) }}
      </p>
      <!-- TODO(后端)：等 model-health 接口把「分组下的模型清单」直接带出来（含平台与归属渠道），
           这里的「拉渠道列表 → 按 group_id 过滤 → 拆 primary_model/extra_models」就换成那一个接口。
           现在这么做只是为了在后端字段落地前先把界面跑通。 -->
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { ChannelMonitor, Provider } from '@/api/admin/channelMonitor'
import Icon from '@/components/icons/Icon.vue'
import { PROVIDERS, PROVIDER_DEFAULT_ENDPOINTS } from '@/constants/channelMonitor'
import { demoListChannelMonitors, isChannelMonitorDemo } from '@/features/channel-monitor-demo/mock'
import {
  buildModelProbesFromDrafts,
  changedProbeDrafts,
  collectGroupModelRows,
  type GroupModelRow,
  type ModelProbeGroupState,
  type ProbeDraft,
} from './modelProbePayload'

const props = withDefaults(defineProps<{
  /** 正在编辑的渠道监控；新建态是 null（这时只能拿表单里刚填的模型） */
  monitor: ChannelMonitor | null
  /** 表单里当前选中的「绑定分组」；null = 还没选，一行都不列 */
  groupId: number | null
  /** 本渠道自己要探的模型（新建态由父组件把表单里的主模型 + 扩展模型传进来） */
  ownModels: string[]
  /** 当前渠道显示用的名字（行里提示「属于哪个渠道」时用） */
  ownChannelName?: string
  /** 渠道自身的平台：某一行关掉「跟随渠道」时的默认平台 */
  defaultProvider?: Provider
}>(), {
  ownChannelName: '',
  defaultProvider: 'openai',
})

const emit = defineEmits<{
  /** 把「这次要保存的 model_probes」交给父组件；payload = null 表示别动它 */
  (e: 'probe-state', state: ModelProbeGroupState): void
}>()

const { t } = useI18n()

/** 分组里的渠道（接口一次拉 200 条：分组下的渠道不会多到需要翻页）。 */
const channels = ref<ChannelMonitor[]>([])
const loading = ref(false)
let loadSeq = 0

/** 展开了哪几行（默认全折叠：几十个模型全铺开会把弹窗撑爆）。 */
const expanded = reactive<Record<string, boolean>>({})
/** 每行的草稿（用户正在编辑的值）。 */
const drafts = reactive<Record<string, ProbeDraft>>({})
/** 每行进入弹窗时的原值，用来判断「这一行到底动过没有」。 */
const initialDrafts = reactive<Record<string, ProbeDraft>>({})
const showKey = reactive<Record<string, boolean>>({})

const channelEndpoint = computed(() => props.monitor?.endpoint ?? '')

/**
 * 演示模式（?demo=1）里那些渠道没有绑分组（group_id 全是 null），所以不过滤；
 * 否则主人点开分组看到的永远是空列表，新界面等于没做。
 */
const groupChannels = computed(() => {
  const groupId = props.groupId
  if (groupId === null) return []
  if (isChannelMonitorDemo()) return channels.value
  return channels.value.filter((channel) => channel.group_id === groupId)
})

const rows = computed<GroupModelRow[]>(() => {
  const list = collectGroupModelRows(
    groupChannels.value,
    props.monitor?.id ?? null,
    props.ownModels,
    props.ownChannelName,
  )
  // 演示模式（?demo=1）里那些渠道的 group_id 全是 null，按真实规则算下来「没有一行属于当前渠道」，
  // 于是整列都会显示「请到那个渠道里设置」—— 那样主人根本看不到展开后的三个输入框，演示等于白做。
  // 所以只在演示模式下把它们标成可编辑；真实数据下一行都不放宽，规则照旧（改错渠道比看不到更糟）。
  if (!isChannelMonitorDemo()) return list
  return list.map((row) => ({ ...row, editable: true }))
})

/** 该模型已存的专属 key（打码）；没有就是空串，用它判断「不填 key 行不行」。 */
function maskedKey(model: string): string {
  return props.monitor?.model_probes?.find((probe) => probe.model === model)?.api_key_masked ?? ''
}

/** 一行进入弹窗时的初始草稿：库里有专属探针就按它回填，否则跟随渠道。 */
function initialDraftFor(model: string): ProbeDraft {
  const probe = props.monitor?.model_probes?.find((item) => item.model === model)
  return {
    followChannel: probe ? probe.follow_channel : true,
    provider: probe?.provider ?? props.defaultProvider,
    endpoint: probe?.endpoint ?? '',
    // 明文 key 任何接口都不会回给前端；留空 = 不修改已存的那个。
    apiKey: '',
  }
}

function clearDrafts() {
  for (const key of Object.keys(drafts)) delete drafts[key]
  for (const key of Object.keys(initialDrafts)) delete initialDrafts[key]
  for (const key of Object.keys(expanded)) delete expanded[key]
  for (const key of Object.keys(showKey)) delete showKey[key]
}

/** 行集合变了以后，给新出现的行建草稿、把已经消失的行清掉（折叠状态同理）。 */
function syncDrafts() {
  const editable = rows.value.filter((row) => row.editable)
  const alive = new Set(editable.map((row) => row.model))
  for (const model of Object.keys(drafts)) {
    if (!alive.has(model)) delete drafts[model]
  }
  for (const row of editable) {
    if (drafts[row.model]) continue
    const initial = initialDraftFor(row.model)
    drafts[row.model] = { ...initial }
    initialDrafts[row.model] = { ...initial }
  }
  for (const model of Object.keys(expanded)) {
    if (!alive.has(model)) delete expanded[model]
  }
}

function toggle(model: string) {
  expanded[model] = !expanded[model]
}

function toggleKeyVisible(model: string) {
  showKey[model] = !showKey[model]
}

function isDedicated(model: string): boolean {
  const draft = drafts[model]
  return draft ? !draft.followChannel : false
}

function keyPlaceholder(model: string): string {
  const draft = drafts[model]
  if (!draft || draft.followChannel) return t('channelMonitorV2.modelProbe.followKeyPlaceholder')
  return maskedKey(model) || t('channelMonitorV2.modelProbe.apiKeyPlaceholder')
}

function officialEndpoint(model: string): string {
  return PROVIDER_DEFAULT_ENDPOINTS[drafts[model]?.provider ?? props.defaultProvider] ?? ''
}

// 和「设置探针」弹窗同一条规则：点「用官方地址」才换，切平台不偷偷改用户填的网址。
function useOfficialEndpoint(model: string) {
  const draft = drafts[model]
  const official = officialEndpoint(model)
  if (draft && official) draft.endpoint = official
}

// 校验口径与 MonitorModelProbeDialog 对齐：非跟随渠道时网址必填、key 要么新填要么已存。
function rowError(model: string): string {
  const draft = drafts[model]
  if (!draft || draft.followChannel) return ''
  if (!draft.endpoint.trim()) return t('channelMonitorV2.modelProbe.endpointRequired')
  if (!draft.apiKey.trim() && !maskedKey(model)) {
    return t('channelMonitorV2.modelProbe.apiKeyRequired')
  }
  return ''
}

const invalidModels = computed(() =>
  rows.value
    .filter((row) => row.editable)
    .map((row) => row.model)
    .filter((model) => rowError(model) !== ''),
)

const state = computed<ModelProbeGroupState>(() => {
  const changed = changedProbeDrafts(
    rows.value
      .filter((row) => row.editable && drafts[row.model] && initialDrafts[row.model])
      .map((row) => ({
        model: row.model,
        initial: initialDrafts[row.model],
        draft: drafts[row.model],
      })),
  )
  return {
    // 一行都没动过就交 null：model_probes 是整份覆盖，乱发一份空的会把已配好的探针清光。
    payload: changed.length > 0 ? buildModelProbesFromDrafts(props.monitor, changed) : null,
    invalidModels: invalidModels.value,
  }
})

watch(state, (value) => emit('probe-state', value), { immediate: true })

async function loadChannels() {
  // 演示模式没有后端，直接读 mock；生产环境才真去请求接口。
  if (isChannelMonitorDemo()) {
    channels.value = demoListChannelMonitors({ page_size: 200 }).items
    return
  }
  const seq = ++loadSeq
  loading.value = true
  try {
    const response = await adminAPI.channelMonitor.list({ page: 1, page_size: 200 })
    if (seq !== loadSeq) return
    channels.value = response.items ?? []
  } catch (err: unknown) {
    // 拉不到渠道不阻塞表单：退化成「只列本渠道自己的模型」，主人照样能保存渠道本身。
    if (seq === loadSeq) channels.value = []
    console.warn('load group channels failed', err)
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

// 换分组 = 换一份模型清单：先把草稿清空，免得把上一个分组的输入带进新分组。
watch(() => props.groupId, (groupId) => {
  clearDrafts()
  if (groupId === null) {
    channels.value = []
    return
  }
  void loadChannels()
}, { immediate: true })

// 弹窗换了个编辑对象（或者新建 → 编辑）时同样清空，否则上一份草稿会跟着走。
watch(() => props.monitor?.id, () => clearDrafts())

watch(rows, () => syncDrafts(), { immediate: true })
</script>