<template>
  <el-alert
    v-if="realtimeActive && !realtimeSupported"
    class="realtime-status-alert"
    title="当前浏览器不支持自动刷新，请手动刷新页面查看最新状态"
    type="warning"
    :closable="false"
    show-icon
  />
  <el-alert
    v-else-if="realtimeActive && realtimeConnectionState === 'reconnecting'"
    class="realtime-status-alert"
    title="实时更新暂时断开，正在重新连接…"
    type="warning"
    :closable="false"
    show-icon
  />
  <el-alert
    v-else-if="realtimeActive && realtimeConnectionState === 'disconnected'"
    class="realtime-status-alert"
    title="实时更新已断开，请刷新页面恢复"
    type="warning"
    :closable="false"
    show-icon
  />
</template>

<script setup lang="ts">
import {
  realtimeActive,
  realtimeConnectionState,
  realtimeSupported,
} from '@/composables/useRealtimeEvents'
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
