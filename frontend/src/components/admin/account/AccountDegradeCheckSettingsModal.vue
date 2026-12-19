<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.degradeCheck.autoTitle')"
    width="narrow"
    @close="handleClose"
  >
    <div class="space-y-4">
      <p class="text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.degradeCheck.autoDescription') }}
      </p>

      <div v-if="loading" class="flex items-center justify-center py-6">
        <svg class="h-5 w-5 animate-spin text-gray-400" fill="none" viewBox="0 0 24 24">
          <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
          <path
            class="opacity-75"
            fill="currentColor"
            d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"
          ></path>
        </svg>
      </div>

      <div v-else class="space-y-4">
        <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
          <input
            v-model="enabled"
            type="checkbox"
            class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
            :disabled="saving"
          />
          <span>{{ t('admin.accounts.degradeCheck.autoEnabled') }}</span>
        </label>

        <div class="space-y-1.5">
          <label class="text-sm font-medium text-gray-700 dark:text-gray-300" for="degrade-auto-interval">
            {{ t('admin.accounts.degradeCheck.autoInterval') }}
          </label>
          <input
            id="degrade-auto-interval"
            v-model.number="intervalMinutes"
            type="number"
            min="5"
            max="10080"
            class="input w-full"
            :disabled="saving"
          />
          <p class="text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.accounts.degradeCheck.autoIntervalHint') }}
          </p>
        </div>

        <div class="space-y-1.5">
          <label class="text-sm font-medium text-gray-700 dark:text-gray-300" for="degrade-auto-model">
            {{ t('admin.accounts.degradeCheck.autoModel') }}
          </label>
          <input
            id="degrade-auto-model"
            v-model="model"
            class="input w-full"
            :placeholder="t('admin.accounts.degradeCheck.autoModelPlaceholder')"
            :disabled="saving"
          />
          <p v-if="modelError" class="text-xs text-red-600 dark:text-red-400">{{ modelError }}</p>
        </div>

        <p class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.degradeCheck.autoActionHint') }}
        </p>
      </div>
    </div>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button type="button" class="btn btn-secondary" :disabled="saving" @click="handleClose">
          {{ t('common.close') }}
        </button>
        <button type="button" class="btn btn-primary" :disabled="saving || loading" @click="save">
          {{ t('admin.accounts.degradeCheck.autoSave') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { adminAPI } from '@/api/admin'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{ show: boolean }>()
const emit = defineEmits<{ close: [] }>()

const { t } = useI18n()
const appStore = useAppStore()

const loading = ref(false)
const saving = ref(false)
const enabled = ref(false)
const intervalMinutes = ref(60)
const model = ref('')
const modelError = ref('')

let requestVersion = 0

const load = async () => {
  const version = ++requestVersion
  loading.value = true
  modelError.value = ''
  try {
    const settings = await adminAPI.accounts.getDegradeCheckAutoSettings()
    if (version !== requestVersion) return
    enabled.value = settings.enabled
    intervalMinutes.value = settings.interval_minutes || 60
    model.value = settings.model || ''
  } catch (error) {
    if (version !== requestVersion) return
    appStore.showError(extractApiErrorMessage(error, t('admin.accounts.degradeCheck.autoLoadFailed')))
  } finally {
    if (version === requestVersion) loading.value = false
  }
}

const save = async () => {
  if (enabled.value && !model.value.trim()) {
    modelError.value = t('admin.accounts.degradeCheck.autoModelRequired')
    return
  }
  modelError.value = ''
  saving.value = true
  try {
    const updated = await adminAPI.accounts.updateDegradeCheckAutoSettings({
      enabled: enabled.value,
      interval_minutes: Number(intervalMinutes.value) || 60,
      model: model.value.trim()
    })
    enabled.value = updated.enabled
    intervalMinutes.value = updated.interval_minutes
    model.value = updated.model
    appStore.showSuccess(t('admin.accounts.degradeCheck.autoSaved'))
    emit('close')
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('admin.accounts.degradeCheck.autoSaveFailed')))
  } finally {
    saving.value = false
  }
}

const handleClose = () => {
  requestVersion++
  emit('close')
}

watch(
  () => props.show,
  (visible) => {
    if (visible) {
      load()
      return
    }
    requestVersion++
  }
)
</script>
