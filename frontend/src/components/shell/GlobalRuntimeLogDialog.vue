<script setup lang="ts">
import { nextTick, ref, useTemplateRef, watch } from 'vue'
import AppLogViewer from '@/components/log/AppLogViewer.vue'
import {
  closeRuntimeLogDialog,
  restoreRuntimeLogReturnFocus,
  runtimeLogDialogOpen,
} from '@/composables/useRuntimeLogDialog'

const logViewerRef = useTemplateRef<InstanceType<typeof AppLogViewer>>('logViewerRef')
const titleRef = useTemplateRef<HTMLElement>('titleRef')
const session = ref(0)

watch(
  runtimeLogDialogOpen,
  (isOpen) => {
    // 重新打开时，即使上一次退场尚未结束，也使用独立的日志会话。
    if (isOpen) session.value++
    else logViewerRef.value?.stopForClose()
  },
  { flush: 'sync' },
)

const focusTitle = () => {
  const title = titleRef.value
  if (title && document.activeElement === title.closest('.el-dialog')) {
    title.focus({ preventScroll: true })
  }
}

const restoreFocus = () => {
  void nextTick(() => {
    if (!runtimeLogDialogOpen.value) restoreRuntimeLogReturnFocus()
  })
}
</script>

<template>
  <el-dialog
    :model-value="runtimeLogDialogOpen"
    class="log-dialog"
    modal-class="qms-runtime-log-modal"
    fullscreen
    destroy-on-close
    :lock-scroll="false"
    :close-on-click-modal="false"
    :before-close="() => closeRuntimeLogDialog()"
    transition="qms-runtime-log"
    @opened="focusTitle"
    @close-auto-focus="restoreFocus"
  >
    <template #header="{ titleId, titleClass }">
      <h2 :id="titleId" ref="titleRef" :class="titleClass" tabindex="-1">运行日志</h2>
    </template>
    <AppLogViewer
      :key="session"
      ref="logViewerRef"
      log-path="app.log"
      :is-real-time="true"
      fullscreen
    />
  </el-dialog>
</template>

<style scoped>
:global(.el-overlay.qms-runtime-log-modal) {
  background-color: transparent;
  overflow: hidden;
}

:global(.el-overlay.qms-runtime-log-modal .el-overlay-dialog) {
  overflow: hidden;
}

:global(.el-overlay.qms-runtime-log-modal.qms-runtime-log-enter-active) {
  transition: opacity 200ms var(--qms-ease-out);
}

:global(
  .el-overlay.qms-runtime-log-modal.qms-runtime-log-enter-active .el-dialog.is-fullscreen.log-dialog
) {
  transition: transform 200ms cubic-bezier(0.16, 1, 0.3, 1);
  will-change: transform;
}

:global(.el-overlay.qms-runtime-log-modal.qms-runtime-log-leave-active) {
  transition: opacity 130ms var(--qms-ease-out);
  pointer-events: none;
}

:global(
  .el-overlay.qms-runtime-log-modal.qms-runtime-log-leave-active .el-dialog.is-fullscreen.log-dialog
) {
  transition: transform 130ms cubic-bezier(0.32, 0.72, 0, 1);
  will-change: transform;
}

:global(.el-overlay.qms-runtime-log-modal.qms-runtime-log-enter-from),
:global(.el-overlay.qms-runtime-log-modal.qms-runtime-log-leave-to) {
  opacity: 0;
}

:global(
  .el-overlay.qms-runtime-log-modal.qms-runtime-log-enter-from .el-dialog.is-fullscreen.log-dialog
) {
  transform: translate3d(0, 12px, 0);
}

:global(
  .el-overlay.qms-runtime-log-modal.qms-runtime-log-leave-to .el-dialog.is-fullscreen.log-dialog
) {
  transform: translate3d(0, 8px, 0);
}

@media (prefers-reduced-motion: reduce) {
  :global(
    .el-overlay.qms-runtime-log-modal.qms-runtime-log-enter-active
      .el-dialog.is-fullscreen.log-dialog
  ),
  :global(
    .el-overlay.qms-runtime-log-modal.qms-runtime-log-leave-active
      .el-dialog.is-fullscreen.log-dialog
  ) {
    will-change: auto;
  }

  :global(
    .el-overlay.qms-runtime-log-modal.qms-runtime-log-enter-from .el-dialog.is-fullscreen.log-dialog
  ),
  :global(
    .el-overlay.qms-runtime-log-modal.qms-runtime-log-leave-to .el-dialog.is-fullscreen.log-dialog
  ) {
    transform: none;
  }
}

h2 {
  margin: 0;
}

:global(.el-dialog.is-fullscreen.log-dialog) {
  --runtime-log-gutter: 16px;
  display: flex;
  flex-direction: column;
  height: 100vh;
  height: 100dvh;
  max-height: 100dvh;
  margin: 0;
  padding: 0;
  overflow: hidden;
  border: 0;
  border-radius: 0;
  box-shadow: none;
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__header) {
  flex: 0 0 auto;
  padding: calc(12px + env(safe-area-inset-top, 0px))
    max(var(--runtime-log-gutter), env(safe-area-inset-right, 0px)) 12px
    max(var(--runtime-log-gutter), env(safe-area-inset-left, 0px));
  margin: 0;
  border-bottom: 1px solid var(--qms-hairline, var(--el-border-color-lighter));
}

:global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
  flex: 1 1 auto;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding: 12px max(var(--runtime-log-gutter), env(safe-area-inset-right, 0px))
    calc(12px + env(safe-area-inset-bottom, 0px))
    max(var(--runtime-log-gutter), env(safe-area-inset-left, 0px));
  overflow: hidden;
}

@media (max-width: 768px) {
  :global(.el-dialog.is-fullscreen.log-dialog) {
    --runtime-log-gutter: 12px;
  }

  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__header) {
    padding-block: calc(10px + env(safe-area-inset-top, 0px)) 10px;
  }

  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__body) {
    padding-block: 8px calc(10px + env(safe-area-inset-bottom, 0px));
  }
}

@media (pointer: coarse), (max-width: 768px) {
  :global(.el-dialog.is-fullscreen.log-dialog .el-dialog__headerbtn) {
    min-width: 44px;
    min-height: 44px;
    inset-block-start: env(safe-area-inset-top, 0px);
    inset-inline-end: env(safe-area-inset-right, 0px);
  }
}
</style>
