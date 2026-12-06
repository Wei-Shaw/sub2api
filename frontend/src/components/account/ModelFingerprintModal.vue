<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.modelFingerprint.title')"
    width="normal"
    @close="handleClose"
  >
    <div class="space-y-4">
      <!-- Header context: account identity + summary -->
      <div
        :class="[
          'flex items-start gap-3 rounded-xl border p-3.5 text-sm',
          isDowngraded
            ? 'border-amber-200 bg-amber-50/80 text-amber-900 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-200'
            : isHealthy
              ? 'border-emerald-200 bg-emerald-50/80 text-emerald-900 dark:border-emerald-500/30 dark:bg-emerald-500/10 dark:text-emerald-200'
              : 'border-gray-200 bg-gray-50 text-gray-700 dark:border-dark-600 dark:bg-dark-700/60 dark:text-gray-300'
        ]"
        data-testid="model-fingerprint-banner"
      >
        <Icon
          :name="isDowngraded ? 'exclamationTriangle' : 'shield'"
          size="md"
          :class="[
            'mt-0.5 shrink-0',
            isDowngraded
              ? 'text-amber-500 dark:text-amber-400'
              : isHealthy
                ? 'text-emerald-500 dark:text-emerald-400'
                : 'text-gray-400 dark:text-gray-500'
          ]"
        />
        <div class="min-w-0 flex-1 space-y-1">
          <p class="leading-relaxed">
            {{ bannerText }}
          </p>
          <p v-if="account" class="text-xs opacity-75">
            #{{ account.id }} · {{ account.name }}
          </p>
        </div>
      </div>

      <!-- Loading state -->
      <div v-if="loading" class="flex items-center justify-center py-8" data-testid="model-fingerprint-loading">
        <svg class="h-6 w-6 animate-spin text-gray-400" fill="none" viewBox="0 0 24 24">
          <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4" />
          <path
            class="opacity-75"
            fill="currentColor"
            d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"
          />
        </svg>
      </div>

      <!-- Structured status summary card (Wokey-style key-value rows) -->
      <div
        v-else
        class="divide-y divide-gray-100 rounded-xl border border-gray-200 bg-white dark:divide-dark-700 dark:border-dark-600 dark:bg-dark-800"
      >
        <div class="flex items-center justify-between gap-4 px-4 py-3 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.currentStatus') }}</span>
          <span :class="['font-semibold', statusTextClass]" data-testid="model-fingerprint-status">
            {{ statusLabel }}
          </span>
        </div>

        <div class="flex items-center justify-between gap-4 px-4 py-2.5 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.targetModel') }}</span>
          <select
            v-model="selectedModel"
            :disabled="probing"
            class="rounded-lg border border-gray-200 bg-gray-50 px-2.5 py-1 font-mono text-xs font-medium text-gray-900 focus:border-primary-500 focus:outline-none dark:border-dark-600 dark:bg-dark-700 dark:text-gray-100"
            data-testid="model-fingerprint-target-select"
          >
            <option v-for="m in targetModelOptions" :key="m" :value="m">{{ m }}</option>
          </select>
        </div>

        <div class="flex items-center justify-between gap-4 px-4 py-3 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.detectedModel') }}</span>
          <span
            :class="[
              'font-mono font-semibold',
              isDowngraded
                ? 'text-amber-600 dark:text-amber-400'
                : isHealthy
                  ? 'text-emerald-600 dark:text-emerald-400'
                  : 'text-gray-700 dark:text-gray-300'
            ]"
            data-testid="model-fingerprint-detected"
          >
            {{ detectedDisplay }}
          </span>
        </div>

        <div v-if="snapshot?.protocol_effort_none_accepted !== undefined" class="flex items-center justify-between gap-4 px-4 py-3 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.protocolOracle') }}</span>
          <span
            :class="[
              'text-xs font-medium',
              snapshot.protocol_effort_none_accepted
                ? 'text-amber-600 dark:text-amber-400'
                : 'text-emerald-600 dark:text-emerald-400'
            ]"
          >
            {{
              snapshot.protocol_effort_none_accepted
                ? t('admin.accounts.modelFingerprint.protocolAccepted')
                : t('admin.accounts.modelFingerprint.protocolRejected')
            }}
          </span>
        </div>

        <div class="flex items-center justify-between gap-4 px-4 py-3 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.checkedAt') }}</span>
          <span class="font-mono text-xs text-gray-900 dark:text-gray-100">
            {{ snapshot?.checked_at ? formatDateTime(snapshot.checked_at) : '-' }}
          </span>
        </div>

        <div v-if="snapshot?.next_recheck_at" class="flex items-center justify-between gap-4 px-4 py-3 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.nextRecheckAt') }}</span>
          <span class="font-mono text-xs text-gray-900 dark:text-gray-100">
            {{ formatDateTime(snapshot.next_recheck_at) }}
          </span>
        </div>

        <div v-if="result?.isolation_active && remainingText" class="flex items-center justify-between gap-4 px-4 py-3 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.isolationRemaining') }}</span>
          <span class="font-mono text-xs font-medium text-amber-600 dark:text-amber-400">
            {{ remainingText }}
          </span>
        </div>

        <div v-if="snapshot?.duration_ms" class="flex items-center justify-between gap-4 px-4 py-3 text-sm">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.accounts.modelFingerprint.durationMs') }}</span>
          <span class="font-mono text-xs text-gray-700 dark:text-gray-300">
            {{ (snapshot.duration_ms / 1000).toFixed(1) }}s
          </span>
        </div>
      </div>

      <!-- Error detail when inconclusive / unsupported -->
      <div
        v-if="snapshot?.error"
        class="rounded-lg border border-red-200 bg-red-50 p-3 text-xs text-red-700 dark:border-red-500/30 dark:bg-red-500/10 dark:text-red-300"
      >
        {{ snapshot.error }}
      </div>

      <!-- Collapsible prior-bias sample breakdown -->
      <div v-if="snapshot?.samples && snapshot.samples.length > 0" class="rounded-xl border border-gray-200 dark:border-dark-600">
        <button
          type="button"
          class="flex w-full items-center justify-between px-4 py-2.5 text-xs font-medium text-gray-600 hover:bg-gray-50 dark:text-gray-300 dark:hover:bg-dark-700/60"
          data-testid="model-fingerprint-toggle-samples"
          @click="showSamples = !showSamples"
        >
          <span>
            {{
              showSamples
                ? t('admin.accounts.modelFingerprint.hideSamples')
                : t('admin.accounts.modelFingerprint.showSamples', { count: snapshot.samples.length })
            }}
          </span>
          <span class="font-mono text-[11px] opacity-70">{{ showSamples ? '▲' : '▼' }}</span>
        </button>
        <div v-if="showSamples" class="divide-y divide-gray-100 border-t border-gray-100 dark:divide-dark-700 dark:border-dark-700">
          <div
            v-for="sample in snapshot.samples"
            :key="sample.probe"
            class="flex items-center justify-between gap-3 px-4 py-2 text-xs"
          >
            <span class="font-mono text-gray-500 dark:text-gray-400">{{ sample.probe }}</span>
            <div class="flex min-w-0 items-center gap-2">
              <span v-if="sample.error" class="truncate text-red-500">{{ sample.error }}</span>
              <span v-else class="truncate font-mono font-medium text-gray-900 dark:text-gray-100">
                {{ sample.answer || '-' }}
              </span>
              <span
                v-if="sample.matched_models && sample.matched_models.length > 0"
                class="shrink-0 rounded bg-gray-100 px-1.5 py-0.5 font-mono text-[10px] text-gray-600 dark:bg-dark-700 dark:text-gray-300"
              >
                {{ sample.matched_models[0] }}
              </span>
            </div>
          </div>
        </div>
      </div>

      <!-- Troubleshooting guidance -->
      <div class="rounded-xl border border-amber-200/70 bg-amber-50/50 p-3 text-xs leading-relaxed text-amber-900/90 dark:border-amber-500/20 dark:bg-amber-500/5 dark:text-amber-200/80">
        {{ t('admin.accounts.modelFingerprint.advice') }}
      </div>
    </div>

    <template #footer>
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <button
            v-if="result?.isolation_active"
            type="button"
            class="btn btn-secondary text-amber-700 hover:bg-amber-50 dark:text-amber-300 dark:hover:bg-amber-900/20"
            :disabled="clearing || probing"
            data-testid="model-fingerprint-clear-btn"
            @click="handleClearIsolation"
          >
            {{
              clearing
                ? t('admin.accounts.modelFingerprint.clearing')
                : t('admin.accounts.modelFingerprint.clearIsolation')
            }}
          </button>
        </div>
        <div class="flex items-center gap-2.5">
          <button type="button" class="btn btn-secondary" :disabled="probing" @click="handleClose">
            {{ t('common.close') }}
          </button>
          <button
            type="button"
            class="btn btn-primary"
            :disabled="!account || probing || clearing"
            data-testid="model-fingerprint-probe-btn"
            @click="handleProbe"
          >
            <svg
              v-if="probing"
              class="-ml-1 mr-2 h-4 w-4 animate-spin"
              fill="none"
              viewBox="0 0 24 24"
            >
              <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4" />
              <path
                class="opacity-75"
                fill="currentColor"
                d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"
              />
            </svg>
            {{
              probing
                ? t('admin.accounts.modelFingerprint.probing')
                : snapshot
                  ? t('admin.accounts.modelFingerprint.reprobeNow')
                  : t('admin.accounts.modelFingerprint.probeNow')
            }}
          </button>
        </div>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { Icon } from '@/components/icons'
