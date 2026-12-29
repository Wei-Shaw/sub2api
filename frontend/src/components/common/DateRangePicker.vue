<template>
  <div class="relative" ref="containerRef">
    <button
      type="button"
      ref="trigger"
      @click="toggle"
      :title="appliedWindow"
      :aria-expanded="isOpen"
      :class="['date-picker-trigger', isOpen && 'date-picker-trigger-open']"
    >
      <span class="date-picker-icon">
        <Icon name="calendar" size="sm" />
      </span>
      <span class="date-picker-value">
        {{ displayValue }}
      </span>
      <span class="date-picker-chevron">
        <Icon
          name="chevronDown"
          size="sm"
          :class="['transition-transform duration-200', isOpen && 'rotate-180']"
        />
      </span>
    </button>

    <Transition name="date-picker-dropdown">
      <div v-if="isOpen" ref="panel" class="date-picker-dropdown" :style="placement">
        <div class="date-picker-summary">
          <span class="text-xs font-medium">{{ t('dates.appliedRange') }}</span>
          <span class="text-xs">{{ zone }}</span>
          <span class="col-span-2 text-sm font-semibold tabular-nums">{{ appliedWindow }}</span>
        </div>
        <fieldset v-for="group in presetGroups" :key="group.labelKey" class="date-picker-section">
          <legend class="date-picker-heading">{{ t(group.labelKey) }}</legend>
          <div class="date-picker-presets">
            <button
              v-for="preset in group.items"
              :key="preset"
              type="button"
              :aria-pressed="appliedPreset === preset"
              @click="selectPreset(preset)"
              :class="['date-picker-preset', appliedPreset === preset && 'date-picker-preset-active']"
            >
              {{ presetLabel(preset) }}
            </button>
          </div>
        </fieldset>

        <div class="date-picker-divider"></div>

        <div class="date-picker-heading px-3 pt-3">
          {{ t('dates.customDays') }}
        </div>
        <div class="date-picker-custom">
          <label class="date-picker-field">
            <span class="date-picker-label">{{ t('dates.startDate') }}</span>
            <input
              type="date"
              v-model="localStartDate"
              :max="maxDate"
              class="date-picker-input"
              @keydown.enter.prevent="applyDates"
            />
          </label>
          <div class="date-picker-separator">
            <Icon name="arrowRight" size="sm" class="text-gray-400" />
          </div>
          <label class="date-picker-field">
            <span class="date-picker-label">{{ t('dates.endDate') }}</span>
            <input
              type="date"
              v-model="localEndDate"
              :max="maxDate"
              class="date-picker-input"
              @keydown.enter.prevent="applyDates"
            />
          </label>
        </div>

        <!-- Apply button -->
        <div class="date-picker-actions">
          <span role="status" class="mr-auto text-xs text-red-600 dark:text-red-400">{{ dateError }}</span>
          <button type="button" class="date-picker-cancel" @click="close">{{ t('common.cancel') }}</button>
          <button type="button" :disabled="!!dateError" @click="applyDates" class="date-picker-apply">
            {{ t('dates.applyDates') }}
          </button>
        </div>
      </div>
    </Transition>
  </div>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import { formatDateLocalInput as formatDateToString } from '@/utils/format'
import { isUsagePeriod, rollingLabels, rollingPeriods, rollingStart, type UsagePeriod } from '@/utils/usagePeriods'
import type { UsageRangeSelection } from '@/composables/useUsageRange'

const calendarPresets = ['today', 'yesterday', 'last7Days', 'last30Days', 'thisWeek', 'lastWeek', 'thisMonth', 'lastMonth'] as const
type CalendarPreset = typeof calendarPresets[number]
type Preset = UsagePeriod | CalendarPreset
const presetGroups = [
  { labelKey: 'dates.rolling', items: rollingPeriods },
  { labelKey: 'dates.calendar', items: calendarPresets },
]

interface Props {
  startDate: string
  endDate: string
  asOf?: string
  period?: UsagePeriod
}

const props = defineProps<Props>()
const emit = defineEmits<{ change: [selection: UsageRangeSelection] }>()
const { t, locale } = useI18n()

const isOpen = ref(false)
const containerRef = ref<HTMLElement | null>(null)
const localStartDate = ref(props.startDate)
const localEndDate = ref(props.endDate)
const trigger = ref<HTMLButtonElement>()
const panel = ref<HTMLElement>()
const placement = ref<{ left: string; bottom?: string; maxHeight: string }>()
const zone = Intl.DateTimeFormat().resolvedOptions().timeZone

const today = () => formatDateToString(new Date())

const presetLabel = (key: Preset) => t(isUsagePeriod(key) ? rollingLabels[key] : `dates.${key}`)

