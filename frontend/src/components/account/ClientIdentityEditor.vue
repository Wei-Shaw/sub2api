<template>
  <div class="space-y-3" data-testid="client-identity-editor">
    <div class="rounded-lg bg-blue-50 p-3 dark:bg-blue-900/20">
      <p class="text-xs text-blue-700 dark:text-blue-400">
        <Icon name="exclamationCircle" size="sm" class="mr-1 inline" :stroke-width="2" />
        {{ t('admin.accounts.clientIdentity.info') }}
      </p>
    </div>

    <!-- Preset selector -->
    <div>
      <label class="input-label text-xs">{{ t('admin.accounts.clientIdentity.presetLabel') }}</label>
      <div class="mt-1.5 grid grid-cols-1 gap-2 sm:grid-cols-3">
        <button
          v-for="option in presetOptions"
          :key="option.value"
          type="button"
          :data-testid="`client-identity-preset-${option.value}`"
          :class="[
            'rounded-lg border px-3 py-2 text-left transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500',
            modelValue.preset === option.value
              ? 'border-primary-500 bg-primary-50/70 text-primary-700 dark:border-primary-400 dark:bg-primary-900/25 dark:text-primary-300'
              : 'border-gray-200 bg-white text-gray-700 hover:border-gray-300 hover:bg-gray-50 dark:border-dark-500 dark:bg-dark-800 dark:text-gray-200 dark:hover:border-dark-400'
          ]"
          @click="selectPreset(option.value)"
        >
          <div class="text-xs font-semibold">{{ option.title }}</div>
          <div class="mt-0.5 text-[11px] text-gray-500 dark:text-gray-400">{{ option.desc }}</div>
        </button>
      </div>
    </div>

    <!-- Version input for official presets -->
    <div v-if="modelValue.preset === 'claude_code' || modelValue.preset === 'codex_cli'">
      <label class="input-label text-xs">
        {{ t('admin.accounts.clientIdentity.versionLabel') }}
      </label>
      <input
        :value="modelValue.version"
        type="text"
        class="input mt-1 font-mono text-xs"
        :class="validationError ? errorInputClass : ''"
        :placeholder="versionPlaceholder"
        :aria-invalid="Boolean(validationError)"
        data-testid="client-identity-version-input"
        spellcheck="false"
        autocomplete="off"
        @input="onVersionInput"
      />
      <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.clientIdentity.versionHint') }}
      </p>
      <p
        v-if="validationError"
        class="mt-1 text-xs text-red-600 dark:text-red-400"
        data-testid="client-identity-error"
      >
        {{ t(`admin.accounts.clientIdentity.${validationError}`) }}
      </p>
    </div>

    <!-- Custom User-Agent input -->
    <div v-else-if="modelValue.preset === 'custom'">
      <label class="input-label text-xs">
        {{ t('admin.accounts.clientIdentity.customUserAgentLabel') }}
      </label>
      <input
        :value="modelValue.userAgent"
        type="text"
        class="input mt-1 font-mono text-xs"
        :class="validationError ? errorInputClass : ''"
        :placeholder="t('admin.accounts.clientIdentity.customUserAgentPlaceholder')"
        :aria-invalid="Boolean(validationError)"
        data-testid="client-identity-custom-ua-input"
        spellcheck="false"
        autocomplete="off"
        @input="onUserAgentInput"
      />
      <p
        v-if="validationError"
        class="mt-1 text-xs text-red-600 dark:text-red-400"
        data-testid="client-identity-error"
      >
        {{ t(`admin.accounts.clientIdentity.${validationError}`) }}
      </p>
    </div>

    <!-- Live preview & companion headers note -->
    <div
      v-if="previewUserAgent"
      class="rounded-lg border border-gray-200 bg-gray-50/70 p-2.5 text-xs dark:border-dark-600 dark:bg-dark-700/40"
      data-testid="client-identity-preview"
    >
      <div class="flex min-w-0 items-center gap-1.5 text-gray-600 dark:text-gray-300">
        <span class="flex-shrink-0 font-medium">{{ t('admin.accounts.clientIdentity.previewLabel') }}</span>
        <code class="truncate rounded bg-gray-100 px-1.5 py-0.5 font-mono text-[11px] text-gray-800 dark:bg-dark-800 dark:text-gray-100">
          {{ previewUserAgent }}
        </code>
      </div>
      <p
        v-if="companionHeadersNote"
        class="mt-1.5 text-[11px] leading-relaxed text-gray-500 dark:text-gray-400"
      >
        {{ companionHeadersNote }}
      </p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import {
  previewClientIdentityUserAgent,
  validateClientIdentityConfig,
  type ClientIdentityConfig,
  type ClientIdentityPreset
} from '@/components/account/credentialsBuilder'

const props = defineProps<{
  modelValue: ClientIdentityConfig
}>()

const emit = defineEmits<{
  'update:modelValue': [value: ClientIdentityConfig]
}>()

const { t } = useI18n()

const errorInputClass = 'border-red-500 focus:border-red-500 focus:ring-red-500 dark:border-red-500'

const presetOptions = computed<Array<{ value: Exclude<ClientIdentityPreset, ''>; title: string; desc: string }>>(() => [
  {
    value: 'claude_code',
    title: t('admin.accounts.clientIdentity.presets.claudeCode.title'),
    desc: t('admin.accounts.clientIdentity.presets.claudeCode.desc')
  },
  {
    value: 'codex_cli',
    title: t('admin.accounts.clientIdentity.presets.codexCli.title'),
    desc: t('admin.accounts.clientIdentity.presets.codexCli.desc')
  },
  {
    value: 'custom',
    title: t('admin.accounts.clientIdentity.presets.custom.title'),
    desc: t('admin.accounts.clientIdentity.presets.custom.desc')
  }
])

const validationError = computed(() => validateClientIdentityConfig(props.modelValue))

const previewUserAgent = computed(() => previewClientIdentityUserAgent(props.modelValue))

const versionPlaceholder = computed(() => {
  if (props.modelValue.preset === 'claude_code') {
    return t('admin.accounts.clientIdentity.claudeVersionPlaceholder')
  }
  return t('admin.accounts.clientIdentity.codexVersionPlaceholder')
})

const companionHeadersNote = computed(() => {
  if (props.modelValue.preset === 'claude_code') {
    return t('admin.accounts.clientIdentity.claudeCompanionHint')
  }
  if (props.modelValue.preset === 'codex_cli') {
    return t('admin.accounts.clientIdentity.codexCompanionHint')
  }
  return ''
})

function selectPreset(preset: Exclude<ClientIdentityPreset, ''>) {
  if (props.modelValue.preset === preset) return
  emit('update:modelValue', {
    preset,
    version: preset === 'custom' ? '' : '',
    userAgent: preset === 'custom' ? props.modelValue.userAgent : ''
  })
}

function onVersionInput(event: Event) {
  const value = (event.target as HTMLInputElement).value
  emit('update:modelValue', {
    ...props.modelValue,
    version: value
  })
}

function onUserAgentInput(event: Event) {
  const value = (event.target as HTMLInputElement).value
  emit('update:modelValue', {
    ...props.modelValue,
    userAgent: value
  })
}
</script>
