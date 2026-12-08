<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useDeviceType } from '@/composables/useDeviceType'
import PageHeader from '@/components/common/PageHeader.vue'
import MediaServerSettings from '@/components/media-library/MediaServerSettings.vue'
import FnosProxySettings from '@/components/media-library/FnosProxySettings.vue'

type MediaTab = 'emby' | 'jellyfin' | 'fnos'
const tabOptions: Array<{ label: string; value: MediaTab }> = [
  { label: 'Emby', value: 'emby' },
  { label: 'Jellyfin', value: 'jellyfin' },
  { label: '飞牛影视', value: 'fnos' },
]

const route = useRoute()
const router = useRouter()
const { isMobile } = useDeviceType()
const activeTab = computed<MediaTab>(() =>
  route.hash === '#jellyfin' ? 'jellyfin' : route.hash === '#fnos' ? 'fnos' : 'emby',
)
const visited = reactive(new Set<MediaTab>())
watch(activeTab, (tab) => visited.add(tab), { immediate: true })
const selectTab = (tab: string | number | boolean) => {
  if (tab === 'emby' || tab === 'jellyfin' || tab === 'fnos')
    void router.replace({ path: route.path, query: route.query, hash: `#${tab}` })
}
</script>

<template>
  <div class="main-content-container media-library-content">
    <PageHeader>
      <template #actions>
        <el-segmented
          class="media-library-tabs"
          :model-value="activeTab"
          :options="tabOptions"
          :size="isMobile ? 'small' : 'default'"
          :block="isMobile"
          aria-label="媒体库服务"
          @change="selectTab"
        />
      </template>
    </PageHeader>
    <div class="media-library-panels">
      <div v-if="visited.has('emby')" v-show="activeTab === 'emby'" class="settings-tab-panel">
        <MediaServerSettings server-type="emby" :active="activeTab === 'emby'" />
      </div>
      <div
        v-if="visited.has('jellyfin')"
        v-show="activeTab === 'jellyfin'"
        class="settings-tab-panel"
      >
        <MediaServerSettings server-type="jellyfin" :active="activeTab === 'jellyfin'" />
      </div>
      <div v-if="visited.has('fnos')" v-show="activeTab === 'fnos'" class="settings-tab-panel">
        <FnosProxySettings :active="activeTab === 'fnos'" />
      </div>
    </div>
  </div>
</template>

<style scoped>
.media-library-content {
  min-width: 0;
}

.media-library-panels,
.settings-tab-panel {
  min-width: 0;
}

@media (max-width: 768px) {
  .media-library-content :deep(.media-library-tabs) {
    width: 100%;
  }
}
</style>
