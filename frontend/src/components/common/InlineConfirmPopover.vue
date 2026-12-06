<script setup lang="ts">
import { onDeactivated, onUnmounted, ref, watch } from 'vue'

export type InlineConfirmType = 'primary' | 'warning' | 'danger' | 'success'
export type InlineConfirmPlacement =
  'top' | 'top-start' | 'top-end' | 'bottom' | 'bottom-start' | 'bottom-end' | 'left' | 'right'

const props = withDefaults(
  defineProps<{
    title: string
    description?: string
    confirmText?: string
    cancelText?: string
    confirmType?: InlineConfirmType
    placement?: InlineConfirmPlacement
    width?: number | string
    disabled?: boolean
    loading?: boolean
  }>(),
  {
    description: undefined,
    confirmText: '确定',
    cancelText: '取消',
    confirmType: 'warning',
    placement: 'top',
    width: 248,
    disabled: false,
    loading: false,
  },
)

const emit = defineEmits<{
  confirm: []
  cancel: []
}>()

defineSlots<{
  reference?: (slotProps: { open: boolean }) => unknown
}>()

const visible = ref(false)

const handleCancel = () => {
  visible.value = false
  emit('cancel')
}

const handleConfirm = () => {
  visible.value = false
  emit('confirm')
}

const handleKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && visible.value) {
    event.stopPropagation()
    handleCancel()
  }
}

const detachKeydown = () => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', handleKeydown, true)
  }
}

watch(visible, (open) => {
  if (typeof window === 'undefined') return
  if (open) {
    window.addEventListener('keydown', handleKeydown, true)
  } else {
    window.removeEventListener('keydown', handleKeydown, true)
  }
})

watch(
  () => props.disabled,
  (isDisabled) => {
    if (isDisabled && visible.value) {
      visible.value = false
    }
  },
)

onDeactivated(() => {
  visible.value = false
  detachKeydown()
})

onUnmounted(detachKeydown)
</script>

<template>
  <el-popover
    v-model:visible="visible"
    trigger="click"
    :placement="placement"
    :width="width"
    :disabled="disabled"
    :popper-options="{ strategy: 'fixed' }"
    popper-class="qms-inline-confirm-popper"
  >
    <template #reference>
      <slot name="reference" :open="visible" />
    </template>

    <div class="qms-inline-confirm" role="alertdialog" :aria-label="title">
      <p class="qms-inline-confirm__title">{{ title }}</p>
      <p v-if="description" class="qms-inline-confirm__description">{{ description }}</p>
      <div class="qms-inline-confirm__actions">
        <el-button size="small" :disabled="loading" @click="handleCancel">
          {{ cancelText }}
        </el-button>
        <el-button
          size="small"
          :type="confirmType"
          :loading="loading"
          :disabled="loading"
          @click="handleConfirm"
        >
          {{ confirmText }}
        </el-button>
      </div>
    </div>
  </el-popover>
</template>

<style scoped>
.qms-inline-confirm {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.qms-inline-confirm__title {
  margin: 0;
  color: var(--qms-text-primary, var(--el-text-color-primary));
  font-size: 13px;
  font-weight: 600;
  line-height: 1.45;
}

.qms-inline-confirm__description {
  margin: 0;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: 12px;
  line-height: 1.5;
  overflow-wrap: anywhere;
}

.qms-inline-confirm__actions {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 4px;
}

.qms-inline-confirm__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}
</style>
