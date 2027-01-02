<template>
  <div class="mt-3 flex items-end justify-between">
    <div class="text-[11px] uppercase tracking-widest text-gray-400">
      {{ windowLabel }}
    </div>
    <div class="flex items-baseline gap-0.5">
      <span
        class="text-3xl font-bold tabular-nums leading-none"
        :style="colorStyle"
      >
        {{ displayValue }}
      </span>
      <span
        class="text-base font-semibold leading-none"
        :style="colorStyle"
      >%</span>
    </div>
  </div>
  <div
    v-if="availability24h !== undefined || samplesLabel"
    class="mt-1 flex flex-wrap items-baseline gap-x-2 text-xs text-gray-500 dark:text-gray-400"
  >
    <span v-if="availability24h !== undefined" class="inline-flex items-baseline gap-1.5">
      {{ t('channelStatus.last24h') }}
      <span class="font-semibold tabular-nums text-gray-700 dark:text-gray-200">
        {{ formatPercent(availability24h) }}
      </span>
    </span>
    <span v-if="samplesLabel" class="ml-auto text-[11px] text-gray-400">{{ samplesLabel }}</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { hslForPct, useChannelMonitorFormat } from '@/composables/useChannelMonitorFormat'

const props = defineProps<{
  windowLabel: string
  value: number | null
  availability24h?: number | null
  samplesLabel?: string
}>()

const { t } = useI18n()
const { formatPercent } = useChannelMonitorFormat()

const displayValue = computed(() => {
  if (props.value === null || Number.isNaN(props.value)) return t('monitorCommon.latencyEmpty')
  return props.value.toFixed(2)
})

const colorStyle = computed(() => {
  const colour = hslForPct(props.value)
  return colour ? { color: colour } : { color: 'rgb(156 163 175)' }
})
</script>
