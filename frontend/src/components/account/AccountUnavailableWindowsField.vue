<template>
  <fieldset class="space-y-3 rounded-lg border border-gray-200 p-4 dark:border-dark-700">
    <legend class="px-1 text-sm font-medium text-gray-900 dark:text-gray-100">
      {{ t('admin.accounts.unavailableWindows.title') }}
    </legend>
    <p class="input-hint mt-0">{{ t('admin.accounts.unavailableWindows.hint') }}</p>

    <fieldset
      v-for="(window, index) in model"
      :key="index"
      class="space-y-3 border-t border-gray-200 pt-3 dark:border-dark-700"
      :aria-label="t('admin.accounts.unavailableWindows.windowLabel', { index: index + 1 })"
    >
      <div class="flex flex-wrap items-center gap-2">
        <button
          v-for="(label, day) in weekdays"
          :key="day"
          type="button"
          class="rounded-md border px-2.5 py-1 text-sm"
          :class="window.days.includes(day + 1)
            ? 'border-primary-500 bg-primary-50 text-primary-700 dark:bg-primary-900/30 dark:text-primary-300'
            : 'border-gray-200 text-gray-600 dark:border-dark-600 dark:text-gray-300'"
          :aria-pressed="window.days.includes(day + 1)"
          @click="setDay(index, day + 1)"
        >{{ t(label) }}</button>
      </div>
      <div class="flex flex-wrap items-end gap-3">
        <label class="min-w-24 flex-1">
          <span class="input-label">{{ t('admin.accounts.unavailableWindows.start') }}</span>
          <input class="input" type="time" required :value="window.start" @input="setTime(index, 'start', $event)" />
        </label>
        <label class="min-w-24 flex-1">
          <span class="input-label">{{ t('admin.accounts.unavailableWindows.end') }}</span>
          <input class="input" type="time" required :value="window.end" @input="setTime(index, 'end', $event)" />
        </label>
        <button type="button" class="btn btn-secondary" @click="remove(index)">
          {{ t('admin.accounts.unavailableWindows.remove') }}
        </button>
      </div>
    </fieldset>

    <button type="button" class="btn btn-secondary" :disabled="model.length >= 32" @click="add">
      {{ t('admin.accounts.unavailableWindows.add') }}
    </button>
  </fieldset>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { AccountUnavailableWindow } from '@/types'

const model = defineModel<AccountUnavailableWindow[]>({ required: true })
const { t } = useI18n()
const weekdays = [
  'admin.accounts.unavailableWindows.day1',
  'admin.accounts.unavailableWindows.day2',
  'admin.accounts.unavailableWindows.day3',
  'admin.accounts.unavailableWindows.day4',
  'admin.accounts.unavailableWindows.day5',
  'admin.accounts.unavailableWindows.day6',
  'admin.accounts.unavailableWindows.day7',
]

function update(index: number, change: Partial<AccountUnavailableWindow>) {
  model.value = model.value.map((window, i) => i === index ? { ...window, ...change } : window)
}

function setDay(index: number, day: number) {
  const days = model.value[index].days
  update(index, {
    days: days.includes(day) ? days.filter(value => value !== day) : [...days, day].sort(),
  })
}

function setTime(index: number, field: 'start' | 'end', event: Event) {
  update(index, { [field]: (event.target as HTMLInputElement).value })
}

function add() {
  model.value = [...model.value, { days: [], start: '08:00', end: '12:00' }]
}

function remove(index: number) {
  model.value = model.value.filter((_, i) => i !== index)
}
</script>
