<template>
  <div class="mb-4 flex flex-col gap-3 rounded-lg bg-primary-50 p-3 dark:bg-primary-900/20 lg:flex-row lg:items-center lg:justify-between">
    <div class="flex flex-wrap items-center gap-2">
      <span v-if="allResultsSelected" class="text-sm font-medium text-primary-900 dark:text-primary-100">
        {{ t('admin.accounts.bulkActions.selectedAll', { count: selectedIds.length }) }}
      </span>
      <span v-else-if="selectedIds.length > 0" class="text-sm font-medium text-primary-900 dark:text-primary-100">
        {{ t('admin.accounts.bulkActions.selected', { count: selectedIds.length }) }}
      </span>
      <span v-else class="text-sm font-medium text-primary-900 dark:text-primary-100">
        {{ t('admin.accounts.bulkEdit.title') }}
      </span>
      <template v-if="selectedIds.length > 0">
        <button
          @click="$emit('select-page')"
          class="text-xs font-medium text-primary-700 hover:text-primary-800 dark:text-primary-300 dark:hover:text-primary-200"
        >
          {{ t('admin.accounts.bulkActions.selectCurrentPage') }}
        </button>
      </template>
      <template v-if="!allResultsSelected && totalResults > selectedIds.length">
        <span v-if="selectedIds.length > 0" class="text-gray-300 dark:text-primary-800">•</span>
        <button
          :disabled="selectingAll"
          @click="$emit('select-all-results')"
          class="text-xs font-medium text-primary-700 hover:text-primary-800 disabled:cursor-not-allowed disabled:opacity-60 dark:text-primary-300 dark:hover:text-primary-200"
        >
          {{
            selectingAll
              ? t('admin.accounts.bulkActions.selectingAll')
              : t('admin.accounts.bulkActions.selectAllResults', { count: totalResults })
          }}
        </button>
      </template>
      <template v-if="selectedIds.length > 0">
        <span class="text-gray-300 dark:text-primary-800">•</span>
        <button
          @click="$emit('clear')"
          class="text-xs font-medium text-primary-700 hover:text-primary-800 dark:text-primary-300 dark:hover:text-primary-200"
        >
          {{ t('admin.accounts.bulkActions.clear') }}
        </button>
      </template>
    </div>
    <div class="flex flex-wrap items-center gap-2 lg:justify-end">
      <template v-if="selectedIds.length > 0">
        <button @click="$emit('delete')" class="btn btn-danger btn-sm whitespace-nowrap">{{ t('admin.accounts.bulkActions.delete') }}</button>
        <button @click="$emit('reset-status')" class="btn btn-secondary btn-sm whitespace-nowrap">{{ t('admin.accounts.bulkActions.resetStatus') }}</button>
        <button @click="$emit('refresh-token')" class="btn btn-secondary btn-sm whitespace-nowrap">{{ t('admin.accounts.bulkActions.refreshToken') }}</button>
        <button @click="$emit('probe-upstream-billing')" class="btn btn-secondary btn-sm whitespace-nowrap">{{ t('admin.accounts.bulkActions.probeUpstreamBilling') }}</button>
        <button @click="$emit('toggle-schedulable', true)" class="btn btn-success btn-sm whitespace-nowrap">{{ t('admin.accounts.bulkActions.enableScheduling') }}</button>
        <button @click="$emit('toggle-schedulable', false)" class="btn btn-warning btn-sm whitespace-nowrap">{{ t('admin.accounts.bulkActions.disableScheduling') }}</button>
        <template v-if="canToggleOpenAIFast">
          <button
            type="button"
            data-testid="bulk-enable-openai-fast"
            :title="openAIFastActionTooltip"
            @click="$emit('toggle-openai-fast', true)"
            class="btn btn-secondary btn-sm whitespace-nowrap"
          >
            {{ enableOpenAIFastLabel }}
          </button>
          <button
            type="button"
            data-testid="bulk-disable-openai-fast"
            :title="openAIFastActionTooltip"
            @click="$emit('toggle-openai-fast', false)"
            class="btn btn-secondary btn-sm whitespace-nowrap"
          >
            {{ disableOpenAIFastLabel }}
          </button>
        </template>
        <button @click="$emit('edit-selected')" class="btn btn-primary btn-sm whitespace-nowrap">{{ t('admin.accounts.bulkActions.edit') }}</button>
      </template>
      <button @click="$emit('edit-filtered')" class="btn btn-primary btn-sm whitespace-nowrap">
        {{ t('admin.accounts.bulkEdit.submit') }}
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

const props = defineProps<{
  selectedIds: number[]
  totalResults: number
  selectingAll: boolean
  allResultsSelected: boolean
  canToggleOpenAIFast?: boolean
  openAIFastEligibleCount?: number | null
  openAIFastSkippedCount?: number | null
}>()

defineEmits([
  'delete',
  'edit-selected',
  'edit-filtered',
  'clear',
  'select-page',
  'select-all-results',
  'toggle-schedulable',
  'toggle-openai-fast',
  'reset-status',
  'refresh-token',
  'probe-upstream-billing'
])

const { t } = useI18n()

const hasKnownMixedFastSelection = computed(
  () =>
    typeof props.openAIFastEligibleCount === 'number' &&
    typeof props.openAIFastSkippedCount === 'number' &&
    props.openAIFastEligibleCount > 0 &&
    props.openAIFastSkippedCount > 0
)

const enableOpenAIFastLabel = computed(() =>
  hasKnownMixedFastSelection.value
    ? `${t('admin.accounts.bulkActions.enableOpenAIFast')} (${props.openAIFastEligibleCount})`
    : t('admin.accounts.bulkActions.enableOpenAIFast')
)

const disableOpenAIFastLabel = computed(() =>
  hasKnownMixedFastSelection.value
    ? `${t('admin.accounts.bulkActions.disableOpenAIFast')} (${props.openAIFastEligibleCount})`
    : t('admin.accounts.bulkActions.disableOpenAIFast')
)

const openAIFastActionTooltip = computed(() => {
  if (hasKnownMixedFastSelection.value) {
    return t('admin.accounts.bulkActions.openaiFastMixedHint', {
      eligible: props.openAIFastEligibleCount,
      skipped: props.openAIFastSkippedCount
    })
  }
  return t('admin.accounts.bulkActions.openaiFastHint')
})
</script>
