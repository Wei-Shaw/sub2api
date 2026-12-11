<template>
  <BaseDialog
    :show="show"
    :title="dialogTitle"
    width="wide"
    @close="emit('close')"
  >
    <div class="space-y-4">
      <!-- 说明文字：任务明确要求，讲清「留空=跟随渠道」「专属只影响这个模型」 -->
      <div class="rounded-lg border border-blue-100 bg-blue-50/60 p-3 text-xs leading-relaxed text-blue-800 dark:border-blue-900/50 dark:bg-blue-900/20 dark:text-blue-200">
        {{ t('channelMonitorV2.modelProbe.hint') }}
      </div>

      <div class="flex flex-wrap items-center gap-2 text-sm">
        <span class="text-gray-500 dark:text-gray-400">{{ t('channelMonitorV2.modelProbe.channelLabel') }}</span>
        <span class="font-medium text-gray-900 dark:text-gray-100">{{ monitor?.name }}</span>
        <span class="text-gray-400">/</span>
        <span class="font-mono text-gray-900 dark:text-gray-100">{{ model }}</span>
      </div>

      <!--
        模型名（2026-11-26 主人：「直接在设置探针的界面里去加一个不就行了」）。
        改名字和改探针在同一个弹窗、同一次保存里完成，不再单独放一个「改模型名」按钮。
        ⚠️ 这是**真改名**：探测会按新名字请求上游，所以下面那句提示必须留着。
      -->
      <div class="space-y-1">
        <label for="model-probe-name" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
          {{ t('channelMonitorV2.modelProbe.modelName') }}
        </label>
        <input
          id="model-probe-name"
          v-model="modelDraft"
          type="text"
          class="input w-full font-mono text-sm"
          :placeholder="model"
          data-test="model-name"
        />
        <p class="text-xs text-gray-400 dark:text-gray-500">
          {{ t('channelMonitorV2.modelProbe.modelNameHint') }}
        </p>
      </div>

      <!-- 跟随渠道开关：打开时下面三个字段整体置灰 -->
      <label
        class="flex cursor-pointer items-start gap-3 rounded-lg border border-gray-200 p-3 dark:border-dark-600"
        :class="followChannel ? 'bg-gray-50 dark:bg-dark-800' : ''"
      >
        <input
          v-model="followChannel"
          type="checkbox"
          data-test="follow-channel"
          class="mt-0.5 h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500 dark:border-dark-600 dark:bg-dark-800"
        />
        <span class="space-y-0.5">
          <span class="block text-sm font-medium text-gray-900 dark:text-gray-100">
            {{ t('channelMonitorV2.modelProbe.followChannel') }}
          </span>
          <span class="block text-xs text-gray-500 dark:text-gray-400">
            {{ t('channelMonitorV2.modelProbe.followChannelHint') }}
          </span>
        </span>
      </label>

      <!-- 平台 -->
      <div class="space-y-1">
        <label for="model-probe-provider" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
          {{ t('channelMonitorV2.modelProbe.provider') }}
        </label>
        <select
          id="model-probe-provider"
          v-model="provider"
          data-test="provider"
          class="input w-full"
          :disabled="followChannel"
        >
          <option v-for="p in PROVIDERS" :key="p" :value="p">
            {{ t(`monitorCommon.providers.${p}`) }}
          </option>
        </select>
      </div>

      <!-- 上游网址 -->
      <div class="space-y-1">
        <label for="model-probe-endpoint" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
          {{ t('channelMonitorV2.modelProbe.endpoint') }}
        </label>
        <div class="flex gap-2">
          <input
            id="model-probe-endpoint"
            v-model="endpoint"
            type="url"
            inputmode="url"
            autocomplete="off"
            spellcheck="false"
            data-test="endpoint"
            class="input flex-1 font-mono text-sm"
            :placeholder="followChannel ? channelEndpoint : t('channelMonitorV2.modelProbe.endpointPlaceholder')"
            :disabled="followChannel"
          />
          <button
            type="button"
            class="btn btn-secondary shrink-0"
            data-test="use-official"
            :disabled="followChannel || !officialEndpoint"
            :title="officialEndpoint ? officialEndpoint : t('channelMonitorV2.modelProbe.noOfficialEndpoint')"
            @click="useOfficialEndpoint"
          >
            {{ t('channelMonitorV2.modelProbe.useOfficial') }}
          </button>
        </div>
        <!-- 关掉跟随时，把「渠道当前用的网址」摆出来：留空就是用它，改了就是覆盖它 -->
        <p
          v-if="!followChannel && channelEndpoint"
          class="text-xs text-gray-400 dark:text-dark-500"
          data-test="endpoint-inherit-hint"
        >
          {{ t('channelMonitorV2.modelProbe.endpointInherit', { endpoint: channelEndpoint }) }}
        </p>
      </div>

      <!-- API Key -->
      <div class="space-y-1">
        <label for="model-probe-key" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
          {{ t('channelMonitorV2.modelProbe.apiKey') }}
        </label>
        <div class="flex gap-2">
          <input
            id="model-probe-key"
            v-model="apiKey"
            :type="showKey ? 'text' : 'password'"
            autocomplete="new-password"
            spellcheck="false"
            data-test="api-key"
            class="input flex-1 font-mono text-sm"
            :placeholder="keyPlaceholder"
            :disabled="followChannel"
          />
          <button
            type="button"
            class="btn btn-secondary shrink-0"
            data-test="toggle-key-visible"
            :disabled="followChannel"
            @click="showKey = !showKey"
          >
            {{ showKey ? t('channelMonitorV2.modelProbe.hideKey') : t('channelMonitorV2.modelProbe.showKey') }}
          </button>
        </div>
        <p v-if="!followChannel && existingMaskedKey" class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('channelMonitorV2.modelProbe.keySaved', { key: existingMaskedKey }) }}
        </p>
        <!--
          思考强度 / 流式（2026-12-11 主人要求）：
          「在 codex-官方0.1折 里 gpt-5.5 的是 low 非流式，gpt-6.1-sol 的是 high 流式」——
          渠道级只有一份 body_override，所有模型共用，所以这两个必须能按模型单独盖。
          默认「跟随渠道」= 空串，行为与以前完全一样。
        -->
        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div class="space-y-1">
            <label for="model-probe-effort" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
              {{ t('channelMonitorV2.modelProbe.reasoningEffort') }}
            </label>
            <select
              id="model-probe-effort"
              v-model="reasoningEffort"
              data-test="reasoning-effort"
              class="input w-full"
            >
              <option value="">{{ t('channelMonitorV2.modelProbe.followChannelOption') }}</option>
              <option v-for="opt in EFFORT_OPTIONS" :key="opt" :value="opt">
                {{ t(`channelMonitorV2.modelProbe.effortOptions.${opt}`) }}
              </option>
            </select>
          </div>
          <div class="space-y-1">
            <label for="model-probe-stream" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
              {{ t('channelMonitorV2.modelProbe.streamMode') }}
            </label>
            <select
              id="model-probe-stream"
              v-model="streamMode"
              data-test="stream-mode"
              class="input w-full"
            >
              <option value="">{{ t('channelMonitorV2.modelProbe.followChannelOption') }}</option>
              <option value="stream">{{ t('channelMonitorV2.modelProbe.streamOptions.stream') }}</option>
              <option value="non_stream">{{ t('channelMonitorV2.modelProbe.streamOptions.non_stream') }}</option>
            </select>
          </div>
        </div>
        <p class="text-xs text-gray-400 dark:text-dark-500">
          {{ t('channelMonitorV2.modelProbe.effortStreamHint') }}
        </p>

        <!--
          请求体处理方式 + JSON（2026-12-11 主人要求）：
          「每个模型可以自由选择探测方式、请求体」—— 与渠道级那 4 档完全同义，
          默认「跟随渠道」= 空串，行为与以前一样。
        -->
        <div class="space-y-1">
          <label for="model-probe-body-mode" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
            {{ t('channelMonitorV2.modelProbe.bodyMode') }}
          </label>
          <select
            id="model-probe-body-mode"
            v-model="bodyOverrideMode"
            data-test="body-override-mode"
            class="input w-full"
          >
            <option value="">{{ t('channelMonitorV2.modelProbe.followChannelOption') }}</option>
            <option value="off">{{ t('channelMonitorV2.modelProbe.bodyModes.off') }}</option>
            <option value="merge">{{ t('channelMonitorV2.modelProbe.bodyModes.merge') }}</option>
            <option value="replace">{{ t('channelMonitorV2.modelProbe.bodyModes.replace') }}</option>
            <option value="reply">{{ t('channelMonitorV2.modelProbe.bodyModes.reply') }}</option>
          </select>
        </div>
        <div v-if="bodyOverrideMode === 'merge' || bodyOverrideMode === 'replace' || bodyOverrideMode === 'reply'" class="space-y-1">
          <label for="model-probe-body-json" class="block text-xs font-medium text-gray-700 dark:text-gray-300">
            {{ t('channelMonitorV2.modelProbe.bodyJson') }}
          </label>
          <textarea
            id="model-probe-body-json"
            v-model="bodyOverrideText"
            rows="5"
            data-test="body-override-json"
            class="input w-full font-mono text-xs"
            style="white-space: pre; overflow-wrap: normal; overflow-x: auto;"
            spellcheck="false"
            @blur="commitBodyOverride"
          />
          <p v-if="bodyOverrideError" class="text-xs text-red-500">{{ bodyOverrideError }}</p>
          <p v-else class="text-xs text-gray-400 dark:text-dark-500">
            {{ t('channelMonitorV2.modelProbe.bodyJsonHint') }}
          </p>
        </div>

        <!--
          TODO(用我的密钥)：任务里提到的「复用 MonitorKeyPickerDialog」这次没做。
          那个组件筛的是「分组平台 === provider」的 API Key，而这里选的是通用上游 key，
          平台字段本身可改，选完 key 后平台又变就要重选，交互容易绕晕；
          先把 password 输入做扎实，等后端的 model_probes 字段真正落地再评估是否接入。
        -->
      </div>
    </div>

    <template #footer>
      <div class="flex items-center justify-between gap-2">
        <div class="flex min-w-0 items-center gap-3">
          <!--
            删除模型（2026-11-26 主人要求）：主模型删不了（后端 primary_model 必填），
            按钮照常显示、点了给出原因；扩展模型删之前要二次确认。
          -->
          <button
            type="button"
            class="btn btn-sm whitespace-nowrap"
            :class="deleteArmed ? 'btn-danger' : 'btn-secondary'"
            data-test="delete-model"
            :disabled="saving || isPrimaryModel"
            :title="deleteBlockedReason || undefined"
            @click="requestDelete"
          >
            {{ isPrimaryModel
              ? t('channelMonitorV2.modelProbe.deletePrimaryBlocked')
              : deleteArmed
                ? t('channelMonitorV2.modelProbe.deleteConfirm')
                : t('channelMonitorV2.modelProbe.deleteModel') }}
          </button>
          <span v-if="validationError" class="text-xs text-red-600 dark:text-red-400" data-test="validation-error">
            {{ validationError }}
          </span>
        </div>
        <div class="flex gap-2">
          <button type="button" class="btn btn-secondary" data-test="cancel" @click="emit('close')">
            {{ t('common.cancel') }}
          </button>
          <button
            type="button"
            class="btn btn-primary"
            data-test="save"
            :disabled="saving"
            @click="handleSave"
          >
            {{ saving ? t('common.saving') : t('common.save') }}
          </button>
        </div>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type {
  ChannelMonitor,
  ModelProbe,
  ModelProbePayload,
  Provider,
} from '@/api/admin/channelMonitor'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { PROVIDERS, PROVIDER_DEFAULT_ENDPOINTS } from '@/constants/channelMonitor'
import { buildModelProbesPayload } from './modelProbePayload'

