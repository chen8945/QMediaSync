<script setup lang="ts">
import { useDialogSubmitGuard } from '@/composables/useDialogSubmitGuard'

export interface DirectoryRelationOption {
  id: number
  label: string
}

const props = defineProps<{
  modelValue: boolean
  selectedIds: number[]
  title: string
  tip: string
  infoMessage: string
  placeholder: string
  options: DirectoryRelationOption[]
  loading: boolean
  saving: boolean
  ready: boolean
  loadFailed: boolean
  loadError: string
}>()

const emit = defineEmits<{
  'update:modelValue': [visible: boolean]
  'update:selectedIds': [ids: number[]]
  reload: []
  save: []
}>()

const { handleBeforeClose, createCancelHandler } = useDialogSubmitGuard(() => props.saving)

const handleVisibleUpdate = (visible: boolean) => {
  if (!visible && props.saving) return
  emit('update:modelValue', visible)
}

const handleCancel = createCancelHandler(() => {
  emit('update:modelValue', false)
})

const handleSave = () => {
  if (!props.ready || props.saving) return
  emit('save')
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    :title="title"
    width="var(--qms-dialog-width-md)"
    :close-on-click-modal="false"
    :close-on-press-escape="!saving"
    :show-close="!saving"
    :before-close="handleBeforeClose"
    @update:model-value="handleVisibleUpdate"
  >
    <div class="relation-dialog-content">
      <p class="dialog-tip">{{ tip }}</p>
      <el-alert
        :title="infoMessage"
        type="info"
        :closable="false"
        show-icon
        class="relation-info-alert"
      />
      <el-select
        :model-value="selectedIds"
        :aria-label="title"
        multiple
        collapse-tags
        collapse-tags-tooltip
        filterable
        :placeholder="placeholder"
        class="relation-select"
        :loading="loading"
        :disabled="!ready || saving"
        @update:model-value="emit('update:selectedIds', $event)"
      >
        <el-option v-for="item in options" :key="item.id" :label="item.label" :value="item.id" />
      </el-select>
      <el-alert
        v-if="loadError"
        :title="loadError"
        type="error"
        :closable="false"
        show-icon
        class="relation-error-alert"
      />
    </div>
    <template #footer>
      <div class="dialog-footer">
        <el-button :disabled="saving" @click="handleCancel">取消</el-button>
        <el-button v-if="loadFailed" :disabled="saving" @click="emit('reload')">重新加载</el-button>
        <el-button
          type="primary"
          :loading="saving"
          :disabled="!ready || saving"
          @click="handleSave"
        >
          保存关联
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.relation-dialog-content {
  padding: 8px 0;
}

.dialog-tip {
  margin: 0 0 12px 0;
  font-size: var(--qms-font-size-sub, 13.5px);
  color: var(--qms-text-regular);
}

.relation-info-alert {
  margin-bottom: 16px;
}

.relation-select {
  width: 100%;
}

.relation-error-alert {
  margin-top: 16px;
}

.dialog-footer {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
}

.dialog-footer :deep(.el-button + .el-button) {
  margin-left: 0;
}
</style>
