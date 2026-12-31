<template>
  <section class="mb-3 space-y-2 text-xs text-gray-700 dark:text-gray-300">
    <div class="flex flex-wrap items-center gap-2">
      <button v-if="canSync" type="button" data-testid="sync-upstream-models" class="btn btn-secondary btn-sm"
        :disabled="busy" @click="emit('sync')">
        {{ t(syncing ? 'admin.accounts.syncUpstreamModelsLoading' : 'admin.accounts.syncUpstreamModels') }}
      </button>
      <template v-if="accountId">
        <button v-if="controller" type="button" class="btn btn-secondary btn-sm" @click="stop">
          {{ label('stop') }} ({{ results.size }}/{{ targets.length }})
        </button>
        <button v-else type="button" class="btn btn-secondary btn-sm" data-testid="probe-models"
          :disabled="syncing || !targets.length" @click="run">
          {{ t('admin.accounts.probe.run', { count: targets.length }) }}
        </button>
        <button type="button" class="btn btn-primary btn-sm" data-testid="only-passed"
          :disabled="busy || !passed.length" @click="selectPassed">
          {{ label('onlyPassed') }}
        </button>
      </template>
      <button type="button" class="btn btn-secondary btn-sm text-red-600" :disabled="busy || !existing.length"
        @click="emit('change', [])">{{ label('clear') }}</button>
    </div>
    <p v-if="accountId && targets.length" class="text-amber-700 dark:text-amber-400">{{ label('cost') }}</p>
    <div v-if="accountId" class="flex flex-wrap items-center gap-x-3 gap-y-1" aria-live="polite">
      <strong>{{ t('admin.accounts.selectedModels', { count: existing.length }) }}</strong>
      <span v-if="!existing.length && !mappings?.length" class="text-amber-700 dark:text-amber-400">{{ t('admin.accounts.supportsAllModels') }}</span>
      <span class="text-green-700 dark:text-green-400">{{ label('passed') }} {{ passed.length }}</span>
      <span class="text-red-600 dark:text-red-400">{{ label('failed') }} {{ results.size - passed.length }}</span>
      <span>{{ label('skipped') }} {{ models.length - targets.length }}</span>
      <span>{{ label('pending') }} {{ targets.length - results.size }}</span>
    </div>
    <p v-if="passed.length && !busy && passed.length < models.length" class="text-amber-700 dark:text-amber-400">{{ label('partial') }}</p>
    <div class="overflow-hidden rounded-lg border border-gray-200 dark:border-dark-500">
      <input v-model="query" type="search" class="input w-full rounded-none border-0 text-sm"
        :aria-label="t('admin.accounts.searchModels')" :placeholder="t('admin.accounts.searchModels')" @keydown.enter.prevent />
      <ul class="max-h-64 divide-y divide-gray-100 overflow-y-auto border-t border-gray-200 dark:divide-dark-600 dark:border-dark-500">
        <li v-for="model in visible" :key="model" class="flex items-center px-3 hover:bg-gray-50 dark:hover:bg-dark-700">
          <label class="flex min-w-0 flex-1 cursor-pointer items-center gap-2 py-2">
            <input type="checkbox" :checked="existing.includes(model)" :disabled="busy || !!conflict(model)"
              :value="model" @change="emit('toggle', model)" />
            <span class="min-w-0 flex-1 break-all text-sm">{{ model }}</span>
            <span v-if="accountId || conflict(model)" class="shrink-0"
              :class="results.get(model) === 'passed' ? 'text-green-700 dark:text-green-400' : results.has(model) ? 'text-red-600 dark:text-red-400' : 'text-gray-500 dark:text-gray-400'">
              {{ label(status(model)) }}
            </span>
          </label>
          <button type="button" class="ml-2 p-1 text-gray-400 hover:text-primary-600"
            :title="t('common.copy') + ' ' + model" :aria-label="t('common.copy') + ' ' + model" @click="emit('copy', model)">
            <Icon name="copy" size="sm" />
          </button>
        </li>
        <li v-if="!visible.length" class="p-3 text-center">{{ t('admin.accounts.noMatchingModels') }}</li>
      </ul>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { probeModel, type ProbeResult } from './modelProbe'

const props = defineProps<{
  accountId?: number
  existing: string[]
  candidates: string[]
  mappings?: { from: string; to: string }[]
  canSync?: boolean
  syncing?: boolean
  presets?: string[]
}>()
const emit = defineEmits<{
  change: [models: string[]]
  toggle: [model: string]
  copy: [model: string]
  sync: []
}>()
const { t } = useI18n()
const label = (key: string) => t('admin.accounts.probe.' + key)
const controller = shallowRef<AbortController>()
const busy = computed(() => !!controller.value || props.syncing)
const results = ref(new Map<string, ProbeResult>())
const active = ref('')
const query = ref('')
// Keep unchecked models available for reselection until the account or catalog changes.
const models = ref<string[]>([])
const conflict = (id: string) => props.mappings?.some(m => m.from.trim() === id && m.to.trim() && m.to.trim() !== id)
const skipped = (id: string) => /\*|image|audio|realtime|video|tts|whisper|embedding|dall-e|sora/i.test(id)
const targets = computed(() => models.value.filter(id => !skipped(id) && !conflict(id)))
const passed = computed(() => targets.value.filter(id => results.value.get(id) === 'passed'))
const visible = computed(() => {
  const filter = query.value.toLowerCase().trim()
  if (!filter && models.value.length) return models.value
  return [...new Set([...models.value, ...(props.presets ?? [])])].filter(id => id.toLowerCase().includes(filter))
})

function status(id: string) {
  if (conflict(id)) return 'mapped'
  if (skipped(id)) return 'skipped'
  return active.value === id ? 'running' : results.value.get(id) ?? 'pending'
}

function selectPassed() {
  if (busy.value || !passed.value.length) return
  emit('change', [...passed.value, ...props.existing.filter(conflict)])
  query.value = ''
}

function stop() {
  controller.value?.abort()
  controller.value = undefined
  active.value = ''
}

watch([() => props.candidates, () => props.accountId], () => {
  stop()
  results.value.clear()
  query.value = ''
  models.value = [...new Set([...props.candidates, ...props.existing])]
}, { immediate: true })
watch(() => props.existing, ids => {
  models.value = [...new Set([...models.value, ...ids])]
}, { deep: true })
watch(() => props.mappings, () => {
  stop()
  results.value.clear()
}, { deep: true })
onBeforeUnmount(stop)

async function run() {
  const id = props.accountId
  if (!id || busy.value) return
  const batch = new AbortController()
  controller.value = batch
  results.value.clear()
  query.value = ''
  try {
    for (const model of targets.value) {
      active.value = model
      const result = await probeModel(id, model, batch.signal)
      if (batch.signal.aborted) break
      results.value.set(model, result)
      if (result === 'auth' || result === 'limited') break
    }
  } finally {
    if (controller.value === batch) stop()
  }
}

defineExpose({ running: computed(() => !!controller.value) })
</script>
