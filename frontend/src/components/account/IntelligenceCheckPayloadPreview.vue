<template>
  <!--
    「会发给上游什么」的只读预览（2026-12-15 主人要求）。

    为什么要有它：管理员改完题面/系统提示词/请求体之后，要能对照"实际发出去的东西"，
    改坏了也才知道该恢复成什么。数据由后端用**真实跑测同一个构造函数**拼出来
    （/admin/intelligence-check/payload-preview），这里只负责显示，不自己拼 JSON。
  -->
  <div class="rounded-lg border border-gray-200 dark:border-dark-700" data-testid="intelligence-payload-preview">
    <div class="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
      <div class="min-w-0">
        <p class="text-xs font-medium text-gray-700 dark:text-gray-200">
          {{ t('admin.accounts.intelligenceCheck.previewTitle') }}
        </p>
        <p class="mt-0.5 text-[11px] leading-4 text-gray-400">
          {{ t('admin.accounts.intelligenceCheck.previewHint') }}
        </p>
      </div>
      <button
        type="button"
        class="btn btn-secondary btn-xs shrink-0"
        :disabled="loading"
        data-testid="intelligence-payload-preview-load"
        @click="load"
      >
        {{ loading ? t('admin.accounts.intelligenceCheck.previewLoading') : t('admin.accounts.intelligenceCheck.previewLoad') }}
      </button>
    </div>

    <div v-if="error" class="border-t border-gray-100 px-3 py-2 text-xs text-rose-600 dark:border-dark-700 dark:text-rose-400">
      {{ error }}
    </div>

    <div v-else-if="activePreview" class="border-t border-gray-100 dark:border-dark-700">
      <div class="flex flex-wrap items-center gap-2 px-3 pt-2">
        <button
          v-for="item in available"
          :key="item.protocol"
          type="button"
          class="rounded px-2 py-0.5 text-[11px]"
          :class="
            item.protocol === activeProtocol
              ? 'bg-primary-50 font-medium text-primary-700 dark:bg-primary-900/30 dark:text-primary-300'
              : 'text-gray-500 hover:bg-gray-50 dark:text-dark-300 dark:hover:bg-dark-700'
          "
          :data-testid="`intelligence-payload-preview-tab-${item.protocol}`"
          @click="activeProtocol = item.protocol"
        >
          {{ protocolLabel(item.protocol) }}
        </button>
        <span class="ml-auto font-mono text-[11px] text-gray-400">
          {{ activePreview.model }} · {{ activePreview.endpoint }}
        </span>
        <button
          type="button"
          class="text-[11px] text-primary-600 hover:underline dark:text-primary-300"
          data-testid="intelligence-payload-preview-copy"
          @click="copy"
        >
          {{ copied ? t('admin.accounts.intelligenceCheck.previewCopied') : t('admin.accounts.intelligenceCheck.previewCopy') }}
        </button>
      </div>
      <pre
        class="mt-1 max-h-72 overflow-auto whitespace-pre-wrap break-all px-3 pb-3 font-mono text-[11px] leading-5 text-gray-700 dark:text-gray-300"
        data-testid="intelligence-payload-preview-body"
        >{{ bodyText }}</pre
      >
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  intelligenceCheckAPI,
  type IntelligenceCheckPayloadPreview,
  type IntelligenceCheckPreviewProtocol
} from '@/api/admin/intelligenceCheck'

const props = withDefaults(
  defineProps<{
    /** 有账号就按这个账号的真实协议推断；没有就展示 protocols 里列出的几种。 */
    accountId?: number | null
    /** 没有账号时要预览哪几种协议（系统设置里用）。 */
    protocols?: IntelligenceCheckPreviewProtocol[]
  }>(),
  { accountId: null, protocols: () => ['claude', 'responses', 'chat'] as IntelligenceCheckPreviewProtocol[] }
)

const { t } = useI18n()

const loading = ref(false)
const error = ref('')
const previews = ref<Record<string, IntelligenceCheckPayloadPreview>>({})
const activeProtocol = ref<IntelligenceCheckPreviewProtocol | ''>('')
const copied = ref(false)

const available = computed(() =>
  (Object.values(previews.value) as IntelligenceCheckPayloadPreview[]).map((item) => ({
    protocol: item.protocol,
    endpoint: item.endpoint
  }))
)
const activePreview = computed(() =>
  activeProtocol.value ? previews.value[activeProtocol.value] ?? null : null
)
const bodyText = computed(() =>
  activePreview.value ? JSON.stringify(activePreview.value.body, null, 2) : ''
)

const protocolLabel = (protocol: string) =>
  protocol === 'claude'
    ? 'Claude /v1/messages'
    : protocol === 'responses'
      ? 'OpenAI Responses'
      : 'Chat Completions'

const load = async () => {
  loading.value = true
  error.value = ''
  copied.value = false
  try {
    const targets: Array<IntelligenceCheckPreviewProtocol | undefined> = props.accountId
      ? [undefined] // 有账号：让后端按账号协议自己判断
      : props.protocols
    const results = await Promise.all(
      targets.map((protocol) =>
        intelligenceCheckAPI.previewPayload({ accountId: props.accountId, protocol })
      )
    )
    const next: Record<string, IntelligenceCheckPayloadPreview> = {}
    for (const item of results) next[item.protocol] = item
    previews.value = next
    activeProtocol.value = (results[0]?.protocol ?? '') as IntelligenceCheckPreviewProtocol | ''
  } catch (err: unknown) {
    error.value = err instanceof Error ? err.message : String(err)
  } finally {
    loading.value = false
  }
}

const copy = async () => {
  if (!bodyText.value) return
  try {
    await navigator.clipboard.writeText(bodyText.value)
    copied.value = true
    setTimeout(() => (copied.value = false), 2000)
  } catch {
    copied.value = false
  }
}
</script>
