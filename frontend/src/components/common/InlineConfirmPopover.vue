<script setup lang="ts">
import { computed, nextTick, onDeactivated, onUnmounted, ref, useTemplateRef, watch } from 'vue'
import type { ButtonInstance } from 'element-plus'
import { useDeviceType } from '@/composables/useDeviceType'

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

const { isMobile } = useDeviceType()
const visible = ref(false)
const dialogRef = useTemplateRef<HTMLElement>('dialogRef')
const cancelBtnRef = useTemplateRef<ButtonInstance>('cancelBtnRef')
let isUnmounted = false
let previousFocus: HTMLElement | null = null
let restoreFocusOnClose = false

const getCancelButtonElement = (): HTMLElement | null => {
  const instance = cancelBtnRef.value
  if (!instance || typeof instance !== 'object') return null
  const candidate = instance as { ref?: unknown; $el?: unknown }
  const target = candidate.ref ?? candidate.$el
  return target && typeof (target as HTMLElement).focus === 'function'
    ? (target as HTMLElement)
    : null
}

const canFocusElement = (el: HTMLElement | null): el is HTMLElement => {
  if (!el || !el.isConnected || typeof el.focus !== 'function') return false
  if ('disabled' in el && Boolean((el as HTMLButtonElement).disabled)) return false
  if (el.getAttribute('aria-disabled') === 'true') return false
  if (el.closest?.('[inert]')) return false
  return true
}

const capturePreviousFocus = () => {
  if (typeof document === 'undefined') {
    previousFocus = null
    return
  }
  const active = document.activeElement
  previousFocus =
    active &&
    active !== document.body &&
    active !== document.documentElement &&
    typeof (active as HTMLElement).focus === 'function'
      ? (active as HTMLElement)
      : null
}

const focusPopoverContent = async () => {
  await nextTick()
  if (isUnmounted || !visible.value) return
  const cancelEl = !props.loading ? getCancelButtonElement() : null
  if (canFocusElement(cancelEl)) {
    cancelEl.focus({ preventScroll: true })
    return
  }
  const dialogEl = dialogRef.value
  if (canFocusElement(dialogEl)) {
    dialogEl.focus({ preventScroll: true })
  }
}

const restorePreviousFocus = async () => {
  const target = previousFocus
  previousFocus = null
  if (typeof document === 'undefined' || !target) return

  const active = document.activeElement
  const focusInPopover = Boolean(active && dialogRef.value?.contains(active))
  const focusDroppedToBody =
    !active || active === document.body || active === document.documentElement
  if (!focusInPopover && !focusDroppedToBody && active !== target) {
    return
  }

  await nextTick()
  if (isUnmounted || visible.value) return
  if (canFocusElement(target)) {
    target.focus({ preventScroll: true })
  }
}

const resolvedPlacement = computed<InlineConfirmPlacement>(() => {
  if (isMobile.value && (props.placement === 'left' || props.placement === 'right')) {
    return 'top-end'
  }
  return props.placement
})

const popperOptions = {
  strategy: 'fixed',
  modifiers: [
    { name: 'preventOverflow', options: { padding: 12 } },
    { name: 'flip', options: { padding: 12 } },
  ],
}

const handleVisibleUpdate = (nextVisible: boolean) => {
  if (!nextVisible && props.loading) {
    return
  }
  if (!nextVisible && visible.value) {
    restoreFocusOnClose = true
  }
  visible.value = nextVisible
}

const handleCancel = () => {
  if (props.loading) return
  if (visible.value) {
    restoreFocusOnClose = true
  }
  visible.value = false
  emit('cancel')
}

const handleConfirm = () => {
  if (props.loading) return
  restoreFocusOnClose = false
  visible.value = false
  emit('confirm')
}

const handleKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && visible.value) {
    event.stopPropagation()
    if (!props.loading) {
      handleCancel()
    }
  }
}

const detachKeydown = () => {
  if (typeof window !== 'undefined') {
    window.removeEventListener('keydown', handleKeydown, true)
  }
}

watch(visible, (open) => {
  if (open) {
    if (typeof window !== 'undefined') {
      window.addEventListener('keydown', handleKeydown, true)
    }
    capturePreviousFocus()
    void focusPopoverContent()
  } else {
    detachKeydown()
    const shouldRestore = restoreFocusOnClose
    restoreFocusOnClose = false
    if (shouldRestore) {
      void restorePreviousFocus()
    } else {
      previousFocus = null
    }
  }
})

watch(
  () => props.disabled,
  (isDisabled) => {
    if (isDisabled && visible.value) {
      restoreFocusOnClose = false
      visible.value = false
    }
  },
)

onDeactivated(() => {
  restoreFocusOnClose = false
  previousFocus = null
  visible.value = false
  detachKeydown()
})

onUnmounted(() => {
  isUnmounted = true
  restoreFocusOnClose = false
  previousFocus = null
  detachKeydown()
})
</script>

<template>
  <el-popover
    :visible="visible"
    trigger="click"
    :placement="resolvedPlacement"
    :width="width"
    :disabled="disabled"
    :popper-options="popperOptions"
    popper-class="qms-inline-confirm-popper"
    @update:visible="handleVisibleUpdate"
  >
    <template #reference>
      <slot name="reference" :open="visible" />
    </template>

    <div
      ref="dialogRef"
      class="qms-inline-confirm"
      role="alertdialog"
      :aria-label="title"
      tabindex="-1"
    >
      <p class="qms-inline-confirm__title">{{ title }}</p>
      <p v-if="description" class="qms-inline-confirm__description">{{ description }}</p>
      <div class="qms-inline-confirm__actions">
        <el-button ref="cancelBtnRef" size="small" :disabled="loading" @click="handleCancel">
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
  font-size: var(--qms-font-size-sub, 13px);
  font-weight: 600;
  line-height: 1.45;
}

.qms-inline-confirm__description {
  margin: 0;
  color: var(--qms-text-secondary, var(--el-text-color-secondary));
  font-size: var(--qms-font-size-micro, 12px);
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