// Calendar arithmetic uses local date fields, including across DST and year boundaries.
function calendarRange(value: CalendarPreset, now = new Date()) {
  const day = now.getDate()
  const monday = day - (now.getDay() + 6) % 7
  const local = (date: number, monthOffset = 0) =>
    formatDateToString(new Date(now.getFullYear(), now.getMonth() + monthOffset, date))
  const throughToday = (first: number) => ({ startDate: local(first), endDate: local(day) })
  switch (value) {
    case 'today': return throughToday(day)
    case 'yesterday': return { startDate: local(day - 1), endDate: local(day - 1) }
    case 'last7Days': return throughToday(day - 6)
    case 'last30Days': return throughToday(day - 29)
    case 'thisWeek': return throughToday(monday)
    case 'lastWeek': return { startDate: local(monday - 7), endDate: local(monday - 1) }
    case 'thisMonth': return throughToday(1)
    case 'lastMonth': return { startDate: local(1, -1), endDate: local(0) }
  }
}

const dateLocale = computed(() => locale.value === 'zh' ? 'zh-CN' : 'en-US')
const appliedPreset = ref<Preset>()
let preferredPreset: CalendarPreset | undefined

function calendarLabel(date: string) {
  const local = new Date(date + 'T00:00:00')
  if (!Number.isFinite(local.getTime())) return date
  return local.toLocaleDateString(dateLocale.value, {
    year: local.getFullYear() === new Date().getFullYear() ? undefined : 'numeric',
    month: 'short', day: 'numeric'
  })
}

const appliedWindow = computed(() => {
  if (props.asOf) {
    const until = Date.parse(props.asOf)
    const start = rollingStart(until, props.period)
    const fmt = new Intl.DateTimeFormat(dateLocale.value, {
      month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
      year: new Date(start).getFullYear() !== new Date().getFullYear() ? 'numeric' : undefined,
    })
    return [start, until].map(time => fmt.format(time)).join(' → ')
  }
  const { startDate, endDate } = props
  if (!startDate || !endDate) return t('dates.selectDateRange')
  if (startDate === endDate) return calendarLabel(startDate)
  return [startDate, endDate].map(calendarLabel).join(' → ')
})

const displayValue = computed(() => {
  if (props.asOf) {
    const end = new Date(props.asOf)
    const time = end.toLocaleString(dateLocale.value, {
      ...(formatDateToString(end) !== today() && { month: '2-digit', day: '2-digit' }),
      hour: '2-digit', minute: '2-digit', hourCycle: 'h23'
    })
    return `${presetLabel(props.period ?? '24h')} · ${t('dates.cutoff', { time })}`
  }
  return appliedPreset.value ? presetLabel(appliedPreset.value) : appliedWindow.value
})

function matchDates(now: Date) {
  // On Monday, "Today" and "This week" coincide. Keep the user's choice.
  const matches = (key: CalendarPreset) => {
    const { startDate, endDate } = calendarRange(key, now)
    return startDate === props.startDate && endDate === props.endDate
  }
  return preferredPreset && matches(preferredPreset) ? preferredPreset : calendarPresets.find(matches)
}

const maxDate = ref('')
const dateError = computed(() => {
  if (!localStartDate.value || !localEndDate.value) return t('dates.incomplete')
  if (localStartDate.value > localEndDate.value) return t('dates.reversed')
  if (localEndDate.value > maxDate.value) return t('dates.tooLate')
  return ''
})

function close() {
  isOpen.value = false
  trigger.value?.focus({ preventScroll: true })
}

function toggle() {
  isOpen.value = !isOpen.value
}

function selectPreset(preset: Preset) {
  // Only the page owning the query reads the clock for a rolling cutoff.
  const rolling = isUsagePeriod(preset)
  preferredPreset = rolling ? undefined : preset
  emit('change', rolling ? { period: preset } : calendarRange(preset))
  close()
}

function applyDates() {
  if (dateError.value) return
  preferredPreset = undefined
  emit('change', { startDate: localStartDate.value, endDate: localEndDate.value })
  close()
}

// Keep the menu within the viewport even in a right-aligned filter row.
function placePanel() {
  if (!panel.value || !containerRef.value) return
  const rect = containerRef.value.getBoundingClientRect()
  const gutter = 12
  const below = window.innerHeight - rect.bottom - gutter - 8
  const above = rect.top - gutter - 8
  const flip = below < panel.value.scrollHeight && above > below
  const left = Math.min(rect.left, window.innerWidth - panel.value.offsetWidth - gutter)
  placement.value = {
    left: `${Math.max(gutter, left) - rect.left}px`,
    bottom: flip ? 'calc(100% + 8px)' : undefined,
    maxHeight: `${Math.max(0, flip ? above : below)}px`,
  }
}

const handleClickOutside = (event: MouseEvent) => {
  if (containerRef.value && !containerRef.value.contains(event.target as Node)) {
    isOpen.value = false
  }
}

const handleEscape = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && isOpen.value) {
    close()
  }
}

