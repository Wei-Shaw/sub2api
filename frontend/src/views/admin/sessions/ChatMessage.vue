<template>
  <div class="mb-3 min-w-0">
    <div class="muted mb-1 flex flex-wrap items-center gap-x-2 gap-y-1">
      <span class="font-mono" :title="row.model">{{ model(row) }}</span>
      <span>{{ time(row.started) }}</span>
      <span>{{ elapsed(row.duration_ms) }}</span>
      <span>{{ t('admin.sessions.output') }} {{ count(row.output) }}</span>
      <span v-if="row.attempts > 1" class="badge badge-warning">{{
        t('admin.sessions.attempts', { n: row.attempts })
      }}</span>
      <span v-if="row.auxiliary" class="badge badge-gray">{{ t('admin.sessions.aux') }}</span>
      <span v-if="row.failed" class="badge badge-danger">{{ row.status }}</span>
      <span v-if="row.live" class="live-dot" />
    </div>
    <div class="space-y-1.5">
      <button
        v-for="(tool, i) in row.tools"
        :key="i"
        class="tool-chip w-full hover:border-primary-500"
        :class="{ 'ring-1 ring-primary-500': active }"
        @click="emit('select', row.id, 'tools')"
      >
        <b class="shrink-0 text-primary-700 dark:text-primary-400">{{ tool.name }}</b><span
          class="truncate"
          >{{ tool.preview }}</span
        >
      </button>
      <div
        v-if="row.answer || !row.tools.length"
        class="cursor-pointer rounded-xl border bg-white px-3.5 py-2.5 leading-6 dark:bg-dark-800"
        :class="
          active
            ? 'border-primary-500'
            : 'border-gray-100 hover:border-primary-300 dark:border-dark-600'
        "
        role="button"
        tabindex="0"
        @click="emit('select', row.id, 'returned')"
        @keydown.enter.prevent="emit('select', row.id, 'returned')"
        @keydown.space.prevent="emit('select', row.id, 'returned')"
      >
        <template v-if="row.answer">
          <div class="markdown" v-html="html" />
          <span v-if="row.answer_truncated" class="muted mt-2 block">{{
            t('admin.sessions.answerPreview')
          }}</span>
        </template>
        <span v-else class="muted">{{
          t(row.live ? 'admin.sessions.progress' : 'admin.sessions.noResponse')
        }}</span>
      </div>
    </div>
  </div>
</template>
<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import { count, elapsed, model, time, type Row, type Tab } from './history'
const props = defineProps<{ row: Row; active: boolean }>()
const emit = defineEmits<{ select: [id: string, tab: Tab] }>()
const { t } = useI18n()
// A model response must never trigger an external resource fetch, navigation or
// inline script in the administrator's session.
const html = computed(() =>
  DOMPurify.sanitize(marked.parse(props.row.answer, { async: false, breaks: true }), {
    ALLOWED_TAGS: [
      'p',
      'br',
      'code',
      'pre',
      'b',
      'strong',
      'em',
      'del',
      'i',
      'table',
      'thead',
      'tbody',
      'tr',
      'th',
      'td',
      'ul',
      'ol',
      'li',
      'h1',
      'h2',
      'h3',
      'h4',
      'blockquote',
      'hr'
    ],
    ALLOWED_ATTR: [],
    ALLOW_DATA_ATTR: false,
    ALLOW_ARIA_ATTR: false
  })
)
</script>
<style scoped>
.markdown {
  overflow-wrap: anywhere;
  overflow-x: auto;
}
.markdown :deep(p + p),
.markdown :deep(pre),
.markdown :deep(table) {
  @apply my-2;
}
.markdown :deep(th),
.markdown :deep(td) {
  @apply border border-gray-200 px-2 py-1 text-left text-xs dark:border-dark-600;
}
.markdown :deep(pre),
.markdown :deep(code) {
  @apply rounded-md bg-gray-100 px-1 text-xs dark:bg-dark-900;
}
.markdown :deep(pre) {
  @apply p-2;
}
.markdown :deep(ul) {
  @apply list-disc pl-5;
}
.markdown :deep(ol) {
  @apply list-decimal pl-5;
}
.markdown :deep(h1),
.markdown :deep(h2),
.markdown :deep(h3),
.markdown :deep(h4) {
  @apply mt-2 font-semibold;
}
</style>