import { adminAPI } from '@/api/admin'
import { useAppStore } from '@/stores/app'
import type { Account, OpenAIModelFingerprintResult } from '@/types'
import { formatDateTime } from '@/utils/format'

const props = defineProps<{
  show: boolean
  account: Account | null
}>()

const emit = defineEmits<{
  (e: 'close'): void
  (e: 'updated', result: OpenAIModelFingerprintResult): void
}>()

const { t } = useI18n()
const appStore = useAppStore()

const targetModelOptions = ['gpt-6.2-astra', 'gpt-6.2-sol', 'gpt-6-astra']

const loading = ref(false)
const probing = ref(false)
const clearing = ref(false)
const showSamples = ref(false)
const selectedModel = ref('gpt-6.2-astra')
const result = ref<OpenAIModelFingerprintResult | null>(null)

const snapshot = computed(() => result.value?.snapshot ?? null)
const isDowngraded = computed(() => Boolean(snapshot.value?.downgraded || result.value?.isolation_active))
const isHealthy = computed(() => snapshot.value?.status === 'healthy' && !result.value?.isolation_active)

const statusLabel = computed(() => {
  if (result.value?.isolation_active) {
    return t('admin.accounts.modelFingerprint.statusDowngraded')
  }
  if (snapshot.value?.downgraded || snapshot.value?.status === 'downgraded') {
    return t('admin.accounts.modelFingerprint.statusDowngradedObserve')
  }
  switch (snapshot.value?.status) {
    case 'healthy':
      return t('admin.accounts.modelFingerprint.statusHealthy')
    case 'inconclusive':
      return t('admin.accounts.modelFingerprint.statusInconclusive')
    case 'unsupported_model':
      return t('admin.accounts.modelFingerprint.statusUnsupportedModel')
    default:
      return t('admin.accounts.modelFingerprint.statusUntested')
  }
})

