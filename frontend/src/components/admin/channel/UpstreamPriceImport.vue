<template>
  <div class="mb-2 rounded-lg bg-gray-50 p-3 text-xs dark:bg-dark-800">
    <button type="button" class="font-medium text-primary-600 disabled:opacity-50" :disabled="busy" @click="load">
      {{ busy ? t('common.loading') : t('admin.channels.form.previewCosts') }}
    </button>
    <p v-if="error" class="mt-2 text-red-600">{{ error }}</p>
    <div v-if="preview" class="mt-2 space-y-2">
      <p>{{ preview.group_name }} · {{ t('admin.channels.form.costRates', { upstream: preview.rate_multiplier, local: preview.account_rate }) }}</p>
      <p v-if="preview.rate_multiplier !== preview.account_rate" class="text-amber-600">{{ t('admin.channels.form.costRateMismatch') }}</p>
      <p>{{ t('admin.channels.form.costScope') }}</p>
      <div class="max-h-56 overflow-auto">
        <table class="w-full text-left tabular-nums">
          <thead><tr>
            <th>{{ t('admin.channels.form.costModel') }}</th>
            <th>{{ t('admin.channels.form.costBefore') }}</th>
            <th>{{ t('admin.channels.form.costAfter') }}</th>
          </tr></thead>
          <tbody>
            <tr v-for="entry in incoming" :key="entry.models[0]" class="border-t dark:border-dark-600">
              <td class="py-1 pr-2">{{ entry.models[0] }}</td>
              <td class="pr-2">{{ prices(current.find(p => p.models.includes(entry.models[0]))) }}</td>
              <td>{{ prices(entry) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-if="preview.skipped.length">{{ t('admin.channels.form.costSkipped') }} {{ preview.skipped.join(', ') }}</p>
      <p v-if="!merged" class="text-red-600">{{ t('admin.channels.form.costConflict') }}</p>
      <div class="flex gap-3">
        <button type="button" class="btn btn-primary btn-sm" :disabled="!merged" @click="apply">{{ t('admin.channels.form.applyCosts') }}</button>
        <button type="button" @click="preview = null">{{ t('common.cancel') }}</button>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { previewUpstreamPricing, type UpstreamPricingPreview } from '@/api/admin/channels'
import { extractApiErrorMessage } from '@/utils/apiError'
import { accountPriceToForm, mergeUpstreamPricing } from './upstreamPricing'
import type { PricingFormEntry } from './types'

const props = defineProps<{ accountId: number; platform: string; current: PricingFormEntry[] }>()
const emit = defineEmits<{ apply: [entries: PricingFormEntry[]] }>()
const { t } = useI18n()
const busy = ref(false)
const error = ref('')
const preview = ref<UpstreamPricingPreview | null>(null)
const incoming = computed(() => (preview.value?.pricing ?? []).map(accountPriceToForm))
const merged = computed(() => incoming.value.length ? mergeUpstreamPricing(props.current, incoming.value) : null)

function prices(p?: PricingFormEntry) {
  if (!p) return '—'
  if (p.billing_mode !== 'token') return p.billing_mode
  return [p.input_price, p.output_price, p.cache_read_price, p.cache_write_price, p.intervals.length]
    .map(value => value ?? '—').join(' / ')
}

async function load() {
  preview.value = null
  error.value = ''
  busy.value = true
  try {
    const result = await previewUpstreamPricing(props.accountId)
    if (!result.pricing.length || result.pricing.some(p => p.platform !== props.platform)) {
      error.value = t('admin.channels.form.costPlatformMismatch')
      return
    }
    preview.value = result
  } catch (err) {
    error.value = extractApiErrorMessage(err, t('admin.channels.form.syncModelsError'))
  } finally {
    busy.value = false
  }
}

function apply() {
  if (!merged.value) return
  emit('apply', merged.value)
  preview.value = null
}
</script>
