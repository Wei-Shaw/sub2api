<template>
  <AppLayout>
    <div class="session-inspector">
      <KeepAlive>
        <component :is="report ? ModelUsage : SessionBrowser">
          <div class="tabs shrink-0" role="group" :aria-label="t('admin.sessions.title')">
            <button
              class="tab"
              :class="{ 'tab-active': !report }"
              :aria-pressed="!report"
              @click="report = false"
            >
              {{ t('admin.sessions.title') }}
            </button>
            <button
              class="tab"
              :class="{ 'tab-active': report }"
              :aria-pressed="report"
              @click="report = true"
            >
              {{ t('admin.sessions.usage') }}
            </button>
          </div>
        </component>
      </KeepAlive>
    </div>
  </AppLayout>
</template>
<script setup lang="ts">
import { defineAsyncComponent, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import SessionBrowser from './SessionBrowser.vue'
import './sessions.css'
const ModelUsage = defineAsyncComponent(() => import('./ModelUsage.vue'))
const report = ref(false)
const { t } = useI18n()
</script>