const statusTextClass = computed(() => {
  if (isDowngraded.value) return 'text-amber-600 dark:text-amber-400'
  if (isHealthy.value) return 'text-emerald-600 dark:text-emerald-400'
  if (snapshot.value?.status === 'inconclusive' || snapshot.value?.status === 'unsupported_model') {
    return 'text-red-600 dark:text-red-400'
  }
  return 'text-gray-500 dark:text-gray-400'
})

const detectedDisplay = computed(() => {
  const snap = snapshot.value
  if (!snap || !snap.detected_model) return '-'
  const pct = Math.round((snap.confidence ?? 0) * 100)
  return pct > 0 ? `${snap.detected_model} (${pct}%)` : snap.detected_model
})

const bannerText = computed(() => {
  if (result.value?.isolation_active) {
    const model = result.value?.isolated_above_model || snapshot.value?.detected_model || 'gpt-5.6-luna'
    return t('admin.accounts.modelFingerprint.downgradeBanner', { model })
  }
  if (isDowngraded.value) {
    const model = snapshot.value?.detected_model || 'gpt-5.6-luna'
    return t('admin.accounts.modelFingerprint.downgradeObserveBanner', { model })
  }
  if (isHealthy.value) {
    const model = snapshot.value?.detected_model || selectedModel.value
    return t('admin.accounts.modelFingerprint.healthyBanner', { model })
  }
  return t('admin.accounts.modelFingerprint.subtitle')
})

