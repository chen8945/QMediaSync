<template>
  <el-dialog
    :model-value="visible"
    destroy-on-close
    :title="title"
    width="var(--qms-dialog-width-lg)"
    :close-on-click-modal="false"
    :close-on-press-escape="!loading"
    :show-close="!loading"
    :before-close="handleBeforeClose"
    @update:model-value="handleVisibleUpdate"
    @closed="emit('closed')"
  >
    <div class="strm-target-dialog-content">
      <p class="dialog-tip">请选择 STRM 文件的目标存放目录：</p>
      <div v-if="hasSourceItems" class="strm-source-info">
        <span class="source-label">{{ sourceInfoLabel }}：</span>
        <span class="source-name">{{ sourceInfoText }}</span>
      </div>
      <div class="dir-selector-container">
        <DirectorySelector
          :model-value="targetDir"
          source-type="local"
          :reset-on-select="false"
          :submitting="loading"
          @update:model-value="emit('update:targetDir', $event)"
          @cancel="handleCancel"
          @select="emit('select')"
        />
      </div>
      <div v-if="storePath" class="strm-store-path">
        <span class="store-label">STRM 存放路径：</span>
        <code class="store-path qms-mono">{{ storePath }}</code>
      </div>
    </div>
  </el-dialog>
</template>

<script setup lang="ts">
import type { DirInfo } from '@/types/files'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import DirectorySelector from '@/components/files/DirectorySelector.vue'

const props = withDefaults(
  defineProps<{
    visible: boolean
    title: string
    hasSourceItems: boolean
    sourceInfoLabel: string
    sourceInfoText: string
    targetDir: DirInfo | null
    storePath: string
    loading?: boolean
  }>(),
  {
    loading: false,
  },
)

const emit = defineEmits<{
  'update:visible': [value: boolean]
  'update:targetDir': [value: DirInfo | null]
  cancel: []
  select: []
  closed: []
}>()

const { handleBeforeClose: guardBeforeClose, createCancelHandler } = useDialogSubmitGuard(
  () => props.loading,
)

function handleBeforeClose(done: () => void) {
  guardBeforeClose(() => {
    done()
    emit('cancel')
  })
}

function handleVisibleUpdate(value: boolean) {
  if (!value && props.loading) return
  emit('update:visible', value)
}

const handleCancel = createCancelHandler(() => {
  emit('cancel')
})
</script>

<style scoped>
.strm-target-dialog-content {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.strm-target-dialog-content .dialog-tip {
  margin: 0;
  color: var(--qms-text-regular);
  font-size: var(--qms-font-size-body, 14px);
}

.strm-source-info {
  padding: 12px 14px;
  background: var(--qms-bg-grouped);
  border-radius: var(--qms-radius-inner);
  font-size: var(--qms-font-size-body, 13.5px);
}

.strm-source-info .source-label {
  color: var(--qms-text-secondary);
  margin-right: 8px;
}

.strm-source-info .source-name {
  color: var(--qms-text-primary);
  font-weight: 500;
  overflow-wrap: anywhere;
  word-break: break-word;
}

.strm-store-path {
  padding: 12px 14px;
  background: var(--qms-success-soft);
  border-radius: var(--qms-radius-inner);
  font-size: var(--qms-font-size-body, 13.5px);
  border: 1px solid var(--qms-success-border);
}

.strm-store-path .store-label {
  color: var(--qms-success);
  margin-right: 8px;
  font-weight: 500;
}

.strm-store-path .store-path {
  color: var(--qms-text-primary);
  background: var(--qms-code-bg);
  padding: 2px 6px;
  border-radius: 6px;
  border: 1px solid var(--qms-border-subtle);
  word-break: break-all;
}

.dir-selector-container {
  height: min(400px, calc(100vh - 220px));
  height: min(400px, calc(100dvh - 220px));
  overflow-y: auto;
  overscroll-behavior: contain;
  border: 1px solid var(--qms-border-subtle);
  border-radius: var(--qms-radius-inner);
  padding: 12px;
}

@media (max-width: 768px) {
  .strm-target-dialog-content {
    gap: 10px;
  }

  .strm-target-dialog-content .dialog-tip,
  .strm-source-info,
  .strm-store-path {
    font-size: var(--qms-font-size-sub, 12.5px);
  }

  .strm-source-info,
  .strm-store-path {
    padding: 8px 10px;
  }

  .dir-selector-container {
    height: auto;
    overflow: visible;
    padding: 10px;
  }
}
</style>
