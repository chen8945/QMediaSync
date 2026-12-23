<script setup lang="ts">
import { computed, nextTick, useTemplateRef, watch } from 'vue'
import AppLogViewer from '@/components/log/AppLogViewer.vue'
import {
  closeRuntimeLogDialog,
  restoreRuntimeLogReturnFocus,
  runtimeLogDialogOpen,
} from '@/composables/useRuntimeLogDialog'

const logViewerRef = useTemplateRef<{ disconnect?: () => void }>('logViewerRef')

const dialogVisible = computed({
  get: () => runtimeLogDialogOpen.value,
  set: (value: boolean) => {
    if (!value) {
      closeRuntimeLogDialog()
    }
  },
})

const handleDialogClose = () => {
  logViewerRef.value?.disconnect?.()
}

const handleDialogClosed = () => {
  void nextTick(() => {
    if (runtimeLogDialogOpen.value) return
    restoreRuntimeLogReturnFocus()
  })
}

watch(runtimeLogDialogOpen, (isOpen, wasOpen) => {
  if (!isOpen && wasOpen) {
    logViewerRef.value?.disconnect?.()
  }
})
</script>

<template>
  <el-dialog
    v-model="dialogVisible"
    title="运行日志"
    class="log-dialog"
    :fullscreen="true"
    :close-on-click-modal="true"
    :close-on-press-escape="true"
    :show-close="true"
    :destroy-on-close="true"
    @close="handleDialogClose"
    @closed="handleDialogClosed"
  >
    <div class="log-dialog-content">
      <AppLogViewer
        v-if="dialogVisible"
        ref="logViewerRef"
        log-path="app.log"
        :is-real-time="true"
        fullscreen
      />
    </div>
  </el-dialog>
</template>

<style scoped>
.log-dialog-content {
  flex: 1 1 auto;
  min-height: 0;
  width: 100%;
  display: flex;
  flex-direction: column;
}

:global(.el-dialog.is-fullscreen.log-dialog) {
  display: flex;
  flex-direction: column;
  height: 100vh;
  height: 100dvh;
  max-height: 100dvh;
  padding: 0;
  overflow: hidden;
  border: 0;
  border-radius: 0;
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__header) {
  flex: 0 0 auto;
  padding: calc(12px + env(safe-area-inset-top, 0px)) max(20px, env(safe-area-inset-right, 0px))
    12px max(20px, env(safe-area-inset-left, 0px));
  margin: 0;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 12px max(16px, env(safe-area-inset-right, 0px))
    calc(16px + env(safe-area-inset-bottom, 0px)) max(16px, env(safe-area-inset-left, 0px));
  overflow: hidden;
}

@media (max-width: 768px) {
  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__header) {
    padding: calc(10px + env(safe-area-inset-top, 0px)) max(14px, env(safe-area-inset-right, 0px))
      10px max(14px, env(safe-area-inset-left, 0px));
  }

  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
    padding: 8px max(10px, env(safe-area-inset-right, 0px))
      calc(10px + env(safe-area-inset-bottom, 0px)) max(10px, env(safe-area-inset-left, 0px));
  }
}
</style>
