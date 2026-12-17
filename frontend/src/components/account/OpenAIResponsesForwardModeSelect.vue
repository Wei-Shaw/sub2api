<template>
  <label class="input-label" :for="id">{{ t('admin.accounts.openai.forwardMode') }}</label>
  <select :id="id" v-model="mode" :data-testid="id" class="input">
    <option value="normal">{{ t('admin.accounts.openai.forwardModeNormal') }}</option>
    <option value="passthrough">{{ t('admin.accounts.openai.forwardModePassthrough') }}</option>
    <option v-if="apiKey" value="strict_raw">{{ t('admin.accounts.openai.forwardModeStrictRaw') }}</option>
  </select>
  <p v-if="apiKey" class="input-hint">{{ t('admin.accounts.openai.forwardModeDesc') }}</p>
  <p v-if="mode === 'strict_raw'" class="mt-2 text-xs text-amber-800 dark:text-amber-200">
    {{ t('admin.accounts.openai.forwardModeStrictWarning') }}
  </p>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'

export type OpenAIResponsesForwardMode = 'normal' | 'passthrough' | 'strict_raw'

defineProps<{ id: string; apiKey: boolean }>()
const mode = defineModel<OpenAIResponsesForwardMode>({ required: true })
const { t } = useI18n()
</script>
