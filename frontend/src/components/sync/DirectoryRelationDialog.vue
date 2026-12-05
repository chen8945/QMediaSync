<script setup lang="ts">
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

const handleBeforeClose = (done: () => void) => {
  if (props.saving) return
  done()
}

const handleVisibleUpdate = (visible: boolean) => {
  if (!visible && props.saving) return
  emit('update:modelValue', visible)
}

const handleCancel = () => {
  if (props.saving) return
  emit('update:modelValue', false)
}

const handleSave = () => {
  if (!props.ready || props.saving) return
  emit('save')
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    :title="title"
    width="min(500px, calc(100vw - 32px))"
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
        multiple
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
      <span class="dialog-footer">
        <el-button :disabled="saving" @click="handleCancel">取消</el-button>
        <el-button v-if="loadFailed" :disabled="saving" @click="emit('reload')">重新加载</el-button>
        <el-button
          type="primary"
          :loading="saving"
          :disabled="!ready || saving"
          @click="handleSave"
        >
          确定
        </el-button>
      </span>
    </template>
  </el-dialog>
</template>

<style scoped>
.relation-dialog-content {
  padding: 8px 0;
}

.dialog-tip {
  margin: 0 0 12px 0;
  font-size: 13.5px;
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
</style>
