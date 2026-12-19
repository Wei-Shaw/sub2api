<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

// Opt-in for the backend job that probes new upstream models on this account and
// adds an identity mapping only when the probe succeeds. The state is written by
// the job (extra.model_mapping_auto_extend_state) and shown read-only here.
const props = defineProps<{
  state?: unknown
}>()
const model = defineModel<boolean>({ default: false })
const { t } = useI18n()

const lastRun = computed(() => {
  const state = props.state as { checked_at?: unknown; last_added?: unknown } | undefined
  const checkedAt = typeof state?.checked_at === 'string' ? state.checked_at : ''
  if (!checkedAt) return ''
  const added = Array.isArray(state?.last_added)
    ? state.last_added.filter((m): m is string => typeof m === 'string')
    : []
  return t('admin.accounts.modelMappingAutoExtendLastRun', {
    time: new Date(checkedAt).toLocaleString(),
    models: added.length ? added.join(', ') : '-'
  })
})
</script>

<template>
  <div class="border-t border-gray-200 pt-4 dark:border-dark-600">
    <div class="flex items-center justify-between">
      <div>
        <label class="input-label mb-0">{{ t('admin.accounts.modelMappingAutoExtend') }}</label>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.modelMappingAutoExtendDesc') }}
        </p>
        <p v-if="lastRun" class="mt-1 text-xs text-gray-500 dark:text-gray-400" data-testid="model-mapping-auto-extend-last-run">
          {{ lastRun }}
        </p>
      </div>
      <button
        type="button"
        role="switch"
        :aria-checked="model"
        data-testid="model-mapping-auto-extend-toggle"
        @click="model = !model"
        :class="[
          'relative inline-flex h-6 w-11 flex-shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors duration-200 ease-in-out focus:outline-none focus:ring-2 focus:ring-primary-500 focus:ring-offset-2',
          model ? 'bg-primary-600' : 'bg-gray-200 dark:bg-dark-600'
        ]"
      >
        <span
          :class="[
            'pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white shadow ring-0 transition duration-200 ease-in-out',
            model ? 'translate-x-5' : 'translate-x-0'
          ]"
        />
      </button>
    </div>
  </div>
</template>
