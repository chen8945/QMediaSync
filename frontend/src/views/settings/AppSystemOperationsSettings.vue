<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useDeviceType } from '@/composables/useDeviceType'
import PageHeader from '@/components/common/PageHeader.vue'
import AppProxySettings from './AppProxySettings.vue'
import AppLogSettings from './AppLogSettings.vue'
import AppAppearanceSettings from './AppAppearanceSettings.vue'
import AppUpdate from '@/views/system/AppUpdate.vue'
import AppAdvancedSettings from './AppAdvancedSettings.vue'

type SystemOperationsTab = 'network' | 'log' | 'appearance' | 'update' | 'advanced'

const tabOptions: Array<{ label: string; value: SystemOperationsTab }> = [
  { label: '网络代理', value: 'network' },
  { label: '日志设置', value: 'log' },
  { label: '外观主题', value: 'appearance' },
  { label: '版本更新', value: 'update' },
  { label: '高级参数', value: 'advanced' },
]

const isSystemOperationsTab = (value: string | number | boolean): value is SystemOperationsTab =>
  value === 'network' ||
  value === 'log' ||
  value === 'appearance' ||
  value === 'update' ||
  value === 'advanced'

const route = useRoute()
const router = useRouter()
const { isMobile } = useDeviceType()

const activeTab = computed<SystemOperationsTab>(() => {
  const hash = route.hash.replace(/^#/, '')
  return isSystemOperationsTab(hash) ? hash : 'network'
})

const visited = reactive(new Set<SystemOperationsTab>())
watch(activeTab, (tab) => visited.add(tab), { immediate: true })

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
      <AppProxySettings
        v-if="visited.has('network')"
        v-show="activeTab === 'network'"
        :embedded="true"
      />
      <AppLogSettings v-if="visited.has('log')" v-show="activeTab === 'log'" :embedded="true" />
      <AppAppearanceSettings
        v-if="visited.has('appearance')"
        v-show="activeTab === 'appearance'"
        :embedded="true"
      />
      <AppUpdate
        v-if="visited.has('update')"
        v-show="activeTab === 'update'"
        :embedded="true"
        :active="activeTab === 'update'"
      />
      <AppAdvancedSettings
        v-if="visited.has('advanced')"
        v-show="activeTab === 'advanced'"
        :embedded="true"
      />
    </div>
  </div>
</template>

<style scoped>
.system-operations-content,
.system-operations-panels {
  min-width: 0;
}

@media (max-width: 768px) {
  .system-operations-content :deep(.system-operations-tabs) {
    width: 100%;
  }
}
</style>