const props = defineProps<{
  show: boolean
  monitor: ChannelMonitor | null
  model: string
  saving: boolean
  /** 校验失败时由父组件把后端错误塞回来；为空表示无错 */
  errorMessage?: string
}>()

/**
 * save 的入参从「只有探针数组」变成「探针 + 这个模型改成什么名字」（2026-11-26）：
 * 改名和改探针是同一次保存，父组件要一次 PUT 把两件事一起提交，
 * 分成两次请求的话中间那次失败会留下「名字改了、探针没改」的中间态。
 */
export interface ProbeSavePayload {
  probes: ModelProbePayload[]
  nextModel: string
}

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'save', payload: ProbeSavePayload): void
  (e: 'remove', model: string): void
}>()

const { t } = useI18n()

const followChannel = ref(true)
const provider = ref<Provider>('openai')
const endpoint = ref('')
const apiKey = ref('')
const showKey = ref(false)
/** 该模型单独的思考强度 / 流式（空串 = 跟随渠道） */
const reasoningEffort = ref<string>('')
const streamMode = ref<string>('')
/** 该模型单独的请求体处理方式 / JSON（空串 / 空文本 = 跟随渠道） */
const bodyOverrideMode = ref<string>('')
const bodyOverrideText = ref('')
const bodyOverrideError = ref('')
const bodyOverrideParsed = ref<Record<string, unknown> | null>(null)
/** 可选项：与上游 reasoning.effort 取值一致 */
const EFFORT_OPTIONS = ['minimal', 'low', 'medium', 'high', 'xhigh'] as const
/** 模型名（默认 = 当前名字；改了就是改名，不改就当没这回事） */
const modelDraft = ref('')
/** 点过一次「删除」后，同一个按钮变成「确认删除」 */
const deleteArmed = ref(false)

