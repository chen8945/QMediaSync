<script setup lang="ts">
import SettingsTabShell from '@/components/common/SettingsTabShell.vue'
import type { HashTabItem } from '@/composables/useHashTabs'
import MediaServerSettings from '@/components/media-library/MediaServerSettings.vue'
import FnosProxySettings from '@/components/media-library/FnosProxySettings.vue'

type MediaTab = 'emby' | 'jellyfin' | 'fnos'

const tabOptions: readonly HashTabItem<MediaTab>[] = [
  { label: 'Emby', value: 'emby' },
  { label: 'Jellyfin', value: 'jellyfin' },
  { label: '飞牛影视', value: 'fnos' },
]
</script>

<template>
  <SettingsTabShell
    class="media-library-content"
    :tabs="tabOptions"
    default-tab="emby"
    tabs-aria-label="媒体库服务"
  >
    <template #emby="{ active }">
      <MediaServerSettings server-type="emby" :active="active" />
    </template>
    <template #jellyfin="{ active }">
      <MediaServerSettings server-type="jellyfin" :active="active" />
    </template>
    <template #fnos="{ active }">
      <FnosProxySettings :active="active" />
    </template>
  </SettingsTabShell>
</template>
