<template>
  <div
    :class="[
      'mb-3 rounded-xl border transition-colors',
      selectedIds.length > 0
        ? 'flex flex-col gap-3 border-primary-200/80 bg-primary-50/90 p-3 dark:border-primary-800/60 dark:bg-primary-900/20 lg:flex-row lg:items-center lg:justify-between'
        : 'flex flex-wrap items-center justify-between gap-2 border-gray-200/80 bg-white px-3 py-2 shadow-sm dark:border-dark-700 dark:bg-dark-800/80'
    ]"
  >
    <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1">
      <span
        v-if="allResultsSelected"
        class="text-sm font-semibold text-primary-900 dark:text-primary-100"
      >
        {{ t('admin.accounts.bulkActions.selectedAll', { count: selectedIds.length }) }}
      </span>
      <span
        v-else-if="selectedIds.length > 0"
        class="text-sm font-semibold text-primary-900 dark:text-primary-100"
      >
        {{ t('admin.accounts.bulkActions.selected', { count: selectedIds.length }) }}
      </span>
      <span
        v-else
        :class="[
          'text-xs font-medium text-gray-500 dark:text-dark-400 sm:text-sm',
          totalResults > 0 && 'hidden sm:inline'
        ]"
      >
        {{ t('admin.accounts.bulkEdit.title') }}
      </span>

      <template v-if="selectedIds.length > 0">
        <button
          type="button"
          @click="$emit('select-page')"
          class="text-xs font-medium text-primary-700 hover:text-primary-800 dark:text-primary-300 dark:hover:text-primary-200"
        >
          {{ t('admin.accounts.bulkActions.selectCurrentPage') }}
        </button>
      </template>

      <template v-if="!allResultsSelected && totalResults > selectedIds.length">
        <span v-if="selectedIds.length > 0" class="text-primary-300 dark:text-primary-700">·</span>
        <button
          type="button"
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
        <span class="text-primary-300 dark:text-primary-700">·</span>
        <button
          type="button"
          @click="$emit('clear')"
          class="text-xs font-medium text-primary-700 hover:text-primary-800 dark:text-primary-300 dark:hover:text-primary-200"
        >
          {{ t('admin.accounts.bulkActions.clear') }}
        </button>
      </template>
    </div>

    <div
      :class="[
        selectedIds.length > 0
          ? 'grid grid-cols-2 gap-2 sm:flex sm:flex-wrap sm:items-center lg:justify-end'
          : 'flex items-center justify-end gap-2'
      ]"
    >
      <template v-if="selectedIds.length > 0">
        <button
          type="button"
          @click="$emit('edit-selected')"
          class="btn btn-primary btn-sm min-h-[36px] whitespace-nowrap sm:order-7"
        >
          {{ t('admin.accounts.bulkActions.edit') }}
        </button>
        <button
          type="button"
          @click="$emit('edit-filtered')"
          class="btn btn-secondary btn-sm min-h-[36px] whitespace-nowrap sm:order-8"
        >
          {{ t('admin.accounts.bulkEdit.submit') }}
        </button>
        <button
          type="button"
          @click="$emit('toggle-schedulable', true)"
          class="btn btn-success btn-sm min-h-[36px] whitespace-nowrap sm:order-5"
        >
          {{ t('admin.accounts.bulkActions.enableScheduling') }}
        </button>
        <button
          type="button"
          @click="$emit('toggle-schedulable', false)"
          class="btn btn-warning btn-sm min-h-[36px] whitespace-nowrap sm:order-6"
        >
          {{ t('admin.accounts.bulkActions.disableScheduling') }}
        </button>
        <button
          type="button"
          @click="$emit('reset-status')"
          class="btn btn-secondary btn-sm min-h-[36px] whitespace-nowrap sm:order-2"
        >
          {{ t('admin.accounts.bulkActions.resetStatus') }}
        </button>
        <button
          type="button"
          @click="$emit('refresh-token')"
          class="btn btn-secondary btn-sm min-h-[36px] whitespace-nowrap sm:order-3"
        >
          {{ t('admin.accounts.bulkActions.refreshToken') }}
        </button>
        <button
          type="button"
          @click="$emit('probe-upstream-billing')"
          class="btn btn-secondary btn-sm min-h-[36px] whitespace-nowrap sm:order-4"
        >
          {{ t('admin.accounts.bulkActions.probeUpstreamBilling') }}
        </button>
        <button
          type="button"
          @click="$emit('delete')"
          class="btn btn-danger btn-sm min-h-[36px] whitespace-nowrap sm:order-1"
        >
          {{ t('admin.accounts.bulkActions.delete') }}
        </button>
      </template>
      <button
        v-else
        type="button"
        @click="$emit('edit-filtered')"
        class="btn btn-secondary btn-sm whitespace-nowrap"
      >
        {{ t('admin.accounts.bulkEdit.submit') }}
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'

defineProps<{
  selectedIds: number[]
  totalResults: number
  selectingAll: boolean
  allResultsSelected: boolean
}>()

defineEmits([
  'delete',
  'edit-selected',
  'edit-filtered',
  'clear',
  'select-page',
  'select-all-results',
  'toggle-schedulable',
  'reset-status',
  'refresh-token',
  'probe-upstream-billing'
])

const { t } = useI18n()
</script>
