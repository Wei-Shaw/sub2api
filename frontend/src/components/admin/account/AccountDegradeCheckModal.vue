<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.degradeCheck.title')"
    width="normal"
    @close="handleClose"
  >
    <div class="space-y-4">
      <!-- Account info -->
      <div
        v-if="account"
        class="flex items-center justify-between rounded-xl border border-gray-200 bg-gradient-to-r from-gray-50 to-gray-100 p-3 dark:border-dark-500 dark:from-dark-700 dark:to-dark-600"
      >
        <div class="min-w-0">
          <div class="truncate font-semibold text-gray-900 dark:text-gray-100">{{ account.name }}</div>
          <div class="mt-0.5 flex items-center gap-1.5 text-xs text-gray-500 dark:text-gray-400">
            <span class="rounded bg-gray-200 px-1.5 py-0.5 text-[10px] font-medium uppercase dark:bg-dark-500">
              {{ account.type }}
            </span>
            <span>{{ account.platform }}</span>
          </div>
        </div>
      </div>

      <p class="text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.degradeCheck.description') }}
      </p>

      <!-- Config -->
      <div class="space-y-3">
        <div class="space-y-1.5">
          <label class="text-sm font-medium text-gray-700 dark:text-gray-300" for="degrade-check-model">
            {{ t('admin.accounts.degradeCheck.model') }}
          </label>
          <input
            id="degrade-check-model"
            v-model="model"
            list="degrade-check-model-options"
            class="input w-full"
            :placeholder="t('admin.accounts.degradeCheck.modelPlaceholder')"
            :disabled="running"
          />
          <datalist id="degrade-check-model-options">
            <option v-for="option in modelOptions" :key="option" :value="option" />
          </datalist>
          <p v-if="modelError" class="text-xs text-red-600 dark:text-red-400">
            {{ modelError }}
          </p>
        </div>

        <p v-if="isOAuthAccount" class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.degradeCheck.oauthHint') }}
        </p>

        <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <div v-if="!isOAuthAccount" class="space-y-1.5">
            <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
              {{ t('admin.accounts.degradeCheck.protocol') }}
            </label>
            <Select v-model="api" :options="apiOptions" :disabled="running" />
          </div>
          <div class="space-y-1.5">
            <label class="text-sm font-medium text-gray-700 dark:text-gray-300">
              {{ t('admin.accounts.degradeCheck.count') }}
            </label>
            <Select v-model="count" :options="countOptions" :disabled="running" />
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-4">
          <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
            <input
              v-model="strict"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              :disabled="running || count !== '3'"
            />
            <span>{{ t('admin.accounts.degradeCheck.strict') }}</span>
          </label>
          <label v-if="!isOAuthAccount" class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
            <input
              v-model="noStream"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              :disabled="running"
            />
            <span>{{ t('admin.accounts.degradeCheck.noStream') }}</span>
          </label>
        </div>
      </div>

      <!-- Running -->
      <div
        v-if="running"
        class="flex items-center gap-3 rounded-lg border border-blue-200 bg-blue-50 p-3 text-sm text-blue-800 dark:border-blue-500/30 dark:bg-blue-500/10 dark:text-blue-300"
      >
        <svg class="h-4 w-4 animate-spin" fill="none" viewBox="0 0 24 24">
          <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
          <path
            class="opacity-75"
            fill="currentColor"
            d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"
          ></path>
        </svg>
        <span>{{ t('admin.accounts.degradeCheck.running') }}</span>
        <span class="text-xs opacity-80">{{ t('admin.accounts.degradeCheck.elapsed', { seconds: elapsedSeconds }) }}</span>
      </div>

      <!-- Request failure -->
      <div
        v-if="errorMessage"
        class="rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300"
      >
        {{ errorMessage }}
      </div>

      <!-- Result -->
      <div v-if="result" class="space-y-3">
        <div
          v-if="result.degrade_suspect"
          class="rounded-lg border border-amber-300 bg-amber-50 p-3 text-sm text-amber-800 dark:border-amber-500/40 dark:bg-amber-500/10 dark:text-amber-300"
        >
          {{ t('admin.accounts.degradeCheck.suspectNotice') }}
        </div>
        <div class="flex flex-wrap items-center gap-2 text-xs text-gray-500 dark:text-gray-400">
          <span class="rounded bg-gray-100 px-2 py-0.5 dark:bg-dark-700">{{ decisionLabel }}</span>
          <span>{{ result.model }}</span>
          <span>·</span>
          <span>{{ result.api }}</span>
          <span>·</span>
          <span class="truncate">{{ result.base_url }}</span>
          <span>·</span>
          <span>{{ t('admin.accounts.degradeCheck.duration', { seconds: Math.round(result.duration_ms / 1000) }) }}</span>
        </div>

        <div
          v-if="result.error"
          class="rounded-lg border border-amber-200 bg-amber-50 p-3 text-sm text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-300"
        >
          {{ result.error }}
        </div>

        <div
          v-if="topCandidate"
          class="rounded-lg border border-gray-200 p-3 dark:border-dark-600"
        >
          <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.accounts.degradeCheck.topCandidate') }}</p>
          <div class="mt-1 flex flex-wrap items-baseline gap-2">
            <span class="text-lg font-semibold text-gray-900 dark:text-gray-100">
              {{ topCandidate.display_name || topCandidate.model }}
            </span>
            <span v-if="topCandidate.family_name" class="text-xs text-gray-500 dark:text-gray-400">
              {{ topCandidate.family_name }}
            </span>
          </div>
          <p class="mt-1 text-sm text-gray-600 dark:text-gray-300">
            {{ t('admin.accounts.degradeCheck.probability') }}:
            <span class="font-medium">{{ formatProbability(topCandidate.probability) }}</span>
          </p>
          <p
            v-if="isLowConfidence"
            class="mt-2 text-xs text-amber-600 dark:text-amber-400"
          >
            {{ t('admin.accounts.degradeCheck.lowConfidence') }}
          </p>
        </div>

        <div v-if="result.candidates.length > 0" class="rounded-lg border border-gray-200 p-3 dark:border-dark-600">
          <p class="mb-2 text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.accounts.degradeCheck.candidates') }}
          </p>
          <div class="space-y-2">
            <div v-for="(candidate, index) in result.candidates" :key="candidate.model" class="space-y-1">
              <div class="flex items-center justify-between gap-2 text-sm">
                <span class="truncate text-gray-700 dark:text-gray-200">
                  {{ index + 1 }}. {{ candidate.display_name || candidate.model }}
                </span>
                <span class="shrink-0 text-xs text-gray-500 dark:text-gray-400">
                  {{ formatProbability(candidate.probability) }}
                </span>
              </div>
              <div class="h-1.5 w-full overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
                <div
                  class="h-full rounded-full bg-primary-500"
                  :style="{ width: `${probabilityWidth(candidate.probability)}%` }"
                ></div>
              </div>
            </div>
          </div>
        </div>

        <div v-if="result.samples.length > 0" class="rounded-lg border border-gray-200 p-3 dark:border-dark-600">
          <p class="mb-2 text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.accounts.degradeCheck.samples') }}
            <span class="ml-1">({{ t('admin.accounts.degradeCheck.validSamples', { count: result.used_outputs }) }})</span>
          </p>
          <div class="space-y-1.5">
            <div
              v-for="(sample, index) in result.samples"
              :key="index"
              class="flex flex-wrap items-center gap-2 text-xs"
            >
              <span class="text-gray-500 dark:text-gray-400">#{{ index + 1 }}</span>
              <span :class="sampleStateClass(sample.state)">{{ sampleStateLabel(sample.state) }}</span>
              <span class="text-gray-600 dark:text-gray-300">
                {{ t('admin.accounts.degradeCheck.sampleNumbers', { count: sample.count, expected: sample.expected_count }) }}
              </span>
              <span v-if="sample.response_model" class="text-gray-500 dark:text-gray-400">
                {{ sample.response_model }}
              </span>
              <span v-if="sample.error" class="text-red-600 dark:text-red-400">{{ sample.error }}</span>
            </div>
          </div>
        </div>

        <p class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.degradeCheck.disclaimer') }}
        </p>
        <p v-if="result.bank_built_at" class="text-[11px] text-gray-400 dark:text-gray-500">
          {{ t('admin.accounts.degradeCheck.bankBuiltAt', { builtAt: result.bank_built_at }) }}
        </p>
      </div>
    </div>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button type="button" class="btn btn-secondary" :disabled="running" @click="handleClose">
          {{ t('common.close') }}
        </button>
        <button type="button" class="btn btn-primary" :disabled="running || !account" @click="startCheck">
          {{ result ? t('admin.accounts.degradeCheck.retry') : t('admin.accounts.degradeCheck.start') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import { adminAPI } from '@/api/admin'
import type { DegradeCheckAPI, DegradeCheckResult } from '@/api/admin/accounts'
import type { Account, ClaudeModel } from '@/types'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{
  show: boolean
  account: Account | null
}>()

const emit = defineEmits<{ close: []; flagged: [] }>()

const { t } = useI18n()

const model = ref('')
const api = ref<string>('auto')
const count = ref<string>('3')
const strict = ref(false)
const noStream = ref(false)
const running = ref(false)
const elapsedSeconds = ref(0)
const result = ref<DegradeCheckResult | null>(null)
const errorMessage = ref('')
const modelError = ref('')
const modelOptions = ref<string[]>([])

let elapsedTimer: ReturnType<typeof setInterval> | null = null
let requestVersion = 0

const apiOptions = computed(() => [
  { value: 'auto', label: t('admin.accounts.degradeCheck.protocolAuto') },
  { value: 'responses', label: t('admin.accounts.degradeCheck.protocolResponses') },
  { value: 'chat_completions', label: t('admin.accounts.degradeCheck.protocolChatCompletions') },
  { value: 'messages', label: t('admin.accounts.degradeCheck.protocolMessages') },
  { value: 'gemini', label: t('admin.accounts.degradeCheck.protocolGemini') }
])

const countOptions = [
  { value: '3', label: '3' },
  { value: '2', label: '2' },
  { value: '1', label: '1' }
]

const topCandidate = computed(() => result.value?.candidates?.[0] ?? null)

// OpenAI OAuth 账号走账号自身的 Codex 通道取样，协议与流式开关不可选。
const isOAuthAccount = computed(
  () => props.account?.platform === 'openai' && ['oauth', 'setup-token'].includes(props.account?.type ?? '')
)

const isLowConfidence = computed(() => {
  const probability = topCandidate.value?.probability
  return typeof probability === 'number' && probability < 0.75
})

const decisionLabel = computed(() => {
  switch (result.value?.decision) {
    case 'scored':
      return t('admin.accounts.degradeCheck.decisionScored')
    case 'partial':
      return t('admin.accounts.degradeCheck.decisionPartial')
    case 'not_model':
      return t('admin.accounts.degradeCheck.decisionNotModel')
    default:
      return t('admin.accounts.degradeCheck.decisionUnscorable')
  }
})

const formatProbability = (probability: number | null | undefined): string => {
  if (typeof probability !== 'number') return t('admin.accounts.degradeCheck.probabilityUnavailable')
  return `${(probability * 100).toFixed(1)}%`
}

const probabilityWidth = (probability: number | null | undefined): number => {
  if (typeof probability !== 'number') return 0
  return Math.max(0, Math.min(100, probability * 100))
}

const sampleStateLabel = (state: string): string => {
  switch (state) {
    case 'complete':
      return t('admin.accounts.degradeCheck.sampleStateComplete')
    case 'truncated':
      return t('admin.accounts.degradeCheck.sampleStateTruncated')
    case 'cancelled':
      return t('admin.accounts.degradeCheck.sampleStateCancelled')
    default:
      return t('admin.accounts.degradeCheck.sampleStateFailed')
  }
}

const sampleStateClass = (state: string): string => {
  if (state === 'complete') return 'rounded bg-emerald-100 px-1.5 py-0.5 text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-300'
  if (state === 'truncated') return 'rounded bg-amber-100 px-1.5 py-0.5 text-amber-700 dark:bg-amber-500/20 dark:text-amber-300'
  return 'rounded bg-red-100 px-1.5 py-0.5 text-red-700 dark:bg-red-500/20 dark:text-red-300'
}

const stopTimer = () => {
  if (elapsedTimer) {
    clearInterval(elapsedTimer)
    elapsedTimer = null
  }
}

const resetState = () => {
  requestVersion++
  stopTimer()
  running.value = false
  elapsedSeconds.value = 0
  result.value = null
  errorMessage.value = ''
  modelError.value = ''
  strict.value = false
  noStream.value = false
  count.value = '3'
  api.value = 'auto'
}

const loadModelOptions = async () => {
  if (!props.account) return
  const version = requestVersion
  try {
    const models = await adminAPI.accounts.getAvailableModels(props.account.id)
    if (version !== requestVersion) return
    modelOptions.value = models.map((item: ClaudeModel) => item.id).filter(Boolean)
  } catch {
    if (version !== requestVersion) return
    modelOptions.value = []
  }
}

const startCheck = async () => {
  if (!props.account || running.value) return
  const trimmedModel = model.value.trim()
  if (!trimmedModel) {
    modelError.value = t('admin.accounts.degradeCheck.modelRequired')
    return
  }
  modelError.value = ''
  errorMessage.value = ''
  result.value = null

  const version = ++requestVersion
  running.value = true
  elapsedSeconds.value = 0
  elapsedTimer = setInterval(() => {
    elapsedSeconds.value += 1
  }, 1000)

  try {
    const data = await adminAPI.accounts.degradeCheck(props.account.id, {
      model: trimmedModel,
      api: api.value as DegradeCheckAPI,
      count: Number(count.value),
      no_stream: noStream.value,
      strict: strict.value && count.value === '3'
    })
    if (version !== requestVersion) return
    result.value = data
    if (data.degrade_suspect) emit('flagged')
  } catch (error) {
    if (version !== requestVersion) return
    errorMessage.value = extractApiErrorMessage(error, t('admin.accounts.degradeCheck.failed'))
  } finally {
    if (version === requestVersion) {
      running.value = false
      stopTimer()
    }
  }
}

const handleClose = () => {
  resetState()
  emit('close')
}

watch(
  () => [props.show, props.account?.id] as const,
  ([visible], _, onCleanup) => {
    onCleanup(() => {
      requestVersion++
      stopTimer()
    })
    if (visible && props.account) {
      resetState()
      model.value = ''
      loadModelOptions()
      return
    }
    resetState()
    model.value = ''
    modelOptions.value = []
  }
)

onUnmounted(() => {
  requestVersion++
  stopTimer()
})
</script>
