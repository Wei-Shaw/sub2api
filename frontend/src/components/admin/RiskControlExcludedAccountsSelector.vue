<template>
  <div
    ref="containerRef"
    data-test="excluded-accounts-section"
    class="space-y-4 rounded-lg border border-gray-100 p-4 dark:border-dark-700"
  >
    <div class="flex flex-col gap-2 lg:flex-row lg:items-center lg:justify-between">
      <div>
        <h3 class="text-base font-semibold text-gray-900 dark:text-white">
          {{ t('admin.riskControl.excludedAccounts.title') }}
        </h3>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
          {{ t('admin.riskControl.excludedAccounts.hint') }}
        </p>
      </div>
      <span
        class="inline-flex w-fit rounded-md bg-gray-100 px-2.5 py-1 text-xs font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-300"
      >
        {{ summaryLabel }}
      </span>
    </div>

    <div class="space-y-2">
      <div class="relative">
        <Icon
          name="search"
          size="sm"
          class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-gray-400"
        />
        <input
          v-model="searchQuery"
          data-test="excluded-account-search"
          type="search"
          autocomplete="off"
          class="input w-full pl-9"
          :disabled="scopeEmpty"
          :placeholder="
            scopeEmpty
              ? t('admin.riskControl.excludedAccounts.selectGroupFirst')
              : t('admin.riskControl.excludedAccounts.searchPlaceholder')
          "
          @input="scheduleSearch"
          @focus="handleFocus"
        />

        <div
          v-if="showDropdown && !scopeEmpty"
          data-test="excluded-account-dropdown"
          class="absolute left-0 right-0 top-full z-20 mt-1 max-h-60 overflow-y-auto rounded-lg border border-gray-200 bg-white shadow-lg dark:border-dark-500 dark:bg-dark-700"
        >
          <div v-if="searching" class="px-3 py-3 text-sm text-gray-500 dark:text-gray-400">
            {{ t('common.loading') }}
          </div>
          <template v-else-if="searchResults.length > 0">
            <button
              v-for="item in searchResults"
              :key="item.id"
              type="button"
              :data-test="`excluded-account-option-${item.id}`"
              :disabled="selectedIdSet.has(item.id)"
              class="flex w-full min-w-0 items-center justify-between gap-3 px-3 py-2 text-left text-sm transition-colors hover:bg-gray-50 disabled:cursor-not-allowed disabled:opacity-60 dark:hover:bg-dark-600"
              @click="addAccount(item)"
            >
              <div class="flex min-w-0 items-center gap-2">
                <span class="shrink-0 font-mono text-xs text-gray-400">#{{ item.id }}</span>
                <span class="min-w-0 truncate font-medium text-gray-900 dark:text-white">
                  {{ item.name }}
                </span>
                <span
                  v-if="item.platform"
                  class="shrink-0 rounded bg-gray-100 px-1.5 py-0.5 text-xs text-gray-600 dark:bg-dark-800 dark:text-gray-300"
                >
                  {{ item.platform }}
                </span>
                <span
                  v-if="item.type"
                  class="shrink-0 rounded bg-primary-50 px-1.5 py-0.5 text-xs text-primary-700 dark:bg-primary-900/30 dark:text-primary-300"
                >
                  {{ formatAccountType(item.type) }}
                </span>
              </div>
              <span
                class="shrink-0 text-xs font-medium"
                :class="
                  selectedIdSet.has(item.id)
                    ? 'text-gray-400 dark:text-gray-500'
                    : 'text-primary-600 dark:text-primary-300'
                "
              >
                {{
                  selectedIdSet.has(item.id)
                    ? t('admin.riskControl.excludedAccounts.alreadyAdded')
                    : t('common.add')
                }}
              </span>
            </button>
          </template>
          <div v-else class="px-3 py-3 text-sm text-gray-500 dark:text-gray-400">
            {{ t('admin.riskControl.excludedAccounts.noSearchResults') }}
          </div>
        </div>
      </div>

      <p class="text-xs text-gray-500 dark:text-gray-400">
        {{
          allGroups
            ? t('admin.riskControl.excludedAccounts.scopeAllHint')
            : t('admin.riskControl.excludedAccounts.scopeSelectedHint', { count: groupIds.length })
        }}
      </p>
    </div>

    <div v-if="modelValue.length > 0" class="space-y-2">
      <div class="flex items-center justify-between gap-2">
        <span class="text-xs font-medium text-gray-600 dark:text-gray-300">
          {{ t('admin.riskControl.excludedAccounts.selectedCount', { count: modelValue.length }) }}
        </span>
        <button
          type="button"
          data-test="excluded-accounts-clear"
          class="text-xs font-medium text-red-600 hover:text-red-700 dark:text-red-400 dark:hover:text-red-300"
          @click="clearAll"
        >
          {{ t('admin.riskControl.excludedAccounts.clearAll') }}
        </button>
      </div>

      <div class="flex flex-wrap gap-2">
        <span
          v-for="account in modelValue"
          :key="account.id"
          :data-test="`excluded-account-chip-${account.id}`"
          class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-gray-200 bg-gray-50 px-2.5 py-1.5 text-xs text-gray-800 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-200"
        >
          <span class="shrink-0 font-mono text-gray-400">#{{ account.id }}</span>
          <span class="max-w-[200px] truncate font-medium">{{ account.name }}</span>
          <span
            v-if="account.platform"
            class="shrink-0 rounded bg-white px-1.5 py-0.5 text-[11px] text-gray-500 dark:bg-dark-700 dark:text-gray-300"
          >
            {{ account.platform }}
          </span>
          <span
            v-if="account.type"
            class="shrink-0 rounded bg-primary-50 px-1.5 py-0.5 text-[11px] text-primary-700 dark:bg-primary-900/30 dark:text-primary-300"
          >
            {{ formatAccountType(account.type) }}
          </span>
          <button
            type="button"
            :data-test="`excluded-account-remove-${account.id}`"
            class="ml-0.5 inline-flex h-4 w-4 shrink-0 items-center justify-center rounded text-gray-400 hover:bg-gray-200 hover:text-gray-700 dark:hover:bg-dark-600 dark:hover:text-white"
            :title="t('common.delete')"
            @click="removeAccount(account.id)"
          >
            <Icon name="x" size="xs" />
          </button>
        </span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { ContentModerationExcludedAccount } from '@/api/admin/riskControl'