const dialogTitle = computed(() =>
  t('channelMonitorV2.modelProbe.title', { model: props.model })
)

const channelEndpoint = computed(() => props.monitor?.endpoint ?? '')

/** 当前模型已存的专属探针（没有 = 跟随渠道）。 */
const existingProbe = computed<ModelProbe | undefined>(() =>
  props.monitor?.model_probes?.find((p) => p.model === props.model)
)

const existingMaskedKey = computed(() => existingProbe.value?.api_key_masked ?? '')

const keyPlaceholder = computed(() => {
  if (followChannel.value) return t('channelMonitorV2.modelProbe.followKeyPlaceholder')
  // 这个模型之前存过专属 Key：只回显打码值，留空 = 不改。
  if (existingMaskedKey.value) return existingMaskedKey.value
  // 没存过：留空就继续用渠道的 Key（不再逼着填）。
  return t('channelMonitorV2.modelProbe.keyInheritPlaceholder')
})

/** 把 JSON 对象转成编辑器里的文本（2 空格缩进，和渠道级那个编辑器一致）。 */
function serializeBody(value: Record<string, unknown> | null | undefined): string {
  if (!value) return ''
  try {
    return JSON.stringify(value, null, 2)
  } catch {
    return ''
  }
}

/**
 * 失焦时解析这个模型自己的请求体。
 *
 * 规则与渠道级编辑器一致：留空 = 不覆盖（跟随渠道）；不是 JSON 对象就报错、且**不提交**
 * （把上一次解析成功的值留着，避免一次手滑把配置存成空）。
 */
