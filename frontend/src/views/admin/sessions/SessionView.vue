<template>
  <AppLayout>
    <div class="session-inspector">
      <KeepAlive>
        <component :is="views[active]">
          <div class="tabs shrink-0" role="group" :aria-label="t('admin.sessions.title')">
            <button
              v-for="name in tabs"
              :key="name"
              class="tab"
              :class="{ 'tab-active': active === name }"
              :aria-pressed="active === name"
              @click="active = name"
            >
              {{ t('admin.sessions.' + name) }}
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
import TrafficBrowser from './TrafficBrowser.vue'
import './sessions.css'
const ModelUsage = defineAsyncComponent(() => import('./ModelUsage.vue'))
const views = { traffic: TrafficBrowser, title: SessionBrowser, usage: ModelUsage }
const tabs = ['traffic', 'title', 'usage'] as const
const active = ref<(typeof tabs)[number]>('traffic')
const { t } = useI18n()
</script>