const remainingText = computed(() => {
  const sec = result.value?.isolation_remaining_seconds ?? 0
  if (sec <= 0) return ''
  const mins = Math.ceil(sec / 60)
  if (mins < 60) return `${mins}m`
  const h = Math.floor(mins / 60)
  const m = mins % 60
  return m > 0 ? `${h}h ${m}m` : `${h}h`
})

const loadStatus = async () => {
  if (!props.account) return
  loading.value = true
  try {
    const res = await adminAPI.accounts.getModelFingerprint(props.account.id)
    result.value = res
    if (res.snapshot?.target_model && targetModelOptions.includes(res.snapshot.target_model)) {
      selectedModel.value = res.snapshot.target_model
    }
  } catch (error) {
    console.error('Failed to load model fingerprint:', error)
    appStore.showError(t('admin.accounts.modelFingerprint.loadFailed'))
  } finally {
    loading.value = false
  }
}

const handleProbe = async () => {
  if (!props.account || probing.value) return
  probing.value = true
  try {
    const res = await adminAPI.accounts.probeModelFingerprint(props.account.id, {
      model_id: selectedModel.value,
      skip_isolation: true
    })
    result.value = res
    appStore.showSuccess(t('admin.accounts.modelFingerprint.probeSuccess'))
    emit('updated', res)
  } catch (error) {
    console.error('Failed to probe model fingerprint:', error)
    appStore.showError(t('admin.accounts.modelFingerprint.probeFailed'))
  } finally {
    probing.value = false
  }
}

const handleClearIsolation = async () => {
  if (!props.account || clearing.value) return
  clearing.value = true
  try {
    const res = await adminAPI.accounts.clearModelFingerprintIsolation(props.account.id)
    result.value = res
    appStore.showSuccess(t('admin.accounts.modelFingerprint.clearSuccess'))
    emit('updated', res)
  } catch (error) {
    console.error('Failed to clear model fingerprint isolation:', error)
    appStore.showError(t('admin.accounts.modelFingerprint.clearFailed'))
  } finally {
    clearing.value = false
  }
}

const handleClose = () => {
  if (probing.value) return
  emit('close')
}

watch(
  () => [props.show, props.account?.id] as const,
  ([visible]) => {
    if (visible && props.account) {
      showSamples.value = false
      result.value = null
      void loadStatus()
    } else if (!visible) {
      result.value = null
      showSamples.value = false
    }
  },
  { immediate: true }
)
</script>