function commitBodyOverride() {
  const text = bodyOverrideText.value.trim()
  if (text === '') {
    bodyOverrideParsed.value = null
    bodyOverrideError.value = ''
    return
  }
  try {
    const parsed = JSON.parse(text)
    if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) {
      bodyOverrideError.value = t('admin.channelMonitor.advanced.bodyJsonObjectError')
      return
    }
    bodyOverrideParsed.value = parsed as Record<string, unknown>
    bodyOverrideError.value = ''
  } catch (e) {
    bodyOverrideError.value =
      t('admin.channelMonitor.advanced.bodyJsonError') + ': ' + (e instanceof Error ? e.message : String(e))
  }
}

/** 当前平台的官方地址（没有就是空串，按钮随之置灰）。 */
const officialEndpoint = computed(() => PROVIDER_DEFAULT_ENDPOINTS[provider.value] ?? '')

function useOfficialEndpoint() {
  if (officialEndpoint.value) endpoint.value = officialEndpoint.value
}

/**
 * 关掉「跟随渠道」时的行为（2026-12-10 主人：「关掉后渠道的还在，只是可以自己修改」）：
 *
 * 以前关掉只是把三个输入框解锁，里面是空的 —— 用户被迫自己把渠道的网址和 Key 抄一遍。
 * 现在：**网址直接把渠道的带过来**（可改可清空），Key 留空就当沿用渠道的
 * （明文 Key 列表接口永远不回，前端手里没有，只能靠「留空=跟随」这条约定）。
 * 后端本来就是按字段兜底的（provider / endpoint / api_key 空串 = 跟随渠道），
 * 所以这儿只是把已经存在的能力露出来，不动数据模型。
 */
