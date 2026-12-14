<template>
  <Transition name="qms-fade">
    <el-alert
      v-if="bannerTitle"
      class="realtime-status-alert"
      :title="bannerTitle"
      type="warning"
      :closable="false"
      show-icon
    />
  </Transition>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import {
  realtimeActive,
  realtimeConnectionState,
  realtimeSupported,
} from '@/composables/useRealtimeEvents'

const RECONNECTING_DEBOUNCE_MS = 1500
const showReconnecting = ref(false)
let reconnectingTimer: ReturnType<typeof setTimeout> | null = null

const clearReconnectingTimer = () => {
  if (reconnectingTimer !== null) {
    clearTimeout(reconnectingTimer)
    reconnectingTimer = null
  }
}

watch(
  [realtimeActive, realtimeSupported, realtimeConnectionState],
  ([active, supported, state]) => {
    if (active && supported && state === 'reconnecting') {
      if (showReconnecting.value || reconnectingTimer !== null) return
      reconnectingTimer = setTimeout(() => {
        reconnectingTimer = null
        if (
          realtimeActive.value &&
          realtimeSupported.value &&
          realtimeConnectionState.value === 'reconnecting'
        ) {
          showReconnecting.value = true
        }
      }, RECONNECTING_DEBOUNCE_MS)
      return
    }
    clearReconnectingTimer()
    showReconnecting.value = false
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  clearReconnectingTimer()
})

const bannerTitle = computed<string | null>(() => {
  if (!realtimeActive.value) return null
  if (!realtimeSupported.value) {
    return '当前浏览器不支持自动刷新，请手动刷新页面查看最新状态'
  }
  if (realtimeConnectionState.value === 'disconnected') {
    return '实时更新已断开，请刷新页面恢复'
  }
  if (realtimeConnectionState.value === 'reconnecting' && showReconnecting.value) {
    return '实时更新暂时断开，正在重新连接…'
  }
  return null
})
</script>

<style scoped>
.realtime-status-alert {
  margin-bottom: 16px;
}

@media (max-width: 768px) {
  .realtime-status-alert {
    margin-bottom: 10px;
  }
}
</style>
