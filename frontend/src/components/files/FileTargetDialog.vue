<template>
  <el-dialog
    :model-value="visible"
    :title="title"
    width="var(--qms-dialog-width-lg)"
    destroy-on-close
    :close-on-click-modal="false"
    :close-on-press-escape="!loading"
    :show-close="!loading"
    :before-close="handleBeforeClose"
    @update:model-value="handleVisibleUpdate"
    @closed="emit('closed')"
  >
    <div class="file-target-dialog-content">
      <p class="dialog-tip">{{ tip }}</p>
      <el-button
        class="root-target-button"
        :loading="loading && activeSubmitTarget === 'root'"
        :disabled="rootActionDisabled || loading"
        @click="handleConfirmRoot"
      >
        {{ operation === 'copy' ? '复制到根目录' : '移动到根目录' }}
      </el-button>
      <div class="dir-selector-container">
        <DirectorySelector
          :model-value="targetDir"
          :source-type="sourceType"
          :account-id="accountId"
          :reset-on-select="false"
          :submitting="loading && activeSubmitTarget === 'target'"
          :disabled="loading"
          @update:model-value="emit('update:targetDir', $event)"
          @cancel="handleCancel"
          @select="handleSelectTarget"
        />
      </div>
    </div>
  </el-dialog>
</template>

<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'
import type { DirInfo } from '@/types/files'
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'
import DirectorySelector from '@/components/files/DirectorySelector.vue'

const props = defineProps<{
  visible: boolean
  title: string
  tip: string
  operation: 'move' | 'copy' | null
  targetDir: DirInfo | null
  sourceType: string
  accountId: number
  loading: boolean
  rootActionDisabled: boolean
}>()

const emit = defineEmits<{
  'update:visible': [value: boolean]
  'update:targetDir': [value: DirInfo | null]
  'confirm-root': []
  select: []
  cancel: []
  closed: []
}>()

const activeSubmitTarget = ref<'root' | 'target' | null>(null)

watch(
  () => [props.loading, props.visible] as const,
  ([isLoading, isVisible]) => {
    if (!isLoading || !isVisible) {
      activeSubmitTarget.value = null
    }
  },
)

function handleConfirmRoot() {
  if (props.loading || props.rootActionDisabled) return
  activeSubmitTarget.value = 'root'
  emit('confirm-root')
  void nextTick(() => {
    if (!props.loading) activeSubmitTarget.value = null
  })
}

function handleSelectTarget() {
  if (props.loading) return
  activeSubmitTarget.value = 'target'
  emit('select')
  void nextTick(() => {
    if (!props.loading) activeSubmitTarget.value = null
  })
}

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
.file-target-dialog-content {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.file-target-dialog-content .dialog-tip {
  margin: 0;
  color: var(--qms-text-regular);
  font-size: var(--qms-font-size-body, 14px);
}

.root-target-button {
  align-self: flex-start;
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
  .file-target-dialog-content {
    gap: 10px;
  }

  .file-target-dialog-content .dialog-tip {
    font-size: var(--qms-font-size-sub, 12.5px);
  }

  .dir-selector-container {
    height: auto;
    overflow: visible;
    padding: 10px;
  }
}
</style>
