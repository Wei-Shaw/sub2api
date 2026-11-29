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
        <input
          :id="modelId"
          class="input"
          type="text"
          autocomplete="off"
          :disabled="disabled"
          :list="modelListId"
          :value="form.model"
          @input="form = { ...form, model: ($event.target as HTMLInputElement).value }"
        />
        <datalist :id="modelListId">
          <option v-for="model in modelSuggestions" :key="model" :value="model" />
        </datalist>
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
import { computed, onMounted, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import Select from '@/components/common/Select.vue'
import Toggle from '@/components/common/Toggle.vue'
import { getModelsByPlatform } from '@/composables/useModelWhitelist'
import {
  FINGERPRINT_PROBE_MAX_INTERVAL_MINUTES,
  FINGERPRINT_PROBE_POLICIES,
  fingerprintModelIds,
  loadFingerprintModels,
  type FingerprintProbeForm
} from './openaiFingerprintProbe'

defineProps<{ disabled?: boolean }>()
const form = defineModel<FingerprintProbeForm>({ required: true })
const { t } = useI18n()
const enabledId = useId()
const modelId = useId()
const modelListId = useId()
const intervalId = useId()
const policyId = useId()
onMounted(loadFingerprintModels)

const modelSuggestions = computed(() => [...new Set([
  'gpt-6-astra/6.1-sol',
  ...getModelsByPlatform('openai').filter((model) => !model.startsWith('gpt-image-')),
  ...fingerprintModelIds.value
])])
const policyOptions = computed(() => FINGERPRINT_PROBE_POLICIES.map(value => ({
  value,
  label: t(`admin.accounts.fingerprintProbe.policies.${value}`)
})))

function setPolicy(value: string | number | boolean | null) {
  const policy = FINGERPRINT_PROBE_POLICIES.find(policy => policy === value)
  if (policy) form.value = { ...form.value, policy }
}
</script>
