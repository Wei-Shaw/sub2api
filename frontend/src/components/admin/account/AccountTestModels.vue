<template>
  <div class="space-y-2">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <label for="test-model-filter" class="text-sm font-medium">
        {{ t('admin.accounts.selectTestModel') }}
      </label>
      <input
        id="test-model-filter"
        v-model="query"
        type="search"
        class="input max-w-xs"
        :placeholder="t('admin.accounts.batchTest.filter')"
      />
    </div>
    <div class="flex flex-wrap items-center gap-2 text-xs">
      <button
        type="button"
        class="btn btn-primary btn-sm"
        :disabled="busy || !visible.length"
        @click="emit('run', visible.map(m => m.id))"
      >
        {{ t(query.trim() ? 'admin.accounts.batchTest.filtered' : 'admin.accounts.batchTest.all', { count: visible.length }) }}
      </button>
      <button
        type="button"
        class="btn btn-secondary btn-sm"
        :disabled="busy || !successful.length"
        @click="selected = successful"
      >
        {{ t('admin.accounts.batchTest.selectSuccessful', { count: successful.length }) }}
      </button>
      <span>{{ t('admin.accounts.batchTest.selected', { count: selected.length }) }}</span>
    </div>
    <div class="max-h-64 overflow-auto rounded-lg border border-gray-200 dark:border-dark-600">
      <table class="w-full text-left text-sm">
        <thead class="sticky top-0 bg-gray-50 text-xs dark:bg-dark-700">
          <tr>
            <th class="w-9 p-2">
              <input
                type="checkbox"
                :aria-label="t('common.selectAll')"
                :checked="allChecked"
                :indeterminate="checkedCount > 0 && !allChecked"
                :disabled="busy || !visible.length"
                @change="toggleVisible"
              />
            </th>
            <th class="p-2">{{ t('admin.accounts.testModel') }}</th>
            <th class="p-2">{{ t('common.status') }}</th>
            <th class="p-2">{{ t('admin.accounts.batchTest.result') }}</th>
            <th class="p-2">{{ t('common.actions') }}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-600">
          <tr v-for="model in visible" :key="model.id">
            <td class="p-2">
              <input v-model="selected" type="checkbox" :value="model.id" :aria-label="model.id" :disabled="busy" />
            </td>
            <td class="break-all p-2" :title="model.display_name">{{ model.id }}</td>
            <td class="whitespace-nowrap p-2 text-xs">
              <span v-if="active === model.id">{{ t('admin.accounts.testing') }}</span>
              <span v-else-if="results.get(model.id)?.success" class="text-green-600">{{ t('common.success') }}</span>
              <span v-else-if="results.has(model.id)" class="text-red-500">{{ t('common.error') }}</span>
              <span v-else>{{ t('admin.accounts.batchTest.untested') }}</span>
            </td>
            <td class="max-w-xs break-words p-2 text-xs">{{ results.get(model.id)?.message || '–' }}</td>
            <td class="p-2">
              <button
                type="button"
                class="rounded p-1 hover:text-primary-500 disabled:opacity-50"
                :aria-label="t('admin.accounts.batchTest.runOne', { model: model.id })"
                :disabled="busy"
                @click="emit('run', [model.id])"
              >
                <Icon name="play" size="sm" />
              </button>
            </td>
          </tr>
          <tr v-if="!visible.length">
            <td colspan="5" class="p-3 text-center">{{ t('admin.accounts.batchTest.empty') }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import type { ClaudeModel } from '@/types'

const { t } = useI18n()
const props = defineProps<{
  models: ClaudeModel[]
  results: Map<string, { success: boolean; message: string }>
  busy: boolean
  active: string
}>()
const selected = defineModel<string[]>({ required: true })
const emit = defineEmits<{ run: [ids: string[]] }>()
const query = ref('')
const visible = computed(() => {
  const term = query.value.trim().toLowerCase()
  return props.models.filter(m => [m.id, m.display_name].some(name => name?.toLowerCase().includes(term)))
})
const successful = computed(() => props.models.filter(m => props.results.get(m.id)?.success).map(m => m.id))
const checkedCount = computed(() => visible.value.filter(m => selected.value.includes(m.id)).length)
const allChecked = computed(() => visible.value.length > 0 && checkedCount.value === visible.value.length)

function toggleVisible() {
  const ids = new Set(selected.value)
  for (const model of visible.value) {
    if (allChecked.value) ids.delete(model.id)
    else ids.add(model.id)
  }
  selected.value = [...ids]
}
</script>
