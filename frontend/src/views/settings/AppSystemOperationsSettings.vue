<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import SettingsTabShell from '@/components/common/SettingsTabShell.vue'
import type { HashTabItem } from '@/composables/useHashTabs'
import AppNetworkSettings from './tabs/AppNetworkSettings.vue'
import AppLogSettings from './tabs/AppLogSettings.vue'
import AppAppearanceSettings from './tabs/AppAppearanceSettings.vue'

type SystemOperationsTab = 'network' | 'log' | 'appearance'

const tabOptions: readonly HashTabItem<SystemOperationsTab>[] = [
  { label: '网络代理', value: 'network' },
  { label: '日志设置', value: 'log' },
  { label: '外观主题', value: 'appearance' },
]

const route = useRoute()
const router = useRouter()
const redirectingUpdate = ref(false)

watch(
  () => [route.path, route.hash] as const,
  ([path, hash]) => {
    if (hash === '#update') {
      redirectingUpdate.value = true
      void router.replace({ path: '/settings/update', query: route.query })
      return
    }
    if (path !== '/settings/update') {
      redirectingUpdate.value = false
    }
  },
  { immediate: true },
)
</script>

<template>
  <SettingsTabShell
    class="system-operations-content"
    :tabs="tabOptions"
    default-tab="network"
    tabs-aria-label="系统运维分组"
    :suppress-panels="redirectingUpdate"
  >
    <template #network="{ active }">
      <AppNetworkSettings :embedded="true" :active="active" />
    </template>
    <template #log="{ active }">
      <AppLogSettings :embedded="true" :active="active" />
    </template>
    <template #appearance>
      <AppAppearanceSettings :embedded="true" />
    </template>
  </SettingsTabShell>
</template>