watch(followChannel, (on) => {
  if (on) return
  if (!endpoint.value.trim() && channelEndpoint.value.trim()) {
    endpoint.value = channelEndpoint.value
  }
})

// 选平台时，如果网址还是空的或还是「另一个平台的官方地址」，就顺手换成新平台的官方地址。
// 不这么做的话，用户切平台后容易带着上一个平台的地址点保存。
watch(provider, (next, prev) => {
  const prevOfficial = prev ? PROVIDER_DEFAULT_ENDPOINTS[prev] : undefined
  if (!endpoint.value.trim() || (prevOfficial && endpoint.value === prevOfficial)) {
    endpoint.value = PROVIDER_DEFAULT_ENDPOINTS[next] ?? ''
  }
})

// 每次打开弹窗，把该模型现有的配置回填进去。
watch(
  () => [props.show, props.model, props.monitor?.id] as const,
  ([shown]) => {
    if (!shown) return
    const probe = existingProbe.value
    followChannel.value = probe ? probe.follow_channel : true
    provider.value = probe?.provider ?? props.monitor?.provider ?? 'openai'
    endpoint.value = probe?.endpoint ?? ''
    // 明文 key 从不回显；用户不填就是不修改。
    apiKey.value = ''
    reasoningEffort.value = probe?.reasoning_effort ?? ''
    streamMode.value = probe?.stream_mode ?? ''
    bodyOverrideMode.value = probe?.body_override_mode ?? ''
    bodyOverrideParsed.value = probe?.body_override ?? null
    bodyOverrideText.value = probe?.body_override ? serializeBody(probe.body_override) : ''
    bodyOverrideError.value = ''
    showKey.value = false
    modelDraft.value = props.model
    deleteArmed.value = false
  },
  { immediate: true },
)

/** 主模型不能删（后端 primary_model 必填），在这里先拦一句，省得发个必然 400 的请求。 */
const isPrimaryModel = computed(
  () => (props.monitor?.primary_model ?? '').trim() === props.model.trim(),
)

const deleteBlockedReason = computed(() => (isPrimaryModel.value ? t('channelMonitorV2.modelProbe.deletePrimaryBlocked') : ''))

/**
 * 删除要按两次：第一下把按钮变成「确认删除」，第二下才真的发。
 * 不做成一次性弹 ConfirmDialog：这个弹窗自己就在弹窗里，再叠一层容易点错。
 */
function requestDelete() {
  if (props.saving) return
  if (isPrimaryModel.value) return
  if (!deleteArmed.value) {
    deleteArmed.value = true
    return
  }
  emit('remove', props.model)
}

const validationError = computed(() => {
  if (props.errorMessage) return props.errorMessage
  if (bodyOverrideError.value) return bodyOverrideError.value
  // 关掉「跟随渠道」**不再要求必填**：留空的那一项由后端按「沿用渠道」处理
  // （provider / endpoint / api_key 空串 = 跟随，见迁移 257 的注释）。
  // 以前这里拦「网址不能为空 / Key 不能为空」，等于逼用户把渠道的配置手抄一遍。
  return ''
})

function handleSave() {
  if (props.saving || validationError.value) {
    return
  }
  if (!modelDraft.value.trim()) {
    return
  }
  // 拼 payload 的纯函数放在 modelProbePayload.ts：<script setup> 不允许 export，
  // 抽出去才能被单测单独覆盖（payload 结构错一次就可能抹掉别人的配置）。
  emit('save', {
    probes: buildModelProbesPayload(props.monitor, props.model, {
      followChannel: followChannel.value,
      provider: provider.value,
      endpoint: endpoint.value,
      apiKey: apiKey.value,
      reasoningEffort: reasoningEffort.value,
      streamMode: streamMode.value,
      bodyOverrideMode: bodyOverrideMode.value,
      bodyOverride: bodyOverrideParsed.value,
    }),
    nextModel: modelDraft.value.trim(),
  })
}
</script>