import Icon from '@/components/icons/Icon.vue'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{
  modelValue: ContentModerationExcludedAccount[]
  allGroups: boolean
  groupIds: number[]
}>()

const emit = defineEmits<{
  (event: 'update:modelValue', value: ContentModerationExcludedAccount[]): void
}>()

const { t } = useI18n()
const appStore = useAppStore()
const containerRef = ref<HTMLElement | null>(null)
const searchQuery = ref('')
const searchResults = ref<ContentModerationExcludedAccount[]>([])
const searching = ref(false)
const showDropdown = ref(false)
let searchTimer: ReturnType<typeof setTimeout> | null = null
let searchRequestId = 0

const scopeEmpty = computed(() => !props.allGroups && props.groupIds.length === 0)

const selectedIdSet = computed(() => new Set(props.modelValue.map((item) => item.id)))

const summaryLabel = computed(() =>
  props.modelValue.length > 0
    ? t('admin.riskControl.excludedAccounts.summaryCount', { count: props.modelValue.length })
    : t('admin.riskControl.excludedAccounts.summaryNone')
)

watch(
  () => [props.allGroups, props.groupIds.join(',')] as const,
  () => {
    searchRequestId += 1
    if (searchTimer) {
      clearTimeout(searchTimer)
      searchTimer = null
    }
    searching.value = false
    searchResults.value = []
    if (scopeEmpty.value) {
      showDropdown.value = false
    } else if (showDropdown.value) {
      void runSearch()
    }
  }
)

onMounted(() => {
  document.addEventListener('mousedown', handleOutsideClick)
})

onUnmounted(() => {
  document.removeEventListener('mousedown', handleOutsideClick)
  if (searchTimer) clearTimeout(searchTimer)
  searchRequestId += 1
})

function handleOutsideClick(event: MouseEvent) {
  const target = event.target as Node | null
  if (containerRef.value && target && !containerRef.value.contains(target)) {
    showDropdown.value = false
  }
}

function formatAccountType(type: string): string {
  switch (type.toLowerCase()) {
    case 'oauth':
      return 'OAuth'
    case 'apikey':
    case 'api_key':
      return 'API Key'
    case 'setup-token':
      return 'Setup Token'
    default:
      return type
  }
}

function handleFocus() {
  if (scopeEmpty.value) return
  showDropdown.value = true
  if (searchResults.value.length === 0 && !searching.value) {
    void runSearch()
  }
}

function scheduleSearch() {
  if (searchTimer) clearTimeout(searchTimer)
  if (scopeEmpty.value) {
    searchResults.value = []
    searching.value = false
    showDropdown.value = false
    return
  }
  showDropdown.value = true
  searching.value = true
  searchTimer = setTimeout(() => {
    void runSearch()
  }, 250)
}

async function runSearch() {
  if (scopeEmpty.value) {
    searchResults.value = []
    searching.value = false
    return
  }
  const requestId = ++searchRequestId
  searching.value = true
  try {
    const items = await adminAPI.riskControl.searchAccounts({
      search: searchQuery.value.trim() || undefined,
      all_groups: props.allGroups,
      group_ids: props.allGroups ? undefined : props.groupIds,
      limit: 20,
    })
    if (requestId === searchRequestId) {
      searchResults.value = Array.isArray(items) ? items : []
    }
  } catch (error: unknown) {
    if (requestId === searchRequestId) {
      searchResults.value = []
      appStore.showError(
        extractApiErrorMessage(error, t('admin.riskControl.excludedAccounts.searchFailed'))
      )
    }
  } finally {
    if (requestId === searchRequestId) {
      searching.value = false
    }
  }
}

function addAccount(account: ContentModerationExcludedAccount) {
  if (selectedIdSet.value.has(account.id)) return
  emit('update:modelValue', [...props.modelValue, account])
}

function removeAccount(accountId: number) {
  emit(
    'update:modelValue',
    props.modelValue.filter((item) => item.id !== accountId)
  )
}

function clearAll() {
  emit('update:modelValue', [])
}
</script>