// Re-evaluate calendar presets on reopen, and discard all draft state on dismissal.
watch(
  [isOpen, () => props.startDate, () => props.endDate, () => props.asOf, () => props.period],
  () => {
    localStartDate.value = props.startDate
    localEndDate.value = props.endDate
    const now = new Date()
    appliedPreset.value = props.asOf ? props.period ?? '24h' : matchDates(now)
    // Keep the server's tomorrow allowance for clients in earlier timezones.
    now.setDate(now.getDate() + 1)
    maxDate.value = formatDateToString(now)
    placePanel()
  },
  { immediate: true, flush: 'post' }
)

onMounted(() => {
  window.addEventListener('resize', placePanel)
  document.addEventListener('click', handleClickOutside)
  document.addEventListener('keydown', handleEscape)
})

onUnmounted(() => {
  window.removeEventListener('resize', placePanel)
  document.removeEventListener('click', handleClickOutside)
  document.removeEventListener('keydown', handleEscape)
})
</script>

<style scoped>
.date-picker-trigger {
  @apply flex items-center gap-2;
  @apply rounded-lg px-3 py-2 text-sm;
  @apply bg-white dark:bg-dark-800;
  @apply border border-gray-200 dark:border-dark-600;
  @apply text-gray-700 dark:text-gray-300;
  @apply transition-all duration-200;
  @apply focus:border-primary-500 focus:outline-none focus:ring-2 focus:ring-primary-500/30;
  @apply hover:border-gray-300 dark:hover:border-dark-500;
  @apply cursor-pointer;
}

.date-picker-trigger-open {
  @apply border-primary-500 ring-2 ring-primary-500/30;
}

.date-picker-icon {
  @apply text-gray-400 dark:text-dark-400;
}

.date-picker-value {
  @apply font-medium;
}

.date-picker-chevron {
  @apply text-gray-400 dark:text-dark-400;
}

.date-picker-dropdown {
  @apply absolute left-0 z-[100] mt-2;
  @apply bg-white dark:bg-dark-800;
  @apply rounded-xl;
  @apply border border-gray-200 dark:border-dark-700;
  @apply shadow-lg shadow-black/10 dark:shadow-black/30;
  @apply overflow-y-auto;
  width: min(22rem, calc(100vw - 24px));
}

.date-picker-summary {
  @apply grid grid-cols-[1fr_auto] gap-1 bg-primary-50 px-3 py-2 text-primary-800;
  @apply dark:bg-primary-900/30 dark:text-primary-200;
}

.date-picker-section {
  @apply mx-3 my-3 min-w-0;
}

.date-picker-heading {
  @apply text-xs font-medium text-gray-500 dark:text-gray-400;
}

.date-picker-presets {
  @apply mt-1 grid grid-cols-4 gap-1;
}

.date-picker-preset {
  @apply rounded-md bg-gray-50 px-1 py-2 text-xs font-medium dark:bg-dark-700/50;
  @apply text-gray-600 dark:text-gray-400;
  @apply hover:bg-gray-100 dark:hover:bg-dark-700;
  @apply transition-colors duration-150;
}

.date-picker-preset.date-picker-preset-active {
  @apply bg-primary-100 dark:bg-primary-900/30;
  @apply text-primary-700 dark:text-primary-300;
}

.date-picker-divider {
  @apply border-t border-gray-100 dark:border-dark-700;
}

.date-picker-custom {
  @apply flex items-end gap-2 p-3 pt-2;
}

.date-picker-field {
  @apply min-w-0 flex-1;
}

.date-picker-label {
  @apply mb-1 block text-xs font-medium text-gray-500 dark:text-gray-400;
}

.date-picker-input {
  @apply w-full rounded-md px-2 py-1.5 text-sm;
  @apply bg-gray-50 dark:bg-dark-700;
  @apply border border-gray-200 dark:border-dark-600;
  @apply text-gray-900 dark:text-gray-100;
  @apply focus:border-primary-500 focus:outline-none focus:ring-2 focus:ring-primary-500/30;
}

.date-picker-input::-webkit-calendar-picker-indicator {
  @apply cursor-pointer opacity-60 hover:opacity-100;
  filter: invert(0.5);
}

.dark .date-picker-input::-webkit-calendar-picker-indicator {
  filter: none;
}

.date-picker-separator {
  @apply flex items-center justify-center pb-1;
}

.date-picker-actions {
  @apply flex items-center justify-end gap-2 p-3 pt-0;
}

.date-picker-cancel {
  @apply shrink-0 rounded-lg px-2 py-2 text-sm text-gray-600 hover:bg-gray-100;
  @apply dark:text-gray-300 dark:hover:bg-dark-700;
}

.date-picker-apply {
  @apply shrink-0 rounded-lg px-3 py-2 text-sm font-medium disabled:cursor-not-allowed disabled:opacity-50;
  @apply bg-primary-600 text-white;
  @apply hover:bg-primary-700;
  @apply transition-colors duration-150;
}

/* Dropdown animation */
.date-picker-dropdown-enter-active,
.date-picker-dropdown-leave-active {
  transition: all 0.2s ease;
}

.date-picker-dropdown-enter-from,
.date-picker-dropdown-leave-to {
  opacity: 0;
  transform: translateY(-8px);
}
</style>
