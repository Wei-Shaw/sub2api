<template>
  <div class="space-y-3">
    <div class="flex items-center justify-between gap-4">
      <label :id="enabledId" class="input-label mb-0">
        {{ t('admin.accounts.fingerprintProbe.enabled') }}
      </label>
      <Toggle
        :model-value="form.enabled"
        :aria-labelledby="enabledId"
        :disabled="disabled"
        @update:model-value="form = { ...form, enabled: $event }"
      />
    </div>
    <div class="grid gap-3 sm:grid-cols-2">
      <div>
        <label :for="modelId" class="input-label">{{ t('admin.accounts.fingerprintProbe.model') }}</label>
        <Select
          :id="modelId"
          :model-value="form.model"
          :options="modelOptions"
          :disabled="disabled || !form.enabled || catalogMessage === 'common.loading'"
          :aria-label="t('admin.accounts.fingerprintProbe.model')"
          value-key="id"
          label-key="display_name"
          @update:model-value="setModel"
        >
          <template #selected="{ option }">
            {{ option?.display_name ?? (form.model || t('common.selectOption')) }}
          </template>
        </Select>
        <p v-if="catalogMessage" class="input-hint">{{ t(catalogMessage) }}</p>
      </div>
      <div>
        <label :for="intervalId" class="input-label">{{ t('admin.accounts.fingerprintProbe.intervalMinutes') }}</label>
        <input
          :id="intervalId"
          class="input"
          type="number"
          min="1"
          :max="FINGERPRINT_PROBE_MAX_INTERVAL_MINUTES"
          step="1"
          :disabled="disabled"
          :value="form.intervalMinutes"
          @input="form = { ...form, intervalMinutes: ($event.target as HTMLInputElement).value }"
        />
      </div>
    </div>
    <div>
      <label :for="policyId" class="input-label">{{ t('admin.accounts.fingerprintProbe.policy') }}</label>
      <Select
        :id="policyId"
        :model-value="form.policy"
        :options="policyOptions"
        :aria-label="t('admin.accounts.fingerprintProbe.policy')"
        :disabled="disabled"
        @update:model-value="setPolicy"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getAvailableModels } from '@/api/admin/accounts'
import Select from '@/components/common/Select.vue'
import Toggle from '@/components/common/Toggle.vue'
import type { ClaudeModel } from '@/types'
import {
  FINGERPRINT_PROBE_MAX_INTERVAL_MINUTES,
  FINGERPRINT_PROBE_POLICIES,
  fingerprintModelIds,
  loadFingerprintModels,
  type FingerprintProbeForm
} from './openaiFingerprintProbe'

const props = defineProps<{ accountIds: number[]; show: boolean; disabled?: boolean }>()
const form = defineModel<FingerprintProbeForm>({ required: true })
const { t } = useI18n()
const enabledId = useId()
const modelId = useId()
const intervalId = useId()
const policyId = useId()
const modelOptions = ref<ClaudeModel[]>([])
const catalogMessage = ref('')
const catalogAccountIds = computed(() => props.show && form.value.enabled ? props.accountIds.join(',') : '')

watch(catalogAccountIds, async (accountKey, _, onCleanup) => {
  modelOptions.value = []
  catalogMessage.value = ''
  if (!accountKey) return

  const accountIds = [...props.accountIds]
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  catalogMessage.value = 'common.loading'
  try {
    await loadFingerprintModels()
    if (controller.signal.aborted) return
    if (fingerprintModelIds.value.size === 0) {
      catalogMessage.value = 'admin.accounts.fingerprintProbe.modelCatalogFailed'
      return
    }

    let models: ClaudeModel[] | undefined
    const batchSize = 8
    for (let i = 0; i < accountIds.length && models?.length !== 0; i += batchSize) {
      const catalogs = await Promise.all(accountIds.slice(i, i + batchSize).map(id =>
        getAvailableModels(id, { upstreamOnly: true, signal: controller.signal })
      ))
      if (controller.signal.aborted) return
      for (const catalog of catalogs) {
        if (!models) {
          models = catalog.filter(({ id }) =>
            fingerprintModelIds.value.has(id) && !id.toLowerCase().startsWith('gpt-image-')
          )
          continue
        }
        const availableIds = new Set(catalog.map(model => model.id))
        models = models.filter(model => availableIds.has(model.id))
      }
    }
    modelOptions.value = models?.sort((a, b) => a.id.localeCompare(b.id)) ?? []
    catalogMessage.value = modelOptions.value.length > 0 ? '' : 'admin.accounts.noMatchingModels'
  } catch {
    if (!controller.signal.aborted) {
      catalogMessage.value = 'admin.accounts.fingerprintProbe.modelCatalogFailed'
      controller.abort()
    }
  }
}, { immediate: true })

const policyOptions = computed(() => FINGERPRINT_PROBE_POLICIES.map(value => ({
  value,
  label: t(`admin.accounts.fingerprintProbe.policies.${value}`)
})))

function setModel(value: string | number | boolean | null) {
  if (typeof value === 'string') form.value = { ...form.value, model: value }
}

function setPolicy(value: string | number | boolean | null) {
  const policy = FINGERPRINT_PROBE_POLICIES.find(policy => policy === value)
  if (policy) form.value = { ...form.value, policy }
}
</script>
