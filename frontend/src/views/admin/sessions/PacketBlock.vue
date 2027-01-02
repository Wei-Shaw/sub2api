<template>
  <section class="packet-card">
    <header class="packet-heading">
      <button class="flex min-w-0 items-center gap-1.5" :aria-expanded="open" @click="open = !open">
        <Icon :name="open ? 'chevronDown' : 'chevronRight'" size="xs" /><span class="truncate">{{
          title
        }}</span>
      </button>
      <span v-if="meta" class="muted">{{ meta }}</span>
      <div v-if="value" class="ml-auto flex shrink-0 gap-1">
        <button class="btn btn-ghost btn-sm" @click="expand">
          {{ t('admin.sessions.expand') }}
        </button>
        <button class="btn btn-secondary btn-sm" @click="copyToClipboard(value)">
          {{ t('admin.sessions.copyRaw') }}
        </button>
      </div>
    </header>
    <div v-if="open" @dblclick="expand">
      <slot>
        <pre class="p-3" v-html="highlight(preview(value))" />
        <p v-if="shortened" class="muted px-3 pb-2">{{ t('admin.sessions.large') }}</p>
      </slot>
    </div>
  </section>
</template>
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useClipboard } from '@/composables/useClipboard'
import Icon from '@/components/icons/Icon.vue'
import { highlight, preview } from './packets'
const props = defineProps<{ title: string; value: string; meta?: string; collapsed?: boolean }>()
const emit = defineEmits<{ expand: [title: string, raw: string] }>()
const { t } = useI18n()
const { copyToClipboard } = useClipboard()
const open = ref(!props.collapsed)
const shortened = computed(() => props.value.length > 4000 && preview(props.value).includes('…'))
function expand() {
  if (props.value) emit('expand', props.title, props.value)
}
</script>
