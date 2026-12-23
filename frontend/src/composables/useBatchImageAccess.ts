import { computed, ref } from 'vue'
import { keysAPI } from '@/api/keys'
import { useAuthStore } from '@/stores/auth'
import type { ApiKey } from '@/types'

const loaded = ref(false)
const loading = ref(false)
const hasAllowedBatchImageKey = ref(false)
let pendingLoad: Promise<boolean> | null = null
let loadedSessionKey: string | null = null
let requestGeneration = 0
const pageSize = 100

function getAuthSessionKey(authStore: ReturnType<typeof useAuthStore>): string {
  if (authStore.user?.id != null) return `user:${authStore.user.id}`
  if (authStore.token) return `token:${authStore.token}`
  return '__authenticated__'
}

function keyAllowsBatchImage(key: ApiKey): boolean {
  return (
    key.status === 'active' &&
    key.group?.platform === 'gemini' &&
    key.group?.allow_batch_image_generation === true
  )
}

async function loadBatchImageAccess(force = false): Promise<boolean> {
  const authStore = useAuthStore()
  if (!authStore.isAuthenticated) {
    requestGeneration += 1
    loaded.value = false
    loadedSessionKey = null
    hasAllowedBatchImageKey.value = false
    loading.value = false
    pendingLoad = null
    return false
  }

  const sessionKey = getAuthSessionKey(authStore)
  if (loadedSessionKey !== sessionKey) {
    requestGeneration += 1
    loaded.value = false
    hasAllowedBatchImageKey.value = false
    pendingLoad = null
    loadedSessionKey = sessionKey
  }

  if (loaded.value && !force) {
    return hasAllowedBatchImageKey.value
  }

  if (pendingLoad && !force) {
    return pendingLoad
  }

  const generation = ++requestGeneration
  loading.value = true
  const request = (async () => {
    let page = 1
    while (true) {
      const response = await keysAPI.list(page, pageSize, {
        status: 'active',
        sort_by: 'created_at',
        sort_order: 'desc'
      })

      if (generation !== requestGeneration) {
        return hasAllowedBatchImageKey.value
      }

      if ((response.items || []).some(keyAllowsBatchImage)) {
        hasAllowedBatchImageKey.value = true
        loaded.value = true
        return true
      }

      if (page >= response.pages || (response.items || []).length === 0) {
        hasAllowedBatchImageKey.value = false
        loaded.value = true
        return false
      }

      page += 1
    }
  })()
    .catch(() => {
      if (generation === requestGeneration) {
        hasAllowedBatchImageKey.value = false
        loaded.value = false
      }
      return false
    })
    .finally(() => {
      if (generation === requestGeneration) {
        loading.value = false
        pendingLoad = null
      }
    })

  pendingLoad = request
  return request
}

export function useBatchImageAccess() {
  const canUseBatchImage = computed(() => hasAllowedBatchImageKey.value)

  return {
    canUseBatchImage,
    batchImageAccessLoaded: computed(() => loaded.value),
    batchImageAccessLoading: computed(() => loading.value),
    refreshBatchImageAccess: loadBatchImageAccess,
  }
}
