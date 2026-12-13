<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useDeviceType } from '@/composables/useDeviceType'
import PageHeader from '@/components/common/PageHeader.vue'
import AppNetworkSettings from './tabs/AppNetworkSettings.vue'
import AppLogSettings from './tabs/AppLogSettings.vue'
import AppAppearanceSettings from './tabs/AppAppearanceSettings.vue'

type SystemOperationsTab = 'network' | 'log' | 'appearance'

const tabOptions: Array<{ label: string; value: SystemOperationsTab }> = [
  { label: '网络代理', value: 'network' },
  { label: '日志设置', value: 'log' },
  { label: '外观主题', value: 'appearance' },
]

const isSystemOperationsTab = (value: string | number | boolean): value is SystemOperationsTab =>
  value === 'network' || value === 'log' || value === 'appearance'

const route = useRoute()
const router = useRouter()
const { isMobile } = useDeviceType()

watch(
  () => route.hash,
  (hash) => {
    if (hash === '#update') {
      void router.replace({ path: '/settings/update', query: route.query })
    }
  },
  { immediate: true },
)

const activeTab = computed<SystemOperationsTab>(() => {
  const hash = route.hash.replace(/^#/, '')
  return isSystemOperationsTab(hash) ? hash : 'network'
})

const visited = reactive(new Set<SystemOperationsTab>())
watch(
  activeTab,
  (tab) => {
    if (route.hash === '#update') return
    visited.add(tab)
  },
  { immediate: true },
)

const selectTab = (tab: string | number | boolean) => {
  if (isSystemOperationsTab(tab)) {
    void router.replace({ path: route.path, query: route.query, hash: `#${tab}` })
  }
}
</script>

<template>
  <div class="main-content-container system-operations-content">
    <PageHeader>
      <template #actions>
        <el-segmented
          class="system-operations-tabs qms-segmented--natural"
          :model-value="activeTab"
          :options="tabOptions"
          :size="isMobile ? 'small' : 'default'"
          :block="isMobile"
          aria-label="系统运维分组"
          @change="selectTab"
        />
      </template>
    </PageHeader>

    <div class="system-operations-panels">
      <div
        v-if="visited.has('network')"
        v-show="activeTab === 'network'"
        class="settings-tab-panel"
      >
        <AppNetworkSettings :embedded="true" :active="activeTab === 'network'" />
      </div>
      <div v-if="visited.has('log')" v-show="activeTab === 'log'" class="settings-tab-panel">
        <AppLogSettings :embedded="true" :active="activeTab === 'log'" />
      </div>
      <div
        v-if="visited.has('appearance')"
        v-show="activeTab === 'appearance'"
        class="settings-tab-panel"
      >
        <AppAppearanceSettings :embedded="true" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.system-operations-content,
.system-operations-panels,
.settings-tab-panel {
  min-width: 0;
}

@media (max-width: 768px) {
  .system-operations-content :deep(.system-operations-tabs) {
    width: 100%;
  }
}
</style>
