<template>
  <div class="flex w-full flex-wrap items-center justify-between gap-2 sm:w-auto sm:justify-end sm:gap-3">
    <div class="flex items-center gap-2">
      <slot name="before"></slot>
      <button
        type="button"
        @click="$emit('refresh')"
        :disabled="loading"
        class="btn btn-secondary h-10 px-3"
        :title="t('common.refresh')"
        :aria-label="t('common.refresh')"
      >
        <Icon name="refresh" size="sm" :class="[loading ? 'animate-spin' : '']" />
      </button>
      <slot name="after"></slot>
    </div>
    <div class="flex items-center gap-2">
      <slot name="beforeCreate"></slot>
      <button type="button" @click="$emit('create')" class="btn btn-primary h-10 whitespace-nowrap">
        {{ t('admin.accounts.createAccount') }}
      </button>
      <slot name="afterCreate"></slot>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'

defineProps(['loading'])
defineEmits(['refresh', 'create'])

const { t } = useI18n()
</script>
