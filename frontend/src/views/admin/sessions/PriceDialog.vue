<template>
  <BaseDialog :title="tr('prices')" :show="true" width="wide" @close="emit('close')">
    <p class="mb-1 text-sm text-gray-600 dark:text-dark-300">{{ tr('priceNote') }}</p>
    <p class="mb-4 text-xs text-gray-500">{{ tr('estimatesHint') }}</p>
    <div class="max-h-[52dvh] overflow-auto">
      <table class="table">
        <thead>
          <tr>
            <th>{{ tr('prefix') }}</th>
            <th>{{ tr('input') }}</th>
            <th>{{ tr('cache') }}</th>
            <th>{{ tr('output') }}</th>
            <th />
          </tr>
        </thead>
        <tbody>
          <tr v-for="(row, i) in draft" :key="i">
            <td>
              <input
                class="input min-w-48"
                v-model.trim="row.prefix"
                :aria-label="tr('prefix')"
                maxlength="140"
              />
            </td>
            <td v-for="key in fields" :key="key">
              <input
                class="input min-w-24"
                type="number"
                min="0"
                max="1000000000"
                step="any"
                v-model.number="row[key]"
                :aria-label="tr(key === 'cached' ? 'cache' : key)"
                :placeholder="hint(row.prefix, key)"
              />
            </td>
            <td>
              <button
                class="btn btn-ghost btn-sm"
                :aria-label="tr('remove')"
                @click="draft.splice(i, 1)"
              >
                <Icon name="trash" size="sm" />
              </button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <button class="btn btn-secondary btn-sm mt-3" @click="draft.unshift(blank(''))">
      <Icon name="plus" size="sm" />{{ tr('addPrice') }}
    </button>
    <p v-if="error" role="alert" class="mt-2 text-sm text-red-500">{{ tr(error) }}</p>
    <template #footer>
      <button class="btn btn-secondary" @click="emit('close')">{{ tr('cancel') }}</button>
      <button class="btn btn-primary" :disabled="saving" @click="save">{{ tr('save') }}</button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { sessionsAPI, type ModelPrice } from '@/api/admin/sessions'
import { useAppStore } from '@/stores/app'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'

type PriceField = 'input' | 'cached' | 'output'
type Draft = { prefix: string } & Record<PriceField, number | ''>
const props = defineProps<{ prices: ModelPrice[]; catalog: Record<string, ModelPrice> }>()
const emit = defineEmits<{ close: []; saved: [prices: ModelPrice[]] }>()
const app = useAppStore()
const { t } = useI18n()
const tr = (key: string) => t('admin.sessions.' + key)
const fields = ['input', 'cached', 'output'] as const
const saving = ref(false)
const error = ref('')
const blank = (prefix: string): Draft => ({ prefix, input: '', cached: '', output: '' })
const draft = ref<Draft[]>([
  ...props.prices.map((p) => ({ ...p })),
  ...Object.keys(props.catalog)
    .filter((model) => !props.prices.some((p) => p.prefix.toLowerCase() === model.toLowerCase()))
    .sort()
    .map(blank)
])
if (!draft.value.length) draft.value.push(blank(''))
function hint(prefix: string, key: PriceField) {
  const n = props.catalog[prefix]?.[key]
  return n === undefined ? '—' : String(+n.toFixed(6))
}
async function save() {
  const values: ModelPrice[] = []
  const seen = new Set<string>()
  for (const row of draft.value) {
    if (fields.every((k) => row[k] === '')) continue
    const prefix = row.prefix.trim().toLowerCase()
    if (
      !prefix ||
      seen.has(prefix) ||
      fields.some(
        (k) => typeof row[k] !== 'number' || !Number.isFinite(row[k]) || Number(row[k]) < 0
      )
    ) {
      error.value = 'invalidPrice'
      return
    }
    seen.add(prefix)
    values.push({
      prefix,
      input: Number(row.input),
      cached: Number(row.cached),
      output: Number(row.output)
    })
  }
  saving.value = true
  try {
    emit('saved', await sessionsAPI.savePrices(values))
    app.showSuccess(tr('saved'))
  } catch {
    error.value = 'failedSave'
  } finally {
    saving.value = false
  }
}
</script>
