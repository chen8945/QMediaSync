<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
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
          aria-label="媒体库服务"
          @change="selectTab"
        />
      </template>
    </PageHeader>
    <div class="media-library-panels">
      <MediaServerSettings
        v-if="visited.has('emby')"
        v-show="activeTab === 'emby'"
        server-type="emby"
        :active="activeTab === 'emby'"
      />
      <MediaServerSettings
        v-if="visited.has('jellyfin')"
        v-show="activeTab === 'jellyfin'"
        server-type="jellyfin"
        :active="activeTab === 'jellyfin'"
      />
      <FnosProxySettings
        v-if="visited.has('fnos')"
        v-show="activeTab === 'fnos'"
        :active="activeTab === 'fnos'"
      />
    </div>
  </div>
</template>

<style scoped>
.media-library-content {
  max-width: var(--qms-settings-max-width, 1120px);
  margin: 0 auto;
  min-width: 0;
}

.media-library-panels {
  min-width: 0;
}
</style>
