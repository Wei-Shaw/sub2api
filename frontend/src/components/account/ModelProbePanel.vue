<template>
  <section class="mt-3 space-y-2 text-xs text-gray-700 dark:text-gray-300">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <strong>{{ label('title') }} ({{ models.length }})</strong>
      <button v-if="controller" type="button" class="btn btn-secondary btn-sm" @click="stop">
        {{ label('stop') }} ({{ results.size }}/{{ targets.length }})
      </button>
      <button v-else-if="accountId && targets.length" type="button" class="btn btn-secondary btn-sm" @click="run">
        {{ t('admin.accounts.probe.run', { count: targets.length }) }}
      </button>
    </div>
    <p v-if="accountId && targets.length" class="text-amber-700 dark:text-amber-400">{{ label('cost') }}</p>
    <div v-if="accountId" class="flex flex-wrap items-center gap-3">
      <span>{{ t('admin.accounts.probe.selectedCount', { count: selection.length }) }}</span>
      <button type="button" class="btn btn-secondary btn-sm" :disabled="!!controller || !passed.length" @click="selected = [...passed]">
        {{ t('admin.accounts.probe.onlyPassed', { count: passed.length }) }}
      </button>
      <button type="button" class="text-primary-600" :disabled="!!controller" @click="resetSelection">
        {{ label('restore') }}
      </button>
    </div>
    <ul class="max-h-48 divide-y divide-gray-200 overflow-y-auto dark:divide-dark-500">
      <li v-for="model in models" :key="model">
        <label class="flex items-center gap-2 py-1.5">
          <input v-model="selected" type="checkbox" :value="model" :disabled="!!controller || conflict(model)" />
          <span class="min-w-0 flex-1 break-all">{{ model }}</span>
          <span v-if="existing.includes(model)">{{ label('existing') }}</span>
          <span :class="{ 'text-green-600': results.get(model) === 'passed' }">{{ label(status(model)) }}</span>
        </label>
      </li>
    </ul>
    <p v-if="removals.length" class="break-all text-amber-700 dark:text-amber-400">
      {{ t('admin.accounts.probe.removals', { count: removals.length, names: removals.join(', ') }) }}
    </p>
    <p v-if="!selection.length && existing.length" class="text-red-600">{{ label('empty') }}</p>
    <button type="button" class="btn btn-primary btn-sm" :disabled="!!controller || !selection.length || !changed" @click="apply">
      {{ t('admin.accounts.probe.apply', { count: selection.length }) }}
    </button>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { probeModel, type ProbeResult } from './modelProbe'

const props = defineProps<{
  accountId?: number
  existing: string[]
  candidates: string[]
  mappings?: { from: string; to: string }[]
}>()
const emit = defineEmits<{ apply: [models: string[]] }>()
const { t } = useI18n()
const label = (key: string) => t('admin.accounts.probe.' + key)
const controller = shallowRef<AbortController>()
const results = ref(new Map<string, ProbeResult>())
const selected = ref<string[]>([...props.existing])
const active = ref('')
const models = computed(() => [...new Set([...props.candidates, ...props.existing])])
const conflict = (id: string) => props.mappings?.some(m => m.from.trim() === id && m.to.trim() && m.to.trim() !== id)
const skipped = (id: string) => /\*|image|audio|realtime|video|tts|whisper|embedding|dall-e|sora/i.test(id)
const targets = computed(() => models.value.filter(id => !skipped(id) && !conflict(id)))
const passed = computed(() => targets.value.filter(id => results.value.get(id) === 'passed'))
const selection = computed(() => [
  ...props.existing.filter(id => selected.value.includes(id) || conflict(id)),
  ...models.value.filter(id => selected.value.includes(id) && !props.existing.includes(id) && !conflict(id))
])
const removals = computed(() => props.existing.filter(id => !selection.value.includes(id)))
const changed = computed(() => removals.value.length > 0 || selection.value.length !== props.existing.length)

function resetSelection() {
  selected.value = [...props.existing]
}

function status(id: string) {
  if (conflict(id)) return 'mapped'
  if (!props.accountId) return 'candidate'
  if (skipped(id)) return 'skipped'
  return active.value === id ? 'running' : results.value.get(id) ?? 'pending'
}

function stop() {
  controller.value?.abort()
  controller.value = undefined
  active.value = ''
}

watch([() => props.candidates, () => props.existing, () => props.mappings], () => {
  stop()
  results.value.clear()
  resetSelection()
}, { deep: true })
onBeforeUnmount(stop)

async function run() {
  const id = props.accountId
  if (!id || controller.value) return
  const batch = new AbortController()
  controller.value = batch
  results.value.clear()
  resetSelection()
  try {
    for (const model of targets.value) {
      active.value = model
      const result = await probeModel(id, model, batch.signal)
      if (batch.signal.aborted) break
      results.value.set(model, result)
      if (result === 'passed' && !selected.value.includes(model)) selected.value.push(model)
      if (result === 'auth' || result === 'limited') break
    }
  } finally {
    if (controller.value === batch) stop()
  }
}

function apply() {
  if (!controller.value && selection.value.length && changed.value) emit('apply', [...selection.value])
}
</script>
