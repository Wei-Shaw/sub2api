<script setup lang="ts">
import { useId } from 'vue'
import { useI18n } from 'vue-i18n'

defineProps<{ hardLimit?: number; bulk?: boolean }>()
const limit = defineModel<number | ''>({ required: true })
const enabled = defineModel<boolean>('enabled', { default: true })
const id = useId()
const { t } = useI18n()
</script>

<template>
  <div>
    <div :class="bulk && 'mb-3 flex items-center justify-between'">
      <label class="input-label" :class="bulk && 'mb-0'" :for="id">
        {{ t('admin.accounts.softConcurrency') }}
      </label>
      <input
        v-if="bulk"
        v-model="enabled"
        type="checkbox"
        :aria-label="t('admin.accounts.softConcurrency')"
        :aria-controls="id"
        class="rounded border-gray-300 text-primary-600 focus:ring-primary-500"
      />
    </div>
    <input
      :id="id"
      v-model.number="limit"
      name="openai_soft_concurrency"
      type="number"
      min="0"
      :max="hardLimit"
      :placeholder="hardLimit?.toString()"
      :disabled="!enabled"
      class="input"
      :class="!enabled && 'cursor-not-allowed opacity-50'"
      :aria-describedby="id + '-hint'"
    />
    <p :id="id + '-hint'" class="input-hint">{{ t('admin.accounts.softConcurrencyHint') }}</p>
  </div>
</template>
